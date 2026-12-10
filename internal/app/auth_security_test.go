package app

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"hiops/internal/delivery"
	"hiops/internal/iam"
)

func TestAuthArgon2idRehashAndPasswordPolicy(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "AuthAdmin-Pass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	// 1. Seed a legacy bcrypt hash on initial-admin and verify login upgrades it transparently to Argon2id.
	bcryptRaw, err := bcrypt.GenerateFromPassword([]byte("AuthAdmin-Pass!2026"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET password_hash=$1 WHERE id='initial-admin'`, string(bcryptRaw)); err != nil {
		t.Fatal(err)
	}
	loginRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "AuthAdmin-Pass!2026",
	}, nil, 200, nil)
	adminCookie := identityCookie(loginRec)
	var upgradedHash string
	if err := db.QueryRow(`SELECT password_hash FROM users WHERE id='initial-admin'`).Scan(&upgradedHash); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(upgradedHash, "$argon2id$v=19$") {
		t.Fatalf("expected transparent rehash to argon2id on login, got %q", upgradedHash)
	}

	// 2. First-login mustChangePassword account: admin creates with initialPassword -> blocked on business APIs until changed.
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username":        "weak-user",
		"name":            "弱口令测试",
		"initialPassword": "weakpassword", // 1 class -> rejected
	}, adminCookie, 422, nil)

	var firstUser struct {
		Account struct{ ID string }
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username":        "first-user",
		"name":            "首次改密用户",
		"initialPassword": "FirstPass!2026",
	}, adminCookie, 201, &firstUser)
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "user", "subjectId": firstUser.Account.ID, "role": iam.RoleEnvViewer, "scopeType": "environment",
	}, adminCookie, 201, nil)

	var firstLogin struct {
		MustChangePassword bool `json:"mustChangePassword"`
	}
	firstRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "first-user", "password": "FirstPass!2026",
	}, nil, 200, &firstLogin)
	if !firstLogin.MustChangePassword {
		t.Fatal("expected mustChangePassword=true on initialPassword account")
	}
	firstCookie := identityCookie(firstRec)
	// Business route blocked until password changed!
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, firstCookie, 403, nil)

	// 3. Password history (last 5 rejected, 6th allowed).
	passwords := []string{
		"FirstPass!2026",
		"SecondPass!2026",
		"ThirdPass!2026",
		"FourthPass!2026",
		"FifthPass!2026",
		"SixthPass!2026",
		"SeventhPass!2026",
	}
	curCookie := firstCookie
	for i := 1; i < len(passwords); i++ {
		identityRequest(t, h, "POST", "/api/v1/me/password", map[string]string{
			"current": passwords[i-1], "new": passwords[i],
		}, curCookie, 200, nil)
		rec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": "first-user", "password": passwords[i],
		}, nil, 200, nil)
		curCookie = identityCookie(rec)
		// Business API now works since mustChangePassword was cleared!
		if i == 1 {
			identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, curCookie, 200, nil)
		}
	}
	// History holds passwords[1..5] (5 prior hashes) + current passwords[6]. Reusing passwords[2] must be rejected (422)!
	identityRequest(t, h, "POST", "/api/v1/me/password", map[string]string{
		"current": passwords[6], "new": passwords[2],
	}, curCookie, 422, nil)
	// Reusing passwords[0] (6 changes ago — evicted from 5-entry history!) succeeds!
	identityRequest(t, h, "POST", "/api/v1/me/password", map[string]string{
		"current": passwords[6], "new": passwords[0],
	}, curCookie, 200, nil)

	// 4. 90-day expiry warning (within 7 days) & expiry enforcement (>90 days).
	if _, err := db.Exec(`UPDATE users SET password_updated_at = now() - interval '86 days' WHERE id=$1`, firstUser.Account.ID); err != nil {
		t.Fatal(err)
	}
	var warnLogin struct {
		PasswordExpiringSoon  bool `json:"passwordExpiringSoon"`
		PasswordExpiresInDays int  `json:"passwordExpiresInDays"`
		PasswordExpired       bool `json:"passwordExpired"`
	}
	warnRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "first-user", "password": passwords[0],
	}, nil, 200, &warnLogin)
	if !warnLogin.PasswordExpiringSoon || warnLogin.PasswordExpired || warnLogin.PasswordExpiresInDays > 7 {
		t.Fatalf("expected expiring-soon warning, got %+v", warnLogin)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, identityCookie(warnRec), 200, nil)

	if _, err := db.Exec(`UPDATE users SET password_updated_at = now() - interval '91 days' WHERE id=$1`, firstUser.Account.ID); err != nil {
		t.Fatal(err)
	}
	var expLogin struct {
		PasswordExpired bool `json:"passwordExpired"`
	}
	expRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "first-user", "password": passwords[0],
	}, nil, 200, &expLogin)
	if !expLogin.PasswordExpired {
		t.Fatalf("expected passwordExpired=true after 91 days, got %+v", expLogin)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, identityCookie(expRec), 403, nil)
}

func TestAuthFailureLockoutAndUnlock(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "LockAdmin-Pass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "LockAdmin-Pass!2026",
	}, nil, 200, nil))
	var created struct {
		Account struct{ ID string }
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "lock-target", "name": "锁定目标", "initialPassword": "LockTarget!2026", "mustChangePassword": false,
	}, adminCookie, 201, &created)

	sendLoginFrom := func(ip, user, pass string) int {
		raw, _ := json.Marshal(map[string]string{"username": user, "password": pass})
		req := httptest.NewRequest("POST", "/api/v1/login", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":12345"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	// 4 failures return 401; 5th failure locks the account (423 Locked).
	for i := 1; i <= 4; i++ {
		if code := sendLoginFrom("10.0.0.1", "lock-target", "WrongPass!999"); code != 401 {
			t.Fatalf("attempt %d: got %d, want 401", i, code)
		}
	}
	if code := sendLoginFrom("10.0.0.1", "lock-target", "WrongPass!999"); code != http.StatusLocked {
		t.Fatalf("5th failed attempt: got %d, want 423 Locked", code)
	}
	// Even with correct password from a different IP, account remains locked (423).
	if code := sendLoginFrom("10.0.0.2", "lock-target", "LockTarget!2026"); code != http.StatusLocked {
		t.Fatalf("locked account valid password: got %d, want 423 Locked", code)
	}
	// Admin unlocks account -> login succeeds immediately!
	identityRequest(t, h, "POST", "/api/v1/accounts/"+created.Account.ID+"/unlock", nil, adminCookie, 200, nil)
	if code := sendLoginFrom("10.0.0.2", "lock-target", "LockTarget!2026"); code != 200 {
		t.Fatalf("unlocked account login: got %d, want 200", code)
	}

	// IP rate limit (>20 attempts/min from same IP returns 429).
	got429 := false
	for i := 0; i < 25; i++ {
		if sendLoginFrom("10.9.9.9", "nonexistent-user", "WrongPass!999") == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("expected IP rate limit (429) after rapid attempts from same IP")
	}
}

func TestAuthTOTPMFAAndAdminEnforcement(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "MFAAdmin-Pass!2026",
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("6a", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "MFAAdmin-Pass!2026",
	}, nil, 200, nil))

	var u struct{ Account struct{ ID string } }
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "mfa-user", "name": "双因素用户", "initialPassword": "MFAUserPass!2026", "mustChangePassword": false,
	}, adminCookie, 201, &u)
	userCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-user", "password": "MFAUserPass!2026",
	}, nil, 200, nil))

	// 1. Setup + Enable TOTP MFA
	var setup struct {
		Secret     string `json:"secret"`
		OTPAuthURI string `json:"otpauthUri"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/mfa/setup", nil, userCookie, 200, &setup)
	if setup.Secret == "" || !strings.HasPrefix(setup.OTPAuthURI, "otpauth://totp/") {
		t.Fatalf("unexpected mfa setup: %+v", setup)
	}
	now := time.Now()
	totpPrev, err := iam.ComputeTOTPAt(setup.Secret, now.Add(-30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	totpNow, err := iam.ComputeTOTPAt(setup.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	totpNext, err := iam.ComputeTOTPAt(setup.Secret, now.Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var enabled struct {
		Enabled       bool     `json:"enabled"`
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/mfa/enable", map[string]string{"code": totpPrev}, userCookie, 200, &enabled)
	if !enabled.Enabled || len(enabled.RecoveryCodes) != 8 {
		t.Fatalf("unexpected mfa enable response: %+v", enabled)
	}

	// 2. Login without TOTP fails (401 + mfaRequired:true), valid TOTP succeeds once,
	// replaying same or older TOTP step is rejected, strictly newer step succeeds, and recovery code works once.
	var mfaPrompt map[string]any
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-user", "password": "MFAUserPass!2026",
	}, nil, 401, &mfaPrompt)
	if mfaPrompt["mfaRequired"] != true {
		t.Fatalf("expected mfaRequired=true, got %v", mfaPrompt)
	}
	// Replaying the T-1 code already used to enable MFA must fail!
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-user", "password": "MFAUserPass!2026", "totpCode": totpPrev,
	}, nil, 401, nil)
	// Step T succeeds!
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-user", "password": "MFAUserPass!2026", "totpCode": totpNow,
	}, nil, 200, nil)
	// Replaying exact same step T code MUST be rejected!
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-user", "password": "MFAUserPass!2026", "totpCode": totpNow,
	}, nil, 401, nil)
	// Strictly newer step T+1 succeeds!
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-user", "password": "MFAUserPass!2026", "totpCode": totpNext,
	}, nil, 200, nil)

	// Concurrent logins with the exact same recovery code: strictly ONE must succeed!
	const racers = 6
	var raceWG sync.WaitGroup
	var raceMu sync.Mutex
	raceSuccess := 0
	raceDenied := 0
	startBarrier := make(chan struct{})
	for i := 0; i < racers; i++ {
		raceWG.Add(1)
		go func(idx int) {
			defer raceWG.Done()
			<-startBarrier
			raw, _ := json.Marshal(map[string]string{
				"username":     "mfa-user",
				"password":     "MFAUserPass!2026",
				"recoveryCode": enabled.RecoveryCodes[0],
			})
			req := httptest.NewRequest("POST", "/api/v1/login", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.RemoteAddr = "10.10.0." + string(rune('1'+idx)) + ":12345"
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			raceMu.Lock()
			if rec.Code == http.StatusOK {
				raceSuccess++
			} else if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusLocked {
				raceDenied++
			}
			raceMu.Unlock()
		}(i)
	}
	close(startBarrier)
	raceWG.Wait()
	if raceSuccess != 1 || raceDenied != racers-1 {
		t.Fatalf("concurrent recovery code race: expected exactly 1 success and %d denied, got success=%d denied=%d",
			racers-1, raceSuccess, raceDenied)
	}

	// MFA failures count toward account lockout (5 consecutive wrong TOTP codes -> 423 Locked!).
	var lockTarget struct{ Account struct{ ID string } }
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "mfa-lock-user", "name": "双因素锁定用户", "initialPassword": "MFALockPass!2026", "mustChangePassword": false,
	}, adminCookie, 201, &lockTarget)
	lockUserCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-lock-user", "password": "MFALockPass!2026",
	}, nil, 200, nil))
	var lockSetup struct{ Secret string }
	identityRequest(t, h, "POST", "/api/v1/me/mfa/setup", nil, lockUserCookie, 200, &lockSetup)
	lockCodePrev, _ := iam.ComputeTOTPAt(lockSetup.Secret, time.Now().Add(-30*time.Second))
	var lockEnabled struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/mfa/enable", map[string]string{"code": lockCodePrev}, lockUserCookie, 200, &lockEnabled)
	for i := 1; i <= 4; i++ {
		identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": "mfa-lock-user", "password": "MFALockPass!2026", "totpCode": "000000",
		}, nil, 401, nil)
	}
	// 5th bad MFA code locks account with 423 Locked!
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-lock-user", "password": "MFALockPass!2026", "totpCode": "000000",
	}, nil, http.StatusLocked, nil)
	// Even with a valid unused recovery code, account remains locked (423)!
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-lock-user", "password": "MFALockPass!2026", "recoveryCode": lockEnabled.RecoveryCodes[0],
	}, nil, http.StatusLocked, nil)

	// LDAP invalid filter & invalid OIDC alg rejected on save (422).
	identityRequest(t, h, "PUT", "/api/v1/system/sso/ldap", map[string]any{
		"name":    "BadLDAP",
		"enabled": true,
		"config": map[string]any{
			"url":        "ldap://127.0.0.1:389",
			"baseDn":     "dc=example,dc=com",
			"userFilter": "(&(objectClass=person)(uid=%s", // unbalanced
		},
	}, adminCookie, 422, nil)
	identityRequest(t, h, "PUT", "/api/v1/system/sso/oidc", map[string]any{
		"name":    "BadOIDC",
		"enabled": true,
		"config": map[string]any{
			"issuer":            "https://idp.example.invalid",
			"clientId":          "hiops",
			"redirectUri":       "https://hiops.example.invalid/callback",
			"idTokenSigningAlg": "none",
		},
	}, adminCookie, 422, nil)

	// 3. Enforce platform admin MFA via auth settings -> admin without MFA is gated until enrolling.
	identityRequest(t, h, "PUT", "/api/v1/system/auth/settings", map[string]any{
		"enforceAdminMfa": true,
	}, adminCookie, 200, nil)
	// Admin has not enrolled MFA yet -> blocked on /api/v1/accounts (403)
	identityRequest(t, h, "GET", "/api/v1/accounts", nil, adminCookie, 403, nil)
	// Admin enrolls MFA -> /api/v1/accounts succeeds and disabling MFA is forbidden while enforced!
	var adminSetup struct{ Secret string }
	identityRequest(t, h, "POST", "/api/v1/me/mfa/setup", nil, adminCookie, 200, &adminSetup)
	adminCode, _ := iam.ComputeTOTPAt(adminSetup.Secret, time.Now())
	identityRequest(t, h, "POST", "/api/v1/me/mfa/enable", map[string]string{"code": adminCode}, adminCookie, 200, nil)
	identityRequest(t, h, "GET", "/api/v1/accounts", nil, adminCookie, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/me/mfa/disable", map[string]string{
		"password": "MFAAdmin-Pass!2026", "code": adminCode,
	}, adminCookie, 403, nil)
}

