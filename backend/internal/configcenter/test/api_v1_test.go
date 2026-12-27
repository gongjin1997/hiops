package configcenter_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func TestConfigCenterEncryptedRevealHistoryAndMasterDataP508Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	// 1. Config label CRUD.
	var label struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/config-center/labels", envID), map[string]any{
		"name":        "core-app",
		"environment": "staging",
		"description": "核心配置组",
	}, http.StatusCreated, &label)
	if label.ID == "" {
		t.Fatal("expected label id")
	}

	// 2. Create sensitive config item -> secret encrypted & writeOnly in POST/GET, immutable history records "已设置"!
	const secretVal = "SuperSecretDBToken#2026!"
	resp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/config-center/items", envID), map[string]any{
		"labelId":     label.ID,
		"key":         "PAYMENT_API_SECRET",
		"secretValue": secretVal,
		"sensitive":   true,
		"description": "支付接口密钥",
	}, nil)
	rawItem, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || strings.Contains(string(rawItem), secretVal) || !strings.Contains(string(rawItem), `"hasValue":true`) {
		t.Fatalf("unexpected sensitive item create response (%d): %s", resp.StatusCode, rawItem)
	}
	var item struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rawItem, &item)

	// GET list must NOT leak plaintext secret!
	respList := h.DoRaw(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/config-center/items?labelId=%s", envID, label.ID), nil, nil)
	rawList, _ := io.ReadAll(respList.Body)
	_ = respList.Body.Close()
	if respList.StatusCode != http.StatusOK || strings.Contains(string(rawList), secretVal) {
		t.Fatalf("GET config-center/items leaked secret or failed (%d): %s", respList.StatusCode, rawList)
	}

	// History records revision 1 with redacted value "已设置".
	respHist := h.DoRaw(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/config-center/items/%s/history", envID, item.ID), nil, nil)
	rawHist, _ := io.ReadAll(respHist.Body)
	_ = respHist.Body.Close()
	if respHist.StatusCode != http.StatusOK || strings.Contains(string(rawHist), secretVal) || !strings.Contains(string(rawHist), "已设置") {
		t.Fatalf("unexpected config item history (%d): %s", respHist.StatusCode, rawHist)
	}

	// Explicit POST .../reveal decrypts value and writes reveal audit!
	var revealed struct {
		Value string `json:"value"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/config-center/items/%s/reveal", envID, item.ID), map[string]any{}, http.StatusOK, &revealed)
	if revealed.Value != secretVal {
		t.Fatalf("expected revealed value %q, got %q", secretVal, revealed.Value)
	}

	// 3. Master Data CRUD (single source: config_master_data).
	var md struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/master-data", envID), map[string]any{
		"sourceType": "region",
		"sourceName": "华东数据中心",
		"code":       "cn-east-1",
	}, http.StatusCreated, &md)
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/master-data?sourceType=region", envID), nil, http.StatusOK, nil)

	// 4. Dictionaries & config files routes smoke-check + audit verification.
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/dictionaries", envID), nil, http.StatusOK, nil)
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/configs", envID), nil, http.StatusOK, nil)

	var revealAudit int
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='config.item.reveal'`, envID).Scan(&revealAudit); err != nil || revealAudit < 1 {
		t.Fatalf("expected config.item.reveal audit event, got %d err=%v", revealAudit, err)
	}
}
