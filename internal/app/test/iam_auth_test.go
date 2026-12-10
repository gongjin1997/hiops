package app_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	_ "github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"
	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/keyring"
	"hiops/internal/store"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- from auth_security_test.go ---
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
	if _, err := db.Exec(`UPDATE iam_users SET password_hash=$1 WHERE id='initial-admin'`, string(bcryptRaw)); err != nil {
		t.Fatal(err)
	}
	loginRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "AuthAdmin-Pass!2026",
	}, nil, 200, nil)
	adminCookie := identityCookie(loginRec)
	var upgradedHash string
	if err := db.QueryRow(`SELECT password_hash FROM iam_users WHERE id='initial-admin'`).Scan(&upgradedHash); err != nil {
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
	if _, err := db.Exec(`UPDATE iam_users SET password_updated_at = now() - interval '86 days' WHERE id=$1`, firstUser.Account.ID); err != nil {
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

	if _, err := db.Exec(`UPDATE iam_users SET password_updated_at = now() - interval '91 days' WHERE id=$1`, firstUser.Account.ID); err != nil {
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
	if _, err := db.Exec(`UPDATE iam_sessions SET last_seen_at = clock_timestamp() - interval '31 minutes' WHERE token_hash=$1`, tokenDigest(sessions[1].Value)); err != nil {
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

// --- from identity_test.go ---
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
	err = db.QueryRow("SELECT (SELECT count(*) FROM iam_users WHERE id='demo-user'), (SELECT count(*) FROM env_environments WHERE id='demo' OR name='演示环境'), (SELECT count(*) FROM node_agents WHERE id='demo-local')").
		Scan(&actorCount, &demoCount, &nodeCount)
	if err != nil || actorCount != 0 || demoCount != 0 || nodeCount != 0 {
		t.Fatalf("unexpected demo artifacts users=%d projects=%d nodes=%d: %v", actorCount, demoCount, nodeCount, err)
	}
}

func TestLegacyIdentityMigration(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	const adminPass = "long-legacy-admin-password"
	// Build a genuine pre-v33 schema (v1..v32) with retired identity & legacy audit tables,
	// then upgrade via New() to verify both v33 identity migration and v134 audit migration/cleanup.
	tx32, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var upTo32 []schemaMigration
	for _, m := range schemaMigrations() {
		if m.Version <= 32 {
			upTo32 = append(upTo32, m)
		}
	}
	if err := store.ApplyMigrations(ctx, tx32, upTo32); err != nil {
		_ = tx32.Rollback()
		t.Fatal(err)
	}
	if err := tx32.Commit(); err != nil {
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
	exec(`INSERT INTO projects(id,name) VALUES('main','默认环境')`)
	exec(`INSERT INTO users(id,username,name,password_hash,is_admin,account_status) VALUES
		  ('initial-admin','admin','初始管理员',$1,true,'active'),
		  ('demo-user','demo','历史样例账号','disabled',false,'active'),
		  ('external-actor','sso-old-account','历史操作员','external-only',false,'active'),
		  ('external-disabled','sso-disabled-account','历史停用账号','external-only',false,'disabled'),
		  ('local-pending','local-pending','待激活账号','pending-activation',false,'pending')`, string(hash))
	exec(`
		INSERT INTO memberships VALUES ('main','initial-admin','admin'),('main','demo-user','operator'),('main','external-actor','operator');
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
	for _, table := range []string{"iam_sessions", "iam_oidc_states", "iam_account_credentials"} {
		var count int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("retired records in %s: %d, %v", table, count, err)
		}
	}
	var preserved bool
	err = db.QueryRow(`SELECT
		to_regclass('legacy_portal_identity_key') IS NULL
		AND to_regclass('external_identities') IS NULL
		AND to_regclass('audit_events') IS NULL
		AND to_regclass('account_events') IS NULL
		AND EXISTS(SELECT 1 FROM audit_env_events WHERE actor_id='demo-user' AND action='fixture.old')
		AND EXISTS(SELECT 1 FROM iam_users WHERE id='demo-user' AND account_status='disabled')
		AND NOT EXISTS(SELECT 1 FROM iam_memberships WHERE user_id='demo-user')
		AND EXISTS(SELECT 1 FROM audit_platform_logs WHERE resource_id='external-actor' AND action='account.import')
		AND EXISTS(SELECT 1 FROM iam_users WHERE id='external-disabled' AND account_status='disabled')
		AND EXISTS(SELECT 1 FROM iam_users WHERE id='external-actor' AND account_status='pending')
		AND EXISTS(SELECT 1 FROM iam_users WHERE id='local-pending' AND account_status='pending')`).Scan(&preserved)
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

// --- from legacy_portal_identity_test.go ---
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
	if e := db.QueryRow("SELECT digest FROM iam_account_credentials WHERE user_id=$1", first.Account.ID).Scan(&stored); e != nil || stored != tokenDigest(next.Code) {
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
	if e := db.QueryRow("SELECT count(*) FROM audit_platform_logs WHERE resource_id=$1 AND (action LIKE 'account.%' OR action LIKE 'credential.%')", first.Account.ID).Scan(&events); e != nil || events < 7 {
		t.Fatal("account audit", events)
	}
}

// --- from tokens_service_accounts_test.go ---
func TestPersonalAccessTokenLifecycleAndCapping(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "TokenAdmin-Pass!2026",
		StrictCSRF:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	loginWithCSRF := func(user, pass string) (sess, csrf *http.Cookie) {
		rec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": user, "password": pass,
		}, nil, 200, nil)
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName {
				sess = c
			}
			if c.Name == iam.CSRFCookieName {
				csrf = c
			}
		}
		if sess == nil || csrf == nil {
			t.Fatalf("expected session + csrf cookies for %s", user)
		}
		return sess, csrf
	}
	callCookie := func(method, path string, body any, sess, csrf *http.Cookie, want int, out any) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(sess)
		req.AddCookie(csrf)
		req.Header.Set("X-CSRF-Token", csrf.Value)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("decode %s %s: %v", method, path, err)
			}
		}
	}
	callBearer := func(method, path string, body any, token, ip string, want int, out any) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if ip != "" {
			req.RemoteAddr = ip + ":54321"
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("Bearer %s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("decode bearer %s %s: %v", method, path, err)
			}
		}
	}

	adminSess, adminCSRF := loginWithCSRF("admin", "TokenAdmin-Pass!2026")
	var env2 struct{ ID string }
	callCookie("POST", "/api/v1/system/environments", map[string]any{"name": "令牌隔离环境", "class": "staging"}, adminSess, adminCSRF, 201, &env2)

	// Provision operator user in main & env2.
	var opUser struct{ Account struct{ ID string } }
	callCookie("POST", "/api/v1/accounts", map[string]any{
		"username": "pat-op", "name": "令牌操作员", "initialPassword": "PatOpPass!2026", "mustChangePassword": false,
	}, adminSess, adminCSRF, 201, &opUser)
	callCookie("PUT", "/api/v1/system/environments/main/members/"+opUser.Account.ID, map[string]string{"role": "operator"}, adminSess, adminCSRF, 200, nil)
	callCookie("PUT", "/api/v1/system/environments/"+env2.ID+"/members/"+opUser.Account.ID, map[string]string{"role": "operator"}, adminSess, adminCSRF, 200, nil)
	opSess, opCSRF := loginWithCSRF("pat-op", "PatOpPass!2026")

	// 1. Expiry mandatory & <= 365 days; cannot request permissions owner does not have!
	callCookie("POST", "/api/v1/me/tokens", map[string]any{"name": "缺有效期"}, opSess, opCSRF, 422, nil)
	callCookie("POST", "/api/v1/me/tokens", map[string]any{"name": "超一年", "expiresInDays": 366}, opSess, opCSRF, 422, nil)
	callCookie("POST", "/api/v1/me/tokens", map[string]any{
		"name": "越权令牌", "expiresInDays": 30, "scopePermissions": []string{iam.PermSystemUserWrite},
	}, opSess, opCSRF, 403, nil)

	// 2. Create narrowed PAT (main only, config.file:write + release.release:read).
	var narrowed iam.TokenCreateResponse
	callCookie("POST", "/api/v1/me/tokens", map[string]any{
		"name":             "CI 发布读取与配置写",
		"expiresInDays":    30,
		"scopeEnvs":        []string{"main"},
		"scopePermissions": []string{iam.PermReleaseRead, iam.PermConfigFileWrite},
	}, opSess, opCSRF, 201, &narrowed)
	if !strings.HasPrefix(narrowed.Token, iam.PATTokenPrefix) {
		t.Fatalf("unexpected PAT prefix: %q", narrowed.Token)
	}

	// Token secret is NEVER returned by list endpoint.
	var listResp struct {
		Items []iam.TokenView `json:"items"`
	}
	callCookie("GET", "/api/v1/me/tokens", nil, opSess, opCSRF, 200, &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].TokenPrefix == "" || strings.Contains(listResp.Items[0].TokenPrefix, narrowed.Token) {
		t.Fatalf("unexpected token list view: %+v", listResp.Items)
	}

	// 3. Bearer auth works without CSRF header, obeys env + permission narrowing, tracks last_used_at/last_used_ip + audit!
	callBearer("GET", "/api/v1/environments/main/releases", nil, narrowed.Token, "10.1.2.3", 200, nil)
	callBearer("GET", "/api/v1/environments/"+env2.ID+"/releases", nil, narrowed.Token, "10.1.2.3", 403, nil)
	callBearer("GET", "/api/v1/environments/main/overview", nil, narrowed.Token, "10.1.2.3", 403, nil)
	// Write with Bearer works even with StrictCSRF: true!
	callBearer("POST", "/api/v1/environments/main/configs", map[string]any{
		"name": "pat-cfg", "environment": "staging", "content": "ok",
	}, narrowed.Token, "10.1.2.4", 201, nil)

	callCookie("GET", "/api/v1/me/tokens", nil, opSess, opCSRF, 200, &listResp)
	if listResp.Items[0].LastUsedAt == nil || listResp.Items[0].LastUsedIP != "10.1.2.4" {
		t.Fatalf("expected lastUsedAt and lastUsedIp=10.1.2.4, got %+v", listResp.Items[0])
	}
	var auditCount int
	if err := db.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action IN ('iam.token.first_use','iam.token.source_change')`).Scan(&auditCount); err != nil || auditCount < 2 {
		t.Fatalf("expected first_use and source_change audit events, got count=%d err=%v", auditCount, err)
	}

	// 4. Live owner capping: downgrading pat-op to env_viewer immediately revokes PAT's config.file:write!
	callCookie("PUT", "/api/v1/system/environments/main/members/"+opUser.Account.ID, map[string]string{"role": "viewer"}, adminSess, adminCSRF, 200, nil)
	callBearer("POST", "/api/v1/environments/main/configs", map[string]any{
		"name": "pat-cfg-denied", "environment": "staging", "content": "no",
	}, narrowed.Token, "10.1.2.4", 403, nil)
	// Read still works because viewer still holds release.release:read.
	callBearer("GET", "/api/v1/environments/main/releases", nil, narrowed.Token, "10.1.2.4", 200, nil)

	// 5. Revocation immediately invalidates the PAT (401).
	callCookie("DELETE", "/api/v1/me/tokens/"+narrowed.Item.ID, nil, opSess, opCSRF, 200, nil)
	callBearer("GET", "/api/v1/environments/main/releases", nil, narrowed.Token, "10.1.2.4", 401, nil)
}

func TestServiceAccountsAndConfigReadKeyMigration(t *testing.T) {
	db := openTestDB(t)
	credKey := strings.Repeat("42", 32)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "SAAdmin-Pass!2026",
		StrictCSRF:    true,
		Delivery:      delivery.Options{CredentialKey: credKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	loginRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "SAAdmin-Pass!2026",
	}, nil, 200, nil)
	var adminSess, adminCSRF *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == sessionCookieName {
			adminSess = c
		}
		if c.Name == iam.CSRFCookieName {
			adminCSRF = c
		}
	}
	doAdmin := func(method, path string, body any, want int, out any) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(adminSess)
		req.AddCookie(adminCSRF)
		req.Header.Set("X-CSRF-Token", adminCSRF.Value)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if out != nil {
			_ = json.Unmarshal(rec.Body.Bytes(), out)
		}
	}
	doBearer := func(method, path, token string, want int, out any) {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("SA %s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if out != nil {
			_ = json.Unmarshal(rec.Body.Bytes(), out)
		}
	}

	// 1. Create service account, bind env_viewer on main, issue SA token.
	var sa iam.ServiceAccountView
	doAdmin("POST", "/api/v1/system/service-accounts", map[string]any{
		"name": "ci-reader", "description": "自动化发布读取账号",
	}, 201, &sa)
	doAdmin("POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": iam.SubjectServiceAccount, "subjectId": sa.ID, "role": iam.RoleEnvViewer, "scopeType": iam.ScopeEnvironment,
	}, 201, nil)
	var saTok iam.TokenCreateResponse
	doAdmin("POST", "/api/v1/system/service-accounts/"+sa.ID+"/tokens", map[string]any{
		"name": "ci-token", "expiresInDays": 90,
	}, 201, &saTok)
	if !strings.HasPrefix(saTok.Token, iam.ServiceAccountTokenPrefix) {
		t.Fatalf("unexpected SA token prefix: %q", saTok.Token)
	}

	doBearer("GET", "/api/v1/environments/main/releases", saTok.Token, 200, nil)
	doBearer("POST", "/api/v1/environments/main/configs", saTok.Token, 403, nil)
	// Disabling service account immediately invalidates its tokens (401)!
	doAdmin("PATCH", "/api/v1/system/service-accounts/"+sa.ID, map[string]any{"enabled": false}, 200, nil)
	doBearer("GET", "/api/v1/environments/main/releases", saTok.Token, 401, nil)
	doAdmin("PATCH", "/api/v1/system/service-accounts/"+sa.ID, map[string]any{"enabled": true}, 200, nil)
	doBearer("GET", "/api/v1/environments/main/releases", saTok.Token, 200, nil)

	// 2. Migrate legacy "配置读取密钥" (legacy_config_client) -> Service Account Token + config.file:read (方案 7.4/7.8).
	sealedFile, err := keyring.SealCredential(credKey, "config/cfg-file-1", "db.host=10.0.0.10\ndb.port=5432\n")
	if err != nil {
		t.Fatal(err)
	}
	envDB := mainEnvDB(t, s)
	if _, err := envDB.Exec(`INSERT INTO config_files(id,appid,group_name,file_name,current_version) VALUES('cfg-file-1','main','order-svc','app.properties',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_file_revisions(file_id,revision,contents) VALUES('cfg-file-1',1,$1)`, sealedFile); err != nil {
		t.Fatal(err)
	}
	sealedClient, err := keyring.SealCredential(credKey, "config-client/legacy-reader-1", "old-secret-value")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_client_keys(user_id,api_secret) VALUES('legacy-reader-1',$1)`, sealedClient); err != nil {
		t.Fatal(err)
	}

	tx, err := envDB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := iam.MigrateConfigClientKeysToServiceAccountsTx(context.Background(), tx, "main", "system")
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(migrated) != 1 || !strings.HasPrefix(migrated[0].Token, iam.ServiceAccountTokenPrefix) {
		t.Fatalf("expected 1 migrated config-client SA token, got %+v", migrated)
	}
	// Legacy config_client row removed after migration.
	var remainingLegacy int
	if err := envDB.QueryRow(`SELECT count(*) FROM config_client_keys`).Scan(&remainingLegacy); err != nil || remainingLegacy != 0 {
		t.Fatalf("expected legacy config_client cleared, got count=%d err=%v", remainingLegacy, err)
	}

	// Migrated SA token fetches decrypted config files via Bearer auth and is DENIED everything else!
	var fetched struct {
		Environment string `json:"environment"`
		Group       string `json:"group"`
		Items       []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"items"`
	}
	doBearer("GET", "/api/v1/environments/main/config-files/fetch?group=order-svc", migrated[0].Token, 200, &fetched)
	if len(fetched.Items) != 1 || fetched.Items[0].Name != "app.properties" || !strings.Contains(fetched.Items[0].Content, "db.host=10.0.0.10") {
		t.Fatalf("unexpected fetched config files: %+v", fetched)
	}
	doBearer("GET", "/api/v1/environments/main/releases", migrated[0].Token, 403, nil)
	doBearer("POST", "/api/v1/environments/main/configs", migrated[0].Token, 403, nil)
}

