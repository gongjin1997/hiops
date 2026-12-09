package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/gateway"
)

func TestGatewayConsolidationUpstreamsMigrationAndExternalAuth(t *testing.T) {
	var hitsA, hitsB atomic.Int32
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("platform credentials leaked to upstream A")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"backend": "A",
			"path":    r.URL.Path,
			"query":   r.URL.RawQuery,
			"static":  r.Header.Get("X-Static"),
			"mapped":  r.Header.Get("X-Mapped"),
		})
	}))
	defer upstreamA.Close()

	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"backend": "B",
			"path":    r.URL.Path,
			"query":   r.URL.RawQuery,
			"static":  r.Header.Get("X-Static"),
		})
	}))
	defer upstreamB.Close()

	// Start with ZERO env-var upstreams; all upstreams are registered in DB via API.
	s, h := projectionServer(t, Options{Upstreams: ""})
	admin := loginProjectionUser(t, h, "admin")

	// 1. Verify unified schema: only the 4 target gateway tables exist, zero legacy tables remain.
	for _, tbl := range []string{"gateway_upstreams", "gateway_rules", "gateway_calls", "gateway_rate_counters"} {
		var exists bool
		if err := s.DB.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&exists); err != nil || !exists {
			t.Fatalf("expected unified table %s to exist: %v", tbl, err)
		}
	}
	for _, dropped := range []string{
		"legacy_limit_config", "legacy_runtime_router", "legacy_request_data",
		"legacy_request_monitor", "legacy_runtime_request_info", "legacy_runtime_rate",
		"gateway_defaults", "gateway_counts",
		"_p410_old_gateway_rules", "_p410_old_gateway_defaults", "_p410_old_gateway_counts", "_p410_old_gateway_calls",
	} {
		var exists bool
		if err := s.DB.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, dropped).Scan(&exists); err != nil || exists {
			t.Fatalf("expected old table %s to be dropped (exists=%v err=%v)", dropped, exists, err)
		}
	}

	gwBase := testNativeAPI + "/environments/main/gateway"

	// 2. Upstream CRUD validation & live forwarding update (zero env-var aliases).
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "bad url!", "name": "Bad", "baseUrl": upstreamA.URL,
	}, admin, 422, nil)
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "insecure", "name": "Non-loopback HTTP", "baseUrl": "http://198.51.100.10:8080",
	}, admin, 422, nil)
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "orders", "name": "订单上游", "baseUrl": upstreamA.URL, "timeoutMs": 50,
	}, admin, 422, nil)

	var createdUp gateway.Upstream
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "orders", "name": "订单上游", "baseUrl": upstreamA.URL,
		"timeoutMs": 5000, "healthCheckPath": "/healthz", "description": "主订单服务",
	}, admin, 201, &createdUp)
	if createdUp.ID == "" || createdUp.Alias != "orders" || createdUp.Source != "database" || !createdUp.Enabled {
		t.Fatalf("unexpected created upstream: %+v", createdUp)
	}

	var overview map[string]any
	identityRequest(t, h, "GET", gwBase, nil, admin, 200, &overview)
	if services, _ := overview["services"].([]any); len(services) != 1 || services[0] != "orders" {
		t.Fatalf("expected services=[orders], got %v", overview["services"])
	}

	// Create a native rule bound to the DB-registered upstream.
	var nativeRule map[string]any
	identityRequest(t, h, "POST", gwBase+"/rules", map[string]any{
		"name": "order-status", "service": "orders", "method": "GET",
		"path": "/v1/status", "queryKeys": []string{"env"}, "perMinute": 10,
		"enabled": true, "default": true,
	}, admin, 200, &nativeRule)
	nativeRuleID := nativeRule["id"].(string)

	// Upstream referenced by a rule cannot be deleted (409).
	identityRequest(t, h, "DELETE", gwBase+"/upstreams/"+createdUp.ID, nil, admin, 409, nil)

	// Invoke native rule -> hits upstream A.
	var invokeResp map[string]any
	identityRequest(t, h, "GET", gwBase+"/invoke/"+nativeRuleID+"?env=prod", nil, admin, 200, &invokeResp)
	if invokeResp["backend"] != "A" || invokeResp["path"] != "/v1/status" || invokeResp["query"] != "env=prod" {
		t.Fatalf("unexpected native invoke response: %v", invokeResp)
	}

	// Invoke the exact same native rule through legacy /runtime/api dispatch -> identical result!
	reqLeg := httptest.NewRequest("GET", gateway.DispatchPrefix+"compat/status?env=prod", nil)
	reqLeg.AddCookie(admin)
	reqLeg.Header.Set("appkey", nativeRuleID)
	recLeg := httptest.NewRecorder()
	h.ServeHTTP(recLeg, reqLeg)
	if recLeg.Code != 200 {
		t.Fatalf("legacy dispatch of native rule returned %d: %s", recLeg.Code, recLeg.Body.String())
	}
	var legResp map[string]any
	if err := json.Unmarshal(recLeg.Body.Bytes(), &legResp); err != nil {
		t.Fatal(err)
	}
	if legResp["backend"] != "A" || legResp["path"] != "/v1/status" || legResp["query"] != "env=prod" {
		t.Fatalf("legacy dispatch response differed from native: %v", legResp)
	}

	// Update DB upstream to point to upstream B -> takes effect immediately without restart.
	identityRequest(t, h, "PUT", gwBase+"/upstreams/"+createdUp.ID, map[string]any{
		"baseUrl": upstreamB.URL, "name": "订单上游B",
	}, admin, 200, nil)
	invokeResp = nil
	identityRequest(t, h, "GET", gwBase+"/invoke/default?env=stage", nil, admin, 200, &invokeResp)
	if invokeResp["backend"] != "B" || invokeResp["path"] != "/v1/status" {
		t.Fatalf("expected immediate reroute to backend B, got %v", invokeResp)
	}

	// Disable DB upstream -> invocation rejected cleanly.
	identityRequest(t, h, "PUT", gwBase+"/upstreams/"+createdUp.ID, map[string]any{
		"enabled": false,
	}, admin, 200, nil)
	identityRequest(t, h, "GET", gwBase+"/invoke/default?env=stage", nil, admin, 503, nil)
	// Re-enable pointing back to A for migration equivalence tests.
	identityRequest(t, h, "PUT", gwBase+"/upstreams/"+createdUp.ID, map[string]any{
		"baseUrl": upstreamA.URL, "enabled": true,
	}, admin, 200, nil)

	// 3. Migrate legacy rules + router via idempotent MigrateLegacyGatewayTx and verify identical forwarding.
	tx, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(`
CREATE TEMP TABLE legacy_limit_config (id text PRIMARY KEY, create_date text COLLATE "C", last_update_date text COLLATE "C", payload jsonb NOT NULL);
CREATE TEMP TABLE legacy_runtime_router (id text PRIMARY KEY, name text, is_default boolean, url_type text, domain_name text);
CREATE TEMP TABLE legacy_request_data (id text PRIMARY KEY, api_id text, create_date text COLLATE "C", payload jsonb NOT NULL);
CREATE TEMP TABLE legacy_request_monitor (id text PRIMARY KEY, api_id text, create_date text COLLATE "C", status text, response_info text);
CREATE TEMP TABLE legacy_runtime_request_info (id text PRIMARY KEY, app_id text NOT NULL, api_id text NOT NULL, method text NOT NULL, http_status integer, created_at timestamptz NOT NULL, completed_at timestamptz, limit_unit text, configured_limit bigint, observed_limit bigint);
CREATE TEMP TABLE legacy_runtime_rate (app_id text NOT NULL, api_id text NOT NULL, unit text NOT NULL, period bigint NOT NULL, hits integer NOT NULL, PRIMARY KEY(app_id, api_id, unit));
`)
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	legacyRulePayload, _ := json.Marshal(gateway.LimitConfig{
		ID:            "migrated-legacy-rule",
		AppID:         new("main"),
		AppKey:        new("migrated-key-01"),
		URL:           new("svc://orders/v1/items/{region}"),
		Method:        new("GET"),
		Description:   new("迁移的旧接口规则"),
		URIVariables:  &map[string]any{"region": "east"},
		IsLimit:       new(true),
		Limit:         &map[string]*int32{"MINUTES": new(int32(2))},
		NeedAuthorize: new(true),
		AuthAppIDs:    &[]map[string]*string{{"appid": new("partner-app")}},
		Parameters: &[]gateway.Parameter{
			{Type: new("config"), Target: new("header"), Name: new("X-Static"), Value: new("from-legacy")},
		},
	})
	if _, err := tx.Exec(`INSERT INTO legacy_limit_config(id, payload) VALUES('migrated-legacy-rule', $1::jsonb)`, legacyRulePayload); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO legacy_runtime_router(id, name, is_default, url_type, domain_name) VALUES('migrated-router', '迁移默认路由', false, 'https://', 'router.example.invalid')`); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	report1, err := gateway.MigrateLegacyGatewayTx(t.Context(), tx, "main")
	if err != nil {
		tx.Rollback()
		t.Fatalf("MigrateLegacyGatewayTx first run failed: %v", err)
	}
	if report1.RulesMigrated != 1 || report1.RoutersMigrated != 1 {
		tx.Rollback()
		t.Fatalf("unexpected migration report: %+v", report1)
	}
	report2, err := gateway.MigrateLegacyGatewayTx(t.Context(), tx, "main")
	if err != nil {
		tx.Rollback()
		t.Fatalf("MigrateLegacyGatewayTx second (idempotent) run failed: %v", err)
	}
	if report2.RulesMigrated != 0 || report2.RoutersMigrated != 0 {
		tx.Rollback()
		t.Fatalf("expected idempotent 0 rows on second run, got %+v", report2)
	}
	if _, err := tx.Exec(`DROP TABLE pg_temp.legacy_limit_config, pg_temp.legacy_runtime_router, pg_temp.legacy_request_data, pg_temp.legacy_request_monitor, pg_temp.legacy_runtime_request_info, pg_temp.legacy_runtime_rate`); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Verify migrated legacy rule produces IDENTICAL forwarding via BOTH /api/v1 invoke AND /runtime/api dispatch!
	var viaNative map[string]any
	reqNat := httptest.NewRequest("GET", gwBase+"/invoke/migrated-legacy-rule?page=2", nil)
	reqNat.AddCookie(admin)
	reqNat.Header.Set("X-Caller-App", "partner-app")
	recNat := httptest.NewRecorder()
	h.ServeHTTP(recNat, reqNat)
	if recNat.Code != 200 {
		t.Fatalf("native invoke of migrated legacy rule failed: %d %s", recNat.Code, recNat.Body.String())
	}
	_ = json.Unmarshal(recNat.Body.Bytes(), &viaNative)

	reqLegacy := httptest.NewRequest("GET", gateway.DispatchPrefix+"items/query?page=2", nil)
	reqLegacy.AddCookie(admin)
	reqLegacy.Header.Set("appkey", "migrated-key-01")
	recLegacy := httptest.NewRecorder()
	h.ServeHTTP(recLegacy, reqLegacy)
	if recLegacy.Code != 200 {
		t.Fatalf("legacy dispatch of migrated legacy rule failed: %d %s", recLegacy.Code, recLegacy.Body.String())
	}
	var viaLegacy map[string]any
	_ = json.Unmarshal(recLegacy.Body.Bytes(), &viaLegacy)

	if viaNative["backend"] != viaLegacy["backend"] ||
		viaNative["path"] != "/v1/items/east" || viaLegacy["path"] != "/v1/items/east" ||
		viaNative["query"] != "page=2" || viaLegacy["query"] != "page=2" ||
		viaNative["static"] != "from-legacy" || viaLegacy["static"] != "from-legacy" {
		t.Fatalf("forwarding mismatch between native (%v) and legacy (%v)", viaNative, viaLegacy)
	}

	// Verify unauthorized external caller app is rejected (403) on migrated rule.
	reqBadApp := httptest.NewRequest("GET", gwBase+"/invoke/migrated-legacy-rule", nil)
	reqBadApp.AddCookie(admin)
	reqBadApp.Header.Set("X-Caller-App", "unauthorized-partner")
	recBadApp := httptest.NewRecorder()
	h.ServeHTTP(recBadApp, reqBadApp)
	if recBadApp.Code != 403 {
		t.Fatalf("expected 403 for unauthorized external app, got %d: %s", recBadApp.Code, recBadApp.Body.String())
	}

	// Verify unified rate limit (perMinute=2) triggers 429 on 3rd call by same actor.
	reqNat2 := httptest.NewRequest("GET", gwBase+"/invoke/migrated-legacy-rule?page=3", nil)
	reqNat2.AddCookie(admin)
	reqNat2.Header.Set("X-Caller-App", "partner-app")
	recNat2 := httptest.NewRecorder()
	h.ServeHTTP(recNat2, reqNat2)
	if recNat2.Code != 200 {
		t.Fatalf("expected 2nd call within quota to succeed, got %d: %s", recNat2.Code, recNat2.Body.String())
	}
	reqNat3 := httptest.NewRequest("GET", gwBase+"/invoke/migrated-legacy-rule?page=4", nil)
	reqNat3.AddCookie(admin)
	reqNat3.Header.Set("X-Caller-App", "partner-app")
	recNat3 := httptest.NewRecorder()
	h.ServeHTTP(recNat3, reqNat3)
	if recNat3.Code != 429 {
		t.Fatalf("expected 429 on 3rd call exceeding perMinute=2, got %d: %s", recNat3.Code, recNat3.Body.String())
	}

	// 4. Verify external API authorization for service accounts ONLY governs external APIs,
	//    NEVER platform internal business authorization (方案 6.9 / 7.3 / ISS-31).
	createSA := func(name, roleCode string) (string, string) {
		t.Helper()
		var sa struct {
			ID string `json:"id"`
		}
		identityRequest(t, h, "POST", testNativeAPI+"/system/service-accounts", map[string]any{
			"name": name, "description": "gateway auth test",
		}, admin, 201, &sa)
		identityRequest(t, h, "POST", testNativeAPI+"/environments/main/bindings", map[string]any{
			"subjectType": "service_account", "subjectId": sa.ID,
			"role": roleCode, "scopeType": "environment",
		}, admin, 201, nil)
		var tok struct {
			Token string `json:"token"`
		}
		identityRequest(t, h, "POST", testNativeAPI+"/system/service-accounts/"+sa.ID+"/tokens", map[string]any{
			"name": "gw-tok", "expiresInDays": 7,
		}, admin, 201, &tok)
		return sa.ID, tok.Token
	}

	saAllowedID, saAllowedTok := createSA("sa-ext-allowed", "env_operator")
	_, saDeniedTok := createSA("sa-ext-denied", "env_operator")
	saViewerID, saViewerTok := createSA("sa-ext-viewer", "env_viewer")

	// Authorize ONLY saAllowedID & saViewerID on nativeRuleID (which has perMinute=10).
	identityRequest(t, h, "PUT", gwBase+"/rules/"+nativeRuleID+"/auth", map[string]any{
		"needAuthorize":       true,
		"authAppIds":          []string{"partner-app"},
		"authServiceAccounts": []string{saAllowedID, saViewerID},
	}, admin, 200, nil)

	bearerCall := func(method, path, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = bytes.NewBufferString(body)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Authorized service account succeeds on external API.
	if rec := bearerCall("GET", gwBase+"/invoke/"+nativeRuleID+"?env=sa", saAllowedTok, ""); rec.Code != 200 {
		t.Fatalf("authorized service account should invoke external API (got %d: %s)", rec.Code, rec.Body.String())
	}
	// Unauthorized service account is denied (403) on external API...
	if rec := bearerCall("GET", gwBase+"/invoke/"+nativeRuleID+"?env=sa", saDeniedTok, ""); rec.Code != 403 {
		t.Fatalf("unauthorized service account should get 403 on external API (got %d: %s)", rec.Code, rec.Body.String())
	}
	// ...yet saDenied STILL retains full IAM platform business permissions (gateway.rule:read, cmdb.asset:read)!
	if rec := bearerCall("GET", gwBase+"/rules", saDeniedTok, ""); rec.Code != 200 {
		t.Fatalf("external API denial must NOT block platform IAM business access (got %d: %s)", rec.Code, rec.Body.String())
	}
	if rec := bearerCall("GET", testNativeAPI+"/environments/main/hosts", saDeniedTok, ""); rec.Code != 200 {
		t.Fatalf("external API denial must NOT block platform hosts read (got %d: %s)", rec.Code, rec.Body.String())
	}
	// Conversely, saViewer authorized on the external API can invoke GET external API...
	if rec := bearerCall("GET", gwBase+"/invoke/"+nativeRuleID+"?env=viewer", saViewerTok, ""); rec.Code != 200 {
		t.Fatalf("viewer service account authorized on external API should invoke GET (got %d: %s)", rec.Code, rec.Body.String())
	}
	// ...but external API authorization NEVER grants platform internal write permissions (gateway.upstream:write / gateway.rule:write)!
	if rec := bearerCall("POST", gwBase+"/upstreams", saViewerTok, `{"alias":"sneaky","name":"Sneaky","baseUrl":"https://example.invalid"}`); rec.Code != 403 {
		t.Fatalf("external API auth must NOT grant platform upstream write (got %d: %s)", rec.Code, rec.Body.String())
	}
	if rec := bearerCall("DELETE", gwBase+"/rules/"+nativeRuleID, saViewerTok, ""); rec.Code != 403 {
		t.Fatalf("external API auth must NOT grant platform rule delete (got %d: %s)", rec.Code, rec.Body.String())
	}

	// 5. Verify unified call log returns calls from BOTH native invoke and legacy dispatch.
	var callsPage struct {
		Items []gateway.UnifiedCallView `json:"items"`
		Total int                       `json:"total"`
	}
	identityRequest(t, h, "GET", gwBase+"/calls?limit=50", nil, admin, 200, &callsPage)
	if callsPage.Total < 5 || len(callsPage.Items) < 5 {
		t.Fatalf("expected unified call log to include native & legacy calls, got total=%d len=%d", callsPage.Total, len(callsPage.Items))
	}
	foundServiceAcctCall := false
	for _, c := range callsPage.Items {
		if c.CallerType == "service_account" && c.CallerID == saAllowedID {
			foundServiceAcctCall = true
		}
		if strings.Contains(c.RequestPath, "hiops_sa_") {
			t.Fatalf("service account token leaked into gateway_calls: %+v", c)
		}
	}
	if !foundServiceAcctCall {
		t.Fatalf("expected service account call in unified gateway_calls, items=%+v", callsPage.Items)
	}

	// 6. Verify per-environment isolation: sibling environment can register same upstream alias "orders" pointing to backend B.
	blue := createProjectionEnvironment(t, h, admin, "接口隔离蓝环境")
	blueBase := testNativeAPI + "/environments/" + blue + "/gateway"
	identityRequest(t, h, "POST", blueBase+"/upstreams", map[string]any{
		"alias": "orders", "name": "蓝环境订单", "baseUrl": upstreamB.URL,
	}, admin, 201, nil)
	var blueRule map[string]any
	identityRequest(t, h, "POST", blueBase+"/rules", map[string]any{
		"name": "blue-order", "service": "orders", "method": "GET",
		"path": "/v1/blue", "perMinute": 10, "enabled": true,
	}, admin, 200, &blueRule)
	var blueResp map[string]any
	identityRequest(t, h, "GET", blueBase+"/invoke/"+blueRule["id"].(string), nil, admin, 200, &blueResp)
	if blueResp["backend"] != "B" || blueResp["path"] != "/v1/blue" {
		t.Fatalf("blue environment should route to backend B, got %v", blueResp)
	}

	// Clean delete rule & upstream in main to verify full CRUD lifecycle.
	identityRequest(t, h, "DELETE", gwBase+"/rules/"+nativeRuleID, nil, admin, 200, nil)
	identityRequest(t, h, "DELETE", gwBase+"/rules/migrated-legacy-rule", nil, admin, 200, nil)
	identityRequest(t, h, "DELETE", gwBase+"/upstreams/"+createdUp.ID, nil, admin, 200, nil)
}
