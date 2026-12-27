package gateway_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestNativeRuleBatchPostgres(t *testing.T) {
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
	env, err := srv.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = env.Exec(`INSERT INTO gateway_rules(id,environment_id,name,need_authorize,auth_app_ids)
 SELECT 'rule-'||n,'main','rule-'||n,true,'[{"appid":"keep","createdTime":"before"}]'::jsonb FROM generate_series(1,3)n`); err != nil {
		t.Fatal(err)
	}
	session := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'initial-admin',now()+interval '1 hour')`, store.TokenDigest(session)); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil)
	call := func(data string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/v1/environments/main/gateway/rules/batch", bytes.NewBufferString(data))
		r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("batch status %d want %d", w.Code, want)
		}
	}
	const add = `{"items":[{"id":"rule-1","revision":1},{"id":"rule-2","revision":1}],"action":"grant","authAppIds":["new","new"],"needAuthorize":true}`
	call(add, 200)
	call(add, 409)
	call(`{"items":[{"id":"rule-1","revision":2},{"id":"rule-2","revision":1}],"action":"delete"}`, 409)
	var n int
	if err = env.QueryRow(`SELECT count(*) FROM gateway_rules WHERE revision=2 AND jsonb_array_length(auth_app_ids)=2 AND auth_app_ids->0->>'createdTime'='before' AND auth_app_ids->1->>'appid'='new'`).Scan(&n); err != nil || n != 2 {
		t.Fatal("partial update", err)
	}
	call(`{"items":[{"id":"rule-2","revision":2},{"id":"rule-1","revision":2}],"action":"delete"}`, 200)
	if err = env.QueryRow("SELECT count(*) FROM gateway_rules WHERE id='rule-3' AND revision=1").Scan(&n); err != nil || n != 1 {
		t.Fatal("unselected rule", err)
	}
	if err = db.QueryRow("SELECT count(*) FROM audit_env_events WHERE environment_id='main' AND action LIKE 'gateway.rule.batch.%'").Scan(&n); err != nil || n != 4 {
		t.Fatal("audit", err)
	}
}
