package catalog_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type modelG05Envelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func doModelRaw(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, rawBody []byte, extraHeaders map[string]string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if rawBody != nil {
		reader = bytes.NewReader(rawBody)
	}
	req, err := http.NewRequest(method, h.HTTP.URL+path, reader)
	if err != nil {
		t.Fatalf("NewRequest %s %s: %v", method, path, err)
	}
	if rawBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.AdminCookie != nil {
		req.AddCookie(h.AdminCookie)
	}
	if h.CSRFCookie != nil {
		req.AddCookie(h.CSRFCookie)
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
		}
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp.StatusCode, out
}

func doModelJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any) (int, []byte) {
	t.Helper()
	var raw []byte
	if payload != nil {
		switch v := payload.(type) {
		case string:
			raw = []byte(v)
		case []byte:
			raw = v
		default:
			var err error
			raw, err = json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal %s %s: %v", method, path, err)
			}
		}
	}
	return doModelRaw(t, h, method, path, raw, nil)
}

func assertModelG05Fields(t *testing.T, status int, raw []byte, forbiddenEcho []string, wantFields ...string) []httpx.FieldError {
	t.Helper()
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("HTTP status = %d, want 422; body=%s", status, string(raw))
	}
	bodyStr := string(raw)
	for _, secret := range forbiddenEcho {
		if secret != "" && strings.Contains(bodyStr, secret) {
			t.Fatalf("422 response echoed sensitive/raw value %q: %s", secret, bodyStr)
		}
	}
	var env modelG05Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode 422 body: %v (raw=%s)", err, bodyStr)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("error.code = %q, want %q (raw=%s)", env.Error.Code, httpx.ErrCodeValidationFailed, bodyStr)
	}
	if len(env.Error.Details.Fields) == 0 {
		t.Fatalf("expected non-empty details.fields, got %s", bodyStr)
	}
	got := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		if strings.TrimSpace(f.Field) == "" || strings.TrimSpace(f.Message) == "" {
			t.Fatalf("invalid field error entry %+v in %s", f, bodyStr)
		}
		got = append(got, f.Field)
	}
	for _, wf := range wantFields {
		if !slices.Contains(got, wf) {
			t.Fatalf("missing field %q in details.fields=%v (raw=%s)", wf, got, bodyStr)
		}
	}
	return env.Error.Details.Fields
}

