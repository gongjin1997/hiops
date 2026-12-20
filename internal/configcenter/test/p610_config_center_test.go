package configcenter_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func TestP610ConfigCenterOwnershipRedactionRevealAndRevocationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	envDB := h.EnvDB()
	labelsURL := fmt.Sprintf("/api/v1/environments/%s/config-center/labels", envID)
	itemsURL := fmt.Sprintf("/api/v1/environments/%s/config-center/items", envID)

	// 1. Create labels + plain & sensitive items (aligned with shared p610-1221 fixtures).
	var lblCore, lblExtra struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, labelsURL, map[string]any{
		"name": "p610-1221-lbl-core", "environment": "p610-1221-staging", "description": "核心配置组",
	}, http.StatusCreated, &lblCore)
	h.API(http.MethodPost, labelsURL, map[string]any{
		"name": "p610-1221-lbl-extra", "environment": "p610-1221-staging", "description": "临时配置组",
	}, http.StatusCreated, &lblExtra)

	secretV1 := "P610-Secret-" + rand.Text()
	secretV2 := "P610-Rotated-" + rand.Text()

	resCreate := h.DoRaw(http.MethodPost, itemsURL, map[string]any{
		"labelId":     lblCore.ID,
		"key":         "p610-1221.secret.token",
		"sensitive":   true,
		"secretValue": secretV1,
		"description": "初始敏感说明",
	}, nil)
	rawCreate, _ := io.ReadAll(resCreate.Body)
	_ = resCreate.Body.Close()
	if resCreate.StatusCode != http.StatusCreated || bytes.Contains(rawCreate, []byte(secretV1)) {
		t.Fatalf("sensitive create failed or echoed secret: status=%d", resCreate.StatusCode)
	}
	var secItem struct {
		ID       string `json:"id"`
		Value    string `json:"value"`
		HasValue bool   `json:"hasValue"`
	}
	if err := json.Unmarshal(rawCreate, &secItem); err != nil || secItem.ID == "" || secItem.Value != "" || !secItem.HasValue {
		t.Fatal("sensitive create response metadata invalid")
	}

	// Description-only update preserves original ciphertext and never echoes plaintext.
	resDesc := h.DoRaw(http.MethodPut, itemsURL+"/"+secItem.ID, map[string]any{
		"labelId":     lblCore.ID,
		"key":         "p610-1221.secret.token",
		"sensitive":   true,
		"description": "仅改说明保留原密文",
	}, nil)
	rawDesc, _ := io.ReadAll(resDesc.Body)
	_ = resDesc.Body.Close()
	if resDesc.StatusCode != http.StatusOK || bytes.Contains(rawDesc, []byte(secretV1)) {
		t.Fatalf("description-only update failed or echoed secret: status=%d", resDesc.StatusCode)
	}
	var revAfterDesc struct {
		Value string `json:"value"`
	}
	h.API(http.MethodPost, itemsURL+"/"+secItem.ID+"/reveal", map[string]any{}, http.StatusOK, &revAfterDesc)
	if revAfterDesc.Value != secretV1 {
		t.Fatal("description-only update did not preserve original secret")
	}

	// Explicit secret replacement rotates ciphertext and keeps history redacted as "已设置".
	resRot := h.DoRaw(http.MethodPut, itemsURL+"/"+secItem.ID, map[string]any{
		"labelId":     lblCore.ID,
		"key":         "p610-1221.secret.token",
		"sensitive":   true,
		"secretValue": secretV2,
		"description": "轮换后的说明",
	}, nil)
	rawRot, _ := io.ReadAll(resRot.Body)
	_ = resRot.Body.Close()
	if resRot.StatusCode != http.StatusOK || bytes.Contains(rawRot, []byte(secretV2)) {
		t.Fatalf("secret replace failed or echoed secret: status=%d", resRot.StatusCode)
	}
	resHist := h.DoRaw(http.MethodGet, itemsURL+"/"+secItem.ID+"/history", nil, nil)
	rawHist, _ := io.ReadAll(resHist.Body)
	_ = resHist.Body.Close()
	if resHist.StatusCode != http.StatusOK || bytes.Contains(rawHist, []byte(secretV1)) || bytes.Contains(rawHist, []byte(secretV2)) || !bytes.Contains(rawHist, []byte("已设置")) {
		t.Fatalf("history check failed or leaked secret: status=%d", resHist.StatusCode)
	}

	// 2. Ownership isolation on DELETE label, DELETE item, and POST reveal (foreign appId/envId -> 404, zero delete/decrypt).
	if _, err := envDB.ExecContext(t.Context(), `INSERT INTO config_labels(id, payload) VALUES
		('p610-foreign-lbl', '{"id":"p610-foreign-lbl","name":"异环境标签","appId":"foreign-app"}'::jsonb)`); err != nil {
		t.Fatalf("seed foreign label: %v", err)
	}
	if _, err := envDB.ExecContext(t.Context(), `INSERT INTO config_items(id, payload) VALUES
		('p610-foreign-item', '{"id":"p610-foreign-item","key":"foreign.secret","sensitive":true,"value":"must-not-reveal","appId":"foreign-app"}'::jsonb),
		('p610-unbound-secret', '{"id":"p610-unbound-secret","key":"unbound.secret","sensitive":true,"secretEncB64":"YWJj"}'::jsonb)`); err != nil {
		t.Fatalf("seed foreign/unbound items: %v", err)
	}

	resDelForeignLbl := h.DoRaw(http.MethodDelete, labelsURL+"/p610-foreign-lbl", nil, nil)
	_ = resDelForeignLbl.Body.Close()
	if resDelForeignLbl.StatusCode != http.StatusNotFound {
		t.Fatalf("delete foreign label status=%d, want 404", resDelForeignLbl.StatusCode)
	}
	var stillLbl bool
	if err := envDB.QueryRow(`SELECT EXISTS(SELECT 1 FROM config_labels WHERE id='p610-foreign-lbl')`).Scan(&stillLbl); err != nil || !stillLbl {
		t.Fatal("foreign label was deleted")
	}

	for _, badID := range []string{"p610-foreign-item", "p610-unbound-secret"} {
		resRev := h.DoRaw(http.MethodPost, itemsURL+"/"+badID+"/reveal", map[string]any{}, nil)
		rawRev, _ := io.ReadAll(resRev.Body)
		_ = resRev.Body.Close()
		if resRev.StatusCode != http.StatusNotFound || bytes.Contains(rawRev, []byte("must-not-reveal")) {
			t.Fatalf("reveal %s status=%d, want 404 without secret", badID, resRev.StatusCode)
		}
		resDel := h.DoRaw(http.MethodDelete, itemsURL+"/"+badID, nil, nil)
		_ = resDel.Body.Close()
		if resDel.StatusCode != http.StatusNotFound {
			t.Fatalf("delete %s status=%d, want 404", badID, resDel.StatusCode)
		}
		var stillItem bool
		if err := envDB.QueryRow(`SELECT EXISTS(SELECT 1 FROM config_items WHERE id=$1)`, badID).Scan(&stillItem); err != nil || !stillItem {
			t.Fatalf("foreign/unbound item %s was deleted", badID)
		}
	}

	// 3. Permissions & revocation: operator cannot reveal (403); viewer cannot write/delete (403); revoked operator blocked.
	viewer, viewerID := loginCandidateUser(t, h, "p610-cc-viewer")
	oper, operID := loginCandidateUser(t, h, "p610-cc-oper")
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, viewerID), map[string]any{"level": "read"}, http.StatusOK, nil)
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, operID), map[string]any{"level": "operate"}, http.StatusOK, nil)

	for _, check := range []struct {
		name   string
		actor  *sampleproduct.ClusterHarness
		method string
		path   string
		body   any
		want   int
	}{
		{"operatorRevealForbidden", oper, http.MethodPost, itemsURL + "/" + secItem.ID + "/reveal", map[string]any{}, http.StatusForbidden},
		{"viewerCreateForbidden", viewer, http.MethodPost, itemsURL, map[string]any{"key": "v.k", "value": "x"}, http.StatusForbidden},
		{"viewerDeleteLabelForbidden", viewer, http.MethodDelete, labelsURL + "/" + lblExtra.ID, nil, http.StatusForbidden},
		{"viewerDeleteItemForbidden", viewer, http.MethodDelete, itemsURL + "/" + secItem.ID, nil, http.StatusForbidden},
	} {
		res := check.actor.DoRaw(check.method, check.path, check.body, nil)
		_ = res.Body.Close()
		if res.StatusCode != check.want {
			t.Fatalf("%s status=%d, want %d", check.name, res.StatusCode, check.want)
		}
	}

	// Revoke operator -> cannot delete own label or item.
	h.API(http.MethodDelete, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, operID), nil, http.StatusOK, nil)
	resRevDel := oper.DoRaw(http.MethodDelete, itemsURL+"/"+secItem.ID, nil, nil)
	_ = resRevDel.Body.Close()
	if resRevDel.StatusCode != http.StatusForbidden && resRevDel.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked operator delete status=%d, want 403/404", resRevDel.StatusCode)
	}

	// Clean delete of owned label and item succeeds (200).
	h.API(http.MethodDelete, labelsURL+"/"+lblExtra.ID, nil, http.StatusOK, nil)
	h.API(http.MethodDelete, itemsURL+"/"+secItem.ID, nil, http.StatusOK, nil)
}
