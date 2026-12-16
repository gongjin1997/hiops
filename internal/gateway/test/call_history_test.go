package gateway_test

import (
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
	"testing"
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
