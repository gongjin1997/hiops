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
	iammenu "hiops/internal/iam/menu"
	"hiops/internal/keyring"

	_ "github.com/lib/pq"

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

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/password"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit"

	// --- from auth_security_test.go ---
	"hiops/internal/delivery/wire"
	"hiops/internal/iam/menu"
	iamtoken "hiops/internal/iam/token"
	"hiops/internal/iam/totp"
)

func TestAuthLocalPasswordPolicyPostgres(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: "AuthAdmin-Pass!2026"})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	stored := func() string {
		t.Helper()
		var hash string
		if err := db.QueryRow(`SELECT password_hash FROM iam_users WHERE id='initial-admin' `).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		return hash
	}
	created := stored()
	if !strings.HasPrefix(created, "$argon2id$v=19$") {
		t.Fatal("initial password did not use Argon2id")
	}
	loginRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "AuthAdmin-Pass!2026",
	}, nil, 200, nil)
	adminCookie := identityCookie(loginRec)
	if stored() != created {
		t.Fatal("login rewrote password")
	}

	// 2. First login with a platform-issued temporary password (页面设计「首次改密」「用户管理」; P5-20 item 2):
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
	if !password.ValidPolicy(firstUser.TemporaryPassword) {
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

func TestAuthSettingsPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	const endpoint = "/api/v1/system/auth/settings"
	var initial map[string]int
	identityRequest(t, h, "GET", endpoint, nil, admin, 200, &initial)
	if len(initial) != 5 || initial["passwordExpiryDays"] != 90 || initial["passwordNoticeDays"] != 7 {
		t.Fatalf("登录策略初始值 %v", initial)
	}
	identityRequest(t, h, "PUT", endpoint, map[string]any{"enforceAdminMfa": true, "passwordExpiryDays": 40}, admin, 400, nil)
	identityRequest(t, h, "PUT", endpoint, map[string]int{}, admin, 400, nil)
	var got iam.AuthSettings
	identityRequest(t, h, "PUT", endpoint, map[string]int{"passwordNoticeDays": 0, "maxConcurrentSessions": 8}, admin, 200, &got)
	if got.PasswordExpiryDays != 90 || got.PasswordNoticeDays != 0 || got.MaxConcurrentSessions != 8 {
		t.Fatalf("首次局部保存结果 %v", got)
	}
	identityRequest(t, h, "PUT", endpoint, map[string]int{"idleTimeoutMinutes": 43}, admin, 200, &got)
	if got.IdleTimeoutMinutes != 43 || got.MaxConcurrentSessions != 8 || got.PasswordNoticeDays != 0 || got.AbsoluteTimeoutHours != 12 {
		t.Fatalf("局部保存覆盖了未提交的策略 %v", got)
	}
	if _, err := s.DB.Exec(`CREATE FUNCTION skip_auth_settings() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END; $$;
 CREATE TRIGGER skip_settings BEFORE UPDATE ON iam_auth_settings FOR EACH ROW EXECUTE FUNCTION skip_auth_settings()`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "PUT", endpoint, map[string]int{"idleTimeoutMinutes": 99}, admin, 500, nil)
	var saved iam.AuthSettings
	identityRequest(t, h, "GET", endpoint, nil, admin, 200, &saved)
	if saved != got {
		t.Fatalf("读取策略 %v 与保存结果 %v 不一致", saved, got)
	}
	var count int
	if err := s.DB.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='system.auth.settings.update' AND outcome='success'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("登录策略成功审计 %d, err=%v", count, err)
	}
}

