package app_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/gateway"
	"hiops/internal/httpx"
)

// 配置所属应用、登记的部署应用和平台认定的调用应用可以是三个不同的值。
// 授权页必须能从平台读到实际调用应用，不能根据规则、名单或请求头猜测。
func TestGatewayBoundCallerPostgres(t *testing.T) {
	const bound, slug = "installed-app", "orders"
	const base = testNativeAPI + "/environments/main/gateway"
	var hits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-CSRF-Token") != "" {
			t.Error("session material at upstream")
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"call": r.Header.Get("X-Relay-Call"), "echo": "private-response"})
	}))
	defer upstream.Close()
	pool := x509.NewCertPool()
	pool.AddCert(upstream.Certificate())
	_, h := projectionServer(t, Options{LegacyAppID: bound, GatewayUpstreamTLS: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}})
	admin := loginProjectionUser(t, h, "admin")
	other := createProjectionEnvironment(t, h, admin, "隔离区")
	user := grantProjectionUser(t, h, admin, "main", "tester-706", "operator")
	member := loginProjectionUser(t, h, user.Username)
	var pat struct {
		Token string
		Item  struct{ ID string }
	}
	identityRequest(t, h, "POST", testNativeAPI+"/me/tokens", map[string]any{"name": "test-706", "expiresInDays": 3}, member, 201, &pat)
	if pat.Token == "" || pat.Item.ID == "" {
		t.Fatal("missing test token")
	}
	req := httptest.NewRequest(http.MethodPost, testNativeAPI+"/environments/main/settings/commands",
		strings.NewReader(`{"action":"app","slug":"orders","name":"订单","archived":false,"revision":0}`))
	req.AddCookie(admin)
	req.Header.Set(httpx.IdempotencyKeyHeader, "register-orders-706")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("register app: HTTP %d", w.Code)
	}
	identityRequest(t, h, "POST", base+"/upstreams", map[string]any{"alias": "loop", "baseUrl": upstream.URL, "name": "测试上游"}, admin, 201, nil)
	var rule struct{ ID string }
	identityRequest(t, h, "POST", base+"/rules", map[string]any{"appId": slug, "name": "测试授权", "service": "loop", "method": "GET", "path": "/echo", "enabled": true, "isLimit": false, "needAuthorize": true, "queryKeys": []string{"q"}}, admin, 200, &rule)
	permit := func(apps ...string) {
		t.Helper()
		identityRequest(t, h, "PUT", base+"/rules/"+rule.ID+"/auth", map[string]any{"needAuthorize": true, "authAppIds": apps, "authServiceAccounts": []string{}}, admin, 200, nil)
	}
	permit(slug)
	var detail struct {
		EnvID, CallerAppID string
		Rule               gateway.UnifiedRuleView
	}
	identityRequest(t, h, "GET", base+"/rules/"+rule.ID, nil, member, 200, &detail)
	if detail.Rule.AppID != slug || detail.CallerAppID != bound || detail.EnvID != "main" {
		t.Error("detail must distinguish deployment owner from the bound caller")
	}
	var list struct{ EnvID, CallerAppID string }
	identityRequest(t, h, "GET", base+"/rules", nil, member, 200, &list)
	if list.CallerAppID != bound || list.EnvID != "main" {
		t.Error("list must return the same trusted binding")
	}
	invoke := func(legacy, token bool, want int, claims ...string) {
		t.Helper()
		path := base + "/invoke/" + rule.ID
		if legacy {
			path = gateway.DispatchPrefix + "echo"
		}
		r := httptest.NewRequest(http.MethodGet, path+"?q=private-query", nil)
		if token {
			r.Header.Set("Authorization", "Bearer "+pat.Token)
		} else {
			r.AddCookie(member)
		}
		if legacy {
			r.Header.Set("appkey", rule.ID)
		}
		r.Header.Set("appid", slug)
		for _, claim := range claims {
			r.Header.Add("X-Caller-App", claim)
		}
		before := hits.Load()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Errorf("legacy=%v token=%v HTTP %d want %d", legacy, token, rec.Code, want)
			return
		}
		id := rec.Header().Get(httpx.CanonicalCallIDHeader)
		if want != 200 {
			if id != "" || hits.Load() != before {
				t.Errorf("rejected legacy=%v token=%v: unexpected call ID or upstream hit", legacy, token)
			}
			return
		}
		var res struct{ Call string }
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || id == "" || res.Call != id || hits.Load() != before+1 {
			t.Error("correlation mismatch")
		}
		var record gateway.UnifiedCallView
		raw := identityRequest(t, h, "GET", base+"/calls/"+id, nil, member, 200, &record)
		if record.ID != id || record.RuleID != rule.ID || record.CallerID != user.ID || record.CallerType != "user" || record.AppID != bound ||
			record.RequestPath != "/echo" || bytes.Contains(raw.Body.Bytes(), []byte("private-")) {
			t.Error("unexpected identity or unsanitized detail")
		}
	}
	for _, legacy := range []bool{false, true} {
		invoke(legacy, false, 403)
		invoke(legacy, true, 403, slug)
	}
	permit(slug, bound)
	for _, legacy := range []bool{false, true} {
		invoke(legacy, false, 200)
		invoke(legacy, true, 200, bound)
		invoke(legacy, false, 403, slug)
		invoke(legacy, true, 403, bound, slug)
	}
	identityRequest(t, h, "GET", testNativeAPI+"/environments/"+other+"/gateway/invoke/"+rule.ID, nil, member, 404, nil)
	permit(slug)
	invoke(false, true, 403)
	invoke(true, false, 403)
	permit(bound)
	identityRequest(t, h, "DELETE", testNativeAPI+"/me/tokens/"+pat.Item.ID, nil, member, 200, nil)
	invoke(false, true, 401)
	invoke(true, true, 401)
	invoke(false, false, 200)
	identityRequest(t, h, "DELETE", testSystemEnvironments+"/main/members/"+user.ID, nil, admin, 200, nil)
	invoke(false, false, 404)
	// The legacy route checks project membership before gateway dispatch.
	invoke(true, false, 403)
	if hits.Load() != 5 {
		t.Errorf("got %d upstream requests, want 5", hits.Load())
	}
}
