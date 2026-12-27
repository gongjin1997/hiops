package configcenter_test

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func labelCandidatesURL(env string) string {
	return "/api/v1/environments/" + env + "/config-center/labels/candidates"
}

func itemCandidatesURL(env string) string {
	return "/api/v1/environments/" + env + "/config-center/items/candidates"
}

func doCandidateGET(t *testing.T, h *sampleproduct.ClusterHarness, path string, wantStatus int, out any) ([]byte, http.Header) {
	t.Helper()
	resp := h.DoRaw(http.MethodGet, path, nil, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response %s: %v", path, err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("GET %s returned %d, want %d; body=%s", path, resp.StatusCode, wantStatus, string(raw))
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("unmarshal %s: %v; body=%s", path, err, string(raw))
		}
	}
	return raw, resp.Header
}

func assertG05FieldErrors(t *testing.T, h *sampleproduct.ClusterHarness, path string, noEcho string, wantFields ...string) {
	t.Helper()
	raw, _ := doCandidateGET(t, h, path, http.StatusUnprocessableEntity, nil)
	if noEcho != "" && strings.Contains(string(raw), noEcho) {
		t.Fatalf("GET %s echoed raw input %q in error body: %s", path, noEcho, string(raw))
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
		t.Fatalf("decode G05 error %s: %v", path, err)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) == 0 {
		t.Fatalf("GET %s want VALIDATION_FAILED with details.fields, got %s", path, string(raw))
	}
	got := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		if strings.TrimSpace(f.Message) == "" {
			t.Fatalf("GET %s returned empty message for field %q", path, f.Field)
		}
		got = append(got, f.Field)
	}
	for _, want := range wantFields {
		if !slices.Contains(got, want) {
			t.Fatalf("GET %s missing G05 field %q in %v (body=%s)", path, want, got, string(raw))
		}
	}
}

