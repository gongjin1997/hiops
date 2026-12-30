package gateway_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func newLoopbackHTTPSUpstream(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return srv, u.Host
}

type routeExpect struct {
	method        string
	path          string
	opID          string
	successStatus string
	reqRef        string
	respRef       string
}

var gatewayWrites = []routeExpect{
	{"post", "/environments/{environment}/gateway/routers", "postEnvironmentsEnvironmentGatewayRouters", "201", "#/components/schemas/RouterInput", "#/components/schemas/UnifiedRouterView"},
	{"put", "/environments/{environment}/gateway/routers/{id}", "putEnvironmentsEnvironmentGatewayRoutersId", "200", "#/components/schemas/RouterInput", "#/components/schemas/UnifiedRouterView"},
	{"post", "/environments/{environment}/gateway/upstreams", "postEnvironmentsEnvironmentGatewayUpstreams", "201", "#/components/schemas/UpstreamInput", "#/components/schemas/Upstream"},
	{"put", "/environments/{environment}/gateway/upstreams/{id}", "putEnvironmentsEnvironmentGatewayUpstreamsId", "200", "#/components/schemas/UpstreamUpdateInput", "#/components/schemas/Upstream"},
	{"post", "/environments/{environment}/gateway/rules", "postEnvironmentsEnvironmentGatewayRules", "200", "#/components/schemas/NativeRuleInput", "#/components/schemas/RuleSaveResult"},
	{"put", "/environments/{environment}/gateway/rules/{id}", "putEnvironmentsEnvironmentGatewayRulesId", "200", "#/components/schemas/NativeRuleInput", "#/components/schemas/RuleSaveResult"},
	{"put", "/environments/{environment}/gateway/rules/{id}/auth", "putEnvironmentsEnvironmentGatewayRulesIdAuth", "200", "#/components/schemas/RuleAuthInput", "#/components/schemas/RuleAuthResult"},
}

func assertGatewayManageDocContracts(t *testing.T, label string, doc openapi.Document) {
	t.Helper()
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("%s: ISS-24 typos: %v", label, typos)
	}
	for _, w := range gatewayWrites {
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
		respContent, _ := okResp["content"].(map[string]any)
		respJSON, _ := respContent["application/json"].(map[string]any)
		respSchema, _ := respJSON["schema"].(map[string]any)
		if respSchema["$ref"] != w.respRef {
			t.Fatalf("%s: %s %s response %s schema = %v, want $ref %s", label, w.method, w.path, w.successStatus, respSchema, w.respRef)
		}
	}

	// Verify schemas & field constraints align with UI and handlers.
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

	routerProps := checkSchema("RouterInput", []string{"name", "urlType", "domainName", "isDefault"}, []string{"name", "urlType", "domainName"})
	urlTypeProp, _ := routerProps["urlType"].(map[string]any)
	if fmt.Sprint(urlTypeProp["enum"]) != "[https http]" {
		t.Fatalf("%s: RouterInput.urlType enum = %v", label, urlTypeProp["enum"])
	}
	checkSchema("UnifiedRouterView", []string{"id", "name", "urlType", "domainName", "isDefault", "enabled", "createdAt", "updatedAt"}, nil)

	upCreateProps := checkSchema("UpstreamInput", []string{"alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled"}, []string{"alias", "baseUrl"})
	if upCreateProps["alias"].(map[string]any)["pattern"] == "" {
		t.Fatalf("%s: UpstreamInput.alias missing pattern", label)
	}
	props := checkSchema("UpstreamUpdateInput", []string{"name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled"}, nil)
	if _, ok := props["alias"]; ok {
		t.Fatalf("%s: alias is immutable", label)
	}
	checkSchema("GatewayUpstreamList", []string{"items", "total"}, nil)
	checkSchema("Upstream", []string{"id", "alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled", "source", "createdAt", "updatedAt"}, nil)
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

	for _, dup := range []string{
		"GatewayRouterInput", "GatewayUnifiedRouterView", "GatewayUpstream", "GatewayUpstreamInput", "GatewayUpstreamUpdateInput",
		"GatewayNativeRuleInput", "GatewayParameter", "GatewayRuleSaveResult", "GatewayRuleAuthInput", "GatewayRuleAuthResult",
	} {
		if _, exists := doc.Components.Schemas[dup]; exists {
			t.Fatalf("%s: unexpected duplicate schema %s", label, dup)
		}
	}
}

