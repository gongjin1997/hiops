package gateway_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCallHistoryPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	session := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'initial-admin',now()+interval '1 hour')`, store.TokenDigest(session)); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil)
	get := func(path string, status int, v any) {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/environments/main/"+path, nil)
		r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), v) != nil {
			t.Fatalf("GET %s status %d want %d", path, w.Code, status)
		}
	}
	env, err := srv.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	const fixture = `INSERT INTO gateway_calls(id,rule_id,method,request_path,status,outcome,response_info,created_at,elapsed_ms)
 SELECT 'id-'||i,'orders','GET','/orders/'||i,200,'success','HTTP 200','2026-12-01T10:00:00.000001Z',0
 FROM generate_series(1,4) i;
 INSERT INTO gateway_calls(id,rule_id,caller_id,request_path,status,outcome,response_info,created_at)
 VALUES ('z','orders','older','https://example.invalid/orders/5?token=private#note',429,'fail','{"password":"private"}','2026-12-01T10:00:00Z')`
	if _, err = env.Exec(fixture); err != nil {
		t.Fatal(err)
	}
	type call struct {
		ID, RequestPath, ResponseInfo string
		ElapsedMs                     *int64
	}
	type page struct {
		Items         []call
		Total, Offset int
		Next          string
	}
	const path = "gateway/calls?ruleId=orders&limit=2"
	var first, second, last, legacy page
	get(path, 200, &first)
	if first.Total != 5 || first.Next == "" || len(first.Items) != 2 || first.Items[0].ID != "id-4" || first.Items[1].ID != "id-3" {
		t.Fatal("first", first)
	}
	if c := first.Items[0]; c.ElapsedMs == nil || *c.ElapsedMs != 0 || c.ResponseInfo != "HTTP 200" {
		t.Fatal("zero elapsed or summary", c)
	}
	if _, err = env.Exec(`INSERT INTO gateway_calls(id,rule_id,created_at) VALUES ('next','orders','2026-12-01T10:00:00.000001Z'),('new','orders','2026-12-01T10:00:00.000002Z')`); err != nil {
		t.Fatal(err)
	}
	after := "&before=" + url.QueryEscape(first.Next)
	get(path+after, 200, &second)
	if second.Total != 5 || len(second.Items) != 2 || second.Items[0].ID != "id-2" || second.Items[1].ID != "id-1" || second.Next == "" {
		t.Fatal("second", second)
	}
	get(path+"&before="+url.QueryEscape(second.Next), 200, &last)
	if last.Total != 5 || last.Next != "" || len(last.Items) != 1 || last.Items[0].ID != "z" {
		t.Fatal("last", last)
	}
	var detail call
	get("gateway/calls/z", 200, &detail)
	if detail != last.Items[0] || detail.RequestPath != "/orders/5" || detail.ResponseInfo != "******" || detail.ElapsedMs != nil {
		t.Fatal("historical call summary or missing duration")
	}
	get(path+"&offset=2", 200, &legacy)
	if legacy.Total != 7 || legacy.Offset != 2 || len(legacy.Items) != 2 || legacy.Items[0].ID != "id-4" {
		t.Fatal("legacy offset", legacy)
	}
	for _, bad := range []string{after + "&status=200", after + "&offset=1", after + after, "&before=invalid"} {
		var problem map[string]any
		get(path+bad, 400, &problem)
	}
}

func TestGatewayInvokeOutcomeMatchesMonitorPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/ok":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"secret":"top-secret-body"}`))
		case "/v1/empty":
			w.WriteHeader(http.StatusNoContent)
		case "/v1/reject":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":"invalid","password":"body-secret"}`))
		case "/v1/boom":
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal-body-secret"))
		case "/v1/redir":
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	origins, err := json.Marshal(map[string]string{"fixture": upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{
		EnvironmentDSN: dsn,
		AdminPassword:  rand.Text() + "-Aa2",
		Upstreams:      string(origins),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	session := rand.Text()
	csrf := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,csrf_token,user_id,expires_at) VALUES($1,$2,'initial-admin',now()+interval '1 hour')`,
		store.TokenDigest(session), csrf); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil)
	do := func(method, path string, body []byte, extra map[string]string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/environments/main/"+path, bytes.NewReader(body))
		r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
		r.AddCookie(&http.Cookie{Name: httpx.CSRFCookieName, Value: csrf})
		if method != http.MethodGet {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-CSRF-Token", csrf)
		}
		for k, v := range extra {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}

	var created struct {
		ID string `json:"id"`
	}
	w := do(http.MethodPost, "gateway/rules", []byte(`{
		"name":"试调结果口径核对",
		"service":"fixture",
		"method":"GET",
		"path":"/v1/{action}",
		"strictQueryKeys":false,
		"isLimit":false,
		"enabled":true
	}`), nil, http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("create rule: %v body=%s", err, w.Body.String())
	}

	windowStart := time.Now().UTC().Add(-time.Second)
	cases := []struct {
		action      string
		wantStatus  int
		wantUp      int
		wantOutcome string
	}{
		{"ok", http.StatusOK, http.StatusOK, "success"},
		{"empty", http.StatusNoContent, http.StatusNoContent, "success"},
		{"reject", http.StatusUnprocessableEntity, http.StatusUnprocessableEntity, "fail"},
		{"boom", http.StatusInternalServerError, http.StatusInternalServerError, "fail"},
		{"redir", http.StatusBadGateway, http.StatusFound, "fail"},
	}
	type callDetail struct {
		ID             string `json:"id"`
		RuleID         string `json:"ruleId"`
		RequestPath    string `json:"requestPath"`
		Status         *int   `json:"status"`
		UpstreamStatus *int   `json:"upstreamStatus"`
		ElapsedMs      *int64 `json:"elapsedMs"`
		Outcome        string `json:"outcome"`
		ResponseInfo   string `json:"responseInfo"`
	}
	for _, tc := range cases {
		res := do(http.MethodGet, "gateway/invoke/"+created.ID+"?token=query-secret", nil, map[string]string{"action": tc.action}, tc.wantStatus)
		callID := res.Header().Get(httpx.CanonicalCallIDHeader)
		if callID == "" || callID != res.Header().Get("X-Relay-Call") {
			t.Fatalf("%s missing call ID headers: canonical=%q relay=%q", tc.action, callID, res.Header().Get("X-Relay-Call"))
		}
		dw := do(http.MethodGet, "gateway/calls/"+callID, nil, nil, http.StatusOK)
		var detail callDetail
		if err := json.Unmarshal(dw.Body.Bytes(), &detail); err != nil {
			t.Fatalf("%s decode call detail: %v", tc.action, err)
		}
		if detail.ID != callID || detail.RuleID != created.ID || detail.RequestPath != "/v1/"+tc.action {
			t.Fatalf("%s unexpected call identity/path: %+v", tc.action, detail)
		}
		if detail.Status == nil || *detail.Status != tc.wantStatus || detail.UpstreamStatus == nil || *detail.UpstreamStatus != tc.wantUp {
			t.Fatalf("%s unexpected status: %+v", tc.action, detail)
		}
		if detail.Outcome != tc.wantOutcome || detail.ElapsedMs == nil || detail.ResponseInfo != "HTTP "+strconv.Itoa(tc.wantStatus) {
			t.Fatalf("%s unexpected outcome/summary: %+v", tc.action, detail)
		}
		for _, leaked := range []string{"query-secret", "top-secret-body", "body-secret", "internal-body-secret"} {
			if strings.Contains(dw.Body.String(), leaked) {
				t.Fatalf("%s call detail leaked %q: %s", tc.action, leaked, dw.Body.String())
			}
		}
	}
	windowEnd := time.Now().UTC().Add(time.Second)
	period := "from=" + url.QueryEscape(windowStart.Format(time.RFC3339Nano)) + "&to=" + url.QueryEscape(windowEnd.Format(time.RFC3339Nano))

	var mon struct {
		CallCount    int      `json:"callCount"`
		SuccessCount int      `json:"successCount"`
		FailureCount int      `json:"failureCount"`
		ElapsedCount int      `json:"elapsedCount"`
		AvgElapsedMs *float64 `json:"avgElapsedMs"`
	}
	mw := do(http.MethodGet, "gateway/rules/"+created.ID+"/monitor?"+period, nil, nil, http.StatusOK)
	if err := json.Unmarshal(mw.Body.Bytes(), &mon); err != nil {
		t.Fatal(err)
	}
	if mon.CallCount != 5 || mon.SuccessCount != 2 || mon.FailureCount != 3 || mon.ElapsedCount != 5 || mon.AvgElapsedMs == nil {
		t.Fatalf("monitor mismatch: %+v", mon)
	}

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"ruleId=" + created.ID + "&" + period, 5},
		{"ruleId=" + created.ID + "&outcome=success&" + period, 2},
		{"ruleId=" + created.ID + "&outcome=fail&" + period, 3},
	} {
		lw := do(http.MethodGet, "gateway/calls?"+tc.query, nil, nil, http.StatusOK)
		var listed struct {
			Total int          `json:"total"`
			Items []callDetail `json:"items"`
		}
		if err := json.Unmarshal(lw.Body.Bytes(), &listed); err != nil {
			t.Fatal(err)
		}
		if listed.Total != tc.want || len(listed.Items) != tc.want {
			t.Fatalf("calls %s got total=%d len=%d want %d", tc.query, listed.Total, len(listed.Items), tc.want)
		}
	}
}
