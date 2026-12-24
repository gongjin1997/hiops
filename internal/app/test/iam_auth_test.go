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
	"hiops/internal/testkit/previoushttp"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	iammenu "hiops/internal/iam/menu"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/ops"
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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	// --- from auth_security_test.go ---
	"hiops/internal/delivery/wire"
	"hiops/internal/iam/menu"
	iamtoken "hiops/internal/iam/token"
	"hiops/internal/iam/totp"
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

	// 2. First login with a platform-issued temporary password (docs/design/页面设计.md 7.9, 7.17; P5-20 item 2):
	// the administrator never chooses the password, the temporary one is returned once and is valid
	// for 24 hours, and business APIs stay blocked until it is changed. Activation codes are gone.
	// Activation endpoint is completely absent from OpenAPI as well as runtime routes (P5-20 #2).
	openapiDoc := app.CollectOpenAPIDocument()
	for _, retiredPath := range []string{"/account/activate", "/api/v1/account/activate"} {
		if _, exists := openapiDoc.Paths[retiredPath]; exists {
			t.Fatalf("retired activation route %s must not be registered in OpenAPI", retiredPath)
		}
	}
	identityRequest(t, h, "POST", "/api/v1/account/activate", map[string]string{
		"code": strings.Repeat("a", 64), "password": "Whatever-Pass!2026",
	}, nil, 404, nil)
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "first-user", "name": "首次改密用户", "initialPassword": "FirstPass!2026",
	}, adminCookie, 400, nil)
	var firstUser struct {
		Account           struct{ ID string }
		TemporaryPassword string
		ExpiresAt         time.Time
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "first-user", "name": "首次改密用户",
	}, adminCookie, 201, &firstUser)
	if !iam.ValidPasswordPolicy(firstUser.TemporaryPassword) {
		t.Fatalf("temporary password does not satisfy the password policy: %d chars", len(firstUser.TemporaryPassword))
	}
	if left := time.Until(firstUser.ExpiresAt); left < 23*time.Hour || left > 25*time.Hour {
		t.Fatalf("temporary password should be valid for 24 hours, got %s", left)
	}
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+firstUser.Account.ID, map[string]any{
		"level": "read",
	}, adminCookie, 200, nil)

	var firstLogin struct {
		MustChangePassword bool `json:"mustChangePassword"`
	}
	firstRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "first-user", "password": firstUser.TemporaryPassword,
	}, nil, 200, &firstLogin)
	if !firstLogin.MustChangePassword {
		t.Fatal("expected mustChangePassword=true after signing in with a temporary password")
	}
	firstCookie := identityCookie(firstRec)
	// First login with temporary password blocks business, token, MFA and session APIs, allowing only password change and logout!
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, firstCookie, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/me/tokens", map[string]any{"name": "blocked-pat"}, firstCookie, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/me/mfa/setup", nil, firstCookie, 403, nil)
	identityRequest(t, h, "GET", "/api/v1/me/sessions", nil, firstCookie, 403, nil)
	// Logout MUST succeed during forced password change and invalidate the session.
	identityRequest(t, h, "POST", "/api/v1/logout", nil, firstCookie, 200, nil)
	identityRequest(t, h, "GET", "/api/v1/me", nil, firstCookie, 401, nil)
	// Sign back in with the still-valid temporary password to continue the password-change flow.
	firstRec = identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "first-user", "password": firstUser.TemporaryPassword,
	}, nil, 200, &firstLogin)
	if !firstLogin.MustChangePassword {
		t.Fatal("expected mustChangePassword=true after re-signing in with temporary password")
	}
	firstCookie = identityCookie(firstRec)

	// An expired temporary password cannot be used to sign in; the administrator issues a new one.
	var expiredUser struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "expired-user", "name": "临时密码过期",
	}, adminCookie, 201, &expiredUser)
	if _, err := db.Exec(`UPDATE iam_users SET temp_password_expires_at=now()-interval '1 minute' WHERE id=$1`, expiredUser.Account.ID); err != nil {
		t.Fatal(err)
	}
	// These sign-ins come from their own address so they do not use up the per-address login
	// limit that the password-history steps below rely on.
	loginFrom := func(user, pass string, want int) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"username": user, "password": pass})
		req := httptest.NewRequest("POST", "/api/v1/login", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.251:41000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("login %s got HTTP %d, want %d: %s", user, w.Code, want, w.Body.String())
		}
		return w
	}
	var expired struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(loginFrom("expired-user", expiredUser.TemporaryPassword, 401).Body.Bytes(), &expired); err != nil || expired.Error.Code != "temporary_password_expired" {
		t.Fatalf("expired temporary password: error code %q (%v)", expired.Error.Code, err)
	}
	var reissued struct{ TemporaryPassword string }
	identityRequest(t, h, "POST", "/api/v1/accounts/"+expiredUser.Account.ID+"/credential", nil, adminCookie, 200, &reissued)
	if reissued.TemporaryPassword == "" || reissued.TemporaryPassword == expiredUser.TemporaryPassword {
		t.Fatal("reset must issue a new temporary password")
	}
	loginFrom("expired-user", expiredUser.TemporaryPassword, 401)
	loginFrom("expired-user", reissued.TemporaryPassword, 200)
	// The server-side recovery command replaces a lapsed temporary password too: the
	// password it prints must sign in even though the old expiry has passed.
	if _, err := db.Exec(`UPDATE iam_users SET temp_password_expires_at=now()-interval '1 minute' WHERE id=$1`, expiredUser.Account.ID); err != nil {
		t.Fatal(err)
	}
	cliReset, err := iam.AdminResetPassword(context.Background(), db, "expired-user")
	if err != nil {
		t.Fatal(err)
	}
	var cliLogin struct {
		MustChangePassword bool `json:"mustChangePassword"`
	}
	if err := json.Unmarshal(loginFrom("expired-user", cliReset.Password, 200).Body.Bytes(), &cliLogin); err != nil || !cliLogin.MustChangePassword {
		t.Fatalf("password from hiops admin reset-password must sign in and require a change: %+v (%v)", cliLogin, err)
	}

	// 3. Password history (last 5 rejected, 6th allowed).
	passwords := []string{
		firstUser.TemporaryPassword,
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
		Account           struct{ ID string }
		TemporaryPassword string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "lock-target", "name": "锁定目标",
	}, adminCookie, 201, &created)
	setFirstPassword(t, h, "lock-target", created.TemporaryPassword, "LockTarget!2026")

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
		Delivery:      wire.Options{CredentialKey: strings.Repeat("6a", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "MFAAdmin-Pass!2026",
	}, nil, 200, nil))

	var u struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "mfa-user", "name": "双因素用户",
	}, adminCookie, 201, &u)
	setFirstPassword(t, h, "mfa-user", u.TemporaryPassword, "MFAUserPass!2026")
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
	totpPrev, err := totp.ComputeTOTPAt(setup.Secret, now.Add(-30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	totpNow, err := totp.ComputeTOTPAt(setup.Secret, now)
	if err != nil {
		t.Fatal(err)
	}
	totpNext, err := totp.ComputeTOTPAt(setup.Secret, now.Add(30*time.Second))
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
	var lockTarget struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "mfa-lock-user", "name": "双因素锁定用户",
	}, adminCookie, 201, &lockTarget)
	setFirstPassword(t, h, "mfa-lock-user", lockTarget.TemporaryPassword, "MFALockPass!2026")
	lockUserCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-lock-user", "password": "MFALockPass!2026",
	}, nil, 200, nil))
	var lockSetup struct{ Secret string }
	identityRequest(t, h, "POST", "/api/v1/me/mfa/setup", nil, lockUserCookie, 200, &lockSetup)
	lockCodePrev, _ := totp.ComputeTOTPAt(lockSetup.Secret, time.Now().Add(-30*time.Second))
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

	// 3. 任务书 2.2 / Z3：双因素由用户自选开启，平台不强制拦截管理员；平台管理员仍可自行绑定与停用 MFA。
	identityRequest(t, h, "PUT", "/api/v1/system/auth/settings", map[string]any{
		"enforceAdminMfa": true,
	}, adminCookie, 200, nil)
	identityRequest(t, h, "GET", "/api/v1/accounts", nil, adminCookie, 200, nil)
	var adminSetup struct{ Secret string }
	identityRequest(t, h, "POST", "/api/v1/me/mfa/setup", nil, adminCookie, 200, &adminSetup)
	adminCode, _ := totp.ComputeTOTPAt(adminSetup.Secret, time.Now())
	var adminEnabled struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/mfa/enable", map[string]string{"code": adminCode}, adminCookie, 200, &adminEnabled)
	identityRequest(t, h, "GET", "/api/v1/accounts", nil, adminCookie, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/me/mfa/disable", map[string]string{
		"password": "MFAAdmin-Pass!2026", "recoveryCode": adminEnabled.RecoveryCodes[0],
	}, adminCookie, 200, nil)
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
			if c.Name == httpx.CSRFCookieName {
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
	createUserReq, _ := http.NewRequest("POST", srv.URL+"/api/v1/accounts", strings.NewReader(`{"username":"sess-user","name":"会话用户"}`))
	createUserReq.Header.Set("Content-Type", "application/json")
	createUserReq.Header.Set("X-CSRF-Token", adminCSRF.Value)
	createUserReq.AddCookie(adminSess)
	createUserReq.AddCookie(adminCSRF)
	cResp, err := http.DefaultClient.Do(createUserReq)
	if err != nil || cResp.StatusCode != 201 {
		t.Fatalf("create sess-user failed: err=%v status=%v", err, cResp.StatusCode)
	}
	var createdUser struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	_ = json.NewDecoder(cResp.Body).Decode(&createdUser)
	cResp.Body.Close()
	setFirstPassword(t, s.Handler(nil), "sess-user", createdUser.TemporaryPassword, "SessUserPass!2026")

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

	// 4. Environment membership level change revokes OTHER sessions (keeping only the latest active session).
	// Z7: retired /bindings route returns 404.
	retiredBindReq, _ := http.NewRequest("POST", srv.URL+"/api/v1/environments/main/bindings", strings.NewReader(`{"subjectType":"user","subjectId":"`+createdUser.Account.ID+`","role":"env_viewer","scopeType":"environment"}`))
	retiredBindReq.Header.Set("Content-Type", "application/json")
	retiredBindReq.Header.Set("X-CSRF-Token", adminCSRF.Value)
	retiredBindReq.AddCookie(adminSess)
	retiredBindReq.AddCookie(adminCSRF)
	rbResp, err := http.DefaultClient.Do(retiredBindReq)
	if err != nil {
		t.Fatal(err)
	}
	rbResp.Body.Close()
	if rbResp.StatusCode != 404 {
		t.Fatalf("retired /bindings route: got %d, want 404", rbResp.StatusCode)
	}
	for _, lv := range []string{"read", "operate"} {
		memReq, _ := http.NewRequest("PUT", srv.URL+"/api/v1/system/environments/main/members/"+createdUser.Account.ID, strings.NewReader(`{"level":"`+lv+`"}`))
		memReq.Header.Set("Content-Type", "application/json")
		memReq.Header.Set("X-CSRF-Token", adminCSRF.Value)
		memReq.AddCookie(adminSess)
		memReq.AddCookie(adminCSRF)
		mResp, err := http.DefaultClient.Do(memReq)
		if err != nil {
			t.Fatal(err)
		}
		mResp.Body.Close()
		if mResp.StatusCode != 200 {
			t.Fatalf("member set %s failed: got %d, want 200", lv, mResp.StatusCode)
		}
	}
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
		Delivery:      wire.Options{CredentialKey: strings.Repeat("6b", 32)},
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

	// Admin configures OIDC (Z7: group and binding endpoints are retired and return 404).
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
	doAdmin("POST", "/api/v1/system/groups", map[string]any{"name": "运维操作组"}, 404)
	doAdmin("POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "group", "subjectId": "grp-retired", "role": perm.RoleEnvOperator, "scopeType": "environment",
	}, 404)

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
	// Verify JIT auto-provisioned user has default read level in main (group bindings no longer escalate under Z3).
	readResp, err := browser.Get(appSrv.URL + "/api/v1/environments/main/configs")
	if err != nil {
		t.Fatal(err)
	}
	readResp.Body.Close()
	if readResp.StatusCode != 200 {
		t.Fatalf("expected OIDC auto-provisioned user to read configs (200), got %d", readResp.StatusCode)
	}
	cfgReq, _ := http.NewRequest("POST", appSrv.URL+"/api/v1/environments/main/configs", strings.NewReader(`{"name":"sso-cfg","environment":"staging","content":"ok"}`))
	cfgReq.Header.Set("Content-Type", "application/json")
	attachTestCSRF(browser, cfgReq)
	cfgResp, err := browser.Do(cfgReq)
	if err != nil {
		t.Fatal(err)
	}
	cfgResp.Body.Close()
	if cfgResp.StatusCode != 403 {
		t.Fatalf("expected OIDC default read-only user write denied (403) without group escalation, got %d", cfgResp.StatusCode)
	}
}

func TestAuthLDAPSSOWithLocalMockServer(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "LDAPAdmin-Pass!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("6c", 32)},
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
	// Z7: group and binding endpoints are retired (404); LDAP JIT grants default read level in main.
	doAdmin("POST", "/api/v1/system/groups", map[string]any{"name": "LDAP审计组"}, 404)
	doAdmin("POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "group", "subjectId": "grp-retired", "role": perm.RoleEnvAuditor, "scopeType": "environment",
	}, 404)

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
	// Z3: auto-provisioned LDAP user gets default read level in main; group bindings/env_auditor no longer grant audit.log:read.
	relResp, err := userClient.Get(appSrv.URL + "/api/v1/environments/main/releases")
	if err != nil {
		t.Fatal(err)
	}
	relResp.Body.Close()
	if relResp.StatusCode != 200 {
		t.Fatalf("expected LDAP auto-provisioned user to read releases (200), got %d", relResp.StatusCode)
	}
	auditResp, err := userClient.Get(appSrv.URL + "/api/v1/environments/main/audit")
	if err != nil {
		t.Fatal(err)
	}
	auditResp.Body.Close()
	if auditResp.StatusCode != 403 {
		t.Fatalf("expected LDAP default read-only user audit denied (403) under Z3, got %d", auditResp.StatusCode)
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
	identityRequest(t, h, "GET", httpx.APIV1Prefix+"/bootstrap", nil, nil, 200, &bootstrap)
	if bootstrap["user"] != nil || bootstrap["version"] == "" {
		t.Fatalf("unexpected anonymous bootstrap: %v", bootstrap)
	}
	if _, ok := bootstrap["buildTime"]; !ok {
		t.Fatalf("anonymous bootstrap missing buildTime: %v", bootstrap)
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
	identityRequest(t, h, "GET", httpx.APIV1Prefix+"/environments/main/nodes", nil, nil, 401, nil)
	identityRequest(t, h, "POST", httpx.APIV1Prefix+"/login", map[string]string{"username": "demo", "password": password}, nil, 401, nil)
	login := identityRequest(t, h, "POST", httpx.APIV1Prefix+"/login", map[string]string{"username": "admin", "password": password}, nil, 200, nil)
	identityRequest(t, h, "GET", httpx.APIV1Prefix+"/environments/main/nodes", nil, login.Result().Cookies()[0], 200, nil)
	identityRequest(t, h, "GET", httpx.APIV1Prefix+"/environments/demo/nodes", nil, login.Result().Cookies()[0], 404, nil)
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
		identityRequest(t, h, "GET", httpx.APIV1Prefix+"/session", nil, &http.Cookie{Name: sessionCookieName, Value: token}, 401, nil)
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
		r := identityRequest(t, h, "POST", httpx.APIV1Prefix+"/login", map[string]string{"username": username, "password": password}, nil, 200, nil)
		cookies := r.Result().Cookies()
		if len(cookies) != 2 || cookies[0].Name != sessionCookieName || !cookies[0].Secure || !cookies[0].HttpOnly ||
			cookies[1].Name != httpx.CSRFCookieName || !cookies[1].Secure || cookies[1].HttpOnly {
			t.Fatalf("missing local secure session+csrf cookies: %+v", cookies)
		}
		return cookies[0]
	}
	admin := login("admin", adminPass)
	identityRequest(t, h, "GET", httpx.APIV1Prefix+"/session", nil, &http.Cookie{Name: "relay_session", Value: admin.Value}, 401, nil)
	var credential accountCredential
	identityRequest(t, h, "POST", httpx.APIV1Prefix+"/accounts/external-actor/credential", nil, admin, 200, &credential)
	if credential.Account.ID != "external-actor" || credential.Account.CredentialType != "local" || credential.Account.Status != "active" || credential.TemporaryPassword == "" {
		t.Fatalf("unexpected recovery account: %+v", credential.Account)
	}
	const password = "Former-External-Actor-01"
	setFirstPassword(t, h, "sso-old-account", credential.TemporaryPassword, password)
	local := login("sso-old-account", password)
	var projects []environmentView
	identityRequest(t, h, "GET", httpx.APIV1Prefix+"/environments", nil, local, 200, &projects)
	if len(projects) != 1 || projects[0].ID != "main" || projects[0].Role != "operator" {
		t.Fatalf("recovered account lost its project role: %+v", projects)
	}
	s, err = New(ctx, db, Options{SecureCookie: true})
	if err != nil {
		t.Fatal(err)
	}
	h = s.Handler(http.NotFoundHandler())
	identityRequest(t, h, "GET", httpx.APIV1Prefix+"/session", nil, local, 200, nil)
}

func TestSystemMemberLevelRecoveryPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	env := createProjectionEnvironment(t, h, admin, "成员级别验收")
	target := grantProjectionUser(t, h, admin, env, "level-member", "viewer")
	manager := grantProjectionUser(t, h, admin, env, "level-manager", "admin")
	editor := loginProjectionUser(t, h, manager.Username)
	user := loginProjectionUser(t, h, target.Username)
	members := "/api/v1/system/environments/" + env + "/members"
	path := members + "/" + target.ID
	const catalog = "/api/v1/system/permissions"
	var guide iam.PermissionCatalog
	identityRequest(t, h, "GET", catalog, nil, admin, 200, &guide)
	identityRequest(t, h, "GET", catalog, nil, editor, 403, nil)
	if len(guide.Items) == 0 {
		t.Fatal("missing level guide")
	}
	check := func(level string) {
		t.Helper()
		var got struct {
			Level                               string
			EnvPermissions, PlatformPermissions []string
		}
		identityRequest(t, h, "GET", "/api/v1/me/permissions?environment="+env, nil, user, 200, &got)
		if got.Level != level || len(got.PlatformPermissions) != 0 {
			t.Fatalf("wanted %q, got %q", level, got.Level)
		}
		order := map[string]int{"read": 1, "operate": 2, "manage": 3}
		for _, p := range guide.Items {
			if p.ScopeType != perm.ScopeEnvironment {
				continue
			}
			expected := order[p.Level] > 0 && order[p.Level] <= order[level]
			if slices.Contains(got.EnvPermissions, p.Code) != expected {
				t.Fatalf("guide mismatch for %s at %q", p.Code, level)
			}
		}
		status := 404
		if level == "manage" {
			status = 200
		}
		identityRequest(t, h, "GET", members, nil, user, status, nil)
		identityRequest(t, h, "GET", catalog, nil, user, 403, nil)
		var saved []environmentMember
		identityRequest(t, h, "GET", members, nil, editor, 200, &saved)
		found := slices.IndexFunc(saved, func(m environmentMember) bool { return m.ID == target.ID })
		if (found >= 0) != (level != "") || found >= 0 && saved[found].Level != level {
			t.Fatalf("member list mismatch for %q", level)
		}
	}
	set := func(level string) {
		t.Helper()
		var saved environmentMember
		identityRequest(t, h, "PUT", path, map[string]string{"level": level}, editor, 200, &saved)
		if saved.ID != target.ID || saved.Level != level {
			t.Fatal("wrong member or level returned")
		}
		check(level)
	}
	check("read")
	set("operate")
	// An interrupted write must not change the persisted level or leave a success event.
	req := httptest.NewRequest("PUT", path, strings.NewReader(`{"level":"man`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(editor)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("interrupted write returned %d", rec.Code)
	}
	check("operate")
	set("manage")
	identityRequest(t, h, "PUT", path, map[string]string{"level": "read"}, user, 409, nil)
	check("manage")
	set("read")
	identityRequest(t, h, "DELETE", path, nil, editor, 200, nil)
	check("")
	set("operate")
	set("operate")
	user = loginProjectionUser(t, h, target.Username)
	check("operate")
	var changes int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND actor_id=$2 AND action IN ('environment.member.set','environment.member.remove')`, env, manager.ID).Scan(&changes); err != nil || changes != 5 {
		t.Fatalf("expected five effective changes, got %d (%v)", changes, err)
	}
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
	s, err := New(context.Background(), db, Options{AdminPassword: "test-admin-129837465", EnvironmentDSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler(http.NotFoundHandler()))
	defer srv.Close()
	client := func() *http.Client { j, _ := cookiejar.New(nil); return &http.Client{Jar: j, Timeout: 8 * time.Second} }
	do := func(c *http.Client, method, path string, body any, want int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, srv.URL+httpx.APIV1Prefix+path, bytes.NewReader(raw))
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
	}, func(username, temporary, password string) {
		first := client()
		do(first, "POST", "/login", map[string]string{"username": username, "password": temporary}, 200)
		do(first, "POST", "/me/password", map[string]string{"current": temporary, "new": password}, 200)
	}, "main", "reader", "Reader", "reader-test-1298374", "viewer")
	readerRolePath := "/system/environments/main/members/" + readerID
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(b, "GET", "/environments/main/configs", nil, 200)
	do(b, "POST", "/environments/main/configs", map[string]string{}, 403)
	do(b, "GET", fmt.Sprintf("/environments/%s/configs", newP), nil, 404)
	do(a, "PATCH", "/accounts/"+readerID, map[string]bool{"isAdmin": true}, 200)
	do(b, "GET", "/accounts", nil, 200)
	// Z3: platform admin has access to all environments without needing an iam_memberships row.
	do(b, "GET", fmt.Sprintf("/environments/%s/configs", newP), nil, 200)
	do(a, "PATCH", "/accounts/"+readerID, map[string]bool{"isAdmin": false}, 200)
	do(b, "GET", "/accounts", nil, 403)
	do(b, "GET", fmt.Sprintf("/environments/%s/configs", newP), nil, 404)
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
	do(b, "POST", "/me/password", map[string]string{"current": "reader-test-1298374", "new": "Reader-Next-Pass-01"}, 200)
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
		return do("POST", httpx.APIV1Prefix+"/login", map[string]string{"username": user, "password": password}, nil)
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
	for _, p := range []string{"/retired-sso/sso/login", "/retired-sso/sso/updateuser", "/retired-sso/sso/checkcode"} {
		w := do("POST", p, map[string]string{"username": "admin", "password": adminPass}, nil)
		if w.Code < 400 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("old login accepted: %s", p)
		}
	}
	read(do("GET", httpx.APIV1Prefix+"/accounts", nil, nil), 401, nil)
	read(do("GET", httpx.LegacyPrefix+"/api/v1/ui/header/user", nil, nil), 404, nil)
	read(do("GET", httpx.LegacyPrefix+"/api/v1/ui/header/user", nil, admin), 404, nil)
	read(do("GET", "/api/v1/me", nil, nil), 401, nil)
	var profile struct {
		User httpx.Actor `json:"user"`
	}
	read(do("GET", "/api/v1/me", nil, admin), 200, &profile)
	if profile.User.ID != "initial-admin" {
		t.Fatal(profile.User.ID)
	}
	type credentialResult struct {
		Account           nativeAccount
		TemporaryPassword string
		ExpiresAt         time.Time
	}
	var first, next credentialResult
	read(do("POST", httpx.APIV1Prefix+"/accounts", map[string]any{"name": "部署人员", "username": "deployer"}, admin), 201, &first)
	path := httpx.APIV1Prefix + "/accounts/" + first.Account.ID
	read(do("POST", path+"/credential", nil, admin), 200, &next)
	if next.TemporaryPassword == "" || next.TemporaryPassword == first.TemporaryPassword || !iam.ValidPasswordPolicy(next.TemporaryPassword) {
		t.Fatal("new credential")
	}
	// Activation codes are gone (P5-20 item 2): nothing is kept besides the password hash.
	var codes int
	if e := db.QueryRow("SELECT count(*) FROM iam_account_credentials WHERE user_id=$1", first.Account.ID).Scan(&codes); e != nil || codes != 0 {
		t.Fatal("activation code stored", codes, e)
	}
	read(do("POST", httpx.LegacyPrefix+"/api/v1/account/activate", map[string]string{"code": strings.Repeat("a", 64), "password": "DeployEnv-91!" + strings.Repeat("部署环境", 19)}, nil), 404, nil)
	read(login("deployer", first.TemporaryPassword), 401, nil)
	password := "DeployEnv-92!" + strings.Repeat("部署环境", 19)
	// Two first sign-ins with the same temporary password race to set the new one: exactly one wins.
	firstSessions := []*http.Cookie{}
	for i := 0; i < 2; i++ {
		l := login("deployer", next.TemporaryPassword)
		var st struct {
			MustChangePassword bool `json:"mustChangePassword"`
		}
		read(l, 200, &st)
		if !st.MustChangePassword {
			t.Fatal("temporary password must force a change")
		}
		firstSessions = append(firstSessions, cookieOf(l))
	}
	var wg sync.WaitGroup
	ch := make(chan int, 2)
	for _, c := range firstSessions {
		wg.Add(1)
		go func(c *http.Cookie) {
			defer wg.Done()
			ch <- do("POST", httpx.APIV1Prefix+"/me/password", map[string]string{"current": next.TemporaryPassword, "new": password}, c).Code
		}(c)
	}
	wg.Wait()
	close(ch)
	counts := map[int]int{}
	for v := range ch {
		counts[v]++
	}
	if counts[200] != 1 || counts[401]+counts[403] != 1 {
		t.Fatal(counts)
	}
	l := login("deployer", password)
	read(l, 200, nil)
	user := cookieOf(l)
	var projects []any
	read(do("GET", httpx.APIV1Prefix+"/environments", nil, user), 200, &projects)
	if len(projects) != 0 {
		t.Fatal("automatic project grant")
	}
	read(do("GET", httpx.APIV1Prefix+"/accounts", nil, user), 403, nil)
	read(do("PATCH", path, map[string]bool{"enabled": false}, admin), 200, nil)
	read(do("GET", httpx.APIV1Prefix+"/session", nil, user), 401, nil)
	read(login("deployer", password), 401, nil)
	read(do("POST", path+"/credential", nil, admin), 409, nil)
	read(do("PATCH", path, map[string]bool{"enabled": true}, admin), 200, nil)
	l = login("deployer", password)
	read(l, 200, nil)
	var reset credentialResult
	read(do("POST", path+"/credential", nil, admin), 200, &reset)
	read(do("GET", httpx.APIV1Prefix+"/session", nil, cookieOf(l)), 401, nil)
	read(login("deployer", password), 401, nil)
	l = login("deployer", reset.TemporaryPassword)
	read(l, 200, nil)
	read(do("POST", httpx.APIV1Prefix+"/me/password", map[string]string{"current": reset.TemporaryPassword, "new": "DeployEnv-93!" + strings.Repeat("部署环境", 19)}, cookieOf(l)), 200, nil)
	read(do("PATCH", httpx.APIV1Prefix+"/accounts/initial-admin", map[string]bool{"enabled": false}, admin), 409, nil)
	read(do("PATCH", httpx.APIV1Prefix+"/accounts/initial-admin", map[string]bool{"isAdmin": false}, admin), 409, nil)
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
			if c.Name == httpx.CSRFCookieName {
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
	var opUser struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	callCookie("POST", "/api/v1/accounts", map[string]any{
		"username": "pat-op", "name": "令牌操作员",
	}, adminSess, adminCSRF, 201, &opUser)
	setFirstPassword(t, h, "pat-op", opUser.TemporaryPassword, "PatOpPass!2026")
	callCookie("PUT", "/api/v1/system/environments/main/members/"+opUser.Account.ID, map[string]string{"role": "operator"}, adminSess, adminCSRF, 200, nil)
	callCookie("PUT", "/api/v1/system/environments/"+env2.ID+"/members/"+opUser.Account.ID, map[string]string{"role": "operator"}, adminSess, adminCSRF, 200, nil)
	opSess, opCSRF := loginWithCSRF("pat-op", "PatOpPass!2026")

	// 1. Expiry mandatory & <= 365 days; personal tokens inherit owner permissions without narrowing (任务书 2.2 / Z3).
	callCookie("POST", "/api/v1/me/tokens", map[string]any{"name": "缺有效期"}, opSess, opCSRF, 422, nil)
	callCookie("POST", "/api/v1/me/tokens", map[string]any{"name": "超一年", "expiresInDays": 366}, opSess, opCSRF, 422, nil)

	// 2. Create PAT inheriting owner's operate permissions across bound environments.
	var pat iamtoken.TokenCreateResponse
	callCookie("POST", "/api/v1/me/tokens", map[string]any{
		"name":          "CI 发布与配置访问令牌",
		"expiresInDays": 30,
	}, opSess, opCSRF, 201, &pat)
	if !strings.HasPrefix(pat.Token, iamtoken.PATTokenPrefix) {
		t.Fatalf("unexpected PAT prefix: %q", pat.Token)
	}

	// Token secret is NEVER returned by list endpoint.
	var listResp struct {
		Items []iamtoken.TokenView `json:"items"`
	}
	callCookie("GET", "/api/v1/me/tokens", nil, opSess, opCSRF, 200, &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].TokenPrefix == "" || strings.Contains(listResp.Items[0].TokenPrefix, pat.Token) {
		t.Fatalf("unexpected token list view: %+v", listResp.Items)
	}

	// 3. Bearer auth works without CSRF header, inherits owner's level across bound envs, cannot access platform routes, tracks last_used_at/last_used_ip + audit!
	callBearer("GET", "/api/v1/environments/main/releases", nil, pat.Token, "10.1.2.3", 200, nil)
	callBearer("GET", "/api/v1/environments/"+env2.ID+"/releases", nil, pat.Token, "10.1.2.3", 200, nil)
	callBearer("GET", "/api/v1/accounts", nil, pat.Token, "10.1.2.3", 403, nil)
	// Write with Bearer works even with StrictCSRF: true!
	callBearer("POST", "/api/v1/environments/main/configs", map[string]any{
		"name": "pat-cfg", "environment": "staging", "content": "ok",
	}, pat.Token, "10.1.2.4", 201, nil)

	callCookie("GET", "/api/v1/me/tokens", nil, opSess, opCSRF, 200, &listResp)
	if listResp.Items[0].LastUsedAt == nil || listResp.Items[0].LastUsedIP != "10.1.2.4" {
		t.Fatalf("expected lastUsedAt and lastUsedIp=10.1.2.4, got %+v", listResp.Items[0])
	}
	var auditCount int
	if err := db.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action IN ('iam.token.first_use','iam.token.source_change')`).Scan(&auditCount); err != nil || auditCount < 2 {
		t.Fatalf("expected first_use and source_change audit events, got count=%d err=%v", auditCount, err)
	}

	// 4. Live owner level sync: downgrading pat-op to read immediately revokes PAT's config.file:write!
	callCookie("PUT", "/api/v1/system/environments/main/members/"+opUser.Account.ID, map[string]string{"level": "read"}, adminSess, adminCSRF, 200, nil)
	callBearer("POST", "/api/v1/environments/main/configs", map[string]any{
		"name": "pat-cfg-denied", "environment": "staging", "content": "no",
	}, pat.Token, "10.1.2.4", 403, nil)
	// Read still works because read member holds release.release:read.
	callBearer("GET", "/api/v1/environments/main/releases", nil, pat.Token, "10.1.2.4", 200, nil)

	// 5. Revocation immediately invalidates the PAT (401).
	callCookie("DELETE", "/api/v1/me/tokens/"+pat.Item.ID, nil, opSess, opCSRF, 200, nil)
	callBearer("GET", "/api/v1/environments/main/releases", nil, pat.Token, "10.1.2.4", 401, nil)
}

