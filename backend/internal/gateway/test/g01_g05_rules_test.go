package gateway_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"hiops/internal/app"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func assertGatewayRulesDocContracts(t *testing.T, label string, doc openapi.Document) {
	t.Helper()
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("%s: ISS-24 typos: %v", label, typos)
	}
	type routeExpect struct {
		method        string
		path          string
		opID          string
		successStatus string
		reqRef        string
		respRef       string
	}
	wants := []routeExpect{
		{"post", "/environments/{environment}/gateway/rules", "postEnvironmentsEnvironmentGatewayRules", "200", "#/components/schemas/NativeRuleInput", "#/components/schemas/RuleSaveResult"},
		{"put", "/environments/{environment}/gateway/rules/{id}", "putEnvironmentsEnvironmentGatewayRulesId", "200", "#/components/schemas/NativeRuleInput", "#/components/schemas/RuleSaveResult"},
		{"put", "/environments/{environment}/gateway/rules/{id}/auth", "putEnvironmentsEnvironmentGatewayRulesIdAuth", "200", "#/components/schemas/RuleAuthInput", "#/components/schemas/RuleAuthResult"},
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
			t.Fatalf("%s: %s %s invalid summary %q", label, w.method, w.path, summary)
		}
		rb, _ := op["requestBody"].(map[string]any)
		if reqd, _ := rb["required"].(bool); !reqd {
			t.Fatalf("%s: %s %s expected requestBody.required=true", label, w.method, w.path)
		}
		rbSchema := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if rbSchema["$ref"] != w.reqRef {
			t.Fatalf("%s: %s %s requestBody schema = %v, want $ref %s", label, w.method, w.path, rbSchema, w.reqRef)
		}
		responses := op["responses"].(map[string]any)
		okResp, _ := responses[w.successStatus].(map[string]any)
		if okResp == nil {
			t.Fatalf("%s: %s %s missing response %s", label, w.method, w.path, w.successStatus)
		}
		respSchema := okResp["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if respSchema["$ref"] != w.respRef {
			t.Fatalf("%s: %s %s response %s schema = %v, want $ref %s", label, w.method, w.path, w.successStatus, respSchema, w.respRef)
		}
	}

	checkSchema := func(name string, wantProps []string, wantRequired []string) map[string]any {
		t.Helper()
		raw, ok := doc.Components.Schemas[name].(map[string]any)
		if !ok {
			t.Fatalf("%s: missing schema %s", label, name)
		}
		props, _ := raw["properties"].(map[string]any)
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

	ruleProps := checkSchema("NativeRuleInput", []string{
		"name", "service", "routerId", "appId", "appKey",
		"method", "path", "queryKeys", "strictQueryKeys", "parameters",
		"description", "isLimit", "perMinute", "perHour", "perDay", "needAuthorize",
		"enabled", "default", "revision",
	}, []string{"name", "method", "path"})
	if fmt.Sprint(ruleProps["method"].(map[string]any)["enum"]) != "[GET POST PUT DELETE PATCH HEAD]" {
		t.Fatalf("%s: NativeRuleInput.method enum = %v", label, ruleProps["method"].(map[string]any)["enum"])
	}
	paramProps := checkSchema("Parameter", []string{"type", "source", "value", "targetIn", "target"}, []string{"type", "targetIn", "target"})
	if fmt.Sprint(paramProps["type"].(map[string]any)["enum"]) != "[query header body static]" {
		t.Fatalf("%s: Parameter.type enum = %v", label, paramProps["type"].(map[string]any)["enum"])
	}
	checkSchema("RuleSaveResult", []string{"id", "revision"}, nil)
	authFields := []string{"revision", "needAuthorize", "authAppIds"}
	checkSchema("RuleAuthInput", authFields, authFields)
	checkSchema("RuleAuthResult", append([]string{"id"}, authFields...), authFields)

	// Confirm zero duplicate Gateway*-prefixed schemas across all 7 management write routes.
	for _, dup := range []string{
		"GatewayRouterInput", "GatewayUnifiedRouterView", "GatewayUpstream", "GatewayUpstreamInput", "GatewayUpstreamUpdateInput",
		"GatewayNativeRuleInput", "GatewayParameter", "GatewayRuleSaveResult", "GatewayRuleAuthInput", "GatewayRuleAuthResult",
	} {
		if _, exists := doc.Components.Schemas[dup]; exists {
			t.Fatalf("%s: unexpected duplicate schema %s", label, dup)
		}
	}
}

