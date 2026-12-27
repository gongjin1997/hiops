package gateway_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"hiops/internal/testkit/sampleproduct"
)

type g05ErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func doHarnessRawBytes(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, rawBody []byte) (int, []byte) {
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

func doHarnessJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any) (int, []byte) {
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
	return doHarnessRawBytes(t, h, method, path, raw)
}

func assertG05Fields(t *testing.T, status int, raw []byte, forbiddenEcho []string, wantFields ...string) []httpx.FieldError {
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
	var env g05ErrorEnvelope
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

func loginGatewayTestUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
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
	permanent := "GwTest9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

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

func assertGatewayManageDocContracts(t *testing.T, label string, doc openapi.Document) {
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
		{"post", "/environments/{environment}/gateway/routers", "postEnvironmentsEnvironmentGatewayRouters", "201", "#/components/schemas/RouterInput", "#/components/schemas/UnifiedRouterView"},
		{"put", "/environments/{environment}/gateway/routers/{id}", "putEnvironmentsEnvironmentGatewayRoutersId", "200", "#/components/schemas/RouterInput", "#/components/schemas/UnifiedRouterView"},
		{"post", "/environments/{environment}/gateway/upstreams", "postEnvironmentsEnvironmentGatewayUpstreams", "201", "#/components/schemas/UpstreamInput", "#/components/schemas/Upstream"},
		{"put", "/environments/{environment}/gateway/upstreams/{id}", "putEnvironmentsEnvironmentGatewayUpstreamsId", "200", "#/components/schemas/UpstreamUpdateInput", "#/components/schemas/Upstream"},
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
	if fmt.Sprint(urlTypeProp["enum"]) != "[https http https:// http://]" {
		t.Fatalf("%s: RouterInput.urlType enum = %v", label, urlTypeProp["enum"])
	}
	checkSchema("UnifiedRouterView", []string{"id", "name", "urlType", "domainName", "isDefault", "enabled", "createdAt", "updatedAt"}, nil)

	upCreateProps := checkSchema("UpstreamInput", []string{"alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled"}, []string{"alias", "baseUrl"})
	if upCreateProps["alias"].(map[string]any)["pattern"] == "" {
		t.Fatalf("%s: UpstreamInput.alias missing pattern", label)
	}
	checkSchema("UpstreamUpdateInput", []string{"alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled"}, nil)
	checkSchema("Upstream", []string{"id", "alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled", "source", "createdAt", "updatedAt"}, nil)
	for _, dup := range []string{"GatewayRouterInput", "GatewayUnifiedRouterView", "GatewayUpstream", "GatewayUpstreamInput", "GatewayUpstreamUpdateInput"} {
		if _, exists := doc.Components.Schemas[dup]; exists {
			t.Fatalf("%s: unexpected duplicate schema %s", label, dup)
		}
	}
}

// TestGatewayManageOpenAPIOfflineAndRuntimeContracts verifies G01 OpenAPI contracts
// for all four gateway router/upstream write routes both offline and via live /api/v1/openapi.json.
func TestGatewayManageOpenAPIOfflineAndRuntimeContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	matchFour := func(spec httpx.RouteSpec) bool {
		return (spec.Method == http.MethodPost || spec.Method == http.MethodPut) &&
			(spec.Pattern == "/environments/{environment}/gateway/routers" ||
				spec.Pattern == "/environments/{environment}/gateway/routers/{id}" ||
				spec.Pattern == "/environments/{environment}/gateway/upstreams" ||
				spec.Pattern == "/environments/{environment}/gateway/upstreams/{id}")
	}
	matched := 0
	for _, s := range specs {
		if matchFour(s) {
			matched++
		}
	}
	if matched != 4 {
		t.Fatalf("expected 4 matched gateway write routes, got %d", matched)
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchFour); len(problems) > 0 {
		t.Fatalf("gateway G01 contract violations:\n%s", strings.Join(problems, "\n"))
	}
	assertGatewayManageDocContracts(t, "offline", doc)

	// Runtime /api/v1/openapi.json verification on real PG16 server when DB URL is available.
	h := sampleproduct.NewClusterHarness(t, 0)
	status, raw := doHarnessJSON(t, h, http.MethodGet, "/api/v1/openapi.json", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/openapi.json HTTP %d: %s", status, string(raw))
	}
	var runtimeDoc openapi.Document
	if err := json.Unmarshal(raw, &runtimeDoc); err != nil {
		t.Fatalf("decode runtime openapi.json: %v", err)
	}
	assertGatewayManageDocContracts(t, "runtime", runtimeDoc)
}

