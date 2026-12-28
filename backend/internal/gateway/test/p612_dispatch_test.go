package gateway_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/audit"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"hiops/internal/testkit"

	_ "github.com/lib/pq"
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
	db := testkit.Environment(t)
	testkit.AddAdmin(t, db, "admin")
	testkit.AddUser(t, db, "viewer", "main", perm.LevelRead)
	if _, err := db.Exec(`INSERT INTO iam_users(id,username,name,password_hash) VALUES ('outsider','outsider','outsider','unused')`); err != nil {
		t.Fatal(err)
	}
	if err := audit.EnsureUpcomingAuditPartitions(t.Context(), db, time.Now()); err != nil {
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

	certPool := x509.NewCertPool()
	certPool.AddCert(h.upstream.Certificate())
	tlsCfg := &tls.Config{RootCAs: certPool, MinVersion: tls.VersionTLS12}

	mux := http.NewServeMux()
	ns := &gateway.NativeService{
		DB:        db,
		TLSConfig: tlsCfg,
		Client:    h.upstream.Client(),
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, _ perm.Level) (httpx.Actor, bool) {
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

func TestP612RouterAddressPG16(t *testing.T) {
	h := newP612Harness(t)
	hostPort := h.upstreamHostPort()
	for _, domain := range []string{"https://host", ":8080", "host:", "host:0", "host:65536", "host:1:2", "host/a/../b", "host/{missing}"} {
		status, _ := h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{"name": "无效地址", "urlType": "https", "domainName": domain}, nil)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("domain %q: HTTP %d", domain, status)
		}
	}
	for _, bad := range []string{"", "   ", "ftp", "https://", "http://", "HTTPS", " http ", "ftp://", "ws", "wss://", "svc://", "javascript:", "https:/", "http://evil.invalid"} {
		status, raw := h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{
			"name":       "非法协议路由",
			"urlType":    bad,
			"domainName": hostPort,
			"isDefault":  false,
		}, nil)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for bad urlType=%q, got HTTP %d: %s", bad, status, string(raw))
		}
	}

	status, raw := h.doJSON("POST", "/api/v1/environments/main/gateway/routers", map[string]any{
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
}

func TestP612ParameterMappingPG16(t *testing.T) {
	h := newP612Harness(t)
	hostPort := h.upstreamHostPort()

	// Read, edit and invoke use the same keys.
	status, raw := h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
		"name":            "地区样例",
		"service":         "demo68",
		"method":          "GET",
		"path":            "/v1/regions",
		"queryKeys":       []string{"city"},
		"strictQueryKeys": false,
		"parameters": []map[string]any{
			{"type": "query", "targetIn": "query", "source": "city", "target": "region"},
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
		ruleDetail.Rule.Parameters[0] != (gateway.Parameter{Type: "query", Source: "city", TargetIn: "query", Target: "region"}) {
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
			{"type": "query", "targetIn": "query", "source": "city", "target": "region"},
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
			{"type": "header", "targetIn": "header", "source": "X-Client-City", "target": "X-Upstream-Region"},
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
		{"type": "header", "targetIn": "header", "source": "Authorization", "target": "X-Leak"},
		{"type": "header", "targetIn": "header", "source": "Cookie", "target": "X-Leak"},
		{"type": "header", "targetIn": "header", "source": "X-Client", "target": "Authorization"},
		{"type": "header", "targetIn": "header", "source": "X-Client", "target": "X-HiOPS-Role"},
		{"type": "header", "source": "Authorization", "targetIn": "body", "target": "x"},
		{"type": "static", "targetIn": "header", "target": "Authorization", "value": "Bearer fake"},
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
INSERT INTO gateway_rules (id, environment_id, rule_kind, name, app_id, upstream_alias, method, fixed_path, parameters, enabled, is_limit, per_minute)
VALUES ($1, 'main', 'api', '预存受保护头规则', 'main', 'demo68', 'GET', '/v1/forbidden',
        '[{"type":"header","targetIn":"query","source":"Authorization","target":"X-Leak"}]'::jsonb, true, false, 100)`, forbiddenStoredID); err != nil {
		t.Fatalf("insert stored forbidden header rule: %v", err)
	}
	h.resetHits()
	status, _ = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+forbiddenStoredID, nil, map[string]string{
		"Authorization": "Bearer topsecret",
	})
	if status != http.StatusForbidden || h.hitCount() != 0 {
		t.Fatalf("expected 403 and 0 hits for pre-stored forbidden header rule, got HTTP %d hits=%d", status, h.hitCount())
	}

	// Static and cross-location copies.
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/rules", map[string]any{
		"name":            "跨位置映射和静态附加",
		"service":         "demo68",
		"method":          "POST",
		"path":            "/v1/combo",
		"strictQueryKeys": false,
		"parameters": []map[string]any{
			{"type": "query", "source": "city", "targetIn": "query", "target": "region"},
			{"type": "body", "source": "body_code", "targetIn": "query", "target": "code"},
			{"type": "query", "source": "city", "targetIn": "body", "target": "mappedCity"},
			{"type": "static", "targetIn": "header", "target": "X-Channel", "value": "review"},
			{"type": "static", "targetIn": "query", "target": "tenant", "value": "demo"},
			{"type": "static", "targetIn": "body", "target": "tag", "value": "gw"},
		},
		"enabled":   true,
		"isLimit":   true,
		"perMinute": 100,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("create copy+static combo rule failed: HTTP %d: %s", status, string(raw))
	}
	var comboRule struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &comboRule)
	h.resetHits()
	status, raw = h.doJSON("POST", "/api/v1/environments/main/gateway/invoke/"+comboRule.ID+"?city=nagoya", map[string]any{
		"body_code": "A100",
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("invoke copy+static combo rule failed: HTTP %d: %s", status, string(raw))
	}
	hit = h.lastHit()
	if hit.Query.Get("region") != "nagoya" || hit.Query.Get("code") != "A100" || hit.Query.Get("tenant") != "demo" {
		t.Fatalf("copy+static query mismatch: rawQuery=%q", hit.RawQuery)
	}
	if hit.Headers.Get("X-Channel") != "review" {
		t.Fatalf("expected X-Channel=review, got %q", hit.Headers.Get("X-Channel"))
	}
	var sentBody map[string]any
	if err := json.Unmarshal([]byte(hit.Body), &sentBody); err != nil || sentBody["mappedCity"] != "nagoya" || sentBody["tag"] != "gw" {
		t.Fatalf("copy+static body mismatch: body=%q err=%v", hit.Body, err)
	}

	// 5. Unknown or ambiguous parameter definitions MUST be rejected (422) without guessing.
	for _, invalid := range []map[string]any{
		{"type": "magic", "source": "city", "target": "region"},
		{"type": "path", "source": "id", "target": "itemId"},
		{"type": "cookie", "source": "sid", "target": "session"},
		{"type": "static", "source": "env", "targetIn": "query", "target": "prod"},
		{"type": "query", "source": "", "targetIn": "query", "target": "region"},
		{"type": "query", "source": "city", "targetIn": "query", "target": ""},
		{"type": "header", "source": "X-A", "targetIn": "header", "target": ""},
		{"type": "body", "source": "city", "target": "region"},
		{"type": "config", "targetIn": "query", "target": "city", "value": "tokyo"},
		{"type": "mapping", "source": "city", "targetIn": "query", "target": "region"},
		{"type": "static", "targetIn": "body", "target": "tag", "name": "removed"},
		{"targetIn": "query", "target": "region", "value": "tokyo"},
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
INSERT INTO gateway_rules (id, environment_id, rule_kind, name, app_id, upstream_alias, method, fixed_path, parameters, enabled, is_limit, per_minute)
VALUES ($1, 'main', 'api', '预存未知类型规则', 'main', 'demo68', 'GET', '/v1/unknown',
        '[{"type":"magic","source":"city","target":"region"}]'::jsonb, true, false, 100)`, unknownStoredID); err != nil {
		t.Fatalf("insert stored unknown param type rule: %v", err)
	}
	h.resetHits()
	status, _ = h.doJSON("GET", "/api/v1/environments/main/gateway/invoke/"+unknownStoredID+"?city=osaka", nil, nil)
	if status != http.StatusUnprocessableEntity || h.hitCount() != 0 {
		t.Fatalf("expected 422 and 0 hits for pre-stored unknown param type, got HTTP %d hits=%d", status, h.hitCount())
	}
}

func TestP612QueryMultiEmptyAndBodyPG16(t *testing.T) {
	h := newP612Harness(t)
	for _, tc := range []struct{ method, params string }{
		{"GET", `[{"type":"query","source":"city","targetIn":"query","target":"region"}]`},
		{"POST", `[{"type":"body","source":"city","targetIn":"query","target":"region"},{"type":"static","targetIn":"body","target":"tag","value":"  east "},{"type":"body","source":"seq","targetIn":"body","target":"copy"}]`},
	} {
		if _, err := h.db.Exec(`
 INSERT INTO gateway_rules (id,environment_id,rule_kind,name,app_id,upstream_alias,method,fixed_path,parameters,enabled,is_limit,per_minute,strict_query_keys)
 VALUES ($1,'main','api',$1,'main','demo68',$1,'/v1/regions',$2::jsonb,true,false,100,false)`, tc.method, tc.params); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/v1/environments/main/gateway/invoke/"
	for _, tc := range []struct {
		query  string
		values []string
	}{
		{"?city=tokyo", []string{"tokyo"}},
		{"?city=tokyo&city=kobe", []string{"tokyo", "kobe"}},
		{"", nil},
		{"?city=", []string{""}},
		{"?region=default", []string{"default"}},
	} {
		h.resetHits()
		status, raw := h.doJSON("GET", path+"GET"+tc.query, nil, nil)
		if status != http.StatusOK || h.hitCount() != 1 {
			t.Fatalf("%s -> HTTP %d: %s", tc.query, status, raw)
		}
		if got := h.lastHit().Query["region"]; !reflect.DeepEqual(got, tc.values) {
			t.Fatalf("%s -> %q, want %q", tc.query, got, tc.values)
		}
	}
	h.resetHits()
	status, _ := h.doJSON("POST", path+"POST?region=fallback", map[string]any{"seq": int64(9007199254740993)}, nil)
	if status != http.StatusOK || h.hitCount() != 1 {
		t.Fatalf("body dispatch HTTP %d", status)
	}
	hit := h.lastHit()
	var fields map[string]json.RawMessage
	if hit.Query.Get("region") != "fallback" || json.Unmarshal([]byte(hit.Body), &fields) != nil || string(fields["seq"]) != "9007199254740993" || string(fields["copy"]) != "9007199254740993" || string(fields["tag"]) != `"  east "` {
		t.Fatalf("body mapping altered fallback, integer or whitespace: query=%v body=%s", hit.Query, hit.Body)
	}
	h.resetHits()
	status, _ = h.doJSON("POST", path+"POST", nil, nil)
	if status != http.StatusUnprocessableEntity || h.hitCount() != 0 {
		t.Fatalf("POST without JSON content type: %d, %d hits", status, h.hitCount())
	}
}