// TestGatewayRulesManageOpenAPIOfflineAndRuntimeContracts verifies G01 contracts for all 7
// gateway management write routes (the 4 routes from #204 plus the 3 rules routes from #205)
// both offline and via live /api/v1/openapi.json.
func TestGatewayRulesManageOpenAPIOfflineAndRuntimeContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	matchSeven := func(spec httpx.RouteSpec) bool {
		if spec.Method != http.MethodPost && spec.Method != http.MethodPut {
			return false
		}
		switch spec.Pattern {
		case "/environments/{environment}/gateway/routers",
			"/environments/{environment}/gateway/routers/{id}",
			"/environments/{environment}/gateway/upstreams",
			"/environments/{environment}/gateway/upstreams/{id}",
			"/environments/{environment}/gateway/rules",
			"/environments/{environment}/gateway/rules/{id}",
			"/environments/{environment}/gateway/rules/{id}/auth":
			return true
		default:
			return false
		}
	}
	matched := 0
	for _, s := range specs {
		if matchSeven(s) {
			matched++
		}
	}
	if matched != 7 {
		t.Fatalf("expected 7 matched gateway management write routes, got %d", matched)
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchSeven); len(problems) > 0 {
		t.Fatalf("gateway G01 contract violations:\n%s", strings.Join(problems, "\n"))
	}
	assertGatewayManageDocContracts(t, "offline-prior4", doc)
	assertGatewayRulesDocContracts(t, "offline-rules3", doc)

	h := sampleproduct.NewClusterHarness(t, 0)
	status, raw := doHarnessJSON(t, h, http.MethodGet, "/api/v1/openapi.json", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/openapi.json HTTP %d: %s", status, string(raw))
	}
	var runtimeDoc openapi.Document
	if err := json.Unmarshal(raw, &runtimeDoc); err != nil {
		t.Fatalf("decode runtime openapi.json: %v", err)
	}
	assertGatewayManageDocContracts(t, "runtime-prior4", runtimeDoc)
	assertGatewayRulesDocContracts(t, "runtime-rules3", runtimeDoc)
}

