package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"
	"hiops/internal/httpx"
)

func TestSampleProjectRequiresLocalAccount(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	db := freshIntegrationDB(t, dsn)
	const password = "hiops-fixture-admin-password"
	s, err := New(context.Background(), db, Options{AdminPassword: password})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(http.NotFoundHandler())
	var bootstrap map[string]any
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/bootstrap", nil, nil, 200, &bootstrap)
	if len(bootstrap) != 1 || bootstrap["user"] != nil {
		t.Fatalf("unexpected anonymous bootstrap: %v", bootstrap)
	}
	for _, retired := range []struct {
		method, path string
	}{
		{"POST", httpx.LegacyPrefix + "/api/v1/demo"},
		{"GET", httpx.LegacyPrefix + "/api/v1/sso/start"},
		{"GET", httpx.LegacyPrefix + "/api/v1/sso/callback"},
	} {
		res := identityRequest(t, h, retired.method, retired.path, nil, nil, 404, nil)
		if len(res.Result().Cookies()) != 0 {
			t.Fatalf("retired endpoint issued a cookie: %s", retired.path)
		}
	}
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/environments/main/nodes", nil, nil, 401, nil)
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/api/v1/login", map[string]string{"username": "demo", "password": password}, nil, 401, nil)
	login := identityRequest(t, h, "POST", httpx.LegacyPrefix+"/api/v1/login", map[string]string{"username": "admin", "password": password}, nil, 200, nil)
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/environments/main/nodes", nil, login.Result().Cookies()[0], 200, nil)
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/environments/demo/nodes", nil, login.Result().Cookies()[0], 404, nil)
	var actorCount, demoCount, nodeCount int
	err = db.QueryRow("SELECT (SELECT count(*) FROM users WHERE id='demo-user'), (SELECT count(*) FROM projects WHERE id='demo' OR name='演示环境'), (SELECT count(*) FROM nodes WHERE id='demo-local')").
		Scan(&actorCount, &demoCount, &nodeCount)
	if err != nil || actorCount != 0 || demoCount != 0 || nodeCount != 0 {
		t.Fatalf("unexpected demo artifacts users=%d projects=%d nodes=%d: %v", actorCount, demoCount, nodeCount, err)
	}
}