func TestServiceAccountsAndConfigReadKeyMigration(t *testing.T) {
	db := openTestDB(t)
	credKey := strings.Repeat("42", 32)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "SAAdmin-Pass!2026",
		StrictCSRF:    true,
		Delivery:      wire.Options{CredentialKey: credKey},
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
		if c.Name == httpx.CSRFCookieName {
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

	// 1. Z7: Service account management routes are retired and return 404.
	doAdmin("GET", "/api/v1/system/service-accounts", nil, 404, nil)
	doAdmin("POST", "/api/v1/system/service-accounts", map[string]any{
		"name": "ci-reader", "description": "历史服务账号",
	}, 404, nil)
	doAdmin("PATCH", "/api/v1/system/service-accounts/sa-retired", map[string]any{"enabled": false}, 404, nil)
	doAdmin("DELETE", "/api/v1/system/service-accounts/sa-retired", nil, 404, nil)
	doAdmin("GET", "/api/v1/system/service-accounts/sa-retired/tokens", nil, 404, nil)
	doAdmin("POST", "/api/v1/system/service-accounts/sa-retired/tokens", map[string]any{
		"name": "ci-token", "expiresInDays": 90,
	}, 404, nil)
	doAdmin("DELETE", "/api/v1/system/service-accounts/sa-retired/tokens/tok-retired", nil, 404, nil)

	// 2. Migrate legacy "配置读取密钥" (legacy_config_client) cleanly clears legacy table.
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
	migrated, err := iamtoken.MigrateConfigClientKeysToServiceAccountsTx(context.Background(), tx, "main", "system")
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(migrated) != 1 || !strings.HasPrefix(migrated[0].Token, iamtoken.ServiceAccountTokenPrefix) {
		t.Fatalf("expected 1 migrated config-client SA token, got %+v", migrated)
	}
	// Historical service-account tokens are rejected on bearer auth (401).
	doBearer("GET", "/api/v1/environments/main/releases", migrated[0].Token, 401, nil)
	doBearer("POST", "/api/v1/environments/main/configs", migrated[0].Token, 401, nil)
	var remainingLegacy int
	if err := envDB.QueryRow(`SELECT count(*) FROM config_client_keys`).Scan(&remainingLegacy); err != nil || remainingLegacy != 0 {
		t.Fatalf("expected legacy config_client cleared, got count=%d err=%v", remainingLegacy, err)
	}
	// Personal access token of a read member can fetch config files via Bearer auth.
	var pat iamtoken.TokenCreateResponse
	doAdmin("POST", "/api/v1/me/tokens", map[string]any{"name": "cfg-fetch-pat", "expiresInDays": 30}, 201, &pat)
	var fetched struct {
		Environment string `json:"environment"`
		Group       string `json:"group"`
		Items       []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"items"`
	}
	doBearer("GET", "/api/v1/environments/main/config-files/fetch?group=order-svc", pat.Token, 200, &fetched)
	if len(fetched.Items) != 1 || fetched.Items[0].Name != "app.properties" || !strings.Contains(fetched.Items[0].Content, "db.host=10.0.0.10") {
		t.Fatalf("unexpected fetched config files: %+v", fetched)
	}
	// Platform token administration (/api/v1/system/tokens) remains active for PAT list & admin revoke.
	var sysTokens struct {
		Items []iamtoken.TokenView `json:"items"`
	}
	doAdmin("GET", "/api/v1/system/tokens", nil, 200, &sysTokens)
	foundPAT := false
	for _, item := range sysTokens.Items {
		if item.ID == pat.Item.ID {
			foundPAT = true
			break
		}
	}
	if !foundPAT {
		t.Fatalf("expected PAT %s in GET /api/v1/system/tokens, got %+v", pat.Item.ID, sysTokens.Items)
	}
	doAdmin("DELETE", "/api/v1/system/tokens/"+pat.Item.ID, nil, 200, nil)
	doBearer("GET", "/api/v1/environments/main/config-files/fetch?group=order-svc", pat.Token, 401, nil)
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

func expectedMatrixAllow(spec httpx.RouteSpec, isPlatformAdmin bool, memberLevel perm.Level, hasMember bool, authenticated bool) bool {
	switch spec.Scope {
	case httpx.ScopePublic:
		return true
	case httpx.ScopeAuthenticated:
		return authenticated
	default:
		if !authenticated {
			return false
		}
		candidates := make([]string, 0, 1+len(spec.AnyOf))
		if spec.Permission != "" {
			candidates = append(candidates, spec.Permission)
		}
		candidates = append(candidates, spec.AnyOf...)
		routeLevel, ok := perm.RequiredLevel(candidates...)
		if !ok {
			return false
		}
		return perm.Decide(isPlatformAdmin, memberLevel, hasMember, routeLevel)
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
		Delivery:              wire.Options{CredentialKey: strings.Repeat("8d", 32)},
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
		if spec.Permission != "" && !perm.ValidPermission(spec.Permission) {
			t.Fatalf("route %s %s declares unknown permission %q", spec.Method, spec.Pattern, spec.Permission)
		}
		for _, p := range spec.AnyOf {
			if !perm.ValidPermission(p) {
				t.Fatalf("route %s %s declares unknown AnyOf permission %q", spec.Method, spec.Pattern, p)
			}
		}
		if spec.PlatformPermission != "" && !perm.ValidPermission(spec.PlatformPermission) {
			t.Fatalf("route %s %s declares unknown PlatformPermission %q", spec.Method, spec.Pattern, spec.PlatformPermission)
		}
	}

	// 2. Provision the 6 Z3 matrix subjects: platform_admin (ZERO env membership!), manage, operate, read, non_member, anonymous, PLUS personal_token!
	bootstrapCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "matrix-admin-password-01",
	}, nil, 200, nil))

	type matrixActor struct {
		label           string
		userID          string
		isPlatformAdmin bool
		memberLevel     perm.Level
		hasMember       bool
		authenticated   bool
		cookie          *http.Cookie
		bearer          string
	}

	provisionLevel := func(username string, isAdmin bool, envLevel perm.Level) matrixActor {
		var created struct {
			Account           struct{ ID string }
			TemporaryPassword string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": isAdmin,
		}, bootstrapCookie, 201, &created)
		pass := "MatrixPass!" + username
		setFirstPassword(t, h, username, created.TemporaryPassword, pass)
		hasMember := false
		if envLevel != perm.LevelNone && envLevel != perm.LevelPlatform {
			identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
				"level": envLevel.String(),
			}, bootstrapCookie, 200, nil)
			hasMember = true
		}
		cookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
		lbl := envLevel.String()
		if isAdmin {
			lbl = "platform_admin"
		} else if !hasMember {
			lbl = "non_member"
		}
		return matrixActor{
			label:           lbl,
			userID:          created.Account.ID,
			isPlatformAdmin: isAdmin,
			memberLevel:     envLevel,
			hasMember:       hasMember,
			authenticated:   true,
			cookie:          cookie,
		}
	}

	pAdmin := provisionLevel("mx-padmin", true, perm.LevelNone) // ZERO env memberships!
	manage := provisionLevel("mx-manage", false, perm.LevelManage)
	operate := provisionLevel("mx-operate", false, perm.LevelOperate)
	read := provisionLevel("mx-read", false, perm.LevelRead)
	nonMember := provisionLevel("mx-outsider", false, perm.LevelNone)

	var opPAT struct {
		Token string `json:"token"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/tokens", map[string]any{
		"name": "mx-operate-pat", "expiresInDays": 30,
	}, operate.cookie, 201, &opPAT)
	patActor := matrixActor{
		label:           "personal_token(operate)",
		userID:          operate.userID,
		isPlatformAdmin: false,
		memberLevel:     perm.LevelOperate,
		hasMember:       true,
		authenticated:   true,
		bearer:          opPAT.Token,
	}

	actors := []matrixActor{
		{label: "anonymous", authenticated: false},
		nonMember,
		pAdmin,
		manage,
		operate,
		read,
		patActor,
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
			wantAllow := expectedMatrixAllow(spec, a.isPlatformAdmin, a.memberLevel, a.hasMember, a.authenticated)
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
			if a.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+a.bearer)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			code := rec.Code

			if !wantAllow {
				if !a.authenticated {
					if code != http.StatusUnauthorized {
						t.Errorf("MATRIX DENY (anonymous) %s %s: got %d, want 401 (body=%s)", spec.Method, spec.Pattern, code, rec.Body.String())
					}
					continue
				}
				if code != http.StatusForbidden && code != http.StatusNotFound {
					t.Errorf("MATRIX DENY (%s) %s %s: got %d, want 403/404 (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
				}
				continue
			}

			if code == http.StatusUnauthorized && spec.Scope != httpx.ScopePublic {
				if a.bearer != "" && (strings.Contains(rec.Body.String(), "请先登录") || strings.Contains(rec.Body.String(), "会话")) {
					continue
				}
				t.Errorf("MATRIX ALLOW (%s) %s %s: unexpectedly got 401 (body=%s)", a.label, spec.Method, spec.Pattern, rec.Body.String())
			}
			if code == http.StatusForbidden {
				bodyStr := rec.Body.String()
				if strings.Contains(bodyStr, "需要平台管理员权限") || strings.Contains(bodyStr, "当前成员级别无此操作权限") {
					t.Errorf("MATRIX ALLOW (%s) %s %s: unexpectedly rejected by IAM with 403 (body=%s)", a.label, spec.Method, spec.Pattern, bodyStr)
				}
			}
			if code >= 500 {
				t.Errorf("MATRIX ALLOW (%s) %s %s: unexpected 5xx=%d (body=%s)", a.label, spec.Method, spec.Pattern, code, rec.Body.String())
			}
		}
	}

	// Verify the retired read/write surface cannot be revived by any role.
	for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
		for _, a := range actors {
			req := httptest.NewRequest(method, ops.BasicPrefix+"/script", nil)
			if a.cookie != nil {
				req.AddCookie(a.cookie)
			}
			if a.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+a.bearer)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != 404 {
				t.Errorf("retired scripts %s %s got %d", method, a.label, rec.Code)
			}
		}
	}
	// Script removal is a revocation in the current contract.
	for method, path := range map[string]string{"GET": "/ops/scripts", "POST": "/ops/scripts", "PUT": "/ops/scripts/{scriptId}", "REVOKE": "/ops/scripts/{scriptId}/actions/revoke"} {
		verb := method
		if method == "REVOKE" {
			verb = "POST"
		}
		if !slices.ContainsFunc(specs, func(spec httpx.RouteSpec) bool {
			return spec.Method == verb && spec.Pattern == "/environments/{project}"+path
		}) {
			t.Errorf("missing script route in matrix %s %s", verb, path)
		}
	}
	// Verify platform_admin WITHOUT any environment membership CAN access all environment routes (任务书 2.2 / Z3)!
	for _, envRoute := range []string{
		"/api/v1/environments/main/overview",
		"/api/v1/environments/main/releases",
		"/api/v1/environments/main/inventory",
		"/api/v1/environments/main/audit",
	} {
		identityRequest(t, h, "GET", envRoute, nil, pAdmin.cookie, http.StatusOK, nil)
	}

	// 3. Revocation: removing manage/operate/read from main immediately revokes access on EVERY env route!
	revokedActors := make([]matrixActor, 0, 3)
	for _, a := range []matrixActor{manage, operate, read} {
		identityRequest(t, h, "DELETE", "/api/v1/system/environments/main/members/"+a.userID, nil, bootstrapCookie, 200, nil)
		revokedActors = append(revokedActors, matrixActor{
			label:         "revoked:" + a.label,
			authenticated: true,
			cookie:        a.cookie,
		})
	}
	seenRevoked := map[string]bool{}
	for _, spec := range specs {
		key := spec.Method + " " + spec.Pattern
		if seenRevoked[key] || spec.Pattern == "/logout" || spec.Pattern == "/account/revoke" {
			continue
		}
		seenRevoked[key] = true
		if expectedMatrixAllow(spec, false, perm.LevelNone, false, true) {
			continue
		}
		target := "/api/v1" + substituteMatrixPath(spec.Pattern)
		for _, a := range revokedActors {
			var body []byte
			if spec.Method == http.MethodPost || spec.Method == http.MethodPut || spec.Method == http.MethodPatch {
				body = []byte(`{}`)
			}
			req := httptest.NewRequest(spec.Method, target, bytes.NewReader(body))
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			req.AddCookie(a.cookie)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound && rec.Code != http.StatusUnauthorized {
				t.Errorf("MATRIX REVOKED DENY (%s) %s %s: got %d, want 401/403/404 (body=%s)", a.label, spec.Method, spec.Pattern, rec.Code, rec.Body.String())
			}
		}
	}
	t.Logf("Verified %d declared /api/v1 routes across %d Z3 subjects + %d revoked members", checkedRoutes, len(actors), len(revokedActors))
}

func TestZ3SimplifiedLevelAuthzAndPortalMappingPostgres(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "z3-admin-password-01"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "z3-admin-password-01",
	}, nil, 200, nil))

	provision := func(username string, isAdmin bool, envLevel string) (string, *http.Cookie) {
		var created struct {
			Account           struct{ ID string }
			TemporaryPassword string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": isAdmin,
		}, adminCookie, 201, &created)
		pass := "Z3UserPass!1" + username
		setFirstPassword(t, h, username, created.TemporaryPassword, pass)
		if envLevel != "" {
			identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
				"level": envLevel,
			}, adminCookie, 200, nil)
		}
		c := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
		return created.Account.ID, c
	}

	_, pAdminCookie := provision("z3-padmin", true, "")
	_, manageCookie := provision("z3-manage", false, "manage")
	_, operateCookie := provision("z3-operate", false, "operate")
	_, readCookie := provision("z3-read", false, "read")

	// 1. /api/v1/me/permissions returns level + expanded permission list.
	type mePermsResp struct {
		Environment         string   `json:"environment"`
		IsPlatformAdmin     bool     `json:"isPlatformAdmin"`
		Level               string   `json:"level"`
		PlatformPermissions []string `json:"platformPermissions"`
		EnvPermissions      []string `json:"envPermissions"`
	}
	var paPerms, mgrPerms, opPerms, rdPerms mePermsResp
	identityRequest(t, h, "GET", "/api/v1/me/permissions?environment=main", nil, pAdminCookie, 200, &paPerms)
	identityRequest(t, h, "GET", "/api/v1/me/permissions?environment=main", nil, manageCookie, 200, &mgrPerms)
	identityRequest(t, h, "GET", "/api/v1/me/permissions?environment=main", nil, operateCookie, 200, &opPerms)
	identityRequest(t, h, "GET", "/api/v1/me/permissions?environment=main", nil, readCookie, 200, &rdPerms)

	if !paPerms.IsPlatformAdmin || paPerms.Level != "manage" || len(paPerms.PlatformPermissions) != 12 || len(paPerms.EnvPermissions) != 61 || !slices.Contains(paPerms.EnvPermissions, perm.PermAuditLogRead) {
		t.Fatalf("unexpected platform_admin /me/permissions: %+v", paPerms)
	}
	if mgrPerms.IsPlatformAdmin || mgrPerms.Level != "manage" || len(mgrPerms.PlatformPermissions) != 0 || len(mgrPerms.EnvPermissions) != 61 || !slices.Contains(mgrPerms.EnvPermissions, perm.PermAuditLogRead) {
		t.Fatalf("unexpected manage /me/permissions: %+v", mgrPerms)
	}
	var permCatalog iam.PermissionCatalog
	identityRequest(t, h, "GET", "/api/v1/system/permissions", nil, pAdminCookie, 200, &permCatalog)
	if len(permCatalog.Items) != 73 {
		t.Fatalf("expected 73 permissions in /api/v1/system/permissions (12 platform + 61 env), got %d", len(permCatalog.Items))
	}
	// P6-15 级别说明：每项带服务端判权用的最低级别，与 perm.LevelOf 一致，平台项都是 platform。
	levelCount := map[string]int{}
	for _, item := range permCatalog.Items {
		want, ok := perm.LevelOf(item.Code)
		if !ok || item.Level != want.String() || item.Label == "" || item.Domain == "" {
			t.Fatalf("unexpected catalog item %+v (want level %q)", item, want.String())
		}
		if item.ScopeType == perm.ScopePlatform && item.Level != "platform" {
			t.Fatalf("platform permission %s must be platform level, got %q", item.Code, item.Level)
		}
		levelCount[item.Level]++
	}
	if levelCount["platform"] != 12 || levelCount["manage"] != 12 || levelCount["read"] != 16 || levelCount["operate"] != 33 {
		t.Fatalf("unexpected level counts in permission catalog: %v", levelCount)
	}
	identityRequest(t, h, "GET", "/api/v1/system/permissions", nil, manageCookie, 403, nil)
	if opPerms.Level != "operate" || !slices.Contains(opPerms.EnvPermissions, perm.PermDeliveryProjectExecute) || slices.Contains(opPerms.EnvPermissions, perm.PermAuditLogRead) {
		t.Fatalf("unexpected operate /me/permissions: %+v", opPerms)
	}
	if rdPerms.Level != "read" || !slices.Contains(rdPerms.EnvPermissions, perm.PermDeliveryProjectRead) || slices.Contains(rdPerms.EnvPermissions, perm.PermDeliveryProjectWrite) {
		t.Fatalf("unexpected read /me/permissions: %+v", rdPerms)
	}

	// Check real effective privileges without relying on the old portal labels.
	for _, test := range []struct {
		cookie   *http.Cookie
		level    string
		platform bool
	}{{pAdminCookie, "manage", true}, {manageCookie, "manage", false}, {operateCookie, "operate", false}, {readCookie, "read", false}} {
		identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/login", nil, test.cookie, 404, nil)
		var current mePermsResp
		identityRequest(t, h, "GET", "/api/v1/me?environment=main", nil, test.cookie, 200, &current)
		if current.Level != test.level || current.IsPlatformAdmin != test.platform {
			t.Fatal("current session role", current)
		}
	}
	// 3. Retired CMDB role endpoint remains 404.
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/cmdb/api/authority/role", nil, adminCookie, 404, nil)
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

	// 1. Legacy menu visibility-options endpoint is retired (ISS-18): 404 regardless of login.
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/menu/visibility-options", nil, nil, 404, nil)
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/menu/visibility-options", nil, adminCookie, 404, nil)

	// 2. GET /api/v1/system/menus returns 56 canonical items (11 top-level + 45 second-level, including delivery.versions), no visibility field.
	var menuResp struct {
		Items []menu.SystemMenuSettingView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/system/menus", nil, adminCookie, 200, &menuResp)
	if len(menuResp.Items) != 56 {
		t.Fatalf("expected 56 canonical menu items (11+45), got %d", len(menuResp.Items))
	}
	hasVersionsMenu := false
	for _, it := range menuResp.Items {
		if it.Key == "approvals" || it.Key == "system.roles" {
			t.Fatalf("retired menu key %q must not appear in /api/v1/system/menus", it.Key)
		}
		if it.Key == "delivery.versions" {
			hasVersionsMenu = true
		}
	}
	if !hasVersionsMenu {
		t.Fatal("expected delivery.versions in canonical system menus")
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
		Items []menu.NavigationNode `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, adminCookie, 200, &navResp)
	if len(navResp.Items) != 11 {
		t.Fatalf("expected 11 groups for initial admin (10 env + 1 system), got %d", len(navResp.Items))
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

	// 5. Provision read and manage members: read must NOT see audit/system menus, manage MUST see audit menu.
	provisionLevel := func(username, level string) *http.Cookie {
		var created struct {
			Account           struct{ ID string }
			TemporaryPassword string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": false,
		}, adminCookie, 201, &created)
		pass := "NavPass123!" + username
		setFirstPassword(t, h, username, created.TemporaryPassword, pass)
		identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
			"level": level,
		}, adminCookie, 200, nil)
		return identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
	}
	viewerCookie := provisionLevel("nav-viewer", "read")
	manageCookie := provisionLevel("nav-manage", "manage")

	hasKey := func(groups []menu.NavigationNode, key string) bool {
		for _, g := range groups {
			if g.Key == key {
				return true
			}
		}
		return false
	}

	var viewerNav, manageNav struct {
		Items []menu.NavigationNode `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, viewerCookie, 200, &viewerNav)
	identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=main", nil, manageCookie, 200, &manageNav)
	if hasKey(viewerNav.Items, "audit") || hasKey(viewerNav.Items, "system") {
		t.Fatalf("viewer must not see audit or system menus: %+v", viewerNav.Items)
	}
	if !hasKey(manageNav.Items, "audit") || hasKey(manageNav.Items, "system") {
		t.Fatalf("manage member must see audit menu and not system menu: %+v", manageNav.Items)
	}
}