// TestGatewayRulesManagementPG16 verifies single/multi-field/nested validation,
// secret non-echo, zero DB writes on rejection, 403 protected-header preservation,
// list/detail read-back, and RuleAuth validation across POST /rules, PUT /rules/{id},
// and PUT /rules/{id}/auth on isolated PG16.
func TestGatewayRulesManagementPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	upstreamSrv, hostPort := newLoopbackHTTPSUpstream(t)
	db := h.EnvDB()
	rulesPath := "/api/v1/environments/" + h.EnvID + "/gateway/rules"
	routersPath := "/api/v1/environments/" + h.EnvID + "/gateway/routers"
	upstreamsPath := "/api/v1/environments/" + h.EnvID + "/gateway/upstreams"

	// Seed one active upstream, one disabled upstream, and one router (reusing #204 routes).
	h.API(http.MethodPost, upstreamsPath, map[string]any{
		"alias": "orders-api", "name": "订单上游", "baseUrl": upstreamSrv.URL, "timeoutMs": 5000, "enabled": true,
	}, http.StatusCreated, nil)
	h.API(http.MethodPost, upstreamsPath, map[string]any{
		"alias": "disabled-api", "name": "停用上游", "baseUrl": upstreamSrv.URL, "timeoutMs": 5000, "enabled": false,
	}, http.StatusCreated, nil)
	var seededRouter gateway.UnifiedRouterView
	h.API(http.MethodPost, routersPath, map[string]any{
		"name": "规则联调路由", "urlType": "https", "domainName": hostPort, "isDefault": false,
	}, http.StatusCreated, &seededRouter)

	countRules := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM gateway_rules WHERE rule_kind='api'`).Scan(&n); err != nil {
			t.Fatalf("count rules: %v", err)
		}
		return n
	}

	// 1. Invalid POST /rules -> 422 VALIDATION_FAILED + details.fields + 0 DB writes.
	status, raw := doHarnessJSON(t, h, http.MethodPost, rulesPath, `{}`)
	assertG05Fields(t, status, raw, nil, "name", "method", "service", "perMinute")

	// Multi-field + nested parameters + queryKeys + secret non-echo.
	ruleSecrets := []string{"RuleSecretName99", "RuleSecretPath88", "RuleSecretQK77", "RuleSecretParam66"}
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name":        strings.Repeat("x", 151) + "RuleSecretName99",
		"service":     "orders-api",
		"method":      "TRACE",
		"path":        "/v1/RuleSecretPath88?token=bad",
		"description": strings.Repeat("d", 513),
		"isLimit":     true,
		"perMinute":   6001,
		"perHour":     -10,
		"perDay":      -20,
		"enabled":     false,
		"default":     true,
		"revision":    -1,
		"queryKeys":   []string{"okKey", "bad key RuleSecretQK77!", "okKey"},
		"parameters": []map[string]any{
			{"type": "query", "targetIn": "query", "source": "", "target": "", "value": "RuleSecretParam66"},
			{"type": "magic", "targetIn": "query", "source": "a", "target": "b"},
			{"type": "static", "targetIn": "invalidLoc", "target": ""},
		},
	})
	assertG05Fields(t, status, raw, ruleSecrets,
		"name", "method", "path", "description", "perMinute", "perHour", "perDay", "default", "revision",
		"queryKeys[1]", "queryKeys[2]",
		"parameters[0].source", "parameters[0].target", "parameters[0].value",
		"parameters[1].type",
		"parameters[2].targetIn", "parameters[2].target",
	)

	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name": "限额边界", "service": "orders-api", "method": "GET", "path": "/orders", "isLimit": false,
		"perMinute": 6001, "perHour": 360001, "perDay": 8640001,
	})
	assertG05Fields(t, status, raw, nil, "perMinute", "perHour", "perDay")

	// Nested wrong types, unknown nested & top-level fields, duplicate keys, secret non-echo.
	nestedSecrets := []string{"NestedRuleSec1", "NestedRuleSec2", "NestedRuleSec3", "NestedRuleSec4"}
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, `{
		"name": {"k": "NestedRuleSec1"},
		"method": ["GET"],
		"service": 123,
		"queryKeys": ["validKey", {"bad": "NestedRuleSec2"}, "bad key!"],
		"parameters": [
			"not-an-object",
			{"type": "query", "targetIn": "query", "source": {"s": "NestedRuleSec3"}, "target": "region", "extraNested": "NestedRuleSec4"}
		],
		"perMinute": "100",
		"enabled": "true",
		"authAppIds": ["not-an-object"],
		"extraTop": {"secret": "NestedRuleSec4"}
	}`)
	assertG05Fields(t, status, raw, nestedSecrets,
		"name", "method", "service",
		"queryKeys[1]", "queryKeys[2]",
		"parameters[0]", "parameters[1].source", "parameters[1].extraNested",
		"perMinute", "enabled", "authAppIds", "extraTop",
	)

	// Duplicate top-level key and duplicate nested parameter key.
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, `{"name":"dup1","name":"dup2","service":"orders-api","method":"GET","path":"/v1/ok","perMinute":10,"enabled":true,"parameters":[{"type":"query","type":"header","targetIn": "query", "targetIn":"header","source":"a","target":"b"}]}`)
	assertG05Fields(t, status, raw, nil, "name", "parameters[0].type", "parameters[0].targetIn")

	// Report both missing references in a single response.
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name":      "缺失引用规则",
		"service":   "disabled-api",
		"routerId":  "no-such-router-id",
		"method":    "GET",
		"path":      "/v1/ref-check",
		"perMinute": 100,
		"enabled":   true,
	})
	assertG05Fields(t, status, raw, nil, "service", "routerId")

	// Protected header parameter MUST preserve 403 Forbidden (security invariant!).
	status, _ = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name":       "受保护头规则",
		"service":    "orders-api",
		"method":     "GET",
		"path":       "/v1/hdr-guard",
		"perMinute":  100,
		"enabled":    true,
		"parameters": []map[string]any{{"type": "header", "targetIn": "query", "source": "Authorization", "target": "X-Leak"}},
	})
	if status != http.StatusForbidden {
		t.Fatalf("protected header rule HTTP %d, want 403", status)
	}

	// Non-object JSON -> 422 body; malformed/trailing JSON -> 400.
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, `[]`)
	assertG05Fields(t, status, raw, nil, "body")
	for _, badSyntax := range []string{`{broken`, ``, `{}{}`} {
		status, _ = doHarnessJSON(t, h, http.MethodPost, rulesPath, badSyntax)
		if status != http.StatusBadRequest {
			t.Fatalf("POST rules malformed %q -> HTTP %d, want 400", badSyntax, status)
		}
	}
	if countRules() != 0 {
		t.Fatalf("invalid rule creates must write 0 rows, got %d", countRules())
	}

	// Rules are addressed by a fixed path and an upstream or registered router.
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name":            "订单查询接口",
		"appKey":          "orders-list",
		"service":         "orders-api",
		"method":          "GET",
		"path":            "/v1/orders",
		"queryKeys":       []string{"city", "status"},
		"strictQueryKeys": true,
		"parameters": []map[string]any{
			{"type": "query", "targetIn": "query", "source": "city", "target": "region"},
		},
		"description": "查询订单列表",
		"isLimit":     true,
		"perMinute":   200,
		"perHour":     2000,
		"perDay":      20000,
		"enabled":     true,
		"default":     true,
	})
	if status != http.StatusOK {
		t.Fatalf("POST valid rule HTTP %d: %s", status, string(raw))
	}
	var saved1 gateway.RuleSaveResult
	if err := json.Unmarshal(raw, &saved1); err != nil || saved1.ID == "" || saved1.Revision != 1 {
		t.Fatalf("unexpected POST rule result: %s (err=%v)", string(raw), err)
	}

	// An external key identifies just one rule in this environment.
	h.API(http.MethodPost, rulesPath, map[string]any{"name": "订单重名键", "appKey": "orders-list", "service": "orders-api", "method": "GET", "path": "/other", "isLimit": false}, http.StatusConflict, nil)
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name": "字段检查", "routerId": seededRouter.ID, "method": "GET", "isLimit": false,
		"upstreamAlias": "orders-api", "routerUrl": "retired", "targetUrl": "retired", "uriVariables": map[string]any{},
	})
	assertG05Fields(t, status, raw, nil, "upstreamAlias", "routerUrl", "targetUrl", "uriVariables", "path")
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name": "路径检查", "routerId": seededRouter.ID, "path": "/v1/{city", "method": "GET", "isLimit": false,
	})
	assertG05Fields(t, status, raw, nil, "path")

	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name":      "路由绑定规则",
		"routerId":  seededRouter.ID,
		"method":    "GET",
		"path":      "/v1/routed",
		"perMinute": 60,
		"enabled":   true,
	})
	if status != http.StatusOK {
		t.Fatalf("POST routerId rule HTTP %d: %s", status, string(raw))
	}

	// Verify GET /rules list and GET /rules/{id} detail read-back.
	status, raw = doHarnessJSON(t, h, http.MethodGet, rulesPath, nil)
	if status != http.StatusOK {
		t.Fatalf("GET rules list HTTP %d: %s", status, string(raw))
	}
	var ruleList struct {
		Items []gateway.UnifiedRuleView `json:"items"`
		Total int                       `json:"total"`
	}
	if err := json.Unmarshal(raw, &ruleList); err != nil || ruleList.Total != 2 {
		t.Fatalf("GET rules list mismatch: total=%d err=%v", ruleList.Total, err)
	}
	h.API(http.MethodGet, rulesPath+"?service=orders-api", nil, http.StatusOK, &ruleList)
	if ruleList.Total != 1 || len(ruleList.Items) != 1 || ruleList.Items[0].ID != saved1.ID || ruleList.Items[0].Service != "orders-api" || !slices.Equal(ruleList.Items[0].QueryKeys, []string{"city", "status"}) {
		t.Fatal("service filter or query keys changed")
	}

	status, raw = doHarnessJSON(t, h, http.MethodGet, rulesPath+"/"+saved1.ID, nil)
	if status != http.StatusOK {
		t.Fatalf("GET rule detail HTTP %d: %s", status, string(raw))
	}
	var detail struct {
		Rule gateway.UnifiedRuleView `json:"rule"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil || detail.Rule.ID != saved1.ID || detail.Rule.Name != "订单查询接口" || detail.Rule.Revision != 1 || len(detail.Rule.Parameters) != 1 {
		t.Fatalf("GET rule detail mismatch: %+v (err=%v)", detail.Rule, err)
	}

	// 3. Invalid PUT /rules/{id} -> 422 VALIDATION_FAILED + row unchanged in DB.
	status, raw = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+saved1.ID, map[string]any{
		"revision":  1,
		"name":      "",
		"service":   "orders-api",
		"method":    "INVALID",
		"path":      "no-leading-slash",
		"perMinute": 0,
		"enabled":   false,
		"default":   true,
	})
	assertG05Fields(t, status, raw, nil, "name", "method", "path", "perMinute", "default")
	var dbName string
	var dbRev int
	if err := db.QueryRow(`SELECT name, revision FROM gateway_rules WHERE rule_kind='api' AND id=$1`, saved1.ID).Scan(&dbName, &dbRev); err != nil || dbName != "订单查询接口" || dbRev != 1 {
		t.Fatalf("rejected PUT mutated rule row: name=%q rev=%d err=%v", dbName, dbRev, err)
	}

	// Valid PUT /rules/{id} (path {id} authoritative even if body omits id) + detail read-back.
	status, raw = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+saved1.ID, map[string]any{
		"name":      "订单查询接口-V2",
		"service":   "orders-api",
		"method":    "POST",
		"path":      "/v2/orders",
		"perMinute": 300,
		"enabled":   true,
		"default":   true,
		"revision":  1,
	})
	if status != http.StatusOK {
		t.Fatalf("PUT valid rule HTTP %d: %s", status, string(raw))
	}
	var putRes gateway.RuleSaveResult
	_ = json.Unmarshal(raw, &putRes)
	if putRes.ID != saved1.ID || putRes.Revision != 2 {
		t.Fatalf("unexpected PUT rule result: %+v", putRes)
	}

	// 4. PUT /rules/{id}/auth G05 validation + valid update + read-back + 404 missing id.
	authSecrets := []string{"AuthSecretApp1", "AuthSecretExtra3"}
	status, raw = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+saved1.ID+"/auth", `{
"revision":2,
		"needAuthorize": "yes",
		"authAppIds": ["valid-app", "   ", {"nested": "AuthSecretApp1"}],
		"extraAuth": {"token": "AuthSecretExtra3"}
	}`)
	assertG05Fields(t, status, raw, authSecrets,
		"needAuthorize", "authAppIds[1]", "authAppIds[2]", "extraAuth",
	)
	status, raw = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+saved1.ID+"/auth", `[]`)
	assertG05Fields(t, status, raw, nil, "body")
	status, _ = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+saved1.ID+"/auth", `{broken`)
	if status != http.StatusBadRequest {
		t.Fatalf("PUT rule auth malformed JSON -> HTTP %d, want 400", status)
	}
	// Verify rejected auth updates did NOT increment revision or mutate need_authorize.
	var dbNeedAuth bool
	if err := db.QueryRow(`SELECT need_authorize, revision FROM gateway_rules WHERE rule_kind='api' AND id=$1`, saved1.ID).Scan(&dbNeedAuth, &dbRev); err != nil || dbNeedAuth || dbRev != 2 {
		t.Fatalf("rejected PUT /auth mutated DB: needAuth=%v rev=%d err=%v", dbNeedAuth, dbRev, err)
	}

	// Valid PUT /rules/{id}/auth with deduplication -> 200 & revision bumped to 3.
	status, raw = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+saved1.ID+"/auth", map[string]any{
		"revision":      2,
		"needAuthorize": true,
		"authAppIds":    []string{"app-alpha", "app-alpha", "app-beta"},
	})
	if status != http.StatusOK {
		t.Fatalf("PUT valid rule auth HTTP %d: %s", status, string(raw))
	}
	var authRes gateway.RuleAuthResult
	if err := json.Unmarshal(raw, &authRes); err != nil || authRes.ID != saved1.ID || !authRes.NeedAuthorize || authRes.Revision != 3 || !slices.Equal(authRes.AuthAppIDs, []string{"app-alpha", "app-beta"}) {
		t.Fatalf("unexpected PUT /auth result: %s (err=%v)", string(raw), err)
	}

	// Verify GET /rules/{id} read-back reflects auth update and revision=3.
	status, raw = doHarnessJSON(t, h, http.MethodGet, rulesPath+"/"+saved1.ID, nil)
	if status != http.StatusOK {
		t.Fatalf("GET rule detail after auth HTTP %d: %s", status, string(raw))
	}
	_ = json.Unmarshal(raw, &detail)
	if !detail.Rule.NeedAuthorize || detail.Rule.Revision != 3 || len(detail.Rule.AuthAppIDs) != 2 {
		t.Fatalf("GET rule detail after auth mismatch: %+v", detail.Rule)
	}

	// PUT /rules/{id}/auth on nonexistent rule -> 404.
	status, _ = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/no-such-rule-id/auth", map[string]any{
		"revision":      1,
		"needAuthorize": true, "authAppIds": []string{"app-alpha"},
	})
	if status != http.StatusNotFound {
		t.Fatalf("PUT auth on missing rule HTTP %d, want 404", status)
	}
}

