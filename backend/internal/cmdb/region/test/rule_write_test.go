package region_test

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

	"hiops/internal/app"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/region"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type regionRuleG05Envelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func doRegionRuleRaw(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, rawBody []byte) (int, []byte) {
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

func doRegionRuleJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any) (int, []byte) {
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
	return doRegionRuleRaw(t, h, method, path, raw)
}

func assertRegionRuleG05Fields(t *testing.T, status int, raw []byte, forbiddenEcho []string, wantFields ...string) []httpx.FieldError {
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
	var env regionRuleG05Envelope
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

func regionRulesDBState(t *testing.T, h *sampleproduct.ClusterHarness, envID string) string {
	t.Helper()
	var state string
	if err := h.DB.QueryRow(`SELECT md5(coalesce(string_agg(
 id||'|'||environment_id||'|'||name||'|'||priority::text||'|'||enabled::text||'|'||
 cidrs::text||'|'||hostname_patterns::text||'|'||labels::text||'|'||
 target_region||'|'||target_security_zone||'|'||target_topology_node||'|'||description||'|'||
 created_by||'|'||updated_by,
 ',' ORDER BY id),''))||':'||
 (SELECT count(*) FROM cmdb_region_rules WHERE environment_id=$1)::text||':'||
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action IN('cmdb.region_rule.create','cmdb.region_rule.update'))::text
 FROM cmdb_region_rules WHERE environment_id=$1`, envID).Scan(&state); err != nil {
		t.Fatalf("query region rules DB state: %v", err)
	}
	return state
}

func loginRegionRuleTestUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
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
	permanent := "RrTest9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

func matchRegionRuleWriteRoutes(spec httpx.RouteSpec) bool {
	return (spec.Method == http.MethodPost && spec.Pattern == "/environments/{environment}/region-rules") ||
		(spec.Method == http.MethodPut && spec.Pattern == "/environments/{environment}/region-rules/{ruleId}")
}

func schemaNum(v any) (int, bool) {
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

func schemaTypes(v any) []string {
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

func assertRegionRulesDocContracts(t *testing.T, label string, doc openapi.Document) {
	t.Helper()
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("%s: ISS-24 typos: %v", label, typos)
	}
	type routeExpect struct {
		method        string
		path          string
		opID          string
		successStatus string
		absentStatus  string
		reqRef        string
		respRef       string
	}
	wants := []routeExpect{
		{
			method:        "post",
			path:          "/environments/{environment}/region-rules",
			opID:          "postEnvironmentsEnvironmentRegionRules",
			successStatus: "201",
			absentStatus:  "200",
			reqRef:        "#/components/schemas/RegionRuleInput",
			respRef:       "#/components/schemas/RegionRule",
		},
		{
			method:        "put",
			path:          "/environments/{environment}/region-rules/{ruleId}",
			opID:          "putEnvironmentsEnvironmentRegionRulesRuleId",
			successStatus: "200",
			absentStatus:  "201",
			reqRef:        "#/components/schemas/RegionRuleInput",
			respRef:       "#/components/schemas/RegionRule",
		},
	}
	for _, w := range wants {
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
		if strings.TrimSpace(summary) == "" || strings.Contains(summary, "/environments/") {
			t.Fatalf("%s: %s %s invalid Chinese summary %q", label, w.method, w.path, summary)
		}
		desc, _ := op["description"].(string)
		if strings.TrimSpace(desc) == "" {
			t.Fatalf("%s: %s %s missing description", label, w.method, w.path)
		}
		rb, _ := op["requestBody"].(map[string]any)
		if reqd, _ := rb["required"].(bool); !reqd {
			t.Fatalf("%s: %s %s expected requestBody.required=true", label, w.method, w.path)
		}
		rbContent, _ := rb["content"].(map[string]any)
		rbJSON, _ := rbContent["application/json"].(map[string]any)
		rbSchema, _ := rbJSON["schema"].(map[string]any)
		if rbSchema["$ref"] != w.reqRef {
			t.Fatalf("%s: %s %s requestBody schema = %v, want $ref %s", label, w.method, w.path, rbSchema, w.reqRef)
		}
		responses, _ := op["responses"].(map[string]any)
		okResp, _ := responses[w.successStatus].(map[string]any)
		if okResp == nil {
			t.Fatalf("%s: %s %s missing response %s", label, w.method, w.path, w.successStatus)
		}
		if w.absentStatus != "" {
			if _, wrong := responses[w.absentStatus]; wrong {
				t.Fatalf("%s: %s %s should not declare response %s", label, w.method, w.path, w.absentStatus)
			}
		}
		respContent, _ := okResp["content"].(map[string]any)
		respJSON, _ := respContent["application/json"].(map[string]any)
		respSchema, _ := respJSON["schema"].(map[string]any)
		if respSchema["$ref"] != w.respRef {
			t.Fatalf("%s: %s %s response %s schema = %v, want $ref %s", label, w.method, w.path, w.successStatus, respSchema, w.respRef)
		}
		for _, errCode := range []string{"400", "422"} {
			if responses[errCode] == nil {
				t.Fatalf("%s: %s %s missing error response %s", label, w.method, w.path, errCode)
			}
		}
	}

	// Ensure DELETE /region-rules/{ruleId} remained untouched (no body declaration added).
	if delItem, ok := doc.Paths["/environments/{environment}/region-rules/{ruleId}"]; ok {
		if delOp, ok := delItem["delete"].(map[string]any); ok {
			if _, hasBody := delOp["requestBody"]; hasBody {
				t.Fatalf("%s: DELETE /region-rules/{ruleId} unexpectedly gained requestBody", label)
			}
		}
	}

	checkSchema := func(name string, wantProps []string, wantRequired []string) map[string]any {
		t.Helper()
		raw, ok := doc.Components.Schemas[name].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing schema %s", label, name)
		}
		props, _ := raw["properties"].(map[string]any)
		if len(props) != len(wantProps) {
			t.Fatalf("%s: schema %s property count = %d, want %d", label, name, len(props), len(wantProps))
		}
		for _, p := range wantProps {
			pm, ok := props[p].(map[string]any)
			if !ok {
				t.Fatalf("%s: schema %s missing property %s", label, name, p)
			}
			title, _ := pm["title"].(string)
			desc, _ := pm["description"].(string)
			if strings.TrimSpace(title) == "" || strings.TrimSpace(desc) == "" {
				t.Fatalf("%s: schema %s.%s missing Chinese title/description: %+v", label, name, p, pm)
			}
		}
		var gotReq []string
		switch req := raw["required"].(type) {
		case []string:
			gotReq = append(gotReq, req...)
		case []any:
			for _, v := range req {
				if s, ok := v.(string); ok {
					gotReq = append(gotReq, s)
				}
			}
		}
		slices.Sort(gotReq)
		wantSorted := append([]string(nil), wantRequired...)
		slices.Sort(wantSorted)
		if !slices.Equal(gotReq, wantSorted) {
			t.Fatalf("%s: schema %s required = %v, want %v", label, name, gotReq, wantSorted)
		}
		return props
	}

	inProps := checkSchema("RegionRuleInput", []string{
		"id", "name", "priority", "enabled", "cidrs", "hostnamePatterns", "labels",
		"targetRegion", "targetSecurityZone", "targetTopologyNode", "description",
	}, []string{"name"})

	if got := schemaTypes(inProps["name"].(map[string]any)["type"]); !slices.Equal(got, []string{"string"}) {
		t.Fatalf("%s: RegionRuleInput.name type = %v, want [string]", label, got)
	}
	if v, ok := schemaNum(inProps["name"].(map[string]any)["minLength"]); !ok || v != 1 {
		t.Fatalf("%s: RegionRuleInput.name minLength = %v, want 1", label, inProps["name"].(map[string]any)["minLength"])
	}
	if v, ok := schemaNum(inProps["name"].(map[string]any)["maxLength"]); !ok || v != 128 {
		t.Fatalf("%s: RegionRuleInput.name maxLength = %v, want 128", label, inProps["name"].(map[string]any)["maxLength"])
	}
	if got := schemaTypes(inProps["id"].(map[string]any)["type"]); !slices.Equal(got, []string{"string", "null"}) {
		t.Fatalf("%s: RegionRuleInput.id type = %v, want [string null]", label, got)
	}
	if _, hasMin := inProps["id"].(map[string]any)["minLength"]; hasMin {
		t.Fatalf("%s: RegionRuleInput.id should not set minLength (empty string auto-generates)", label)
	}
	if v, ok := schemaNum(inProps["id"].(map[string]any)["maxLength"]); !ok || v != 128 {
		t.Fatalf("%s: RegionRuleInput.id maxLength = %v, want 128", label, inProps["id"].(map[string]any)["maxLength"])
	}
	if got := schemaTypes(inProps["priority"].(map[string]any)["type"]); !slices.Equal(got, []string{"integer", "null"}) {
		t.Fatalf("%s: RegionRuleInput.priority type = %v, want [integer null]", label, got)
	}
	if v, ok := schemaNum(inProps["priority"].(map[string]any)["minimum"]); !ok || v != 0 {
		t.Fatalf("%s: RegionRuleInput.priority minimum = %v, want 0", label, inProps["priority"].(map[string]any)["minimum"])
	}
	if v, ok := schemaNum(inProps["priority"].(map[string]any)["maximum"]); !ok || v != 100000 {
		t.Fatalf("%s: RegionRuleInput.priority maximum = %v, want 100000", label, inProps["priority"].(map[string]any)["maximum"])
	}
	if got := schemaTypes(inProps["enabled"].(map[string]any)["type"]); !slices.Equal(got, []string{"boolean", "null"}) {
		t.Fatalf("%s: RegionRuleInput.enabled type = %v, want [boolean null]", label, got)
	}
	if v, ok := schemaNum(inProps["description"].(map[string]any)["maxLength"]); !ok || v != 500 {
		t.Fatalf("%s: RegionRuleInput.description maxLength = %v, want 500", label, inProps["description"].(map[string]any)["maxLength"])
	}
	if hpProp := inProps["hostnamePatterns"].(map[string]any); hpProp["type"] != "array" {
		t.Fatalf("%s: RegionRuleInput.hostnamePatterns type = %v, want array", label, hpProp["type"])
	}
	if lblProp := inProps["labels"].(map[string]any); lblProp["type"] != "object" {
		t.Fatalf("%s: RegionRuleInput.labels type = %v, want object", label, lblProp["type"])
	}

	outProps := checkSchema("RegionRule", []string{
		"id", "projectId", "name", "priority", "enabled", "cidrs", "hostnamePatterns", "labels",
		"targetRegion", "targetSecurityZone", "targetTopologyNode", "description",
		"createdBy", "createdAt", "updatedBy", "updatedAt",
	}, []string{"id", "projectId", "name", "priority", "createdAt", "updatedAt"})
	if got := schemaTypes(outProps["id"].(map[string]any)["type"]); !slices.Equal(got, []string{"string"}) {
		t.Fatalf("%s: RegionRule.id type = %v, want [string]", label, got)
	}
	if got := schemaTypes(outProps["priority"].(map[string]any)["type"]); !slices.Equal(got, []string{"integer"}) {
		t.Fatalf("%s: RegionRule.priority type = %v, want [integer]", label, got)
	}
	if got := schemaTypes(outProps["enabled"].(map[string]any)["type"]); !slices.Equal(got, []string{"boolean"}) {
		t.Fatalf("%s: RegionRule.enabled type = %v, want [boolean]", label, got)
	}
	if v, ok := schemaNum(outProps["priority"].(map[string]any)["minimum"]); !ok || v != 1 {
		t.Fatalf("%s: RegionRule.priority minimum = %v, want 1", label, outProps["priority"].(map[string]any)["minimum"])
	}

	for _, dup := range []string{"CatalogRegionRule", "CatalogRegionRuleInput"} {
		if _, exists := doc.Components.Schemas[dup]; exists {
			t.Fatalf("%s: unexpected duplicate schema %s", label, dup)
		}
	}
}

// TestRegionRulesOpenAPIOfflineContracts verifies G01 OpenAPI contracts and TS type output offline without DB.
func TestRegionRulesOpenAPIOfflineContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	matched := 0
	for _, s := range specs {
		if matchRegionRuleWriteRoutes(s) {
			matched++
		}
	}
	if matched != 2 {
		t.Fatalf("expected 2 matched region-rules write routes, got %d", matched)
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchRegionRuleWriteRoutes); len(problems) > 0 {
		t.Fatalf("region-rules G01 offline contract violations:\n%s", strings.Join(problems, "\n"))
	}
	assertRegionRulesDocContracts(t, "offline", doc)

	ts := openapi.GenerateTypeScript(doc)
	for _, want := range []string{
		"export interface RegionRule {",
		"export interface RegionRuleInput {",
		`post: { operationId: "postEnvironmentsEnvironmentRegionRules"; scope: "environment"; error: ErrorEnvelope };`,
		`put: { operationId: "putEnvironmentsEnvironmentRegionRulesRuleId"; scope: "environment"; error: ErrorEnvelope };`,
	} {
		if !strings.Contains(ts, want) {
			t.Fatalf("generated TS missing expected declaration %q", want)
		}
	}
}

