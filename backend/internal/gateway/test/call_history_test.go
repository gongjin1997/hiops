package gateway_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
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
	srv, err := app.New(t.Context(), db, app.Options{DSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Envs.Close()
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
	env, err := srv.Envs.Open(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	const fixture = `INSERT INTO gateway_calls(id,rule_id,method,request_path,status,outcome,ended_at,created_at,elapsed_ms)
 SELECT 'id-'||i,'orders','GET','/orders/'||i,200,'success','2026-12-01T10:00:00.000001Z','2026-12-01T10:00:00.000001Z',0
 FROM generate_series(1,4) i;
 INSERT INTO gateway_calls(id,rule_id,rule_name,caller_id,request_path,status,outcome,ended_at,created_at)
 VALUES ('z','orders','调用时名称','older_1%','https://example.invalid/orders/5?token=private#note',429,'fail','2026-12-01T10:00:00Z','2026-12-01T10:00:00Z')`
	if _, err = env.Exec(fixture); err != nil {
		t.Fatal(err)
	}
	type call struct {
		ID, Name, RequestPath string
		Status                int
		ElapsedMs             *int64
	}
	type page struct {
		Items        []call
		Total, Limit int
		Next         string
	}
	const path = "gateway/calls?ruleId=orders&limit=2"
	var first, second, last page
	get(path, 200, &first)
	if first.Total != 5 || first.Next == "" || len(first.Items) != 2 || first.Items[0].ID != "id-4" || first.Items[1].ID != "id-3" {
		t.Fatal("first", first)
	}
	if c := first.Items[0]; first.Limit != 2 || c.ElapsedMs == nil || *c.ElapsedMs != 0 || c.Status != 200 {
		t.Fatal("page size, zero elapsed or status", first)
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
	if detail != last.Items[0] || detail.Name != "调用时名称" || detail.RequestPath != "/orders/5" || detail.Status != 429 || detail.ElapsedMs != nil {
		t.Fatal("call snapshot, path or missing duration", detail)
	}
	for caller, want := range map[string]int{"OLDER_1%": 1, "older_2": 0, "_": 1, "%": 1, "_1x": 0, "older%": 0} {
		var search page
		get(path+"&caller="+url.QueryEscape(caller), 200, &search)
		if search.Total != want || len(search.Items) != want {
			t.Fatalf("literal caller search %q: %+v", caller, search)
		}
	}
	for group, want := range map[string]int{"2xx": 4, "4xx": 1, "5xx": 0} {
		var search page
		get(path+"&status="+group, 200, &search)
		if search.Total != want {
			t.Fatalf("status %s: %+v", group, search)
		}
	}
	// 还没结束的没有耗时，两个方向都排在最后。
	if _, err = env.Exec(`INSERT INTO gateway_calls(id,rule_id,status,elapsed_ms,ended_at,created_at) VALUES
 ('slow','timing',200,900,'2026-12-01T10:00:00Z','2026-12-01T10:00:00Z'),('quick','timing',200,5,'2026-12-01T10:00:00Z','2026-12-01T10:00:00Z'),
 ('same','timing',500,900,'2026-12-01T09:00:00Z','2026-12-01T09:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err = env.Exec(`INSERT INTO gateway_calls(id,rule_id,created_at) VALUES ('open','timing','2026-12-01T11:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for order, want := range map[string]string{"-duration": "slow same quick open", "duration": "quick same slow open", "createdAt": "same quick slow open", "-createdAt": "open slow quick same"} {
		base, next, got := "gateway/calls?ruleId=timing&limit=1&sort="+order, "", []string{}
		for {
			var p page
			get(base+next, 200, &p)
			if len(p.Items) != 1 || p.Total != 4 {
				t.Fatalf("sort %s: %+v", order, p)
			}
			got = append(got, p.Items[0].ID)
			if p.Next == "" {
				break
			}
			next = "&before=" + url.QueryEscape(p.Next)
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("sort %s: got %v want %s", order, got, want)
		}
	}
	var raw map[string]json.RawMessage
	get("gateway/calls?ruleId=timing&limit=1&sort=duration", 200, &raw)
	var next string
	if err := json.Unmarshal(raw["next"], &next); err != nil {
		t.Fatal(err)
	}
	clear(raw)
	get("gateway/calls?ruleId=timing&limit=1&sort=-duration&before="+url.QueryEscape(next), 400, &raw)
	clear(raw)
	get(path, 200, &raw)
	if raw["offset"] != nil {
		t.Fatal("unexpected offset")
	}

	for _, bad := range []string{after + "&status=200", "&offset=0", "&offset=2", "&max=25", after + "&offset=1", after + after, "&before=invalid"} {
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
		case "/v1/echo":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"method": r.Method, "query": r.URL.RawQuery, "body": string(body), "type": r.Header.Get("Content-Type")})
		case "/v1/redir":
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{
		DSN:           dsn,
		AdminPassword: rand.Text() + "-Aa2",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Envs.Close()
	session := rand.Text()
	csrf := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,csrf_token,user_id,expires_at) VALUES($1,$2,'initial-admin',now()+interval '1 hour')`,
		store.TokenDigest(session), csrf); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil)
	do := func(method, path string, body []byte, extra map[string]string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/"+path, bytes.NewReader(body))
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

	platformUpstreams, err := json.Marshal(map[string]any{"enabled": true, "config": map[string]any{
		"items": []map[string]any{{"alias": "fixture", "name": "样例上游", "baseUrl": upstream.URL, "timeoutMs": 5000, "enabled": true}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	do(http.MethodPut, "system/integrations/upstream_defaults", platformUpstreams, nil, http.StatusOK)

	const gw = "environments/main/gateway/"
	var created struct {
		ID string `json:"id"`
	}
	w := do(http.MethodPost, gw+"rules", []byte(`{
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

	// 登记得了的方法都要调得通：带正文的发 JSON，不带的把参数写在地址上。
	for method, want := range map[string]map[string]string{
		http.MethodPut:    {"method": "PUT", "query": "", "body": `{"name":"a"}`, "type": "application/json"},
		http.MethodPatch:  {"method": "PATCH", "query": "", "body": `{"name":"a"}`, "type": "application/json"},
		http.MethodDelete: {"method": "DELETE", "query": "name=a", "body": "", "type": ""},
		http.MethodHead:   nil,
	} {
		var rule struct {
			ID string `json:"id"`
		}
		created := do(http.MethodPost, gw+"rules", []byte(`{"name":"方法 `+method+`","service":"fixture","method":"`+method+`","path":"/v1/echo","strictQueryKeys":false,"isLimit":false,"enabled":true}`), nil, http.StatusOK)
		if err := json.Unmarshal(created.Body.Bytes(), &rule); err != nil {
			t.Fatal(err)
		}
		path, body := gw+"invoke/"+rule.ID, []byte(nil)
		if want["body"] != "" {
			body = []byte(want["body"])
			do(method, path, []byte("{"), nil, http.StatusUnprocessableEntity)
		} else {
			path += "?name=a"
		}
		res := do(method, path, body, nil, http.StatusOK)
		var got map[string]string
		if want == nil {
			if res.Header().Get(httpx.CanonicalCallIDHeader) == "" {
				t.Fatal("HEAD call was not recorded")
			}
		} else if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || !maps.Equal(got, want) {
			t.Fatalf("%s: got %v want %v (%v)", method, got, want, err)
		}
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
	}
	for _, tc := range cases {
		res := do(http.MethodGet, gw+"invoke/"+created.ID+"?token=query-secret", nil, map[string]string{"action": tc.action}, tc.wantStatus)
		callID := res.Header().Get(httpx.CanonicalCallIDHeader)
		if callID == "" || callID != res.Header().Get("X-Relay-Call") {
			t.Fatalf("%s missing call ID headers: canonical=%q relay=%q", tc.action, callID, res.Header().Get("X-Relay-Call"))
		}
		dw := do(http.MethodGet, gw+"calls/"+callID, nil, nil, http.StatusOK)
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
		if detail.Outcome != tc.wantOutcome || detail.ElapsedMs == nil {
			t.Fatalf("%s unexpected outcome or duration: %+v", tc.action, detail)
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
	mw := do(http.MethodGet, gw+"rules/"+created.ID+"/monitor?"+period, nil, nil, http.StatusOK)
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
		lw := do(http.MethodGet, gw+"calls?"+tc.query, nil, nil, http.StatusOK)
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

func TestCallHistoryValidationRevocationRedactionAndAuditPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	signer, err := audit.ParseAuditSigner(strings.Repeat("a", 64), false, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.SetActiveAuditSigner(nil) })
	srv, err := app.New(t.Context(), db, app.Options{DSN: dsn, AdminPassword: rand.Text() + "-Aa2", AuditSigner: signer})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Envs.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	testkit.AddEnvironment(t, db, "other")
	exec(`INSERT INTO iam_users(id,username,name,password_hash,is_admin,account_status,must_change_password) VALUES
  ('reader-a','reader-a','审计读甲','unused',false,'active',false),
  ('reader-b','reader-b','审计读乙','unused',false,'active',false)`)
	grant := func(env, user string, level perm.Level) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := iam.SetUserEnvLevelTx(t.Context(), tx, env, user, level); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	grant("main", "reader-a", perm.LevelRead)
	grant("other", "reader-a", perm.LevelRead)
	grant("main", "reader-b", perm.LevelRead)

	adminSess, adminCSRF := rand.Text(), rand.Text()
	sessA, sessB := rand.Text(), rand.Text()
	patA := token.PATTokenPrefix + rand.Text()
	exec(`INSERT INTO iam_sessions(token_hash,csrf_token,user_id,expires_at) VALUES
 ($1,$2,'initial-admin',now()+interval '1 hour'),
 ($3,'','reader-a',now()+interval '1 hour'),
 ($4,'','reader-b',now()+interval '1 hour')`,
		store.TokenDigest(adminSess), adminCSRF, store.TokenDigest(sessA), store.TokenDigest(sessB))
	exec(`INSERT INTO iam_tokens(id,name,owner_type,owner_id,token_prefix,token_hash,expires_at,created_by)
 VALUES ('pat-a','reader-a-pat','user','reader-a','hiops_pat_',$1,now()+interval '1 hour','initial-admin')`,
		store.TokenDigest(patA))

	mainDB, err := srv.Envs.Open(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	otherDB, err := srv.Envs.Open(t.Context(), "other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mainDB.Exec(`INSERT INTO gateway_rules(id,environment_id,rule_kind,name) VALUES ('orders','main','api','订单查询')`); err != nil {
		t.Fatal(err)
	}
	if _, err := otherDB.Exec(`INSERT INTO gateway_rules(id,environment_id,rule_kind,name) VALUES ('orders','other','api','他环境订单')`); err != nil {
		t.Fatal(err)
	}
	// Include the +08:00 day boundary, a call outside the window and sensitive paths.
	if _, err := mainDB.Exec(`INSERT INTO gateway_calls(id,rule_id,caller_id,method,request_path,status,outcome,ended_at,created_at,elapsed_ms) VALUES
 ('c-out','orders','u1','GET','/v1/old',200,'success','2025-01-31T15:59:59Z','2025-01-31T15:59:59Z',5),
 ('c-1','orders','u1','GET','https://user:secret@example.invalid/v1/orders/1?token=qsec#frag',200,'success','2025-01-31T16:00:00Z','2025-01-31T16:00:00Z',10),
 ('c-2','orders','u1','GET','/v1/tokens/hiops_pat_leak123',500,'fail','2025-01-31T16:00:01Z','2025-01-31T16:00:01Z',20),
 ('c-3','orders','u1','GET','/v1/tokens/hiops_pat_leak456',403,'denied','2025-01-31T16:00:01Z','2025-01-31T16:00:01Z',30),
 ('c-4','orders','u1','GET','/v1/auth/password=path-secret',200,'success','2025-01-31T16:00:02Z','2025-01-31T16:00:02Z',0)`); err != nil {
		t.Fatal(err)
	}

	h := srv.Handler(nil)
	req := func(method, fullPath, sess, csrfToken, bearer string, body []byte, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, fullPath, bytes.NewReader(body))
		if sess != "" {
			r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: sess})
		}
		if csrfToken != "" {
			r.AddCookie(&http.Cookie{Name: httpx.CSRFCookieName, Value: csrfToken})
			r.Header.Set("X-CSRF-Token", csrfToken)
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if len(body) > 0 {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, fullPath, w.Code, want, w.Body.String())
		}
		return w
	}

	type callRow struct {
		ID          string `json:"id"`
		RequestPath string `json:"requestPath"`
	}
	type callPage struct {
		Items []callRow `json:"items"`
		Total int       `json:"total"`
		Next  string    `json:"next"`
	}

	// 1. Insert between cursor pages under a site-timezone (+08:00) window -> zero duplicates/omissions, refresh shows new head.
	const envBase = "/api/v1/environments/main/gateway/"
	windowPlus8 := "ruleId=orders&limit=2&from=" + url.QueryEscape("2025-02-01T00:00:00+08:00") + "&to=" + url.QueryEscape("2025-02-01T23:59:59+08:00")
	windowUTC := "ruleId=orders&limit=2&from=" + url.QueryEscape("2025-01-31T16:00:00Z") + "&to=" + url.QueryEscape("2025-02-01T15:59:59Z")
	var p1, p2, pRefresh callPage
	w1 := req(http.MethodGet, envBase+"calls?"+windowPlus8, sessA, "", "", nil, http.StatusOK)
	if err := json.Unmarshal(w1.Body.Bytes(), &p1); err != nil || p1.Total != 4 || p1.Next == "" || len(p1.Items) != 2 || p1.Items[0].ID != "c-4" || p1.Items[1].ID != "c-3" {
		t.Fatalf("unexpected page 1: %+v err=%v", p1, err)
	}
	// Insert newer head inside the same window between page 1 and page 2.
	if _, err := mainDB.Exec(`INSERT INTO gateway_calls(id,rule_id,caller_id,method,request_path,status,outcome,ended_at,created_at)
 VALUES ('c-head','orders','u1','GET','/v1/new',200,'success','2025-01-31T16:00:05Z','2025-01-31T16:00:05Z')`); err != nil {
		t.Fatal(err)
	}
	// Resume with equivalent UTC timestamps and next cursor.
	w2 := req(http.MethodGet, envBase+"calls?"+windowUTC+"&before="+url.QueryEscape(p1.Next), sessA, "", "", nil, http.StatusOK)
	if err := json.Unmarshal(w2.Body.Bytes(), &p2); err != nil || p2.Total != 4 || p2.Next != "" || len(p2.Items) != 2 || p2.Items[0].ID != "c-2" || p2.Items[1].ID != "c-1" {
		t.Fatalf("unexpected page 2: %+v err=%v", p2, err)
	}
	seenIDs := []string{p1.Items[0].ID, p1.Items[1].ID, p2.Items[0].ID, p2.Items[1].ID}
	if !slices.Equal(seenIDs, []string{"c-4", "c-3", "c-2", "c-1"}) {
		t.Fatalf("cursor walk mismatch: %v", seenIDs)
	}
	wr := req(http.MethodGet, envBase+"calls?"+windowPlus8, sessA, "", "", nil, http.StatusOK)
	if err := json.Unmarshal(wr.Body.Bytes(), &pRefresh); err != nil || pRefresh.Total != 5 || len(pRefresh.Items) == 0 || pRefresh.Items[0].ID != "c-head" {
		t.Fatalf("refresh should show new head: %+v err=%v", pRefresh, err)
	}

	// 2. Strict query parameter & cursor binding validation (no silent ignore or bypass) + NUL byte path defense.
	validBefore := "&before=" + url.QueryEscape(p1.Next)
	for _, badQuery := range []string{
		windowPlus8 + validBefore + "&offset=0",
		windowPlus8 + validBefore + "&offset=1",
		windowPlus8 + validBefore + "&offset=abc",
		windowPlus8 + "&before=",
		windowPlus8 + "&before=%ZZ",
		windowPlus8 + validBefore + "&from=not-a-time",
		windowPlus8 + validBefore + "&status=abc",
		windowPlus8 + validBefore + "&caller=u1",
		"from=not-a-time",
		"to=not-a-time",
		"from=2025-02-02T00:00:00Z&to=2025-02-01T00:00:00Z",
		"from=2025-02-01T00:00:00Z&from=2025-02-02T00:00:00Z",
		"status=abc",
		"status=99",
		"status=600",
		"status=6xx",
		"sort=status",
		"sort=--duration",
		"limit=0",
		"limit=abc",
		"offset=-1",
		"offset=abc",
		"caller=a%00b",
		"ruleId=a&ruleId=b",
	} {
		req(http.MethodGet, envBase+"calls?"+badQuery, sessA, "", "", nil, http.StatusBadRequest)
	}
	for _, nulPath := range []string{envBase + "calls/bad%00id", envBase + "rules/bad%00id", envBase + "rules/bad%00id/monitor"} {
		req(http.MethodGet, nulPath, sessA, "", "", nil, http.StatusNotFound)
	}

	// 3. Redaction parity between list and detail by ID.
	wantSanitized := map[string]callRow{
		"c-1": {ID: "c-1", RequestPath: "/v1/orders/1"},
		"c-2": {ID: "c-2"},
		"c-3": {ID: "c-3"},
		"c-4": {ID: "c-4"},
	}
	listBody := w1.Body.String() + w2.Body.String()
	for _, secret := range []string{"user:secret", "qsec", "hiops_pat_leak123", "hiops_pat_leak456", "path-secret", "responseInfo", "limitUnit", "configuredLimit", "observedLimit"} {
		if strings.Contains(listBody, secret) {
			t.Fatalf("calls list leaked %q", secret)
		}
	}
	for id, want := range wantSanitized {
		wd := req(http.MethodGet, envBase+"calls/"+id, sessA, "", "", nil, http.StatusOK)
		var got callRow
		if err := json.Unmarshal(wd.Body.Bytes(), &got); err != nil || got != want {
			t.Fatalf("call %s got %+v want %+v err=%v", id, got, want, err)
		}
		for _, secret := range []string{"user:secret", "qsec", "hiops_pat_leak123", "hiops_pat_leak456", "path-secret", "responseInfo", "limitUnit", "configuredLimit", "observedLimit"} {
			if strings.Contains(wd.Body.String(), secret) {
				t.Fatalf("call %s detail leaked %q", id, secret)
			}
		}
	}

	// 4. Revocation & isolation matrix: cross-user/env/credential cursor replay, PAT revoke, membership revoke, account disable, session revoke.
	req(http.MethodGet, envBase+"calls?"+windowPlus8+validBefore, sessB, "", "", nil, http.StatusBadRequest)
	req(http.MethodGet, "/api/v1/environments/other/gateway/calls?"+windowPlus8+validBefore, sessA, "", "", nil, http.StatusBadRequest)
	req(http.MethodGet, "/api/v1/environments/other/gateway/calls/c-1", sessA, "", "", nil, http.StatusNotFound)
	// Cookie cursor cannot be replayed via PAT, while PAT's own cursor works until PAT is revoked.
	req(http.MethodGet, envBase+"calls?"+windowPlus8+validBefore, "", "", patA, nil, http.StatusBadRequest)
	var patPage callPage
	wp := req(http.MethodGet, envBase+"calls?"+windowPlus8, "", "", patA, nil, http.StatusOK)
	if err := json.Unmarshal(wp.Body.Bytes(), &patPage); err != nil || patPage.Next == "" {
		t.Fatalf("PAT first page failed: %+v err=%v", patPage, err)
	}
	patBefore := "&before=" + url.QueryEscape(patPage.Next)
	req(http.MethodGet, envBase+"calls?"+windowPlus8+patBefore, "", "", patA, nil, http.StatusOK)
	exec(`UPDATE iam_tokens SET revoked_at=now() WHERE id='pat-a'`)
	for _, u := range []string{envBase + "calls?" + windowPlus8, envBase + "calls?" + windowPlus8 + patBefore, envBase + "calls/c-1", envBase + "rules/orders/monitor"} {
		req(http.MethodGet, u, "", "", patA, nil, http.StatusUnauthorized)
	}
	// Revoke environment membership -> 404 across list, cursor resume, detail, and monitor.
	grant("main", "reader-a", perm.LevelNone)
	for _, u := range []string{envBase + "calls?" + windowPlus8, envBase + "calls?" + windowPlus8 + validBefore, envBase + "calls/c-1", envBase + "rules/orders/monitor"} {
		req(http.MethodGet, u, sessA, "", "", nil, http.StatusNotFound)
	}
	// Restore membership then disable account -> 401 across all 4 endpoints.
	grant("main", "reader-a", perm.LevelRead)
	exec(`UPDATE iam_users SET account_status='disabled' WHERE id='reader-a'`)
	for _, u := range []string{envBase + "calls?" + windowPlus8, envBase + "calls?" + windowPlus8 + validBefore, envBase + "calls/c-1", envBase + "rules/orders/monitor"} {
		req(http.MethodGet, u, sessA, "", "", nil, http.StatusUnauthorized)
	}
	// Re-enable account then revoke session -> 401 across all 4 endpoints.
	exec(`UPDATE iam_users SET account_status='active' WHERE id='reader-a'`)
	req(http.MethodGet, envBase+"calls/c-1", sessA, "", "", nil, http.StatusOK)
	exec(`DELETE FROM iam_sessions WHERE token_hash=$1`, store.TokenDigest(sessA))
	for _, u := range []string{envBase + "calls?" + windowPlus8, envBase + "calls?" + windowPlus8 + validBefore, envBase + "calls/c-1", envBase + "rules/orders/monitor"} {
		req(http.MethodGet, u, sessA, "", "", nil, http.StatusUnauthorized)
	}

	// 5. Gateway mutation audit completeness & HMAC verification via GET /audit-logs.
	// Allow registering a synthetic HTTPS upstream without strict outbound failure by turning off outboundStrict first.
	req(http.MethodPut, "/api/v1/system/settings/security", adminSess, adminCSRF, "", []byte(`{"outboundStrict":false,"outboundAllowlist":[],"auditRetentionDays":180}`), http.StatusOK)
	var upResp struct {
		ID string `json:"id"`
	}
	wu := req(http.MethodPost, envBase+"upstreams", adminSess, adminCSRF, "", []byte(`{"alias":"audit-svc","name":"审计上游","baseUrl":"https://audit.example.invalid","timeoutMs":5000,"enabled":true}`), http.StatusCreated)
	_ = json.Unmarshal(wu.Body.Bytes(), &upResp)
	req(http.MethodPut, envBase+"upstreams/"+upResp.ID, adminSess, adminCSRF, "", []byte(`{"name":"审计上游已改","timeoutMs":6000}`), http.StatusOK)
	var rtResp struct {
		ID string `json:"id"`
	}
	wrt := req(http.MethodPost, envBase+"routers", adminSess, adminCSRF, "", []byte(`{"name":"审计路由","urlType":"https","domainName":"audit.example.invalid","isDefault":false}`), http.StatusCreated)
	_ = json.Unmarshal(wrt.Body.Bytes(), &rtResp)
	req(http.MethodPut, envBase+"routers/"+rtResp.ID, adminSess, adminCSRF, "", []byte(`{"name":"审计路由改","urlType":"https","domainName":"audit.example.invalid","isDefault":false}`), http.StatusOK)
	var rlResp struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	wrl := req(http.MethodPost, envBase+"rules", adminSess, adminCSRF, "", []byte(`{"name":"审计接口","service":"audit-svc","routerId":"`+rtResp.ID+`","method":"GET","path":"/v1/audit","perMinute":60,"enabled":true}`), http.StatusOK)
	_ = json.Unmarshal(wrl.Body.Bytes(), &rlResp)
	req(http.MethodPut, envBase+"rules/"+rlResp.ID+"/auth", adminSess, adminCSRF, "", []byte(`{"revision":1,"needAuthorize":true,"authAppIds":["app-a"]}`), http.StatusOK)
	req(http.MethodPost, envBase+"rules/batch", adminSess, adminCSRF, "", []byte(`{"action":"grant","items":[{"id":"`+rlResp.ID+`","revision":2}],"needAuthorize":true,"authAppIds":["app-b"]}`), http.StatusOK)
	req(http.MethodPost, envBase+"rules/batch", adminSess, adminCSRF, "", []byte(`{"action":"delete","items":[{"id":"`+rlResp.ID+`","revision":3}]}`), http.StatusOK)
	req(http.MethodDelete, envBase+"routers/"+rtResp.ID, adminSess, adminCSRF, "", nil, http.StatusOK)
	req(http.MethodDelete, envBase+"upstreams/"+upResp.ID, adminSess, adminCSRF, "", nil, http.StatusOK)

	wa := req(http.MethodGet, "/api/v1/environments/main/audit-logs?limit=50", adminSess, "", "", nil, http.StatusOK)
	var auditResp struct {
		Items []struct {
			Action             string `json:"action"`
			Signature          string `json:"signature"`
			Verified           bool   `json:"verified"`
			VerificationStatus string `json:"verificationStatus"`
		} `json:"items"`
	}
	if err := json.Unmarshal(wa.Body.Bytes(), &auditResp); err != nil {
		t.Fatal(err)
	}
	seenActions := map[string]bool{}
	for _, it := range auditResp.Items {
		if strings.HasPrefix(it.Action, "gateway.") {
			if !it.Verified || it.VerificationStatus != audit.VerifyStatusVerified || it.Signature == "" {
				t.Fatalf("gateway audit event %s failed HMAC verify: verified=%v status=%q sig=%q", it.Action, it.Verified, it.VerificationStatus, it.Signature)
			}
			seenActions[it.Action] = true
		}
	}
	for _, wantAction := range []string{
		"gateway.upstream.create", "gateway.upstream.update", "gateway.upstream.delete",
		"gateway.router.create", "gateway.router.update", "gateway.router.delete",
		"gateway.rule", "gateway.rule.auth", "gateway.rule.batch.grant", "gateway.rule.batch.delete",
	} {
		if !seenActions[wantAction] {
			t.Fatalf("missing gateway audit action %s; got %v", wantAction, seenActions)
		}
	}
}
