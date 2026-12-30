package gateway_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestNativeRuleTagsPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	s, err := app.New(t.Context(), db, app.Options{AdminPassword: rand.Text() + "-Aa2", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Envs.Close()
	env, err := s.Envs.Open(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	session := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'initial-admin',now()+interval '1 hour')`, store.TokenDigest(session)); err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	type obj = map[string]any
	call := func(method, path string, body obj, status int) obj {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "/api/v1/environments/main/"+path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
		r.Header.Set("Idempotency-Key", store.UID())
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out obj
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %s got %d want %d", method, path, w.Code, status)
		}
		return out
	}

	if _, err = env.Exec(`INSERT INTO gateway_rules(id,rule_kind,name,url_type,domain_name) VALUES('route','router','route','https','demo.invalid');
 INSERT INTO gateway_rules(id,rule_kind,name,description,query_keys) VALUES ('untagged','api','untagged','blue 10%_done','{blue}')`); err != nil {
		t.Fatal(err)
	}
	const rules = "gateway/rules"
	body := obj{"method": "GET", "path": "/sample", "isLimit": false, "name": "示例", "routerId": "route", "enabled": true, "tags": []string{" blue ", "blue", "100%_+"}}
	result := call("POST", rules, body, 200)
	id := result["id"].(string)
	uri := rules + "/" + id
	read := func(rev int, tags []any) {
		t.Helper()
		rule := call("GET", uri, nil, 200)["rule"].(obj)
		if !reflect.DeepEqual(rule["tags"], tags) || rule["revision"] != float64(rev) {
			t.Fatal("rule", rule["tags"], rule["revision"])
		}
	}
	want := []any{"blue", "100%_+"}
	read(1, want)
	for filter, wantTotal := range map[string]float64{"q=%25": 1, "q=_": 1, "q=10%25_DONE": 1, "enabled=false&tag=blue": 0, "needAuthorize=true&tag=blue": 0, "enabled=true&method=get&tag=blue": 1} {
		if got := call("GET", rules+"?"+filter, nil, 200)["total"]; got != wantTotal {
			t.Errorf("filter %s returned %v rules, want %v", filter, got, wantTotal)
		}
	}
	for _, filter := range []string{"enabled=maybe", "needAuthorize=", "q=%ZZ", "method=GET&method=POST", "tag=blue&tag=x", "service=x%00", "unknown=x"} {
		call("GET", rules+"?"+filter, nil, 400)
	}
	for k, n := range map[string]int{"blue": 1, "Blue": 0, "blu": 0, "100%_+": 1} {
		if got := call("GET", rules+"?tag="+url.QueryEscape(k), nil, 200)["total"]; got != float64(n) {
			t.Fatal("tag", k, got)
		}
	}
	delete(body, "tags")
	body["revision"] = 1
	call("PUT", uri, body, 200)
	read(2, want)
	body["tags"] = []string{}
	call("PUT", uri, body, 409)
	read(2, want)
	call("POST", rules+"/batch", obj{"action": "grant", "authAppIds": []string{"test-app"}, "needAuthorize": true, "items": []obj{{"id": id, "revision": 2}}}, 200)
	read(3, want)
	body["revision"] = 3
	body["needAuthorize"] = true
	// Editing tags must not require sending back the application grant list.
	for _, v := range []any{nil, []any{false}, []string{" "}, []string{"a\x00b"}} {
		body["tags"] = v
		call("PUT", uri, body, 422)
	}
	read(3, want)
	body["tags"] = []string{}
	call("PUT", uri, body, 200)
	read(4, []any{})
	if got := call("GET", rules+"?tag=blue", nil, 200)["total"]; got != float64(0) {
		t.Fatal("tag removal")
	}
	var retained bool
	if err = env.QueryRow("SELECT auth_app_ids=ARRAY['test-app'] AND fixed_path='/sample' FROM gateway_rules WHERE id=$1", id).Scan(&retained); err != nil || !retained {
		t.Fatal("unrelated state")
	}

	call("PUT", uri+"/auth", obj{"revision": 4, "needAuthorize": true, "authAppIds": []string{"test-app", "second", " second "}}, 200)
	call("PUT", uri+"/auth", obj{"revision": 4, "needAuthorize": false, "authAppIds": []string{}}, 409)
	call("PUT", uri+"/auth", obj{"revision": 5, "needAuthorize": true}, 422)
	call("PUT", uri+"/auth", obj{"needAuthorize": false, "authAppIds": []string{}}, 422)
	read(5, []any{})
	var metadata bool
	if err = env.QueryRow("SELECT created_at<=updated_at AND created_by<>'' AND updated_by<>'' AND auth_app_ids=ARRAY['test-app','second'] AND revision=5 AND need_authorize FROM gateway_rules WHERE id=$1", id).Scan(&metadata); err != nil || !metadata {
		t.Fatalf("rule update metadata: %t %v", metadata, err)
	}
	call("PUT", rules+"/missing/auth", obj{"revision": 1, "needAuthorize": true, "authAppIds": []string{"test-app"}}, 404)

}