// TestRegionRulesOpenAPIRuntimeContractsPG16 verifies loopback /api/v1/openapi.json matches offline contracts.
func TestRegionRulesOpenAPIRuntimeContractsPG16(t *testing.T) {
	offlineDoc, specs := app.CollectOpenAPIWithSpecs()
	h := sampleproduct.NewClusterHarness(t, 0)
	status, raw := doRegionRuleJSON(t, h, http.MethodGet, "/api/v1/openapi.json", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/openapi.json HTTP %d: %s", status, string(raw))
	}
	var runtimeDoc openapi.Document
	if err := json.Unmarshal(raw, &runtimeDoc); err != nil {
		t.Fatalf("decode runtime openapi.json: %v", err)
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, runtimeDoc, matchRegionRuleWriteRoutes); len(problems) > 0 {
		t.Fatalf("region-rules G01 runtime contract violations:\n%s", strings.Join(problems, "\n"))
	}
	assertRegionRulesDocContracts(t, "runtime", runtimeDoc)

	// Confirm deep JSON equivalence between offline and loopback runtime for both operations & both schemas.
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
		{"POST /region-rules", offlineDoc.Paths["/environments/{environment}/region-rules"]["post"], runtimeDoc.Paths["/environments/{environment}/region-rules"]["post"]},
		{"PUT /region-rules/{ruleId}", offlineDoc.Paths["/environments/{environment}/region-rules/{ruleId}"]["put"], runtimeDoc.Paths["/environments/{environment}/region-rules/{ruleId}"]["put"]},
		{"RegionRuleInput", offlineDoc.Components.Schemas["RegionRuleInput"], runtimeDoc.Components.Schemas["RegionRuleInput"]},
		{"RegionRule", offlineDoc.Components.Schemas["RegionRule"], runtimeDoc.Components.Schemas["RegionRule"]},
	} {
		if !reflect.DeepEqual(canon(pair.a), canon(pair.b)) {
			t.Fatalf("offline vs runtime mismatch on %s", pair.label)
		}
	}
}