func TestAuthSessionPolicyAndStrictCSRF(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "SessAdmin-Pass!2026",
		StrictCSRF:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler(nil))
	defer srv.Close()

	// Helper returning both hiops_session and hiops_csrf from a real login.
	loginPair := func(user, pass string) (sess, csrf *http.Cookie) {
		raw, _ := json.Marshal(map[string]string{"username": user, "password": pass})
		resp, err := http.Post(srv.URL+"/api/v1/login", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("login failed: %d %s", resp.StatusCode, b)
		}
		for _, c := range resp.Cookies() {
			if c.Name == sessionCookieName {
				sess = c
			}
			if c.Name == iam.CSRFCookieName {
				csrf = c
			}
		}
		if sess == nil || csrf == nil {
			t.Fatalf("expected both hiops_session and hiops_csrf cookies, got %v", resp.Cookies())
		}
		return sess, csrf
	}

	// 1. Strict CSRF enforcement on mutating requests!
	adminSess, adminCSRF := loginPair("admin", "SessAdmin-Pass!2026")
	postEnv := func(withCSRFCookie bool, csrfHeader string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/v1/system/environments", strings.NewReader(`{"name":"csrf-env-`+uid()[:6]+`","class":"staging"}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(adminSess)
		if withCSRFCookie {
			req.AddCookie(adminCSRF)
		}
		if csrfHeader != "" {
			req.Header.Set("X-CSRF-Token", csrfHeader)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if code := postEnv(false, ""); code != 403 {
		t.Fatalf("strict CSRF without cookie/header: got %d, want 403", code)
	}
	if code := postEnv(true, ""); code != 403 {
		t.Fatalf("strict CSRF missing header: got %d, want 403", code)
	}
	if code := postEnv(true, "forged-token"); code != 403 {
		t.Fatalf("strict CSRF mismatched header: got %d, want 403", code)
	}
	if code := postEnv(true, adminCSRF.Value); code != 201 {
		t.Fatalf("strict CSRF valid header: got %d, want 201", code)
	}

	// 2. Max 5 concurrent sessions: create 6 sessions -> 1st evicted (401), 2nd..6th valid (200)!
	createUserReq, _ := http.NewRequest("POST", srv.URL+"/api/v1/accounts", strings.NewReader(`{"username":"sess-user","name":"会话用户","initialPassword":"SessUserPass!2026","mustChangePassword":false}`))
	createUserReq.Header.Set("Content-Type", "application/json")
	createUserReq.Header.Set("X-CSRF-Token", adminCSRF.Value)
	createUserReq.AddCookie(adminSess)
	createUserReq.AddCookie(adminCSRF)
	cResp, err := http.DefaultClient.Do(createUserReq)
	if err != nil || cResp.StatusCode != 201 {
		t.Fatalf("create sess-user failed: err=%v status=%v", err, cResp.StatusCode)
	}
	var createdUser struct{ Account struct{ ID string } }
	_ = json.NewDecoder(cResp.Body).Decode(&createdUser)
	cResp.Body.Close()

	sessions := make([]*http.Cookie, 6)
	csrfs := make([]*http.Cookie, 6)
	for i := 0; i < 6; i++ {
		sessions[i], csrfs[i] = loginPair("sess-user", "SessUserPass!2026")
		time.Sleep(15 * time.Millisecond)
	}
	checkSession := func(sc *http.Cookie) int {
		req, _ := http.NewRequest("GET", srv.URL+"/api/v1/session", nil)
		req.AddCookie(sc)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := checkSession(sessions[0]); code != 401 {
		t.Fatalf("oldest (6th evicted) session: got %d, want 401", code)
	}
	for i := 1; i < 6; i++ {
		if code := checkSession(sessions[i]); code != 200 {
			t.Fatalf("session %d should remain active, got %d", i, code)
		}
	}

	// 3. Idle timeout (30 min): backdating last_seen_at by 31 min invalidates session[1].
	if _, err := db.Exec(`UPDATE sessions SET last_seen_at = clock_timestamp() - interval '31 minutes' WHERE token_hash=$1`, tokenDigest(sessions[1].Value)); err != nil {
		t.Fatal(err)
	}
	if code := checkSession(sessions[1]); code != 401 {
		t.Fatalf("idle-expired session: got %d, want 401", code)
	}

	// 4. Role/binding change revokes OTHER sessions (keeping only the latest active session).
	bindReq, _ := http.NewRequest("POST", srv.URL+"/api/v1/environments/main/bindings", strings.NewReader(`{"subjectType":"user","subjectId":"`+createdUser.Account.ID+`","role":"env_viewer","scopeType":"environment"}`))
	bindReq.Header.Set("Content-Type", "application/json")
	bindReq.Header.Set("X-CSRF-Token", adminCSRF.Value)
	bindReq.AddCookie(adminSess)
	bindReq.AddCookie(adminCSRF)
	bResp, err := http.DefaultClient.Do(bindReq)
	if err != nil || bResp.StatusCode != 201 {
		t.Fatalf("bind failed: %v", err)
	}
	bResp.Body.Close()
	if code := checkSession(sessions[2]); code != 401 {
		t.Fatalf("other session should be revoked on role change, got %d", code)
	}
	if code := checkSession(sessions[5]); code != 200 {
		t.Fatalf("most recent session should remain valid, got %d", code)
	}

	// 5. Self session list & revoke
	listReq, _ := http.NewRequest("GET", srv.URL+"/api/v1/me/sessions", nil)
	listReq.AddCookie(sessions[5])
	listResp, err := http.DefaultClient.Do(listReq)
	if err != nil || listResp.StatusCode != 200 {
		t.Fatalf("list my sessions failed: %v", err)
	}
	var listBody struct {
		Items []iam.SessionView `json:"items"`
	}
	_ = json.NewDecoder(listResp.Body).Decode(&listBody)
	listResp.Body.Close()
	if len(listBody.Items) != 1 || !listBody.Items[0].Current {
		t.Fatalf("expected 1 current session, got %+v", listBody.Items)
	}
	delReq, _ := http.NewRequest("DELETE", srv.URL+"/api/v1/me/sessions/"+listBody.Items[0].ID, nil)
	delReq.Header.Set("X-CSRF-Token", csrfs[5].Value)
	delReq.AddCookie(sessions[5])
	delReq.AddCookie(csrfs[5])
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != 200 {
		t.Fatalf("revoke own session failed: %v", err)
	}
	delResp.Body.Close()
	if code := checkSession(sessions[5]); code != 401 {
		t.Fatalf("revoked session should return 401, got %d", code)
	}
}

func TestAuthOIDCSSOWithLocalMockIdP(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "SSOAdmin-Pass!2026",
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("6b", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	appSrv := httptest.NewServer(s.Handler(nil))
	defer appSrv.Close()

	// Start a local mock OIDC Identity Provider with real RSA-2048 JWKS + PKCE S256 verification.
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	type pendingAuth struct {
		challenge, nonce, subject, username, name, email string
		groups                                           []string
	}
	var mu sync.Mutex
	codes := map[string]pendingAuth{}
	var idpURL string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 idpURL,
				"authorization_endpoint": idpURL + "/authorize",
				"token_endpoint":         idpURL + "/token",
				"jwks_uri":               idpURL + "/jwks.json",
			})
		case "/jwks.json":
			eBytes := big.NewInt(int64(privKey.PublicKey.E)).Bytes()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA", "kid": "mock-key-1", "alg": "RS256", "use": "sig",
					"n": base64.RawURLEncoding.EncodeToString(privKey.PublicKey.N.Bytes()),
					"e": base64.RawURLEncoding.EncodeToString(eBytes),
				}},
			})
		case "/authorize":
			q := r.URL.Query()
			code := "auth-code-" + uid()[:8]
			mu.Lock()
			codes[code] = pendingAuth{
				challenge: q.Get("code_challenge"),
				nonce:     q.Get("nonce"),
				subject:   "oidc-sub-alice",
				username:  "oidc.alice",
				name:      "OIDC 爱丽丝",
				email:     "alice@corp.local",
				groups:    []string{"corp-sre-ops"},
			}
			mu.Unlock()
			http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+q.Get("state")+"&format=json", http.StatusFound)
		case "/token":
			_ = r.ParseForm()
			code := r.FormValue("code")
			verifier := r.FormValue("code_verifier")
			mu.Lock()
			pa, ok := codes[code]
			delete(codes, code)
			mu.Unlock()
			if !ok {
				http.Error(w, "invalid code", 400)
				return
			}
			sum := sha256.Sum256([]byte(verifier))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != pa.challenge {
				http.Error(w, "pkce mismatch", 400)
				return
			}
			idToken := signMockRS256JWT(t, privKey, "mock-key-1", map[string]any{
				"iss":                idpURL,
				"sub":                pa.subject,
				"aud":                "hiops-web",
				"exp":                time.Now().Add(5 * time.Minute).Unix(),
				"nonce":              pa.nonce,
				"preferred_username": pa.username,
				"name":               pa.name,
				"email":              pa.email,
				"groups":             pa.groups,
			})
			_ = json.NewEncoder(w).Encode(map[string]any{"id_token": idToken, "access_token": "mock-access"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()
	idpURL = idp.URL

	// Admin creates an internal group "运维操作组" bound to env_operator on main, and configures OIDC.
	adminJar, _ := cookiejar.New(nil)
	adminClient := &http.Client{Jar: adminJar}
	doAdmin := func(method, path string, body any, want int) map[string]any {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, appSrv.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		attachTestCSRF(adminClient, req)
		resp, err := adminClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != want {
			t.Fatalf("%s %s got %d want %d: %v", method, path, resp.StatusCode, want, out)
		}
		return out
	}
	doAdmin("POST", "/api/v1/login", map[string]string{"username": "admin", "password": "SSOAdmin-Pass!2026"}, 200)
	grp := doAdmin("POST", "/api/v1/system/groups", map[string]any{"name": "运维操作组"}, 201)
	doAdmin("POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "group", "subjectId": grp["id"], "role": iam.RoleEnvOperator, "scopeType": "environment",
	}, 201)

	configureOIDC := func(autoProvision bool) {
		doAdmin("PUT", "/api/v1/system/sso/oidc", map[string]any{
			"name":          "本地测试 OIDC",
			"enabled":       true,
			"autoProvision": autoProvision,
			"config": map[string]any{
				"issuer":      idpURL,
				"clientId":    "hiops-web",
				"redirectUri": appSrv.URL + "/api/v1/sso/oidc/callback",
			},
			"secret":       "oidc-client-secret-01",
			"groupMapping": map[string]string{"corp-sre-ops": "运维操作组"},
		}, 200)
	}

	// 1. autoProvision=false rejects unprovisioned user (403).
	configureOIDC(false)
	browserJar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: browserJar}
	resp1, err := browser.Get(appSrv.URL + "/api/v1/sso/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	resp1.Body.Close()
	if resp1.StatusCode != 403 {
		t.Fatalf("expected 403 when autoProvision=false for unknown user, got %d", resp1.StatusCode)
	}

	// 2. autoProvision=true creates account, maps external group -> env_operator, issues session + CSRF!
	configureOIDC(true)
	resp2, err := browser.Get(appSrv.URL + "/api/v1/sso/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 200 {
		b, _ := io.ReadAll(resp2.Body)
		t.Fatalf("expected OIDC login 200, got %d %s", resp2.StatusCode, b)
	}
	// Verify mapped group permissions (env_operator can create config in main!).
	cfgReq, _ := http.NewRequest("POST", appSrv.URL+"/api/v1/environments/main/configs", strings.NewReader(`{"name":"sso-cfg","environment":"staging","content":"ok"}`))
	cfgReq.Header.Set("Content-Type", "application/json")
	attachTestCSRF(browser, cfgReq)
	cfgResp, err := browser.Do(cfgReq)
	if err != nil {
		t.Fatal(err)
	}
	cfgResp.Body.Close()
	if cfgResp.StatusCode != 201 {
		t.Fatalf("expected OIDC group-mapped operator to create config (201), got %d", cfgResp.StatusCode)
	}
}