func cmdbModelsDBState(t *testing.T, h *sampleproduct.ClusterHarness, envID string) string {
	t.Helper()
	var envState, auditState string
	if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT coalesce(jsonb_agg(to_jsonb(m) ORDER BY id)::text, '[]') FROM cmdb_models m`).Scan(&envState); err != nil {
		t.Fatalf("query cmdb_models state: %v", err)
	}
	if err := h.DB.QueryRowContext(t.Context(), `SELECT coalesce(jsonb_agg(to_jsonb(a) ORDER BY id)::text, '[]')
 FROM audit_env_events a WHERE project_id=$1 AND action='cmdb.model.save'`, envID).Scan(&auditState); err != nil {
		t.Fatalf("query model audit state: %v", err)
	}
	return envState + "|" + auditState
}

func modelSchemaNum(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func modelSchemaTypes(v any) []string {
	switch tv := v.(type) {
	case string:
		return []string{tv}
	case []string:
		return append([]string(nil), tv...)
	case []any:
		out := make([]string, 0, len(tv))
		for _, item := range tv {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func loginModelTestUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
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
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = c
			case httpx.CSRFCookieName:
				member.CSRFCookie = c
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("login %s failed: HTTP %d", username, res.StatusCode)
		}
	}
	doLogin(person.TemporaryPassword)
	permanent := "MdTest9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

func matchCMDBModelWriteRoutes(spec httpx.RouteSpec) bool {
	return (spec.Method == http.MethodPost && spec.Pattern == "/environments/{project}/cmdb/models") ||
		(spec.Method == http.MethodPut && spec.Pattern == "/environments/{project}/cmdb/models/{id}")
}

func assertCMDBModelDocContracts(t *testing.T, label string, specs []httpx.RouteSpec, doc openapi.Document) {
	t.Helper()
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("%s: ISS-24 typos: %v", label, typos)
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchCMDBModelWriteRoutes); len(problems) > 0 {
		t.Fatalf("%s: G01 contract violations:\n%s", label, strings.Join(problems, "\n"))
	}

	matched := 0
	for _, s := range specs {
		if !matchCMDBModelWriteRoutes(s) {
			continue
		}
		matched++
		if s.Permission != perm.PermCMDBModelWrite || s.Scope != httpx.ScopeEnvironment || s.EnvParam != "project" || s.Request == nil || s.Response == nil || s.Idempotent {
			t.Fatalf("%s: unexpected RouteSpec registration for %s %s: %+v", label, s.Method, s.Pattern, s)
		}
	}
	if matched != 2 {
		t.Fatalf("%s: expected 2 matched model write routes, got %d", label, matched)
	}

	type routeExpect struct {
		method        string
		path          string
		opID          string
		successStatus string
		absentStatus  string
	}
	for _, w := range []routeExpect{
		{"post", "/environments/{project}/cmdb/models", "postEnvironmentsProjectCmdbModels", "201", "200"},
		{"put", "/environments/{project}/cmdb/models/{id}", "putEnvironmentsProjectCmdbModelsId", "200", "201"},
	} {
		item, ok := doc.Paths[w.path]
		if !ok {
			t.Fatalf("%s: missing OpenAPI path %s", label, w.path)
		}
		op, ok := item[w.method].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing operation %s %s", label, strings.ToUpper(w.method), w.path)
		}
		if op["operationId"] != w.opID {
			t.Fatalf("%s: %s %s operationId = %v, want %s", label, w.method, w.path, op["operationId"], w.opID)
		}
		summary, _ := op["summary"].(string)
		desc, _ := op["description"].(string)
		if strings.TrimSpace(summary) == "" || strings.Contains(summary, "/environments/") || strings.TrimSpace(desc) == "" {
			t.Fatalf("%s: %s %s missing Chinese summary/description: summary=%q desc=%q", label, w.method, w.path, summary, desc)
		}
		rb, _ := op["requestBody"].(map[string]any)
		if reqd, _ := rb["required"].(bool); !reqd {
			t.Fatalf("%s: %s %s expected requestBody.required=true", label, w.method, w.path)
		}
		rbSchema := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if rbSchema["$ref"] != "#/components/schemas/CMDBModelRequest" {
			t.Fatalf("%s: %s %s requestBody schema = %v, want $ref CMDBModelRequest", label, w.method, w.path, rbSchema)
		}
		responses := op["responses"].(map[string]any)
		okResp, _ := responses[w.successStatus].(map[string]any)
		if okResp == nil {
			t.Fatalf("%s: %s %s missing success status %s", label, w.method, w.path, w.successStatus)
		}
		if _, wrong := responses[w.absentStatus]; wrong {
			t.Fatalf("%s: %s %s unexpectedly declared status %s", label, w.method, w.path, w.absentStatus)
		}
		respSchema := okResp["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if respSchema["$ref"] != "#/components/schemas/CMDBModelResult" {
			t.Fatalf("%s: %s %s response %s schema = %v, want $ref CMDBModelResult", label, w.method, w.path, w.successStatus, respSchema)
		}
		for _, code := range []string{"400", "422"} {
			if responses[code] == nil {
				t.Fatalf("%s: %s %s missing error response %s", label, w.method, w.path, code)
			}
		}
	}

	// Ensure DELETE /cmdb/models/{id} remained untouched without requestBody.
	if delOp, ok := doc.Paths["/environments/{project}/cmdb/models/{id}"]["delete"].(map[string]any); ok {
		if _, hasBody := delOp["requestBody"]; hasBody {
			t.Fatalf("%s: DELETE /cmdb/models/{id} unexpectedly gained requestBody", label)
		}
	}

	readRequired := func(raw map[string]any) []string {
		var out []string
		switch req := raw["required"].(type) {
		case []string:
			out = append(out, req...)
		case []any:
			for _, v := range req {
				if s, ok := v.(string); ok {
					out = append(out, s)
				}
			}
		}
		slices.Sort(out)
		return out
	}

	// Verify CMDBModelRequest schema.
	reqSchema, ok := doc.Components.Schemas["CMDBModelRequest"].(map[string]any)
	if !ok {
		t.Fatalf("%s: missing schema CMDBModelRequest", label)
	}
	if reqSchema["additionalProperties"] != false {
		t.Fatalf("%s: CMDBModelRequest additionalProperties = %v, want false", label, reqSchema["additionalProperties"])
	}
	if gotReq := readRequired(reqSchema); !slices.Equal(gotReq, []string{"code", "name"}) {
		t.Fatalf("%s: CMDBModelRequest required = %v, want [code name]", label, gotReq)
	}
	reqProps := reqSchema["properties"].(map[string]any)
	if len(reqProps) != 4 {
		t.Fatalf("%s: CMDBModelRequest properties count = %d, want 4", label, len(reqProps))
	}
	for field, wantTitle := range map[string]string{
		"code":        "模型编码",
		"name":        "模型名称",
		"groupName":   "模型分组",
		"description": "模型说明",
	} {
		pm, ok := reqProps[field].(map[string]any)
		if !ok {
			t.Fatalf("%s: CMDBModelRequest missing field %s", label, field)
		}
		if pm["title"] != wantTitle || strings.TrimSpace(fmt.Sprint(pm["description"])) == "" {
			t.Fatalf("%s: CMDBModelRequest.%s invalid title/description: %+v", label, field, pm)
		}
	}
	for _, reqField := range []string{"code", "name"} {
		pm := reqProps[reqField].(map[string]any)
		if got := modelSchemaTypes(pm["type"]); !slices.Equal(got, []string{"string"}) {
			t.Fatalf("%s: CMDBModelRequest.%s type = %v, want [string]", label, reqField, got)
		}
		if v, ok := modelSchemaNum(pm["minLength"]); !ok || v != 1 || pm["pattern"] != `\S` {
			t.Fatalf("%s: CMDBModelRequest.%s constraints = %+v, want minLength=1 pattern=\\S", label, reqField, pm)
		}
	}
	for _, optField := range []string{"groupName", "description"} {
		pm := reqProps[optField].(map[string]any)
		if got := modelSchemaTypes(pm["type"]); !slices.Equal(got, []string{"string", "null"}) {
			t.Fatalf("%s: CMDBModelRequest.%s type = %v, want [string null]", label, optField, got)
		}
		if def, ok := pm["default"].(string); !ok || def != "" {
			t.Fatalf("%s: CMDBModelRequest.%s default = %#v, want empty string", label, optField, pm["default"])
		}
	}

	// Verify CMDBModelResult schema (all 9 fields required non-null strings including uniqueId).
	resSchema, ok := doc.Components.Schemas["CMDBModelResult"].(map[string]any)
	if !ok {
		t.Fatalf("%s: missing schema CMDBModelResult", label)
	}
	wantResFields := []string{"appid", "code", "description", "groupName", "id", "name", "uniqueId", "updatedAt", "updatedBy"}
	if gotReq := readRequired(resSchema); !slices.Equal(gotReq, wantResFields) {
		t.Fatalf("%s: CMDBModelResult required = %v, want %v", label, gotReq, wantResFields)
	}
	resProps := resSchema["properties"].(map[string]any)
	if len(resProps) != len(wantResFields) {
		t.Fatalf("%s: CMDBModelResult properties count = %d, want %d", label, len(resProps), len(wantResFields))
	}
	for _, field := range wantResFields {
		pm := resProps[field].(map[string]any)
		if got := modelSchemaTypes(pm["type"]); !slices.Equal(got, []string{"string"}) {
			t.Fatalf("%s: CMDBModelResult.%s type = %v, want [string]", label, field, got)
		}
		if strings.TrimSpace(fmt.Sprint(pm["title"])) == "" || strings.TrimSpace(fmt.Sprint(pm["description"])) == "" {
			t.Fatalf("%s: CMDBModelResult.%s missing title/description: %+v", label, field, pm)
		}
	}
	if resProps["updatedAt"].(map[string]any)["format"] != "date-time" {
		t.Fatalf("%s: CMDBModelResult.updatedAt missing date-time format", label)
	}

	// Preserve existing read schema CMDBModelItem and forbid duplicate Catalog* schemas.
	if _, exists := doc.Components.Schemas["CMDBModelItem"]; !exists {
		t.Fatalf("%s: CMDBModelItem schema missing", label)
	}
	for _, dup := range []string{"CatalogCMDBModelRequest", "CatalogCMDBModelResult"} {
		if _, exists := doc.Components.Schemas[dup]; exists {
			t.Fatalf("%s: unexpected duplicate schema %s", label, dup)
		}
	}
}

// TestCMDBModelsOpenAPIOfflineContracts verifies G01 OpenAPI contracts and TS generation offline without DB.
func TestCMDBModelsOpenAPIOfflineContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	assertCMDBModelDocContracts(t, "offline", specs, doc)

	ts := openapi.GenerateTypeScript(doc)
	for _, want := range []string{
		"export interface CMDBModelRequest {",
		"export interface CMDBModelResult {",
		"uniqueId: string;",
		`post: { operationId: "postEnvironmentsProjectCmdbModels"; scope: "environment"; error: ErrorEnvelope };`,
		`put: { operationId: "putEnvironmentsProjectCmdbModelsId"; scope: "environment"; error: ErrorEnvelope };`,
	} {
		if !strings.Contains(ts, want) {
			t.Fatalf("generated TS missing expected declaration %q", want)
		}
	}
}

// TestCMDBModelsOpenAPIRuntimeContractsPG16 verifies live loopback /api/v1/openapi.json matches offline contracts.
func TestCMDBModelsOpenAPIRuntimeContractsPG16(t *testing.T) {
	offlineDoc, specs := app.CollectOpenAPIWithSpecs()
	h := sampleproduct.NewClusterHarness(t, 0)
	st, raw := doModelJSON(t, h, http.MethodGet, "/api/v1/openapi.json", nil)
	if st != http.StatusOK {
		t.Fatalf("GET /api/v1/openapi.json HTTP %d: %s", st, string(raw))
	}
	var runtimeDoc openapi.Document
	if err := json.Unmarshal(raw, &runtimeDoc); err != nil {
		t.Fatalf("decode runtime openapi.json: %v", err)
	}
	assertCMDBModelDocContracts(t, "runtime", specs, runtimeDoc)

	canon := func(v any) any {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal canon: %v", err)
		}
		var out any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("unmarshal canon: %v", err)
		}
		return out
	}
	for _, pair := range []struct {
		label string
		a, b  any
	}{
		{"POST /cmdb/models", offlineDoc.Paths["/environments/{project}/cmdb/models"]["post"], runtimeDoc.Paths["/environments/{project}/cmdb/models"]["post"]},
		{"PUT /cmdb/models/{id}", offlineDoc.Paths["/environments/{project}/cmdb/models/{id}"]["put"], runtimeDoc.Paths["/environments/{project}/cmdb/models/{id}"]["put"]},
		{"CMDBModelRequest", offlineDoc.Components.Schemas["CMDBModelRequest"], runtimeDoc.Components.Schemas["CMDBModelRequest"]},
		{"CMDBModelResult", offlineDoc.Components.Schemas["CMDBModelResult"], runtimeDoc.Components.Schemas["CMDBModelResult"]},
	} {
		if !reflect.DeepEqual(canon(pair.a), canon(pair.b)) {
			t.Fatalf("offline vs runtime mismatch on %s", pair.label)
		}
	}
}

func assertModelPersistedAndAudited(t *testing.T, h *sampleproduct.ClusterHarness, res catalog.CMDBModelResult, wantAudits int) {
	t.Helper()
	if res.ID == "" || res.UniqueID != res.Code || res.AppID != h.EnvServer().LegacyAppID() || res.UpdatedBy == "" {
		t.Fatalf("unexpected model write metadata/compat: %+v", res)
	}
	if _, err := time.Parse(time.RFC3339, res.UpdatedAt); err != nil {
		t.Fatalf("invalid updatedAt %q: %v", res.UpdatedAt, err)
	}
	var raw []byte
	if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT payload FROM cmdb_models WHERE id=$1`, res.ID).Scan(&raw); err != nil {
		t.Fatalf("select cmdb_models %s: %v", res.ID, err)
	}
	var stored catalog.CMDBModelResult
	if err := json.Unmarshal(raw, &stored); err != nil || stored != res {
		t.Fatalf("stored model mismatch: stored=%+v want=%+v err=%v", stored, res, err)
	}
	var auditCount int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events
 WHERE project_id=$1 AND action='cmdb.model.save' AND resource_type='cmdb' AND resource_id=$2
 AND actor_id=$3 AND outcome='success' AND detail->>'code'=$4 AND detail->>'name'=$5`,
		h.EnvID, res.ID, res.UpdatedBy, res.Code, res.Name).Scan(&auditCount); err != nil || auditCount != wantAudits {
		t.Fatalf("unexpected audit count for model %s: got %d want %d err=%v", res.ID, auditCount, wantAudits, err)
	}
}

// TestCMDBModelsCreateUpdateDefaultsNullAndG05PG16 verifies POST 201 / PUT 200 compat inputs,
// uniqueId preservation, omitted & explicit null defaults on groupName/description,
// 400/422 VALIDATION_FAILED details.fields, zero echo, and zero DB/audit writes on rejection.
func TestCMDBModelsCreateUpdateDefaultsNullAndG05PG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/cmdb/models"

	// 1. 10-case compat matrix covering omitted, explicit null on groupName/description, and full trimmed inputs for BOTH POST and PUT.
	t.Run("defaults_null_and_compat_10_cases", func(t *testing.T) {
		cases := []struct {
			name      string
			payload   map[string]any
			wantCode  string
			wantName  string
			wantGroup string
			wantDesc  string
		}{
			{
				name:      "omitted_optional",
				payload:   map[string]any{"code": " app_cluster ", "name": " 应用集群模型 "},
				wantCode:  "app_cluster",
				wantName:  "应用集群模型",
				wantGroup: "",
				wantDesc:  "",
			},
			{
				name:      "groupName_null",
				payload:   map[string]any{"code": "Ledger_82", "name": "账务库模型", "groupName": nil, "description": "  保留说明  "},
				wantCode:  "Ledger_82",
				wantName:  "账务库模型",
				wantGroup: "",
				wantDesc:  "保留说明",
			},
			{
				name:      "description_null",
				payload:   map[string]any{"code": "m-v137", "name": "兼容连字符模型", "groupName": " 业务分组 ", "description": nil},
				wantCode:  "m-v137",
				wantName:  "兼容连字符模型",
				wantGroup: "业务分组",
				wantDesc:  "",
			},
			{
				name:      "both_null",
				payload:   map[string]any{"code": "a", "name": "单字符编码模型", "groupName": nil, "description": nil},
				wantCode:  "a",
				wantName:  "单字符编码模型",
				wantGroup: "",
				wantDesc:  "",
			},
			{
				name:      "full_trimmed_and_multiline",
				payload:   map[string]any{"code": "  cache_node  ", "name": "  缓存节点  ", "groupName": "  中间件  ", "description": "  第一行\n第二行  "},
				wantCode:  "cache_node",
				wantName:  "缓存节点",
				wantGroup: "中间件",
				wantDesc:  "第一行\n第二行",
			},
		}

		for _, tc := range cases {
			var postRes catalog.CMDBModelResult
			h.API(http.MethodPost, base, tc.payload, http.StatusCreated, &postRes)
			if postRes.Code != tc.wantCode || postRes.UniqueID != tc.wantCode || postRes.Name != tc.wantName ||
				postRes.GroupName != tc.wantGroup || postRes.Description != tc.wantDesc {
				t.Fatalf("POST %s unexpected result: %+v", tc.name, postRes)
			}
			assertModelPersistedAndAudited(t, h, postRes, 1)

			putPayload := make(map[string]any, len(tc.payload))
			for k, v := range tc.payload {
				putPayload[k] = v
			}
			putPayload["name"] = tc.wantName + "-更新"
			var putRes catalog.CMDBModelResult
			h.API(http.MethodPut, base+"/"+postRes.ID, putPayload, http.StatusOK, &putRes)
			if putRes.ID != postRes.ID || putRes.Code != tc.wantCode || putRes.UniqueID != tc.wantCode ||
				putRes.Name != tc.wantName+"-更新" || putRes.GroupName != tc.wantGroup || putRes.Description != tc.wantDesc {
				t.Fatalf("PUT %s unexpected result: %+v", tc.name, putRes)
			}
			assertModelPersistedAndAudited(t, h, putRes, 1)
		}

		// PUT on a fresh custom ID preserves upsert (200) and GET /cmdb/models reads it back with uniqueId/code/name/groupName.
		var upsertRes catalog.CMDBModelResult
		h.API(http.MethodPut, base+"/custom-model-upsert-01", map[string]any{
			"code":        "custom_upsert",
			"name":        "自定义编号模型",
			"groupName":   "扩展分组",
			"description": "新建或更新兼容",
		}, http.StatusOK, &upsertRes)
		if upsertRes.ID != "custom-model-upsert-01" || upsertRes.UniqueID != "custom_upsert" {
			t.Fatalf("unexpected PUT upsert result: %+v", upsertRes)
		}
		assertModelPersistedAndAudited(t, h, upsertRes, 1)

		var listed struct {
			Items []map[string]any `json:"items"`
		}
		h.API(http.MethodGet, base+"?pageSize=200", nil, http.StatusOK, &listed)
		found := false
		for _, item := range listed.Items {
			if item["id"] == "custom-model-upsert-01" {
				found = true
				if item["code"] != "custom_upsert" || item["uniqueId"] != "custom_upsert" || item["name"] != "自定义编号模型" || item["groupName"] != "扩展分组" {
					t.Fatalf("unexpected GET read-back item: %+v", item)
				}
			}
		}
		if !found {
			t.Fatal("created/upserted model not returned by GET /cmdb/models")
		}
	})

	// Seed one anchor model for PUT rejection assertions.
	var anchor catalog.CMDBModelResult
	h.API(http.MethodPost, base, map[string]any{
		"code":        "anchor_model",
		"name":        "锚点模型",
		"groupName":   "基础资源",
		"description": "保持不变",
	}, http.StatusCreated, &anchor)

	// 2. 400 & 422 G05 validation matrix across BOTH POST and PUT with zero mutation & zero echo.
	for _, ep := range []struct {
		name   string
		method string
		path   string
	}{
		{"POST", http.MethodPost, base},
		{"PUT", http.MethodPut, base + "/" + anchor.ID},
	} {
		t.Run(ep.name+"_400_and_422_matrix", func(t *testing.T) {
			snap := cmdbModelsDBState(t, h, h.EnvID)

			// 400 empty / nil / malformed / trailing / oversized (>64 KiB)
			for _, rawBody := range [][]byte{
				nil,
				[]byte(""),
				[]byte("{bad"),
				[]byte(`{"code":"a","name":"b"} {"extra":1}`),
				[]byte(fmt.Sprintf(`{"code":"ok","name":%q}`, strings.Repeat("z", 64<<10))),
			} {
				st, _ := doModelRaw(t, h, ep.method, ep.path, rawBody, nil)
				if st != http.StatusBadRequest {
					t.Fatalf("%s invalid raw len=%d -> HTTP %d, want 400", ep.name, len(rawBody), st)
				}
			}

			// 422 body on non-object JSON
			for _, nonObj := range []string{"[]", "null", `"text"`, "123", "true"} {
				st, raw := doModelRaw(t, h, ep.method, ep.path, []byte(nonObj), nil)
				assertModelG05Fields(t, st, raw, nil, "body")
			}

			// 422 empty object -> BOTH code and name in one response
			st, raw := doModelRaw(t, h, ep.method, ep.path, []byte(`{}`), nil)
			assertModelG05Fields(t, st, raw, nil, "code", "name")

			// 422 explicit null on required code and name
			st, raw = doModelRaw(t, h, ep.method, ep.path, []byte(`{"code":null,"name":null}`), nil)
			assertModelG05Fields(t, st, raw, nil, "code", "name")

			// 422 whitespace-only code and name
			st, raw = doModelJSON(t, h, ep.method, ep.path, map[string]any{"code": "　 \t ", "name": "   "})
			assertModelG05Fields(t, st, raw, nil, "code", "name")

			// 422 NUL bytes across all four fields (zero echo of sensitive markers)
			st, raw = doModelJSON(t, h, ep.method, ep.path, map[string]any{
				"code":        "SECRET_CODE_1\x00",
				"name":        "SECRET_NAME_2\x00",
				"groupName":   "SECRET_GROUP_3\x00",
				"description": "SECRET_DESC_4\x00",
			})
			assertModelG05Fields(t, st, raw,
				[]string{"SECRET_CODE_1", "SECRET_NAME_2", "SECRET_GROUP_3", "SECRET_DESC_4"},
				"code", "name", "groupName", "description",
			)

			// 422 wrong JSON types across all four fields in one response
			st, raw = doModelRaw(t, h, ep.method, ep.path, []byte(`{"code":123,"name":true,"groupName":[],"description":{}}`), nil)
			assertModelG05Fields(t, st, raw, nil, "code", "name", "groupName", "description")

			// 422 duplicate top-level keys
			st, raw = doModelRaw(t, h, ep.method, ep.path,
				[]byte(`{"code":"a","code":"b","name":"x","name":"y","groupName":"g1","groupName":"g2","description":"d1","description":"d2"}`), nil)
			assertModelG05Fields(t, st, raw, nil, "code", "name", "groupName", "description")

			// 422 unknown safe keys (including server-managed metadata keys) & unsafe key without echo
			st, raw = doModelRaw(t, h, ep.method, ep.path, []byte(`{
				"code": "ok_code",
				"name": "ok_name",
				"id": "SECRET_ID_VAL",
				"uniqueId": "SECRET_UID_VAL",
				"appid": "SECRET_APP_VAL",
				"projectId": "SECRET_PROJ_VAL",
				"updatedBy": "SECRET_ACTOR_VAL",
				"updatedAt": "2026-01-01T00:00:00Z",
				"extraField": "SECRET_EXTRA_VAL",
				"UNSAFE_KEY_999=1\n": "SECRET_UNSAFE_VAL"
			}`), nil)
			assertModelG05Fields(t, st, raw,
				[]string{"SECRET_ID_VAL", "SECRET_UID_VAL", "SECRET_APP_VAL", "SECRET_PROJ_VAL", "SECRET_ACTOR_VAL", "SECRET_EXTRA_VAL", "UNSAFE_KEY_999", "SECRET_UNSAFE_VAL"},
				"id", "uniqueId", "appid", "projectId", "updatedBy", "updatedAt", "extraField", "body",
			)

			if after := cmdbModelsDBState(t, h, h.EnvID); after != snap {
				t.Fatalf("%s rejected writes mutated cmdb_models or audit state", ep.name)
			}
		})
	}

	// 3. PUT with blank path {id} (%20) MUST return 422 with id (and body errors together) and NEVER silently create 201!
	snapBlank := cmdbModelsDBState(t, h, h.EnvID)
	st, raw := doModelJSON(t, h, http.MethodPut, base+"/%20", map[string]any{"code": "blank_id_code", "name": "空白编号"})
	assertModelG05Fields(t, st, raw, []string{"blank_id_code"}, "id")
	st, raw = doModelRaw(t, h, http.MethodPut, base+"/%20", []byte(`{}`), nil)
	assertModelG05Fields(t, st, raw, nil, "code", "name", "id")
	if after := cmdbModelsDBState(t, h, h.EnvID); after != snapBlank {
		t.Fatal("PUT blank id mutated cmdb_models or audit state")
	}
}

// TestCMDBModelsPermissionsIsolationOwnershipAndConcurrencyPG16 verifies permission-first RBAC,
// cross-environment & built-in/foreign row protection, and concurrent POST/PUT race safety.
func TestCMDBModelsPermissionsIsolationOwnershipAndConcurrencyPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA := h.EnvID
	pathA := "/api/v1/environments/" + envA + "/cmdb/models"

	// Create second isolated environment envB.
	var envBResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "model-iso-env-" + store.UID()[:6],
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "stage-b"),
	}, http.StatusCreated, &envBResp)
	envB := envBResp.ID
	pathB := "/api/v1/environments/" + envB + "/cmdb/models"
	otherH := *h
	otherH.EnvID = envB

	// Seed one model in envA.
	var seeded catalog.CMDBModelResult
	h.API(http.MethodPost, pathA, map[string]any{"code": "env_a_model", "name": "环境A模型"}, http.StatusCreated, &seeded)

	// Create viewer (read), operator (operate < LevelManage PermCMDBModelWrite), envManager (manage on envA), outsider.
	viewer, viewerID := loginModelTestUser(t, h, "mdviewer-"+store.UID()[:6])
	operator, operatorID := loginModelTestUser(t, h, "mdop-"+store.UID()[:6])
	envManager, envManagerID := loginModelTestUser(t, h, "mdmgr-"+store.UID()[:6])
	outsider, _ := loginModelTestUser(t, h, "mdout-"+store.UID()[:6])
	h.API(http.MethodPut, "/api/v1/system/environments/"+envA+"/members/"+viewerID, map[string]string{"level": "read"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+envA+"/members/"+operatorID, map[string]string{"level": "operate"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+envA+"/members/"+envManagerID, map[string]string{"level": "manage"}, http.StatusOK, nil)

	unauth := *h
	unauth.AdminCookie, unauth.CSRFCookie = nil, nil

	validBody := map[string]any{"code": "perm_probe", "name": "权限探测模型"}
	beforeAuth := cmdbModelsDBState(t, h, envA)

	for _, target := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, pathA},
		{http.MethodPut, pathA + "/" + seeded.ID},
	} {
		for _, payload := range []any{validBody, "{}", nil} {
			st, _ := doModelJSON(t, &unauth, target.method, target.path, payload)
			if st != http.StatusUnauthorized {
				t.Fatalf("unauth %s %s payload=%v -> HTTP %d, want 401", target.method, target.path, payload, st)
			}
			st, _ = doModelJSON(t, viewer, target.method, target.path, payload)
			if st != http.StatusForbidden {
				t.Fatalf("viewer %s %s payload=%v -> HTTP %d, want 403", target.method, target.path, payload, st)
			}
			st, _ = doModelJSON(t, operator, target.method, target.path, payload)
			if st != http.StatusForbidden {
				t.Fatalf("operator %s %s payload=%v -> HTTP %d, want 403", target.method, target.path, payload, st)
			}
			st, _ = doModelJSON(t, outsider, target.method, target.path, payload)
			if st != http.StatusForbidden && st != http.StatusNotFound {
				t.Fatalf("outsider %s %s payload=%v -> HTTP %d, want 403/404", target.method, target.path, payload, st)
			}
		}
	}
	if after := cmdbModelsDBState(t, h, envA); after != beforeAuth {
		t.Fatal("denied caller mutated envA cmdb_models or audit state")
	}

	// Environment manager succeeds on POST (201) and PUT (200) in envA (ignoring forged actor/project headers), denied on envB.
	var mgrRes catalog.CMDBModelResult
	st, raw := doModelJSON(t, envManager, http.MethodPost, pathA, map[string]any{"code": "mgr_model", "name": "管理员模型"})
	if st != http.StatusCreated || json.Unmarshal(raw, &mgrRes) != nil || mgrRes.ID == "" || mgrRes.UpdatedBy != envManagerID {
		t.Fatalf("envManager POST failed: HTTP %d body=%s", st, string(raw))
	}
	assertModelPersistedAndAudited(t, h, mgrRes, 1)

	forgedHeaders := map[string]string{"X-User-Id": "forged-actor", "X-Project-Id": envB}
	putBytes, _ := json.Marshal(map[string]any{"code": "mgr_model", "name": "管理员模型-更新"})
	st, raw = doModelRaw(t, envManager, http.MethodPut, pathA+"/"+mgrRes.ID, putBytes, forgedHeaders)
	var mgrUpdated catalog.CMDBModelResult
	if st != http.StatusOK || json.Unmarshal(raw, &mgrUpdated) != nil || mgrUpdated.UpdatedBy != envManagerID || mgrUpdated.AppID != h.EnvServer().LegacyAppID() {
		t.Fatalf("envManager PUT with forged headers failed: HTTP %d body=%s", st, string(raw))
	}
	assertModelPersistedAndAudited(t, h, mgrUpdated, 1)

	st, _ = doModelJSON(t, envManager, http.MethodPost, pathB, validBody)
	if st != http.StatusForbidden && st != http.StatusNotFound {
		t.Fatalf("envManager cross-env POST to envB -> HTTP %d, want 403/404", st)
	}

	// Same ID in envB is isolated from envA.
	beforeA := cmdbModelsDBState(t, h, envA)
	var envBRes catalog.CMDBModelResult
	h.API(http.MethodPut, pathB+"/"+seeded.ID, map[string]any{"code": "env_b_model", "name": "环境B同ID模型"}, http.StatusOK, &envBRes)
	assertModelPersistedAndAudited(t, &otherH, envBRes, 1)
	if afterA := cmdbModelsDBState(t, h, envA); afterA != beforeA {
		t.Fatal("writing same model ID in envB mutated envA")
	}

	// Legacy & foreign & built-in system ownership guards in envA.
	envDB := h.EnvDB()
	appID := h.EnvServer().LegacyAppID()
	seedRows := []struct {
		id       string
		doc      map[string]any
		editable bool
	}{
		{"legacy-no-owner", map[string]any{"id": "legacy-no-owner", "uniqueId": "legacy_u", "name": "旧无归属模型"}, true},
		{"legacy-local-appid", map[string]any{"id": "legacy-local-appid", "uniqueId": "local_u", "appId": appID, "name": "本环境旧模型"}, true},
		{"legacy-scope-one", map[string]any{"id": "legacy-scope-one", "uniqueId": "scope_one_u", "scope": json.RawMessage("1"), "name": "非零范围旧模型"}, true},
		{"foreign-appid", map[string]any{"id": "foreign-appid", "uniqueId": "for_1", "appid": "other-app", "name": "外环境1"}, false},
		{"foreign-appId", map[string]any{"id": "foreign-appId", "uniqueId": "for_2", "appid": appID, "appId": "other-app", "name": "外环境2"}, false},
		{"foreign-envId", map[string]any{"id": "foreign-envId", "uniqueId": "for_3", "appid": appID, "envId": "other-env", "name": "外环境3"}, false},
		{"foreign-environmentId", map[string]any{"id": "foreign-environmentId", "uniqueId": "for_4", "appid": appID, "environmentId": "other-env", "name": "外环境4"}, false},
		{"foreign-projectId", map[string]any{"id": "foreign-projectId", "uniqueId": "for_5", "appid": appID, "projectId": "other-env", "name": "外环境5"}, false},
		{"builtin-system-app", map[string]any{"id": "builtin-system-app", "uniqueId": "m_sys_test", "appid": "cmdb_system", "name": "内置系统模型"}, false},
		{"builtin-scope-str", map[string]any{"id": "builtin-scope-str", "uniqueId": "m_scope_str", "scope": "0", "name": "内置范围字符串"}, false},
		{"builtin-scope-num", map[string]any{"id": "builtin-scope-num", "uniqueId": "m_scope_num", "scope": json.RawMessage("0"), "name": "内置范围整数零"}, false},
		{"builtin-scope-num-scale1", map[string]any{"id": "builtin-scope-num-scale1", "uniqueId": "m_scope_0_0", "scope": json.RawMessage("0.0"), "name": "内置范围小数零一位"}, false},
		{"builtin-scope-num-scale2", map[string]any{"id": "builtin-scope-num-scale2", "uniqueId": "m_scope_0_00", "scope": json.RawMessage("0.00"), "name": "内置范围小数零两位"}, false},
		{"builtin-scope-num-negzero", map[string]any{"id": "builtin-scope-num-negzero", "uniqueId": "m_scope_neg0", "scope": json.RawMessage("-0.0"), "name": "内置范围负小数零"}, false},
		{"builtin-scope-sys-scale1", map[string]any{"id": "builtin-scope-sys-scale1", "uniqueId": "m_scope_sys_0_0", "appid": "cmdb_system", "scope": json.RawMessage("0.0"), "name": "系统内置小数零"}, false},
	}
	for _, sr := range seedRows {
		b, err := json.Marshal(sr.doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := envDB.ExecContext(t.Context(), `INSERT INTO cmdb_models(id, payload) VALUES($1, $2::jsonb)`, sr.id, string(b)); err != nil {
			t.Fatalf("seed %s: %v", sr.id, err)
		}
		snap := cmdbModelsDBState(t, h, envA)
		st, raw := doModelJSON(t, h, http.MethodPut, pathA+"/"+sr.id, map[string]any{"code": "updated_" + sr.id, "name": "尝试更新"})
		if sr.editable {
			var res catalog.CMDBModelResult
			if st != http.StatusOK || json.Unmarshal(raw, &res) != nil || res.ID != sr.id || res.UniqueID != "updated_"+sr.id {
				t.Fatalf("editable legacy row %s PUT failed: HTTP %d body=%s", sr.id, st, string(raw))
			}
			assertModelPersistedAndAudited(t, h, res, 1)
		} else {
			if st != http.StatusNotFound {
				t.Fatalf("protected row %s PUT -> HTTP %d, want 404; body=%s", sr.id, st, string(raw))
			}
			if after := cmdbModelsDBState(t, h, envA); after != snap {
				t.Fatalf("protected row %s PUT mutated DB or audit", sr.id)
			}
		}
	}

	// Concurrency under -race: 6 parallel POSTs + 6 parallel PUTs in envB.
	var wg sync.WaitGroup
	postErrs := make(chan error, 6)
	createdIDs := make([]string, 6)
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, raw := doModelJSON(t, h, http.MethodPost, pathB, map[string]any{
				"code":        fmt.Sprintf("conc_model_%d", idx),
				"name":        fmt.Sprintf("并发模型-%d", idx),
				"groupName":   "并发组",
				"description": nil,
			})
			if st != http.StatusCreated {
				postErrs <- fmt.Errorf("concurrent POST %d: HTTP %d %s", idx, st, string(raw))
				return
			}
			var r catalog.CMDBModelResult
			if err := json.Unmarshal(raw, &r); err != nil || r.ID == "" || r.UniqueID != fmt.Sprintf("conc_model_%d", idx) {
				postErrs <- fmt.Errorf("concurrent POST %d bad body: %s", idx, string(raw))
				return
			}
			createdIDs[idx] = r.ID
		}(i)
	}
	wg.Wait()
	close(postErrs)
	for err := range postErrs {
		t.Fatal(err)
	}

	putErrs := make(chan error, 6)
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, raw := doModelJSON(t, h, http.MethodPut, pathB+"/"+createdIDs[idx], map[string]any{
				"code":        fmt.Sprintf("conc_model_%d", idx),
				"name":        fmt.Sprintf("并发模型-%d-更新", idx),
				"groupName":   nil,
				"description": "并发更新完成",
			})
			if st != http.StatusOK {
				putErrs <- fmt.Errorf("concurrent PUT %d: HTTP %d %s", idx, st, string(raw))
			}
		}(i)
	}
	wg.Wait()
	close(putErrs)
	for err := range putErrs {
		t.Fatal(err)
	}

	var envBAudits int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='cmdb.model.save' AND outcome='success'`, envB).Scan(&envBAudits); err != nil {
		t.Fatalf("count envB audits: %v", err)
	}
	// 1 same-id PUT + 6 POST + 6 PUT = 13
	if envBAudits != 13 {
		t.Fatalf("expected 13 envB cmdb.model.save audits, got %d", envBAudits)
	}
}