// TestGatewayRoutersManageG05AndCompatPG16 verifies router create/update G05 field validation,
// nested/missing/multi-field/duplicate/non-echo cases, zero DB writes on rejection, 409/404 compat,
// and real GET /routers read-back on isolated PG16.
func TestGatewayRoutersManageG05AndCompatPG16(t *testing.T) {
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
	status, raw := doHarnessJSON(t, h, http.MethodPost, routersPath, `{}`)
	assertG05Fields(t, status, raw, nil, "name", "urlType", "domainName")
	if countRouters() != 0 {
		t.Fatalf("expected 0 routers after empty create, got %d", countRouters())
	}

	status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "   ",
		"urlType":    "   ",
		"domainName": "   ",
		"isDefault":  false,
	})
	assertG05Fields(t, status, raw, nil, "name", "urlType", "domainName")

	// Multi-field invalid values containing secrets -> ALL fields returned, ZERO secret echo.
	routerSecrets := []string{"TopSecretRouterName99", "TopSecretScheme88", "TopSecretPass77", "TopSecretTok66"}
	status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "bad!TopSecretRouterName99",
		"urlType":    "ftp://TopSecretScheme88",
		"domainName": "user:TopSecretPass77@127.0.0.1:8443?token=TopSecretTok66",
		"isDefault":  false,
	})
	assertG05Fields(t, status, raw, routerSecrets, "name", "urlType", "domainName")

	// Overlong name (>64) & domainName (>256).
	status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       strings.Repeat("a", 65),
		"urlType":    "https",
		"domainName": strings.Repeat("b", 257),
		"isDefault":  false,
	})
	assertG05Fields(t, status, raw, nil, "name", "domainName")

	// Nested objects/arrays & wrong types across all 4 fields + unknown nested field + secret non-echo.
	nestedSecrets := []string{"NestedSecretVal1", "NestedSecretVal2", "NestedExtraSecret3", "UnsafeKeySecret4"}
	status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, `{
		"name": {"nested": "NestedSecretVal1"},
		"urlType": ["https"],
		"domainName": 12345,
		"isDefault": "NestedSecretVal2",
		"extraNested": {"token": "NestedExtraSecret3"},
		"bad key https://u:UnsafeKeySecret4@h": "x"
	}`)
	assertG05Fields(t, status, raw, nestedSecrets, "name", "urlType", "domainName", "isDefault", "extraNested", "body")

	// Mis-nested wrapper object.
	status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, `{"router":{"name":"r1","urlType":"https","domainName":"127.0.0.1:8443"}}`)
	assertG05Fields(t, status, raw, nil, "router", "name", "urlType", "domainName")

	// Duplicate JSON key.
	status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, `{"name":"dup1","name":"dup2","urlType":"https","domainName":"127.0.0.1:8443"}`)
	assertG05Fields(t, status, raw, nil, "name")

	// Non-object JSON -> 422 body; malformed/trailing JSON -> 400.
	for _, nonObj := range []string{`[]`, `null`, `"hello"`, `123`} {
		status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, nonObj)
		assertG05Fields(t, status, raw, nil, "body")
	}
	for _, badSyntax := range []string{`{broken`, ``, `{}{}`} {
		status, _ = doHarnessJSON(t, h, http.MethodPost, routersPath, badSyntax)
		if status != http.StatusBadRequest {
			t.Fatalf("POST routers malformed body %q -> HTTP %d, want 400", badSyntax, status)
		}
	}
	if countRouters() != 0 {
		t.Fatalf("invalid router creates must write 0 rows, got %d", countRouters())
	}

	// 2. Valid create (bare "https" normalized to "https://") + GET read-back.
	status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, map[string]any{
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
	if r1.ID == "" || r1.Name != "默认路由" || r1.URLType != "https://" || r1.DomainName != hostPort || !r1.IsDefault || !r1.Enabled {
		t.Fatalf("unexpected created router: %+v", r1)
	}

	// Second router with legacy "http://" and isDefault=true flips r1.isDefault=false atomically.
	status, raw = doHarnessJSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "次选HTTP路由",
		"urlType":    "http://",
		"domainName": "127.0.0.1:18080/v1",
		"isDefault":  true,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST second router HTTP %d: %s", status, string(raw))
	}
	var r2 gateway.UnifiedRouterView
	_ = json.Unmarshal(raw, &r2)

	// Duplicate name -> 409 Conflict.
	status, _ = doHarnessJSON(t, h, http.MethodPost, routersPath, map[string]any{
		"name":       "默认路由",
		"urlType":    "https://",
		"domainName": hostPort,
		"isDefault":  false,
	})
	if status != http.StatusConflict {
		t.Fatalf("duplicate router name HTTP %d, want 409", status)
	}

	// Verify GET /routers list read-back matches write results.
	status, raw = doHarnessJSON(t, h, http.MethodGet, routersPath, nil)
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
	if byID[r1.ID].IsDefault || !byID[r2.ID].IsDefault || byID[r1.ID].URLType != "https://" || byID[r2.ID].URLType != "http://" {
		t.Fatalf("unexpected router list state: %+v", byID)
	}

	// 3. Invalid PUT edit -> 422 VALIDATION_FAILED + row unchanged in DB.
	status, raw = doHarnessJSON(t, h, http.MethodPut, routersPath+"/"+r1.ID, map[string]any{
		"name":       "bad name!",
		"urlType":    "ws://",
		"domainName": "user:EditSecret55@127.0.0.1",
		"isDefault":  true,
	})
	assertG05Fields(t, status, raw, []string{"EditSecret55"}, "name", "urlType", "domainName")
	// Verify r1 & r2 unchanged after rejected PUT.
	var r1Name, r1Scheme string
	var r1Def, r2Def bool
	if err := db.QueryRow(`SELECT name, url_type, is_default FROM gateway_rules WHERE rule_kind='router' AND id=$1`, r1.ID).Scan(&r1Name, &r1Scheme, &r1Def); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT is_default FROM gateway_rules WHERE rule_kind='router' AND id=$1`, r2.ID).Scan(&r2Def); err != nil {
		t.Fatal(err)
	}
	if r1Name != "默认路由" || r1Scheme != "https://" || r1Def || !r2Def {
		t.Fatalf("rejected PUT mutated DB: r1=(%q,%q,%v) r2Def=%v", r1Name, r1Scheme, r1Def, r2Def)
	}

	// PUT edit on nonexistent id -> 404, existing default preserved.
	status, _ = doHarnessJSON(t, h, http.MethodPut, routersPath+"/no-such-router-id", map[string]any{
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
	status, _ = doHarnessJSON(t, h, http.MethodPut, routersPath+"/"+r1.ID, map[string]any{
		"name":       "次选HTTP路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  false,
	})
	if status != http.StatusConflict {
		t.Fatalf("PUT duplicate router name HTTP %d, want 409", status)
	}

	// Valid PUT edit updating bare "http" -> "http://" and restoring isDefault=true.
	status, raw = doHarnessJSON(t, h, http.MethodPut, routersPath+"/"+r1.ID, map[string]any{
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
	if r1Updated.Name != "默认路由-已更新" || r1Updated.URLType != "http://" || !r1Updated.IsDefault {
		t.Fatalf("unexpected updated router: %+v", r1Updated)
	}
}

// TestGatewayUpstreamsManageG05AndCompatPG16 verifies upstream create/update G05 field validation,
// partial-update compatibility, multi-field/nested/missing/outbound-policy/non-echo cases,
// zero DB writes on rejection, 409/404 compat, Store ErrUpstreamInvalid compat, and GET read-back.
func TestGatewayUpstreamsManageG05AndCompatPG16(t *testing.T) {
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
	status, raw := doHarnessJSON(t, h, http.MethodPost, upstreamsPath, `{}`)
	fields := assertG05Fields(t, status, raw, nil, "alias", "baseUrl")
	for _, f := range fields {
		if f.Field == "name" {
			t.Fatalf("empty POST should not emit spurious name error when alias is missing: %+v", fields)
		}
	}

	// Multi-field invalid values with secrets (userinfo password, query token, bad health path).
	upSecrets := []string{"UpSecretPass99", "UpSecretQuery88", "UpSecretHealth77", "UpSecretAlias66"}
	status, raw = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
		"alias":           "bad alias UpSecretAlias66!",
		"name":            strings.Repeat("n", 151),
		"baseUrl":         "https://admin:UpSecretPass99@127.0.0.1:8443?api_key=UpSecretQuery88",
		"timeoutMs":       -5,
		"healthCheckPath": "/healthz?token=UpSecretHealth77",
		"description":     strings.Repeat("d", 513),
		"enabled":         true,
	})
	assertG05Fields(t, status, raw, upSecrets, "alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description")

	// Outbound security policy denial on literal link-local metadata IP (zero external network/DNS).
	status, raw = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
		"alias":   "blocked-meta",
		"baseUrl": "https://169.254.169.254",
	})
	assertG05Fields(t, status, raw, []string{"169.254.169.254"}, "baseUrl")

	// Nested objects/arrays & wrong JSON types across all 7 fields + unknown field.
	nestedUpSecrets := []string{"NestedUpSecret1", "NestedUpSecret2", "NestedUpSecret3"}
	status, raw = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, `{
		"alias": {"v": "NestedUpSecret1"},
		"name": ["bad"],
		"baseUrl": {"url": "https://u:NestedUpSecret2@127.0.0.1"},
		"timeoutMs": "fast",
		"healthCheckPath": {"p": "/healthz"},
		"description": 42,
		"enabled": "yes",
		"extraObj": {"secret": "NestedUpSecret3"}
	}`)
	assertG05Fields(t, status, raw, nestedUpSecrets, "alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled", "extraObj")

	// Float timeoutMs, duplicate key, non-object body, malformed/trailing JSON.
	status, raw = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, `{"alias":"svc1","baseUrl":"`+upstreamSrv.URL+`","timeoutMs":1500.5}`)
	assertG05Fields(t, status, raw, nil, "timeoutMs")
	status, raw = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, `{"alias":"svc1","alias":"svc2","baseUrl":"`+upstreamSrv.URL+`"}`)
	assertG05Fields(t, status, raw, nil, "alias")
	status, raw = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, `[]`)
	assertG05Fields(t, status, raw, nil, "body")
	for _, badSyntax := range []string{`{broken`, ``, `{}{}`} {
		status, _ = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, badSyntax)
		if status != http.StatusBadRequest {
			t.Fatalf("POST upstreams malformed body %q -> HTTP %d, want 400", badSyntax, status)
		}
	}
	if countUpstreams() != 0 {
		t.Fatalf("invalid upstream creates must write 0 rows, got %d", countUpstreams())
	}

	// 2. Valid POST create with minimal required fields (alias + baseUrl -> defaults name=alias, timeoutMs=15000, enabled=true).
	status, raw = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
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
	if up1.ID == "" || up1.Alias != "orders-svc" || up1.Name != "orders-svc" || up1.BaseURL != upstreamSrv.URL || up1.TimeoutMs != 15000 || !up1.Enabled || up1.Source != "database" {
		t.Fatalf("unexpected minimal upstream: %+v", up1)
	}

	// Valid POST create with all fields explicitly set.
	status, raw = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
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
	status, _ = doHarnessJSON(t, h, http.MethodPost, upstreamsPath, map[string]any{
		"alias":   "orders-svc",
		"baseUrl": upstreamSrv.URL,
	})
	if status != http.StatusConflict {
		t.Fatalf("duplicate upstream alias HTTP %d, want 409", status)
	}

	// Verify GET /upstreams read-back matches write results.
	status, raw = doHarnessJSON(t, h, http.MethodGet, upstreamsPath, nil)
	if status != http.StatusOK {
		t.Fatalf("GET upstreams HTTP %d: %s", status, string(raw))
	}
	var listResp struct {
		Items []gateway.Upstream `json:"items"`
		Total int                `json:"total"`
	}
	if err := json.Unmarshal(raw, &listResp); err != nil {
		t.Fatalf("decode GET upstreams: %v", err)
	}
	foundByAlias := map[string]gateway.Upstream{}
	for _, it := range listResp.Items {
		if it.Source == "database" {
			foundByAlias[it.Alias] = it
		}
	}
	if foundByAlias["orders-svc"].ID != up1.ID || foundByAlias["billing-svc"].ID != up2.ID || foundByAlias["billing-svc"].TimeoutMs != 8000 {
		t.Fatalf("GET /upstreams mismatch: %+v", foundByAlias)
	}

	// 3. Partial PUT update omitting alias/baseUrl/timeoutMs/enabled preserves existing values.
	status, raw = doHarnessJSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{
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
	status, raw = doHarnessJSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{
		"alias":   "   ",
		"name":    "   ",
		"baseUrl": "   ",
	})
	assertG05Fields(t, status, raw, nil, "alias", "name", "baseUrl")

	status, raw = doHarnessJSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, `{
		"alias": {"nested": "PutSecret1"},
		"baseUrl": "http://u:PutSecret2@127.0.0.1:8080?k=PutSecret3",
		"timeoutMs": 300001,
		"healthCheckPath": "../etc/passwd",
		"enabled": "false",
		"upstream": {"name": "wrong-nesting"}
	}`)
	assertG05Fields(t, status, raw, []string{"PutSecret1", "PutSecret2", "PutSecret3"}, "alias", "baseUrl", "timeoutMs", "healthCheckPath", "enabled", "upstream")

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

	// 5. 404 on nonexistent upstream id; 409 on duplicate alias; 409 on renaming in-use alias.
	status, _ = doHarnessJSON(t, h, http.MethodPut, upstreamsPath+"/no-such-upstream-id", map[string]any{
		"name": "不存在的上游",
	})
	if status != http.StatusNotFound {
		t.Fatalf("PUT missing upstream HTTP %d, want 404", status)
	}
	status, _ = doHarnessJSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{
		"alias": "billing-svc",
	})
	if status != http.StatusConflict {
		t.Fatalf("PUT duplicate upstream alias HTTP %d, want 409", status)
	}

	// Bind a gateway rule to orders-svc, then verify alias rename returns 409 Conflict.
	status, raw = doHarnessJSON(t, h, http.MethodPost, rulesPath, map[string]any{
		"name":          "引用订单上游规则",
		"upstreamAlias": "orders-svc",
		"method":        "GET",
		"path":          "/v1/orders",
		"enabled":       true,
		"isLimit":       true,
		"perMinute":     60,
	})
	if status != http.StatusOK {
		t.Fatalf("create rule bound to upstream HTTP %d: %s", status, string(raw))
	}
	status, _ = doHarnessJSON(t, h, http.MethodPut, upstreamsPath+"/"+up1.ID, map[string]any{
		"alias": "orders-svc-renamed",
	})
	if status != http.StatusConflict {
		t.Fatalf("PUT rename in-use upstream alias HTTP %d, want 409", status)
	}

	// 6. Direct Store API compatibility: errors.Is(err, ErrUpstreamInvalid) && httpx.AsFieldErrors(err).
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, storeErr := gateway.WithTx(tx).CreateUpstream(t.Context(), h.EnvID, "admin", gateway.UpstreamInput{
		Alias:     "bad slug!",
		BaseURL:   "http://insecure.invalid",
		TimeoutMs: 10,
	})
	if !errors.Is(storeErr, gateway.ErrUpstreamInvalid) {
		t.Fatalf("Store.CreateUpstream error must match ErrUpstreamInvalid, got %v", storeErr)
	}
	fe, ok := httpx.AsFieldErrors(storeErr)
	if !ok || len(fe.List()) < 3 {
		t.Fatalf("Store.CreateUpstream error must unwrap to >=3 FieldErrors, got ok=%v err=%v", ok, storeErr)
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
	viewer, viewerID := loginGatewayTestUser(t, h, "gwviewer-"+store.UID()[:6])
	outsider, _ := loginGatewayTestUser(t, h, "gwout-"+store.UID()[:6])
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+viewerID, map[string]string{
		"role": "viewer",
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
		st, _ := doHarnessJSON(t, &unauth, tc.method, tc.path, tc.body)
		if st != http.StatusUnauthorized {
			t.Fatalf("unauth %s %s -> HTTP %d, want 401", tc.method, tc.path, st)
		}
		// Viewer (valid AND invalid bodies) -> 403.
		st, _ = doHarnessJSON(t, viewer, tc.method, tc.path, tc.body)
		if st != http.StatusForbidden {
			t.Fatalf("viewer valid %s %s -> HTTP %d, want 403", tc.method, tc.path, st)
		}
		st, _ = doHarnessJSON(t, viewer, tc.method, tc.path, `{}`)
		if st != http.StatusForbidden {
			t.Fatalf("viewer invalid %s %s -> HTTP %d, want 403", tc.method, tc.path, st)
		}
		// Outsider -> 404 or 403.
		st, _ = doHarnessJSON(t, outsider, tc.method, tc.path, tc.body)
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
		if it.ID == seededUpstream.ID || (it.Source == "database" && it.Alias == "main-svc") {
			t.Fatalf("envB leaked envA upstream: %+v", it)
		}
	}
	st, _ := doHarnessJSON(t, h, http.MethodPut, routersB+"/"+seededRouter.ID, map[string]any{
		"name": "跨环境改写", "urlType": "http", "domainName": hostPort, "isDefault": false,
	})
	if st != http.StatusNotFound {
		t.Fatalf("cross-env PUT router HTTP %d, want 404", st)
	}
	st, _ = doHarnessJSON(t, h, http.MethodPut, upstreamsB+"/"+seededUpstream.ID, map[string]any{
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
