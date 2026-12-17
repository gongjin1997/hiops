package gateway_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

type capturedUpstreamHit struct {
	Method   string
	Path     string
	RawQuery string
	Query    url.Values
	Headers  http.Header
	Body     string
}

type p612Harness struct {
	t        *testing.T
	db       *sql.DB
	srv      *httptest.Server
	upstream *httptest.Server
	mu       sync.Mutex
	hits     []capturedUpstreamHit
}

func newP612Harness(t *testing.T) *p612Harness {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL 16 integration tests")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })

	schema := "p612_gw_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	bootstrapDDL := `
CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 RAISE EXCEPTION 'immutable';
END $$;
CREATE TABLE env_environments (id text PRIMARY KEY);
CREATE TABLE iam_users (id text PRIMARY KEY, is_admin boolean NOT NULL DEFAULT false, account_status text NOT NULL DEFAULT 'active');
CREATE TABLE iam_memberships (project_id text NOT NULL, user_id text NOT NULL, role text NOT NULL, PRIMARY KEY(project_id, user_id));
INSERT INTO env_environments (id) VALUES ('main');
INSERT INTO iam_users (id, is_admin, account_status) VALUES
 ('admin', true, 'active'),
 ('viewer', false, 'active'),
 ('outsider', false, 'active');
INSERT INTO iam_memberships (project_id, user_id, role) VALUES ('main', 'viewer', 'viewer');
` + audit.UnifiedAuditSchema + "\n" + audit.PartitionRetentionSchema + "\n" + audit.SignKeyIDSchema + "\n" +
		gateway.Schema + gateway.ManageSchema + gateway.DispatchSchema + gateway.RequestInfoSchema + gateway.UnifiedGatewayEnvSchema +
		gateway.RuleTagsSchema
	if _, err := db.Exec(bootstrapDDL); err != nil {
		t.Fatalf("bootstrap p612 PG16 schema: %v", err)
	}
	if err := audit.InitAuditStorage(t.Context(), db); err != nil {
		t.Fatalf("init audit storage: %v", err)
	}

	h := &p612Harness{t: t, db: db}
	h.upstream = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.hits = append(h.hits, capturedUpstreamHit{
			Method:   r.Method,
			Path:     r.URL.Path,
			RawQuery: r.URL.RawQuery,
			Query:    r.URL.Query(),
			Headers:  r.Header.Clone(),
			Body:     string(raw),
		})
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"path":   r.URL.Path,
			"query":  r.URL.RawQuery,
			"region": r.URL.Query().Get("region"),
			"city":   r.URL.Query().Get("city"),
		})
	}))
	t.Cleanup(h.upstream.Close)

	upstreamURL, err := url.Parse(h.upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	certPool := x509.NewCertPool()
	certPool.AddCert(h.upstream.Certificate())
	tlsCfg := &tls.Config{RootCAs: certPool, MinVersion: tls.VersionTLS12}
	fallbackOrigins := map[string]*url.URL{"demo68": upstreamURL}

	mux := http.NewServeMux()
	ns := &gateway.NativeService{
		DB:        db,
		Upstreams: fallbackOrigins,
		TLSConfig: tlsCfg,
		Client:    h.upstream.Client(),
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, _ string) (httpx.Actor, bool) {
			actorID := r.Header.Get("X-Test-Actor")
			if actorID == "" {
				actorID = "admin"
			}
			return httpx.Actor{ID: actorID, Username: actorID, IsAdmin: actorID == "admin"}, true
		},
		WithEnvTx: func(_ context.Context, _ *sql.Tx, env string, _ bool, fn func(appID string) error) error {
			return fn(env)
		},
	}
	ns.RegisterNativeRoutes(mux)
	gateway.Register(mux, db, nil, gateway.Options{Now: time.Now})
	gateway.RegisterDispatchWithTLS(mux, db, fallbackOrigins, nil, tlsCfg)

	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)

	// Register the isolated local TLS sample upstream via the standard environment upstream API.
	status, body := h.doJSON("POST", "/api/v1/environments/main/gateway/upstreams", map[string]any{
		"alias":           "demo68",
		"name":            "本地样例服务",
		"baseUrl":         h.upstream.URL,
		"timeoutMs":       4000,
		"healthCheckPath": "/healthz",
		"description":     "隔离本地样例",
		"enabled":         true,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("seed local TLS upstream failed: HTTP %d: %s", status, string(body))
	}
	return h
}

func (h *p612Harness) upstreamHostPort() string {
	h.t.Helper()
	u, err := url.Parse(h.upstream.URL)
	if err != nil {
		h.t.Fatal(err)
	}
	return u.Host
}

func (h *p612Harness) resetHits() {
	h.mu.Lock()
	h.hits = nil
	h.mu.Unlock()
}

func (h *p612Harness) lastHit() capturedUpstreamHit {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.hits) == 0 {
		h.t.Fatal("expected at least one upstream hit, got 0")
	}
	return h.hits[len(h.hits)-1]
}

func (h *p612Harness) hitCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.hits)
}

func (h *p612Harness) doJSON(method, path string, payload any, headers map[string]string) (int, []byte) {
	h.t.Helper()
	var body io.Reader
	if payload != nil {
		switch v := payload.(type) {
		case string:
			body = strings.NewReader(v)
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				h.t.Fatal(err)
			}
			body = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, h.srv.URL+path, body)
	if err != nil {
		h.t.Fatal(err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return res.StatusCode, out
}

func TestP612RouterURLTypeCompatPG16(t *testing.T) {
	h := newP612Harness(t)
	hostPort := h.upstreamHostPort()

	// 1. Current UI default: urlType="https" (bare scheme without ://) creates router with canonical "https://".
	status, raw := h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{
		"name":       "默认路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  true,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("POST routers with urlType=https failed: HTTP %d: %s", status, string(raw))
	}
	var created gateway.UnifiedRouterView
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode created router: %v", err)
	}
	if created.ID == "" || created.URLType != "https://" || created.DomainName != hostPort || !created.IsDefault {
		t.Fatalf("unexpected created router: %+v", created)
	}

	// Verify DB row and GET readback both store canonical "https://".
	var dbURLType string
	if err := h.db.QueryRow(`SELECT url_type FROM gateway_rules WHERE rule_kind='router' AND id=$1`, created.ID).Scan(&dbURLType); err != nil {
		t.Fatalf("query created router row: %v", err)
	}
	if dbURLType != "https://" {
		t.Fatalf("DB url_type = %q, want https://", dbURLType)
	}
	status, raw = h.doJSON("GET", "/api/v1/environments/main/gateway/routers", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET routers failed: HTTP %d: %s", status, string(raw))
	}
	var listed struct {
		Items []gateway.UnifiedRouterView `json:"items"`
		Total int                         `json:"total"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil || listed.Total != 1 || listed.Items[0].URLType != "https://" {
		t.Fatalf("unexpected router list: %s (err=%v)", string(raw), err)
	}

	// 2. PUT edit with both canonical "https://" (UI unchanged) and bare "http" / "https" (UI Select switch).
	status, raw = h.doJSON("PUT", "/api/v1/environments/main/gateway/routers/"+created.ID, map[string]any{
		"name":       "默认路由",
		"urlType":    "https://",
		"domainName": hostPort,
		"isDefault":  true,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("PUT router with canonical https:// failed: HTTP %d: %s", status, string(raw))
	}
	status, raw = h.doJSON("PUT", "/api/v1/environments/main/gateway/routers/"+created.ID, map[string]any{
		"name":       "默认路由",
		"urlType":    "http",
		"domainName": hostPort,
		"isDefault":  true,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("PUT router with bare http failed: HTTP %d: %s", status, string(raw))
	}
	var updated gateway.UnifiedRouterView
	_ = json.Unmarshal(raw, &updated)
	if updated.URLType != "http://" {
		t.Fatalf("updated urlType = %q, want http://", updated.URLType)
	}
	// Restore to https for dispatch test against TLS sample upstream.
	status, raw = h.doJSON("PUT", "/api/v1/environments/main/gateway/routers/"+created.ID, map[string]any{
		"name":       "默认路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  true,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("PUT router restore https failed: HTTP %d: %s", status, string(raw))
	}

	// 3. Legacy format ("http://" / "https://") and legacy /runtime/router/save both work canonically.
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{
		"name":       "旧格式HTTP路由",
		"urlType":    "http://",
		"domainName": "legacy.invalid",
		"isDefault":  false,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("POST router with legacy http:// failed: HTTP %d: %s", status, string(raw))
	}
	status, raw = h.doJSON("POST", gateway.RouterPrefix+"/save", map[string]any{
		"name":       "旧接口短协议路由",
		"urlType":    "https",
		"domainName": "legacy-bare.invalid",
		"isDefault":  false,
	}, map[string]string{"userid": "admin"})
	if status != http.StatusOK {
		t.Fatalf("legacy /runtime/router/save failed: HTTP %d: %s", status, string(raw))
	}
	var legacyResp map[string]any
	_ = json.Unmarshal(raw, &legacyResp)
	if legacyResp["status"] != float64(200) {
		t.Fatalf("legacy /runtime/router/save expected status 200, got %v", legacyResp)
	}
	if legacyData, ok := legacyResp["data"].(map[string]any); !ok || legacyData["urlType"] != "https://" {
		t.Fatalf("legacy save should normalize urlType to https://, got %v", legacyResp)
	}

	// 4. Pre-existing DB row with bare url_type='https' still resolves properly on dispatch and Store read-through.
	bareRouterID := "bare-stored-router"
	if _, err := h.db.Exec(`
INSERT INTO gateway_rules (id, project_id, rule_kind, name, url_type, domain_name, is_default, enabled)
VALUES ($1, 'main', 'router', '预存无冒号路由', 'https', $2, false, true)`, bareRouterID, hostPort); err != nil {
		t.Fatalf("insert pre-existing bare router: %v", err)
	}
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
		"name":      "关联预存路由接口",
		"routerId":  bareRouterID,
		"method":    "GET",
		"path":      "/v1/from-bare-router",
		"enabled":   true,
		"isLimit":   true,
		"perMinute": 100,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("create rule bound to bare router failed: HTTP %d: %s", status, string(raw))
	}
	var bareRule struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &bareRule)
	h.resetHits()
	status, raw = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+bareRule.ID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("invoke via pre-existing bare router failed: HTTP %d: %s", status, string(raw))
	}
	if hit := h.lastHit(); hit.Path != "/v1/from-bare-router" {
		t.Fatalf("unexpected upstream path via bare router: %+v", hit)
	}

	// 5. Unknown/invalid schemes are strictly rejected (no guessing).
	for _, bad := range []string{"", "   ", "ftp", "ftp://", "ws", "wss://", "svc://", "javascript:", "https:/", "http://evil.invalid"} {
		status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{
			"name":       "非法协议路由",
			"urlType":    bad,
			"domainName": hostPort,
			"isDefault":  false,
		}, nil)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for bad urlType=%q, got HTTP %d: %s", bad, status, string(raw))
		}
	}

	// 6. Access constraints and outbound allowlist remain strictly enforced.
	// Non-member outsider is rejected with 404 (environment isolation) and creates 0 rows.
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{
		"name":       "越权路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  false,
	}, map[string]string{"X-Test-Actor": "outsider"})
	if status != http.StatusNotFound {
		t.Fatalf("expected 404 for non-member outsider creating router, got HTTP %d: %s", status, string(raw))
	}
	var outsiderCount int
	if err := h.db.QueryRow(`SELECT count(*) FROM gateway_rules WHERE rule_kind='router' AND name='越权路由'`).Scan(&outsiderCount); err != nil || outsiderCount != 0 {
		t.Fatalf("outsider router write must persist 0 rows, got count=%d err=%v", outsiderCount, err)
	}
	// Router pointing to an unregistered domain is saved as metadata, but invocation MUST still be blocked (503).
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{
		"name":       "未登记上游路由",
		"urlType":    "https",
		"domainName": "unregistered.example.invalid",
		"isDefault":  false,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create unregistered-domain router failed: HTTP %d: %s", status, string(raw))
	}
	var unregRouter gateway.UnifiedRouterView
	_ = json.Unmarshal(raw, &unregRouter)
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
		"name":      "未登记路由接口",
		"routerId":  unregRouter.ID,
		"method":    "GET",
		"path":      "/v1/blocked",
		"enabled":   true,
		"isLimit":   true,
		"perMinute": 100,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("create rule on unregistered router failed: HTTP %d: %s", status, string(raw))
	}
	var blockedRule struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &blockedRule)
	h.resetHits()
	status, raw = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+blockedRule.ID, nil, nil)
	if status != http.StatusServiceUnavailable || h.hitCount() != 0 {
		t.Fatalf("expected 503 and 0 upstream hits for unregistered router host, got HTTP %d hits=%d body=%s", status, h.hitCount(), string(raw))
	}
}

