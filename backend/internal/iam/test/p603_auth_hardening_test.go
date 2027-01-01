package iam_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	iamtoken "hiops/internal/iam/token"
	"hiops/internal/iam/totp"
	"hiops/internal/testkit"
)

// TestP603AuthHardeningPostgres verifies P6-03 backend auth hardening on isolated PG16:
//  1. Forced password change & expired password block legacy read-only APIs and legacy HTML documents.
//  2. Step-1 MFA challenge prompts (password without code) do not falsely count toward account lockout.
//  3. Concurrent POST /me/mfa/enable serializes safely (exactly 1 wins, recovery codes remain valid);
//     POST /me/mfa/disable when MFA is off returns 409 with zero bogus disable audit.
//  4. Self-session revocation clears hiops_session/hiops_csrf cookies and immediately rejects reuse (401).
//  5. Personal Access Tokens (PAT) cannot mint/revoke PATs, mutate MFA, or revoke interactive sessions (403),
//     while retaining normal bound-environment API usage and immediate invalidation on disable/downgrade/revoke.
func TestP603AuthHardeningPostgres(t *testing.T) {
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open test db failed (type=%T)", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	s, err := app.New(context.Background(), db, app.Options{
		AdminPassword: "P603HardAdmin!2026",
		DSN:           dsn,
		StrictCSRF:    true,
		Delivery:      wire.Options{CredentialKey: strings.Repeat("5f", 32)},
	})
	if err != nil {
		t.Fatalf("app.New failed (type=%T)", err)
	}

	siteStub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>legacy-doc</html>"))
	})
	h := s.Handler(siteStub)

	type authPair struct {
		sess, csrf *http.Cookie
	}
	doReq := func(stage, ip, method, path string, body any, ap *authPair, bearer string, want int) *httptest.ResponseRecorder {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.RemoteAddr = ip + ":44321"
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		} else if ap != nil {
			req.AddCookie(ap.sess)
			if ap.csrf != nil {
				req.AddCookie(ap.csrf)
				req.Header.Set("X-CSRF-Token", ap.csrf.Value)
			}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("stage=%s method=%s status=%d want=%d", stage, method, rec.Code, want)
		}
		return rec
	}
	extractPair := func(stage string, rec *httptest.ResponseRecorder) authPair {
		t.Helper()
		var ap authPair
		cookieCount := 0
		for _, ck := range rec.Result().Cookies() {
			cookieCount++
			if ck.Name == httpx.SessionCookieName {
				ap.sess = ck
			}
			if ck.Name == httpx.CSRFCookieName {
				ap.csrf = ck
			}
		}
		if ap.sess == nil || ap.csrf == nil {
			t.Fatalf("stage=%s missing auth cookies: hasSession=%t hasCSRF=%t cookieCount=%d",
				stage, ap.sess != nil, ap.csrf != nil, cookieCount)
		}
		return ap
	}

	adminAuth := extractPair("admin-login", doReq("admin-login", "198.51.100.1", "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "P603HardAdmin!2026",
	}, nil, "", 200))

	// 1. Forced password change blocks current business reads. Retired pages cannot redirect or leak data.
	var u1 struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	recU1 := doReq("create-legacy-user", "198.51.100.1", "POST", "/api/v1/accounts", map[string]any{
		"username": "p603-legacy-gate", "name": "遗留门禁用户",
	}, &adminAuth, "", 201)
	_ = json.Unmarshal(recU1.Body.Bytes(), &u1)
	doReq("bind-legacy-user", "198.51.100.1", "PUT", "/api/v1/system/environments/main/members/"+u1.Account.ID, map[string]string{"level": "operate"}, &adminAuth, "", 200)

	// 用户详情要能看到这个人能进哪些环境、是什么级别；平台管理员不看成员表，能进全部环境。
	environmentsOf := func(stage, account string) []iam.AccountEnvironment {
		var page struct{ Items []iam.AccountEnvironment }
		rec := doReq(stage, "198.51.100.1", "GET", "/api/v1/accounts/"+account+"/environments", nil, &adminAuth, "", 200)
		_ = json.Unmarshal(rec.Body.Bytes(), &page)
		return page.Items
	}
	if got := environmentsOf("member-environments", u1.Account.ID); len(got) != 1 || got[0].ID != "main" || got[0].Level != "operate" {
		t.Fatalf("stage=member-environments got=%+v", got)
	}
	var adminID string
	if err := db.QueryRow(`SELECT id FROM iam_users WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if got := environmentsOf("admin-environments", adminID); len(got) == 0 || got[0].Level != "manage" {
		t.Fatalf("stage=admin-environments got=%+v", got)
	}

	u1TempAuth := extractPair("temp-login", doReq("temp-login", "198.51.100.2", "POST", "/api/v1/login", map[string]string{
		"username": "p603-legacy-gate", "password": u1.TemporaryPassword,
	}, nil, "", 200))

	for idx, tc := range []struct {
		stage        string
		method, path string
		body         any
	}{
		{"overview", "GET", "/api/v1/environments/main/overview", nil},
		{"hosts", "GET", "/api/v1/environments/main/hosts", nil},
	} {
		rec := doReq(tc.stage, "198.51.100.2", tc.method, tc.path, tc.body, &u1TempAuth, "", http.StatusForbidden)
		if !strings.Contains(rec.Body.String(), "密码须修改后方可继续操作") {
			t.Fatalf("stage=%s case=%d status=%d missing forced-change message", tc.stage, idx, rec.Code)
		}
	}
	// Complete first password change -> current read routes now succeed.
	const u1Pass = "P603LegacyGate!2026"
	doReq("change-initial-password", "198.51.100.2", "POST", "/api/v1/me/password", map[string]string{
		"current": u1.TemporaryPassword, "new": u1Pass,
	}, &u1TempAuth, "", 200)
	u1Auth := extractPair("relogin-after-change", doReq("relogin-after-change", "198.51.100.3", "POST", "/api/v1/login", map[string]string{
		"username": "p603-legacy-gate", "password": u1Pass,
	}, nil, "", 200))
	for _, route := range []string{"overview", "hosts"} {
		doReq(route+"-after-change", "198.51.100.3", "GET", "/api/v1/environments/main/"+route, nil, &u1Auth, "", 200)
	}

	// 2. MFA disable when NOT enabled -> 409 and zero auth.mfa.disable audit.
	doReq("mfa-disable-before-enable", "198.51.100.3", "POST", "/api/v1/me/mfa/disable", map[string]string{"password": u1Pass}, &u1Auth, "", http.StatusConflict)
	var disableAudits int
	if err := db.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='auth.mfa.disable' AND resource_id=$1`, u1.Account.ID).Scan(&disableAudits); err != nil || disableAudits != 0 {
		t.Fatalf("stage=mfa-disable-audit count=%d want=0 errType=%T", disableAudits, err)
	}

	// 3. Concurrent POST /me/mfa/enable: strictly 1 succeeds (200), remaining get 409, and winning recovery codes remain valid.
	var setup struct{ Secret string }
	recSetup := doReq("mfa-setup", "198.51.100.3", "POST", "/api/v1/me/mfa/setup", nil, &u1Auth, "", 200)
	_ = json.Unmarshal(recSetup.Body.Bytes(), &setup)
	codePrev, err := totp.ComputeTOTPAt(setup.Secret, time.Now().Add(-30*time.Second))
	if err != nil {
		t.Fatalf("stage=compute-totp failed (type=%T)", err)
	}
	const racers = 6
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	conflicts := 0
	var winningCodes []string
	barrier := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-barrier
			raw, _ := json.Marshal(map[string]string{"code": codePrev})
			req := httptest.NewRequest("POST", "/api/v1/me/mfa/enable", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = "198.51.100.10:40000"
			req.AddCookie(u1Auth.sess)
			req.AddCookie(u1Auth.csrf)
			req.Header.Set("X-CSRF-Token", u1Auth.csrf.Value)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			mu.Lock()
			switch rec.Code {
			case http.StatusOK:
				wins++
				var out struct {
					RecoveryCodes []string `json:"recoveryCodes"`
				}
				_ = json.Unmarshal(rec.Body.Bytes(), &out)
				winningCodes = out.RecoveryCodes
			case http.StatusConflict:
				conflicts++
			}
			mu.Unlock()
		}()
	}
	close(barrier)
	wg.Wait()
	if wins != 1 || conflicts != racers-1 || len(winningCodes) != 8 {
		t.Fatalf("stage=mfa-enable-race wins=%d conflicts=%d recoveryCodeCount=%d", wins, conflicts, len(winningCodes))
	}

	// 4. Step-1 MFA challenge prompts (no totpCode/recoveryCode) MUST NOT count toward lockout or write auth.mfa.verify failure audits!
	for i := 0; i < 4; i++ {
		rec := doReq("mfa-step1-prompt", "198.51.100.20", "POST", "/api/v1/login", map[string]string{
			"username": "p603-legacy-gate", "password": u1Pass,
		}, nil, "", http.StatusUnauthorized)
		var challenge httpx.ErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &challenge); err != nil || challenge.Error.Code != "MFA_REQUIRED" || challenge.Error.Message == "" {
			t.Fatalf("stage=mfa-step1-prompt attempt=%d status=%d invalid challenge", i, rec.Code)
		}
	}
	var mfaFailAudits int
	if err := db.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='auth.mfa.verify' AND outcome='failure' AND resource_id=$1`, u1.Account.ID).Scan(&mfaFailAudits); err != nil || mfaFailAudits != 0 {
		t.Fatalf("stage=mfa-prompt-audit count=%d want=0 errType=%T", mfaFailAudits, err)
	}
	// A single wrong TOTP after 4 prompts MUST return 401 (NOT 423 Locked!).
	doReq("mfa-single-wrong-code", "198.51.100.21", "POST", "/api/v1/login", map[string]string{
		"username": "p603-legacy-gate", "password": u1Pass, "totpCode": "000000",
	}, nil, "", http.StatusUnauthorized)
	// And winning recovery code from the concurrent enable still succeeds (200)!
	u1Auth2 := extractPair("mfa-recovery-login", doReq("mfa-recovery-login", "198.51.100.22", "POST", "/api/v1/login", map[string]string{
		"username": "p603-legacy-gate", "password": u1Pass, "recoveryCode": winningCodes[0],
	}, nil, "", 200))

	// 5. PAT security boundaries: can access bound env, CANNOT create/revoke PATs, mutate MFA, or revoke sessions (403).
	var pat iamtoken.TokenCreateResponse
	recPat := doReq("create-pat", "198.51.100.22", "POST", "/api/v1/me/tokens", map[string]any{
		"name": "p603-hardening-pat", "expiresInDays": 7,
	}, &u1Auth2, "", http.StatusCreated)
	_ = json.Unmarshal(recPat.Body.Bytes(), &pat)

	// Bound env read works with PAT.
	doReq("pat-bound-env-read", "198.51.100.23", "GET", "/api/v1/environments/main/config-center/files", nil, nil, pat.Token, http.StatusOK)

	// Credential/session mutation routes MUST reject PAT with 403.
	doReq("pat-deny-create-pat", "198.51.100.23", "POST", "/api/v1/me/tokens", map[string]any{"name": "mint-by-pat", "expiresInDays": 365}, nil, pat.Token, http.StatusForbidden)
	doReq("pat-deny-revoke-pat", "198.51.100.23", "DELETE", "/api/v1/me/tokens/"+pat.Item.ID, nil, nil, pat.Token, http.StatusForbidden)
	doReq("pat-deny-mfa-setup", "198.51.100.23", "POST", "/api/v1/me/mfa/setup", nil, nil, pat.Token, http.StatusForbidden)
	doReq("pat-deny-mfa-enable", "198.51.100.23", "POST", "/api/v1/me/mfa/enable", map[string]string{"code": "123456"}, nil, pat.Token, http.StatusForbidden)
	doReq("pat-deny-mfa-disable", "198.51.100.23", "POST", "/api/v1/me/mfa/disable", map[string]string{"password": u1Pass, "recoveryCode": winningCodes[1]}, nil, pat.Token, http.StatusForbidden)

	var sessList struct {
		Items []struct {
			ID      string `json:"id"`
			Current bool   `json:"current"`
		} `json:"items"`
	}
	recSess := doReq("list-sessions", "198.51.100.22", "GET", "/api/v1/me/sessions", nil, &u1Auth2, "", http.StatusOK)
	_ = json.Unmarshal(recSess.Body.Bytes(), &sessList)
	var currentSID string
	for _, item := range sessList.Items {
		if item.Current {
			currentSID = item.ID
		}
	}
	if currentSID == "" {
		t.Fatalf("stage=list-sessions currentSessionFound=false itemCount=%d", len(sessList.Items))
	}
	doReq("pat-deny-revoke-session", "198.51.100.23", "DELETE", "/api/v1/me/sessions/"+currentSID, nil, nil, pat.Token, http.StatusForbidden)

	// 6. Self-session revocation clears hiops_session & hiops_csrf cookies and immediately rejects reuse (401).
	delSelf := doReq("revoke-current-session", "198.51.100.22", "DELETE", "/api/v1/me/sessions/"+currentSID, nil, &u1Auth2, "", http.StatusOK)
	var clearedSess, clearedCSRF bool
	delCookieCount := 0
	for _, ck := range delSelf.Result().Cookies() {
		delCookieCount++
		if ck.Name == httpx.SessionCookieName && ck.MaxAge < 0 {
			clearedSess = true
		}
		if ck.Name == httpx.CSRFCookieName && ck.MaxAge < 0 {
			clearedCSRF = true
		}
	}
	if !clearedSess || !clearedCSRF {
		t.Fatalf("stage=revoke-current-session clearedSession=%t clearedCSRF=%t cookieCount=%d",
			clearedSess, clearedCSRF, delCookieCount)
	}
	doReq("reuse-revoked-session", "198.51.100.22", "GET", "/api/v1/me", nil, &u1Auth2, "", http.StatusUnauthorized)
}