// --- from iam_permission_matrix_test.go ---
var routeParamPattern = regexp.MustCompile(`\{([^}]+)\}`)

func substituteMatrixPath(pattern string) string {
	return routeParamPattern.ReplaceAllStringFunc(pattern, func(match string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(match, "{"), "}")
		switch name {
		case "project", "env":
			return "main"
		case "app":
			return "matrix-app"
		default:
			return "matrix-probe"
		}
	})
}

func expectedMatrixAllow(spec httpx.RouteSpec, roleCode string, isMember bool) bool {
	switch spec.Scope {
	case httpx.ScopePublic:
		return true
	case httpx.ScopeAuthenticated:
		return roleCode != ""
	case httpx.ScopePlatform:
		if roleCode == "" {
			return false
		}
		if spec.Permission != "" && iam.RoleCodeHasPermission(roleCode, spec.Permission) {
			return true
		}
		for _, p := range spec.AnyOf {
			if iam.RoleCodeHasPermission(roleCode, p) {
				return true
			}
		}
		return false
	default: // environment, application, resource
		if roleCode == "" {
			return false
		}
		if spec.PlatformPermission != "" && iam.RoleCodeHasPermission(roleCode, spec.PlatformPermission) {
			return true
		}
		if !isMember {
			return false
		}
		if spec.Permission != "" && iam.RoleCodeHasPermission(roleCode, spec.Permission) {
			return true
		}
		for _, p := range spec.AnyOf {
			if iam.RoleCodeHasPermission(roleCode, p) {
				return true
			}
		}
		return false
	}
}

func identityCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	return nil
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	return freshIntegrationDB(t, dsn)
}

func TestIAMRoutePermissionMatrix(t *testing.T) {
	db := openTestDB(t)
	agentBin := filepath.Join(t.TempDir(), "hiops-agent")
	if err := os.WriteFile(agentBin, []byte("fixture-agent-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := New(context.Background(), db, Options{
		AdminPassword:         "matrix-admin-password-01",
		EnrollmentAgentBinary: agentBin,
		Delivery:              delivery.Options{CredentialKey: strings.Repeat("8d", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	specs := s.RegisteredAPIRoutes()
	if len(specs) < 100 {
		t.Fatalf("expected at least 100 declared /api/v1 routes, got %d", len(specs))
	}

	// 1. Every declared route must reference valid code-defined permissions and scope.
	for _, spec := range specs {
		if spec.Method == "" || spec.Pattern == "" || spec.Scope == "" {
			t.Fatalf("incomplete RouteSpec: %+v", spec)
		}
		switch spec.Scope {
		case httpx.ScopePublic, httpx.ScopeAuthenticated:
		case httpx.ScopePlatform, httpx.ScopeEnvironment, httpx.ScopeApplication, httpx.ScopeResource:
			if spec.Permission == "" && len(spec.AnyOf) == 0 {
				t.Fatalf("route %s %s has no declared permission", spec.Method, spec.Pattern)
			}
		default:
			t.Fatalf("route %s %s has invalid scope %q", spec.Method, spec.Pattern, spec.Scope)
		}
		if spec.Permission != "" && !iam.ValidPermission(spec.Permission) {
			t.Fatalf("route %s %s declares unknown permission %q", spec.Method, spec.Pattern, spec.Permission)
		}
		for _, p := range spec.AnyOf {
			if !iam.ValidPermission(p) {
				t.Fatalf("route %s %s declares unknown AnyOf permission %q", spec.Method, spec.Pattern, p)
			}
		}
		if spec.PlatformPermission != "" && !iam.ValidPermission(spec.PlatformPermission) {
			t.Fatalf("route %s %s declares unknown PlatformPermission %q", spec.Method, spec.Pattern, spec.PlatformPermission)
		}
	}

	// 2. Provision dedicated users for all 6 built-in roles + outsider (no bindings).
	bootstrapCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "matrix-admin-password-01",
	}, nil, 200, nil))

	type matrixActor struct {
		label    string
		roleCode string
		isMember bool
		cookie   *http.Cookie
	}

	provisionWithBinding := func(username, roleCode, scopeType, envID string) *http.Cookie {
		var created struct {
			Account struct{ ID string }
			Code    string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": false,
		}, bootstrapCookie, 201, &created)
		pass := "MatrixPass!" + username
		identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
			"code": created.Code, "password": pass,
		}, nil, 200, nil)
		if roleCode != "" {
			identityRequest(t, h, "POST", "/api/v1/system/bindings", map[string]any{
				"subjectType": "user",
				"subjectId":   created.Account.ID,
				"role":        roleCode,
				"scopeType":   scopeType,
				"scopeEnvId":  envID,
			}, bootstrapCookie, 201, nil)
		}
		return identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
	}

	actors := []matrixActor{
		{label: "unauthenticated", roleCode: "", isMember: false, cookie: nil},
		{label: "outsider", roleCode: "none", isMember: false, cookie: provisionWithBinding("mx-outsider", "", "", "")},
		{label: iam.RolePlatformAdmin, roleCode: iam.RolePlatformAdmin, isMember: false, cookie: provisionWithBinding("mx-padmin", iam.RolePlatformAdmin, iam.ScopePlatform, "")},
		{label: iam.RolePlatformAuditor, roleCode: iam.RolePlatformAuditor, isMember: false, cookie: provisionWithBinding("mx-paudit", iam.RolePlatformAuditor, iam.ScopePlatform, "")},
		{label: iam.RoleEnvAdmin, roleCode: iam.RoleEnvAdmin, isMember: true, cookie: provisionWithBinding("mx-eadmin", iam.RoleEnvAdmin, iam.ScopeEnvironment, "main")},
		{label: iam.RoleEnvOperator, roleCode: iam.RoleEnvOperator, isMember: true, cookie: provisionWithBinding("mx-eoper", iam.RoleEnvOperator, iam.ScopeEnvironment, "main")},
		{label: iam.RoleEnvViewer, roleCode: iam.RoleEnvViewer, isMember: true, cookie: provisionWithBinding("mx-eview", iam.RoleEnvViewer, iam.ScopeEnvironment, "main")},
		{label: iam.RoleEnvAuditor, roleCode: iam.RoleEnvAuditor, isMember: true, cookie: provisionWithBinding("mx-eaudit", iam.RoleEnvAuditor, iam.ScopeEnvironment, "main")},
	}

	// Deduplicate routes by method+pattern and skip session-terminating endpoints so shared test cookies stay valid.
	seen := map[string]bool{}
	checkedRoutes := 0
	for _, spec := range specs {
		key := spec.Method + " " + spec.Pattern
		if seen[key] || spec.Pattern == "/logout" || spec.Pattern == "/account/revoke" {
			continue
		}
		seen[key] = true
		checkedRoutes++

		target := "/api/v1" + substituteMatrixPath(spec.Pattern)
		for _, a := range actors {
			wantAllow := expectedMatrixAllow(spec, a.roleCode, a.isMember)
			var body []byte
			if spec.Method == http.MethodPost || spec.Method == http.MethodPut || spec.Method == http.MethodPatch {
				body = []byte(`{}`)
			}
			req := httptest.NewRequest(spec.Method, target, bytes.NewReader(body))
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if a.cookie != nil {
				req.AddCookie(a.cookie)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			code := rec.Code

			if !wantAllow {
				if a.cookie == nil {
					if code != http.StatusUnauthorized {
						t.Errorf("MATRIX DENY (unauth) %s %s: got %d, want 401 (body=%s)", spec.Method, spec.Pattern, code, rec.Body.String())
					}
					continue
				}
				if code != http.StatusForbidden && code != http.StatusNotFound {
					t.Errorf("MATRIX DENY (%s) %s %s: got %d, want 403/404 (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
				}
				continue
			}

			// Allowed by declared route spec: middleware must NOT reject as unauthenticated/forbidden.
			if code == http.StatusUnauthorized && spec.Scope != httpx.ScopePublic {
				t.Errorf("MATRIX ALLOW (%s) %s %s: unexpectedly got 401 (body=%s)", a.label, spec.Method, spec.Pattern, rec.Body.String())
			}
			if code == http.StatusForbidden {
				// Some multi-action handlers inspect the empty JSON body and require a stricter action role
				// or reject missing risk proofs. Only flag 403 when it's an RBAC role denial on a non-body-gated route.
				bodyStr := rec.Body.String()
				if strings.Contains(bodyStr, "需要平台管理权限") || strings.Contains(bodyStr, "收窄策略") {
					t.Errorf("MATRIX ALLOW (%s) %s %s: unexpectedly rejected by IAM with 403 (body=%s)", a.label, spec.Method, spec.Pattern, bodyStr)
				}
			}
			if code >= 500 {
				t.Errorf("MATRIX ALLOW (%s) %s %s: unexpected 5xx=%d (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
			}
		}
	}

	// 2b. Verify declared legacy write/read routes (e.g., BasicPrefix+"/script") obey the exact same IAM matrix.
	legacySpecs := s.RegisteredLegacyRoutes()
	if len(legacySpecs) < 4 {
		t.Fatalf("expected declared legacy routes (GET/POST/PUT/DELETE basicom/script), got %d", len(legacySpecs))
	}
	for _, spec := range legacySpecs {
		target := substituteMatrixPath(spec.Pattern)
		for _, a := range actors {
			wantAllow := expectedMatrixAllow(spec, a.roleCode, a.isMember)
			var body []byte
			if spec.Method == http.MethodPost || spec.Method == http.MethodPut || spec.Method == http.MethodPatch {
				body = []byte(`{}`)
			} else if spec.Method == http.MethodDelete {
				body = []byte(`[]`)
			}
			req := httptest.NewRequest(spec.Method, target, bytes.NewReader(body))
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			if a.cookie != nil {
				req.AddCookie(a.cookie)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			code := rec.Code
			if !wantAllow {
				if a.cookie == nil {
					if code != http.StatusUnauthorized {
						t.Errorf("LEGACY MATRIX DENY (unauth) %s %s: got %d, want 401 (body=%s)", spec.Method, spec.Pattern, code, rec.Body.String())
					}
					continue
				}
				if code != http.StatusForbidden && code != http.StatusNotFound {
					t.Errorf("LEGACY MATRIX DENY (%s) %s %s: got %d, want 403/404 (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
				}
				continue
			}
			if code == http.StatusUnauthorized || code == http.StatusForbidden || code >= 500 {
				t.Errorf("LEGACY MATRIX ALLOW (%s) %s %s: got %d (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
			}
		}
	}

	// Verify platform_admin without environment binding CANNOT read/write environment business routes.
	pAdmin := actors[2].cookie
	for _, envRoute := range []string{
		"/api/v1/environments/main/overview",
		"/api/v1/environments/main/releases",
		"/api/v1/environments/main/inventory",
		"/api/v1/environments/main/audit",
	} {
		identityRequest(t, h, "GET", envRoute, nil, pAdmin, http.StatusNotFound, nil)
	}

	t.Logf("Verified %d declared /api/v1 routes across %d actors (%d real HTTP matrix checks)", checkedRoutes, len(actors), checkedRoutes*len(actors))
}

func TestIAMCustomRolesGroupsBindingsAndNarrowingPolicies(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "rbac-admin-password-01"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "rbac-admin-password-01",
	}, nil, 200, nil))

	// 1. Permission catalog returns all 77 code-defined permissions.
	var permResp struct {
		Items []iam.PermissionDefinition `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/system/permissions", nil, adminCookie, 200, &permResp)
	if len(permResp.Items) != 77 {
		t.Fatalf("expected 77 permissions, got %d", len(permResp.Items))
	}

	// 2. Built-in roles are immutable; cloning into custom role works; unknown permissions rejected.
	opRoleDef, _ := iam.BuiltinRoleByCode(iam.RoleEnvOperator)
	identityRequest(t, h, "PUT", "/api/v1/system/roles/"+opRoleDef.ID, map[string]any{
		"name": "改名", "permissions": []string{iam.PermReleaseRead},
	}, adminCookie, 403, nil)
	identityRequest(t, h, "DELETE", "/api/v1/system/roles/"+opRoleDef.ID, nil, adminCookie, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/system/roles", map[string]any{
		"code": "bad_role", "name": "非法权限", "scopeType": "environment", "permissions": []string{"fake.perm:write"},
	}, adminCookie, 422, nil)

	var customRole iam.RoleView
	identityRequest(t, h, "POST", "/api/v1/system/roles", map[string]any{
		"code":        "release_auditor_custom",
		"name":        "自定义审计员",
		"scopeType":   "environment",
		"cloneFrom":   iam.RoleEnvViewer,
		"permissions": []string{iam.PermReleaseRead, iam.PermAuditLogRead},
	}, adminCookie, 201, &customRole)
	if customRole.Builtin || len(customRole.Permissions) != 2 {
		t.Fatalf("unexpected custom role: %+v", customRole)
	}

	// 3. Provision users: groupMember (bound ONLY via user group), appOperator (application-scope), secondAdmin.
	provision := func(username string) (string, *http.Cookie) {
		var created struct {
			Account struct{ ID string }
			Code    string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": false,
		}, adminCookie, 201, &created)
		pass := "UserPass123!" + username
		identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
			"code": created.Code, "password": pass,
		}, nil, 200, nil)
		c := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
		return created.Account.ID, c
	}

	grpUserID, grpUserCookie := provision("iam-grp-user")
	opUserID, opUserCookie := provision("iam-op-user")
	envAdmin2ID, envAdmin2Cookie := provision("iam-env-admin2")

	// Create group + add grpUser + bind group to customRole on main.
	var grp iam.GroupView
	identityRequest(t, h, "POST", "/api/v1/system/groups", map[string]any{
		"name": "审计观察组", "memberIds": []string{grpUserID},
	}, adminCookie, 201, &grp)
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "group",
		"subjectId":   grp.ID,
		"role":        customRole.Code,
		"scopeType":   "environment",
	}, adminCookie, 201, nil)

	// grpUser sees main in /api/v1/environments, can read releases & audit, CANNOT execute releases.
	var envs []environmentView
	identityRequest(t, h, "GET", "/api/v1/environments", nil, grpUserCookie, 200, &envs)
	if len(envs) != 1 || envs[0].ID != "main" {
		t.Fatalf("group-bound user should see main environment, got %+v", envs)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit", nil, grpUserCookie, 200, nil)
	identityRequest(t, h, "GET", "/api/v1/environments/main/releases", nil, grpUserCookie, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{}, grpUserCookie, 403, nil)

	// 4. Bind opUser as env_operator and envAdmin2 as env_admin on main.
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "user", "subjectId": opUserID, "role": iam.RoleEnvOperator, "scopeType": "environment",
	}, adminCookie, 201, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "user", "subjectId": envAdmin2ID, "role": iam.RoleEnvAdmin, "scopeType": "environment",
	}, adminCookie, 201, nil)

	// Application-scope binding: bind grpUser with env_operator ONLY on app "app-alpha".
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "user",
		"subjectId":   grpUserID,
		"role":        iam.RoleEnvOperator,
		"scopeType":   iam.ScopeApplication,
		"scopeId":     "app-alpha",
	}, adminCookie, 201, nil)
	// Restrict app-alpha and app-beta via IAM Evaluate: grpUser allowed on app-alpha, denied on app-beta.
	decAlpha, err := iam.Evaluate(context.Background(), db, iam.AuthzRequest{
		SubjectType: iam.SubjectUser, SubjectID: grpUserID,
		Permission: iam.PermReleaseExecute, ScopeType: iam.ScopeApplication,
		EnvID: "main", AppID: "app-alpha",
	})
	if err != nil || !decAlpha.Allowed {
		t.Fatalf("expected application-scope binding to allow app-alpha, got dec=%+v err=%v", decAlpha, err)
	}
	decBeta, err := iam.Evaluate(context.Background(), db, iam.AuthzRequest{
		SubjectType: iam.SubjectUser, SubjectID: grpUserID,
		Permission: iam.PermReleaseExecute, ScopeType: iam.ScopeApplication,
		EnvID: "main", AppID: "app-beta",
	})
	if err != nil || decBeta.Allowed {
		t.Fatalf("expected application-scope binding to deny app-beta, got dec=%+v err=%v", decBeta, err)
	}

	// 5. Narrowing policy: deny release.release:execute for env_operator; env_admin is EXEMPT!
	var pol iam.PolicyView
	identityRequest(t, h, "POST", "/api/v1/environments/main/policies", map[string]any{
		"name":            "禁止操作员直接发布",
		"subjectType":     "role",
		"subjectId":       iam.RoleEnvOperator,
		"denyPermissions": []string{iam.PermReleaseExecute},
		"enabled":         true,
	}, adminCookie, 201, &pol)

	// opUser is denied with 403 mentioning narrowing policy; envAdmin2 is exempt (reaches validation 422, not 403!).
	var deniedBody map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{}, opUserCookie, 403, &deniedBody)
	if !strings.Contains(deniedBody["error"].(string), "禁止操作员直接发布") {
		t.Fatalf("expected narrowing policy name in error, got %v", deniedBody)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/environments/main/releases", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(envAdmin2Cookie)
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("env_admin must be exempt from narrowing policies, got 403: %s", rec.Body.String())
	}

	// Delete policy and verify opUser is no longer blocked by policy (reaches handler validation, not 403).
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/policies/"+pol.ID, nil, adminCookie, 200, nil)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("POST", "/api/v1/environments/main/releases", strings.NewReader(`{}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.AddCookie(opUserCookie)
	h.ServeHTTP(rec2, req2)
	if rec2.Code == http.StatusForbidden {
		t.Fatalf("after removing policy, opUser should not get 403, got %s", rec2.Body.String())
	}

	// 6. Separation of duties: applicant cannot approve own high-risk request (409), peer env_admin CAN (200).
	identityRequest(t, h, "PUT", "/api/v1/environments/main/operation-risk/policy/basicom.runscript", map[string]any{
		"enabled": true,
	}, adminCookie, 200, nil)
	var riskOrder struct {
		ProcessNumber string `json:"processNumber"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/operation-risk", map[string]any{
		"operation": "basicom.runscript", "resource": "host-1", "reason": "职责分离验收",
	}, adminCookie, 201, &riskOrder)
	// Self-approval blocked by SoD (409).
	identityRequest(t, h, "POST", "/api/v1/environments/main/operation-risk/"+riskOrder.ProcessNumber+"/decision", map[string]any{
		"status": "approved", "reason": "自行审批应被拒绝",
	}, adminCookie, 409, nil)
	// Peer env_admin succeeds (200).
	identityRequest(t, h, "POST", "/api/v1/environments/main/operation-risk/"+riskOrder.ProcessNumber+"/decision", map[string]any{
		"status": "approved", "reason": "复核通过",
	}, envAdmin2Cookie, 200, nil)
}

func TestIAMCMDBResourceScopeAndMigration(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "cmdb-iam-password-01"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "cmdb-iam-password-01",
	}, nil, 200, nil))

	// 1. Legacy CMDB instance role endpoint is retired (ISS-17).
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/cmdb/api/authority/role", nil, adminCookie, 404, nil)
	identityRequest(t, h, "PUT", httpx.LegacyPrefix+"/cmdb/api/authority/role/updatePerm", map[string]any{}, adminCookie, 404, nil)

	// 2. Create two CMDB models: model_alpha and model_beta.
	for _, m := range []struct{ id, name string }{{"model_alpha", "核心应用实例"}, {"model_beta", "受限存储实例"}} {
		var out map[string]any
		identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/model", map[string]any{
			"uniqueId": m.id, "modelName": m.name, "appid": "main", "scope": 1,
		}, adminCookie, 200, &out)
		if out["ret"] != float64(0) {
			t.Fatalf("create model %s failed: %v", m.id, out)
		}
	}

	// 3. Provision a user with ZERO environment-wide operator rights; migrate a legacy cmdb_role granting model_alpha.
	var created struct {
		Account struct{ ID string }
		Code    string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "res-editor", "name": "资源编辑员", "isAdmin": false,
	}, adminCookie, 201, &created)
	identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
		"code": created.Code, "password": "ResEditorPass!01",
	}, nil, 200, nil)
	resCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "res-editor", "password": "ResEditorPass!01",
	}, nil, 200, nil))

	// Seed a legacy cmdb_role payload and run MigrateCMDBRolesToResourceBindingsTx.
	legacyRoleDoc, _ := json.Marshal(map[string]any{
		"id":            "legacy-role-1",
		"enabled":       "1",
		"roleCode":      "alphaEditors",
		"w3AccountList": []string{"res-editor"},
		"modelConfig": []any{map[string]any{
			"uniqueId": "g_alpha",
			"modelPermList": []any{map[string]any{
				"uniqueId":   "model_alpha",
				"operations": []string{"save", "update", "delete"},
			}},
		}},
	})
	envDB := mainEnvDB(t, s)
	if _, err := envDB.Exec(`INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_role','legacy-role-1',$1)`, legacyRoleDoc); err != nil {
		t.Fatal(err)
	}
	tx, err := envDB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := iam.MigrateCMDBRolesToResourceBindingsTx(context.Background(), tx, "main", "system")
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if migrated != 1 {
		t.Fatalf("expected 1 migrated resource binding, got %d", migrated)
	}

	// 4. Verify res-editor CAN create instance of model_alpha and is DENIED on model_beta!
	var alphaResp map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/modelinstance", map[string]any{
		"model_id": "model_alpha", "account_id": "acct-1", "obj_name": "允许写入", "association_type": "bound",
	}, resCookie, 200, &alphaResp)
	if alphaResp["ret"] != float64(0) {
		t.Fatalf("expected model_alpha write to succeed via IAM resource binding, got %v", alphaResp)
	}

	var betaResp map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/cmdb/api/modelinstance", map[string]any{
		"model_id": "model_beta", "account_id": "acct-2", "obj_name": "越权写入", "association_type": "bound",
	}, resCookie, 200, &betaResp)
	if betaResp["status"] != float64(400) || betaResp["msg"] != "暂无修改权限!" {
		t.Fatalf("expected model_beta write to be denied by IAM resource scope, got %v", betaResp)
	}
}

