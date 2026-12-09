package app

import (
	"bytes"
	"context"
	"encoding/json"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestNativeAccountLifecycle(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	const adminPass = "fixture-local-admin-password"
	server, err := New(context.Background(), db, Options{AdminPassword: adminPass})
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler(http.NotFoundHandler())
	csrfBySession := map[string]string{}
	do := func(method, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "https://iac.invalid"+path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://iac.invalid")
		if cookie != nil {
			r.AddCookie(cookie)
			if tok := csrfBySession[cookie.Value]; tok != "" {
				r.AddCookie(&http.Cookie{Name: httpx.CSRFCookieName, Value: tok})
				r.Header.Set("X-CSRF-Token", tok)
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	read := func(w *httptest.ResponseRecorder, status int, out any) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("HTTP %d expected %d", w.Code, status)
		}
		if out != nil {
			if e := json.Unmarshal(w.Body.Bytes(), out); e != nil {
				t.Fatal(e)
			}
		}
	}
	login := func(user, password string) *httptest.ResponseRecorder {
		return do("POST", httpx.LegacyPrefix+"/api/v1/login", map[string]string{"username": user, "password": password}, nil)
	}
	cookieOf := func(w *httptest.ResponseRecorder) *http.Cookie {
		t.Helper()
		var sess *http.Cookie
		var csrf string
		for _, c := range w.Result().Cookies() {
			if c.Name == sessionCookieName {
				sess = c
			}
			if c.Name == httpx.CSRFCookieName {
				csrf = c.Value
			}
		}
		if sess == nil {
			t.Fatal("missing local session")
		}
		if csrf != "" {
			csrfBySession[sess.Value] = csrf
		}
		return sess
	}
	adminLogin := login("admin", adminPass)
	read(adminLogin, 200, nil)
	admin := cookieOf(adminLogin)
	for _, p := range []string{httpx.LegacySSOPrefix + "/sso/login", httpx.LegacySSOPrefix + "/sso/updateuser", httpx.LegacySSOPrefix + "/sso/checkcode"} {
		w := do("POST", p, map[string]string{"username": "admin", "password": adminPass}, nil)
		if w.Code < 400 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("old login accepted: %s", p)
		}
	}
	read(do("GET", httpx.LegacyPrefix+"/api/v1/accounts", nil, nil), 401, nil)
	read(do("GET", httpx.LegacyPrefix+"/api/v1/ui/header/user", nil, nil), 401, nil)
	var profile map[string]any
	read(do("GET", httpx.LegacyPrefix+"/api/v1/ui/header/user", nil, admin), 200, &profile)
	if profile["userId"] != "initial-admin" {
		t.Fatal(profile["userId"])
	}
	type codeResult struct {
		Account nativeAccount
		Code    string
	}
	var first, next codeResult
	read(do("POST", httpx.LegacyPrefix+"/api/v1/accounts", map[string]any{"name": "部署人员", "username": "deployer"}, admin), 201, &first)
	path := httpx.LegacyPrefix + "/api/v1/accounts/" + first.Account.ID
	read(do("POST", path+"/credential", nil, admin), 200, &next)
	if next.Code == first.Code || len(next.Code) != 64 {
		t.Fatal("new credential")
	}
	var stored string
	if e := db.QueryRow("SELECT digest FROM account_credentials WHERE user_id=$1", first.Account.ID).Scan(&stored); e != nil || stored != tokenDigest(next.Code) {
		t.Fatal("stored verifier")
	}
	password := "DeployEnv-92!" + strings.Repeat("部署环境", 19)
	activateWith := func(code, pass string) *httptest.ResponseRecorder {
		return do("POST", httpx.LegacyPrefix+"/api/v1/account/activate", map[string]string{"code": code, "password": pass}, nil)
	}
	activate := func(code string) *httptest.ResponseRecorder {
		return activateWith(code, password)
	}
	read(activate(first.Code), 422, nil)
	var wg sync.WaitGroup
	ch := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); ch <- activate(next.Code).Code }()
	}
	wg.Wait()
	close(ch)
	counts := map[int]int{}
	for v := range ch {
		counts[v]++
	}
	if counts[200] != 1 || counts[422] != 1 {
		t.Fatal(counts)
	}
	l := login("deployer", password)
	read(l, 200, nil)
	user := cookieOf(l)
	var projects []any
	read(do("GET", httpx.LegacyPrefix+"/api/v1/environments", nil, user), 200, &projects)
	if len(projects) != 0 {
		t.Fatal("automatic project grant")
	}
	read(do("GET", httpx.LegacyPrefix+"/api/v1/accounts", nil, user), 403, nil)
	read(do("PATCH", path, map[string]bool{"enabled": false}, admin), 200, nil)
	read(do("GET", httpx.LegacyPrefix+"/api/v1/session", nil, user), 401, nil)
	read(login("deployer", password), 401, nil)
	read(do("POST", path+"/credential", nil, admin), 409, nil)
	read(do("PATCH", path, map[string]bool{"enabled": true}, admin), 200, nil)
	l = login("deployer", password)
	read(l, 200, nil)
	var reset codeResult
	read(do("POST", path+"/credential", nil, admin), 200, &reset)
	read(do("GET", httpx.LegacyPrefix+"/api/v1/session", nil, cookieOf(l)), 401, nil)
	read(login("deployer", password), 401, nil)
	read(activateWith(reset.Code, "DeployEnv-93!"+strings.Repeat("部署环境", 19)), 200, nil)
	read(do("PATCH", httpx.LegacyPrefix+"/api/v1/accounts/initial-admin", map[string]bool{"enabled": false}, admin), 409, nil)
	read(do("PATCH", httpx.LegacyPrefix+"/api/v1/accounts/initial-admin", map[string]bool{"isAdmin": false}, admin), 409, nil)
	var events int
	if e := db.QueryRow("SELECT count(*) FROM account_events WHERE subject=$1", first.Account.ID).Scan(&events); e != nil || events < 7 {
		t.Fatal("account audit", events)
	}
}