func TestAuthTOTPMFAAndAdminOptIn(t *testing.T) {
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

	// 2. Login without TOTP fails (401 + MFA_REQUIRED), valid TOTP succeeds once,
	// replaying same or older TOTP step is rejected, strictly newer step succeeds, and recovery code works once.
	var mfaPrompt httpx.ErrorEnvelope
	identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "mfa-user", "password": "MFAUserPass!2026",
	}, nil, 401, &mfaPrompt)
	if mfaPrompt.Error.Code != "MFA_REQUIRED" || mfaPrompt.Error.Message == "" {
		t.Fatal("expected structured MFA challenge")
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
	// This case only checks lockout. A previous-period code can expire in transit.
	lockCode, err := totp.ComputeTOTPAt(lockSetup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var lockEnabled struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/mfa/enable", map[string]string{"code": lockCode}, lockUserCookie, 200, &lockEnabled)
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

	// 管理员与普通用户都可自选绑定双因素。
	var status map[string]any
	identityRequest(t, h, "GET", "/api/v1/me/mfa", nil, adminCookie, 200, &status)
	if _, present := status["required"]; present || status["enabled"] != false {
		t.Fatal("未绑定的管理员双因素状态不符")
	}
	identityRequest(t, h, "GET", "/api/v1/accounts", nil, adminCookie, 200, nil)
	var adminSetup struct{ Secret string }
	identityRequest(t, h, "POST", "/api/v1/me/mfa/setup", nil, adminCookie, 200, &adminSetup)
	adminCode, _ := totp.ComputeTOTPAt(adminSetup.Secret, time.Now())
	var adminEnabled struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	identityRequest(t, h, "POST", "/api/v1/me/mfa/enable", map[string]string{"code": adminCode}, adminCookie, 200, &adminEnabled)
	status = nil
	identityRequest(t, h, "GET", "/api/v1/me/mfa", nil, adminCookie, 200, &status)
	if _, present := status["required"]; present || status["enabled"] != true {
		t.Fatal("已绑定的管理员双因素状态不符")
	}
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
		req, _ := http.NewRequest("GET", srv.URL+"/api/v1/me", nil)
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
			"secret": "oidc-client-secret-01",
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

	// 2. autoProvision=true creates the account and issues session + CSRF.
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
	// Verify JIT auto-provisioned user has default read level in main (groups of the identity provider grant nothing).
	readResp, err := browser.Get(appSrv.URL + "/api/v1/environments/main/config-center/files")
	if err != nil {
		t.Fatal(err)
	}
	readResp.Body.Close()
	if readResp.StatusCode != 200 {
		t.Fatalf("expected OIDC auto-provisioned user to read configs (200), got %d", readResp.StatusCode)
	}
	cfgReq, _ := http.NewRequest("POST", appSrv.URL+"/api/v1/environments/main/config-center/files", strings.NewReader(`{"name":"sso-cfg","content":"ok"}`))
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
		},
		"secret": "SvcBindPass!2026",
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

	// Valid LDAP login creates a read-only user. Its memberOf groups grant nothing.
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
	// The new user gets the default read level in main and may not read the audit log.
	relResp, err := userClient.Get(appSrv.URL + "/api/v1/environments/main/deploy/records")
	if err != nil {
		t.Fatal(err)
	}
	relResp.Body.Close()
	if relResp.StatusCode != 200 {
		t.Fatalf("expected LDAP auto-provisioned user to read deployments (200), got %d", relResp.StatusCode)
	}
	auditResp, err := userClient.Get(appSrv.URL + "/api/v1/environments/main/audit-logs")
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

func TestSecureLoginCookies(t *testing.T) {
	db := openTestDB(t)
	const adminPass = "secure-cookie-admin-password"
	start := func() http.Handler {
		t.Helper()
		s, err := New(t.Context(), db, Options{AdminPassword: adminPass, SecureCookie: true})
		if err != nil {
			t.Fatal(err)
		}

		return s.Handler(http.NotFoundHandler())
	}
	h := start()
	r := identityRequest(t, h, "POST", httpx.APIV1Prefix+"/login", map[string]string{"username": "admin", "password": adminPass}, nil, 200, nil)
	cookies := r.Result().Cookies()
	if len(cookies) != 2 || cookies[0].Name != sessionCookieName || !cookies[0].Secure || !cookies[0].HttpOnly ||
		cookies[1].Name != httpx.CSRFCookieName || !cookies[1].Secure || cookies[1].HttpOnly {
		t.Fatalf("missing local secure session+csrf cookies: %+v", cookies)
	}
	identityRequest(t, h, "GET", httpx.APIV1Prefix+"/me", nil, &http.Cookie{Name: "relay_session", Value: cookies[0].Value}, 401, nil)
	// A restart keeps the session.
	identityRequest(t, start(), "GET", httpx.APIV1Prefix+"/me", nil, cookies[0], 200, nil)
}

func TestSystemMemberLevelRecoveryPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	env := createProjectionEnvironment(t, h, admin, "成员级别验收")
	target := grantProjectionUser(t, h, admin, env, "level-member", "read")
	manager := grantProjectionUser(t, h, admin, env, "level-manager", "manage")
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
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND actor_id=$2 AND action IN ('environment.member.set','environment.member.remove')`, env, manager.ID).Scan(&changes); err != nil || changes != 5 {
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
	s, err := New(context.Background(), db, Options{AdminPassword: "test-admin-129837465", DSN: dsn})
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
	do(a, "GET", "/environments/main/config-center/files", nil, 401)
	do(a, "POST", "/login", map[string]string{"username": "admin", "password": "test-admin-129837465"}, 200)
	newP := do(a, "POST", "/system/environments", map[string]string{"name": "environment2", "class": "staging"}, 201)["id"].(string)
	readerID := provisionEnvironmentMember(t, func(method, path, raw string, status int) map[string]any {
		return do(a, method, strings.TrimPrefix(path, testNativeAPI), json.RawMessage(raw), status)
	}, func(username, temporary, password string) {
		first := client()
		do(first, "POST", "/login", map[string]string{"username": username, "password": temporary}, 200)
		do(first, "POST", "/me/password", map[string]string{"current": temporary, "new": password}, 200)
	}, "main", "reader", "Reader", "reader-test-1298374", "read")
	readerLevelPath := "/system/environments/main/members/" + readerID
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(b, "GET", "/environments/main/config-center/files", nil, 200)
	do(b, "POST", "/environments/main/config-center/files", map[string]string{}, 403)
	do(b, "GET", fmt.Sprintf("/environments/%s/config-center/files", newP), nil, 404)
	do(a, "PATCH", "/accounts/"+readerID, map[string]bool{"isAdmin": true}, 200)
	do(b, "GET", "/accounts", nil, 200)
	// Z3: platform admin has access to all environments without needing an iam_memberships row.
	do(b, "GET", fmt.Sprintf("/environments/%s/config-center/files", newP), nil, 200)
	do(a, "PATCH", "/accounts/"+readerID, map[string]bool{"isAdmin": false}, 200)
	do(b, "GET", "/accounts", nil, 403)
	do(b, "GET", fmt.Sprintf("/environments/%s/config-center/files", newP), nil, 404)
	do(a, "PUT", readerLevelPath, map[string]string{"level": "operate"}, 200)
	do(b, "POST", "/environments/main/config-center/files", map[string]string{"name": "feature", "content": "{}"}, 201)
	c := client()
	do(c, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(b, "POST", "/logout", nil, 200)
	do(b, "GET", "/environments/main/config-center/files", nil, 401)
	do(c, "GET", "/environments/main/config-center/files", nil, 200)
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(c, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 200)
	do(b, "POST", "/me/password", map[string]string{"current": "reader-test-1298374", "new": "Reader-Next-Pass-01"}, 200)
	do(c, "GET", "/environments/main/config-center/files", nil, 401)
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "reader-test-1298374"}, 401)
	do(b, "POST", "/login", map[string]string{"username": "reader", "password": "Reader-Next-Pass-01"}, 200)
	do(a, "PUT", readerLevelPath, map[string]string{"level": "manage"}, 200)
	do(b, "PUT", "/system/environments/main/members/unregistered", map[string]string{"level": "read"}, 404)
}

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
	read(do("GET", httpx.APIV1Prefix+"/accounts", nil, nil), 401, nil)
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
	if next.TemporaryPassword == "" || next.TemporaryPassword == first.TemporaryPassword || !password.ValidPolicy(next.TemporaryPassword) {
		t.Fatal("new credential")
	}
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
	read(do("GET", httpx.APIV1Prefix+"/me", nil, user), 401, nil)
	read(login("deployer", password), 401, nil)
	read(do("POST", path+"/credential", nil, admin), 409, nil)
	read(do("PATCH", path, map[string]bool{"enabled": true}, admin), 200, nil)
	l = login("deployer", password)
	read(l, 200, nil)
	var reset credentialResult
	read(do("POST", path+"/credential", nil, admin), 200, &reset)
	read(do("GET", httpx.APIV1Prefix+"/me", nil, cookieOf(l)), 401, nil)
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
	callCookie("PUT", "/api/v1/system/environments/main/members/"+opUser.Account.ID, map[string]string{"level": "operate"}, adminSess, adminCSRF, 200, nil)
	callCookie("PUT", "/api/v1/system/environments/"+env2.ID+"/members/"+opUser.Account.ID, map[string]string{"level": "operate"}, adminSess, adminCSRF, 200, nil)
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
	callBearer("GET", "/api/v1/environments/main/deploy/records?kind=release", nil, pat.Token, "10.1.2.3", 200, nil)
	callBearer("GET", "/api/v1/environments/"+env2.ID+"/deploy/records?kind=release", nil, pat.Token, "10.1.2.3", 200, nil)
	callBearer("GET", "/api/v1/accounts", nil, pat.Token, "10.1.2.3", 403, nil)
	// Write with Bearer works even with StrictCSRF: true!
	callBearer("POST", "/api/v1/environments/main/config-center/files", map[string]any{
		"name": "pat-cfg", "content": "ok",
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
	callBearer("POST", "/api/v1/environments/main/config-center/files", map[string]any{
		"name": "pat-cfg-denied", "content": "no",
	}, pat.Token, "10.1.2.4", 403, nil)
	// Read still works because read member holds deploy.record:read.
	callBearer("GET", "/api/v1/environments/main/deploy/records?kind=release", nil, pat.Token, "10.1.2.4", 200, nil)

	// 5. Revocation immediately invalidates the PAT (401).
	callCookie("DELETE", "/api/v1/me/tokens/"+pat.Item.ID, nil, opSess, opCSRF, 200, nil)
	callBearer("GET", "/api/v1/environments/main/deploy/records?kind=release", nil, pat.Token, "10.1.2.4", 401, nil)
}

func TestPersonalTokenReadsConfigFiles(t *testing.T) {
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

	sealedFile, err := keyring.SealCredential(credKey, "config/main/cfg-file-1", "db.host=10.0.0.10\ndb.port=5432\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO config_files(environment_id,id,application,file_name,current_version) VALUES('main','cfg-file-1','order-svc','app.properties',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO config_file_revisions(environment_id,file_id,revision,version_id,contents) VALUES('main','cfg-file-1',1,'cfg-file-1-r1',$1)`, sealedFile); err != nil {
		t.Fatal(err)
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
	doBearer("GET", "/api/v1/environments/main/config-center/files/fetch?group=order-svc", pat.Token, 200, &fetched)
	if len(fetched.Items) != 1 || fetched.Items[0].Name != "app.properties" || !strings.Contains(fetched.Items[0].Content, "db.host=10.0.0.10") {
		t.Fatalf("unexpected fetched config files: %+v", fetched)
	}
	// 应用文件从实际配置接口写入，按应用和文件名只取本环境的当前修订。
	if _, err := db.Exec(`INSERT INTO env_apps(environment_id,slug,name) VALUES ('main','order-svc','订单')`); err != nil {
		t.Fatal(err)
	}
	testkit.AddEnvironment(t, db, "outside")
	if _, err := db.Exec(`INSERT INTO config_files(environment_id,id,application,file_name,current_version) VALUES ('outside','outside','order-svc','orders.yaml',1);
 INSERT INTO config_file_revisions(environment_id,file_id,revision,version_id,contents,content_encoding) VALUES ('outside','outside',1,'outside-r1','other','utf8')`); err != nil {
		t.Fatal(err)
	}
	var created struct {
		ID string `json:"id"`
	}
	doAdmin("POST", "/api/v1/environments/main/config-center/files", map[string]any{"name": "orders.yaml", "application": "order-svc", "content": "limit: 4"}, 201, &created)
	doAdmin("PUT", "/api/v1/environments/main/config-center/files/"+created.ID, map[string]any{"expectedVersion": 1, "content": "limit: 8"}, 200, nil)
	const files = "/api/v1/environments/main/config-center/files/fetch?group="
	doBearer("GET", files+"order-svc&file=orders.yaml", pat.Token, 200, &fetched)
	if fetched.Environment != "main" || fetched.Group != "order-svc" || len(fetched.Items) != 1 || fetched.Items[0].Content != "limit: 8" {
		t.Fatalf("wrong current revision: %+v", fetched)
	}
	doBearer("GET", files+"other-svc", pat.Token, 200, &fetched)
	if len(fetched.Items) != 0 {
		t.Fatal("unexpected files for different application")
	}
	doBearer("GET", files, pat.Token, 422, nil)
	doBearer("GET", files+"order-svc&group=other", pat.Token, 400, nil)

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
	doBearer("GET", files+"order-svc", pat.Token, 401, nil)
}