func TestP612ParameterMappingCompatPG16(t *testing.T) {
	h := newP612Harness(t)
	hostPort := h.upstreamHostPort()

	// 1. Current UI query mapping: {type:"query", source:"city", target:"region"} on GET rule.
	status, raw := h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
		"name":            "地区样例",
		"service":         "demo68",
		"method":          "GET",
		"path":            "/v1/regions",
		"queryKeys":       []string{"city"},
		"strictQueryKeys": false,
		"parameters": []map[string]any{
			{"type": "query", "source": "city", "target": "region"},
		},
		"enabled":   true,
		"isLimit":   true,
		"perMinute": 1000,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("create GET query-mapping rule failed: HTTP %d: %s", status, string(raw))
	}
	var getRule struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &getRule)

	// Verify stored parameter preserves UI shape for overview/edit round-trip.
	status, raw = h.doJSON("GET", "/api/v1/environments/main/gateway/rules/"+getRule.ID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("read back GET rule failed: HTTP %d: %s", status, string(raw))
	}
	var ruleDetail struct {
		Rule gateway.UnifiedRuleView `json:"rule"`
	}
	_ = json.Unmarshal(raw, &ruleDetail)
	if len(ruleDetail.Rule.Parameters) != 1 ||
		ruleDetail.Rule.Parameters[0].Type == nil || *ruleDetail.Rule.Parameters[0].Type != "query" ||
		ruleDetail.Rule.Parameters[0].Source == nil || *ruleDetail.Rule.Parameters[0].Source != "city" ||
		ruleDetail.Rule.Parameters[0].Target == nil || *ruleDetail.Rule.Parameters[0].Target != "region" {
		t.Fatalf("stored parameters altered unexpectedly: %+v", ruleDetail.Rule.Parameters)
	}

	// Invoke with ?city=osaka -> local TLS upstream MUST receive region=osaka!
	h.resetHits()
	status, raw = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+getRule.ID+"?city=osaka", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("invoke GET query-mapping rule failed: HTTP %d: %s", status, string(raw))
	}
	hit := h.lastHit()
	if hit.Path != "/v1/regions" || hit.Query.Get("region") != "osaka" {
		t.Fatalf("expected local TLS upstream to receive region=osaka, got path=%q rawQuery=%q", hit.Path, hit.RawQuery)
	}

	// Invoke WITHOUT ?city -> upstream must NOT receive a fabricated empty region=.
	h.resetHits()
	status, raw = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+getRule.ID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("invoke GET query-mapping without source param failed: HTTP %d: %s", status, string(raw))
	}
	if hit := h.lastHit(); hit.Query.Has("region") {
		t.Fatalf("absent source param should not fabricate empty region=, got rawQuery=%q", hit.RawQuery)
	}

	// Legacy /runtime/api dispatch on the exact same stored rule also applies city -> region!
	h.resetHits()
	status, raw = h.doJSON("GET", gateway.DispatchPrefix+"regions?city=sapporo", nil, map[string]string{
		"appKey": getRule.ID,
		"appid":  "main",
		"userid": "admin",
	})
	if status != http.StatusOK {
		t.Fatalf("legacy dispatch of UI query-mapping rule failed: HTTP %d: %s", status, string(raw))
	}
	if hit := h.lastHit(); hit.Query.Get("region") != "sapporo" {
		t.Fatalf("legacy dispatch did not map city->region, got rawQuery=%q", hit.RawQuery)
	}

	// 2. Strict query keys + UI router (urlType="https") + UI query mapping together end-to-end!
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{
		"name":       "联调路由",
		"urlType":    "https",
		"domainName": hostPort,
		"isDefault":  false,
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create router for combined test failed: HTTP %d: %s", status, string(raw))
	}
	var combinedRouter gateway.UnifiedRouterView
	_ = json.Unmarshal(raw, &combinedRouter)

	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
		"name":            "严格路由映射样例",
		"routerId":        combinedRouter.ID,
		"method":          "GET",
		"path":            "/v1/strict-regions",
		"queryKeys":       []string{"city"},
		"strictQueryKeys": true,
		"parameters": []map[string]any{
			{"type": "query", "source": "city", "target": "region"},
		},
		"enabled":   true,
		"isLimit":   true,
		"perMinute": 100,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("create strict router+query rule failed: HTTP %d: %s", status, string(raw))
	}
	var strictRule struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &strictRule)
	h.resetHits()
	status, raw = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+strictRule.ID+"?city=kobe", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("invoke strict router+query rule failed: HTTP %d: %s", status, string(raw))
	}
	if hit := h.lastHit(); hit.Path != "/v1/strict-regions" || hit.Query.Get("region") != "kobe" {
		t.Fatalf("strict router+query hit mismatch: path=%q rawQuery=%q", hit.Path, hit.RawQuery)
	}
	// Undeclared query key still rejected with 422 (strictQueryKeys not relaxed).
	h.resetHits()
	status, _ = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+strictRule.ID+"?city=kobe&evil=1", nil, nil)
	if status != http.StatusUnprocessableEntity || h.hitCount() != 0 {
		t.Fatalf("expected 422 and 0 hits for undeclared query key, got HTTP %d hits=%d", status, h.hitCount())
	}

	// 3. UI header mapping: {type:"header", source:"X-Client-City", target:"X-Upstream-Region"} + header protection.
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
		"name":            "请求头映射样例",
		"service":         "demo68",
		"method":          "GET",
		"path":            "/v1/header-map",
		"strictQueryKeys": false,
		"parameters": []map[string]any{
			{"type": "header", "source": "X-Client-City", "target": "X-Upstream-Region"},
		},
		"enabled":   true,
		"isLimit":   true,
		"perMinute": 100,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("create header-mapping rule failed: HTTP %d: %s", status, string(raw))
	}
	var headerRule struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &headerRule)
	h.resetHits()
	status, raw = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+headerRule.ID, nil, map[string]string{
		"X-Client-City": "kyoto",
	})
	if status != http.StatusOK {
		t.Fatalf("invoke header-mapping rule failed: HTTP %d: %s", status, string(raw))
	}
	if hit := h.lastHit(); hit.Headers.Get("X-Upstream-Region") != "kyoto" {
		t.Fatalf("expected X-Upstream-Region=kyoto, got headers=%v", hit.Headers)
	}

	// Protected headers MUST be rejected on save (403) AND if pre-stored directly in DB at dispatch (403).
	for _, badParam := range []map[string]any{
		{"type": "header", "source": "Authorization", "target": "X-Leak"},
		{"type": "header", "source": "Cookie", "target": "X-Leak"},
		{"type": "header", "source": "X-Client", "target": "Authorization"},
		{"type": "header", "source": "X-Client", "target": "X-HiOPS-Role"},
		{"type": "mapping", "source": "header", "target": "header", "name": "Authorization", "value": "X-Leak"},
		{"type": "config", "target": "header", "name": "Authorization", "value": "Bearer fake"},
	} {
		status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
			"name":      "禁止请求头-" + store.UID(),
			"service":   "demo68",
			"method":    "GET",
			"path":      "/v1/forbidden-hdr",
			"enabled":   true,
			"isLimit":   true,
			"perMinute": 100,
			"parameters": []map[string]any{
				badParam,
			},
		}, nil)
		if status != http.StatusForbidden {
			t.Fatalf("expected 403 saving forbidden header param %v, got HTTP %d: %s", badParam, status, string(raw))
		}
	}

	// Pre-stored DB row with forbidden header mapping still blocked at dispatch (403).
	forbiddenStoredID := "stored-forbidden-hdr"
	if _, err := h.db.Exec(`
INSERT INTO gateway_rules (id, project_id, rule_kind, name, app_id, upstream_alias, method, target_url, fixed_path, parameters, enabled, is_limit, per_minute)
VALUES ($1, 'main', 'api', '预存受保护头规则', 'main', 'demo68', 'GET', 'svc://demo68/v1/forbidden', '/v1/forbidden',
        '[{"type":"header","source":"Authorization","target":"X-Leak"}]'::jsonb, true, false, 100)`, forbiddenStoredID); err != nil {
		t.Fatalf("insert stored forbidden header rule: %v", err)
	}
	h.resetHits()
	status, _ = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+forbiddenStoredID, nil, map[string]string{
		"Authorization": "Bearer topsecret",
	})
	if status != http.StatusForbidden || h.hitCount() != 0 {
		t.Fatalf("expected 403 and 0 hits for pre-stored forbidden header rule, got HTTP %d hits=%d", status, h.hitCount())
	}

	// 4. Existing legacy formats (type="mapping", type="config", explicit type="static") all work deterministically.
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
		"name":            "旧格式与静态综合样例",
		"service":         "demo68",
		"method":          "POST",
		"path":            "/v1/legacy-combo",
		"strictQueryKeys": false,
		"parameters": []map[string]any{
			{"type": "mapping", "source": "parameter", "target": "parameter", "name": "old_city", "value": "new_region"},
			{"type": "mapping", "source": "body", "target": "parameter", "name": "body_code", "value": "code"},
			{"type": "mapping", "source": "parameter", "target": "body", "name": "old_city", "value": "mappedCity"},
			{"type": "config", "target": "header", "name": "X-Legacy-Static", "value": "from-legacy"},
			{"type": "static", "target": "parameter", "name": "tenant", "value": "demo"},
			{"type": "static", "target": "body", "name": "tag", "value": "gw"},
		},
		"enabled":   true,
		"isLimit":   true,
		"perMinute": 100,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("create legacy+static combo rule failed: HTTP %d: %s", status, string(raw))
	}
	var comboRule struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &comboRule)
	h.resetHits()
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/invoke/"+comboRule.ID+"?old_city=nagoya", map[string]any{
		"body_code": "A100",
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("invoke legacy+static combo rule failed: HTTP %d: %s", status, string(raw))
	}
	hit = h.lastHit()
	if hit.Query.Get("new_region") != "nagoya" || hit.Query.Get("code") != "A100" || hit.Query.Get("tenant") != "demo" {
		t.Fatalf("legacy+static query mismatch: rawQuery=%q", hit.RawQuery)
	}
	if hit.Headers.Get("X-Legacy-Static") != "from-legacy" {
		t.Fatalf("expected X-Legacy-Static=from-legacy, got %q", hit.Headers.Get("X-Legacy-Static"))
	}
	var sentBody map[string]any
	if err := json.Unmarshal([]byte(hit.Body), &sentBody); err != nil || sentBody["mappedCity"] != "nagoya" || sentBody["tag"] != "gw" {
		t.Fatalf("legacy+static body mismatch: body=%q err=%v", hit.Body, err)
	}

	// 5. Unknown or ambiguous parameter definitions MUST be rejected (422) without guessing.
	for _, invalid := range []map[string]any{
		{"type": "magic", "source": "city", "target": "region"},
		{"type": "path", "source": "id", "target": "itemId"},
		{"type": "cookie", "source": "sid", "target": "session"},
		{"type": "static", "source": "env", "target": "prod"}, // ambiguous UI static without location/name
		{"type": "query", "source": "", "target": "region"},
		{"type": "query", "source": "city", "target": ""},
		{"type": "header", "source": "X-A", "target": ""},
		{"type": "mapping", "source": "query", "target": "parameter", "name": "a", "value": "b"},
		{"type": "mapping", "source": "parameter", "target": "parameter", "name": "a", "value": ""},
		{"type": "config", "target": "unknown", "name": "k", "value": "v"},
	} {
		status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
			"name":      "非法参数-" + store.UID(),
			"service":   "demo68",
			"method":    "GET",
			"path":      "/v1/invalid-param",
			"enabled":   true,
			"isLimit":   true,
			"perMinute": 100,
			"parameters": []map[string]any{
				invalid,
			},
		}, nil)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for invalid/ambiguous param %v, got HTTP %d: %s", invalid, status, string(raw))
		}
	}

	// Pre-stored DB row with unknown parameter type must also fail deterministically (422) at dispatch, never silently 200.
	unknownStoredID := "stored-unknown-param-type"
	if _, err := h.db.Exec(`
INSERT INTO gateway_rules (id, project_id, rule_kind, name, app_id, upstream_alias, method, target_url, fixed_path, parameters, enabled, is_limit, per_minute)
VALUES ($1, 'main', 'api', '预存未知类型规则', 'main', 'demo68', 'GET', 'svc://demo68/v1/unknown', '/v1/unknown',
        '[{"type":"magic","source":"city","target":"region"}]'::jsonb, true, false, 100)`, unknownStoredID); err != nil {
		t.Fatalf("insert stored unknown param type rule: %v", err)
	}
	h.resetHits()
	status, _ = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+unknownStoredID+"?city=osaka", nil, nil)
	if status != http.StatusUnprocessableEntity || h.hitCount() != 0 {
		t.Fatalf("expected 422 and 0 hits for pre-stored unknown param type, got HTTP %d hits=%d", status, h.hitCount())
	}
}

