package configcenter_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func doItemJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, wantStatus int, out any) []byte {
	t.Helper()
	resp := h.DoRaw(method, path, body, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s returned %d, want %d; body=%s", method, path, resp.StatusCode, wantStatus, string(raw))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decode %s %s: %v; body=%s", method, path, err, string(raw))
		}
	}
	return raw
}

func assertItemG05Error(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, noEcho string, wantFields ...string) {
	t.Helper()
	raw := doItemJSON(t, h, method, path, body, http.StatusUnprocessableEntity, nil)
	if noEcho != "" && strings.Contains(string(raw), noEcho) {
		t.Fatalf("%s %s echoed raw input %q in error body: %s", method, path, noEcho, string(raw))
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode G05 error for %s %s: %v; body=%s", method, path, err, string(raw))
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) == 0 {
		t.Fatalf("%s %s want VALIDATION_FAILED with details.fields, got %s", method, path, string(raw))
	}
	got := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		if strings.TrimSpace(f.Message) == "" {
			t.Fatalf("%s %s returned empty message for field %q", method, path, f.Field)
		}
		got = append(got, f.Field)
	}
	for _, want := range wantFields {
		if !slices.Contains(got, want) {
			t.Fatalf("%s %s missing G05 field %q in %v (body=%s)", method, path, want, got, string(raw))
		}
	}
}