func identityRequest(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, status int, result any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "https:/"+httpx.LegacyPrefix+".invalid"+path, bytes.NewReader(raw))
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s got HTTP %d, want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	if result != nil {
		if err = json.Unmarshal(w.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func TestLegacyIdentityMigration(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	const adminPass = "long-legacy-admin-password"
	if _, err := New(ctx, db, Options{AdminPassword: adminPass}); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(adminPass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	exec("UPDATE users SET password_hash=$1 WHERE id='initial-admin'", string(hash))
	exec(`
		DELETE FROM relay_schema_versions WHERE version=33;
		INSERT INTO users(id,username,name,password_hash,account_status) VALUES
		  ('demo-user','demo','历史样例账号','disabled','active'),
		  ('external-actor','sso-old-account','历史操作员','external-only','active'),
		  ('external-disabled','sso-disabled-account','历史停用账号','external-only','disabled'),
		  ('local-pending','local-pending','待激活账号','pending-activation','pending');
		INSERT INTO memberships VALUES ('main','demo-user','operator'),('main','external-actor','operator');
		INSERT INTO external_identities VALUES ('https://retired.invalid','old-subject','external-actor');
		INSERT INTO oidc_pending VALUES ('state','nonce','verifier','browser', now() + interval '1 hour');
		INSERT INTO legacy_portal_identity_key(private_key) VALUES ('retired-key');
		INSERT INTO account_credentials VALUES ('local-pending','old-code','activate', now() + interval '1 hour');
		INSERT INTO account_events(actor,subject,action) VALUES('initial-admin','external-actor','account.import');
		INSERT INTO audit_events(project_id,actor,action,target) VALUES ('main','demo-user','fixture.old','历史样例');`)
	for _, session := range []struct{ token, actor string }{{"old-admin-token", "initial-admin"}, {"old-external-token", "external-actor"}, {"old-demo-token", "demo-user"}} {
		exec("INSERT INTO sessions(token_hash,user_id,expires_at) VALUES($1,$2,now() + interval '1 hour')", tokenDigest(session.token), session.actor)
	}
	s, err := New(ctx, db, Options{SecureCookie: true})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(http.NotFoundHandler())
	for _, token := range []string{"old-admin-token", "old-external-token", "old-demo-token"} {
		identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/session", nil, &http.Cookie{Name: sessionCookieName, Value: token}, 401, nil)
	}
	for _, table := range []string{"sessions", "oidc_pending", "legacy_portal_identity_key", "account_credentials"} {
		var count int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("retired records in %s: %d, %v", table, count, err)
		}
	}
	var preserved bool
	err = db.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM audit_events WHERE actor='demo-user' AND action='fixture.old')
		AND EXISTS(SELECT 1 FROM users WHERE id='demo-user' AND account_status='disabled')
		AND NOT EXISTS(SELECT 1 FROM memberships WHERE user_id='demo-user')
		AND EXISTS(SELECT 1 FROM account_events WHERE subject='external-actor' AND action='account.import')
		AND EXISTS(SELECT 1 FROM users WHERE id='external-disabled' AND account_status='disabled')
		AND EXISTS(SELECT 1 FROM users WHERE id='external-actor' AND account_status='pending')
		AND EXISTS(SELECT 1 FROM users WHERE id='local-pending' AND account_status='pending')`).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("formerly registered accounts and history were not preserved: %v", err)
	}
	login := func(username, password string) *http.Cookie {
		t.Helper()
		r := identityRequest(t, h, "POST", httpx.LegacyPrefix+"/api/v1/login", map[string]string{"username": username, "password": password}, nil, 200, nil)
		cookies := r.Result().Cookies()
		if len(cookies) != 2 || cookies[0].Name != sessionCookieName || !cookies[0].Secure || !cookies[0].HttpOnly ||
			cookies[1].Name != httpx.CSRFCookieName || !cookies[1].Secure || cookies[1].HttpOnly {
			t.Fatalf("missing local secure session+csrf cookies: %+v", cookies)
		}
		return cookies[0]
	}
	admin := login("admin", adminPass)
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/session", nil, &http.Cookie{Name: "relay_session", Value: admin.Value}, 401, nil)
	var credential accountCredential
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/api/v1/accounts/external-actor/credential", nil, admin, 200, &credential)
	if credential.Account.ID != "external-actor" || credential.Account.CredentialType != "local" || credential.Account.Status != "pending" {
		t.Fatalf("unexpected recovery account: %+v", credential.Account)
	}
	const password = "Former-External-Actor-01"
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/api/v1/account/activate", map[string]string{"code": credential.Code, "password": password}, nil, 200, nil)
	local := login("sso-old-account", password)
	var projects []environmentView
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/environments", nil, local, 200, &projects)
	if len(projects) != 1 || projects[0].ID != "main" || projects[0].Role != "operator" {
		t.Fatalf("recovered account lost its project role: %+v", projects)
	}
	s, err = New(ctx, db, Options{SecureCookie: true})
	if err != nil {
		t.Fatal(err)
	}
	h = s.Handler(http.NotFoundHandler())
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/session", nil, local, 200, nil)
}

func TestProjectMembershipAndSessions(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	root, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	schema := "it_" + uid()
	if _, err = root.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer root.Exec("DROP SCHEMA " + schema + " CASCADE")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := New(context.Background(), db, Options{AdminPassword: "test-admin-129837465"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler(http.NotFoundHandler()))
	defer srv.Close()
	client := func() *http.Client { j, _ := cookiejar.New(nil); return &http.Client{Jar: j, Timeout: 8 * time.Second} }
	do := func(c *http.Client, method, path string, body any, want int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, srv.URL+httpx.LegacyPrefix+"/api/v1"+path, bytes.NewReader(raw))
		attachTestCSRF(c, req)
		res, e := c.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		var result map[string]any
		_ = json.NewDecoder(res.Body).Decode(&result)
		if res.StatusCode != want {
			t.Fatalf("%s %s got %d want %d: %v", method, path, res.StatusCode, want, result)
		}
		return result
	}
	a, b := client(), client()
	do(a, "GET", "/environments/main/configs", nil, 401)
	do(a, "POST", "/login", map[string]string{"username": "admin", "password": "test-admin-129837465"}, 200)
	newP := do(a, "POST", "/system/environments", map[string]string{"name": "environment2", "class": "staging"}, 201)["id"].(string)
	readerID := provisionEnvironmentMember(t, func(method, path, raw string, status int) map[string]any {
		return do(a, method, strings.TrimPrefix(path, testNativeAPI), json.RawMessage(raw), status)
	}, "main", "reader", "Reader", "reader-test-1298374", "viewer")
	readerRolePath := "/system/environments/main/members/" + readerID
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(b, "GET", "/environments/main/configs", nil, 200)
	do(b, "POST", "/environments/main/configs", map[string]string{}, 403)
	do(b, "GET", fmt.Sprintf("/environments/%s/configs", newP), nil, 404)
	do(a, "PATCH", "/accounts/"+readerID, map[string]bool{"isAdmin": true}, 200)
	do(b, "GET", "/accounts", nil, 200)
	do(b, "GET", fmt.Sprintf("/environments/%s/configs", newP), nil, 404)
	do(a, "PATCH", "/accounts/"+readerID, map[string]bool{"isAdmin": false}, 200)
	do(b, "GET", "/accounts", nil, 403)
	do(a, "PUT", readerRolePath, map[string]string{"role": "operator"}, 200)
	do(b, "POST", "/environments/main/configs", map[string]string{"name": "feature", "environment": "staging", "content": "{}"}, 201)
	c := client()
	do(c, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(b, "POST", "/logout", nil, 200)
	do(b, "GET", "/environments/main/configs", nil, 401)
	do(c, "GET", "/environments/main/configs", nil, 200)
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(b, "POST", "/account/revoke", nil, 200)
	do(c, "GET", "/environments/main/configs", nil, 401)
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(c, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(b, "POST", "/account/password", map[string]string{"current": "reader-test-1298374", "new": "Reader-Next-Pass-01"}, 200)
	do(c, "GET", "/environments/main/configs", nil, 401)
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 401)
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "Reader-Next-Pass-01"}, 200)
	do(a, "PUT", readerRolePath, map[string]string{"role": "admin"}, 200)
	do(b, "PUT", "/system/environments/main/members/unregistered", map[string]string{"role": "viewer"}, 404)
}