func seedRawConfigRow(t *testing.T, db *sql.DB, table, id string, payload map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO `+table+`(id,payload) VALUES($1,$2::jsonb)`, id, string(raw)); err != nil {
		t.Fatalf("insert %s %s: %v", table, id, err)
	}
}

func loginCandidateUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var person struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{"username": username, "name": username}, http.StatusCreated, &person)
	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil
	doLogin := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{"username": username, "password": pass}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = cookie
			case httpx.CSRFCookieName:
				member.CSRFCookie = cookie
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("login %s failed with status %d", username, res.StatusCode)
		}
	}
	doLogin(person.TemporaryPassword)
	permanent := "CandUser9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

// TestConfigCenterCandidatesOpenAPI verifies both G03 candidate routes, their
// permission/scope metadata, query parameters, safe response schemas (no value/secret),
// and retention of existing config-center list endpoints.
func TestConfigCenterCandidatesOpenAPI(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	for _, tc := range []struct {
		path      string
		opID      string
		schemaRef string
		params    []string
	}{
		{
			path:      "/environments/{environment}/config-center/labels/candidates",
			opID:      "listConfigCenterLabelCandidates",
			schemaRef: "#/components/schemas/ConfigLabelCandidateListResponse",
			params:    []string{"q", "limit", "cursor"},
		},
		{
			path:      "/environments/{environment}/config-center/items/candidates",
			opID:      "listConfigCenterItemCandidates",
			schemaRef: "#/components/schemas/ConfigItemCandidateListResponse",
			params:    []string{"labelId", "q", "limit", "cursor"},
		},
	} {
		pathItem := doc.Paths[tc.path]
		if pathItem == nil {
			t.Fatalf("OpenAPI missing path %s", tc.path)
		}
		op, _ := pathItem["get"].(map[string]any)
		if op == nil {
			t.Fatalf("OpenAPI missing GET operation on %s", tc.path)
		}
		if op["operationId"] != tc.opID {
			t.Fatalf("GET %s operationId = %v, want %s", tc.path, op["operationId"], tc.opID)
		}
		if op["x-hiops-scope"] != "environment" || fmt.Sprint(op["x-hiops-permissions"]) != "[config.item:read]" {
			t.Fatalf("GET %s scope/permissions mismatch: scope=%v perms=%v", tc.path, op["x-hiops-scope"], op["x-hiops-permissions"])
		}
		rawParams, _ := op["parameters"].([]map[string]any)
		gotParams := make([]string, 0, len(rawParams))
		for _, p := range rawParams {
			if in, _ := p["in"].(string); in == "query" {
				if name, _ := p["name"].(string); name != "" {
					gotParams = append(gotParams, name)
				}
			}
		}
		for _, wantParam := range tc.params {
			if !slices.Contains(gotParams, wantParam) {
				t.Fatalf("GET %s missing query parameter %q, got %v", tc.path, wantParam, gotParams)
			}
		}
		responses, _ := op["responses"].(map[string]any)
		okResp, _ := responses["200"].(map[string]any)
		content, _ := okResp["content"].(map[string]any)
		appJSON, _ := content["application/json"].(map[string]any)
		schema, _ := appJSON["schema"].(map[string]any)
		if schema["$ref"] != tc.schemaRef {
			t.Fatalf("GET %s 200 schema $ref = %v, want %s", tc.path, schema["$ref"], tc.schemaRef)
		}
	}

	// Ensure candidate item schemas never declare value or secret fields.
	for _, name := range []string{"ConfigLabelCandidateItem", "ConfigItemCandidateItem"} {
		s, _ := doc.Components.Schemas[name].(map[string]any)
		if s == nil {
			t.Fatalf("OpenAPI missing schema %s", name)
		}
		props, _ := s["properties"].(map[string]any)
		for _, forbidden := range []string{"value", "secretValue", "secretEncB64", "body", "configs"} {
			if _, exists := props[forbidden]; exists {
				t.Fatalf("schema %s must not expose %q", name, forbidden)
			}
		}
	}

	// Existing list endpoints remain registered.
	for _, existing := range []string{"/environments/{environment}/config-center/labels", "/environments/{environment}/config-center/items"} {
		if doc.Paths[existing] == nil || doc.Paths[existing]["get"] == nil {
			t.Fatalf("existing endpoint GET %s missing from OpenAPI", existing)
		}
	}
}

// TestConfigCenterCandidatesOver200PaginationAndSearchPostgres verifies >200
// cursor pagination with zero duplication/skips, labelName->name precedence,
// literal q search without leaking config values, UpdateDeploymentConfigs ID
// compatibility, and complete list totals on real PG16.
func TestConfigCenterCandidatesOver200PaginationAndSearchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	db := env.DB
	appID := env.LegacyAppID()

	// Empty state returns non-null items:[] and empty nextCursor with Cache-Control: no-store.
	for _, path := range []string{labelCandidatesURL(h.EnvID), itemCandidatesURL(h.EnvID)} {
		raw, hdr := doCandidateGET(t, h, path, http.StatusOK, nil)
		if hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("GET %s Cache-Control = %q, want no-store", path, hdr.Get("Cache-Control"))
		}
		if !strings.Contains(string(raw), `"items":[]`) || !strings.Contains(string(raw), `"nextCursor":""`) {
			t.Fatalf("GET %s empty payload = %s", path, string(raw))
		}
	}

	// Seed 235 owned labels (>200 ceiling):
	// - label-001 has both labelName and name -> must display labelName
	// - label-002 has V1 name only (no labelName) -> must display name
	// - label-dup-a & label-dup-b share identical display name -> tie-breaker by id without duplicates
	// - label-pct has literal % and _ characters
	const totalLabels = 235
	wantLabelIDs := make(map[string]bool, totalLabels)
	seedRawConfigRow(t, db, "config_labels", "lbl-001", map[string]any{
		"confId": "lbl-001", "appId": appID, "labelName": "优先标签名", "name": "次选名称", "description": "首个标签说明",
		"body": map[string]any{"SECRET_IN_BODY": "never-leak-body-secret"},
	})
	wantLabelIDs["lbl-001"] = true
	seedRawConfigRow(t, db, "config_labels", "lbl-002", map[string]any{
		"confId": "lbl-002", "id": "lbl-002", "appId": appID, "name": "V1回退标签名", "attribute": "属性说明回退",
	})
	wantLabelIDs["lbl-002"] = true
	seedRawConfigRow(t, db, "config_labels", "lbl-dup-a", map[string]any{
		"confId": "lbl-dup-a", "appId": appID, "labelName": "同名标签", "description": "dup-a",
	})
	wantLabelIDs["lbl-dup-a"] = true
	seedRawConfigRow(t, db, "config_labels", "lbl-dup-b", map[string]any{
		"confId": "lbl-dup-b", "appId": appID, "labelName": "同名标签", "description": "dup-b",
	})
	wantLabelIDs["lbl-dup-b"] = true
	seedRawConfigRow(t, db, "config_labels", "lbl-pct", map[string]any{
		"confId": "lbl-pct", "appId": appID, "labelName": "字面100%_标签", "description": "literal-match",
	})
	wantLabelIDs["lbl-pct"] = true
	for i := 6; i <= totalLabels; i++ {
		id := fmt.Sprintf("lbl-%03d", i)
		seedRawConfigRow(t, db, "config_labels", id, map[string]any{
			"confId": id, "appId": appID, "labelName": fmt.Sprintf("应用标签-%03d", i), "description": fmt.Sprintf("说明-%03d", i),
		})
		wantLabelIDs[id] = true
	}

	// Seed 240 owned eligible items (>200 ceiling) across lbl-001 (120 items) and lbl-002 (120 items),
	// covering string/json/hosts types and identical item display names across labels, plus sentinel values.
	const totalItems = 240
	wantItemIDs := make(map[string]bool, totalItems)
	wantLbl1IDs := make(map[string]bool, 120)
	types := []string{"string", "json", "hosts"}
	for i := 1; i <= totalItems; i++ {
		id := fmt.Sprintf("itm-%03d", i)
		lblID := "lbl-001"
		if i > 120 {
			lblID = "lbl-002"
		} else {
			wantLbl1IDs[id] = true
		}
		name := fmt.Sprintf("配置参数-%03d", i)
		if i == 10 || i == 130 {
			name = "跨标签同名参数"
		}
		if i == 11 {
			name = "字面100%_参数"
		}
		row := map[string]any{
			"paramsId":    id,
			"confId":      lblID,
			"key":         fmt.Sprintf("CFG_KEY_%03d", i),
			"name":        name,
			"type":        types[i%len(types)],
			"value":       fmt.Sprintf("never-leak-plain-value-%03d", i),
			"description": fmt.Sprintf("参数说明-%03d", i),
		}
		// Mix explicit appId and legacy label-inherited (absent appId) ordinary items.
		if i%2 == 0 {
			row["appId"] = appID
			row["sensitive"] = false
		}
		seedRawConfigRow(t, db, "config_items", id, row)
		wantItemIDs[id] = true
	}

	// 1. Walk ALL 235 labels with default limit (20) -> 12 pages, zero duplicates/missing.
	seenLabels := map[string]configcenter.ConfigLabelCandidateItem{}
	cursor := ""
	pages := 0
	for {
		u := labelCandidatesURL(h.EnvID)
		if cursor != "" {
			u += "?cursor=" + url.QueryEscape(cursor)
		}
		var page configcenter.ConfigLabelCandidateListResponse
		raw, _ := doCandidateGET(t, h, u, http.StatusOK, &page)
		if strings.Contains(string(raw), "never-leak-body-secret") {
			t.Fatal("label candidates leaked label body")
		}
		if pages == 0 && len(page.Items) != 20 {
			t.Fatalf("default label page size = %d, want 20", len(page.Items))
		}
		for _, it := range page.Items {
			if _, dup := seenLabels[it.ID]; dup {
				t.Fatalf("duplicate label %q across pages", it.ID)
			}
			if it.Disabled || it.DisabledReason != "" {
				t.Fatalf("unexpected disabled label candidate: %+v", it)
			}
			seenLabels[it.ID] = it
		}
		pages++
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
		if pages > 20 {
			t.Fatal("label cursor loop did not terminate")
		}
	}
	if len(seenLabels) != totalLabels || pages != 12 {
		t.Fatalf("walked %d labels in %d pages, want %d in 12", len(seenLabels), pages, totalLabels)
	}
	if seenLabels["lbl-001"].Name != "优先标签名" || seenLabels["lbl-002"].Name != "V1回退标签名" || seenLabels["lbl-002"].Description != "属性说明回退" {
		t.Fatalf("label name/description precedence mismatch: lbl-001=%+v lbl-002=%+v", seenLabels["lbl-001"], seenLabels["lbl-002"])
	}

	// Also verify max limit=200 returns 200 + 35 = 235.
	var bigLbl1, bigLbl2 configcenter.ConfigLabelCandidateListResponse
	doCandidateGET(t, h, labelCandidatesURL(h.EnvID)+"?limit=200", http.StatusOK, &bigLbl1)
	if len(bigLbl1.Items) != 200 || bigLbl1.NextCursor == "" {
		t.Fatalf("label limit=200 page 1 len=%d nextCursor=%q", len(bigLbl1.Items), bigLbl1.NextCursor)
	}
	doCandidateGET(t, h, labelCandidatesURL(h.EnvID)+"?limit=200&cursor="+url.QueryEscape(bigLbl1.NextCursor), http.StatusOK, &bigLbl2)
	if len(bigLbl2.Items) != 35 || bigLbl2.NextCursor != "" {
		t.Fatalf("label limit=200 page 2 len=%d nextCursor=%q", len(bigLbl2.Items), bigLbl2.NextCursor)
	}

	// 2. Walk ALL 240 items with default limit (20) -> 12 pages, zero duplicates, zero value leakage.
	seenItems := map[string]configcenter.ConfigItemCandidateItem{}
	cursor = ""
	pages = 0
	for {
		u := itemCandidatesURL(h.EnvID)
		if cursor != "" {
			u += "?cursor=" + url.QueryEscape(cursor)
		}
		var page configcenter.ConfigItemCandidateListResponse
		raw, _ := doCandidateGET(t, h, u, http.StatusOK, &page)
		if strings.Contains(string(raw), "never-leak-plain-value") || strings.Contains(string(raw), `"value"`) || strings.Contains(string(raw), `"secret`) {
			t.Fatalf("item candidates exposed value/secret field: %s", string(raw))
		}
		if pages == 0 && len(page.Items) != 20 {
			t.Fatalf("default item page size = %d, want 20", len(page.Items))
		}
		for _, it := range page.Items {
			if _, dup := seenItems[it.ID]; dup {
				t.Fatalf("duplicate item %q across pages", it.ID)
			}
			if it.Disabled || it.DisabledReason != "" {
				t.Fatalf("unexpected disabled item candidate: %+v", it)
			}
			seenItems[it.ID] = it
		}
		pages++
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
		if pages > 20 {
			t.Fatal("item cursor loop did not terminate")
		}
	}
	if len(seenItems) != totalItems || pages != 12 {
		t.Fatalf("walked %d items in %d pages, want %d in 12", len(seenItems), pages, totalItems)
	}
	if it := seenItems["itm-001"]; it.LabelID != "lbl-001" || it.LabelName != "优先标签名" || it.Key != "CFG_KEY_001" || it.Type != "json" {
		t.Fatalf("unexpected item candidate metadata: %+v", it)
	}

	// 3. Walk items filtered by labelId=lbl-001 with limit=50 -> 50 + 50 + 20 = 120.
	seenLbl1 := map[string]bool{}
	cursor = ""
	for {
		u := itemCandidatesURL(h.EnvID) + "?labelId=lbl-001&limit=50"
		if cursor != "" {
			u += "&cursor=" + url.QueryEscape(cursor)
		}
		var page configcenter.ConfigItemCandidateListResponse
		doCandidateGET(t, h, u, http.StatusOK, &page)
		for _, it := range page.Items {
			if it.LabelID != "lbl-001" || seenLbl1[it.ID] {
				t.Fatalf("wrong or duplicate labelId item: %+v", it)
			}
			seenLbl1[it.ID] = true
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(seenLbl1) != len(wantLbl1IDs) {
		t.Fatalf("labelId=lbl-001 returned %d items, want %d", len(seenLbl1), len(wantLbl1IDs))
	}

	// 4. Literal q search (case-insensitive, %/_ literal, whitespace-normalized cursor, value never searchable).
	var qLbl configcenter.ConfigLabelCandidateListResponse
	doCandidateGET(t, h, labelCandidatesURL(h.EnvID)+"?q="+url.QueryEscape("100%_"), http.StatusOK, &qLbl)
	if len(qLbl.Items) != 1 || qLbl.Items[0].ID != "lbl-pct" {
		t.Fatalf("literal %%/_ label search = %+v", qLbl.Items)
	}
	var qItm configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?q="+url.QueryEscape("100%_"), http.StatusOK, &qItm)
	if len(qItm.Items) != 1 || qItm.Items[0].ID != "itm-011" {
		t.Fatalf("literal %%/_ item search = %+v", qItm.Items)
	}
	var qVal configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?q="+url.QueryEscape("never-leak-plain-value"), http.StatusOK, &qVal)
	if len(qVal.Items) != 0 {
		t.Fatalf("q search must never match config value, got %d items", len(qVal.Items))
	}
	// Whitespace-padded q produces cursor valid with trimmed q.
	var qPad1, qPad2 configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?q="+url.QueryEscape("  cfg_key_  ")+"&limit=1", http.StatusOK, &qPad1)
	if len(qPad1.Items) != 1 || qPad1.NextCursor == "" {
		t.Fatalf("trimmed q page 1 failed: %+v", qPad1)
	}
	doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?q=cfg_key_&limit=1&cursor="+url.QueryEscape(qPad1.NextCursor), http.StatusOK, &qPad2)
	if len(qPad2.Items) != 1 || qPad2.Items[0].ID == qPad1.Items[0].ID {
		t.Fatalf("normalized q cursor page 2 failed: %+v", qPad2)
	}

	// 6. The full label index and the last numbered page cover rows outside
	// the first 200. Neither is a cursor candidate response.
	var labels struct {
		Items []struct {
			ID, Name string
			Count    int
		}
		Total, ItemCount, DefaultCount int
	}
	rawLabels, _ := doCandidateGET(t, h, "/api/v1/environments/"+h.EnvID+"/config-center/labels", 200, &labels)
	if labels.Total != totalLabels || len(labels.Items) != totalLabels || labels.ItemCount != totalItems || labels.DefaultCount != 0 || strings.Contains(string(rawLabels), "never-leak-body-secret") {
		t.Fatalf("label index: total %d, rows %d, item count %d", labels.Total, len(labels.Items), labels.ItemCount)
	}
	for i, label := range labels.Items {
		if !wantLabelIDs[label.ID] || label.Name == "" || (label.ID == "lbl-001" && label.Name != "优先标签名") || (i >= totalLabels-2 && label.Count != 120) || (i < totalLabels-2 && label.Count != 0) {
			t.Fatalf("unexpected label at %d: %+v", i, label)
		}
		delete(wantLabelIDs, label.ID)
	}
	for page, size := range []int{200, 40, 0} {
		var result struct {
			Items                 []struct{ ID string }
			Total, Page, PageSize int
		}
		raw, _ := doCandidateGET(t, h, fmt.Sprintf("%s?page=%d&pageSize=200", itemPath(h.EnvID), page+1), 200, &result)
		if result.Total != totalItems || len(result.Items) != size || result.Page != page+1 || result.PageSize != 200 || result.Items == nil {
			t.Fatalf("page %d: total=%d rows=%d size=%d body size=%d", page+1, result.Total, len(result.Items), result.PageSize, len(raw))
		}
		for n, item := range result.Items {
			if want := fmt.Sprintf("itm-%03d", totalItems-page*200-n); item.ID != want {
				t.Fatalf("page %d row %d = %q, want %q", page+1, n, item.ID, want)
			}
		}
	}
}

// TestConfigCenterCandidatesIsolationOwnershipSensitivityAndUnknownsPostgres verifies
// pre-pagination exclusion of sensitive, unowned, cross-app, cross-env, ID/label-conflicting,
// V1-untyped, unnamed, and unknown-type rows across two real PG16 environments.
func TestConfigCenterCandidatesIsolationOwnershipSensitivityAndUnknownsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	dbA, appA := envA.DB, envA.LegacyAppID()

	var other struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name": "other-cfg-" + store.UID()[:8], "class": "staging", "stageRoot": t.TempDir(),
	}, http.StatusCreated, &other)
	envB, err := h.Server.OpenEnvironment(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	dbB, appB := envB.DB, envB.LegacyAppID()

	// Seed 1 valid label in Env A and 1 valid label in Env B.
	seedRawConfigRow(t, dbA, "config_labels", "lbl-good", map[string]any{
		"confId": "lbl-good", "appId": appA, "labelName": "有效标签A", "description": "desc-a",
	})
	seedRawConfigRow(t, dbB, "config_labels", "lbl-good-b", map[string]any{
		"confId": "lbl-good-b", "appId": appB, "labelName": "有效标签B",
	})

	// Seed invalid/unowned/conflicting labels in Env A (ALL MUST BE EXCLUDED).
	for id, doc := range map[string]map[string]any{
		"lbl-no-app":        {"confId": "lbl-no-app", "labelName": "无应用"},
		"lbl-blank-app":     {"confId": "lbl-blank-app", "appId": "", "labelName": "空应用"},
		"lbl-foreign-app":   {"confId": "lbl-foreign-app", "appId": "foreign-app", "labelName": "外应用"},
		"lbl-bad-app-type":  {"confId": "lbl-bad-app-type", "appId": 123, "labelName": "非文本应用"},
		"lbl-bad-env":       {"confId": "lbl-bad-env", "appId": appA, "envId": other.ID, "labelName": "错环境"},
		"lbl-bad-envid2":    {"confId": "lbl-bad-envid2", "appId": appA, "environmentId": other.ID, "labelName": "错环境2"},
		"lbl-bad-proj":      {"confId": "lbl-bad-proj", "appId": appA, "projectId": other.ID, "labelName": "错项目"},
		"lbl-id-conflict":   {"confId": "lbl-id-conflict", "id": "other-id", "appId": appA, "labelName": "ID冲突"},
		"lbl-conf-conflict": {"confId": "other-conf", "appId": appA, "labelName": "confId冲突"},
		"lbl-unnamed":       {"confId": "lbl-unnamed", "appId": appA},
		"lbl-blank-name":    {"confId": "lbl-blank-name", "appId": appA, "labelName": "   ", "name": " "},
		"lbl-bad-name-type": {"confId": "lbl-bad-name-type", "appId": appA, "labelName": []string{"x"}},
	} {
		seedRawConfigRow(t, dbA, "config_labels", id, doc)
	}

	// Seed 2 valid items in Env A (one explicit appId + sensitive:false, one legacy label-inherited) and 1 in Env B.
	seedRawConfigRow(t, dbA, "config_items", "itm-good-1", map[string]any{
		"paramsId": "itm-good-1", "confId": "lbl-good", "labelId": "lbl-good", "appId": appA,
		"key": "API_TIMEOUT", "name": "接口超时", "type": "string", "sensitive": false,
		"value": "secret-should-never-appear-1", "desc": "毫秒",
	})
	seedRawConfigRow(t, dbA, "config_items", "itm-good-legacy", map[string]any{
		"paramsId": "itm-good-legacy", "confId": "lbl-good",
		"key": "TARGET_NODES", "name": "目标节点", "type": "HOSTS",
		"value": "secret-should-never-appear-2",
	})
	seedRawConfigRow(t, dbB, "config_items", "itm-good-b", map[string]any{
		"paramsId": "itm-good-b", "confId": "lbl-good-b", "appId": appB,
		"key": "ENV_B_KEY", "name": "环境B参数", "type": "json", "value": `{"ok":true}`,
	})

	// Seed a historical pre-fix V1 ordinary item (lacks name & type) -> MUST REMAIN EXCLUDED
	// so candidate filtering stays strict without retroactive rewriting.
	seedRawConfigRow(t, dbA, "config_items", "itm-v1-untyped", map[string]any{
		"paramsId": "itm-v1-untyped", "id": "itm-v1-untyped", "confId": "lbl-good", "labelId": "lbl-good", "appId": appA,
		"key": "V1_UNTYPED_KEY", "value": "v1-plain-legacy", "sensitive": false, "description": "historical v1 ordinary",
	})

	// Create a new native V1 ordinary item via POST /config-center/items without name/type (#123 e1512):
	// it now persists default name=key and type=string and becomes selectable in candidates.
	var v1Item struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Type string `json:"type"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/config-center/items", map[string]any{
		"labelId": "lbl-good", "key": "V1_NATIVE_KEY", "value": "secret-should-never-appear-v1", "sensitive": false, "description": "v1 ordinary",
	}, http.StatusCreated, &v1Item)
	if v1Item.ID == "" || v1Item.Name != "V1_NATIVE_KEY" || v1Item.Type != "string" {
		t.Fatalf("native V1 item create metadata = %+v", v1Item)
	}

	// Seed ALL excluded sensitive / unowned / conflicting / malformed items in Env A.
	for id, doc := range map[string]map[string]any{
		"itm-sens-true":    {"paramsId": "itm-sens-true", "confId": "lbl-good", "appId": appA, "key": "K1", "name": "敏感项", "type": "string", "sensitive": true, "value": "top-secret-a"},
		"itm-sens-enc":     {"paramsId": "itm-sens-enc", "confId": "lbl-good", "appId": appA, "key": "K2", "name": "带密文", "type": "string", "sensitive": false, "secretEncB64": "YWJj"},
		"itm-sens-secret":  {"paramsId": "itm-sens-secret", "confId": "lbl-good", "appId": appA, "key": "K3", "name": "带明文键", "type": "string", "secretValue": "top-secret-b"},
		"itm-sens-pwd":     {"paramsId": "itm-sens-pwd", "confId": "lbl-good", "appId": appA, "key": "K4", "name": "密码型", "type": "pwd", "value": "ENC(abc)"},
		"itm-sens-pwd-up":  {"paramsId": "itm-sens-pwd-up", "confId": "lbl-good", "appId": appA, "key": "K5", "name": "大写密码", "type": "PWD", "value": "ENC(def)"},
		"itm-sens-str":     {"paramsId": "itm-sens-str", "confId": "lbl-good", "appId": appA, "key": "K6", "name": "不明敏感串", "type": "string", "sensitive": "false"},
		"itm-sens-num":     {"paramsId": "itm-sens-num", "confId": "lbl-good", "appId": appA, "key": "K7", "name": "不明敏感数", "type": "string", "sensitive": 0},
		"itm-sens-null":    {"paramsId": "itm-sens-null", "confId": "lbl-good", "appId": appA, "key": "K8", "name": "空敏感", "type": "string", "sensitive": nil},
		"itm-no-name":      {"paramsId": "itm-no-name", "confId": "lbl-good", "appId": appA, "key": "K9", "type": "string"},
		"itm-blank-name":   {"paramsId": "itm-blank-name", "confId": "lbl-good", "appId": appA, "key": "K10", "name": "   ", "type": "string"},
		"itm-no-type":      {"paramsId": "itm-no-type", "confId": "lbl-good", "appId": appA, "key": "K11", "name": "缺类型"},
		"itm-unknown-type": {"paramsId": "itm-unknown-type", "confId": "lbl-good", "appId": appA, "key": "K12", "name": "未知类型", "type": "boolean"},
		"itm-no-key":       {"paramsId": "itm-no-key", "confId": "lbl-good", "appId": appA, "name": "缺键名", "type": "string"},
		"itm-no-conf":      {"paramsId": "itm-no-conf", "labelId": "lbl-good", "appId": appA, "key": "K13", "name": "仅labelId", "type": "string"},
		"itm-default-lbl":  {"paramsId": "itm-default-lbl", "confId": "default", "appId": appA, "key": "K14", "name": "未登记默认标签", "type": "string"},
		"itm-orphan-lbl":   {"paramsId": "itm-orphan-lbl", "confId": "deleted-lbl", "appId": appA, "key": "K15", "name": "孤儿标签", "type": "string"},
		"itm-foreign-lbl":  {"paramsId": "itm-foreign-lbl", "confId": "lbl-foreign-app", "appId": appA, "key": "K16", "name": "外应用标签", "type": "string"},
		"itm-lbl-conflict": {"paramsId": "itm-lbl-conflict", "confId": "lbl-good", "labelId": "lbl-foreign-app", "appId": appA, "key": "K17", "name": "标签冲突", "type": "string"},
		"itm-spoof-app":    {"paramsId": "itm-spoof-app", "confId": "lbl-good", "appId": "foreign-app", "key": "K18", "name": "跨应用项", "type": "string"},
		"itm-bad-env":      {"paramsId": "itm-bad-env", "confId": "lbl-good", "appId": appA, "envId": other.ID, "key": "K19", "name": "错环境项", "type": "string"},
		"itm-id-conflict":  {"paramsId": "other-pid", "confId": "lbl-good", "appId": appA, "key": "K20", "name": "pid冲突", "type": "string"},
		"itm-id2-conflict": {"id": "other-id", "confId": "lbl-good", "appId": appA, "key": "K21", "name": "id冲突", "type": "string"},
	} {
		seedRawConfigRow(t, dbA, "config_items", id, doc)
	}

	// Verify Env A labels: ONLY lbl-good!
	var lblA configcenter.ConfigLabelCandidateListResponse
	doCandidateGET(t, h, labelCandidatesURL(h.EnvID)+"?limit=200", http.StatusOK, &lblA)
	if len(lblA.Items) != 1 || lblA.Items[0].ID != "lbl-good" || lblA.NextCursor != "" {
		t.Fatalf("Env A label candidates = %+v, want only lbl-good", lblA.Items)
	}

	// Verify Env A items: ONLY itm-good-1, itm-good-legacy, and the newly created native V1 ordinary item!
	var itmA configcenter.ConfigItemCandidateListResponse
	rawA, _ := doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?limit=200", http.StatusOK, &itmA)
	if strings.Contains(string(rawA), "secret-should-never-appear") || strings.Contains(string(rawA), "top-secret") || strings.Contains(string(rawA), "YWJj") {
		t.Fatalf("Env A item candidates leaked secret/value: %s", string(rawA))
	}
	gotIDs := make([]string, 0, len(itmA.Items))
	for _, it := range itmA.Items {
		gotIDs = append(gotIDs, it.ID)
		if it.ID == "itm-good-legacy" && it.Type != "hosts" {
			t.Fatalf("expected canonical lowercase type hosts, got %q", it.Type)
		}
		if it.ID == v1Item.ID && (it.Name != "V1_NATIVE_KEY" || it.Key != "V1_NATIVE_KEY" || it.Type != "string") {
			t.Fatalf("native V1 candidate metadata mismatch: %+v", it)
		}
	}
	wantIDs := []string{"itm-good-1", "itm-good-legacy", v1Item.ID}
	slices.Sort(gotIDs)
	slices.Sort(wantIDs)
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("Env A item candidates = %v, want %v", gotIDs, wantIDs)
	}

	// Foreign / nonexistent labelId returns empty list (no existence leak).
	for _, foreignLabel := range []string{"lbl-foreign-app", "lbl-good-b", "no-such-label", "default"} {
		var empty configcenter.ConfigItemCandidateListResponse
		doCandidateGET(t, h, itemCandidatesURL(h.EnvID)+"?labelId="+url.QueryEscape(foreignLabel), http.StatusOK, &empty)
		if len(empty.Items) != 0 || empty.NextCursor != "" {
			t.Fatalf("labelId=%q should return empty list, got %+v", foreignLabel, empty)
		}
	}

	// Verify Env B sees ONLY Env B data (cross-environment isolation).
	var lblB configcenter.ConfigLabelCandidateListResponse
	doCandidateGET(t, h, labelCandidatesURL(other.ID), http.StatusOK, &lblB)
	if len(lblB.Items) != 1 || lblB.Items[0].ID != "lbl-good-b" {
		t.Fatalf("Env B label candidates = %+v, want only lbl-good-b", lblB.Items)
	}
	var itmB configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, h, itemCandidatesURL(other.ID), http.StatusOK, &itmB)
	if len(itmB.Items) != 1 || itmB.Items[0].ID != "itm-good-b" {
		t.Fatalf("Env B item candidates = %+v, want only itm-good-b", itmB.Items)
	}
	t.Log("all 12 invalid labels and 23 sensitive/unowned/conflicting/V1-untyped/malformed items excluded before pagination; cross-env and foreign-label queries strictly isolated")
}

// TestConfigCenterCandidatesPermissionsAndG05ValidationPostgres verifies RBAC
// (anonymous 401, non-member 404, viewer 200, revoked member 404 even with prior cursor)
// and G05 422 VALIDATION_FAILED + details.fields for all invalid query/cursor combinations.
func TestConfigCenterCandidatesPermissionsAndG05ValidationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA, err := h.Server.OpenEnvironment(t.Context(), h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	dbA, appA := envA.DB, envA.LegacyAppID()

	var other struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name": "perm-cfg-" + store.UID()[:8], "class": "staging", "stageRoot": t.TempDir(),
	}, http.StatusCreated, &other)

	seedRawConfigRow(t, dbA, "config_labels", "lbl-1", map[string]any{"confId": "lbl-1", "appId": appA, "labelName": "标签1"})
	seedRawConfigRow(t, dbA, "config_labels", "lbl-2", map[string]any{"confId": "lbl-2", "appId": appA, "labelName": "标签2"})
	seedRawConfigRow(t, dbA, "config_items", "itm-1", map[string]any{"paramsId": "itm-1", "confId": "lbl-1", "appId": appA, "key": "K1", "name": "参数1", "type": "string", "value": "v1"})
	seedRawConfigRow(t, dbA, "config_items", "itm-2", map[string]any{"paramsId": "itm-2", "confId": "lbl-1", "appId": appA, "key": "K2", "name": "参数2", "type": "string", "value": "v2"})
	seedRawConfigRow(t, dbA, "config_items", "itm-3", map[string]any{"paramsId": "itm-3", "confId": "lbl-2", "appId": appA, "key": "K3", "name": "参数3", "type": "string", "value": "v3"})

	// 1. Anonymous -> 401; non-existent env -> 404.
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	for _, path := range []string{labelCandidatesURL(h.EnvID), itemCandidatesURL(h.EnvID)} {
		doCandidateGET(t, &anon, path, http.StatusUnauthorized, nil)
	}
	doCandidateGET(t, h, labelCandidatesURL("no-such-env"), http.StatusNotFound, nil)
	doCandidateGET(t, h, itemCandidatesURL("no-such-env"), http.StatusNotFound, nil)

	// 2. Non-member -> 404; viewer -> 200; cursor bound to actor; revoked viewer -> 404 even with cursor.
	userA, userAID := loginCandidateUser(t, h, "cfg-cand-reader-a")
	userB, userBID := loginCandidateUser(t, h, "cfg-cand-reader-b")
	doCandidateGET(t, userA, labelCandidatesURL(h.EnvID), http.StatusNotFound, nil)
	doCandidateGET(t, userA, itemCandidatesURL(h.EnvID), http.StatusNotFound, nil)

	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+userAID, map[string]string{"level": "read"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+userBID, map[string]string{"level": "read"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+other.ID+"/members/"+userAID, map[string]string{"level": "read"}, http.StatusOK, nil)

	var lblPage1 configcenter.ConfigLabelCandidateListResponse
	doCandidateGET(t, userA, labelCandidatesURL(h.EnvID)+"?limit=1", http.StatusOK, &lblPage1)
	if len(lblPage1.Items) != 1 || lblPage1.NextCursor == "" {
		t.Fatalf("viewer page 1 labels failed: %+v", lblPage1)
	}
	var itmPage1 configcenter.ConfigItemCandidateListResponse
	doCandidateGET(t, userA, itemCandidatesURL(h.EnvID)+"?labelId=lbl-1&limit=1&q=参数", http.StatusOK, &itmPage1)
	if len(itmPage1.Items) != 1 || itmPage1.NextCursor == "" {
		t.Fatalf("viewer page 1 items failed: %+v", itmPage1)
	}

	// Cross-user, cross-env, cross-kind, cross-label, cross-q cursor replays -> ALL G05 422 on cursor!
	assertG05FieldErrors(t, userB, labelCandidatesURL(h.EnvID)+"?limit=1&cursor="+url.QueryEscape(lblPage1.NextCursor), lblPage1.NextCursor, "cursor")
	assertG05FieldErrors(t, userA, labelCandidatesURL(other.ID)+"?limit=1&cursor="+url.QueryEscape(lblPage1.NextCursor), lblPage1.NextCursor, "cursor")
	assertG05FieldErrors(t, userA, itemCandidatesURL(h.EnvID)+"?limit=1&cursor="+url.QueryEscape(lblPage1.NextCursor), lblPage1.NextCursor, "cursor")
	assertG05FieldErrors(t, userA, itemCandidatesURL(h.EnvID)+"?labelId=lbl-2&limit=1&q=参数&cursor="+url.QueryEscape(itmPage1.NextCursor), itmPage1.NextCursor, "cursor")
	assertG05FieldErrors(t, userA, itemCandidatesURL(h.EnvID)+"?limit=1&q=参数&cursor="+url.QueryEscape(itmPage1.NextCursor), itmPage1.NextCursor, "cursor")
	assertG05FieldErrors(t, userA, itemCandidatesURL(h.EnvID)+"?labelId=lbl-1&limit=1&q=其他&cursor="+url.QueryEscape(itmPage1.NextCursor), itmPage1.NextCursor, "cursor")

	// Revoke userA membership -> even valid cursor returns 404 immediately!
	h.API(http.MethodDelete, "/api/v1/system/environments/"+h.EnvID+"/members/"+userAID, nil, http.StatusOK, nil)
	doCandidateGET(t, userA, labelCandidatesURL(h.EnvID)+"?limit=1&cursor="+url.QueryEscape(lblPage1.NextCursor), http.StatusNotFound, nil)
	doCandidateGET(t, userA, itemCandidatesURL(h.EnvID)+"?labelId=lbl-1&limit=1&q=参数&cursor="+url.QueryEscape(itmPage1.NextCursor), http.StatusNotFound, nil)

	// 3. G05 422 validation errors for malformed limit, cursor, q, labelId and combined fields.
	unknownFieldCursor := base64.RawURLEncoding.EncodeToString([]byte(`{"scope":"x","sortKey":"a","id":"1","extra":true}`))
	emptyIDCursor := base64.RawURLEncoding.EncodeToString([]byte(`{"scope":"x","sortKey":"a","id":""}`))
	nulCursor := base64.RawURLEncoding.EncodeToString([]byte(`{"scope":"x","sortKey":"a\u0000b","id":"1"}`))
	longQ := strings.Repeat("a", 257)
	longLabel := strings.Repeat("b", 129)

	for _, tc := range []struct {
		query  string
		noEcho string
		fields []string
	}{
		{"limit=0", "", []string{"limit"}},
		{"limit=-5", "", []string{"limit"}},
		{"limit=201", "", []string{"limit"}},
		{"limit=abc", "", []string{"limit"}},
		{"limit=1.5", "", []string{"limit"}},
		{"limit=10&limit=20", "", []string{"limit"}},
		{"cursor=private-bad-cursor", "private-bad-cursor", []string{"cursor"}},
		{"cursor=" + url.QueryEscape(unknownFieldCursor), unknownFieldCursor, []string{"cursor"}},
		{"cursor=" + url.QueryEscape(emptyIDCursor), emptyIDCursor, []string{"cursor"}},
		{"cursor=" + url.QueryEscape(nulCursor), nulCursor, []string{"cursor"}},
		{"cursor=a&cursor=b", "", []string{"cursor"}},
		{"q=" + longQ, longQ, []string{"q"}},
		{"q=bad%00query", "", []string{"q"}},
		{"q=bad%ZZquery", "", []string{"q"}},
		{"q=line1%0Aline2", "", []string{"q"}},
		{"q=a&q=b", "", []string{"q"}},
		{"labelId=" + longLabel, longLabel, []string{"labelId"}},
		{"labelId=bad%00id", "", []string{"labelId"}},
		{"labelId=a&labelId=b", "", []string{"labelId"}},
		{"limit=999&cursor=private-multi&q=" + longQ + "&labelId=" + longLabel, "private-multi", []string{"limit", "cursor", "q", "labelId"}},
	} {
		assertG05FieldErrors(t, h, itemCandidatesURL(h.EnvID)+"?"+tc.query, tc.noEcho, tc.fields...)
		if !slices.Contains(tc.fields, "labelId") {
			assertG05FieldErrors(t, h, labelCandidatesURL(h.EnvID)+"?"+tc.query, tc.noEcho, tc.fields...)
		}
	}
	t.Log("RBAC (401/404/200/revoked-404), cross-scope cursor rejection, and G05 422 details.fields validation all verified")
}