// TestGatewayRulesConcurrentRevisionAndConflictsPG16 covers duplicate names,
// concurrent edits and changes made from another tab.
func TestGatewayRulesConcurrentRevisionAndConflictsPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	upstreamSrv, _ := newLoopbackHTTPSUpstream(t)
	db := h.EnvDB()
	rulesPath := "/api/v1/environments/" + h.EnvID + "/gateway/rules"
	upstreamsPath := "/api/v1/environments/" + h.EnvID + "/gateway/upstreams"

	h.API(http.MethodPost, upstreamsPath, map[string]any{
		"alias": "conc-svc", "baseUrl": upstreamSrv.URL, "timeoutMs": 5000,
	}, http.StatusCreated, nil)

	// New rule with non-zero revision -> 409 Conflict, 0 rows written.
	status, _ := doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name": "非零初始修订规则", "service": "conc-svc", "method": "GET", "path": "/v1/c", "perMinute": 10, "enabled": true, "revision": 1,
	})
	if status != http.StatusConflict {
		t.Fatalf("POST new rule with revision=1 HTTP %d, want 409", status)
	}

	// Create two rules to test duplicate name 409 and concurrent revisions.
	var r1, r2 gateway.RuleSaveResult
	h.API(http.MethodPost, rulesPath, map[string]any{
		"name": "并发目标规则", "service": "conc-svc", "method": "GET", "path": "/v1/c1", "perMinute": 10, "enabled": true,
	}, http.StatusOK, &r1)
	h.API(http.MethodPost, rulesPath, map[string]any{
		"name": "并发重名对照", "service": "conc-svc", "method": "GET", "path": "/v1/c2", "perMinute": 10, "enabled": true, "default": true,
	}, http.StatusOK, &r2)

	// Duplicate name on POST and PUT -> 409.
	status, _ = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name": "并发目标规则", "service": "conc-svc", "method": "GET", "path": "/v1/dup", "perMinute": 10, "enabled": true,
	})
	if status != http.StatusConflict {
		t.Fatalf("POST duplicate rule name HTTP %d, want 409", status)
	}
	status, _ = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+r2.ID, map[string]any{
		"revision": 1,
		"name":     "并发目标规则", "service": "conc-svc", "method": "GET", "path": "/v1/c2", "perMinute": 10, "enabled": true,
	})
	if status != http.StatusConflict {
		t.Fatalf("PUT duplicate rule name HTTP %d, want 409", status)
	}

	// An update with a missing rule is rejected.
	status, _ = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/nonexistent-rule", map[string]any{
		"revision": 1,
		"name":     "不存在规则", "service": "conc-svc", "method": "GET", "path": "/v1/missing", "perMinute": 10, "enabled": true,
	})
	if status != http.StatusConflict {
		t.Fatalf("PUT missing rule HTTP %d, want 409", status)
	}

	// Concurrent updates must have exactly one winner per revision.
	const workers = 6
	runRace := func(label string, expectedRev int, makeReq func(i int) (string, string, map[string]any)) {
		t.Helper()
		start := make(chan struct{})
		type outcome struct {
			idx    int
			status int
			rev    int
			name   string
		}
		results := make([]outcome, workers)
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := range workers {
			go func(idx int) {
				defer wg.Done()
				method, path, body := makeReq(idx)
				<-start
				st, raw := doHarnessJSON(t, h, method, path, body)
				var res gateway.RuleSaveResult
				_ = json.Unmarshal(raw, &res)
				results[idx] = outcome{idx: idx, status: st, rev: res.Revision, name: body["name"].(string)}
			}(i)
		}
		close(start)
		wg.Wait()

		okCount, conflictCount := 0, 0
		winnerName := ""
		for _, r := range results {
			switch r.status {
			case http.StatusOK:
				okCount++
				winnerName = r.name
				if r.rev != expectedRev+1 {
					t.Fatalf("%s: winner revision = %d, want %d", label, r.rev, expectedRev+1)
				}
			case http.StatusConflict:
				conflictCount++
			default:
				t.Fatalf("%s: worker %d unexpected HTTP %d", label, r.idx, r.status)
			}
		}
		if okCount != 1 || conflictCount != workers-1 {
			t.Fatalf("%s: expected 1x200 + %dx409, got ok=%d conflict=%d (%+v)", label, workers-1, okCount, conflictCount, results)
		}
		var dbName string
		var dbRev int
		if err := db.QueryRow(`SELECT name, revision FROM gateway_rules WHERE rule_kind='api' AND id=$1`, r1.ID).Scan(&dbName, &dbRev); err != nil {
			t.Fatal(err)
		}
		if dbRev != expectedRev+1 || dbName != winnerName {
			t.Fatalf("%s: DB state mismatch: name=%q rev=%d, want name=%q rev=%d", label, dbName, dbRev, winnerName, expectedRev+1)
		}
	}

	// New rules cannot overwrite an existing rule by supplying its ID.
	status, raw := doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"id": r1.ID, "name": "覆盖已有规则", "service": "conc-svc", "method": "GET", "path": "/v1/c1", "perMinute": 10, "enabled": true,
	})
	assertG05Fields(t, status, raw, nil, "id")
	runRace("concurrent-PUT-rev1", 1, func(i int) (string, string, map[string]any) {
		return http.MethodPut, rulesPath + "/" + r1.ID, map[string]any{
			"revision": 1, "name": fmt.Sprintf("第一次并发-%d", i),
			"service": "conc-svc", "method": "GET", "path": "/v1/c1", "perMinute": 10 + i, "enabled": true,
		}
	})
	runRace("concurrent-PUT-rev2", 2, func(i int) (string, string, map[string]any) {
		return http.MethodPut, rulesPath + "/" + r1.ID, map[string]any{
			"revision": 2, "name": fmt.Sprintf("PUT并发-%d", i),
			"service": "conc-svc", "method": "GET", "path": "/v1/c1", "perMinute": 20 + i, "enabled": true,
		}
	})

	// Reject missing revisions and keep the revision unchanged on failure.
	status, raw = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+r1.ID, map[string]any{
		"name": "省略修订", "service": "conc-svc", "method": "GET", "path": "/v1/c1", "perMinute": 30, "enabled": true,
	})
	assertG05Fields(t, status, raw, nil, "revision")
	h.API(http.MethodPut, rulesPath+"/"+r1.ID+"/auth", map[string]any{
		"revision": 3, "needAuthorize": true, "authAppIds": []string{"app-x"},
	}, http.StatusOK, nil)
	status, _ = doHarnessJSON(t, h, http.MethodPut, rulesPath+"/"+r1.ID, map[string]any{
		"name": "过期修订", "service": "conc-svc", "method": "GET", "path": "/v1/c1", "perMinute": 30, "enabled": true, "revision": 3,
	})
	if status != http.StatusConflict {
		t.Fatalf("PUT with stale rev after /auth HTTP %d, want 409", status)
	}

	// Replacing the default changes both rules. Stale edits cannot steal it back.
	var r3 gateway.RuleSaveResult
	change := map[string]any{"name": "新默认", "service": "conc-svc", "method": "GET", "path": "/v1/c3", "perMinute": 10, "enabled": true, "default": true}
	h.API(http.MethodPost, rulesPath, change, http.StatusOK, &r3)
	change["revision"] = r2.Revision
	change["name"] = "过期改写默认"
	h.API(http.MethodPut, rulesPath+"/"+r2.ID, change, http.StatusConflict, nil)
	change["revision"] = r2.Revision + 1
	h.API(http.MethodPut, rulesPath+"/"+r2.ID, change, http.StatusOK, nil)
	h.API(http.MethodPut, rulesPath+"/"+r3.ID+"/auth", map[string]any{
		"revision": r3.Revision, "needAuthorize": true, "authAppIds": []string{"app-x"},
	}, http.StatusConflict, nil)
}