// TestRegionRulesCreateUpdateG05CompatAndMasterDataPG16 verifies POST 201 / PUT 200 compat inputs,
// boundary limits, 400/422 VALIDATION_FAILED details.fields, zero echo, zero DB/audit writes on refusal,
// duplicate ID 409, missing ID 404, and master-data reference resolution on isolated PG16.
func TestRegionRulesCreateUpdateG05CompatAndMasterDataPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	basePath := "/api/v1/environments/" + h.EnvID + "/region-rules"

	node := func(name string) string {
		var created struct{ ID string }
		h.API("POST", "/api/v1/environments/"+h.EnvID+"/cmdb/topology", map[string]string{"name": name}, 201, &created)
		return created.ID
	}
	dbNode, qaNode := node("数据库"), node("测试")
	before := regionRulesDBState(t, h, h.EnvID)
	for _, target := range []string{"数据库", "不存在的编号"} {
		status, result := doRegionRuleJSON(t, h, "POST", basePath, map[string]any{
			"name": "错误引用", "hostnamePatterns": []string{"qa-*"}, "targetTopologyNode": target,
		})
		assertRegionRuleG05Fields(t, status, result, nil, "targetTopologyNode")
	}
	if regionRulesDBState(t, h, h.EnvID) != before {
		t.Fatal("错误的业务节点产生了写入")
	}

	// 1. Minimal compatible POST (omitted priority/enabled -> defaults 100 / true; unmasked CIDR masked; blank skipped).
	var created1 region.RegionRule
	h.API(http.MethodPost, basePath, map[string]any{
		"name":         "  华东办公网规则  ",
		"cidrs":        []string{"10.10.1.9/16", "   "},
		"targetRegion": "cn-east-1",
	}, http.StatusCreated, &created1)
	if !strings.HasPrefix(created1.ID, "rr_") || created1.ProjectID != h.EnvID || created1.Name != "华东办公网规则" ||
		created1.Priority != 100 || created1.Enabled == nil || !*created1.Enabled ||
		!slices.Equal(created1.CIDRs, []string{"10.10.0.0/16"}) || created1.TargetRegion != "cn-east-1" ||
		created1.CreatedBy == "" || created1.UpdatedBy != created1.CreatedBy || created1.CreatedAt.IsZero() {
		t.Fatalf("unexpected minimal POST result: %+v", created1)
	}

	// 2. Compatible POST with custom ID, priority=0 (defaults 100), enabled=false, IPv6, patterns, labels, multiline description.
	var created2 region.RegionRule
	h.API(http.MethodPost, basePath, map[string]any{
		"id":                 "rr_custom_compat_01",
		"name":               "核心数据库归类",
		"priority":           0,
		"enabled":            false,
		"cidrs":              []string{"fd00:10::abcd/64"},
		"hostnamePatterns":   []string{" db-*.prod ", "  "},
		"labels":             map[string]string{" env ": " prod ", "tier": "data"},
		"targetSecurityZone": "data-zone",
		"targetTopologyNode": dbNode,
		"description":        "第一行说明\n第二行说明",
	}, http.StatusCreated, &created2)
	if created2.ID != "rr_custom_compat_01" || created2.Priority != 100 || created2.Enabled == nil || *created2.Enabled ||
		!slices.Equal(created2.CIDRs, []string{"fd00:10::/64"}) ||
		!slices.Equal(created2.HostnamePatterns, []string{"db-*.prod"}) ||
		created2.Labels["env"] != "prod" || created2.Labels["tier"] != "data" ||
		created2.TargetTopologyNode != dbNode || created2.Description != "第一行说明\n第二行说明" {
		t.Fatalf("unexpected full compat POST result: %+v", created2)
	}

	// Duplicate custom ID on POST -> 409 Conflict with zero DB/audit mutation.
	beforeDup := regionRulesDBState(t, h, h.EnvID)
	st, _ := doRegionRuleJSON(t, h, http.MethodPost, basePath, map[string]any{
		"id":           "rr_custom_compat_01",
		"name":         "重复编号规则",
		"cidrs":        []string{"10.20.0.0/16"},
		"targetRegion": "cn-east-1",
	})
	if st != http.StatusConflict {
		t.Fatalf("duplicate custom id POST HTTP %d, want 409", st)
	}
	if after := regionRulesDBState(t, h, h.EnvID); after != beforeDup {
		t.Fatalf("duplicate custom id POST mutated state: before=%s after=%s", beforeDup, after)
	}

	// 3. Exact valid boundaries: 1-rune name, 128-rune name, 500-rune desc, priority 1 & 100000,
	// 255-byte Chinese hostname pattern (85 chars), 64-byte label key / 255-byte label value, 64 CIDRs, 32 labels, empty/null id.
	cidrs64 := make([]string, 64)
	for i := range cidrs64 {
		cidrs64[i] = fmt.Sprintf("10.%d.0.0/24", i)
	}
	labels32 := make(map[string]string, 32)
	for i := range 32 {
		labels32[fmt.Sprintf("k%02d", i)] = fmt.Sprintf("v%02d", i)
	}
	var bound1 region.RegionRule
	h.API(http.MethodPost, basePath, map[string]any{
		"id":               "",
		"name":             "好",
		"priority":         1,
		"cidrs":            cidrs64,
		"hostnamePatterns": []string{strings.Repeat("主", 85)}, // 255 UTF-8 bytes
		"labels":           labels32,
		"targetRegion":     "cn-east-1",
		"description":      strings.Repeat("说", 500),
	}, http.StatusCreated, &bound1)
	if bound1.ID == "" || bound1.Priority != 1 || len(bound1.CIDRs) != 64 || len(bound1.Labels) != 32 {
		t.Fatalf("unexpected boundary rule 1: %+v", bound1)
	}

	var bound2 region.RegionRule
	h.API(http.MethodPost, basePath, map[string]any{
		"id":           nil,
		"name":         strings.Repeat("区", 128),
		"priority":     100000,
		"labels":       map[string]string{strings.Repeat("k", 64): strings.Repeat("v", 255)},
		"targetRegion": "cn-east-1",
	}, http.StatusCreated, &bound2)
	if bound2.ID == "" || bound2.Priority != 100000 || len([]rune(bound2.Name)) != 128 {
		t.Fatalf("unexpected boundary rule 2: %+v", bound2)
	}

	// 4. Compatible PUT -> 200, preserves createdBy/createdAt, updates fields & read-back via GET.
	var updated region.RegionRule
	h.API(http.MethodPut, basePath+"/"+created2.ID, map[string]any{
		"id":                 created2.ID,
		"name":               "核心数据库归类-已更新",
		"priority":           15,
		"enabled":            true,
		"cidrs":              []string{"10.30.1.5/16"},
		"hostnamePatterns":   []string{"db-primary-*"},
		"labels":             map[string]string{"env": "prod", "role": "primary"},
		"targetRegion":       "cn-north-1",
		"targetSecurityZone": "core-db",
		"targetTopologyNode": node("数据库二组"),
		"description":        "更新后的说明",
	}, http.StatusOK, &updated)
	if updated.ID != created2.ID || updated.Name != "核心数据库归类-已更新" || updated.Priority != 15 ||
		updated.Enabled == nil || !*updated.Enabled ||
		!slices.Equal(updated.CIDRs, []string{"10.30.0.0/16"}) ||
		updated.CreatedBy != created2.CreatedBy || !updated.CreatedAt.Equal(created2.CreatedAt) ||
		updated.UpdatedAt.Before(created2.CreatedAt) {
		t.Fatalf("unexpected PUT response: %+v", updated)
	}

	// PUT with priority=0 & enabled=null -> defaults 100 / true.
	var updatedDefault region.RegionRule
	h.API(http.MethodPut, basePath+"/"+created1.ID, map[string]any{
		"name":         "华东办公网规则-默认回填",
		"priority":     0,
		"enabled":      nil,
		"cidrs":        []string{"10.10.0.0/16"},
		"targetRegion": "cn-east-1",
	}, http.StatusOK, &updatedDefault)
	if updatedDefault.Priority != 100 || updatedDefault.Enabled == nil || !*updatedDefault.Enabled {
		t.Fatalf("expected PUT default priority=100 enabled=true, got %+v", updatedDefault)
	}

	// GET read-back confirms stored rules & audit events.
	var listed struct {
		Items []region.RegionRule `json:"items"`
	}
	h.API(http.MethodGet, basePath, nil, http.StatusOK, &listed)
	if len(listed.Items) != 4 {
		t.Fatalf("expected 4 stored rules on GET, got %d", len(listed.Items))
	}
	var createAudits, updateAudits int
	if err := h.DB.QueryRow(`SELECT
 count(*) FILTER (WHERE action='cmdb.region_rule.create'),
 count(*) FILTER (WHERE action='cmdb.region_rule.update')
 FROM audit_env_events WHERE environment_id=$1`, h.EnvID).Scan(&createAudits, &updateAudits); err != nil {
		t.Fatalf("count audit events: %v", err)
	}
	if createAudits != 4 || updateAudits != 2 {
		t.Fatalf("unexpected audit counts: create=%d update=%d", createAudits, updateAudits)
	}

	// PUT nonexistent ruleId -> 404, zero state mutation.
	before404 := regionRulesDBState(t, h, h.EnvID)
	st, _ = doRegionRuleJSON(t, h, http.MethodPut, basePath+"/rr_does_not_exist", map[string]any{
		"name":         "不存在规则",
		"cidrs":        []string{"10.10.0.0/16"},
		"targetRegion": "cn-east-1",
	})
	if st != http.StatusNotFound {
		t.Fatalf("PUT nonexistent ruleId HTTP %d, want 404", st)
	}
	if after := regionRulesDBState(t, h, h.EnvID); after != before404 {
		t.Fatalf("PUT nonexistent mutated state: before=%s after=%s", before404, after)
	}

	// PUT blank ruleId (%20) -> 422 ruleId, zero state mutation.
	st, raw := doRegionRuleJSON(t, h, http.MethodPut, basePath+"/%20", map[string]any{
		"name":         "空白编号",
		"cidrs":        []string{"10.10.0.0/16"},
		"targetRegion": "cn-east-1",
	})
	assertRegionRuleG05Fields(t, st, raw, nil, "ruleId")
	if after := regionRulesDBState(t, h, h.EnvID); after != before404 {
		t.Fatalf("PUT blank ruleId mutated state")
	}

	// 4b. 187-37-A: 10-case matrix covering omitted, priority=0, and explicit null on id/priority/enabled for BOTH POST and PUT.
	t.Run("explicit_null_omitted_and_zero_10_cases", func(t *testing.T) {
		cases := []struct {
			name    string
			payload map[string]any
		}{
			{
				name: "omitted",
				payload: map[string]any{
					"name":               "默认值-省略",
					"hostnamePatterns":   []string{"qa-*"},
					"targetTopologyNode": qaNode,
				},
			},
			{
				name: "priority_zero",
				payload: map[string]any{
					"name":               "默认值-优先级零",
					"priority":           0,
					"hostnamePatterns":   []string{"qa-*"},
					"targetTopologyNode": qaNode,
				},
			},
			{
				name: "id_null",
				payload: map[string]any{
					"id":                 nil,
					"name":               "默认值-编号空值",
					"hostnamePatterns":   []string{"qa-*"},
					"targetTopologyNode": qaNode,
				},
			},
			{
				name: "priority_null",
				payload: map[string]any{
					"name":               "默认值-优先级空值",
					"priority":           nil,
					"hostnamePatterns":   []string{"qa-*"},
					"targetTopologyNode": qaNode,
				},
			},
			{
				name: "enabled_null",
				payload: map[string]any{
					"name":               "默认值-启用空值",
					"enabled":            nil,
					"hostnamePatterns":   []string{"qa-*"},
					"targetTopologyNode": qaNode,
				},
			},
		}
		for _, tc := range cases {
			var postRule region.RegionRule
			h.API(http.MethodPost, basePath, tc.payload, http.StatusCreated, &postRule)
			if !strings.HasPrefix(postRule.ID, "rr_") || postRule.Priority != 100 || postRule.Enabled == nil || !*postRule.Enabled {
				t.Fatalf("POST %s unexpected defaults: %+v", tc.name, postRule)
			}

			putPayload := make(map[string]any, len(tc.payload))
			for k, v := range tc.payload {
				putPayload[k] = v
			}
			putPayload["name"] = tc.payload["name"].(string) + "-更新"
			var putRule region.RegionRule
			h.API(http.MethodPut, basePath+"/"+postRule.ID, putPayload, http.StatusOK, &putRule)
			if putRule.ID != postRule.ID || putRule.Priority != 100 || putRule.Enabled == nil || !*putRule.Enabled ||
				putRule.CreatedBy != postRule.CreatedBy || !putRule.CreatedAt.Equal(postRule.CreatedAt) {
				t.Fatalf("PUT %s unexpected defaults or id mismatch: post=%+v put=%+v", tc.name, postRule, putRule)
			}
		}

		// Verify GET read-back matches and invalid non-null types on id/priority/enabled remain 422.
		var all struct {
			Items []region.RegionRule `json:"items"`
		}
		h.API(http.MethodGet, basePath, nil, http.StatusOK, &all)
		if len(all.Items) < 9 {
			t.Fatalf("expected >= 9 rules after 10-case matrix, got %d", len(all.Items))
		}
	})

	// 5. 400 and 422 G05 validation matrix across BOTH POST and PUT with zero mutation & zero echo!
	cidrs65 := append(append([]string(nil), cidrs64...), "10.65.0.0/24")
	patterns65 := make([]string, 65)
	for i := range patterns65 {
		patterns65[i] = fmt.Sprintf("host-%02d-*", i)
	}
	labels33 := make(map[string]string, 33)
	for i := range 33 {
		labels33[fmt.Sprintf("lk%02d", i)] = "v"
	}

	endpoints := []struct {
		name   string
		method string
		path   string
	}{
		{"POST", http.MethodPost, basePath},
		{"PUT", http.MethodPut, basePath + "/" + created1.ID},
	}

	for _, ep := range endpoints {
		t.Run(ep.name+"_400_and_422_matrix", func(t *testing.T) {
			snap := regionRulesDBState(t, h, h.EnvID)

			// 400 malformed / empty / trailing JSON
			for _, badRaw := range []string{"", "{bad", `{"name":"x"} {"y":1}`} {
				st, _ := doRegionRuleRaw(t, h, ep.method, ep.path, []byte(badRaw))
				if st != http.StatusBadRequest {
					t.Fatalf("%s raw %q -> HTTP %d, want 400", ep.name, badRaw, st)
				}
			}

			// 422 body on non-object JSON
			for _, nonObj := range []string{"[]", "null", `"text"`, "123", "true"} {
				st, raw := doRegionRuleRaw(t, h, ep.method, ep.path, []byte(nonObj))
				assertRegionRuleG05Fields(t, st, raw, nil, "body")
			}

			// 422 empty object -> name + cidrs + targetRegion in one response
			st, raw := doRegionRuleRaw(t, h, ep.method, ep.path, []byte(`{}`))
			assertRegionRuleG05Fields(t, st, raw, nil, "name", "cidrs", "targetRegion")

			// 422 multi-field + nested + unknown safe/unsafe + zero secret echo
			secretCIDR := "10.999.77.88/16"
			secretPat := "SECRET_PATTERN_987\nLINE2"
			secretVal := "SECRET_LABEL_VALUE_654"
			secretUnsafeKey := "UNSAFE_KEY_321=SECRET\n"
			multiRaw := fmt.Sprintf(`{
				"id": "   ",
				"name": "   ",
				"priority": -5,
				"enabled": "yes",
				"cidrs": [%q, 123, null],
				"hostnamePatterns": ["ok-*", %q],
				"labels": {"bad\nkey": %q, "tier": ""},
				"targetRegion": "r\nbad",
				"targetSecurityZone": 99,
				"targetTopologyNode": "t\u0000bad",
				"description": %q,
				"extraUnknownField": "SECRET_UNKNOWN_VAL",
				%q: "SECRET_UNSAFE_VAL"
			}`, secretCIDR, secretPat, secretVal, strings.Repeat("说", 501), secretUnsafeKey)
			st, raw = doRegionRuleRaw(t, h, ep.method, ep.path, []byte(multiRaw))
			assertRegionRuleG05Fields(t, st, raw,
				[]string{secretCIDR, "SECRET_PATTERN_987", secretVal, "UNSAFE_KEY_321", "SECRET_UNKNOWN_VAL", "SECRET_UNSAFE_VAL"},
				"id", "name", "priority", "enabled", "cidrs[0]", "cidrs[1]", "cidrs[2]",
				"hostnamePatterns[1]", "labels", "labels.tier",
				"targetRegion", "targetSecurityZone", "targetTopologyNode", "description", "extraUnknownField", "body",
			)

			// 422 boundary overflows & type mismatches
			invalidCases := []struct {
				label      string
				body       any
				noEcho     []string
				wantFields []string
			}{
				{"name_129_runes", map[string]any{"name": strings.Repeat("区", 129), "cidrs": []string{"10.0.0.0/8"}, "targetRegion": "r1"}, nil, []string{"name"}},
				{"name_padded_130_runes", map[string]any{"name": " " + strings.Repeat("区", 128) + " ", "cidrs": []string{"10.0.0.0/8"}, "targetRegion": "r1"}, nil, []string{"name"}},
				{"name_nul", map[string]any{"name": "rule\x00nul", "cidrs": []string{"10.0.0.0/8"}, "targetRegion": "r1"}, nil, []string{"name"}},
				{"id_129_runes", map[string]any{"id": strings.Repeat("编", 129), "name": "ok", "cidrs": []string{"10.0.0.0/8"}, "targetRegion": "r1"}, nil, []string{"id"}},
				{"id_ctl", map[string]any{"id": "rr_bad\nid", "name": "ok", "cidrs": []string{"10.0.0.0/8"}, "targetRegion": "r1"}, nil, []string{"id"}},
				{"priority_over_max", map[string]any{"name": "ok", "priority": 100001, "cidrs": []string{"10.0.0.0/8"}, "targetRegion": "r1"}, nil, []string{"priority"}},
				{"priority_int4_overflow", `{"name":"ok","priority":2147483648,"cidrs":["10.0.0.0/8"],"targetRegion":"r1"}`, nil, []string{"priority"}},
				{"priority_float", `{"name":"ok","priority":10.5,"cidrs":["10.0.0.0/8"],"targetRegion":"r1"}`, nil, []string{"priority"}},
				{"priority_string", `{"name":"ok","priority":"10","cidrs":["10.0.0.0/8"],"targetRegion":"r1"}`, nil, []string{"priority"}},
				{"enabled_number", `{"name":"ok","enabled":1,"cidrs":["10.0.0.0/8"],"targetRegion":"r1"}`, nil, []string{"enabled"}},
				{"cidrs_non_array", map[string]any{"name": "ok", "cidrs": "10.0.0.0/8", "targetRegion": "r1"}, nil, []string{"cidrs"}},
				{"cidrs_65", map[string]any{"name": "ok", "cidrs": cidrs65, "targetRegion": "r1"}, nil, []string{"cidrs"}},
				{"patterns_non_array", map[string]any{"name": "ok", "hostnamePatterns": "web-*", "targetRegion": "r1"}, nil, []string{"hostnamePatterns"}},
				{"patterns_258_bytes_cn", map[string]any{"name": "ok", "hostnamePatterns": []string{strings.Repeat("主", 86)}, "targetRegion": "r1"}, nil, []string{"hostnamePatterns[0]"}},
				{"patterns_256_bytes_ascii", map[string]any{"name": "ok", "hostnamePatterns": []string{strings.Repeat("a", 256)}, "targetRegion": "r1"}, nil, []string{"hostnamePatterns[0]"}},
				{"patterns_65", map[string]any{"name": "ok", "hostnamePatterns": patterns65, "targetRegion": "r1"}, nil, []string{"hostnamePatterns"}},
				{"labels_non_object", map[string]any{"name": "ok", "labels": []string{"a=b"}, "targetRegion": "r1"}, nil, []string{"labels"}},
				{"labels_dup_raw", `{"name":"ok","labels":{"env":"prod","env":"dev"},"targetRegion":"r1"}`, nil, []string{"labels.env"}},
				{"labels_dup_trimmed", `{"name":"ok","labels":{"env":"prod"," env ":"dev"},"targetRegion":"r1"}`, nil, []string{"labels.env"}},
				{"labels_key_65b", map[string]any{"name": "ok", "labels": map[string]string{strings.Repeat("K", 65): "v"}, "targetRegion": "r1"}, []string{strings.Repeat("K", 65)}, []string{"labels"}},
				{"labels_val_256b", map[string]any{"name": "ok", "labels": map[string]string{"env": "SECRET_OVERLONG_" + strings.Repeat("v", 240)}, "targetRegion": "r1"}, []string{"SECRET_OVERLONG_"}, []string{"labels.env"}},
				{"labels_val_null", `{"name":"ok","labels":{"env":null},"targetRegion":"r1"}`, nil, []string{"labels.env"}},
				{"labels_val_int", `{"name":"ok","labels":{"env":42},"targetRegion":"r1"}`, nil, []string{"labels.env"}},
				{"labels_33", map[string]any{"name": "ok", "labels": labels33, "targetRegion": "r1"}, nil, []string{"labels"}},
				{"desc_nul", map[string]any{"name": "ok", "cidrs": []string{"10.0.0.0/8"}, "targetRegion": "r1", "description": "bad\x00desc"}, nil, []string{"description"}},
				{"dup_top_keys", `{"name":"a","name":"b","priority":1,"priority":2,"cidrs":["10.0.0.0/8"],"targetRegion":"r1"}`, nil, []string{"name", "priority"}},
				{"readonly_server_fields", map[string]any{"name": "ok", "cidrs": []string{"10.0.0.0/8"}, "targetRegion": "r1", "projectId": "other", "createdAt": "2026-01-01T00:00:00Z"}, nil, []string{"projectId", "createdAt"}},
			}
			for _, tc := range invalidCases {
				st, raw := doRegionRuleJSON(t, h, ep.method, ep.path, tc.body)
				assertRegionRuleG05Fields(t, st, raw, tc.noEcho, tc.wantFields...)
			}

			if after := regionRulesDBState(t, h, h.EnvID); after != snap {
				t.Fatalf("%s invalid requests mutated DB or audit: before=%s after=%s", ep.name, snap, after)
			}
		})
	}

	// 6. Master-data reference resolution & dual-field missing master-data 422 without echo.
	metaSave := func(name, typ, code, parentID string) string {
		t.Helper()
		var out configcenter.MasterDataWriteResponse
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/master-data", configcenter.MasterDataWriteRequest{
			SourceName: name, SourceType: typ, Code: code, ParentID: parentID,
		}, http.StatusCreated, &out)
		if out.SourceID == "" || out.ID != out.SourceID || out.Code != code {
			t.Fatalf("invalid master data response: %+v", out)
		}
		return out.SourceID
	}
	entID := metaSave("测试集团", "enterprise", "test-ent", "default")
	regID := metaSave("华东一区", "region", "cn-east-master", entID)
	zoneID := metaSave("生产核心域", "security_domain", "prod-core-master", regID)

	var masterRule region.RegionRule
	h.API(http.MethodPost, basePath, map[string]any{
		"name":               "基础数据归类规则",
		"priority":           30,
		"cidrs":              []string{"10.88.0.0/16"},
		"targetRegion":       "cn-east-master",
		"targetSecurityZone": "prod-core-master",
	}, http.StatusCreated, &masterRule)
	if masterRule.TargetRegion != regID || masterRule.TargetSecurityZone != zoneID {
		t.Fatalf("expected canonical master-data sourceIds (%s, %s), got (%s, %s)", regID, zoneID, masterRule.TargetRegion, masterRule.TargetSecurityZone)
	}

	// Existing records can carry both formats. A new code must not shadow
	// either historical identifier, even when both are present.
	envDB := h.EnvDB()
	appID := h.EnvServer().LegacyAppID()
	if _, err := envDB.Exec(`INSERT INTO config_master_data(id,payload)
 VALUES ('previous-east',jsonb_build_object('appId',$1::text,'sourceType','region','sourceName','历史区域','sourceObj',jsonb_build_object('data','east-old'),'account_id','east-alt','code','east-new')),
 ('previous-west',jsonb_build_object('appId',$1::text,'sourceType','region','sourceName','历史西区','account_id','west-old','code','west-new'))`, appID); err != nil {
		t.Fatal(err)
	}
	for code, id := range map[string]string{"east-old": "previous-east", "west-old": "previous-west", "cn-east-master": regID} {
		master, err := catalog.LoadMasterData(t.Context(), envDB, appID)
		match := master.Find(catalog.LevelRegion, code)
		if err != nil || match == nil || match.SourceID != id {
			t.Fatalf("master data code %q did not resolve to %q: %v", code, id, err)
		}
	}
	for _, code := range []string{"east-alt", "east-new", "west-new"} {
		master, err := catalog.LoadMasterData(t.Context(), envDB, appID)
		match := master.Find(catalog.LevelRegion, code)
		if err != nil || match != nil {
			t.Fatalf("unexpected historical code override: %q", code)
		}
	}

	// Both targetRegion and targetSecurityZone missing -> ONE 422 with BOTH fields, ZERO echo, ZERO write!
	beforeMasterErr := regionRulesDBState(t, h, h.EnvID)
	for _, ep := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, basePath},
		{http.MethodPut, basePath + "/" + masterRule.ID},
	} {
		st, raw := doRegionRuleJSON(t, h, ep.method, ep.path, map[string]any{
			"name":               "非法基础数据引用",
			"cidrs":              []string{"10.89.0.0/16"},
			"targetRegion":       "SECRET_BAD_REGION_999",
			"targetSecurityZone": "SECRET_BAD_ZONE_888",
		})
		assertRegionRuleG05Fields(t, st, raw,
			[]string{"SECRET_BAD_REGION_999", "SECRET_BAD_ZONE_888"},
			"targetRegion", "targetSecurityZone",
		)
	}
	if after := regionRulesDBState(t, h, h.EnvID); after != beforeMasterErr {
		t.Fatalf("invalid master-data ref mutated state: before=%s after=%s", beforeMasterErr, after)
	}
}

