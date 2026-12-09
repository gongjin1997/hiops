package app

import (
	"context"
	"encoding/json"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGatewayRulesAndQuota(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Relay-Call") == "" {
			t.Error("incorrect forwarded headers")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/never", 302)
			return
		}
		if r.URL.Path != "/health" || r.URL.Query().Get("region") != "east" {
			t.Error("unexpected destination")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"ok"}`)
	}))
	defer upstream.Close()
	db := freshIntegrationDB(t, dsn)
	origins, _ := json.Marshal(map[string]string{"fixture": upstream.URL})
	s, e := New(context.Background(), db, Options{AdminPassword: "gateway-admin-password", Upstreams: string(origins)})
	if e != nil {
		t.Fatal(e)
	}
	api := httptest.NewServer(s.Handler(nil))
	defer api.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	issue := func(method, p, b string, want int) map[string]any {
		t.Helper()
		r, _ := http.NewRequest(method, api.URL+httpx.LegacyPrefix+"/api/v1"+p, strings.NewReader(b))
		attachTestCSRF(c, r)
		res, e := c.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		var v map[string]any
		json.NewDecoder(res.Body).Decode(&v)
		if res.StatusCode != want {
			t.Fatalf("%s %s status=%d want=%d body=%v", method, p, res.StatusCode, want, v)
		}
		return v
	}
	issue("POST", "/login", `{"username":"admin","password":"gateway-admin-password"}`, 200)
	base := "/environments/main/gateway"
	body := `{"name":"check","service":"fixture","method":"GET","path":"/health","queryKeys":["region"],"perMinute":1,"enabled":true,"default":true}`
	id := issue("POST", base+"/rules", body, 200)["id"].(string)
	issue("POST", base+"/rules", strings.Replace(body, "/health", "/../secrets", 1), 422)
	issue("GET", base+"/invoke/default?unknown=3", "", 422)
	issue("GET", base+"/invoke/default?region=east", "", 200)
	issue("GET", base+"/invoke/"+id+"?region=east", "", 429)
	if hits.Load() != 1 {
		t.Fatal("rate limited request reached upstream")
	}
	issue("POST", base+"/rules", strings.Replace(strings.Replace(body, "check", "redirect", 1), "/health", "/redirect", 1), 200)
	issue("GET", base+"/invoke/default", "", 502)
	if hits.Load() != 2 {
		t.Fatal("redirect was followed")
	}
	var count int
	e = db.QueryRow("SELECT count(*) FROM gateway_calls WHERE ended_at IS NOT NULL AND caller_id='initial-admin'").Scan(&count)
	if e != nil || count != 2 {
		t.Fatalf("calls=%d %v", count, e)
	}
	var details, samples, rules int
	e = db.QueryRow("SELECT (SELECT count(*) FROM gateway_calls WHERE has_preview),(SELECT count(*) FROM gateway_calls WHERE has_monitor),(SELECT count(*) FROM gateway_rules WHERE rule_kind='api')").Scan(&details, &samples, &rules)
	if e != nil || details != 2 || samples != 2 || rules != 2 {
		t.Fatalf("unified gateway records details=%d samples=%d rules=%d err=%v", details, samples, rules, e)
	}
	var successDay string
	e = db.QueryRow("SELECT monitor_day FROM gateway_calls WHERE has_monitor AND rule_id=$1 AND outcome='success'", id).Scan(&successDay)
	if e != nil || len(successDay) != 8 {
		t.Fatalf("missing day for real upstream dispatch: %q %v", successDay, e)
	}
}