func TestGatewayManageOpenAPI(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	match := func(spec httpx.RouteSpec) bool {
		return slices.ContainsFunc(gatewayWrites, func(w routeExpect) bool {
			return spec.Method == strings.ToUpper(w.method) && spec.Pattern == w.path
		})
	}
	matched := 0
	for _, s := range specs {
		if match(s) {
			matched++
		}
	}
	if matched != len(gatewayWrites) {
		t.Fatalf("匹配到 %d 个网关写接口，预期 %d 个", matched, len(gatewayWrites))
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, match); len(problems) > 0 {
		t.Fatalf("gateway contract violations:\n%s", strings.Join(problems, "\n"))
	}
	assertGatewayManageDocContracts(t, "offline", doc)
}

func TestGatewayManageRuntimeOpenAPIPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var doc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, http.StatusOK, &doc)
	assertGatewayManageDocContracts(t, "runtime", doc)
}

func TestGatewayWriteAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvDB()
	base := "/api/v1/environments/" + h.EnvID + "/gateway/"
	if _, err := env.Exec(`INSERT INTO gateway_rules(id,rule_kind,name,url_type,domain_name) VALUES('route','router','route','https','demo.invalid');
 INSERT INTO gateway_upstreams(id,alias,name,base_url) VALUES('up','orders','orders','https://demo.invalid')`); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"name": "订单查询", "method": "GET", "routerId": "route", "path": "/orders", "isLimit": false, "enabled": true}
	check := func(db *sql.DB, event, table, method, path string, input any) {
		t.Helper()
		defer testkit.SkipWrite(t, db, event, table)()
		h.API(method, base+path, input, http.StatusInternalServerError, nil)
	}
	check(env, "INSERT", "gateway_rules", "POST", "rules", body)
	check(env, "DELETE", "gateway_rules", "DELETE", "routers/route", nil)
	check(env, "DELETE", "gateway_upstreams", "DELETE", "upstreams/up", nil)
	check(h.DB, "INSERT", "audit_env_events", "POST", "rules", body)
	var rules, events int
	if err := env.QueryRow("SELECT count(*) FROM gateway_rules WHERE rule_kind='api'").Scan(&rules); err != nil || rules != 0 {
		t.Fatalf("rolled back rules=%d err=%v", rules, err)
	}
	if err := h.DB.QueryRow("SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'gateway.%'", h.EnvID).Scan(&events); err != nil || events != 0 {
		t.Fatalf("unexpected events=%d err=%v", events, err)
	}
	h.API("POST", base+"rules", body, 200, nil)
}

func TestGatewayRoutersManagementPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	_, hostPort := newLoopbackHTTPSUpstream(t)
	db := h.EnvDB()
	routersPath := "/api/v1/environments/" + h.EnvID + "/gateway/routers"

	countRouters := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM gateway_rules WHERE rule_kind='router'`).Scan(&n); err != nil {
			t.Fatalf("count routers: %v", err)
		}
		return n
	}

	// 1. Invalid create payloads -> 422 VALIDATION_FAILED + details.fields + 0 DB writes.
	status, raw := assettest.JSON(t, h, http.MethodPost, routersPath, `{}`)
	assettest.RequireFields(t, status, raw, nil, "name", "urlType", "domainName")
	if countRouters() != 0 {
		t.Fatalf("expected 0 routers after empty create, got %d", countRouters())
	}

	status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "   ",
		"urlType":    "   ",
		"domainName": "   ",
		"isDefault":  false,
	})
	assettest.RequireFields(t, status, raw, nil, "name", "urlType", "domainName")

	// Multi-field invalid values containing secrets -> ALL fields returned, ZERO secret echo.
	routerSecrets := []string{"TopSecretRouterName99", "TopSecretScheme88", "TopSecretPass77", "TopSecretTok66"}
	status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "bad!TopSecretRouterName99",
		"urlType":    "ftp://TopSecretScheme88",
		"domainName": "user:TopSecretPass77@127.0.0.1:8443?token=TopSecretTok66",
		"isDefault":  false,
	})
	assettest.RequireFields(t, status, raw, routerSecrets, "name", "urlType", "domainName")

	// Overlong name (>64) & domainName (>256).
	status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       strings.Repeat("a", 65),
		"urlType":    "https",
		"domainName": strings.Repeat("b", 257),
		"isDefault":  false,
	})
	assettest.RequireFields(t, status, raw, nil, "name", "domainName")

	// Nested objects/arrays & wrong types across all 4 fields + unknown nested field + secret non-echo.
	nestedSecrets := []string{"NestedSecretVal1", "NestedSecretVal2", "NestedExtraSecret3", "UnsafeKeySecret4"}
	status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, `{
		"name": {"nested": "NestedSecretVal1"},
		"urlType": ["https"],
		"domainName": 12345,
		"isDefault": "NestedSecretVal2",
		"extraNested": {"token": "NestedExtraSecret3"},
		"bad key https://u:UnsafeKeySecret4@h": "x"
	}`)
	assettest.RequireFields(t, status, raw, nestedSecrets, "name", "urlType", "domainName", "isDefault", "extraNested", "body")

	// Mis-nested wrapper object.
	status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, `{"router":{"name":"r1","urlType":"https","domainName":"127.0.0.1:8443"}}`)
	assettest.RequireFields(t, status, raw, nil, "router", "name", "urlType", "domainName")

	// Duplicate JSON key.
	status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, `{"name":"dup1","name":"dup2","urlType":"https","domainName":"127.0.0.1:8443"}`)
	assettest.RequireFields(t, status, raw, nil, "name")

	// Non-object JSON -> 422 body; malformed/trailing JSON -> 400.
	for _, nonObj := range []string{`[]`, `null`, `"hello"`, `123`} {
		status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, nonObj)
		assettest.RequireFields(t, status, raw, nil, "body")
	}
	for _, badSyntax := range []string{`{broken`, ``, `{}{}`} {
		status, _ = assettest.JSON(t, h, http.MethodPost, routersPath, badSyntax)
		if status != http.StatusBadRequest {
			t.Fatalf("POST routers malformed body %q -> HTTP %d, want 400", badSyntax, status)
		}
	}
	if countRouters() != 0 {
		t.Fatalf("invalid router creates must write 0 rows, got %d", countRouters())
	}

	// Create and read back the same scheme.
	status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "默认路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  true,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST valid router HTTP %d: %s", status, string(raw))
	}
	var r1 gateway.UnifiedRouterView
	if err := json.Unmarshal(raw, &r1); err != nil {
		t.Fatalf("decode created router: %v", err)
	}
	if r1.ID == "" || r1.Name != "默认路由" || r1.URLType != "https" || r1.DomainName != hostPort || !r1.IsDefault || !r1.Enabled {
		t.Fatalf("unexpected created router: %+v", r1)
	}

	// Replacing the default clears the previous flag atomically.
	status, raw = assettest.JSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "次选HTTP路由",
		"urlType":    "http",
		"domainName": "127.0.0.1:18080/v1",
		"isDefault":  true,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST second router HTTP %d: %s", status, string(raw))
	}
	var r2 gateway.UnifiedRouterView
	_ = json.Unmarshal(raw, &r2)

	// Duplicate name -> 409 Conflict.
	status, _ = assettest.JSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "默认路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  false,
	})
	if status != http.StatusConflict {
		t.Fatalf("duplicate router name HTTP %d, want 409", status)
	}

	// Verify GET /routers list read-back matches write results.
	status, raw = assettest.JSON(t, h, http.MethodGet, routersPath, nil)
	if status != http.StatusOK {
		t.Fatalf("GET routers HTTP %d: %s", status, string(raw))
	}
	var listResp struct {
		Items []gateway.UnifiedRouterView `json:"items"`
		Total int                         `json:"total"`
	}
	if err := json.Unmarshal(raw, &listResp); err != nil || listResp.Total != 2 {
		t.Fatalf("unexpected GET routers: %s (err=%v)", string(raw), err)
	}
	byID := map[string]gateway.UnifiedRouterView{}
	for _, it := range listResp.Items {
		byID[it.ID] = it
	}
	if byID[r1.ID].IsDefault || !byID[r2.ID].IsDefault || byID[r1.ID].URLType != "https" || byID[r2.ID].URLType != "http" {
		t.Fatalf("unexpected router list state: %+v", byID)
	}

	// 3. Invalid PUT edit -> 422 VALIDATION_FAILED + row unchanged in DB.
	status, raw = assettest.JSON(t, h, http.MethodPut, routersPath+"/"+r1.ID, map[string]any{
		"name":       "bad name!",
		"urlType":    "ws://",
		"domainName": "user:EditSecret55@127.0.0.1",
		"isDefault":  true,
	})
	assettest.RequireFields(t, status, raw, []string{"EditSecret55"}, "name", "urlType", "domainName")
	// Verify r1 & r2 unchanged after rejected PUT.
	var r1Name, r1Scheme string
	var r1Def, r2Def bool
	if err := db.QueryRow(`SELECT name, url_type, is_default FROM gateway_rules WHERE rule_kind='router' AND id=$1`, r1.ID).Scan(&r1Name, &r1Scheme, &r1Def); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT is_default FROM gateway_rules WHERE rule_kind='router' AND id=$1`, r2.ID).Scan(&r2Def); err != nil {
		t.Fatal(err)
	}
	if r1Name != "默认路由" || r1Scheme != "https" || r1Def || !r2Def {
		t.Fatalf("rejected PUT mutated DB: r1=(%q,%q,%v) r2Def=%v", r1Name, r1Scheme, r1Def, r2Def)
	}

	// PUT edit on nonexistent id -> 404, existing default preserved.
	status, _ = assettest.JSON(t, h, http.MethodPut, routersPath+"/no-such-router-id", map[string]any{
		"name":       "不存在的路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  true,
	})
	if status != http.StatusNotFound {
		t.Fatalf("PUT missing router HTTP %d, want 404", status)
	}
	if err := db.QueryRow(`SELECT is_default FROM gateway_rules WHERE rule_kind='router' AND id=$1`, r2.ID).Scan(&r2Def); err != nil || !r2Def {
		t.Fatalf("failed PUT on missing router must preserve existing default, got r2Def=%v err=%v", r2Def, err)
	}

	// PUT duplicate name -> 409.
	status, _ = assettest.JSON(t, h, http.MethodPut, routersPath+"/"+r1.ID, map[string]any{
		"name":       "次选HTTP路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  false,
	})
	if status != http.StatusConflict {
		t.Fatalf("PUT duplicate router name HTTP %d, want 409", status)
	}

	// Update the protocol and restore the default.
	status, raw = assettest.JSON(t, h, http.MethodPut, routersPath+"/"+r1.ID, map[string]any{
		"name":       "默认路由-已更新",
		"urlType":    "http",
		"domainName": hostPort,
		"isDefault":  true,
	})
	if status != http.StatusOK {
		t.Fatalf("PUT valid router HTTP %d: %s", status, string(raw))
	}
	var r1Updated gateway.UnifiedRouterView
	_ = json.Unmarshal(raw, &r1Updated)
	if r1Updated.Name != "默认路由-已更新" || r1Updated.URLType != "http" || !r1Updated.IsDefault {
		t.Fatalf("unexpected updated router: %+v", r1Updated)
	}
}

func TestGatewayUpstreamsManagementPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	upstreamSrv, _ := newLoopbackHTTPSUpstream(t)
	db := h.EnvDB()
	upstreamsPath := "/api/v1/environments/" + h.EnvID + "/gateway/upstreams"
	rulesPath := "/api/v1/environments/" + h.EnvID + "/gateway/rules"

	countUpstreams := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM gateway_upstreams`).Scan(&n); err != nil {
			t.Fatalf("count upstreams: %v", err)
		}
		return n
	}

	// 1. Invalid POST create cases -> 422 VALIDATION_FAILED + details.fields + 0 DB writes.
	status, raw := assettest.JSON(t, h, http.MethodPost, upstreamsPath, `{}`)
	fields := assettest.RequireFields(t, status, raw, nil, "alias", "baseUrl")
	for _, f := range fields {
		if f.Field == "name" {
			t.Fatalf("empty POST should not emit spurious name error when alias is missing: %+v", fields)
		}
	}

	// Multi-field invalid values with secrets (userinfo password, query token, bad health path).
	upSecrets := []string{"UpSecretPass99", "UpSecretQuery88", "UpSecretHealth77", "UpSecretAlias66"}
	status, raw = assettest.JSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
		"alias":           "bad alias UpSecretAlias66!",
		"name":            strings.Repeat("n", 151),
		"baseUrl":         "https://admin:UpSecretPass99@127.0.0.1:8443?api_key=UpSecretQuery88",
		"timeoutMs":       -5,
		"healthCheckPath": "/healthz?token=UpSecretHealth77",
		"description":     strings.Repeat("d", 513),
		"enabled":         true,
	})
	assettest.RequireFields(t, status, raw, upSecrets, "alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description")

	// Outbound security policy denial on literal link-local metadata IP (zero external network/DNS).
	status, raw = assettest.JSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
		"alias":   "blocked-meta",
		"baseUrl": "https://169.254.169.254",
	})
	assettest.RequireFields(t, status, raw, []string{"169.254.169.254"}, "baseUrl")

	// Nested objects/arrays & wrong JSON types across all 7 fields + unknown field.
	nestedUpSecrets := []string{"NestedUpSecret1", "NestedUpSecret2", "NestedUpSecret3"}
	status, raw = assettest.JSON(t, h, http.MethodPost, upstreamsPath, `{
		"alias": {"v": "NestedUpSecret1"},
		"name": ["bad"],
		"baseUrl": {"url": "https://u:NestedUpSecret2@127.0.0.1"},
		"timeoutMs": "fast",
		"healthCheckPath": {"p": "/healthz"},
		"description": 42,
		"enabled": "yes",
		"extraObj": {"secret": "NestedUpSecret3"}
	}`)
	assettest.RequireFields(t, status, raw, nestedUpSecrets, "alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled", "extraObj")

	// Float timeoutMs, duplicate key, non-object body, malformed/trailing JSON.
	status, raw = assettest.JSON(t, h, http.MethodPost, upstreamsPath, `{"alias":"svc1","baseUrl":"`+upstreamSrv.URL+`","timeoutMs":1500.5}`)
	assettest.RequireFields(t, status, raw, nil, "timeoutMs")
	status, raw = assettest.JSON(t, h, http.MethodPost, upstreamsPath, `{"alias":"svc1","alias":"svc2","baseUrl":"`+upstreamSrv.URL+`"}`)
	assettest.RequireFields(t, status, raw, nil, "alias")
	status, raw = assettest.JSON(t, h, http.MethodPost, upstreamsPath, `[]`)
	assettest.RequireFields(t, status, raw, nil, "body")
	for _, badSyntax := range []string{`{broken`, ``, `{}{}`} {
		status, _ = assettest.JSON(t, h, http.MethodPost, upstreamsPath, badSyntax)
		if status != http.StatusBadRequest {
			t.Fatalf("POST upstreams malformed body %q -> HTTP %d, want 400", badSyntax, status)
		}
	}
	if countUpstreams() != 0 {
		t.Fatalf("invalid upstream creates must write 0 rows, got %d", countUpstreams())
	}

	// 2. Valid POST create with minimal required fields (alias + baseUrl -> defaults name=alias, timeoutMs=15000, enabled=true).
	status, raw = assettest.JSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
		"alias":   "orders-svc",
		"baseUrl": upstreamSrv.URL,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST minimal upstream HTTP %d: %s", status, string(raw))
	}
	var up1 gateway.Upstream
	if err := json.Unmarshal(raw, &up1); err != nil {
		t.Fatalf("decode created upstream: %v", err)
	}
	if up1.ID == "" || up1.Alias != "orders-svc" || up1.Name != "orders-svc" || up1.BaseURL != upstreamSrv.URL || up1.TimeoutMs != 15000 || !up1.Enabled || up1.Source != "environment" {
		t.Fatalf("unexpected minimal upstream: %+v", up1)
	}

	// Valid POST create with all fields explicitly set.
	status, raw = assettest.JSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
		"alias":           "billing-svc",
		"name":            "账单上游服务",
		"baseUrl":         upstreamSrv.URL,
		"timeoutMs":       8000,
		"healthCheckPath": "/healthz",
		"description":     "本机回环测试上游",
		"enabled":         false,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST full upstream HTTP %d: %s", status, string(raw))
	}
	var up2 gateway.Upstream
	_ = json.Unmarshal(raw, &up2)
	if up2.TimeoutMs != 8000 || up2.HealthCheckPath != "/healthz" || up2.Enabled {
		t.Fatalf("unexpected full upstream: %+v", up2)
	}

	// Duplicate alias -> 409 Conflict.
	status, _ = assettest.JSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
		"alias":   "orders-svc",
		"baseUrl": upstreamSrv.URL,
	})
	if status != http.StatusConflict {
		t.Fatalf("duplicate upstream alias HTTP %d, want 409", status)
	}

	// Verify GET /upstreams read-back matches write results.
	status, raw = assettest.JSON(t, h, http.MethodGet, upstreamsPath, nil)
	if status != http.StatusOK {
		t.Fatalf("GET upstreams HTTP %d: %s", status, string(raw))
	}
	var listResp gateway.GatewayUpstreamList
	if err := json.Unmarshal(raw, &listResp); err != nil {
		t.Fatalf("decode GET upstreams: %v", err)
	}
	foundByAlias := map[string]gateway.Upstream{}
	for _, it := range listResp.Items {
		if it.Source == "environment" {
			foundByAlias[it.Alias] = it
		}
	}
	if foundByAlias["orders-svc"].ID != up1.ID || foundByAlias["billing-svc"].ID != up2.ID || foundByAlias["billing-svc"].TimeoutMs != 8000 {
		t.Fatalf("GET /upstreams mismatch: %+v", foundByAlias)
	}

	// 3. Partial PUT update omitting alias/baseUrl/timeoutMs/enabled preserves existing values.
	status, raw = assettest.JSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{
		"name":            "订单服务-新名称",
		"healthCheckPath": "/readyz",
		"description":     "已更新说明",
	})
	if status != http.StatusOK {
		t.Fatalf("partial PUT upstream HTTP %d: %s", status, string(raw))
	}
	var up1Partial gateway.Upstream
	_ = json.Unmarshal(raw, &up1Partial)
	if up1Partial.Alias != "orders-svc" || up1Partial.Name != "订单服务-新名称" || up1Partial.BaseURL != upstreamSrv.URL || up1Partial.TimeoutMs != 15000 || !up1Partial.Enabled || up1Partial.HealthCheckPath != "/readyz" {
		t.Fatalf("unexpected partial PUT upstream: %+v", up1Partial)
	}

	// 4. Invalid PUT updates -> 422 VALIDATION_FAILED + 0 DB writes.
	status, raw = assettest.JSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{
		"alias":   "   ",
		"name":    "   ",
		"baseUrl": "   ",
	})
	assettest.RequireFields(t, status, raw, nil, "alias", "name", "baseUrl")

	status, raw = assettest.JSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, `{
		"alias": {"nested": "PutSecret1"},
		"baseUrl": "http://u:PutSecret2@127.0.0.1:8080?k=PutSecret3",
		"timeoutMs": 300001,
		"healthCheckPath": "../etc/passwd",
		"enabled": "false",
		"upstream": {"name": "wrong-nesting"}
	}`)
	assettest.RequireFields(t, status, raw, []string{"PutSecret1", "PutSecret2", "PutSecret3"}, "alias", "baseUrl", "timeoutMs", "healthCheckPath", "enabled", "upstream")

	// Verify DB row for up1 was NOT mutated by rejected PUTs.
	var dbName, dbBaseURL, dbHealth string
	var dbTimeout int
	var dbEnabled bool
	if err := db.QueryRow(`SELECT name, base_url, timeout_ms, health_check_path, enabled FROM gateway_upstreams WHERE id=$1`, up1.ID).Scan(&dbName, &dbBaseURL, &dbTimeout, &dbHealth, &dbEnabled); err != nil {
		t.Fatal(err)
	}
	if dbName != "订单服务-新名称" || dbBaseURL != upstreamSrv.URL || dbTimeout != 15000 || dbHealth != "/readyz" || !dbEnabled {
		t.Fatalf("rejected PUT mutated upstream DB row: (%q,%q,%d,%q,%v)", dbName, dbBaseURL, dbTimeout, dbHealth, dbEnabled)
	}

	// A missing registration cannot be patched, and no alias may be renamed.
	status, _ = assettest.JSON(t, h, http.MethodPut, upstreamsPath+"/no-such-upstream-id", map[string]any{
		"name": "不存在的上游",
	})
	if status != http.StatusNotFound {
		t.Fatalf("PUT missing upstream HTTP %d, want 404", status)
	}
	for _, alias := range []string{"billing-svc", "other-svc", "orders-svc"} {
		status, raw = assettest.JSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{"alias": alias})
		assettest.RequireFields(t, status, raw, nil, "alias")
	}
	status, raw = assettest.JSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{"timeoutMs": 0})
	assettest.RequireFields(t, status, raw, nil, "timeoutMs")

	var changed gateway.Upstream
	h.API(http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{"enabled": false}, http.StatusOK, &changed)
	if changed.Enabled || changed.HealthCheckPath != "/readyz" || changed.Description != "已更新说明" || changed.Alias != "orders-svc" {
		t.Fatalf("toggle replaced omitted fields: %+v", changed)
	}
	changed = gateway.Upstream{}
	h.API(http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{"enabled": true, "healthCheckPath": "", "description": ""}, http.StatusOK, &changed)
	if !changed.Enabled || changed.HealthCheckPath != "" || changed.Description != "" || changed.Name != "订单服务-新名称" {
		t.Fatalf("explicit clear: %+v", changed)
	}

	status, raw = assettest.JSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name":      "引用订单上游规则",
		"service":   "orders-svc",
		"method":    "GET",
		"path":      "/v1/orders",
		"enabled":   true,
		"isLimit":   true,
		"perMinute": 60,
	})
	if status != http.StatusOK {
		t.Fatalf("create rule bound to upstream HTTP %d: %s", status, string(raw))
	}
	h.API(http.MethodDelete, upstreamsPath+"/"+up1.ID, nil, http.StatusConflict, nil)
	h.API(http.MethodDelete, upstreamsPath+"/"+up2.ID, nil, http.StatusOK, nil)
	if countUpstreams() != 1 {
		t.Fatal("expected only the referenced upstream to remain")
	}
}

// TestGatewayManagePermissionsAndEnvIsolationPG16 verifies 401/403/404 permission enforcement
// and cross-environment isolation across all four router/upstream write endpoints on real PG16.
func TestGatewayManagePermissionsAndEnvIsolationPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	upstreamSrv, hostPort := newLoopbackHTTPSUpstream(t)

	// Create sibling environment envB.
	var otherEnv struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name":      "gw-iso-" + strings.ToLower(store.UID()[:8]),
		"class":     "staging",
		"stageRoot": t.TempDir(),
	}, http.StatusCreated, &otherEnv)
	envB := otherEnv.ID

	// Seed one router and one upstream in h.EnvID.
	routersA := "/api/v1/environments/" + h.EnvID + "/gateway/routers"
	upstreamsA := "/api/v1/environments/" + h.EnvID + "/gateway/upstreams"
	routersB := "/api/v1/environments/" + envB + "/gateway/routers"
	upstreamsB := "/api/v1/environments/" + envB + "/gateway/upstreams"

	var seededRouter gateway.UnifiedRouterView
	h.API(http.MethodPost, routersA, map[string]any{
		"name": "主环境路由", "urlType": "https", "domainName": hostPort, "isDefault": true,
	}, http.StatusCreated, &seededRouter)
	var seededUpstream gateway.Upstream
	h.API(http.MethodPost, upstreamsA, map[string]any{
		"alias": "main-svc", "name": "主环境上游", "baseUrl": upstreamSrv.URL, "timeoutMs": 5000,
	}, http.StatusCreated, &seededUpstream)

	// Create viewer (read-only in h.EnvID) and outsider (no membership in h.EnvID).
	viewer, viewerID := assettest.Login(t, h, "gwviewer-"+store.UID()[:6])
	outsider, _ := assettest.Login(t, h, "gwout-"+store.UID()[:6])
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+viewerID, map[string]string{
		"level": "read",
	}, http.StatusOK, nil)

	unauth := *h
	unauth.AdminCookie, unauth.CSRFCookie = nil, nil

	validRouterBody := map[string]any{"name": "未授权路由", "urlType": "https", "domainName": hostPort, "isDefault": false}
	validUpstreamBody := map[string]any{"alias": "unauth-svc", "baseUrl": upstreamSrv.URL}

	type callCase struct {
		method string
		path   string
		body   any
	}
	writeCalls := []callCase{
		{http.MethodPost, routersA, validRouterBody},
		{http.MethodPut, routersA + "/" + seededRouter.ID, validRouterBody},
		{http.MethodPost, upstreamsA, validUpstreamBody},
		{http.MethodPut, upstreamsA + "/" + seededUpstream.ID, validUpstreamBody},
	}

	for _, tc := range writeCalls {
		// Unauthenticated -> 401.
		st, _ := assettest.JSON(t, &unauth, tc.method, tc.path, tc.body)
		if st != http.StatusUnauthorized {
			t.Fatalf("unauth %s %s -> HTTP %d, want 401", tc.method, tc.path, st)
		}
		// Viewer (valid AND invalid bodies) -> 403.
		st, _ = assettest.JSON(t, viewer, tc.method, tc.path, tc.body)
		if st != http.StatusForbidden {
			t.Fatalf("viewer valid %s %s -> HTTP %d, want 403", tc.method, tc.path, st)
		}
		st, _ = assettest.JSON(t, viewer, tc.method, tc.path, `{}`)
		if st != http.StatusForbidden {
			t.Fatalf("viewer invalid %s %s -> HTTP %d, want 403", tc.method, tc.path, st)
		}
		// Outsider -> 404 or 403.
		st, _ = assettest.JSON(t, outsider, tc.method, tc.path, tc.body)
		if st != http.StatusNotFound && st != http.StatusForbidden {
			t.Fatalf("outsider %s %s -> HTTP %d, want 404/403", tc.method, tc.path, st)
		}
	}

	// Cross-environment isolation: envB cannot see or update envA's router/upstream.
	var listRoutersB struct {
		Items []gateway.UnifiedRouterView `json:"items"`
		Total int                         `json:"total"`
	}
	h.API(http.MethodGet, routersB, nil, http.StatusOK, &listRoutersB)
	if listRoutersB.Total != 0 {
		t.Fatalf("envB should see 0 routers from envA, got %+v", listRoutersB)
	}
	var listUpstreamsB struct {
		Items []gateway.Upstream `json:"items"`
		Total int                `json:"total"`
	}
	h.API(http.MethodGet, upstreamsB, nil, http.StatusOK, &listUpstreamsB)
	for _, it := range listUpstreamsB.Items {
		if it.ID == seededUpstream.ID || (it.Source == "environment" && it.Alias == "main-svc") {
			t.Fatalf("envB leaked envA upstream: %+v", it)
		}
	}
	st, _ := assettest.JSON(t, h, http.MethodPut, routersB+"/"+seededRouter.ID, map[string]any{
		"name": "跨环境改写", "urlType": "http", "domainName": hostPort, "isDefault": false,
	})
	if st != http.StatusNotFound {
		t.Fatalf("cross-env PUT router HTTP %d, want 404", st)
	}
	st, _ = assettest.JSON(t, h, http.MethodPut, upstreamsB+"/"+seededUpstream.ID, map[string]any{
		"name": "跨环境改写上游",
	})
	if st != http.StatusNotFound {
		t.Fatalf("cross-env PUT upstream HTTP %d, want 404", st)
	}

	// Confirm envA rows remained completely intact (0 unauthorized/cross-env writes).
	db := h.EnvDB()
	var routerCount, upstreamCount int
	if err := db.QueryRow(`SELECT count(*) FROM gateway_rules WHERE rule_kind='router'`).Scan(&routerCount); err != nil || routerCount != 1 {
		t.Fatalf("envA routerCount = %d (err=%v), want 1", routerCount, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM gateway_upstreams`).Scan(&upstreamCount); err != nil || upstreamCount != 1 {
		t.Fatalf("envA upstreamCount = %d (err=%v), want 1", upstreamCount, err)
	}
	var gotRouterName, gotUpstreamName string
	if err := db.QueryRow(`SELECT name FROM gateway_rules WHERE rule_kind='router' AND id=$1`, seededRouter.ID).Scan(&gotRouterName); err != nil || gotRouterName != "主环境路由" {
		t.Fatalf("envA router mutated: %q (err=%v)", gotRouterName, err)
	}
	if err := db.QueryRow(`SELECT name FROM gateway_upstreams WHERE id=$1`, seededUpstream.ID).Scan(&gotUpstreamName); err != nil || gotUpstreamName != "主环境上游" {
		t.Fatalf("envA upstream mutated: %q (err=%v)", gotUpstreamName, err)
	}
}