type failingEnvClassQueryer struct {
	db *sql.DB
}

func (f failingEnvClassQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return f.db.QueryContext(ctx, query, args...)
}

func (f failingEnvClassQueryer) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, "iam_memberships") {
		return f.db.QueryRowContext(ctx, "SELECT 1/0")
	}
	return f.db.QueryRowContext(ctx, query, args...)
}

func TestSingleSourceAuthzAndFailClosedLoginPostgres(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "SingleSource-Admin!01",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("7e", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "SingleSource-Admin!01",
	}, nil, 200, nil))

	provisionUser := func(username string, isAdmin bool) (string, string) {
		var created struct {
			Account           struct{ ID string }
			TemporaryPassword string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": isAdmin,
		}, adminCookie, 201, &created)
		pass := "UserPass!2026-" + username
		setFirstPassword(t, h, username, created.TemporaryPassword, pass)
		return created.Account.ID, pass
	}
	loginAs := func(username, pass string) *http.Cookie {
		return identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
	}

	// Scenario 1 (Z7): Grant operator via /members, verify retired /bindings routes return 404,
	// revoke via DELETE /members -> BOTH /api/v1 and legacy operator endpoints must reject, and iam_memberships returns 0 rows.
	u1ID, u1Pass := provisionUser("ss-user1", false)
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+u1ID, map[string]string{
		"role": "operator",
	}, adminCookie, 200, nil)
	u1Cookie := loginAs("ss-user1", u1Pass)
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, u1Cookie, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s1", "type": "shell", "content": "echo ok",
	}, u1Cookie, 201, nil)

	identityRequest(t, h, "GET", "/api/v1/environments/main/bindings", nil, adminCookie, 404, nil)
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/bindings/any", nil, adminCookie, 404, nil)
	identityRequest(t, h, "DELETE", "/api/v1/system/environments/main/members/"+u1ID, nil, adminCookie, 200, nil)
	var viewRows int
	if err := db.QueryRow(`SELECT count(*) FROM iam_memberships WHERE project_id='main' AND user_id=$1`, u1ID).Scan(&viewRows); err != nil || viewRows != 0 {
		t.Fatalf("expected 0 rows in iam_memberships after removing member, got %d (err=%v)", viewRows, err)
	}
	u1Cookie = loginAs("ss-user1", u1Pass)
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, u1Cookie, http.StatusNotFound, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s1-revoked", "type": "shell", "content": "echo no",
	}, u1Cookie, http.StatusNotFound, nil)

	// Scenario 2 (Z7): Custom roles CRUD, groups CRUD, bindings CRUD, and narrowing policies return 404;
	// read-only GET /system/roles returns builtin roles only; DELETE /members removes membership & mirrors cleanly.
	u2ID, u2Pass := provisionUser("ss-user2", false)
	identityRequest(t, h, "POST", "/api/v1/system/roles", map[string]any{
		"code":        "custom_script_writer",
		"name":        "脚本维护自定义角色",
		"scopeType":   perm.ScopeEnvironment,
		"permissions": []string{perm.PermOpsRecordRead, perm.PermOpsScriptWrite},
	}, adminCookie, 404, nil)
	identityRequest(t, h, "PUT", "/api/v1/system/roles/custom-role", map[string]any{"name": "x"}, adminCookie, 404, nil)
	identityRequest(t, h, "DELETE", "/api/v1/system/roles/custom-role", nil, adminCookie, 404, nil)
	identityRequest(t, h, "GET", "/api/v1/system/groups", nil, adminCookie, 404, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": "user", "subjectId": u2ID, "role": perm.RoleEnvOperator, "scopeType": perm.ScopeEnvironment,
	}, adminCookie, 404, nil)
	identityRequest(t, h, "GET", "/api/v1/environments/main/policies", nil, adminCookie, 404, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/policies", map[string]any{"name": "deny-all"}, adminCookie, 404, nil)

	var builtinRolesResp struct {
		Items []struct {
			Code    string `json:"code"`
			Builtin bool   `json:"builtin"`
		} `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/system/roles", nil, adminCookie, 200, &builtinRolesResp)
	if len(builtinRolesResp.Items) == 0 {
		t.Fatal("expected read-only GET /api/v1/system/roles to return builtin roles")
	}
	for _, r := range builtinRolesResp.Items {
		if !r.Builtin {
			t.Fatalf("expected GET /api/v1/system/roles to return builtin roles only, got %+v", r)
		}
	}

	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+u2ID, map[string]string{
		"level": "operate",
	}, adminCookie, 200, nil)
	u2Cookie := loginAs("ss-user2", u2Pass)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s2-v1-custom", "type": "shell", "content": "echo custom-v1",
	}, u2Cookie, 201, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s2-custom", "type": "shell", "content": "echo custom",
	}, u2Cookie, 201, nil)

	var removeResp struct {
		OK              bool                 `json:"ok"`
		DeletedBindings []iam.RemovedBinding `json:"deletedBindings"`
	}
	identityRequest(t, h, "DELETE", "/api/v1/system/environments/main/members/"+u2ID, nil, adminCookie, 200, &removeResp)
	if !removeResp.OK {
		t.Fatalf("expected ok=true on DELETE /members, got %+v", removeResp)
	}
	var remainingBindings int
	if err := db.QueryRow(`SELECT count(*) FROM iam_bindings WHERE subject_type='user' AND subject_id=$1 AND scope_env_id='main'`, u2ID).Scan(&remainingBindings); err != nil || remainingBindings != 0 {
		t.Fatalf("expected 0 remaining bindings for u2, got %d (err=%v)", remainingBindings, err)
	}
	u2Cookie = loginAs("ss-user2", u2Pass)
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, u2Cookie, http.StatusNotFound, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s2-v1-revoked", "type": "shell", "content": "echo no",
	}, u2Cookie, http.StatusNotFound, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s2-revoked", "type": "shell", "content": "echo no",
	}, u2Cookie, http.StatusNotFound, nil)

	// Scenario 3 (Z7): Grant operate level via /members -> legacy operator endpoints allow and iam_memberships reflects operator/operate.
	u3ID, u3Pass := provisionUser("ss-user3", false)
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+u3ID, map[string]string{
		"level": "operate",
	}, adminCookie, 200, nil)
	var u3ViewRole, u3ViewLevel string
	if err := db.QueryRow(`SELECT role, level FROM iam_memberships WHERE project_id='main' AND user_id=$1`, u3ID).Scan(&u3ViewRole, &u3ViewLevel); err != nil || u3ViewRole != "operator" || u3ViewLevel != "operate" {
		t.Fatalf("expected iam_memberships role=operator level=operate, got %q/%q (err=%v)", u3ViewRole, u3ViewLevel, err)
	}
	u3Cookie := loginAs("ss-user3", u3Pass)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s3-member-operate", "type": "shell", "content": "echo ok",
	}, u3Cookie, 201, nil)

	// Scenario 4 (Z7): Verify initial-admin, env creator, platform_admin revocation via PATCH /accounts/{id}
	// (while retired DELETE /system/bindings/{id} returns 404), and AdminInitAccount.
	var createdEnv environmentView
	identityRequest(t, h, "POST", "/api/v1/system/environments", map[string]string{
		"name": "新业务环境", "class": "staging",
	}, adminCookie, 201, &createdEnv)
	var envCreatorRole string
	if err := db.QueryRow(`SELECT role FROM iam_memberships WHERE project_id=$1 AND user_id='initial-admin'`, createdEnv.ID).Scan(&envCreatorRole); err != nil || envCreatorRole != "admin" {
		t.Fatalf("expected env creator admin binding, got %q (err=%v)", envCreatorRole, err)
	}
	u4ID, u4Pass := provisionUser("ss-padmin", true)
	u4Cookie := loginAs("ss-padmin", u4Pass)
	identityRequest(t, h, "GET", "/api/v1/system/roles", nil, u4Cookie, 200, nil)
	var pAdminBindingID string
	if err := db.QueryRow(`SELECT b.id FROM iam_bindings b JOIN iam_roles r ON r.id=b.role_id WHERE b.subject_type='user' AND b.subject_id=$1 AND r.code='platform_admin'`, u4ID).Scan(&pAdminBindingID); err != nil {
		t.Fatalf("expected platform_admin binding for isAdmin=true user: %v", err)
	}
	identityRequest(t, h, "DELETE", "/api/v1/system/bindings/"+pAdminBindingID, nil, adminCookie, 404, nil)
	identityRequest(t, h, "PATCH", "/api/v1/accounts/"+u4ID, map[string]bool{"isAdmin": false}, adminCookie, 200, nil)
	// Even after SeedBuiltinRolesTx runs again (simulating server restart), revocation MUST persist.
	txSeed, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := iam.SeedBuiltinRolesTx(t.Context(), txSeed); err != nil {
		txSeed.Rollback()
		t.Fatal(err)
	}
	if err := txSeed.Commit(); err != nil {
		t.Fatal(err)
	}
	u4Cookie = loginAs("ss-padmin", u4Pass)
	identityRequest(t, h, "GET", "/api/v1/system/roles", nil, u4Cookie, http.StatusForbidden, nil)

	// Verify iam.AdminInitAccount creates platform_admin + env_admin bindings on a fresh schema.
	initDB := openTestDB(t)
	txInit, err := initDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applySchema(t.Context(), txInit); err != nil {
		txInit.Rollback()
		t.Fatal(err)
	}
	if err := txInit.Commit(); err != nil {
		t.Fatal(err)
	}
	initRes, err := iam.AdminInitAccount(t.Context(), initDB, "bootadmin", "初始平台管理员", "main")
	if err != nil {
		t.Fatalf("AdminInitAccount: %v", err)
	}
	var initBindings int
	if err := initDB.QueryRow(`SELECT count(*) FROM iam_bindings WHERE subject_type='user' AND subject_id=$1`, initRes.UserID).Scan(&initBindings); err != nil || initBindings != 2 {
		t.Fatalf("expected 2 iam_bindings (platform_admin + env_admin) from AdminInitAccount, got %d (err=%v)", initBindings, err)
	}

	// Issue 21a / Z3: DB read failure when querying iam_memberships MUST fail closed.
	dec, evalErr := iam.Evaluate(t.Context(), failingEnvClassQueryer{db: db}, iam.AuthzRequest{
		SubjectType: perm.SubjectUser,
		SubjectID:   u3ID,
		ScopeType:   perm.ScopeEnvironment,
		EnvID:       "main",
		Permission:  perm.PermOpsScriptWrite,
	})
	if evalErr == nil || dec.Allowed {
		t.Fatalf("expected fail-closed error when iam_memberships query fails, got allowed=%v err=%v", dec.Allowed, evalErr)
	}

	// Issue 21b: DB write failure when inserting iam_login_attempts MUST reject login (500) and issue no cookie.
	if _, err := db.Exec(`
CREATE OR REPLACE FUNCTION fail_login_attempt_insert() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'simulated iam_login_attempts write failure';
END;
$$ LANGUAGE plpgsql;
CREATE TRIGGER trg_fail_login_attempt BEFORE INSERT ON iam_login_attempts
FOR EACH ROW EXECUTE FUNCTION fail_login_attempt_insert();`); err != nil {
		t.Fatal(err)
	}
	rec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "SingleSource-Admin!01",
	}, nil, http.StatusInternalServerError, nil)
	if identityCookie(rec) != nil {
		t.Fatal("login issued a session cookie despite iam_login_attempts write failure")
	}
	if _, err := db.Exec(`DROP TRIGGER trg_fail_login_attempt ON iam_login_attempts; DROP FUNCTION fail_login_attempt_insert();`); err != nil {
		t.Fatal(err)
	}
	if identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "SingleSource-Admin!01",
	}, nil, http.StatusOK, nil)) == nil {
		t.Fatal("expected login to succeed after removing trigger")
	}
}

func TestMigrationV143SingleSourceAuthzThreeWayPostgres(t *testing.T) {
	// 1. Fresh install up to v143: iam_memberships must be a read-only view, upgrade_leftovers must exist.
	freshDB := openTestDB(t)
	var upTo143 []schemaMigration
	for _, m := range schemaMigrations() {
		if m.Version <= 143 {
			upTo143 = append(upTo143, m)
		}
	}
	txFresh, err := freshDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(t.Context(), txFresh, upTo143); err != nil {
		txFresh.Rollback()
		t.Fatal(err)
	}
	if err := txFresh.Commit(); err != nil {
		t.Fatal(err)
	}
	var relKind string
	if err := freshDB.QueryRow(`SELECT c.relkind::text FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='iam_memberships'`).Scan(&relKind); err != nil || relKind != "v" {
		t.Fatalf("expected iam_memberships to be view (v) on fresh install, got %q (err=%v)", relKind, err)
	}
	if _, err := freshDB.Exec(`INSERT INTO iam_memberships(project_id,user_id,role) VALUES('main','x','admin')`); err == nil {
		t.Fatal("expected INSERT into read-only iam_memberships view to fail")
	}

	// 2. Idempotent replay: applying SingleSourceAuthzSchema again must succeed cleanly.
	if _, err := freshDB.Exec(iam.SingleSourceAuthzSchema); err != nil {
		t.Fatalf("idempotent replay of v143 failed: %v", err)
	}

	// 3. Step upgrade from v142 with legacy memberships (missing + conflicting) and is_admin user.
	stepDB := openTestDB(t)
	var pre143 []schemaMigration
	for _, m := range schemaMigrations() {
		if m.Version <= 142 {
			pre143 = append(pre143, m)
		}
	}
	txPre, err := stepDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(t.Context(), txPre, pre143); err != nil {
		txPre.Rollback()
		t.Fatal(err)
	}
	if err := iam.SeedBuiltinRolesTx(t.Context(), txPre); err != nil {
		txPre.Rollback()
		t.Fatal(err)
	}
	if _, err := txPre.Exec(`
INSERT INTO env_environments(id,name) VALUES('main','默认环境') ON CONFLICT DO NOTHING;
INSERT INTO iam_users(id,username,name,password_hash,is_admin,account_status) VALUES
  ('u-missing','u-missing','缺失绑定成员','x',false,'active'),
  ('u-conflict','u-conflict','冲突角色成员','x',false,'active'),
  ('u-padmin','u-padmin','旧平台管理员','x',true,'active');
INSERT INTO iam_memberships(project_id,user_id,role) VALUES
  ('main','u-missing','operator'),
  ('main','u-conflict','admin');
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
  SELECT 'bind-conflict-viewer','user','u-conflict',id,'environment','main','','test' FROM iam_roles WHERE code='env_viewer';
`); err != nil {
		txPre.Rollback()
		t.Fatal(err)
	}
	if err := txPre.Commit(); err != nil {
		t.Fatal(err)
	}

	// Upgrade to v143.
	txUp, err := stepDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(t.Context(), txUp, upTo143); err != nil {
		txUp.Rollback()
		t.Fatalf("upgrade v142 -> v143 failed: %v", err)
	}
	if err := txUp.Commit(); err != nil {
		t.Fatal(err)
	}

	// Verify iam_memberships is now a view, u-missing was backfilled, u-conflict kept binding (viewer) + logged leftover, u-padmin backfilled.
	if err := stepDB.QueryRow(`SELECT c.relkind::text FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='iam_memberships'`).Scan(&relKind); err != nil || relKind != "v" {
		t.Fatalf("expected iam_memberships to become view after upgrade, got %q (err=%v)", relKind, err)
	}
	var missingRole, conflictRole string
	if err := stepDB.QueryRow(`SELECT role FROM iam_memberships WHERE project_id='main' AND user_id='u-missing'`).Scan(&missingRole); err != nil || missingRole != "operator" {
		t.Fatalf("expected u-missing backfilled as operator, got %q (err=%v)", missingRole, err)
	}
	if err := stepDB.QueryRow(`SELECT role FROM iam_memberships WHERE project_id='main' AND user_id='u-conflict'`).Scan(&conflictRole); err != nil || conflictRole != "viewer" {
		t.Fatalf("expected u-conflict to keep binding role=viewer, got %q (err=%v)", conflictRole, err)
	}
	var leftoverCount int
	var payload string
	if err := stepDB.QueryRow(`SELECT count(*), coalesce(min(payload::text),'') FROM upgrade_leftovers WHERE migration=143 AND source='iam_memberships' AND item_key='main:u-conflict'`).Scan(&leftoverCount, &payload); err != nil || leftoverCount != 1 || !strings.Contains(payload, `"membershipRole": "admin"`) {
		t.Fatalf("expected 1 conflict row in upgrade_leftovers for u-conflict, got count=%d payload=%s err=%v", leftoverCount, payload, err)
	}
	var pAdminCount int
	if err := stepDB.QueryRow(`SELECT count(*) FROM iam_bindings b JOIN iam_roles r ON r.id=b.role_id WHERE b.subject_type='user' AND b.subject_id='u-padmin' AND r.code='platform_admin'`).Scan(&pAdminCount); err != nil || pAdminCount != 1 {
		t.Fatalf("expected u-padmin to be backfilled with platform_admin binding, got %d (err=%v)", pAdminCount, err)
	}
	// Replay on upgraded DB must also be idempotent.
	if _, err := stepDB.Exec(iam.SingleSourceAuthzSchema); err != nil {
		t.Fatalf("replay v143 on upgraded DB failed: %v", err)
	}
}

func TestN05ProductVersionOpenAPIPostgres(t *testing.T) {
	offline, specs := app.CollectOpenAPIWithSpecs()
	encode := func(v any) []byte {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// Compare the JSON representations, including nested attributes, required
	// fields and references. The cold offline build is independent of app.New.
	var want openapi.Document
	if err := json.Unmarshal(encode(offline), &want); err != nil {
		t.Fatal(err)
	}
	if want.Components.Schemas["ProductVersion"] == nil || want.Paths["/system/product-versions/import"]["post"] == nil {
		t.Fatal("offline product version contract missing")
	}
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("packageRoot=%t", configured), func(t *testing.T) {
			opts := app.Options{EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), AdminPassword: testEnvironmentPassword,
				Delivery: wire.Options{CredentialKey: strings.Repeat("5a", 32), VersionSourceDir: t.TempDir()}}
			if configured {
				opts.SoftwarePackageRoot = t.TempDir()
			}
			s, err := app.New(t.Context(), openTestDB(t), opts)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			// Startup already ran recovery. Exercise an explicit early lookup too.
			if configured {
				if _, err := s.ProductVersionService().CleanupStaleImports(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			inspect := func(label string, h http.Handler) {
				t.Helper()
				server := httptest.NewServer(h)
				defer server.Close()
				client := server.Client()
				jar, err := cookiejar.New(nil)
				if err != nil {
					t.Fatal(err)
				}
				client.Jar = jar
				login := encode(map[string]string{"username": "admin", "password": testEnvironmentPassword})
				res, err := client.Post(server.URL+"/api/v1/login", "application/json", bytes.NewReader(login))
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != http.StatusOK {
					t.Fatalf("%s login HTTP %d", label, res.StatusCode)
				}
				get := func(path string, dst any) {
					t.Helper()
					resp, err := client.Get(server.URL + "/api/v1" + path)
					if err != nil {
						t.Fatal(err)
					}
					defer resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						t.Fatalf("%s GET %s HTTP %d", label, path, resp.StatusCode)
					}
					if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
						t.Fatal(err)
					}
				}
				var got openapi.Document
				get("/openapi.json", &got)
				for _, path := range []string{"/system/product-versions", "/environments/main/product-versions"} {
					var list map[string]json.RawMessage
					get(path, &list)
					if list["items"] == nil || string(list["total"]) != "0" {
						t.Errorf("%s %s: expected empty version list", label, path)
					}
				}
				var missing, changed []string
				compare := func(name string, wanted, actual any) {
					if actual == nil {
						missing = append(missing, name)
					} else if !bytes.Equal(encode(wanted), encode(actual)) {
						changed = append(changed, name)
					}
				}
				for path, methods := range want.Paths {
					for method, op := range methods {
						compare(method+" "+path, op, got.Paths[path][method])
					}
				}
				for name, model := range want.Components.Schemas {
					compare(name, model, got.Components.Schemas[name])
				}
				slices.Sort(missing)
				slices.Sort(changed)
				t.Logf("%s: %d paths, %d registered operations, %d schemas, both authorized lists HTTP 200", label, len(got.Paths), len(s.RegisteredAPIRoutes()), len(got.Components.Schemas))
				if !bytes.Equal(encode(got), encode(want)) || len(s.RegisteredAPIRoutes()) != len(specs) {
					t.Errorf("%s OpenAPI differs from offline: missing %v, changed %v", label, missing, changed)
				}
			}
			first := s.Handler(nil)
			inspect("first", first)
			cached := s.ProductVersionService()
			inspect("rebuilt", s.Handler(nil))
			if s.ProductVersionService() != cached {
				t.Error("handler replaced cached product version service")
			}
			inspect("first after rebuild", first)
		})
	}
}

func TestN05ConcurrentHandlersPostgres(t *testing.T) {
	s, err := New(t.Context(), openTestDB(t), Options{AdminPassword: testEnvironmentPassword, SoftwarePackageRoot: t.TempDir(), Delivery: wire.Options{CredentialKey: strings.Repeat("5a", 32), VersionSourceDir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cached := s.ProductVersionService()
	handlers := make([]http.Handler, 6)
	var wg sync.WaitGroup
	for i := range handlers {
		wg.Go(func() {
			handlers[i] = s.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, i) }))
		})
	}
	wg.Wait()
	for i, h := range handlers {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/login", nil))
		if rec.Code != 200 || rec.Body.String() != fmt.Sprint(i) {
			t.Errorf("site handler %d returned HTTP %d and %q", i, rec.Code, rec.Body.String())
		}
	}
	if got := s.ProductVersionService(); got != cached || got.Routes == nil || len(got.Routes.Specs()) != len(s.RegisteredAPIRoutes()) {
		t.Error("version service lost its server registry")
	}
	h := s.Handler(nil)
	identityRequest(t, h, "GET", "/login", nil, nil, http.StatusNotFound, nil)
	cookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil))
	// A validation failure exercises the real idempotency middleware without
	// importing a manifest. The key is scoped to this isolated test database.
	for i, body := range []string{"{}", "{}", `{"manifestRelPath":""}`} {
		req := httptest.NewRequest("POST", "/api/v1/system/product-versions/import", strings.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(httpx.IdempotencyKeyHeader, "n05-import")
		rec := httptest.NewRecorder()
		handlers[i].ServeHTTP(rec, req)
		want := http.StatusUnprocessableEntity
		if i == 2 {
			want = http.StatusConflict
		}
		replayed := rec.Header().Get(httpx.IdempotencyReplayedHeader) == "true"
		if rec.Code != want || replayed != (i == 1) {
			t.Errorf("import %d: got HTTP %d replayed=%t", i, rec.Code, replayed)
		}
	}
}

func TestOpenAPIContractISS24AndTypeScriptSyncPostgres(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "OpenAPI-Admin-Pass!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("5a", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	// Unauthenticated request to /api/v1/openapi.json must return unified 401 error envelope.
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, httptest.NewRequest("GET", "/api/v1/openapi.json", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated openapi.json, got %d %s", unauthRec.Code, unauthRec.Body.String())
	}
	var errEnv httpx.ErrorEnvelope
	if err := json.Unmarshal(unauthRec.Body.Bytes(), &errEnv); err != nil || errEnv.Error.Code != httpx.ErrCodeUnauthorized || errEnv.Error.Message == "" {
		t.Fatalf("expected unified 401 error envelope, got %s", unauthRec.Body.String())
	}

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "OpenAPI-Admin-Pass!2026",
	}, nil, 200, nil))

	var doc openapi.Document
	identityRequest(t, h, "GET", "/api/v1/openapi.json", nil, adminCookie, 200, &doc)
	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("expected openapi 3.1.0, got %q", doc.OpenAPI)
	}

	// 1. 100% route coverage: every registered canonical /api/v1 route must appear in OpenAPI.
	specs := s.RegisteredAPIRoutes()
	for _, spec := range specs {
		methods, ok := doc.Paths[spec.Pattern]
		if !ok {
			t.Fatalf("registered route %s %s missing from /api/v1/openapi.json", spec.Method, spec.Pattern)
		}
		if _, ok := methods[strings.ToLower(spec.Method)]; !ok {
			t.Fatalf("registered method %s on %s missing from /api/v1/openapi.json", spec.Method, spec.Pattern)
		}
	}

	// 2. ISS-24 spell-check: zero typos in canonical /api/v1 paths or schemas.
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found in OpenAPI spec:\n%s", strings.Join(typos, "\n"))
	}

	// 3. Verify writeOnly secret fields on schemas.
	for _, check := range []struct{ schema, field string }{
		{"LoginRequest", "password"},
		{"PasswordChangeRequest", "currentPassword"},
		{"PasswordChangeRequest", "newPassword"},
		{"IntegrationCredentialInput", "accessKey"},
		{"IntegrationCredentialInput", "secretKey"},
		{"IntegrationCredentialInput", "password"},
		{"IntegrationCredentialInput", "token"},
		{"IntegrationCredentialInput", "clientSecret"},
		{"IntegrationCredentialInput", "kubeconfig"},
	} {
		sch, ok := doc.Components.Schemas[check.schema].(map[string]any)
		if !ok {
			t.Fatalf("missing OpenAPI schema %q", check.schema)
		}
		props, _ := sch["properties"].(map[string]any)
		prop, _ := props[check.field].(map[string]any)
		if wo, _ := prop["writeOnly"].(bool); !wo {
			t.Fatalf("schema %s.%s must declare writeOnly: true, got %+v", check.schema, check.field, prop)
		}
	}

	// 4. Verify generated web/src/api/schema.d.ts is up-to-date (zero drift).
	offlineDoc := app.CollectOpenAPIDocument()
	onlineJSON, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	offlineJSON, err := json.Marshal(offlineDoc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onlineJSON, offlineJSON) {
		t.Fatal("authenticated /api/v1/openapi.json differs from offline export")
	}
	// Compare the actual top-level fields, including fields promoted by
	// anonymous structs and the bare array returned by /environments.
	for _, path := range []string{"/bootstrap", "/session", "/me", "/me/navigation", "/environments", "/system/environments"} {
		var sample any
		identityRequest(t, h, "GET", "/api/v1"+path, nil, adminCookie, 200, &sample)
		op := doc.Paths[path]["get"].(map[string]any)
		schema := op["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if list, ok := sample.([]any); ok {
			if schema["type"] != "array" || len(list) == 0 {
				t.Fatalf("%s expected a declared non-empty sample array", path)
			}
			schema = schema["items"].(map[string]any)
			sample = list[0]
		}
		ref, _ := schema["$ref"].(string)
		model, ok := doc.Components.Schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		if !ok {
			t.Fatalf("%s missing component %q", path, ref)
		}
		props := model["properties"].(map[string]any)
		for key := range sample.(map[string]any) {
			if _, declared := props[key]; !declared {
				t.Errorf("%s missing response field %q", path, key)
			}
		}
	}
	wantTS := openapi.GenerateTypeScript(offlineDoc)
	tsPath := filepath.Join("..", "..", "..", "web", "src", "api", "schema.d.ts")
	gotBytes, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatalf("read %s: %v (run: go run ./tools/genapitypes)", tsPath, err)
	}
	if string(gotBytes) != wantTS {
		t.Fatalf("%s is out of date with /api/v1/openapi.json; run: go run ./tools/genapitypes", tsPath)
	}
}

func TestLegacyWriteRouteGuardAndMultiSubjectTypeMatrixPostgres(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "Matrix-Subject-Pass!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("6b", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	// 1. Validate every declared legacy write route has a valid scope and valid code-defined permission.
	legacySpecs := previoushttp.LegacyWriteRouteSpecs()
	if len(legacySpecs) < 100 {
		t.Fatalf("expected comprehensive legacy write route registry (>=100 entries), got %d", len(legacySpecs))
	}
	for _, spec := range legacySpecs {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(spec.Method, substituteMatrixPath(spec.Pattern), nil))
		if rec.Code != 404 {
			t.Fatalf("retired write %s %s = %d", spec.Method, spec.Pattern, rec.Code)
		}

		if spec.Method == "" || spec.Pattern == "" || spec.Scope == "" {
			t.Fatalf("incomplete legacy write spec: %+v", spec)
		}
		if spec.Scope != httpx.ScopeAuthenticated {
			perms := spec.EffectivePermissions()
			if len(perms) == 0 {
				t.Fatalf("legacy write route %s %s has no declared permission", spec.Method, spec.Pattern)
			}
			for _, p := range perms {
				if !perm.ValidPermission(p) {
					t.Fatalf("legacy write route %s %s declares unknown permission %q", spec.Method, spec.Pattern, p)
				}
			}
		}
	}

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "Matrix-Subject-Pass!2026",
	}, nil, 200, nil))

	// Provision a read user and an operate user (with personal token) via /members; verify retired SA/bindings return 404.
	provisionUser := func(username, level string) (string, *http.Cookie) {
		var created struct {
			Account           struct{ ID string }
			TemporaryPassword string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": username, "name": username, "isAdmin": false,
		}, adminCookie, 201, &created)
		pass := "SubjPass!" + username
		setFirstPassword(t, h, username, created.TemporaryPassword, pass)
		identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
			"level": level,
		}, adminCookie, 200, nil)
		c := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": username, "password": pass,
		}, nil, 200, nil))
		return created.Account.ID, c
	}

	_, viewerCookie := provisionUser("mx-leg-viewer", "read")
	opID, opCookie := provisionUser("mx-leg-oper", "operate")

	// Issue a personal access token (Z3: PAT inherits owner's operate level).
	var patNarrow struct {
		Token string `json:"token"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/tokens", map[string]any{
		"name":             "narrow-read-pat",
		"expiresInDays":    30,
		"scopeEnvs":        []string{"main"},
		"scopePermissions": []string{perm.PermDeliveryProjectRead, perm.PermOpsRecordRead},
	}, opCookie, 201, &patNarrow)

	// Issue a personal access token for the operator.
	var patWrite struct {
		Token string `json:"token"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/tokens", map[string]any{
		"name":             "write-pat",
		"expiresInDays":    30,
		"scopeEnvs":        []string{"main"},
		"scopePermissions": []string{perm.PermDeliveryProjectWrite, perm.PermOpsRecordRead, perm.PermConfigFileWrite},
	}, opCookie, 201, &patWrite)

	// Z7: service account and system bindings routes are retired (404).
	identityRequest(t, h, "POST", "/api/v1/system/service-accounts", map[string]any{
		"name": "mx-sa-oper", "description": "matrix test service account",
	}, adminCookie, 404, nil)
	identityRequest(t, h, "POST", "/api/v1/system/bindings", map[string]any{
		"subjectType": perm.SubjectServiceAccount,
		"subjectId":   "sa-retired",
		"role":        perm.RoleEnvOperator,
		"scopeType":   perm.ScopeEnvironment,
		"scopeEnvId":  "main",
	}, adminCookie, 404, nil)
	identityRequest(t, h, "POST", "/api/v1/system/service-accounts/sa-retired/tokens", map[string]any{
		"name": "mx-sa-token", "expiresInDays": 30,
	}, adminCookie, 404, nil)
	const retiredSAID = "sa-retired-probe"
	const retiredSAToken = iamtoken.ServiceAccountTokenPrefix + "retired-disabled-token"

	// 2. Verify store.AuthorizeChange strictly isolates service_account from user memberships.
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Operator user ID evaluated with service_account subjectType MUST fail!
	if err := store.AuthorizeChange(store.WithSubjectType(context.Background(), store.SubjectTypeServiceAccount), tx, "main", opID, "viewer", httpx.ReleaseConflict("denied")); err == nil {
		t.Fatal("AuthorizeChange must reject a user ID when context subjectType is service_account")
	}
	// Retired service account ID evaluated with user subjectType MUST fail!
	if err := store.AuthorizeChange(store.WithSubjectType(context.Background(), store.SubjectTypeUser), tx, "main", retiredSAID, "viewer", httpx.ReleaseConflict("denied")); err == nil {
		t.Fatal("AuthorizeChange must reject a service_account ID when context subjectType is user")
	}
	// Z3/Z7: service_account is disabled, so AuthorizeChange must reject service_account,
	// while active user operator succeeds!
	if err := store.AuthorizeChange(store.WithSubjectType(context.Background(), store.SubjectTypeServiceAccount), tx, "main", retiredSAID, "operator", httpx.ReleaseConflict("denied")); err == nil {
		t.Fatal("AuthorizeChange must reject disabled service_account subjectType under Z3/Z7")
	}
	if err := store.AuthorizeChange(store.WithSubjectType(context.Background(), store.SubjectTypeUser), tx, "main", opID, "operator", httpx.ReleaseConflict("denied")); err != nil {
		t.Fatalf("AuthorizeChange must allow active user with operate level: %v", err)
	}
	_ = tx.Rollback()

	// 3. Test representative current write routes across user cookie, personal_token, and retired SA token.
	callWrite := func(method, target, body string, cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Viewer denied on current delivery project write; operator PAT allowed past IAM; SA token rejected (401).
	if rec := callWrite("POST", "/api/v1/environments/main/delivery/projects", `{}`, viewerCookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer expected 403 on current project create, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := callWrite("POST", "/api/v1/environments/main/delivery/projects", `{}`, nil, patWrite.Token); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("operator PAT must pass IAM on current project create, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := callWrite("POST", "/api/v1/environments/main/delivery/projects", `{}`, nil, retiredSAToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("service account token expected 401 on current project create, got %d %s", rec.Code, rec.Body.String())
	}
	_ = patNarrow

	// Operator (cookie or PAT) MUST be denied on current platform upgrade write (requires system.upgrade:execute).
	if rec := callWrite("POST", "/api/v1/system/upgrades/actions/start", `{}`, opCookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operate member expected 403 on current platform upgrade start, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := callWrite("POST", "/api/v1/system/upgrades/actions/start", `{}`, nil, patWrite.Token); rec.Code != http.StatusForbidden {
		t.Fatalf("operate PAT expected 403 on current platform upgrade start, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Write operation via personal_token on /api/v1 must record signed audit with exact subject, object, action.
	patCfgReq := httptest.NewRequest("POST", "/api/v1/environments/main/configs", bytes.NewReader([]byte(`{"name":"pat-audit-cfg","environment":"staging","content":"KEY=pat"}`)))
	patCfgReq.Header.Set("Content-Type", "application/json")
	patCfgReq.Header.Set("Authorization", "Bearer "+patWrite.Token)
	patCfgRec := httptest.NewRecorder()
	h.ServeHTTP(patCfgRec, patCfgReq)
	if patCfgRec.Code != http.StatusCreated && patCfgRec.Code != http.StatusOK {
		t.Fatalf("PAT config create expected 200/201, got %d %s", patCfgRec.Code, patCfgRec.Body.String())
	}

	var patAuditActorType, patAuditAction, patAuditSubj string
	if err := db.QueryRow(`
SELECT actor_type, action, coalesce(detail->>'authSubjectType','')
FROM audit_env_events
WHERE project_id='main' AND actor_id=$1
ORDER BY id DESC LIMIT 1`, opID).Scan(&patAuditActorType, &patAuditAction, &patAuditSubj); err != nil {
		t.Fatalf("expected env audit row for PAT write: %v", err)
	}
	if patAuditActorType != "user" || patAuditSubj != store.SubjectTypePersonalToken || patAuditAction == "" {
		t.Fatalf("unexpected PAT audit attribution: actor_type=%q authSubjectType=%q action=%q", patAuditActorType, patAuditSubj, patAuditAction)
	}

	// 5. Full /api/v1 route matrix for personal_token (operate level).
	var patFullOp struct {
		Token string `json:"token"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/tokens", map[string]any{
		"name":          "full-op-pat",
		"expiresInDays": 30,
	}, opCookie, 201, &patFullOp)

	specs := s.RegisteredAPIRoutes()
	seen := map[string]bool{}
	for _, spec := range specs {
		key := spec.Method + " " + spec.Pattern
		if seen[key] || spec.Pattern == "/logout" || spec.Pattern == "/account/revoke" || spec.Scope == httpx.ScopePublic || spec.Scope == httpx.ScopeAuthenticated {
			continue
		}
		seen[key] = true
		target := "/api/v1" + substituteMatrixPath(spec.Pattern)
		wantAllow := expectedMatrixAllow(spec, false, perm.LevelOperate, true, true)
		var body []byte
		if spec.Method == http.MethodPost || spec.Method == http.MethodPut || spec.Method == http.MethodPatch {
			body = []byte(`{}`)
		}
		req := httptest.NewRequest(spec.Method, target, bytes.NewReader(body))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+patFullOp.Token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if !wantAllow && rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("subject=personal_token(operate) route=%s expected 403/404, got %d %s", key, rec.Code, rec.Body.String())
		}
		if wantAllow {
			if rec.Code == http.StatusUnauthorized {
				if !strings.Contains(rec.Body.String(), "请先登录") && !strings.Contains(rec.Body.String(), "会话") {
					t.Fatalf("subject=personal_token(operate) route=%s unexpectedly got 401: %s", key, rec.Body.String())
				}
			}
			if rec.Code == http.StatusForbidden {
				bodyStr := rec.Body.String()
				if strings.Contains(bodyStr, "访问令牌") || strings.Contains(bodyStr, "需要平台管理员权限") || strings.Contains(bodyStr, "当前成员级别无此操作权限") {
					t.Fatalf("subject=personal_token(operate) route=%s unexpectedly denied by IAM/token guard: %s", key, bodyStr)
				}
			}
			if rec.Code >= 500 && rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("subject=personal_token(operate) route=%s unexpected 5xx=%d: %s", key, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestZ2SimplifyMembershipsMigrationPostgres(t *testing.T) {
	db := openTestDB(t)
	var pre156 []schemaMigration
	for _, m := range schemaMigrations() {
		if m.Version <= 155 {
			pre156 = append(pre156, m)
		}
	}
	txPre, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(t.Context(), txPre, pre156); err != nil {
		txPre.Rollback()
		t.Fatal(err)
	}
	if err := iam.SeedBuiltinRolesTx(t.Context(), txPre); err != nil {
		txPre.Rollback()
		t.Fatal(err)
	}
	if _, err := txPre.Exec(`
INSERT INTO env_environments(id, name) VALUES('env-z2', '迁移测试环境') ON CONFLICT DO NOTHING;
INSERT INTO iam_users(id, username, name, password_hash, is_admin, account_status) VALUES
  ('u-admin', 'u-admin', '旧管理员', 'x', false, 'active'),
  ('u-op', 'u-op', '旧操作员', 'x', false, 'active'),
  ('u-aud', 'u-aud', '旧审计员', 'x', false, 'active'),
  ('u-view', 'u-view', '旧只读', 'x', false, 'active'),
  ('u-custom-mgr', 'u-custom-mgr', '自定义管理', 'x', false, 'active'),
  ('u-custom-op', 'u-custom-op', '自定义实施', 'x', false, 'active'),
  ('u-custom-rd', 'u-custom-rd', '自定义只读', 'x', false, 'active'),
  ('u-grp-only', 'u-grp-only', '仅组绑定', 'x', false, 'active'),
  ('u-multi', 'u-multi', '多重绑定', 'x', false, 'active'),
  ('u-res-only', 'u-res-only', '仅资源绑定', 'x', false, 'active'),
  ('u-app-only', 'u-app-only', '仅应用绑定', 'x', false, 'active');

INSERT INTO iam_roles(id, code, name, scope_type, builtin, description) VALUES
  ('role-c-mgr', 'custom_mgr', '自定义审计查看', 'environment', false, '含审计日志读取'),
  ('role-c-op', 'custom_op', '自定义交付写', 'environment', false, '含交付写'),
  ('role-c-rd', 'custom_rd', '自定义资产只读', 'environment', false, '仅资产只读');
INSERT INTO iam_role_permissions(role_id, permission) VALUES
  ('role-c-mgr', 'delivery.project:read'),
  ('role-c-mgr', 'audit.log:read'),
  ('role-c-op', 'delivery.project:read'),
  ('role-c-op', 'delivery.project:write'),
  ('role-c-rd', 'cmdb.asset:read');

INSERT INTO iam_groups(id, name, description) VALUES('grp-ops', '实施组', '测试用户组');
INSERT INTO iam_group_members(group_id, user_id, created_by) VALUES
  ('grp-ops', 'u-grp-only', 'test'),
  ('grp-ops', 'u-multi', 'test');

INSERT INTO iam_bindings(id, subject_type, subject_id, role_id, scope_type, scope_env_id, scope_id, created_by)
SELECT 'b-admin', 'user', 'u-admin', id, 'environment', 'env-z2', '', 'test' FROM iam_roles WHERE code='env_admin'
UNION ALL
SELECT 'b-op', 'user', 'u-op', id, 'environment', 'env-z2', '', 'test' FROM iam_roles WHERE code='env_operator'
UNION ALL
SELECT 'b-aud', 'user', 'u-aud', id, 'environment', 'env-z2', '', 'test' FROM iam_roles WHERE code='env_auditor'
UNION ALL
SELECT 'b-view', 'user', 'u-view', id, 'environment', 'env-z2', '', 'test' FROM iam_roles WHERE code='env_viewer'
UNION ALL
SELECT 'b-multi-v', 'user', 'u-multi', id, 'environment', 'env-z2', '', 'test' FROM iam_roles WHERE code='env_viewer'
UNION ALL
SELECT 'b-grp-op', 'group', 'grp-ops', id, 'environment', 'env-z2', '', 'test' FROM iam_roles WHERE code='env_operator'
UNION ALL
SELECT 'b-res', 'user', 'u-res-only', id, 'resource', 'env-z2', 'host-1', 'test' FROM iam_roles WHERE code='env_operator'
UNION ALL
SELECT 'b-app', 'user', 'u-app-only', id, 'application', 'env-z2', 'app-1', 'test' FROM iam_roles WHERE code='env_operator';

INSERT INTO iam_bindings(id, subject_type, subject_id, role_id, scope_type, scope_env_id, scope_id, created_by) VALUES
  ('b-cmgr', 'user', 'u-custom-mgr', 'role-c-mgr', 'environment', 'env-z2', '', 'test'),
  ('b-cop', 'user', 'u-custom-op', 'role-c-op', 'environment', 'env-z2', '', 'test'),
  ('b-crd', 'user', 'u-custom-rd', 'role-c-rd', 'environment', 'env-z2', '', 'test');

INSERT INTO iam_policies(id, name, scope_env_id, subject_type, subject_id, deny_permissions, enabled, description) VALUES
  ('pol-deny-1', '拒绝策略样本', 'env-z2', 'user', 'u-op', '["delivery.project:execute"]'::jsonb, true, '测试拒绝策略');
`); err != nil {
		txPre.Rollback()
		t.Fatal(err)
	}
	if err := txPre.Commit(); err != nil {
		t.Fatal(err)
	}

	// Apply v156 via full applySchema.
	txUp, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applySchema(t.Context(), txUp); err != nil {
		txUp.Rollback()
		t.Fatalf("applySchema v156 failed: %v", err)
	}
	if err := txUp.Commit(); err != nil {
		t.Fatal(err)
	}

	// 1. iam_memberships must now be a base table with non-null level.
	var relKind string
	if err := db.QueryRow(`SELECT c.relkind::text FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='iam_memberships'`).Scan(&relKind); err != nil || relKind != "r" {
		t.Fatalf("expected iam_memberships to be base table (r) after v156, got %q (err=%v)", relKind, err)
	}

	// 2. Assert exact migrated levels per user.
	wantLevels := map[string]string{
		"u-admin":      "manage",
		"u-op":         "operate",
		"u-aud":        "read",
		"u-view":       "read",
		"u-custom-mgr": "manage",
		"u-custom-op":  "operate",
		"u-custom-rd":  "read",
		"u-grp-only":   "operate",
		"u-multi":      "operate",
	}
	gotLevels := map[string]string{}
	rows, err := db.Query(`SELECT user_id, level FROM iam_memberships WHERE project_id='env-z2'`)
	if err != nil {
		t.Fatalf("query iam_memberships.level failed: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var uid, lv string
		if err := rows.Scan(&uid, &lv); err != nil {
			t.Fatal(err)
		}
		gotLevels[uid] = lv
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(gotLevels) != len(wantLevels) {
		t.Fatalf("migrated memberships mismatch: got=%v want=%v", gotLevels, wantLevels)
	}
	for uid, wantLv := range wantLevels {
		if gotLevels[uid] != wantLv {
			t.Fatalf("user %s level = %q, want %q", uid, gotLevels[uid], wantLv)
		}
	}

	// 3. Assert platform audit iam.simplify.migrate records conversions and dropped items.
	var auditCount int
	var detailRaw []byte
	if err := db.QueryRow(`SELECT count(*), COALESCE(max(detail::text), '')::bytea FROM audit_platform_logs WHERE action='iam.simplify.migrate'`).Scan(&auditCount, &detailRaw); err != nil {
		t.Fatalf("query audit_platform_logs failed: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("expected exactly 1 iam.simplify.migrate audit entry, got %d", auditCount)
	}
	var detail struct {
		MigratedCount                  int              `json:"migratedCount"`
		DroppedCount                   int              `json:"droppedCount"`
		DroppedDenyPolicyCount         int              `json:"droppedDenyPolicyCount"`
		DroppedResourceBindingCount    int              `json:"droppedResourceBindingCount"`
		DroppedApplicationBindingCount int              `json:"droppedApplicationBindingCount"`
		Conversions                    []map[string]any `json:"conversions"`
		DroppedItems                   []map[string]any `json:"droppedItems"`
	}
	if err := json.Unmarshal(detailRaw, &detail); err != nil {
		t.Fatalf("unmarshal audit detail failed: %v raw=%s", err, string(detailRaw))
	}
	if detail.MigratedCount != len(wantLevels) || len(detail.Conversions) != len(wantLevels) {
		t.Fatalf("unexpected migration conversion count: %+v", detail)
	}
	if detail.DroppedCount != 3 || detail.DroppedDenyPolicyCount != 1 || detail.DroppedResourceBindingCount != 1 || detail.DroppedApplicationBindingCount != 1 || len(detail.DroppedItems) != 3 {
		t.Fatalf("expected 3 dropped items (1 deny + 1 resource + 1 application), got %+v", detail)
	}

	// 4. Replaying SimplifyMembershipsSchema a second time must be strictly idempotent.
	if _, err := db.Exec(iam.SimplifyMembershipsSchema); err != nil {
		t.Fatalf("second run of SimplifyMembershipsSchema failed: %v", err)
	}
	var auditCount2 int
	if err := db.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='iam.simplify.migrate'`).Scan(&auditCount2); err != nil || auditCount2 != 1 {
		t.Fatalf("expected idempotent replay to keep 1 audit entry, got %d (err=%v)", auditCount2, err)
	}
	var rowCount2 int
	if err := db.QueryRow(`SELECT count(*) FROM iam_memberships WHERE project_id='env-z2'`).Scan(&rowCount2); err != nil || rowCount2 != len(wantLevels) {
		t.Fatalf("expected idempotent replay to keep %d memberships, got %d (err=%v)", len(wantLevels), rowCount2, err)
	}
}

func TestZ7G07RetiredRoutesPermissionsMenusAndOpenAPI(t *testing.T) {
	// 1. OpenAPI contract (G07): zero approval/group/service-account/policy/binding/role-write/change-write paths.
	doc := app.CollectOpenAPIDocument()
	forbiddenPathSubstrings := []string{
		"/approvals",
		"/approval-policies",
		"/approval-channels",
		"/operation-risk",
		"/system/groups",
		"/system/service-accounts",
		"/system/bindings",
		"/environments/{project}/bindings",
		"/environments/{project}/policies",
		"/system/environments/{env}/policies",
		"/apps/{app}/access",
		"/scripts/approve",
		"/actions/approve",
		"/actions/submit",
	}
	for path, methods := range doc.Paths {
		for _, sub := range forbiddenPathSubstrings {
			if strings.Contains(path, sub) {
				t.Errorf("G07/Z7: OpenAPI path %q must be removed (matched %q)", path, sub)
			}
		}
		if path == "/system/roles" {
			if _, hasPost := methods["post"]; hasPost {
				t.Errorf("Z7: POST /system/roles must be removed from OpenAPI")
			}
		}
		if strings.HasPrefix(path, "/system/roles/") {
			t.Errorf("Z7: %q must be removed from OpenAPI (only read-only GET /system/roles allowed)", path)
		}
		if strings.Contains(path, "/changes") {
			for m := range methods {
				if m != "get" {
					t.Errorf("Z7: %s %s must be removed from OpenAPI (changes are read-only)", strings.ToUpper(m), path)
				}
			}
		}
	}
	if _, ok := doc.Components.Schemas["ApprovalItem"]; ok {
		t.Errorf("G07/Z7: ApprovalItem schema must be removed from OpenAPI")
	}

	// 2. Verify retired HTTP endpoints actually return 404 on the mux.
	srv := &app.Server{}
	h := srv.Handler(http.NotFoundHandler())
	retiredRequests := []struct {
		method, path string
	}{
		{"GET", "/api/v1/environments/main/approvals"},
		{"GET", "/api/v1/environments/main/approvals/summary"},
		{"POST", "/api/v1/environments/main/approvals/operation-risk"},
		{"GET", "/api/v1/environments/main/approval-policies"},
		{"PUT", "/api/v1/environments/main/approval-policies/file.dispatch"},
		{"GET", "/api/v1/environments/main/operation-risk/policies"},
		{"POST", "/api/v1/system/roles"},
		{"PUT", "/api/v1/system/roles/r1"},
		{"DELETE", "/api/v1/system/roles/r1"},
		{"GET", "/api/v1/system/groups"},
		{"POST", "/api/v1/system/groups"},
		{"GET", "/api/v1/system/service-accounts"},
		{"POST", "/api/v1/system/service-accounts"},
		{"GET", "/api/v1/system/bindings"},
		{"POST", "/api/v1/environments/main/bindings"},
		{"GET", "/api/v1/environments/main/policies"},
		{"POST", "/api/v1/environments/main/policies"},
		{"GET", "/api/v1/system/environments/main/apps/demo/access"},
		{"PUT", "/api/v1/system/environments/main/apps/demo/access"},
		{"GET", "/api/v1/system/environments/main/policies/rolesmanager"},
		{"POST", "/api/v1/environments/main/changes"},
		{"PATCH", "/api/v1/environments/main/changes/c1"},
		{"POST", "/api/v1/environments/main/changes/c1/actions"},
		{"POST", "/api/v1/environments/main/changes/c1/actions/retry-batch"},
		{"POST", "/api/v1/environments/main/changes/c1/actions/abandon-remaining"},
	}
	for _, tc := range retiredRequests {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("Z7: retired route %s %s returned %d, want 404", tc.method, tc.path, rec.Code)
		}
	}

	// 3. Retired permissions removed from catalog (73 total = 12 platform + 61 environment).
	allPerms := perm.AllPermissions()
	if len(allPerms) != 73 {
		t.Errorf("Z7: expected 73 permissions after removing 4 retired perms, got %d", len(allPerms))
	}
	for _, retiredPerm := range []string{
		"approval.request:create",
		"approval.request:decide",
		"ops.script:approve",
		"release.change:accept",
	} {
		if perm.ValidPermission(retiredPerm) {
			t.Errorf("Z7: retired permission %q must not exist in catalog", retiredPerm)
		}
	}

	// 4. Navigation catalog matches DESIGN.md 2.3 (11 top-level + 45 second-level = 56 items).
	defs := iammenu.CanonicalNavigationDefs()
	topCount, childCount := 0, 0
	for _, d := range defs {
		if d.Key == "approvals" || d.Key == "system.roles" {
			t.Errorf("Z7: retired menu key %q must be removed from CanonicalNavigationDefs", d.Key)
		}
		if d.ParentKey == "" {
			topCount++
		} else {
			childCount++
		}
	}
	if topCount != 11 || childCount != 45 {
		t.Errorf("Z7: expected 11 top-level + 45 second-level menus, got %d + %d", topCount, childCount)
	}
}

// TestTemporaryPasswordMigrationListsPendingAccounts covers migration 172 (P5-20 item 2): accounts
// still waiting for activation before the upgrade have no usable password, so they must change it
// and are listed as upgrade leftovers until an administrator issues a temporary password.
func TestTemporaryPasswordMigrationListsPendingAccounts(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "TempMigAdmin-Pass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	if _, err := db.Exec(`INSERT INTO iam_users(id,username,name,password_hash,is_admin,account_status,must_change_password)
VALUES ('legacy-pending','legacy-pending','待激活历史账号','pending-activation',false,'pending',false)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // the migration is idempotent
		if _, err := db.Exec(iam.TempPasswordSchema); err != nil {
			t.Fatal(err)
		}
	}
	var mustChange bool
	var leftovers int
	if err := db.QueryRow(`SELECT must_change_password,
 (SELECT count(*) FROM upgrade_leftovers WHERE category='pending_account' AND item_key=u.id AND resolved_at IS NULL)
 FROM iam_users u WHERE id='legacy-pending'`).Scan(&mustChange, &leftovers); err != nil {
		t.Fatal(err)
	}
	if !mustChange || leftovers != 1 {
		t.Fatalf("pending account after migration: mustChange=%v leftovers=%d", mustChange, leftovers)
	}
	admin := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "TempMigAdmin-Pass!2026",
	}, nil, 200, nil))
	var issued struct{ TemporaryPassword string }
	identityRequest(t, h, "POST", "/api/v1/accounts/legacy-pending/credential", nil, admin, 200, &issued)
	var resolved bool
	if err := db.QueryRow(`SELECT resolved_at IS NOT NULL FROM upgrade_leftovers WHERE category='pending_account' AND item_key='legacy-pending'`).Scan(&resolved); err != nil || !resolved {
		t.Fatalf("issuing a temporary password must resolve the leftover: %v %v", resolved, err)
	}
	setFirstPassword(t, h, "legacy-pending", issued.TemporaryPassword, "LegacyPending-Pass!2026")
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "legacy-pending", "password": "LegacyPending-Pass!2026",
	}, nil, 200, nil)
}