func TestP612StoredMappingAndQueryMultiEmptyParityPG16(t *testing.T) {
	h := newP612Harness(t)
	seedRules := []struct {
		id, method, paramsJSON string
	}{
		{"stored-legacy-map", "GET", `[{"type":"mapping","source":"parameter","target":"parameter","name":"city","value":"region"}]`},
		{"stored-current-query", "GET", `[{"type":"query","source":"city","target":"region"}]`},
		{"stored-legacy-fixed", "GET", `[{"target":"parameter","name":"region","value":"west"}]`},
		{"stored-legacy-body", "POST", `[{"type":"mapping","source":"body","target":"parameter","name":"city","value":"region"}]`},
	}
	for _, r := range seedRules {
		if _, err := h.db.Exec(`
INSERT INTO gateway_rules (id, project_id, rule_kind, name, app_id, upstream_alias, method, target_url, fixed_path, parameters, enabled, is_limit, per_minute, strict_query_keys)
VALUES ($1, 'main', 'api', $1, 'main', 'demo68', $2, 'svc://demo68/v1/regions', '/v1/regions', $3::jsonb, true, false, 100, false)`,
			r.id, r.method, r.paramsJSON); err != nil {
			t.Fatalf("seed %s: %v", r.id, err)
		}
	}

	// Same input set across legacy type=mapping (first-value + missing sets "")
	// and current type=query (deterministic multi-value + missing skipped + explicit empty preserved).
	cases := []struct {
		name        string
		ruleID      string
		query       string
		wantPresent bool
		wantRegion  []string
	}{
		{"legacy-single", "stored-legacy-map", "?city=tokyo", true, []string{"tokyo"}},
		{"legacy-repeated-first-only", "stored-legacy-map", "?city=tokyo&city=kobe", true, []string{"tokyo"}},
		{"legacy-missing-sets-empty", "stored-legacy-map", "", true, []string{""}},
		{"legacy-explicit-empty", "stored-legacy-map", "?city=", true, []string{""}},
		{"legacy-missing-overwrites-existing-target", "stored-legacy-map", "?region=default", true, []string{""}},
		{"query-single", "stored-current-query", "?city=tokyo", true, []string{"tokyo"}},
		{"query-repeated-preserves-all", "stored-current-query", "?city=tokyo&city=kobe", true, []string{"tokyo", "kobe"}},
		{"query-missing-skips", "stored-current-query", "", false, nil},
		{"query-explicit-empty-forwards", "stored-current-query", "?city=", true, []string{""}},
		{"query-missing-keeps-existing-target", "stored-current-query", "?region=default", true, []string{"default"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.resetHits()
			status, raw := h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+tc.ruleID+tc.query, nil, nil)
			if status != http.StatusOK || h.hitCount() != 1 {
				t.Fatalf("invoke %s%s failed: status=%d hits=%d body=%s", tc.ruleID, tc.query, status, h.hitCount(), string(raw))
			}
			gotQ := h.lastHit().Query
			if gotQ.Has("region") != tc.wantPresent || !reflect.DeepEqual(gotQ["region"], tc.wantRegion) {
				t.Fatalf("%s%s upstream region=(present=%t, vals=%q), want (present=%t, vals=%q)",
					tc.ruleID, tc.query, gotQ.Has("region"), gotQ["region"], tc.wantPresent, tc.wantRegion)
			}
		})
	}

	// Verify legacy /runtime/api dispatch matches exact same repeated-value parity for both legacy mapping and current query.
	for _, tc := range []struct {
		ruleID     string
		wantRegion []string
	}{
		{"stored-legacy-map", []string{"tokyo"}},
		{"stored-current-query", []string{"tokyo", "kobe"}},
	} {
		h.resetHits()
		status, raw := h.doJSON("GET", gateway.DispatchPrefix+"regions?city=tokyo&city=kobe", nil, map[string]string{
			"appKey": tc.ruleID,
			"appid":  "main",
			"userid": "admin",
		})
		if status != http.StatusOK || h.hitCount() != 1 {
			t.Fatalf("legacy dispatch %s failed: status=%d hits=%d body=%s", tc.ruleID, status, h.hitCount(), string(raw))
		}
		if got := h.lastHit().Query["region"]; !reflect.DeepEqual(got, tc.wantRegion) {
			t.Fatalf("legacy dispatch %s upstream region=%q, want %q", tc.ruleID, got, tc.wantRegion)
		}
	}

	// Verify legacy fixed (empty type) and legacy body mapping parity.
	h.resetHits()
	status, _ := h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/stored-legacy-fixed", nil, nil)
	if status != http.StatusOK || !reflect.DeepEqual(h.lastHit().Query["region"], []string{"west"}) {
		t.Fatalf("legacy fixed parity failed: status=%d region=%q", status, h.lastHit().Query["region"])
	}
	h.resetHits()
	status, _ = h.doJSON("POST", "/api/v1/environments/main/gateway/invoke/stored-legacy-body", map[string]string{"city": "osaka"}, nil)
	if status != http.StatusOK || !reflect.DeepEqual(h.lastHit().Query["region"], []string{"osaka"}) {
		t.Fatalf("legacy body present parity failed: status=%d region=%q", status, h.lastHit().Query["region"])
	}
	h.resetHits()
	status, _ = h.doJSON("POST", "/api/v1/environments/main/gateway/invoke/stored-legacy-body", map[string]string{}, nil)
	if status != http.StatusOK || !reflect.DeepEqual(h.lastHit().Query["region"], []string{""}) {
		t.Fatalf("legacy body missing parity failed: status=%d region=%q", status, h.lastHit().Query["region"])
	}
	h.resetHits()
	status, _ = h.doJSON("POST", "/api/v1/environments/main/gateway/invoke/stored-legacy-body", nil, nil)
	if status != http.StatusUnprocessableEntity || h.hitCount() != 0 {
		t.Fatalf("expected 422 and 0 hits for POST without JSON content type, got status=%d hits=%d", status, h.hitCount())
	}
}