var routeParamPattern = regexp.MustCompile(`\{([^}]+)\}`)

func substituteMatrixPath(pattern string) string {
	return routeParamPattern.ReplaceAllStringFunc(pattern, func(match string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(match, "{"), "}")
		switch name {
		case "environment":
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

	specs := s.Routes.Specs()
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
		case httpx.ScopePlatform, httpx.ScopeEnvironment:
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
		if seen[key] || spec.Pattern == "/logout" {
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

	// Script removal is a revocation in the current contract.
	for method, path := range map[string]string{"GET": "/ops/scripts", "POST": "/ops/scripts", "PUT": "/ops/scripts/{scriptId}", "REVOKE": "/ops/scripts/{scriptId}/actions/revoke"} {
		verb := method
		if method == "REVOKE" {
			verb = "POST"
		}
		if !slices.ContainsFunc(specs, func(spec httpx.RouteSpec) bool {
			return spec.Method == verb && spec.Pattern == "/environments/{environment}"+path
		}) {
			t.Errorf("missing script route in matrix %s %s", verb, path)
		}
	}
	// Verify platform_admin WITHOUT any environment membership CAN access all environment routes (任务书 2.2 / Z3)!
	for _, envRoute := range []string{
		"/api/v1/environments/main/overview",
		"/api/v1/environments/main/deploy/records",
		"/api/v1/environments/main/audit-logs",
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
		if seenRevoked[key] || spec.Pattern == "/logout" {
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

	if !paPerms.IsPlatformAdmin || paPerms.Level != "manage" || len(paPerms.PlatformPermissions) != 10 || len(paPerms.EnvPermissions) != len(perm.EnvPermissionsForLevel(perm.LevelManage)) || !slices.Contains(paPerms.EnvPermissions, perm.PermAuditLogRead) {
		t.Fatalf("unexpected platform_admin /me/permissions: %+v", paPerms)
	}
	if mgrPerms.IsPlatformAdmin || mgrPerms.Level != "manage" || len(mgrPerms.PlatformPermissions) != 0 || len(mgrPerms.EnvPermissions) != len(perm.EnvPermissionsForLevel(perm.LevelManage)) || !slices.Contains(mgrPerms.EnvPermissions, perm.PermAuditLogRead) {
		t.Fatalf("unexpected manage /me/permissions: %+v", mgrPerms)
	}
	var permCatalog iam.PermissionCatalog
	identityRequest(t, h, "GET", "/api/v1/system/permissions", nil, pAdminCookie, 200, &permCatalog)
	if want := len(perm.AllPermissions()); len(permCatalog.Items) != want {
		t.Fatalf("permission catalog: got %d, want %d", len(permCatalog.Items), want)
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
	if levelCount["platform"] != 10 || levelCount["manage"] != 9 || levelCount["read"] != 15 || levelCount["operate"] != 28 {
		t.Fatalf("unexpected level counts in permission catalog: %v", levelCount)
	}
	identityRequest(t, h, "GET", "/api/v1/system/permissions", nil, manageCookie, 403, nil)
	if !slices.Contains(opPerms.EnvPermissions, perm.PermCMDBUseWrite) || slices.Contains(opPerms.EnvPermissions, perm.PermCMDBGroupWrite) || slices.Contains(rdPerms.EnvPermissions, perm.PermCMDBUseWrite) {
		t.Fatal("使用登记需要操作权限，动态分组需要管理权限")
	}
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
		var current mePermsResp
		identityRequest(t, h, "GET", "/api/v1/me?environment=main", nil, test.cookie, 200, &current)
		if current.Level != test.level || current.IsPlatformAdmin != test.platform {
			t.Fatal("current session role", current)
		}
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

	// 2. GET /api/v1/system/menus returns 48 canonical items (10 top-level + 38 second-level, including delivery.versions), no visibility field.
	var menuResp struct {
		Items []menu.SystemMenuSettingView `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/system/menus", nil, adminCookie, 200, &menuResp)
	if len(menuResp.Items) != 48 {
		t.Fatalf("expected 48 canonical menu items (10+38), got %d", len(menuResp.Items))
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
	if len(navResp.Items) != 10 {
		t.Fatalf("expected 10 groups for initial admin (9 env + 1 system), got %d", len(navResp.Items))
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
		"level": "operate",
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
	if err := db.QueryRow(`SELECT count(*) FROM iam_memberships WHERE environment_id='main' AND user_id=$1`, u1ID).Scan(&viewRows); err != nil || viewRows != 0 {
		t.Fatalf("expected 0 rows in iam_memberships after removing member, got %d (err=%v)", viewRows, err)
	}
	u1Cookie = loginAs("ss-user1", u1Pass)
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, u1Cookie, http.StatusNotFound, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s1-revoked", "type": "shell", "content": "echo no",
	}, u1Cookie, http.StatusNotFound, nil)

	// Scenario 2: operate level writes, and removing the member takes everything back.
	u2ID, u2Pass := provisionUser("ss-user2", false)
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
		OK bool `json:"ok"`
	}
	identityRequest(t, h, "DELETE", "/api/v1/system/environments/main/members/"+u2ID, nil, adminCookie, 200, &removeResp)
	if !removeResp.OK {
		t.Fatalf("expected ok=true on DELETE /members, got %+v", removeResp)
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
	var currentLevel string
	if err := db.QueryRow(`SELECT level FROM iam_memberships WHERE environment_id='main' AND user_id=$1`, u3ID).Scan(&currentLevel); err != nil || currentLevel != "operate" {
		t.Fatalf("expected operate membership, got %q (err=%v)", currentLevel, err)
	}
	u3Cookie := loginAs("ss-user3", u3Pass)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName": "ss-s3-member-operate", "type": "shell", "content": "echo ok",
	}, u3Cookie, 201, nil)

	// Scenario 4: initial-admin, env creator, platform admin revocation via PATCH /accounts/{id}, and AdminInitAccount.
	var createdEnv environmentView
	identityRequest(t, h, "POST", "/api/v1/system/environments", map[string]string{
		"name": "新业务环境", "class": "staging",
	}, adminCookie, 201, &createdEnv)
	if err := db.QueryRow(`SELECT level FROM iam_memberships WHERE environment_id=$1 AND user_id='initial-admin'`, createdEnv.ID).Scan(&currentLevel); err != nil || currentLevel != "manage" {
		t.Fatalf("expected creator manage membership, got %q (err=%v)", currentLevel, err)
	}
	u4ID, u4Pass := provisionUser("ss-padmin", true)
	u4Cookie := loginAs("ss-padmin", u4Pass)
	identityRequest(t, h, "GET", "/api/v1/accounts", nil, u4Cookie, 200, nil)
	identityRequest(t, h, "PATCH", "/api/v1/accounts/"+u4ID, map[string]bool{"isAdmin": false}, adminCookie, 200, nil)
	u4Cookie = loginAs("ss-padmin", u4Pass)
	identityRequest(t, h, "GET", "/api/v1/accounts", nil, u4Cookie, http.StatusForbidden, nil)

	// iam.AdminInitAccount creates a platform admin who also manages the default environment.
	initDB := testkit.Platform(t)
	initRes, err := iam.AdminInitAccount(t.Context(), initDB, "bootadmin", "初始平台管理员")
	if err != nil {
		t.Fatalf("AdminInitAccount: %v", err)
	}
	var initLevel string
	if err := initDB.QueryRow(`SELECT m.level FROM iam_users u JOIN iam_memberships m ON m.user_id=u.id AND m.environment_id='main' WHERE u.id=$1 AND u.is_admin`, initRes.UserID).Scan(&initLevel); err != nil || initLevel != perm.MemberLevelManage {
		t.Fatalf("AdminInitAccount: level %q in the default environment (err=%v)", initLevel, err)
	}

	// Issue 21a / Z3: DB read failure when querying iam_memberships MUST fail closed.
	dec, evalErr := iam.Evaluate(t.Context(), failingEnvClassQueryer{db: db}, iam.AuthzRequest{
		SubjectID:  u3ID,
		ScopeType:  perm.ScopeEnvironment,
		EnvID:      "main",
		Permission: perm.PermOpsScriptWrite,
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
			opts := app.Options{DSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), AdminPassword: testEnvironmentPassword,
				Delivery: wire.Options{CredentialKey: strings.Repeat("5a", 32), VersionSourceDir: t.TempDir()}}
			if configured {
				opts.SoftwarePackageRoot = t.TempDir()
			}
			s, err := app.New(t.Context(), openTestDB(t), opts)
			if err != nil {
				t.Fatal(err)
			}

			// Startup already ran recovery. Exercise an explicit early lookup too.
			if configured {
				if _, err := s.Versions.CleanupStaleImports(t.Context()); err != nil {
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
				t.Logf("%s: %d paths, %d registered operations, %d schemas, both authorized lists HTTP 200", label, len(got.Paths), len(s.Routes.Specs()), len(got.Components.Schemas))
				if !bytes.Equal(encode(got), encode(want)) || len(s.Routes.Specs()) != len(specs) {
					t.Errorf("%s OpenAPI differs from offline: missing %v, changed %v", label, missing, changed)
				}
			}
			first := s.Handler(nil)
			inspect("first", first)
			cached := s.Versions
			inspect("rebuilt", s.Handler(nil))
			if s.Versions != cached {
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

	cached := s.Versions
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
	if got := s.Versions; got != cached || got.Routes == nil || len(got.Routes.Specs()) != len(s.Routes.Specs()) {
		t.Error("version service lost its server registry")
	}
	h := s.Handler(nil)
	identityRequest(t, h, "GET", "/login", nil, nil, http.StatusNotFound, nil)
	cookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil))
	// A validation failure exercises the real idempotency middleware without
	// importing a manifest. The key is scoped to this isolated test database.
	for i, body := range []string{"{}", "{}", `{"sourcePath":""}`} {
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
	specs := s.Routes.Specs()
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

	// Check the request schemas used by real operations.
	for _, tc := range []struct{ method, path, fields string }{
		{"post", "/login", "password recoveryCode"},
		{"post", "/me/password", "current new"},
		{"put", "/system/integrations/{kind}", "credentials"},
		{"put", "/environments/{environment}/integrations/{kind}", "credentials"},
	} {
		op := doc.Paths[tc.path][tc.method].(map[string]any)
		schema := op["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		props := openapi.ResolveSchemaRef(schema, doc.Components.Schemas)["properties"].(map[string]any)
		for _, field := range strings.Fields(tc.fields) {
			prop, _ := props[field].(map[string]any)
			if prop["writeOnly"] != true {
				t.Fatalf("%s %s field %s must be writeOnly", tc.method, tc.path, field)
			}
		}
	}

	// 4. Verify generated frontend/src/api/schema.d.ts is up-to-date (zero drift).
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
	for _, path := range []string{"/bootstrap", "/me", "/me/navigation", "/environments", "/system/environments"} {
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
	tsPath := filepath.Join("..", "..", "..", "..", "frontend", "src", "api", "schema.d.ts")
	gotBytes, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatalf("read %s: %v (run: go run ./tools/genapitypes)", tsPath, err)
	}
	if string(gotBytes) != wantTS {
		t.Fatalf("%s is out of date with /api/v1/openapi.json; run: go run ./tools/genapitypes", tsPath)
	}
}

func TestWritesByMembersAndTokensPostgres(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "Matrix-Subject-Pass!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("6b", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	adminCookie := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "Matrix-Subject-Pass!2026",
	}, nil, 200, nil))

	// Provision a read user and an operate user (with personal token) via /members.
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

	// 1. store.AuthorizeChange looks only at the membership of an active user.
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	denied := httpx.ReleaseConflict("denied")
	if err := store.AuthorizeChange(context.Background(), tx, "main", "nobody", perm.LevelRead, denied); err == nil {
		t.Fatal("AuthorizeChange must reject an unknown user")
	}
	ctx := store.WithSubjectType(context.Background(), store.SubjectTypeUser)
	for _, level := range []perm.Level{perm.LevelRead, perm.LevelOperate} {
		if err := store.AuthorizeChange(ctx, tx, "main", opID, level, denied); err != nil {
			t.Fatalf("active operator must have %s access: %v", level, err)
		}
	}
	for _, level := range []perm.Level{perm.LevelManage, perm.LevelPlatform, perm.LevelNone} {
		if err := store.AuthorizeChange(ctx, tx, "main", opID, level, denied); err != denied {
			t.Fatalf("unexpected decision for level %d: %v", level, err)
		}
	}
	_ = tx.Rollback()

	// 2. Test representative write routes across user cookie and personal_token.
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

	// Viewer denied on current delivery project write; operator PAT allowed past IAM; an unknown token rejected (401).
	if rec := callWrite("POST", "/api/v1/environments/main/delivery/projects", `{}`, viewerCookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer expected 403 on current project create, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := callWrite("POST", "/api/v1/environments/main/delivery/projects", `{}`, nil, patWrite.Token); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("operator PAT must pass IAM on current project create, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := callWrite("POST", "/api/v1/environments/main/delivery/projects", `{}`, nil, "hiops_sa_retired-disabled-token"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown token expected 401 on current project create, got %d %s", rec.Code, rec.Body.String())
	}

	// Operator (cookie or PAT) MUST be denied on current platform upgrade write (requires system.upgrade:execute).
	if rec := callWrite("POST", "/api/v1/system/upgrades/actions/start", `{}`, opCookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operate member expected 403 on current platform upgrade start, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := callWrite("POST", "/api/v1/system/upgrades/actions/start", `{}`, nil, patWrite.Token); rec.Code != http.StatusForbidden {
		t.Fatalf("operate PAT expected 403 on current platform upgrade start, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Write operation via personal_token on /api/v1 must record signed audit with exact subject, object, action.
	patCfgReq := httptest.NewRequest("POST", "/api/v1/environments/main/config-center/files", bytes.NewReader([]byte(`{"name":"pat-audit-cfg","content":"KEY=pat"}`)))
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
WHERE environment_id='main' AND actor_id=$1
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

	specs := s.Routes.Specs()
	seen := map[string]bool{}
	for _, spec := range specs {
		key := spec.Method + " " + spec.Pattern
		if seen[key] || spec.Pattern == "/logout" || spec.Scope == httpx.ScopePublic || spec.Scope == httpx.ScopeAuthenticated {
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

func TestZ7G07RetiredRoutesPermissionsMenusAndOpenAPI(t *testing.T) {
	// 1. OpenAPI contract (G07): zero approval/group/service-account/policy/binding/role/change paths.
	doc := app.CollectOpenAPIDocument()
	forbiddenPathSubstrings := []string{
		"/approvals",
		"/approval-policies",
		"/approval-channels",
		"/operation-risk",
		"/system/groups",
		"/system/service-accounts",
		"/system/bindings",
		"/environments/{environment}/bindings",
		"/environments/{environment}/policies",
		"/system/environments/{environment}/policies",
		"/apps/{app}/access",
		"/scripts/approve",
		"/actions/approve",
		"/actions/submit",
		"/environments/{environment}/changes",
		"/system/roles",
		"/account/revoke",
		"/software-artifacts",
		"/scripts/import-legacy",
		"/template-attachments",
		"/environments/{environment}/inventory",
		"/environments/{environment}/operations",
	}
	for path := range doc.Paths {
		for _, sub := range forbiddenPathSubstrings {
			if strings.Contains(path, sub) {
				t.Errorf("G07/Z7: OpenAPI path %q must be removed (matched %q)", path, sub)
			}
		}
	}
	if _, ok := doc.Components.Schemas["ApprovalItem"]; ok {
		t.Errorf("G07/Z7: ApprovalItem schema must be removed from OpenAPI")
	}

	// 2. Verify retired HTTP endpoints actually return 404 on the mux.
	srv, _ := projectionServer(t, Options{})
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
		{"GET", "/api/v1/system/roles"},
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
		{"GET", "/api/v1/environments/main/releases"},
		{"GET", "/api/v1/environments/main/deploy/stacks"},
		{"GET", "/api/v1/environments/main/changes"},
		{"GET", "/api/v1/environments/main/changes/c1"},
		{"GET", "/api/v1/session"},
		{"POST", "/api/v1/account/revoke"},
		{"GET", "/api/v1/environments/main/inventory"},
		{"GET", "/api/v1/environments/main/software-artifacts"},
		{"GET", "/api/v1/environments/main/ops/jobs"},
	}
	for _, tc := range retiredRequests {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("Z7: retired route %s %s returned %d, want 404", tc.method, tc.path, rec.Code)
		}
	}

	// 3. Retired permissions removed from catalog.
	for _, retiredPerm := range []string{
		"cmdb.request:create",
		"approval.request:create",
		"approval.request:decide",
		"ops.script:approve",
		"release.change:accept",
		"node.salt:write",
	} {
		if perm.ValidPermission(retiredPerm) {
			t.Errorf("Z7: retired permission %q must not exist in catalog", retiredPerm)
		}
	}

	// 4. Navigation catalog matches DESIGN.md「导航」 (10 top-level + 38 second-level = 48 items).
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
	if topCount != 10 || childCount != 38 {
		t.Errorf("Z7: expected 10 top-level + 38 second-level menus, got %d + %d", topCount, childCount)
	}
}

// TestP520Item2PasswordStatusReadFailureFailClosedPostgres verifies P5-20 #2 fail-closed protection
// across auth_policy.passwordStatus, authz.AuthorizeMiddleware, identity.login, and rbac_api.handleMeProfile
// in an isolated PostgreSQL schema:
//   - Necessary forced-change exemptions (/bootstrap, /me, /me/password, /logout) work,
//     while non-exempt routes (/environments/main/overview, /me/navigation, /me/permissions, /ui/header/*, /me/tokens, /me/mfa/setup, /me/sessions) return 403;
//   - On any passwordStatus read error (iam_users.password_updated_at fault, iam_mfa fault, or iam_auth_settings fault),
//     protected routes, /me, and /login all fail closed (HTTP 500, sanitized, never fake healthy 200);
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

	// Signing out works during a forced change and ends the session.
	reqFrom("198.51.100.10", "POST", "/api/v1/logout", nil, &firstAuth, 200)
	if sessionCount() != 0 {
		t.Fatalf("expected 0 sessions after /logout, got %d", sessionCount())
	}
	reqFrom("198.51.100.10", "GET", "/api/v1/me", nil, &firstAuth, 401)

	// Re-login so we have a valid forced-change cookie for read-failure fault tests.
	authA := extractAuth(reqFrom("198.51.100.11", "POST", "/api/v1/login", map[string]string{
		"username": "gate-user", "password": created.TemporaryPassword,
	}, nil, 200))

	// 2. Fault A: Corrupt password_updated_at to NULL in isolated test DB so SessionActor, verifyAccountPassword,
	//    checkTemporaryPassword, VerifyUserMFA, and effectiveAccess all succeed, and ONLY passwordStatusWith fails.
	if _, err := db.Exec(`ALTER TABLE iam_users ALTER COLUMN password_updated_at DROP NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE iam_users SET password_updated_at=NULL WHERE id=$1`, created.Account.ID); err != nil {
		t.Fatal(err)
	}
	assertSanitized500("FaultA AuthorizeMiddleware", reqFrom("198.51.100.12", "GET", "/api/v1/environments/main/overview", nil, &authA, 500))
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

// /readyz reports not ready while the database structure differs from the one this build creates.
func TestReadyzChecksSchema(t *testing.T) {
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
	if _, err := db.Exec(`UPDATE schema_version SET checksum='x'||checksum`); err != nil {
		t.Fatal(err)
	}
	if code, body := ready(); code != 503 || !strings.Contains(body, "数据库结构") {
		t.Fatalf("readyz on another structure = %d %s", code, body)
	}
	if _, err := db.Exec(`UPDATE schema_version SET checksum=substr(checksum,2)`); err != nil {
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

	// A quiet shell refresh only needs the same revision as the full profile.
	probe := func(want string) {
		t.Helper()
		rec := identityRequest(t, h, "HEAD", "/api/v1/me", nil, memberCookie, 200, nil)
		if rec.Header().Get(iam.PermVersionHeader) != want || rec.Header().Get("Cache-Control") != "no-store" || rec.Body.Len() != 0 {
			t.Fatalf("profile probe: same revision=%t, cache=%q, body bytes=%d", rec.Header().Get(iam.PermVersionHeader) == want, rec.Header().Get("Cache-Control"), rec.Body.Len())
		}
	}
	identityRequest(t, h, "HEAD", "/api/v1/me", nil, nil, 401, nil)
	probe(vManage)

	// 3. Active demotion manage -> read changes X-HiOPS-Perm-Version immediately (including on 403).
	identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
		"level": "read",
	}, adminCookie, 200, nil)
	audit403 := identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs", nil, memberCookie, 403, nil)
	vRead := audit403.Header().Get(iam.PermVersionHeader)
	probe(vRead)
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