func TestAuthLDAPSSOWithLocalMockServer(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "LDAPAdmin-Pass!2026",
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("6c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	appSrv := httptest.NewServer(s.Handler(nil))
	defer appSrv.Close()

	// Start minimal loopback LDAPv3 server.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go runIntegrationMockLDAP(ln)

	adminJar, _ := cookiejar.New(nil)
	adminClient := &http.Client{Jar: adminJar}
	doAdmin := func(method, path string, body any, want int) map[string]any {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, appSrv.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		attachTestCSRF(adminClient, req)
		resp, err := adminClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if resp.StatusCode != want {
			t.Fatalf("%s %s got %d want %d: %v", method, path, resp.StatusCode, want, out)
		}
		return out
	}
	doAdmin("POST", "/api/v1/login", map[string]string{"username": "admin", "password": "LDAPAdmin-Pass!2026"}, 200)
	grp := doAdmin("POST", "/api/v1/system/groups", map[string]any{"name": "LDAP审计组"}, 201)
	doAdmin("POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "group", "subjectId": grp["id"], "role": iam.RoleEnvAuditor, "scopeType": "environment",
	}, 201)

	doAdmin("PUT", "/api/v1/system/sso/ldap", map[string]any{
		"name":          "本地测试 LDAP",
		"enabled":       true,
		"autoProvision": true,
		"config": map[string]any{
			"url":          "ldap://" + ln.Addr().String(),
			"bindDn":       "cn=svc,dc=hiops,dc=local",
			"baseDn":       "ou=people,dc=hiops,dc=local",
			"userFilter":   "(uid=%s)",
			"usernameAttr": "uid",
			"nameAttr":     "cn",
			"emailAttr":    "mail",
			"groupAttr":    "memberOf",
		},
		"secret":       "SvcBindPass!2026",
		"groupMapping": map[string]string{"cn=auditors,ou=groups,dc=hiops,dc=local": "LDAP审计组"},
	}, 200)

	// Verify /api/v1/sso/providers advertises LDAP.
	pubResp, err := http.Get(appSrv.URL + "/api/v1/sso/providers")
	if err != nil {
		t.Fatal(err)
	}
	var pub map[string]any
	_ = json.NewDecoder(pubResp.Body).Decode(&pub)
	pubResp.Body.Close()
	if pub["enabled"] != true || pub["kind"] != "ldap" {
		t.Fatalf("expected active ldap sso provider, got %v", pub)
	}

	// Wrong LDAP password fails with 401.
	badResp, err := http.Post(appSrv.URL+"/api/v1/sso/ldap/login", "application/json", strings.NewReader(`{"username":"ldap-bob","password":"wrong"}`))
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != 401 {
		t.Fatalf("expected 401 for bad LDAP credentials, got %d", badResp.StatusCode)
	}

	// Valid LDAP login auto-provisions read-only user + maps memberOf -> LDAP审计组 (env_auditor -> audit.log:read!).
	userJar, _ := cookiejar.New(nil)
	userClient := &http.Client{Jar: userJar}
	okResp, err := userClient.Post(appSrv.URL+"/api/v1/sso/ldap/login", "application/json", strings.NewReader(`{"username":"ldap-bob","password":"BobLdapPass!2026"}`))
	if err != nil {
		t.Fatal(err)
	}
	okResp.Body.Close()
	if okResp.StatusCode != 200 {
		t.Fatalf("expected 200 for valid LDAP login, got %d", okResp.StatusCode)
	}
	auditResp, err := userClient.Get(appSrv.URL + "/api/v1/environments/main/audit")
	if err != nil {
		t.Fatal(err)
	}
	auditResp.Body.Close()
	if auditResp.StatusCode != 200 {
		t.Fatalf("expected LDAP group-mapped env_auditor to read audit (200), got %d", auditResp.StatusCode)
	}
}