type nativeItemResp struct {
	ID          string `json:"id"`
	ParamsID    string `json:"paramsId"`
	LabelID     string `json:"labelId"`
	ConfID      string `json:"confId"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Type        any    `json:"type"`
	Value       string `json:"value"`
	Sensitive   bool   `json:"sensitive"`
	HasValue    bool   `json:"hasValue"`
	Description string `json:"description"`
}

// TestNativeConfigItemCreateEditAndCandidateChainPostgres reproduces the exact
// #123 e1512 ConfigItemFormPage native create/edit payload (without name/type)
// and verifies readback, immutable history, candidate selection, key rename,
// and UpdateDeploymentConfigs round-trip without leaking values.
func TestNativeConfigItemCreateEditAndCandidateChainPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	db, appID := env.DB, env.LegacyAppID()

	// 1. Create label via native V1 API.
	var label struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	doItemJSON(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/config-center/labels", map[string]any{
		"name":        "qa4-label",
		"environment": "staging",
		"description": "原生标签",
	}, http.StatusCreated, &label)
	if label.ID == "" || label.Name != "qa4-label" {
		t.Fatalf("unexpected label: %+v", label)
	}

	// 2. Create ordinary item with exact ConfigItemFormPage.tsx payload (NO name, NO type).
	var created nativeItemResp
	doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
		"labelId":     label.ID,
		"key":         "qa4-native",
		"sensitive":   false,
		"value":       "plain-native-val-v1",
		"secretValue": "",
		"description": "原生普通项",
	}, http.StatusCreated, &created)
	if created.ID == "" || created.Key != "qa4-native" || created.Name != "qa4-native" || created.Type != "string" ||
		created.Sensitive || !created.HasValue || created.LabelID != label.ID || created.ConfID != label.ID {
		t.Fatalf("native create metadata mismatch: %+v", created)
	}

	// 3. Read back via GET /config-center/items -> includes name & type.
	var listResp struct {
		Items []nativeItemResp `json:"items"`
	}
	doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"?labelId="+url.QueryEscape(label.ID), nil, http.StatusOK, &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].ID != created.ID || listResp.Items[0].Name != "qa4-native" || listResp.Items[0].Type != "string" {
		t.Fatalf("GET /config-center/items mismatch: %+v", listResp.Items)
	}

	// 4. Candidate lookup (exact #123 e1512 query) returns the item without exposing value.
	var cand1 configcenter.ConfigItemCandidateListResponse
	rawCand1, _ := doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q=qa4-native", http.StatusOK, &cand1)
	if strings.Contains(string(rawCand1), "plain-native-val-v1") {
		t.Fatalf("candidates response leaked plain value: %s", string(rawCand1))
	}
	if len(cand1.Items) != 1 {
		t.Fatalf("expected 1 candidate after native create, got %+v", cand1.Items)
	}
	got := cand1.Items[0]
	if got.ID != created.ID || got.LabelID != label.ID || got.LabelName != "qa4-label" ||
		got.Key != "qa4-native" || got.Name != "qa4-native" || got.Type != "string" || got.Disabled {
		t.Fatalf("candidate item mismatch: %+v", got)
	}

	// 5. Native edit via ConfigItemFormPage.tsx payload (NO name, NO type) -> preserves metadata, appends V2, leaves V1 immutable.
	var updated nativeItemResp
	doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+created.ID, map[string]any{
		"labelId":     label.ID,
		"key":         "qa4-native",
		"sensitive":   false,
		"value":       "plain-native-val-v2",
		"secretValue": "",
		"description": "原生编辑后",
	}, http.StatusOK, &updated)
	if updated.Name != "qa4-native" || updated.Type != "string" || updated.Value != "plain-native-val-v2" {
		t.Fatalf("native update metadata mismatch: %+v", updated)
	}

	var histResp struct {
		Items []struct {
			Revision int            `json:"revision"`
			Body     map[string]any `json:"body"`
		} `json:"items"`
	}
	doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"/"+created.ID+"/history", nil, http.StatusOK, &histResp)
	if len(histResp.Items) != 2 {
		t.Fatalf("expected 2 revisions, got %+v", histResp.Items)
	}
	// History is ordered DESC: index 0 is rev 2, index 1 is immutable rev 1.
	if histResp.Items[0].Revision != 2 || histResp.Items[0].Body["value"] != "plain-native-val-v2" ||
		histResp.Items[0].Body["name"] != "qa4-native" || histResp.Items[0].Body["type"] != "string" {
		t.Fatalf("rev 2 history mismatch: %+v", histResp.Items[0])
	}
	if histResp.Items[1].Revision != 1 || histResp.Items[1].Body["value"] != "plain-native-val-v1" {
		t.Fatalf("rev 1 history was mutated: %+v", histResp.Items[1])
	}

	var cand2 configcenter.ConfigItemCandidateListResponse
	rawCand2, _ := doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q=qa4-native", http.StatusOK, &cand2)
	if strings.Contains(string(rawCand2), "plain-native-val-v2") {
		t.Fatalf("candidates leaked updated value: %s", string(rawCand2))
	}
	if len(cand2.Items) != 1 || cand2.Items[0].ID != created.ID || cand2.Items[0].Description != "原生编辑后" {
		t.Fatalf("candidate after edit mismatch: %+v", cand2.Items)
	}

	// 6. Native key rename without explicit name syncs default name to the new key.
	var renamed nativeItemResp
	doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+created.ID, map[string]any{
		"labelId":     label.ID,
		"key":         "qa4-native-v2",
		"sensitive":   false,
		"value":       "plain-native-val-v3",
		"secretValue": "",
		"description": "改键后",
	}, http.StatusOK, &renamed)
	if renamed.Key != "qa4-native-v2" || renamed.Name != "qa4-native-v2" || renamed.Type != "string" {
		t.Fatalf("renamed default metadata mismatch: %+v", renamed)
	}
	var cand3 configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q=qa4-native-v2", http.StatusOK, &cand3)
	if len(cand3.Items) != 1 || cand3.Items[0].ID != created.ID || cand3.Items[0].Name != "qa4-native-v2" {
		t.Fatalf("candidate after key rename mismatch: %+v", cand3.Items)
	}

	// 7. Execute UpdateDeploymentConfigs against the natively created item and confirm it remains selectable.
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := UpdateDeploymentConfigs(t.Context(), tx, Options{}, appID, "deploy-actor", label.ID, []document{
		{"pid": created.ID, "confId": label.ID, "key": "qa4-native-v2", "name": "qa4-native-v2", "type": "string", "value": "deploy-applied-v4"},
	}); err != nil {
		t.Fatalf("UpdateDeploymentConfigs on native item failed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var listAfterDeploy struct {
		Items []nativeItemResp `json:"items"`
	}
	doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"?labelId="+url.QueryEscape(label.ID), nil, http.StatusOK, &listAfterDeploy)
	if len(listAfterDeploy.Items) != 1 || listAfterDeploy.Items[0].Value != "deploy-applied-v4" ||
		listAfterDeploy.Items[0].Name != "qa4-native-v2" || listAfterDeploy.Items[0].Type != "string" {
		t.Fatalf("readback after deployment update mismatch: %+v", listAfterDeploy.Items)
	}
	var cand4 configcenter.ConfigItemCandidateListResponse
	rawCand4, _ := doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q=qa4-native-v2", http.StatusOK, &cand4)
	if strings.Contains(string(rawCand4), "deploy-applied-v4") || len(cand4.Items) != 1 || cand4.Items[0].ID != created.ID {
		t.Fatalf("candidate after deployment update mismatch: %s", string(rawCand4))
	}
}

// TestNativeConfigItemExplicitMetadataAndPreservationPostgres verifies explicit
// name/type normalization (string/json/hosts), preservation of custom metadata
// across partial native UI PUTs, and confId->labelId readback for legacy items.
func TestNativeConfigItemExplicitMetadataAndPreservationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	db, appID := env.DB, env.LegacyAppID()

	var label struct{ ID string }
	doItemJSON(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/config-center/labels", map[string]any{
		"name": "meta-label",
	}, http.StatusCreated, &label)

	// 1. Explicit name and uppercase type ("  HOSTS  ") normalize cleanly.
	var created nativeItemResp
	doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
		"labelId":     label.ID,
		"key":         "TARGET_NODES",
		"name":        "  目标主机列表  ",
		"type":        "  HOSTS  ",
		"value":       `[{"hostName":"n1","ip":"192.0.2.10"}]`,
		"sensitive":   false,
		"description": "主机列表",
	}, http.StatusCreated, &created)
	if created.Name != "目标主机列表" || created.Type != "hosts" {
		t.Fatalf("explicit metadata create mismatch: %+v", created)
	}

	// 2. Partial PUT (omitting name/type, like ConfigItemFormPage) preserves custom name and hosts type even if key changes.
	var afterUIEdit nativeItemResp
	doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+created.ID, map[string]any{
		"labelId":     label.ID,
		"key":         "TARGET_NODES_V2",
		"value":       `[{"hostName":"n2","ip":"192.0.2.20"}]`,
		"sensitive":   false,
		"description": "仅改值和键",
	}, http.StatusOK, &afterUIEdit)
	if afterUIEdit.Name != "目标主机列表" || afterUIEdit.Type != "hosts" || afterUIEdit.Key != "TARGET_NODES_V2" {
		t.Fatalf("partial PUT lost custom name/type: %+v", afterUIEdit)
	}

	// 3. Explicit PUT changing type hosts -> json and custom name.
	var afterExplicit nativeItemResp
	doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+created.ID, map[string]any{
		"labelId":   label.ID,
		"key":       "TARGET_NODES_V2",
		"name":      "目标配置JSON",
		"type":      "JSON",
		"value":     `{"count":2}`,
		"sensitive": false,
	}, http.StatusOK, &afterExplicit)
	if afterExplicit.Name != "目标配置JSON" || afterExplicit.Type != "json" {
		t.Fatalf("explicit PUT mismatch: %+v", afterExplicit)
	}

	var cand configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q="+url.QueryEscape("目标配置JSON"), http.StatusOK, &cand)
	if len(cand.Items) != 1 || cand.Items[0].ID != created.ID || cand.Items[0].Type != "json" || cand.Items[0].Name != "目标配置JSON" {
		t.Fatalf("candidate after explicit PUT mismatch: %+v", cand.Items)
	}

	// 4. Legacy row with only confId (no labelId) + custom name + HOSTS type:
	// GET /items returns labelId from confId, and UI-style PUT preserves label, name, and type.
	seedRawConfigRow(t, db, "config_items", "legacy-confid-only", map[string]any{
		"paramsId": "legacy-confid-only", "confId": label.ID, "appId": appID,
		"key": "LEGACY_HOSTS", "name": "传统主机项", "type": "HOSTS", "value": "old-val",
	})
	var listed struct {
		Items []nativeItemResp `json:"items"`
	}
	doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"?labelId="+url.QueryEscape(label.ID), nil, http.StatusOK, &listed)
	var foundLegacy *nativeItemResp
	for i := range listed.Items {
		if listed.Items[i].ID == "legacy-confid-only" {
			foundLegacy = &listed.Items[i]
			break
		}
	}
	if foundLegacy == nil || foundLegacy.LabelID != label.ID || foundLegacy.Name != "传统主机项" || foundLegacy.Type != "HOSTS" {
		t.Fatalf("legacy GET /items readback mismatch: %+v", foundLegacy)
	}
	var savedLegacy nativeItemResp
	doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/legacy-confid-only", map[string]any{
		"labelId":     foundLegacy.LabelID,
		"key":         foundLegacy.Key,
		"sensitive":   false,
		"value":       "edited-legacy-val",
		"secretValue": "",
		"description": "保持旧元数据",
	}, http.StatusOK, &savedLegacy)
	if savedLegacy.LabelID != label.ID || savedLegacy.ConfID != label.ID || savedLegacy.Name != "传统主机项" || savedLegacy.Type != "hosts" {
		t.Fatalf("legacy PUT lost metadata: %+v", savedLegacy)
	}
	var legacyCand configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q=LEGACY_HOSTS", http.StatusOK, &legacyCand)
	if len(legacyCand.Items) != 1 || legacyCand.Items[0].ID != "legacy-confid-only" || legacyCand.Items[0].Name != "传统主机项" || legacyCand.Items[0].Type != "hosts" {
		t.Fatalf("legacy item missing from candidates after edit: %+v", legacyCand.Items)
	}
}

// TestNativeConfigItemValidationUnknownTypesSensitiveAndHistoryPostgres verifies:
// - G05 422 field-level rejections with zero raw echo and zero DB write;
// - sensitive items stay type=pwd, never leak secrets, and stay excluded from candidates;
// - ordinary<->sensitive switches update candidate eligibility cleanly;
// - unknown/malformed/legacy-pwd types are preserved without coercion to string;
// - untouched historical untyped V1 rows and default-label items remain excluded.
func TestNativeConfigItemValidationUnknownTypesSensitiveAndHistoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	db, appID := env.DB, env.LegacyAppID()

	var label struct{ ID string }
	doItemJSON(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/config-center/labels", map[string]any{
		"name": "strict-label",
	}, http.StatusCreated, &label)

	countRows := func() (int, int) {
		t.Helper()
		var itemsCnt, histCnt int
		if err := db.QueryRow(`SELECT (SELECT count(*) FROM config_items), (SELECT count(*) FROM config_item_histories)`).Scan(&itemsCnt, &histCnt); err != nil {
			t.Fatal(err)
		}
		return itemsCnt, histCnt
	}

	// 1. Pre-create invalid POST requests -> 422 VALIDATION_FAILED, zero echo, zero DB write.
	beforeItems, beforeHist := countRows()
	for _, tc := range []struct {
		name   string
		body   map[string]any
		noEcho string
		fields []string
	}{
		{
			name:   "blankKeyAndBlankNameAndUnknownType",
			body:   map[string]any{"labelId": label.ID, "key": "   ", "name": "  ", "type": "SECRET_TYPE_TOKEN"},
			noEcho: "SECRET_TYPE_TOKEN",
			fields: []string{"key", "name", "type"},
		},
		{
			name:   "ordinaryWithPwdType",
			body:   map[string]any{"labelId": label.ID, "key": "ORD_PWD", "type": "pwd", "sensitive": false, "value": "v"},
			fields: []string{"type"},
		},
		{
			name:   "ordinaryWithDefaultSensitiveAndPwdType",
			body:   map[string]any{"labelId": label.ID, "key": "ORD_PWD2", "type": "PWD", "value": "v"},
			fields: []string{"type"},
		},
		{
			name:   "sensitiveWithOrdinaryType",
			body:   map[string]any{"labelId": label.ID, "key": "SENS_STR", "type": "string", "sensitive": true, "secretValue": "SuperSecretValue#99"},
			noEcho: "SuperSecretValue#99",
			fields: []string{"type"},
		},
		{
			name:   "explicitEmptyType",
			body:   map[string]any{"labelId": label.ID, "key": "EMPTY_TYPE", "type": "", "value": "v"},
			fields: []string{"type"},
		},
		{
			name:   "unsupportedBooleanType",
			body:   map[string]any{"labelId": label.ID, "key": "BOOL_TYPE", "type": "boolean", "value": "true"},
			noEcho: "boolean",
			fields: []string{"type"},
		},
		{
			name:   "controlCharInKeyAndNameAndNulInValue",
			body:   map[string]any{"labelId": label.ID, "key": "BAD\nKEY", "name": "BAD\rNAME", "value": "val\x00nul", "description": "desc\x00nul"},
			noEcho: "BAD\nKEY",
			fields: []string{"key", "name", "value", "description"},
		},
		{
			name:   "nulInSecretValueNoEcho",
			body:   map[string]any{"labelId": label.ID, "key": "BAD_SEC", "sensitive": true, "secretValue": "TopSecret\x00Nul"},
			noEcho: "TopSecret",
			fields: []string{"secretValue"},
		},
		{
			name:   "tooLongKeyAndName",
			body:   map[string]any{"labelId": label.ID, "key": strings.Repeat("k", 257), "name": strings.Repeat("名", 257), "value": "v"},
			fields: []string{"key", "name"},
		},
	} {
		t.Run("postInvalid/"+tc.name, func(t *testing.T) {
			assertItemG05Error(t, h, http.MethodPost, itemPath(h.EnvID), tc.body, tc.noEcho, tc.fields...)
		})
	}
	afterItems, afterHist := countRows()
	if afterItems != beforeItems || afterHist != beforeHist {
		t.Fatalf("invalid POST wrote rows: items %d->%d hist %d->%d", beforeItems, afterItems, beforeHist, afterHist)
	}

	// 2. Native sensitive items (omitted type & explicit PWD) stay type=pwd, never leak secret, never appear in candidates.
	const secVal1 = "NativeSecret#2026!Alpha"
	var sens1 nativeItemResp
	rawSens1 := doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
		"labelId": label.ID, "key": "SENS_DEFAULT", "sensitive": true, "secretValue": secVal1, "description": "敏感默认",
	}, http.StatusCreated, &sens1)
	if strings.Contains(string(rawSens1), secVal1) || sens1.Type != "pwd" || sens1.Name != "SENS_DEFAULT" || !sens1.Sensitive || !sens1.HasValue {
		t.Fatalf("sensitive create mismatch: raw=%s parsed=%+v", string(rawSens1), sens1)
	}
	var sens2 nativeItemResp
	doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
		"labelId": label.ID, "key": "SENS_EXPLICIT", "name": "显式密码", "type": "PWD", "sensitive": true, "secretValue": "NativeSecret#2026!Beta",
	}, http.StatusCreated, &sens2)
	if sens2.Type != "pwd" || sens2.Name != "显式密码" {
		t.Fatalf("explicit sensitive create mismatch: %+v", sens2)
	}

	// Post-lock PUT type/sensitivity mismatch when sensitive is omitted -> 422, zero history bump.
	_, histBeforePutReject := countRows()
	assertItemG05Error(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+sens1.ID, map[string]any{
		"labelId": label.ID, "key": "SENS_DEFAULT", "type": "string",
	}, "", "type")
	_, histAfterPutReject := countRows()
	if histAfterPutReject != histBeforePutReject {
		t.Fatalf("rejected PUT on sensitive item wrote history: %d -> %d", histBeforePutReject, histAfterPutReject)
	}

	// 3. Ordinary item -> post-lock PUT type=pwd (sensitive omitted) rejected with 422, then ordinary<->sensitive switch works cleanly.
	var ord nativeItemResp
	doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
		"labelId": label.ID, "key": "SWITCH_KEY", "sensitive": false, "value": "plain-1",
	}, http.StatusCreated, &ord)
	assertItemG05Error(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+ord.ID, map[string]any{
		"labelId": label.ID, "key": "SWITCH_KEY", "type": "pwd",
	}, "", "type")

	var candSwitch configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q=SWITCH_KEY", http.StatusOK, &candSwitch)
	if len(candSwitch.Items) != 1 || candSwitch.Items[0].ID != ord.ID {
		t.Fatalf("ordinary item should be in candidates before switch: %+v", candSwitch.Items)
	}

	const switchSecret = "SwitchSecret#9988"
	var switchedSens nativeItemResp
	rawSwitch := doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+ord.ID, map[string]any{
		"labelId": label.ID, "key": "SWITCH_KEY", "sensitive": true, "secretValue": switchSecret,
	}, http.StatusOK, &switchedSens)
	if strings.Contains(string(rawSwitch), switchSecret) || !switchedSens.Sensitive || switchedSens.Type != "pwd" || !switchedSens.HasValue {
		t.Fatalf("switch ordinary->sensitive mismatch: %+v", switchedSens)
	}
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q=SWITCH_KEY", http.StatusOK, &candSwitch)
	if len(candSwitch.Items) != 0 {
		t.Fatalf("item switched to sensitive must leave candidates immediately: %+v", candSwitch.Items)
	}

	var switchedBack nativeItemResp
	rawBack := doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+ord.ID, map[string]any{
		"labelId": label.ID, "key": "SWITCH_KEY", "sensitive": false, "value": "plain-2",
	}, http.StatusOK, &switchedBack)
	if strings.Contains(string(rawBack), switchSecret) || switchedBack.Sensitive || switchedBack.Type != "string" || switchedBack.Value != "plain-2" {
		t.Fatalf("switch sensitive->ordinary mismatch: %+v", switchedBack)
	}
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q=SWITCH_KEY", http.StatusOK, &candSwitch)
	if len(candSwitch.Items) != 1 || candSwitch.Items[0].ID != ord.ID || candSwitch.Items[0].Type != "string" {
		t.Fatalf("item switched back to ordinary should re-enter candidates: %+v", candSwitch.Items)
	}

	// 4. Clean unknown/empty string types preserved without silent coercion on PUT omitting type
	// (and omitted from audit detail); non-string types and legacy pwd are rejected with zero write.
	seedRawConfigRow(t, db, "config_items", "legacy-bool", map[string]any{
		"paramsId": "legacy-bool", "id": "legacy-bool", "confId": label.ID, "labelId": label.ID, "appId": appID,
		"key": "FLAG_BOOL", "name": "旧布尔项", "type": "boolean", "sensitive": false, "value": "true",
	})
	seedRawConfigRow(t, db, "config_items", "legacy-empty-type", map[string]any{
		"paramsId": "legacy-empty-type", "id": "legacy-empty-type", "confId": label.ID, "labelId": label.ID, "appId": appID,
		"key": "EMPTY_STR_TYPE", "name": "空串类型项", "type": "", "sensitive": false, "value": "x",
	})
	for _, tc := range []struct {
		id       string
		key      string
		wantType any
	}{
		{"legacy-bool", "FLAG_BOOL", "boolean"},
		{"legacy-empty-type", "EMPTY_STR_TYPE", ""},
	} {
		var saved nativeItemResp
		doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+tc.id, map[string]any{
			"labelId": label.ID, "key": tc.key, "sensitive": false, "value": "edited", "description": "不改未知类型",
		}, http.StatusOK, &saved)
		if saved.Type != tc.wantType {
			t.Fatalf("PUT %s coerced type to %#v, want preserved %#v", tc.id, saved.Type, tc.wantType)
		}
		var hasAuditType bool
		if err := h.DB.QueryRow(`SELECT coalesce(bool_or(detail ? 'type'),false) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='config.item.save'`, h.EnvID, tc.id).Scan(&hasAuditType); err != nil || hasAuditType {
			t.Fatalf("unknown string type for %s should not be copied into audit detail (hasAuditType=%t err=%v)", tc.id, hasAuditType, err)
		}
	}

	// 5. Untouched historical untyped V1 row & native default-label item remain excluded from candidates.
	seedRawConfigRow(t, db, "config_items", "historical-untyped-v1", map[string]any{
		"paramsId": "historical-untyped-v1", "id": "historical-untyped-v1", "confId": label.ID, "labelId": label.ID, "appId": appID,
		"key": "HIST_UNTYPED", "sensitive": false, "value": "old-v1",
	})
	var defaultLabelItem nativeItemResp
	doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
		"labelId": "", "key": "DEFAULT_LBL_KEY", "sensitive": false, "value": "v-default",
	}, http.StatusCreated, &defaultLabelItem)
	if defaultLabelItem.LabelID != "default" || defaultLabelItem.Name != "DEFAULT_LBL_KEY" || defaultLabelItem.Type != "string" {
		t.Fatalf("default-label create mismatch: %+v", defaultLabelItem)
	}

	var allCand configcenter.ConfigItemCandidateListResponse
	rawAll, _ := doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?limit=200", http.StatusOK, &allCand)
	if strings.Contains(string(rawAll), secVal1) || strings.Contains(string(rawAll), switchSecret) {
		t.Fatalf("candidates leaked secret: %s", string(rawAll))
	}
	if len(allCand.Items) != 1 || allCand.Items[0].ID != ord.ID {
		t.Fatalf("expected ONLY switched-back ordinary item %s in candidates, got %+v", ord.ID, allCand.Items)
	}
	// Verify historical untyped row was NOT touched in DB.
	var histUntypedHasType bool
	if err := db.QueryRow(`SELECT payload ? 'type' OR payload ? 'name' FROM config_items WHERE id='historical-untyped-v1'`).Scan(&histUntypedHasType); err != nil || histUntypedHasType {
		t.Fatalf("historical untyped row was modified unexpectedly: hasType=%t err=%v", histUntypedHasType, err)
	}

	// 6. Explicitly editing a bare pre-existing ordinary row fills name/type on new revision without altering existing history.
	if _, err := db.Exec(`INSERT INTO config_item_histories(project_id,conf_id,environment,tag,revision,body,actor)
 VALUES($1,'historical-untyped-v1',$1,$2,1,'{"key":"HIST_UNTYPED","value":"old-v1","sensitive":false}'::jsonb,'seed')`, h.EnvID, label.ID); err != nil {
		t.Fatal(err)
	}
	var promoted nativeItemResp
	doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/historical-untyped-v1", map[string]any{
		"labelId": label.ID, "key": "HIST_UNTYPED", "sensitive": false, "value": "edited-v2",
	}, http.StatusOK, &promoted)
	if promoted.Name != "HIST_UNTYPED" || promoted.Type != "string" {
		t.Fatalf("edited bare ordinary row metadata mismatch: %+v", promoted)
	}
	var rev1Value string
	var rev1HasType bool
	if err := db.QueryRow(`SELECT body->>'value', body ? 'type' FROM config_item_histories WHERE project_id=$1 AND conf_id='historical-untyped-v1' AND revision=1`, h.EnvID).Scan(&rev1Value, &rev1HasType); err != nil || rev1Value != "old-v1" || rev1HasType {
		t.Fatalf("revision 1 was rewritten: value=%q hasType=%t err=%v", rev1Value, rev1HasType, err)
	}
}

// TestNativeConfigItemLegacyNullPwdAndStructuredTypeProtectionPostgres covers the
// three #123 e1590 review boundaries:
//  1. explicit JSON null type is distinguished from a missing type key (never coerced to string);
//  2. legacy type=pwd missing sensitive is masked on list/history and rejected on V1 PUT with zero write;
//  3. non-string types (object/array/number/boolean) and non-boolean sensitive flags never leak
//     into list/history/response/audit and are rejected on V1 PUT with zero write and intact V1 history.
func TestNativeConfigItemLegacyNullPwdAndStructuredTypeProtectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	db, appID := env.DB, env.LegacyAppID()

	var label struct{ ID string }
	doItemJSON(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/config-center/labels", map[string]any{
		"name": "r2-guard-label", "environment": "staging",
	}, http.StatusCreated, &label)

	seedWithRev1 := func(t *testing.T, id string, doc map[string]any) string {
		t.Helper()
		seedRawConfigRow(t, db, "config_items", id, doc)
		var initial string
		if err := db.QueryRow(`INSERT INTO config_item_histories(project_id,conf_id,environment,tag,revision,body,actor)
 SELECT $1,id,$1,$3,1,payload,'seed' FROM config_items WHERE id=$2 RETURNING body::text`, h.EnvID, id, label.ID).Scan(&initial); err != nil {
			t.Fatal(err)
		}
		return initial
	}

	assertZeroChangeAfterReject := func(t *testing.T, id, initialRev1, wantTypeJSON, noEcho string) {
		t.Helper()
		var gotType, rev1Body string
		var revCount, auditEvents int
		var auditMatch bool
		if err := db.QueryRow(`SELECT coalesce((i.payload->'type')::text,'absent'), h1.body::text,
 (SELECT count(*) FROM config_item_histories h WHERE h.project_id=$1 AND h.conf_id=i.id)
 FROM config_items i JOIN config_item_histories h1 ON h1.project_id=$1 AND h1.conf_id=i.id AND h1.revision=1
 WHERE i.id=$2`, h.EnvID, id).Scan(&gotType, &rev1Body, &revCount); err != nil {
			t.Fatal(err)
		}
		if gotType != wantTypeJSON || rev1Body != initialRev1 || revCount != 1 {
			t.Fatalf("%s mutated after reject: type=%s(want %s) revCount=%d rev1Same=%t", id, gotType, wantTypeJSON, revCount, rev1Body == initialRev1)
		}
		if err := h.DB.QueryRow(`SELECT count(*), coalesce(bool_or(strpos(detail::text,$3)>0),false)
 FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='config.item.save'`, h.EnvID, id, noEcho).Scan(&auditEvents, &auditMatch); err != nil {
			t.Fatal(err)
		}
		if auditEvents != 0 || auditMatch {
			t.Fatalf("%s left save audit after reject: events=%d match=%t", id, auditEvents, auditMatch)
		}
		var cand configcenter.ConfigItemCandidateListResponse
		doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q="+url.QueryEscape(id), http.StatusOK, &cand)
		if len(cand.Items) != 0 {
			t.Fatalf("%s must remain excluded from candidates, got %+v", id, cand.Items)
		}
	}

	// 1. Explicit JSON null vs truly missing type key.
	t.Run("explicitNullTypeRejectedWhileMissingKeyDefaults", func(t *testing.T) {
		nullID := "r2-explicit-null"
		nullRev1 := seedWithRev1(t, nullID, map[string]any{
			"id": nullID, "paramsId": nullID, "appId": appID, "confId": label.ID, "labelId": label.ID,
			"key": nullID, "name": nullID, "type": nil, "sensitive": false, "value": "v1-null",
		})
		assertItemG05Error(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+nullID, map[string]any{
			"labelId": label.ID, "key": nullID, "sensitive": false, "value": "v2-null", "secretValue": "", "description": "edited",
		}, "", "type")
		assertZeroChangeAfterReject(t, nullID, nullRev1, "null", "v2-null")

		missingID := "r2-missing-type"
		missingRev1 := seedWithRev1(t, missingID, map[string]any{
			"id": missingID, "paramsId": missingID, "appId": appID, "confId": label.ID, "labelId": label.ID,
			"key": missingID, "name": missingID, "sensitive": false, "value": "v1-missing",
		})
		var saved nativeItemResp
		doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+missingID, map[string]any{
			"labelId": label.ID, "key": missingID, "sensitive": false, "value": "v2-missing", "secretValue": "", "description": "edited",
		}, http.StatusOK, &saved)
		if saved.Type != "string" {
			t.Fatalf("missing-key edit type = %#v, want string", saved.Type)
		}
		var rev1After string
		var revCount int
		if err := db.QueryRow(`SELECT h1.body::text, (SELECT count(*) FROM config_item_histories WHERE project_id=$1 AND conf_id=$2)
 FROM config_item_histories h1 WHERE h1.project_id=$1 AND h1.conf_id=$2 AND h1.revision=1`, h.EnvID, missingID).Scan(&rev1After, &revCount); err != nil {
			t.Fatal(err)
		}
		if rev1After != missingRev1 || revCount != 2 {
			t.Fatalf("missing-key history mismatch: revCount=%d rev1Same=%t", revCount, rev1After == missingRev1)
		}
		var cand configcenter.ConfigItemCandidateListResponse
		doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(label.ID)+"&q="+url.QueryEscape(missingID), http.StatusOK, &cand)
		if len(cand.Items) != 1 || cand.Items[0].ID != missingID || cand.Items[0].Type != "string" {
			t.Fatalf("missing-key item should become eligible after edit: %+v", cand.Items)
		}
	})

	// 2. Legacy type=pwd without sensitive flag: masked in list & history, rejected on V1 PUT (omit sensitive, sensitive=false, explicit type=string).
	for _, tc := range []struct {
		name string
		put  map[string]any
	}{
		{"pwdOmitSensitive", map[string]any{"labelId": label.ID, "key": "r2-pwd-omit", "value": "marker-new-pwd-omit", "secretValue": "", "description": "edited"}},
		{"pwdFormSensitiveFalse", map[string]any{"labelId": label.ID, "key": "r2-pwd-form", "sensitive": false, "value": "marker-new-pwd-form", "secretValue": "", "description": "edited"}},
		{"pwdExplicitStringType", map[string]any{"labelId": label.ID, "key": "r2-pwd-retype", "sensitive": false, "type": "string", "value": "marker-new-pwd-retype"}},
	} {
		t.Run("legacyPwd/"+tc.name, func(t *testing.T) {
			id := tc.put["key"].(string)
			oldSecret := "marker-old-" + tc.name
			newSecret := tc.put["value"].(string)
			rev1 := seedWithRev1(t, id, map[string]any{
				"paramsId": id, "confId": label.ID, "key": id, "name": id, "type": "PWD", "value": encryptedPrefix + oldSecret,
			})
			// Initial list and history MUST mask legacy pwd ciphertext and mark sensitive=true.
			rawList := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"?labelId="+url.QueryEscape(label.ID), nil, http.StatusOK, nil)
			if strings.Contains(string(rawList), oldSecret) {
				t.Fatalf("GET /items leaked legacy pwd ciphertext for %s", id)
			}
			var listed struct {
				Items []nativeItemResp `json:"items"`
			}
			_ = json.Unmarshal(rawList, &listed)
			var gotItem *nativeItemResp
			for i := range listed.Items {
				if listed.Items[i].ID == id {
					gotItem = &listed.Items[i]
					break
				}
			}
			if gotItem == nil || !gotItem.Sensitive || !gotItem.HasValue || gotItem.Value != "" {
				t.Fatalf("GET /items did not protect legacy pwd %s: %+v", id, gotItem)
			}
			rawHist := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"/"+id+"/history", nil, http.StatusOK, nil)
			if strings.Contains(string(rawHist), oldSecret) || !strings.Contains(string(rawHist), "已设置") {
				t.Fatalf("GET /history did not mask legacy pwd %s", id)
			}

			// PUT must reject 422 with zero echo, zero DB mutation, zero new history, zero save audit.
			assertItemG05Error(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+id, tc.put, newSecret, "type")
			assertZeroChangeAfterReject(t, id, rev1, `"PWD"`, newSecret)

			// Re-check list & history after reject: neither old nor new marker appears.
			rawListAfter := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"?labelId="+url.QueryEscape(label.ID), nil, http.StatusOK, nil)
			rawHistAfter := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"/"+id+"/history", nil, http.StatusOK, nil)
			if strings.Contains(string(rawListAfter), oldSecret) || strings.Contains(string(rawListAfter), newSecret) ||
				strings.Contains(string(rawHistAfter), oldSecret) || strings.Contains(string(rawHistAfter), newSecret) {
				t.Fatalf("post-reject list/history leaked marker for %s", id)
			}
		})
	}

	// 3. Structured/non-string type (object/array/number/boolean) and non-boolean sensitive flag.
	for _, tc := range []struct {
		id       string
		docType  any
		wantJSON string
		marker   string
	}{
		{"r2-type-object", map[string]any{"note": "marker-obj-type"}, `{"note": "marker-obj-type"}`, "marker-obj-type"},
		{"r2-type-array", []any{"marker-arr-type"}, `["marker-arr-type"]`, "marker-arr-type"},
		{"r2-type-number", 123, `123`, "marker-num-body"},
		{"r2-type-bool", true, `true`, "marker-bool-body"},
	} {
		t.Run("nonStringType/"+tc.id, func(t *testing.T) {
			rev1 := seedWithRev1(t, tc.id, map[string]any{
				"paramsId": tc.id, "confId": label.ID, "key": tc.id, "name": tc.id, "type": tc.docType, "value": "ordinary-v1",
			})
			rawList := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"?labelId="+url.QueryEscape(label.ID), nil, http.StatusOK, nil)
			rawHist := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"/"+tc.id+"/history", nil, http.StatusOK, nil)
			if strings.Contains(string(rawList), tc.marker) || strings.Contains(string(rawHist), tc.marker) {
				t.Fatalf("list/history leaked non-string type marker for %s", tc.id)
			}
			assertItemG05Error(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+tc.id, map[string]any{
				"labelId": label.ID, "key": tc.id, "sensitive": false, "value": tc.marker, "secretValue": "", "description": "edited",
			}, tc.marker, "type")
			assertZeroChangeAfterReject(t, tc.id, rev1, tc.wantJSON, tc.marker)
		})
	}

	t.Run("nonBooleanSensitiveRejectedAndMasked", func(t *testing.T) {
		id := "r2-bad-sens-flag"
		secret := "marker-bad-sens-secret"
		rev1 := seedWithRev1(t, id, map[string]any{
			"id": id, "paramsId": id, "appId": appID, "confId": label.ID, "labelId": label.ID,
			"key": id, "name": id, "type": "string", "sensitive": "true", "value": secret,
		})
		rawList := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"?labelId="+url.QueryEscape(label.ID), nil, http.StatusOK, nil)
		rawHist := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"/"+id+"/history", nil, http.StatusOK, nil)
		if strings.Contains(string(rawList), secret) || strings.Contains(string(rawHist), secret) {
			t.Fatalf("list/history leaked value for non-boolean sensitive row %s", id)
		}
		assertItemG05Error(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+id, map[string]any{
			"labelId": label.ID, "key": id, "sensitive": false, "value": "overwrite-attempt",
		}, "overwrite-attempt", "sensitive")
		assertZeroChangeAfterReject(t, id, rev1, `"string"`, "overwrite-attempt")
	})
}

// TestNativeConfigItemInconsistentSensitiveAndParentHistoryProtectionPostgres verifies
// unified read/write sensitivity consistency (#123 e1605):
//   - native sensitive blank edit retains sealed ciphertext;
//   - inconsistent legacy sensitive/sealed rows (secretEncB64 with missing/false sensitive,
//     secretValue field, pwd+sensitive:true with empty/null secretEncB64 and non-empty value,
//     or ordinary PUT against a sealed row) are rejected 422 with zero row/history/audit mutation;
//   - untyped baseline-shaped history entries inherit masking when the current item is sensitive
//     (such as legacy type=pwd) while ordinary item history remains readable and DB history untouched.
func TestNativeConfigItemInconsistentSensitiveAndParentHistoryProtectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	db, appID := env.DB, env.LegacyAppID()

	var label struct{ ID string }
	doItemJSON(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/config-center/labels", map[string]any{
		"name": "r3-unified-label", "environment": "staging",
	}, http.StatusCreated, &label)

	snapshotRow := func(t *testing.T, id string) (string, string, int, int) {
		t.Helper()
		var rowMD5, secretMD5 string
		var histCnt, auditCnt int
		if err := db.QueryRow(`SELECT md5(payload::text), md5(coalesce(payload->>'secretEncB64', payload->>'secretValue', payload->>'value', '')),
 (SELECT count(*) FROM config_item_histories WHERE project_id=$2 AND conf_id=$1)
 FROM config_items WHERE id=$1`, id, h.EnvID).Scan(&rowMD5, &secretMD5, &histCnt); err != nil {
			t.Fatal(err)
		}
		if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='config.item.save'`, h.EnvID, id).Scan(&auditCnt); err != nil {
			t.Fatal(err)
		}
		return rowMD5, secretMD5, histCnt, auditCnt
	}

	// 1. Native blank sensitive edit succeeds and preserves ciphertext; inconsistent sealed/secretValue rows reject 422 with zero mutation.
	for _, tc := range []struct {
		name     string
		sqlPatch string
		putBody  map[string]any
		wantCode int
	}{
		{
			name:     "nativeBlankPreserves",
			sqlPatch: "payload",
			putBody:  map[string]any{"labelId": label.ID, "key": "nativeBlankPreserves", "sensitive": true, "secretValue": "", "value": "", "description": "desc-only"},
			wantCode: http.StatusOK,
		},
		{
			name:     "encWithoutFlagsBlank",
			sqlPatch: "payload-'type'-'sensitive'",
			putBody:  map[string]any{"labelId": label.ID, "key": "encWithoutFlagsBlank", "sensitive": true, "secretValue": "", "value": "", "description": "desc-only"},
			wantCode: http.StatusUnprocessableEntity,
		},
		{
			name:     "encWithSensitiveFalseBlank",
			sqlPatch: "(payload-'type') || jsonb_build_object('sensitive',false)",
			putBody:  map[string]any{"labelId": label.ID, "key": "encWithSensitiveFalseBlank", "sensitive": true, "secretValue": "", "value": "", "description": "desc-only"},
			wantCode: http.StatusUnprocessableEntity,
		},
		{
			name:     "legacySecretValueFieldBlank",
			sqlPatch: "(payload-'type'-'secretEncB64') || jsonb_build_object('secretValue','r3-legacy-secret-field')",
			putBody:  map[string]any{"labelId": label.ID, "key": "legacySecretValueFieldBlank", "sensitive": true, "secretValue": "", "value": "", "description": "desc-only"},
			wantCode: http.StatusUnprocessableEntity,
		},
		{
			name:     "encWithoutFlagsOrdinaryPut",
			sqlPatch: "payload-'type'-'sensitive'",
			putBody:  map[string]any{"labelId": label.ID, "key": "encWithoutFlagsOrdinaryPut", "sensitive": false, "secretValue": "", "value": "overwrite-plain", "description": "downgrade"},
			wantCode: http.StatusUnprocessableEntity,
		},
	} {
		t.Run("sensitiveMatrix/"+tc.name, func(t *testing.T) {
			var created nativeItemResp
			doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
				"labelId": label.ID, "key": tc.name, "sensitive": true, "secretValue": "r3-sealed-marker-" + tc.name,
			}, http.StatusCreated, &created)
			if _, err := db.Exec("UPDATE config_items SET payload="+tc.sqlPatch+" WHERE id=$1", created.ID); err != nil {
				t.Fatal(err)
			}
			// GET /items must mark all of them as sensitive with hasValue=true and never leak secret markers.
			var listResp struct {
				Items []nativeItemResp `json:"items"`
			}
			rawList := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"?labelId="+url.QueryEscape(label.ID), nil, http.StatusOK, &listResp)
			if strings.Contains(string(rawList), "r3-sealed-marker-") || strings.Contains(string(rawList), "r3-legacy-secret-field") {
				t.Fatalf("GET /items leaked secret marker for %s", tc.name)
			}
			found := false
			for _, it := range listResp.Items {
				if it.ID == created.ID {
					found = it.Sensitive && it.HasValue && it.Value == ""
				}
			}
			if !found {
				t.Fatalf("GET /items did not mark %s as protected set sensitive item", tc.name)
			}

			rowBefore, secBefore, histBefore, auditBefore := snapshotRow(t, created.ID)
			if tc.wantCode == http.StatusOK {
				doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+created.ID, tc.putBody, http.StatusOK, nil)
				_, secAfter, histAfter, auditAfter := snapshotRow(t, created.ID)
				if secBefore != secAfter || histAfter != histBefore+1 || auditAfter != auditBefore+1 {
					t.Fatalf("%s native blank edit failed: secSame=%t hist=%d->%d audit=%d->%d", tc.name, secBefore == secAfter, histBefore, histAfter, auditBefore, auditAfter)
				}
			} else {
				assertItemG05Error(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+created.ID, tc.putBody, "r3-legacy-secret-field", "type")
				rowAfter, secAfter, histAfter, auditAfter := snapshotRow(t, created.ID)
				if rowBefore != rowAfter || secBefore != secAfter || histBefore != histAfter || auditBefore != auditAfter {
					t.Fatalf("%s rejected edit mutated state: rowSame=%t secSame=%t hist=%d->%d audit=%d->%d",
						tc.name, rowBefore == rowAfter, secBefore == secAfter, histBefore, histAfter, auditBefore, auditAfter)
				}
			}
		})
	}

	// 2. Legacy pwd + sensitive=true with empty or null secretEncB64 and non-empty value -> rejected 422, zero mutation.
	for _, slot := range []struct {
		name string
		val  any
	}{
		{"emptySecretSlot", ""},
		{"nullSecretSlot", nil},
	} {
		t.Run("pwdEmptyOrNullSlot/"+slot.name, func(t *testing.T) {
			id := "r3-" + slot.name
			const marker = "r3-pwd-slot-stored-value"
			seedRawConfigRow(t, db, "config_items", id, map[string]any{
				"paramsId": id, "id": id, "appId": appID, "confId": label.ID, "labelId": label.ID,
				"key": id, "name": id, "type": "pwd", "sensitive": true, "secretEncB64": slot.val, "value": marker,
			})
			if _, err := db.Exec(`INSERT INTO config_item_histories(project_id,conf_id,environment,tag,revision,body,actor)
 VALUES($1,$2,$1,$3,1,jsonb_build_object('key',$2::text,'description','','sensitive',false,'value',$4::text),'seed')`, h.EnvID, id, label.ID, marker); err != nil {
				t.Fatal(err)
			}
			rowBefore, secBefore, histBefore, auditBefore := snapshotRow(t, id)
			assertItemG05Error(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+id, map[string]any{
				"labelId": label.ID, "key": id, "sensitive": true, "secretValue": "", "value": "", "description": "desc-only",
			}, marker, "type")
			rowAfter, secAfter, histAfter, auditAfter := snapshotRow(t, id)
			if rowBefore != rowAfter || secBefore != secAfter || histBefore != histAfter || auditBefore != auditAfter {
				t.Fatalf("%s mutated state after 422 reject", slot.name)
			}
		})
	}

	// 3. Baseline-shaped untyped history (no "type", sensitive=false) paired with legacy pwd vs ordinary current item,
	// including post-DELETE lifecycle protection (#123 e1620): deleting a parent row must never expose untyped history,
	// while keeping stored config_item_histories rows immutable.
	for _, tc := range []struct {
		name              string
		doc               map[string]any
		histType          string
		wantVisibleBefore bool
	}{
		{
			name: "legacyPwdParentMasksUntypedHistoryBeforeAndAfterDelete",
			doc: map[string]any{
				"paramsId": "r3-hist-pwd", "key": "r3-hist-pwd", "appId": appID, "confId": label.ID,
				"type": "pwd", "value": "r3-hist-marker-pwd",
			},
			wantVisibleBefore: false,
		},
		{
			name: "typedPwdHistoryMaskedBeforeAndAfterDelete",
			doc: map[string]any{
				"paramsId": "r3-hist-typed-pwd", "key": "r3-hist-typed-pwd", "appId": appID, "confId": label.ID,
				"type": "pwd", "value": "r3-hist-marker-typed-pwd",
			},
			histType:          "pwd",
			wantVisibleBefore: false,
		},
		{
			name: "ordinaryParentReadableWhileActiveAndConservativeAfterDelete",
			doc: map[string]any{
				"paramsId": "r3-hist-ord", "key": "r3-hist-ord", "appId": appID, "confId": label.ID,
				"type": "string", "sensitive": false, "value": "r3-hist-marker-ord",
			},
			wantVisibleBefore: true,
		},
	} {
		t.Run("parentHistory/"+tc.name, func(t *testing.T) {
			id := tc.doc["paramsId"].(string)
			marker := tc.doc["value"].(string)
			seedRawConfigRow(t, db, "config_items", id, tc.doc)
			histDoc := map[string]any{"key": id, "description": "", "sensitive": false, "value": marker}
			if tc.histType != "" {
				histDoc["type"] = tc.histType
			}
			histBytes, err := json.Marshal(histDoc)
			if err != nil {
				t.Fatal(err)
			}
			var histBefore string
			if err := db.QueryRow(`INSERT INTO config_item_histories(project_id,conf_id,environment,tag,revision,body,actor)
 VALUES($1,$2,$1,$3,1,$4::jsonb,'seed') RETURNING md5(body::text)`,
				h.EnvID, id, label.ID, string(histBytes)).Scan(&histBefore); err != nil {
				t.Fatal(err)
			}
			rawHist := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"/"+id+"/history", nil, http.StatusOK, nil)
			if visible := strings.Contains(string(rawHist), marker); visible != tc.wantVisibleBefore {
				t.Fatalf("%s before-delete history marker visible=%t, want %t", tc.name, visible, tc.wantVisibleBefore)
			}
			doItemJSON(t, h, http.MethodDelete, itemPath(h.EnvID)+"/"+id, nil, http.StatusOK, nil)
			rawHistAfter := doItemJSON(t, h, http.MethodGet, itemPath(h.EnvID)+"/"+id+"/history", nil, http.StatusOK, nil)
			if strings.Contains(string(rawHistAfter), marker) {
				t.Fatalf("%s post-delete history leaked marker", tc.name)
			}
			var parentGone bool
			var histAfter string
			if err := db.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM config_items WHERE id=$2), md5(body::text)
 FROM config_item_histories WHERE project_id=$1 AND conf_id=$2 AND revision=1`, h.EnvID, id).Scan(&parentGone, &histAfter); err != nil {
				t.Fatal(err)
			}
			if !parentGone || histBefore != histAfter {
				t.Fatalf("%s post-delete state mismatch: parentGone=%t histUnchanged=%t", tc.name, parentGone, histBefore == histAfter)
			}
		})
	}
}

// TestNativeConfigItemCrossEnvAndRBACIsolationPostgres verifies strict environment,
// cross-app/cross-env label, and RBAC boundaries for native item writes and candidate reads.
func TestNativeConfigItemCrossEnvAndRBACIsolationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	dbA, appA := envA.DB, envA.LegacyAppID()

	var other struct{ ID string }
	doItemJSON(t, h, http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name": "native-iso-" + store.UID()[:8], "class": "staging", "stageRoot": t.TempDir(),
	}, http.StatusCreated, &other)
	envB, err := h.Server.OpenEnvironment(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Create valid label & native item in EnvA.
	var lblA struct{ ID string }
	doItemJSON(t, h, http.MethodPost, "/api/v1/environments/"+h.EnvID+"/config-center/labels", map[string]any{"name": "envA-lbl"}, http.StatusCreated, &lblA)
	var itemA nativeItemResp
	doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
		"labelId": lblA.ID, "key": "ENV_A_ONLY", "sensitive": false, "value": "a-val",
	}, http.StatusCreated, &itemA)

	// Cross-env isolation: EnvB candidates & items do not see EnvA's item, and PUT to EnvB returns 404 with zero write.
	var candB configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(other.ID), http.StatusOK, &candB)
	if len(candB.Items) != 0 {
		t.Fatalf("EnvB candidates saw EnvA item: %+v", candB.Items)
	}
	doItemJSON(t, h, http.MethodPut, itemPath(other.ID)+"/"+itemA.ID, map[string]any{
		"labelId": lblA.ID, "key": "ENV_A_ONLY", "sensitive": false, "value": "spoof",
	}, http.StatusNotFound, nil)
	var bCount int
	if err := envB.DB.QueryRow(`SELECT count(*) FROM config_items`).Scan(&bCount); err != nil || bCount != 0 {
		t.Fatalf("cross-env PUT wrote into EnvB: count=%d err=%v", bCount, err)
	}

	// Cross-env label & cross-app label in EnvA DB are rejected 404 on POST and PUT.
	seedRawConfigRow(t, dbA, "config_labels", "lbl-cross-env", map[string]any{
		"confId": "lbl-cross-env", "appId": appA, "envId": other.ID, "name": "错环境标签",
	})
	seedRawConfigRow(t, dbA, "config_labels", "lbl-cross-app", map[string]any{
		"confId": "lbl-cross-app", "appId": "foreign-app", "name": "错应用标签",
	})
	for _, badLbl := range []string{"lbl-cross-env", "lbl-cross-app"} {
		doItemJSON(t, h, http.MethodPost, itemPath(h.EnvID), map[string]any{
			"labelId": badLbl, "key": "REJECTED_LBL", "sensitive": false, "value": "x",
		}, http.StatusNotFound, nil)
		doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/"+itemA.ID, map[string]any{
			"labelId": badLbl, "key": "ENV_A_ONLY", "sensitive": false, "value": "x",
		}, http.StatusNotFound, nil)
	}
	// Item already attached to a cross-env label cannot be edited via omitted-label PUT.
	seedRawConfigRow(t, dbA, "config_items", "itm-on-cross-env-lbl", map[string]any{
		"paramsId": "itm-on-cross-env-lbl", "id": "itm-on-cross-env-lbl", "confId": "lbl-cross-env", "labelId": "lbl-cross-env",
		"appId": appA, "key": "X", "name": "X", "type": "string", "sensitive": false, "value": "v",
	})
	doItemJSON(t, h, http.MethodPut, itemPath(h.EnvID)+"/itm-on-cross-env-lbl", map[string]any{
		"key": "X", "sensitive": false, "value": "v2",
	}, http.StatusNotFound, nil)

	// RBAC: anon 401, outsider 404, viewer 403 write / 200 read+candidates, operator 201/200 write / 403 reveal.
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	doItemJSON(t, &anon, http.MethodPost, itemPath(h.EnvID), map[string]any{"labelId": lblA.ID, "key": "ANON", "value": "v"}, http.StatusUnauthorized, nil)
	doCandidateGET(t, &anon, itemCandidatesURL(h.EnvID), http.StatusUnauthorized, nil)

	outsider, _ := loginCandidateUser(t, h, "nat_out_"+store.UID()[:6])
	doItemJSON(t, outsider, http.MethodPost, itemPath(h.EnvID), map[string]any{"labelId": lblA.ID, "key": "OUT", "value": "v"}, http.StatusNotFound, nil)
	doCandidateGET(t, outsider, itemCandidatesURL(h.EnvID), http.StatusNotFound, nil)

	viewer, viewerID := loginCandidateUser(t, h, "nat_view_"+store.UID()[:6])
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+viewerID, map[string]string{"role": "viewer"}, http.StatusOK, nil)
	doItemJSON(t, viewer, http.MethodPost, itemPath(h.EnvID), map[string]any{"labelId": lblA.ID, "key": "VIEW_DENY", "value": "v"}, http.StatusForbidden, nil)
	doItemJSON(t, viewer, http.MethodPut, itemPath(h.EnvID)+"/"+itemA.ID, map[string]any{"labelId": lblA.ID, "key": "ENV_A_ONLY", "value": "v"}, http.StatusForbidden, nil)
	var viewerCand configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, viewer, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(lblA.ID), http.StatusOK, &viewerCand)
	if len(viewerCand.Items) != 1 || viewerCand.Items[0].ID != itemA.ID {
		t.Fatalf("viewer candidates mismatch: %+v", viewerCand.Items)
	}

	operator, opID := loginCandidateUser(t, h, "nat_op_"+store.UID()[:6])
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+opID, map[string]string{"role": "operator"}, http.StatusOK, nil)
	var opItem nativeItemResp
	doItemJSON(t, operator, http.MethodPost, itemPath(h.EnvID), map[string]any{
		"labelId": lblA.ID, "key": "OP_CREATED", "sensitive": false, "value": "op-val",
	}, http.StatusCreated, &opItem)
	if opItem.Name != "OP_CREATED" || opItem.Type != "string" {
		t.Fatalf("operator create mismatch: %+v", opItem)
	}
	var opCand configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, operator, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(lblA.ID)+"&q=OP_CREATED", http.StatusOK, &opCand)
	if len(opCand.Items) != 1 || opCand.Items[0].ID != opItem.ID {
		t.Fatalf("operator item missing from candidates: %+v", opCand.Items)
	}
	doItemJSON(t, operator, http.MethodPost, itemPath(h.EnvID)+"/"+opItem.ID+"/reveal", map[string]any{}, http.StatusForbidden, nil)
}