// TestGatewayRulesPermissionsAndEnvIsolationPG16 covers the rule lifecycle by role and environment.
func TestGatewayRulesPermissionsAndEnvIsolationPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	upstreamSrv, _ := newLoopbackHTTPSUpstream(t)

	var otherEnv struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name":      "gw-rule-iso-" + strings.ToLower(store.UID()[:8]),
		"class":     "staging",
		"stageRoot": t.TempDir(),
	}, http.StatusCreated, &otherEnv)
	envB := otherEnv.ID

	upstreamsA := "/api/v1/environments/" + h.EnvID + "/gateway/upstreams"
	rulesA := "/api/v1/environments/" + h.EnvID + "/gateway/rules"
	upstreamsB := "/api/v1/environments/" + envB + "/gateway/upstreams"
	rulesB := "/api/v1/environments/" + envB + "/gateway/rules"

	h.API(http.MethodPost, upstreamsA, map[string]any{"alias": "iso-svc", "baseUrl": upstreamSrv.URL}, http.StatusCreated, nil)
	h.API(http.MethodPost, upstreamsB, map[string]any{"alias": "iso-svc", "baseUrl": upstreamSrv.URL}, http.StatusCreated, nil)

	var seededRule gateway.RuleSaveResult
	h.API(http.MethodPost, rulesA, map[string]any{
		"name": "环境A规则", "service": "iso-svc", "method": "GET", "path": "/v1/iso", "perMinute": 50, "enabled": true,
	}, http.StatusOK, &seededRule)

	viewer, viewerID := loginGatewayTestUser(t, h, "gwrview-"+store.UID()[:6])
	operator, opID := loginGatewayTestUser(t, h, "gwrop-"+store.UID()[:6])
	outsider, _ := loginGatewayTestUser(t, h, "gwrout-"+store.UID()[:6])
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+viewerID, map[string]string{"level": "read"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+opID, map[string]string{"level": "operate"}, http.StatusOK, nil)

	unauth := *h
	unauth.AdminCookie, unauth.CSRFCookie = nil, nil

	validRule := map[string]any{"name": "越权规则", "service": "iso-svc", "method": "GET", "path": "/v1/unauth", "perMinute": 10, "enabled": true}
	validAuth := map[string]any{"revision": 1, "needAuthorize": true, "authAppIds": []string{"app-1"}}

	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, rulesA, validRule},
		{http.MethodPut, rulesA + "/" + seededRule.ID, validRule},
		{http.MethodPut, rulesA + "/" + seededRule.ID + "/auth", validAuth},
	} {
		if st, _ := doHarnessJSON(t, &unauth, tc.method, tc.path, tc.body); st != http.StatusUnauthorized {
			t.Fatalf("unauth %s %s -> HTTP %d, want 401", tc.method, tc.path, st)
		}
		if st, _ := doHarnessJSON(t, viewer, tc.method, tc.path, tc.body); st != http.StatusForbidden {
			t.Fatalf("viewer valid %s %s -> HTTP %d, want 403", tc.method, tc.path, st)
		}
		if st, _ := doHarnessJSON(t, viewer, tc.method, tc.path, `{}`); st != http.StatusForbidden {
			t.Fatalf("viewer invalid %s %s -> HTTP %d, want 403", tc.method, tc.path, st)
		}
		if st, _ := doHarnessJSON(t, outsider, tc.method, tc.path, tc.body); st != http.StatusNotFound && st != http.StatusForbidden {
			t.Fatalf("outsider %s %s -> HTTP %d, want 404/403", tc.method, tc.path, st)
		}
	}

	var added gateway.RuleSaveResult
	operator.API(http.MethodPost, rulesA, validRule, http.StatusOK, &added)
	validRule["revision"] = added.Revision
	operator.API(http.MethodPut, rulesA+"/"+added.ID, validRule, http.StatusOK, &added)
	validAuth["revision"] = added.Revision
	operator.API(http.MethodPut, rulesA+"/"+added.ID+"/auth", validAuth, http.StatusOK, nil)
	operator.API(http.MethodDelete, rulesA+"/"+added.ID, nil, http.StatusOK, nil)

	// Cross-environment isolation: envB cannot see, update, or modify auth of envA's rule.
	var listB struct {
		Items []gateway.UnifiedRuleView `json:"items"`
		Total int                       `json:"total"`
	}
	h.API(http.MethodGet, rulesB, nil, http.StatusOK, &listB)
	if listB.Total != 0 {
		t.Fatalf("envB leaked envA rules: %+v", listB)
	}
	if st, _ := doHarnessJSON(t, h, http.MethodGet, rulesB+"/"+seededRule.ID, nil); st != http.StatusNotFound {
		t.Fatalf("cross-env GET rule HTTP %d, want 404", st)
	}
	if st, _ := doHarnessJSON(t, h, http.MethodPut, rulesB+"/"+seededRule.ID, map[string]any{
		"revision": 1,
		"name":     "跨环境改写", "service": "iso-svc", "method": "GET", "path": "/v1/iso", "perMinute": 50, "enabled": true,
	}); st != http.StatusConflict {
		t.Fatalf("cross-env PUT rule HTTP %d, want 409", st)
	}
	if st, _ := doHarnessJSON(t, h, http.MethodPut, rulesB+"/"+seededRule.ID+"/auth", validAuth); st != http.StatusNotFound {
		t.Fatalf("cross-env PUT rule auth HTTP %d, want 404", st)
	}

	// Verify envA's rule remained completely untouched.
	db := h.EnvDB()
	var countA, revA int
	var nameA string
	var needAuthA bool
	if err := db.QueryRow(`SELECT count(*) FROM gateway_rules WHERE rule_kind='api'`).Scan(&countA); err != nil || countA != 1 {
		t.Fatalf("envA rule count = %d (err=%v), want 1", countA, err)
	}
	if err := db.QueryRow(`SELECT name, revision, need_authorize FROM gateway_rules WHERE rule_kind='api' AND id=$1`, seededRule.ID).Scan(&nameA, &revA, &needAuthA); err != nil || nameA != "环境A规则" || revA != 1 || needAuthA {
		t.Fatalf("envA rule mutated: name=%q rev=%d needAuth=%v err=%v", nameA, revA, needAuthA, err)
	}
}