func signMockRS256JWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	payBytes, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func runIntegrationMockLDAP(ln net.Listener) {
	berLen := func(n int) []byte {
		if n < 0x80 {
			return []byte{byte(n)}
		}
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], uint32(n))
		i := 0
		for i < 3 && b[i] == 0 {
			i++
		}
		return append([]byte{byte(0x80 | (4 - i))}, b[i:]...)
	}
	berWrap := func(tag byte, content []byte) []byte {
		return append(append([]byte{tag}, berLen(len(content))...), content...)
	}
	berInt := func(v int) []byte { return berWrap(0x02, []byte{byte(v)}) }
	berStr := func(s string) []byte { return berWrap(0x04, []byte(s)) }
	berEnum := func(v int) []byte { return berWrap(0x0a, []byte{byte(v)}) }
	readEl := func(r io.Reader) (byte, []byte, error) {
		var h [2]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return 0, nil, err
		}
		l := int(h[1])
		if h[1]&0x80 != 0 {
			n := int(h[1] & 0x7f)
			buf := make([]byte, n)
			if _, err := io.ReadFull(r, buf); err != nil {
				return 0, nil, err
			}
			l = 0
			for _, x := range buf {
				l = (l << 8) | int(x)
			}
		}
		v := make([]byte, l)
		_, err := io.ReadFull(r, v)
		return h[0], v, err
	}
	const (
		svcDN   = "cn=svc,dc=hiops,dc=local"
		svcPass = "SvcBindPass!2026"
		bobDN   = "uid=ldap-bob,ou=people,dc=hiops,dc=local"
		bobPass = "BobLdapPass!2026"
	)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			for {
				tag, val, err := readEl(c)
				if err != nil || tag != 0x30 {
					return
				}
				r := bytes.NewReader(val)
				_, idBytes, err := readEl(r)
				if err != nil || len(idBytes) == 0 {
					return
				}
				msgID := int(idBytes[len(idBytes)-1])
				opTag, opVal, err := readEl(r)
				if err != nil {
					return
				}
				switch opTag {
				case 0x60:
					br := bytes.NewReader(opVal)
					_, _, _ = readEl(br)
					_, dnB, _ := readEl(br)
					_, pwB, _ := readEl(br)
					code := 49
					if (string(dnB) == svcDN && string(pwB) == svcPass) || (string(dnB) == bobDN && string(pwB) == bobPass) {
						code = 0
					}
					body := append(append(berEnum(code), berStr("")...), berStr("")...)
					_, _ = c.Write(berWrap(0x30, append(berInt(msgID), berWrap(0x61, body)...)))
				case 0x63:
					sr := bytes.NewReader(opVal)
					for i := 0; i < 6; i++ {
						_, _, _ = readEl(sr)
					}
					_, fv, _ := readEl(sr)
					fr := bytes.NewReader(fv)
					_, _, _ = readEl(fr)
					_, target, _ := readEl(fr)
					if string(target) == "ldap-bob" {
						mkAttr := func(k string, vals ...string) []byte {
							var set []byte
							for _, v := range vals {
								set = append(set, berStr(v)...)
							}
							return berWrap(0x30, append(berStr(k), berWrap(0x31, set)...))
						}
						var attrs []byte
						attrs = append(attrs, mkAttr("uid", "ldap-bob")...)
						attrs = append(attrs, mkAttr("cn", "LDAP 鲍勃")...)
						attrs = append(attrs, mkAttr("mail", "bob@hiops.local")...)
						attrs = append(attrs, mkAttr("memberOf", "cn=auditors,ou=groups,dc=hiops,dc=local")...)
						entry := append(berStr(bobDN), berWrap(0x30, attrs)...)
						_, _ = c.Write(berWrap(0x30, append(berInt(msgID), berWrap(0x64, entry)...)))
					}
					done := append(append(berEnum(0), berStr("")...), berStr("")...)
					_, _ = c.Write(berWrap(0x30, append(berInt(msgID), berWrap(0x65, done)...)))
				}
			}
		}(conn)
	}
}