// TestP520Item2PasswordStatusReadFailureFailClosedPostgres verifies P5-20 #2 fail-closed protection
// across auth_policy.passwordStatus, authz.AuthorizeMiddleware, identity.login / /session, and rbac_api.handleMeProfile
// in an isolated PostgreSQL schema:
//   - Necessary forced-change exemptions (/bootstrap, /me, /session, /me/password, /logout, /account/revoke) work,
//     while non-exempt routes (/environments/main/overview, /me/navigation, /me/permissions, /ui/header/*, /me/tokens, /me/mfa/setup, /me/sessions) return 403;
//   - On any passwordStatus read error (iam_users.password_updated_at fault, iam_mfa fault, or iam_auth_settings fault),
//     protected routes, /session, /me, and /login all fail closed (HTTP 500, sanitized, never fake healthy 200);
//   - A failed login leaves ZERO Set-Cookie headers, ZERO rows in iam_sessions, and ZERO auth.login success audits;
//   - Logout remains functional during read faults, and normal login + forced password change + post-change business access recover cleanly.
func TestP520Item2PasswordStatusReadFailureFailClosedPostgres(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "FailClosedAdmin-Pass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "FailClosedAdmin-Pass!2026",
	}, nil, 200, nil))

	var created struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "gate-user", "name": "首登保护用户",
	}, adminCookie, 201, &created)
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
		"level": "read",
	}, adminCookie, 200, nil)

	type sessionAuth struct {
		sess *http.Cookie
		csrf *http.Cookie
	}
	extractAuth := func(w *httptest.ResponseRecorder) sessionAuth {
		t.Helper()
		var out sessionAuth
		for _, c := range w.Result().Cookies() {
			if c.Name == sessionCookieName {
				out.sess = c
			}
			if c.Name == httpx.CSRFCookieName {
				out.csrf = c
			}
		}
		if out.sess == nil || out.csrf == nil {
			t.Fatalf("expected session + csrf cookies, got %+v", w.Result().Cookies())
		}
		return out
	}
	reqFrom := func(ip, method, path string, body any, auth *sessionAuth, want int) *httptest.ResponseRecorder {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, "https://example.invalid"+path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://example.invalid")
		req.RemoteAddr = ip + ":42000"
		if auth != nil {
			if auth.sess != nil {
				req.AddCookie(auth.sess)
			}
			if auth.csrf != nil {
				req.AddCookie(auth.csrf)
				req.Header.Set("X-CSRF-Token", auth.csrf.Value)
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s got HTTP %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	assertSanitized500 := func(label string, w *httptest.ResponseRecorder) {
		t.Helper()
		body := w.Body.String()
		for _, bad := range []string{"pq:", "sql:", "iam_users", "iam_mfa", "iam_auth_settings", "password_updated_at", created.TemporaryPassword, "mustChangePassword"} {
			if strings.Contains(body, bad) {
				t.Fatalf("%s leaked %q in 500 body: %s", label, bad, body)
			}
		}
	}
	sessionCount := func() int {
		t.Helper()
		var cnt int
		if err := db.QueryRow(`SELECT count(*) FROM iam_sessions WHERE user_id=$1`, created.Account.ID).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		return cnt
	}
	loginSuccessAudits := func() int {
		t.Helper()
		var cnt int
		if err := db.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='auth.login' AND outcome='success' AND resource_id=$1`, created.Account.ID).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		return cnt
	}

	// 1. Normal forced-change first login: verify exact necessary exemptions vs blocked non-exempt routes.
	loginRec := reqFrom("198.51.100.10", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 200)
	var loginPayload struct {
		MustChangePassword bool `json:"mustChangePassword"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginPayload); err != nil || !loginPayload.MustChangePassword {
		t.Fatalf("expected mustChangePassword=true on first login, got %s (%v)", loginRec.Body.String(), err)
	}
	firstAuth := extractAuth(loginRec)

	// Necessary exemptions succeed with truthful forced-change state.
	var bootResp struct {
		User *struct{ Username string } `json:"user"`
	}
	if err := json.Unmarshal(reqFrom("198.51.100.10", "GET", "/api/v1/bootstrap", nil, &firstAuth, 200).Body.Bytes(), &bootResp); err != nil || bootResp.User == nil || bootResp.User.Username != "gate-user" {
		t.Fatalf("unexpected /bootstrap during first login: %+v (%v)", bootResp, err)
	}
	var meResp struct {
		Security struct {
			MustChangePassword bool `json:"mustChangePassword"`
		} `json:"security"`
	}
	if err := json.Unmarshal(reqFrom("198.51.100.10", "GET", "/api/v1/me", nil, &firstAuth, 200).Body.Bytes(), &meResp); err != nil || !meResp.Security.MustChangePassword {
		t.Fatalf("expected /me security.mustChangePassword=true, got %+v (%v)", meResp, err)
	}
	var sessResp struct {
		MustChangePassword bool `json:"mustChangePassword"`
	}
	if err := json.Unmarshal(reqFrom("198.51.100.10", "GET", "/api/v1/session", nil, &firstAuth, 200).Body.Bytes(), &sessResp); err != nil || !sessResp.MustChangePassword {
		t.Fatalf("expected /session mustChangePassword=true, got %+v (%v)", sessResp, err)
	}

	for _, path := range []string{"/api/v1/ui/header/user", "/api/v1/ui/header/apps"} {
		reqFrom("198.51.100.10", "GET", path, nil, &firstAuth, 404)
	}
	// All non-exempt routes (business, nav, permissions, environments, tokens, MFA, sessions) are blocked by the password-change gate (403).
	for _, blocked := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/environments/main/overview", nil},
		{"GET", "/api/v1/me/navigation?environment=main", nil},
		{"GET", "/api/v1/me/permissions?environment=main", nil},
		{"GET", "/api/v1/environments", nil},
		{"GET", "/api/v1/environments/main/nodes", nil},
		{"POST", "/api/v1/me/tokens", map[string]any{"name": "blocked-token"}},
		{"POST", "/api/v1/me/mfa/setup", nil},
		{"GET", "/api/v1/me/sessions", nil},
	} {
		w := reqFrom("198.51.100.10", blocked.method, blocked.path, blocked.body, &firstAuth, 403)
		if !strings.Contains(w.Body.String(), "密码须修改后方可继续操作") {
			t.Fatalf("%s %s expected password-change gate rejection, got %s", blocked.method, blocked.path, w.Body.String())
		}
	}

	// Only the current password endpoint is exempt from the forced-change gate.
	reqFrom("198.51.100.10", "POST", "/api/v1/account/password", nil, &firstAuth, 404)
	changeResp := reqFrom("198.51.100.10", "POST", "/api/v1/me/password", map[string]string{
		"current": "Wrong-Current-Pass!1", "new": "GateUser-AliasPass!2026",
	}, &firstAuth, 403)
	if !strings.Contains(changeResp.Body.String(), "当前密码不匹配") {
		t.Fatalf("/me/password expected changePassword handler response, got: %s", changeResp.Body.String())
	}

	// Sign-out exemptions (/account/revoke and /logout) succeed and invalidate sessions.
	reqFrom("198.51.100.10", "POST", "/api/v1/account/revoke", nil, &firstAuth, 200)
	if sessionCount() != 0 {
		t.Fatalf("expected 0 sessions after /account/revoke, got %d", sessionCount())
	}
	reqFrom("198.51.100.10", "GET", "/api/v1/me", nil, &firstAuth, 401)

	// Re-login so we have a valid forced-change cookie for read-failure fault tests.
	authA := extractAuth(reqFrom("198.51.100.11", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 200))

	// 2. Fault A: Corrupt password_updated_at to NULL in isolated test DB so SessionActor, verifyAccountPassword,
	//    checkTemporaryPassword, VerifyUserMFA, and EffectiveLevelAndPermissions all succeed, and ONLY passwordStatusWith fails.
	if _, err := db.Exec(`ALTER TABLE iam_users ALTER COLUMN password_updated_at DROP NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE iam_users SET password_updated_at=NULL WHERE id=$1`, created.Account.ID); err != nil {
		t.Fatal(err)
	}
	assertSanitized500("FaultA AuthorizeMiddleware", reqFrom("198.51.100.12", "GET", "/api/v1/environments/main/overview", nil, &authA, 500))
	assertSanitized500("FaultA GET /session", reqFrom("198.51.100.12", "GET", "/api/v1/session", nil, &authA, 500))
	assertSanitized500("FaultA GET /me", reqFrom("198.51.100.12", "GET", "/api/v1/me", nil, &authA, 500))
	// Logout MUST still work and clear existing session even during read fault.
	reqFrom("198.51.100.12", "POST", "/api/v1/logout", nil, &authA, 200)
	if sessionCount() != 0 {
		t.Fatalf("FaultA: expected logout to clear iam_sessions, got %d", sessionCount())
	}
	// Login during FaultA MUST fail closed (500) with ZERO Set-Cookie headers, ZERO iam_sessions rows, and ZERO success audits.
	auditBeforeA := loginSuccessAudits()
	faultLoginA := reqFrom("198.51.100.13", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 500)
	assertSanitized500("FaultA POST /login", faultLoginA)
	if len(faultLoginA.Result().Cookies()) != 0 {
		t.Fatalf("FaultA: failed login must not issue cookies, got %+v", faultLoginA.Result().Cookies())
	}
	if cnt := sessionCount(); cnt != 0 {
		t.Fatalf("FaultA: failed login left %d usable session(s) in iam_sessions", cnt)
	}
	if loginSuccessAudits() != auditBeforeA {
		t.Fatalf("FaultA: failed login recorded auth.login success audit")
	}

	// Restore FaultA.
	if _, err := db.Exec(`UPDATE iam_users SET password_updated_at=clock_timestamp() WHERE id=$1`, created.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE iam_users ALTER COLUMN password_updated_at SET NOT NULL`); err != nil {
		t.Fatal(err)
	}

	// 3. Fault B: iam_mfa table unavailable -> AuthorizeMiddleware, /session, /me, and /login all fail closed with 0 leftover sessions.
	authB := extractAuth(reqFrom("198.51.100.14", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 200))
	if _, err := db.Exec(`ALTER TABLE iam_mfa RENAME TO iam_mfa_fault`); err != nil {
		t.Fatal(err)
	}
	assertSanitized500("FaultB AuthorizeMiddleware", reqFrom("198.51.100.15", "GET", "/api/v1/environments/main/overview", nil, &authB, 500))
	assertSanitized500("FaultB GET /session", reqFrom("198.51.100.15", "GET", "/api/v1/session", nil, &authB, 500))
	assertSanitized500("FaultB GET /me", reqFrom("198.51.100.15", "GET", "/api/v1/me", nil, &authB, 500))
	reqFrom("198.51.100.15", "POST", "/api/v1/logout", nil, &authB, 200)
	if sessionCount() != 0 {
		t.Fatalf("FaultB: expected 0 sessions after logout, got %d", sessionCount())
	}
	faultLoginB := reqFrom("198.51.100.16", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 500)
	assertSanitized500("FaultB POST /login", faultLoginB)
	if len(faultLoginB.Result().Cookies()) != 0 || sessionCount() != 0 {
		t.Fatalf("FaultB: failed login leaked cookies=%d or sessions=%d", len(faultLoginB.Result().Cookies()), sessionCount())
	}
	if _, err := db.Exec(`ALTER TABLE iam_mfa_fault RENAME TO iam_mfa`); err != nil {
		t.Fatal(err)
	}

	// 4. Fault C: iam_auth_settings table unavailable -> fail closed across all 4 surfaces, logout still clears session, login leaves 0 sessions.
	authC := extractAuth(reqFrom("198.51.100.17", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 200))
	if _, err := db.Exec(`ALTER TABLE iam_auth_settings RENAME TO iam_auth_settings_fault`); err != nil {
		t.Fatal(err)
	}
	assertSanitized500("FaultC AuthorizeMiddleware", reqFrom("198.51.100.18", "GET", "/api/v1/environments/main/overview", nil, &authC, 500))
	assertSanitized500("FaultC GET /session", reqFrom("198.51.100.18", "GET", "/api/v1/session", nil, &authC, 500))
	assertSanitized500("FaultC GET /me", reqFrom("198.51.100.18", "GET", "/api/v1/me", nil, &authC, 500))
	reqFrom("198.51.100.18", "POST", "/api/v1/logout", nil, &authC, 200)
	if sessionCount() != 0 {
		t.Fatalf("FaultC: expected 0 sessions after logout, got %d", sessionCount())
	}
	faultLoginC := reqFrom("198.51.100.19", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 500)
	assertSanitized500("FaultC POST /login", faultLoginC)
	if len(faultLoginC.Result().Cookies()) != 0 || sessionCount() != 0 {
		t.Fatalf("FaultC: failed login leaked cookies=%d or sessions=%d", len(faultLoginC.Result().Cookies()), sessionCount())
	}
	if _, err := db.Exec(`ALTER TABLE iam_auth_settings_fault RENAME TO iam_auth_settings`); err != nil {
		t.Fatal(err)
	}

	// 5. Normal recovery: sign in with temporary password -> change password -> re-login -> all normal routes succeed (200).
	recovAuth := extractAuth(reqFrom("198.51.100.20", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 200))
	const nextPass = "GateUser-NewPass!2026"
	reqFrom("198.51.100.20", "POST", "/api/v1/me/password", map[string]string{
		"current": created.TemporaryPassword, "new": nextPass,
	}, &recovAuth, 200)
	if sessionCount() != 0 {
		t.Fatalf("password change must revoke all sessions, got %d", sessionCount())
	}
	okLoginRec := reqFrom("198.51.100.21", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": nextPass,
	}, nil, 200)
	var okLogin struct {
		MustChangePassword bool `json:"mustChangePassword"`
	}
	if err := json.Unmarshal(okLoginRec.Body.Bytes(), &okLogin); err != nil || okLogin.MustChangePassword {
		t.Fatalf("expected mustChangePassword=false after password change, got %s (%v)", okLoginRec.Body.String(), err)
	}
	okAuth := extractAuth(okLoginRec)
	for _, p := range []string{
		"/api/v1/me",
		"/api/v1/session",
		"/api/v1/environments/main/overview",
		"/api/v1/me/navigation?environment=main",
		"/api/v1/me/permissions?environment=main",
		"/api/v1/environments",
		"/api/v1/environments/main/nodes",
		"/api/v1/me/sessions",
	} {
		reqFrom("198.51.100.21", "GET", p, nil, &okAuth, 200)
	}
	t.Log("evidence: fail-closed 500 on FaultA(password_updated_at)/FaultB(iam_mfa)/FaultC(iam_auth_settings) across AuthorizeMiddleware, /session, /me, /login (0 cookies, 0 sessions, 0 success audits); logout works; necessary exemptions & post-change recovery verified")
}

// /readyz reports not ready while the database schema version differs from this build's.
func TestReadyzChecksSchemaVersion(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "ReadyAdmin-Pass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	ready := func() (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
		return rec.Code, rec.Body.String()
	}
	if code, body := ready(); code != 200 {
		t.Fatalf("readyz on a current schema = %d %s", code, body)
	}
	// A newer schema than this build knows, as after an upgrade with an old build still serving.
	if _, err := db.Exec(`INSERT INTO store_schema_versions(version,name,checksum) VALUES (999999,'future','x')`); err != nil {
		t.Fatal(err)
	}
	if code, body := ready(); code != 503 || !strings.Contains(body, "999999") {
		t.Fatalf("readyz on a newer schema = %d %s, want 503 naming the version", code, body)
	}
	if _, err := db.Exec(`DELETE FROM store_schema_versions WHERE version=999999`); err != nil {
		t.Fatal(err)
	}
	if code, body := ready(); code != 200 {
		t.Fatalf("readyz after restoring the schema = %d %s", code, body)
	}
}

func TestP601PermVersionHeaderAndNavigationPaths(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "P601-AdminPass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "P601-AdminPass!2026",
	}, nil, 200, nil))

	// 1. Canonical menu paths match frontend routes (none of the 9 legacy stale paths remain).
	var menuResp struct {
		Items []menu.SystemMenuSettingView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/system/menus", nil, adminCookie, 200, &menuResp)
	wantPaths := map[string]string{
		"delivery.rules":      "/console/env/{env}/delivery/artifact-rules",
		"delivery.catalog":    "/console/env/{env}/delivery/service-catalog",
		"config.masterdata":   "/console/env/{env}/config/master-data",
		"config.dictionaries": "/console/env/{env}/config/dictionary",
		"ops.command":         "/console/env/{env}/ops/commands",
		"ops.records":         "/console/env/{env}/ops/runs",
		"ops.software":        "/console/env/{env}/ops/packages",
		"system.menus":        "/console/admin/navigation",
		"system.oplogs":       "/console/admin/operation-log",
	}
	gotPaths := map[string]string{}
	for _, it := range menuResp.Items {
		gotPaths[it.Key] = it.Path
	}
	for key, want := range wantPaths {
		if gotPaths[key] != want {
			t.Fatalf("menu %q path = %q, want %q", key, gotPaths[key], want)
		}
	}

	// 2. Provision dedicated member with manage on main and verify X-HiOPS-Perm-Version + Cache-Control.
	var created struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "p601-member", "name": "P601成员", "isAdmin": false,
	}, adminCookie, 201, &created)
	memberPass := "P601-MemberPass!2026"
	setFirstPassword(t, h, "p601-member", created.TemporaryPassword, memberPass)
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
		"level": "manage",
	}, adminCookie, 200, nil)
	memberCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "p601-member", "password": memberPass,
	}, nil, 200, nil))

	// Explicitly persist main as session environment, then check explicit empty ?environment= returns environmentId="".
	identityRequest(t, h, "POST", "/api/v1/session/environment", map[string]any{"environmentId": "main"}, memberCookie, 200, nil)
	var emptyNav struct {
		EnvironmentID string `json:"environmentId"`
	}
	emptyNavRec := identityRequest(t, h, "GET", "/api/v1/me/navigation?environment=", nil, memberCookie, 200, &emptyNav)
	if emptyNav.EnvironmentID != "" {
		t.Fatalf("explicit empty ?environment= returned environmentId=%q, want empty", emptyNav.EnvironmentID)
	}
	if emptyNavRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control=no-store on /me/navigation, got %q", emptyNavRec.Header().Get("Cache-Control"))
	}

	vManage := emptyNavRec.Header().Get(iam.PermVersionHeader)
	if vManage == "" {
		t.Fatalf("expected non-empty %s header", iam.PermVersionHeader)
	}
	meRec := identityRequest(t, h, "GET", "/api/v1/me", nil, memberCookie, 200, nil)
	if meRec.Header().Get(iam.PermVersionHeader) != vManage || meRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("/me header mismatch: ver=%q (want %q) cc=%q", meRec.Header().Get(iam.PermVersionHeader), vManage, meRec.Header().Get("Cache-Control"))
	}

	// 3. Active demotion manage -> read changes X-HiOPS-Perm-Version immediately (including on 403).
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
		"level": "read",
	}, adminCookie, 200, nil)
	audit403 := identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs", nil, memberCookie, 403, nil)
	vRead := audit403.Header().Get(iam.PermVersionHeader)
	if vRead == "" || vRead == vManage {
		t.Fatalf("expected %s to change after demote manage->read: before=%q after=%q", iam.PermVersionHeader, vManage, vRead)
	}

	// 4. Active removal from env changes X-HiOPS-Perm-Version immediately (including on 404 anti-enumeration).
	identityRequest(t, h, "DELETE", "/api/v1/system/environments/main/members/"+created.Account.ID, nil, adminCookie, 200, nil)
	audit404 := identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs", nil, memberCookie, 404, nil)
	vRemoved := audit404.Header().Get(iam.PermVersionHeader)
	if vRemoved == "" || vRemoved == vRead {
		t.Fatalf("expected %s to change after removing membership: before=%q after=%q", iam.PermVersionHeader, vRead, vRemoved)
	}
	// Omitted ?environment must not fall back to a revoked env.
	var omittedNav struct {
		EnvironmentID string `json:"environmentId"`
	}
	identityRequest(t, h, "GET", "/api/v1/me/navigation", nil, memberCookie, 200, &omittedNav)
	if omittedNav.EnvironmentID != "" {
		t.Fatalf("omitted ?environment after removal returned environmentId=%q, want empty", omittedNav.EnvironmentID)
	}

	// 5. Scoped isolation:
	//    - Restoring main membership exposes main metadata & env menu updates in X-HiOPS-Perm-Version;
	//    - Unrelated environment rename or platform-only menu update must NOT perturb this non-admin member's version;
	//    - Same-permission different user MUST produce a distinct X-HiOPS-Perm-Version (subject-bound);
	//    - Normal 200 business route does not pay permVersion header overhead.
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
		"level": "read",
	}, adminCookie, 200, nil)
	vRestoredRead := identityRequest(t, h, "GET", "/api/v1/me", nil, memberCookie, 200, nil).Header().Get(iam.PermVersionHeader)
	if vRestoredRead == "" || vRestoredRead == vRemoved {
		t.Fatalf("expected %s to change after restoring read membership: before=%q after=%q", iam.PermVersionHeader, vRemoved, vRestoredRead)
	}
	// Normal 200 business endpoint omits permVersion header (narrowed to refresh routes + denials).
	bizRec := identityRequest(t, h, "GET", "/api/v1/environments/main/delivery/projects", nil, memberCookie, 200, nil)
	if got := bizRec.Header().Get(iam.PermVersionHeader); got != "" {
		t.Fatalf("normal 200 business route should not emit %s, got %q", iam.PermVersionHeader, got)
	}

	// Create an unrelated environment that p601-member cannot access and rename it -> must NOT change member's version.
	var otherEnv struct{ ID string }
	identityRequest(t, h, "POST", "/api/v1/system/environments", map[string]any{
		"name": "无关环境初名", "class": "development",
	}, adminCookie, 201, &otherEnv)
	identityRequest(t, h, "PATCH", "/api/v1/system/environments/"+otherEnv.ID, map[string]any{
		"name": "无关环境新名", "class": "staging",
	}, adminCookie, 200, nil)
	if vAfterOther := identityRequest(t, h, "GET", "/api/v1/me", nil, memberCookie, 200, nil).Header().Get(iam.PermVersionHeader); vAfterOther != vRestoredRead {
		t.Fatalf("unrelated environment change must not alter member %s: before=%q after=%q", iam.PermVersionHeader, vRestoredRead, vAfterOther)
	}

	// Platform-only menu customization must NOT alter non-admin member's version.
	identityRequest(t, h, "PUT", "/api/v1/system/menus", map[string]any{
		"items": []map[string]any{{"key": "system.users", "displayName": "账号管理", "enabled": true, "showOrder": 20}},
	}, adminCookie, 200, nil)
	if vAfterPlatMenu := identityRequest(t, h, "GET", "/api/v1/me", nil, memberCookie, 200, nil).Header().Get(iam.PermVersionHeader); vAfterPlatMenu != vRestoredRead {
		t.Fatalf("platform-only menu update must not alter non-admin %s: before=%q after=%q", iam.PermVersionHeader, vRestoredRead, vAfterPlatMenu)
	}

	// Environment menu customization & visible environment metadata update DO bump member's version.
	identityRequest(t, h, "PUT", "/api/v1/system/menus", map[string]any{
		"items": []map[string]any{{"key": "audit", "displayName": "合规审计", "enabled": true, "showOrder": 5}},
	}, adminCookie, 200, nil)
	vMenu := identityRequest(t, h, "GET", "/api/v1/me", nil, memberCookie, 200, nil).Header().Get(iam.PermVersionHeader)
	if vMenu == "" || vMenu == vRestoredRead {
		t.Fatalf("expected %s to change after env menu update: before=%q after=%q", iam.PermVersionHeader, vRestoredRead, vMenu)
	}
	identityRequest(t, h, "PATCH", "/api/v1/system/environments/main", map[string]any{
		"name": "生产主环", "class": "production",
	}, adminCookie, 200, nil)
	vEnv := identityRequest(t, h, "GET", "/api/v1/me", nil, memberCookie, 200, nil).Header().Get(iam.PermVersionHeader)
	if vEnv == "" || vEnv == vMenu {
		t.Fatalf("expected %s to change after visible env metadata update: before=%q after=%q", iam.PermVersionHeader, vMenu, vEnv)
	}

	// Same-permission second member MUST have a distinct subject-bound X-HiOPS-Perm-Version.
	var peer struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "p601-peer-read", "name": "同权对端", "isAdmin": false,
	}, adminCookie, 201, &peer)
	peerPass := "P601-PeerPass!2026"
	setFirstPassword(t, h, "p601-peer-read", peer.TemporaryPassword, peerPass)
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+peer.Account.ID, map[string]any{
		"level": "read",
	}, adminCookie, 200, nil)
	peerCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "p601-peer-read", "password": peerPass,
	}, nil, 200, nil))
	vPeer := identityRequest(t, h, "GET", "/api/v1/me", nil, peerCookie, 200, nil).Header().Get(iam.PermVersionHeader)
	if vPeer == "" || vPeer == vEnv {
		t.Fatalf("same-permission distinct subjects must have distinct %s: member=%q peer=%q", iam.PermVersionHeader, vEnv, vPeer)
	}

	// 6. Platform admin demotion bumps X-HiOPS-Perm-Version immediately.
	var pa struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
		"username": "p601-pa", "name": "P601平台", "isAdmin": true,
	}, adminCookie, 201, &pa)
	paPass := "P601-PaPass!2026"
	setFirstPassword(t, h, "p601-pa", pa.TemporaryPassword, paPass)
	paCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "p601-pa", "password": paPass,
	}, nil, 200, nil))
	vPA := identityRequest(t, h, "GET", "/api/v1/me", nil, paCookie, 200, nil).Header().Get(iam.PermVersionHeader)
	identityRequest(t, h, "PATCH", "/api/v1/accounts/"+pa.Account.ID, map[string]any{"isAdmin": false}, adminCookie, 200, nil)
	vPADemoted := identityRequest(t, h, "GET", "/api/v1/me", nil, paCookie, 200, nil).Header().Get(iam.PermVersionHeader)
	if vPADemoted == "" || vPADemoted == vPA {
		t.Fatalf("expected %s to change after platform admin demotion: before=%q after=%q", iam.PermVersionHeader, vPA, vPADemoted)
	}
}