func TestIAMNavigationAndMenuManagementNoVisibility(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "menu-iam-password-01"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "menu-iam-password-01",
	}, nil, 200, nil))

	// 1. Legacy menu visibility-options endpoint is retired (ISS-18): 401 unauth, 404 when authenticated.
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/menu/visibility-options", nil, nil, 401, nil)
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/menu/visibility-options", nil, adminCookie, 404, nil)

	// 2. GET /api/v1/system/menus returns 54 canonical items (12 top-level + 42 second-level), no visibility field.
	var menuResp struct {
		Items []iam.SystemMenuSettingView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/system/menus", nil, adminCookie, 200, &menuResp)
	if len(menuResp.Items) != 54 {
		t.Fatalf("expected 54 canonical menu items (12+42), got %d", len(menuResp.Items))
	}

	// 3. PUT /api/v1/system/menus strictly rejects visibility/permission fields (ISS-18).
	identityRequest(t, h, "PUT", "/api/v1/system/menus", map[string]any{
		"items": []map[string]any{{
			"key": "overview", "displayName": "运维总览", "enabled": true, "showOrder": 10, "visibility": "admin",
		}},
	}, adminCookie, 400, nil)
	identityRequest(t, h, "PUT", "/api/v1/system/menus", map[string]any{
		"items": []map[string]any{{
			"key": "overview", "displayName": "运维总览", "enabled": true, "showOrder": 10, "permission": "common.admin",
		}},
	}, adminCookie, 400, nil)

	// 4. Valid menu update adjusts displayName / enabled / showOrder and reflects in /api/v1/me/navigation.
	identityRequest(t, h, "PUT", "/api/v1/system/menus", map[string]any{
		"items": []map[string]any{
			{"key": "audit", "displayName": "合规审计", "enabled": true, "showOrder": 5},
			{"key": "observe.metrics", "displayName": "运行指标", "enabled": false, "showOrder": 20},
		},
	}, adminCookie, 200, nil)

	var navResp struct {
		Items []iam.NavigationNode `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, adminCookie, 200, &navResp)
	if len(navResp.Items) != 12 {
		t.Fatalf("expected 12 groups for initial admin (platform_admin + env_admin), got %d", len(navResp.Items))
	}
	if navResp.Items[0].Key != "audit" || navResp.Items[0].Name != "合规审计" {
		t.Fatalf("expected reordered & renamed audit menu first, got %+v", navResp.Items[0])
	}
	for _, g := range navResp.Items {
		if g.Key == "observe" {
			for _, c := range g.Children {
				if c.Key == "observe.metrics" {
					t.Fatal("disabled menu observe.metrics should be omitted from navigation")
				}
			}
		}
	}

	// 5. Provision viewer and auditor: viewer must NOT see audit menu, auditor MUST see audit menu.
	provisionRole := func(username, roleCode string) *http.Cookie {
		var created struct {
			Account struct{ ID string }
			Code    string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": false,
		}, adminCookie, 201, &created)
		pass := "NavPass123!" + username
		identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
			"code": created.Code, "password": pass,
		}, nil, 200, nil)
		identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
			"subjectType": "user", "subjectId": created.Account.ID, "role": roleCode, "scopeType": "environment",
		}, adminCookie, 201, nil)
		return identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
	}
	viewerCookie := provisionRole("nav-viewer", iam.RoleEnvViewer)
	auditorCookie := provisionRole("nav-auditor", iam.RoleEnvAuditor)

	hasKey := func(groups []iam.NavigationNode, key string) bool {
		for _, g := range groups {
			if g.Key == key {
				return true
			}
		}
		return false
	}

	var viewerNav, auditorNav struct {
		Items []iam.NavigationNode `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, viewerCookie, 200, &viewerNav)
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, auditorCookie, 200, &auditorNav)
	if hasKey(viewerNav.Items, "audit") || hasKey(viewerNav.Items, "system") {
		t.Fatalf("viewer must not see audit or system menus: %+v", viewerNav.Items)
	}
	if !hasKey(auditorNav.Items, "audit") || hasKey(auditorNav.Items, "system") {
		t.Fatalf("auditor must see audit menu and not system menu: %+v", auditorNav.Items)
	}
}