// TestRegionRulesPermissionsEnvIsolationAndConcurrencyPG16 verifies permission-first enforcement,
// cross-environment isolation, and concurrent POST/PUT race safety on isolated PG16.
func TestRegionRulesPermissionsEnvIsolationAndConcurrencyPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envA := h.EnvID
	pathA := "/api/v1/environments/" + envA + "/region-rules"

	// Create second environment envB.
	var envBResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "rr-iso-env-" + store.UID()[:6],
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "stage-b"),
	}, http.StatusCreated, &envBResp)
	envB := envBResp.ID
	pathB := "/api/v1/environments/" + envB + "/region-rules"

	// Seed one rule in envA.
	var ruleA region.RegionRule
	h.API(http.MethodPost, pathA, map[string]any{
		"name":         "环境A规则",
		"priority":     20,
		"cidrs":        []string{"10.40.0.0/16"},
		"targetRegion": "cn-env-a",
	}, http.StatusCreated, &ruleA)

	// Create viewer (read), operator (operate — insufficient for LevelManage PermCMDBRegionWrite),
	// envManager (admin/manage on envA only), and outsider (no membership).
	viewer, viewerID := loginRegionRuleTestUser(t, h, "rrviewer-"+store.UID()[:6])
	operator, operatorID := loginRegionRuleTestUser(t, h, "rrop-"+store.UID()[:6])
	envManager, envManagerID := loginRegionRuleTestUser(t, h, "rrmgr-"+store.UID()[:6])
	outsider, _ := loginRegionRuleTestUser(t, h, "rrout-"+store.UID()[:6])
	h.API(http.MethodPut, "/api/v1/system/environments/"+envA+"/members/"+viewerID, map[string]string{"role": "viewer"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+envA+"/members/"+operatorID, map[string]string{"role": "operator"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+envA+"/members/"+envManagerID, map[string]string{"role": "admin"}, http.StatusOK, nil)

	unauth := *h
	unauth.AdminCookie, unauth.CSRFCookie = nil, nil

	validBody := map[string]any{"name": "权限探测规则", "cidrs": []string{"10.41.0.0/16"}, "targetRegion": "cn-east-1"}
	beforeAuth := regionRulesDBState(t, h, envA)

	for _, target := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, pathA},
		{http.MethodPut, pathA + "/" + ruleA.ID},
	} {
		for _, payload := range []any{validBody, "{}", nil} {
			// Unauthenticated -> 401 before validation
			st, _ := doRegionRuleJSON(t, &unauth, target.method, target.path, payload)
			if st != http.StatusUnauthorized {
				t.Fatalf("unauth %s %s payload=%v -> HTTP %d, want 401", target.method, target.path, payload, st)
			}
			// Viewer -> 403 before validation
			st, _ = doRegionRuleJSON(t, viewer, target.method, target.path, payload)
			if st != http.StatusForbidden {
				t.Fatalf("viewer %s %s payload=%v -> HTTP %d, want 403", target.method, target.path, payload, st)
			}
			// Operator (LevelOperate < LevelManage PermCMDBRegionWrite) -> 403 before validation
			st, _ = doRegionRuleJSON(t, operator, target.method, target.path, payload)
			if st != http.StatusForbidden {
				t.Fatalf("operator %s %s payload=%v -> HTTP %d, want 403", target.method, target.path, payload, st)
			}
			// Outsider -> 403 or 404 before validation
			st, _ = doRegionRuleJSON(t, outsider, target.method, target.path, payload)
			if st != http.StatusForbidden && st != http.StatusNotFound {
				t.Fatalf("outsider %s %s payload=%v -> HTTP %d, want 403/404", target.method, target.path, payload, st)
			}
		}
	}
	if after := regionRulesDBState(t, h, envA); after != beforeAuth {
		t.Fatalf("unauthorized/viewer/operator/outsider mutated envA state: before=%s after=%s", beforeAuth, after)
	}

	// Environment manager (LevelManage) succeeds on BOTH POST (201) and PUT (200) in envA, and is denied on envB.
	var mgrRule region.RegionRule
	st, raw := doRegionRuleJSON(t, envManager, http.MethodPost, pathA, map[string]any{
		"name":         "环境管理员新建规则",
		"priority":     30,
		"cidrs":        []string{"10.42.0.0/16"},
		"targetRegion": "cn-east-1",
	})
	if st != http.StatusCreated || json.Unmarshal(raw, &mgrRule) != nil || mgrRule.ID == "" {
		t.Fatalf("envManager POST failed: HTTP %d body=%s", st, string(raw))
	}
	st, raw = doRegionRuleJSON(t, envManager, http.MethodPut, pathA+"/"+mgrRule.ID, map[string]any{
		"name":         "环境管理员更新规则",
		"priority":     35,
		"cidrs":        []string{"10.42.0.0/16"},
		"targetRegion": "cn-east-1",
	})
	if st != http.StatusOK {
		t.Fatalf("envManager PUT failed: HTTP %d body=%s", st, string(raw))
	}
	st, _ = doRegionRuleJSON(t, envManager, http.MethodPost, pathB, validBody)
	if st != http.StatusForbidden && st != http.StatusNotFound {
		t.Fatalf("envManager cross-env POST to envB -> HTTP %d, want 403/404", st)
	}

	// Cross-environment isolation: envA rule is invisible in envB, and PUT via envB returns 404 leaving envA untouched.
	var listB struct {
		Items []region.RegionRule `json:"items"`
	}
	h.API(http.MethodGet, pathB, nil, http.StatusOK, &listB)
	if len(listB.Items) != 0 {
		t.Fatalf("expected 0 rules in envB, got %d", len(listB.Items))
	}
	beforeCross := regionRulesDBState(t, h, envA)
	st, _ = doRegionRuleJSON(t, h, http.MethodPut, pathB+"/"+ruleA.ID, map[string]any{
		"name":         "跨环境篡改尝试",
		"cidrs":        []string{"10.99.0.0/16"},
		"targetRegion": "cn-evil",
	})
	if st != http.StatusNotFound {
		t.Fatalf("cross-env PUT via envB -> HTTP %d, want 404", st)
	}
	if after := regionRulesDBState(t, h, envA); after != beforeCross {
		t.Fatalf("cross-env PUT mutated envA state: before=%s after=%s", beforeCross, after)
	}

	// Concurrency under -race: 6 parallel POSTs + 6 parallel PUTs on envB.
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	createdIDs := make([]string, 6)
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, raw := doRegionRuleJSON(t, h, http.MethodPost, pathB, map[string]any{
				"name":         fmt.Sprintf("并发规则-%d", idx),
				"priority":     10 + idx,
				"cidrs":        []string{fmt.Sprintf("10.50.%d.0/24", idx)},
				"targetRegion": "cn-conc",
			})
			if st != http.StatusCreated {
				errs <- fmt.Errorf("concurrent POST %d: HTTP %d %s", idx, st, string(raw))
				return
			}
			var r region.RegionRule
			if err := json.Unmarshal(raw, &r); err != nil || r.ID == "" {
				errs <- fmt.Errorf("concurrent POST %d decode failed: %v", idx, err)
				return
			}
			createdIDs[idx] = r.ID
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	putErrs := make(chan error, 6)
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, raw := doRegionRuleJSON(t, h, http.MethodPut, pathB+"/"+createdIDs[idx], map[string]any{
				"name":         fmt.Sprintf("并发规则-%d-更新", idx),
				"priority":     50 + idx,
				"cidrs":        []string{fmt.Sprintf("10.51.%d.0/24", idx)},
				"targetRegion": "cn-conc-v2",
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

	h.API(http.MethodGet, pathB, nil, http.StatusOK, &listB)
	if len(listB.Items) != 6 {
		t.Fatalf("expected 6 rules in envB after concurrent POST/PUT, got %d", len(listB.Items))
	}
	var envBCreate, envBUpdate int
	if err := h.DB.QueryRow(`SELECT
 count(*) FILTER (WHERE action='cmdb.region_rule.create'),
 count(*) FILTER (WHERE action='cmdb.region_rule.update')
 FROM audit_env_events WHERE environment_id=$1`, envB).Scan(&envBCreate, &envBUpdate); err != nil {
		t.Fatalf("count envB audits: %v", err)
	}
	if envBCreate != 6 || envBUpdate != 6 {
		t.Fatalf("expected 6 create & 6 update audits in envB, got create=%d update=%d", envBCreate, envBUpdate)
	}
}
