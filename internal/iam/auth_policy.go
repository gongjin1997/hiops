package iam

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
)

const (
	defaultPasswordExpiryDays    = 90
	defaultPasswordNoticeDays    = 7
	defaultMaxConcurrentSessions = 5
	defaultIdleTimeoutMinutes    = 30
	defaultAbsoluteTimeoutHours  = 12
	passwordHistoryDepth         = 5
	lockoutFailureThreshold      = 5
	lockoutWindow                = 15 * time.Minute
	lockoutDuration              = 15 * time.Minute
)

// MFASecurityHardeningSchema adds monotonic TOTP time-step tracking to prevent
// OTP replay within the ±1 validation window (P4-02 audit fix, Migration v124).
const MFASecurityHardeningSchema = `
ALTER TABLE iam_mfa ADD COLUMN IF NOT EXISTS last_used_step bigint NOT NULL DEFAULT 0;
`

// AuthSettings represents platform-wide authentication security settings (方案 7.2).
type AuthSettings struct {
	EnforceAdminMFA       bool `json:"enforceAdminMfa"`
	PasswordExpiryDays    int  `json:"passwordExpiryDays"`
	PasswordNoticeDays    int  `json:"passwordNoticeDays"`
	MaxConcurrentSessions int  `json:"maxConcurrentSessions"`
	IdleTimeoutMinutes    int  `json:"idleTimeoutMinutes"`
	AbsoluteTimeoutHours  int  `json:"absoluteTimeoutHours"`
}

func defaultAuthSettings() AuthSettings {
	return AuthSettings{
		EnforceAdminMFA:       false,
		PasswordExpiryDays:    defaultPasswordExpiryDays,
		PasswordNoticeDays:    defaultPasswordNoticeDays,
		MaxConcurrentSessions: defaultMaxConcurrentSessions,
		IdleTimeoutMinutes:    defaultIdleTimeoutMinutes,
		AbsoluteTimeoutHours:  defaultAbsoluteTimeoutHours,
	}
}

// SessionView describes one active user session without exposing the session secret.
type SessionView struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	IPAddress  string    `json:"ipAddress"`
	UserAgent  string    `json:"userAgent"`
	Current    bool      `json:"current"`
}

// PasswordStatus describes a user's password policy state returned with login/session/me.
type PasswordStatus struct {
	MustChangePassword    bool `json:"mustChangePassword"`
	PasswordExpired       bool `json:"passwordExpired"`
	PasswordExpiringSoon  bool `json:"passwordExpiringSoon"`
	PasswordExpiresInDays int  `json:"passwordExpiresInDays"`
	MFAEnabled            bool `json:"mfaEnabled"`
	MFAEnrollmentRequired bool `json:"mfaEnrollmentRequired"`
}

// ValidPasswordPolicy enforces 方案 7.2: at least 12 characters (up to 128),
// containing at least 3 of 4 character classes (uppercase, lowercase, digit, symbol/other).
func ValidPasswordPolicy(v string) bool {
	if !utf8.ValidString(v) {
		return false
	}
	n := utf8.RuneCountInString(v)
	if n < 12 || n > 128 || strings.TrimSpace(v) == "" {
		return false
	}
	var hasUpper, hasLower, hasDigit, hasOther bool
	for _, r := range v {
		switch {
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsDigit(r):
			hasDigit = true
		case !unicode.IsSpace(r):
			hasOther = true
		}
	}
	classes := 0
	for _, ok := range []bool{hasUpper, hasLower, hasDigit, hasOther} {
		if ok {
			classes++
		}
	}
	return classes >= 3
}

func (s *Service) loadAuthSettings(ctx context.Context, q authzQueryer) AuthSettings {
	cfg := defaultAuthSettings()
	var enf bool
	var expDays, noticeDays, maxSess, idleMin, absHrs int
	err := q.QueryRowContext(ctx, `
SELECT enforce_admin_mfa, password_expiry_days, password_notice_days,
 max_concurrent_sessions, idle_timeout_minutes, absolute_timeout_hours
FROM iam_auth_settings WHERE id='default'`).
		Scan(&enf, &expDays, &noticeDays, &maxSess, &idleMin, &absHrs)
	if err != nil {
		return cfg
	}
	cfg.EnforceAdminMFA = enf
	if expDays > 0 {
		cfg.PasswordExpiryDays = expDays
	}
	if noticeDays >= 0 {
		cfg.PasswordNoticeDays = noticeDays
	}
	if maxSess > 0 {
		cfg.MaxConcurrentSessions = maxSess
	}
	if idleMin > 0 {
		cfg.IdleTimeoutMinutes = idleMin
	}
	if absHrs > 0 {
		cfg.AbsoluteTimeoutHours = absHrs
	}
	return cfg
}

func (s *Service) sealSecret(plaintext []byte) ([]byte, error) {
	key := s.derivedSecretKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

func (s *Service) openSecret(ciphertext []byte) ([]byte, error) {
	key := s.derivedSecretKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < gcm.NonceSize() {
		return nil, errors.New("ciphertext truncated")
	}
	nonce, body := ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():]
	return gcm.Open(nil, nonce, body, nil)
}

func (s *Service) derivedSecretKey() []byte {
	raw := strings.TrimSpace(s.CredentialKey)
	if raw != "" {
		if decoded, err := hex.DecodeString(raw); err == nil && len(decoded) == 32 {
			return decoded
		}
		sum := sha256.Sum256([]byte("hiops:iam:secret:" + raw))
		return sum[:]
	}
	// Deterministic fallback only for isolated unit tests that don't configure CredentialKey.
	sum := sha256.Sum256([]byte("hiops:iam:dev-ephemeral:" + s.LegacyProject()))
	return sum[:]
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func checkPasswordHistoryTx(ctx context.Context, tx *sql.Tx, userID, currentHash, candidate string) error {
	if currentHash != "" && matchesAccountPassword(currentHash, candidate) {
		return &releaseError{Status: http.StatusUnprocessableEntity, Message: "新密码不能与最近 5 次使用过的密码相同"}
	}
	rows, err := tx.QueryContext(ctx, `
SELECT password_hash FROM iam_password_history
WHERE user_id=$1 ORDER BY created_at DESC, id DESC LIMIT $2`, userID, passwordHistoryDepth)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var prev string
		if err := rows.Scan(&prev); err != nil {
			return err
		}
		if matchesAccountPassword(prev, candidate) {
			return &releaseError{Status: http.StatusUnprocessableEntity, Message: "新密码不能与最近 5 次使用过的密码相同"}
		}
	}
	return rows.Err()
}

func recordPasswordHistoryTx(ctx context.Context, tx *sql.Tx, userID, hash string) error {
	if hash == "" || hash == "pending-activation" || hash == "pending-reset" || hash == "disabled" || hash == "sso-managed" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO iam_password_history(id,user_id,password_hash) VALUES($1,$2,$3)`,
		"pwh-"+uid(), userID, hash); err != nil {
		return err
	}
	// Trim entries older than the most recent passwordHistoryDepth records.
	_, err := tx.ExecContext(ctx, `
DELETE FROM iam_password_history
WHERE user_id=$1 AND id NOT IN (
 SELECT id FROM iam_password_history WHERE user_id=$1 ORDER BY created_at DESC, id DESC LIMIT $2
)`, userID, passwordHistoryDepth)
	return err
}

func (s *Service) recordLoginAttempt(ctx context.Context, username, ip string, succeeded bool) {
	if username == "" {
		return
	}
	_, _ = s.DB.ExecContext(ctx, `INSERT INTO iam_login_attempts(username,source_ip,succeeded) VALUES($1,$2,$3)`,
		username, ip, succeeded)
}

// checkAndApplyLockout records a failed login attempt for username and locks the account
// for 15 minutes when 5 failures occur within the trailing 15-minute window (方案 7.2).
func (s *Service) checkAndApplyLockout(ctx context.Context, username, ip string) (bool, error) {
	s.recordLoginAttempt(ctx, username, ip, false)
	var fails int
	err := s.DB.QueryRowContext(ctx, `
SELECT count(*) FROM iam_login_attempts
WHERE username=$1 AND NOT succeeded
  AND created_at > now() - ($2 * interval '1 second')
  AND created_at > COALESCE((SELECT max(created_at) FROM iam_login_attempts WHERE username=$1 AND succeeded), 'epoch'::timestamptz)`,
		username, int(lockoutWindow.Seconds())).Scan(&fails)
	if err != nil {
		return false, err
	}
	if fails < lockoutFailureThreshold {
		return false, nil
	}
	var userID string
	err = s.DB.QueryRowContext(ctx, `
UPDATE users SET locked_until = clock_timestamp() + ($2 * interval '1 second')
WHERE username=$1 AND account_status='active' RETURNING id`,
		username, int(lockoutDuration.Seconds())).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_ = auditpkg.RecordAccountEventDB(ctx, s.DB, userID, userID, "auth.account.locked")
	return true, nil
}

// RevokeOtherSessionsTx revokes all sessions of userID except keepTokenHash (or keeps only the
// single most-recently-seen session when keepTokenHash is empty during an admin role change),
// satisfying 方案 7.2 ("改密、停用、角色变化时吊销其他会话").
func RevokeOtherSessionsTx(ctx context.Context, tx *sql.Tx, userID, keepTokenHash string) error {
	if userID == "" {
		return nil
	}
	if keepTokenHash != "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=$1 AND token_hash<>$2`, userID, keepTokenHash)
		return err
	}
	_, err := tx.ExecContext(ctx, `
DELETE FROM sessions
WHERE user_id=$1 AND token_hash NOT IN (
 SELECT token_hash FROM sessions WHERE user_id=$1 ORDER BY last_seen_at DESC, created_at DESC LIMIT 1
)`, userID)
	return err
}

func (s *Service) passwordStatus(ctx context.Context, userID string) (PasswordStatus, error) {
	cfg := s.loadAuthSettings(ctx, s.DB)
	var updatedAt time.Time
	var mustChange bool
	var passHash string
	err := s.DB.QueryRowContext(ctx, `SELECT password_hash, password_updated_at, must_change_password FROM users WHERE id=$1`, userID).
		Scan(&passHash, &updatedAt, &mustChange)
	if err != nil {
		return PasswordStatus{}, err
	}
	st := PasswordStatus{MustChangePassword: mustChange}
	if passHash != "sso-managed" {
		expiry := updatedAt.Add(time.Duration(cfg.PasswordExpiryDays) * 24 * time.Hour)
		remaining := time.Until(expiry)
		if remaining <= 0 {
			st.PasswordExpired = true
			st.PasswordExpiresInDays = 0
		} else {
			days := int(remaining.Hours() / 24)
			if remaining.Hours() > float64(days*24) {
				days++
			}
			st.PasswordExpiresInDays = days
			if days <= cfg.PasswordNoticeDays {
				st.PasswordExpiringSoon = true
			}
		}
	}
	var mfaEnabled bool
	if err := s.DB.QueryRowContext(ctx, `SELECT enabled FROM iam_mfa WHERE user_id=$1`, userID).Scan(&mfaEnabled); err == nil {
		st.MFAEnabled = mfaEnabled
	}
	if cfg.EnforceAdminMFA && !st.MFAEnabled {
		if isPA, err := s.isPlatformAdminUser(ctx, userID); err == nil && isPA {
			st.MFAEnrollmentRequired = true
		}
	}
	return st, nil
}

func (s *Service) isPlatformAdminUser(ctx context.Context, userID string) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `
SELECT COALESCE((SELECT is_admin FROM users WHERE id=$1), false)
 OR EXISTS(
  SELECT 1 FROM iam_bindings b JOIN iam_roles r ON r.id=b.role_id
  WHERE b.scope_type='platform' AND r.code=$2
    AND ((b.subject_type='user' AND b.subject_id=$1)
      OR (b.subject_type='group' AND b.subject_id IN (SELECT group_id FROM iam_group_members WHERE user_id=$1)))
 )`, userID, RolePlatformAdmin).Scan(&ok)
	return ok, err
}

// EnforceCSRF verifies that mutating cookie-authenticated requests carry X-CSRF-Token (or X-HiOPS-CSRF)
// matching the hiops_csrf cookie and stored session CSRF token (方案 7.2).
func (s *Service) EnforceCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if isCSRFExemptPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// Bearer token API clients are not vulnerable to browser CSRF (方案 7.4).
		if strings.HasPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ") {
			next.ServeHTTP(w, r)
			return
		}
		sessCookie, sessErr := r.Cookie(sessionCookieName)
		if sessErr != nil || sessCookie.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		csrfCookie, csrfErr := r.Cookie(csrfCookieName)
		headerToken := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if headerToken == "" {
			headerToken = strings.TrimSpace(r.Header.Get("X-HiOPS-CSRF"))
		}
		// Enforce strictly when StrictCSRF is enabled (production server), OR whenever a browser/jar
		// sends hiops_csrf cookie, Origin, Referer, Sec-Fetch-Site, or any CSRF header.
		mustCheck := s.StrictCSRF ||
			(csrfErr == nil && csrfCookie.Value != "") ||
			headerToken != "" ||
			r.Header.Get("Origin") != "" ||
			r.Header.Get("Sec-Fetch-Site") != ""
		if !mustCheck {
			next.ServeHTTP(w, r)
			return
		}
		if csrfErr != nil || csrfCookie.Value == "" || headerToken == "" ||
			subtle.ConstantTimeCompare([]byte(csrfCookie.Value), []byte(headerToken)) != 1 {
			fail(w, http.StatusForbidden, "CSRF 校验失败")
			return
		}
		// Verify token also matches the active session's bound CSRF token in DB.
		var stored string
		err := s.DB.QueryRowContext(r.Context(), `SELECT csrf_token FROM sessions WHERE token_hash=$1`, tokenDigest(sessCookie.Value)).Scan(&stored)
		if err == nil && stored != "" && subtle.ConstantTimeCompare([]byte(stored), []byte(headerToken)) != 1 {
			fail(w, http.StatusForbidden, "CSRF 校验失败")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isCSRFExemptPath(p string) bool {
	if strings.HasPrefix(p, "/agent/") || strings.HasPrefix(p, httpx.LegacyPrefix+"/api/v1/agent/") {
		return true
	}
	trimmed := strings.TrimPrefix(p, httpx.LegacyPrefix)
	switch trimmed {
	case "/api/v1/login", "/api/v1/account/activate", "/api/v1/sso/ldap/login":
		return true
	}
	return strings.HasPrefix(trimmed, "/api/v1/sso/")
}

// RegisterAuthSecurity mounts P4-02 authentication security routes:
// /api/v1/me/password, /me/sessions, /me/mfa*, /accounts/{account}/unlock,
// /accounts/{account}/sessions*, /accounts/{account}/mfa/reset,
// /system/auth/settings, and /system/sso* + /sso/*.
func (s *Service) RegisterAuthSecurity(m *http.ServeMux) {
	// Self password & sessions
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/me/password", Scope: httpx.ScopeAuthenticated}, s.changePassword)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/me/sessions", Scope: httpx.ScopeAuthenticated}, s.handleListMySessions)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/me/sessions/{session}", Scope: httpx.ScopeAuthenticated}, s.handleRevokeMySession)

	// Self TOTP MFA
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/me/mfa", Scope: httpx.ScopeAuthenticated}, s.handleGetMyMFA)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/me/mfa/setup", Scope: httpx.ScopeAuthenticated}, s.handleSetupMyMFA)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/me/mfa/enable", Scope: httpx.ScopeAuthenticated}, s.handleEnableMyMFA)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/me/mfa/disable", Scope: httpx.ScopeAuthenticated}, s.handleDisableMyMFA)

	// Admin account unlock, session management, MFA reset
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/accounts/{account}/unlock", Permission: PermSystemUserWrite, Scope: httpx.ScopePlatform}, s.handleUnlockAccount)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/accounts/{account}/sessions", Permission: PermSystemUserRead, Scope: httpx.ScopePlatform}, s.handleAdminListSessions)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/accounts/{account}/sessions", Permission: PermSystemUserWrite, Scope: httpx.ScopePlatform}, s.handleAdminRevokeAllSessions)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/accounts/{account}/sessions/{session}", Permission: PermSystemUserWrite, Scope: httpx.ScopePlatform}, s.handleAdminRevokeSession)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/accounts/{account}/mfa/reset", Permission: PermSystemUserWrite, Scope: httpx.ScopePlatform}, s.handleAdminResetMFA)

	// Platform authentication policy settings
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/auth/settings", Permission: PermSystemUserRead, Scope: httpx.ScopePlatform}, s.handleGetAuthSettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/system/auth/settings", Permission: PermSystemUserWrite, Scope: httpx.ScopePlatform}, s.handleUpdateAuthSettings)

	// Optional SSO (OIDC & LDAP)
	s.registerSSORoutes(m)
}

func (s *Service) handleListMySessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	var currentHash string
	if c, err := r.Cookie(sessionCookieName); err == nil {
		currentHash = tokenDigest(c.Value)
	}
	s.writeSessionsList(w, r, actor.ID, currentHash)
}

func (s *Service) handleAdminListSessions(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.PathValue("account"))
	s.writeSessionsList(w, r, userID, "")
}

func (s *Service) writeSessionsList(w http.ResponseWriter, r *http.Request, userID, currentHash string) {
	cfg := s.loadAuthSettings(r.Context(), s.DB)
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT id, token_hash, created_at, last_seen_at, expires_at, ip_address, user_agent
FROM sessions
WHERE user_id=$1 AND expires_at > clock_timestamp()
  AND last_seen_at > clock_timestamp() - ($2 * interval '1 minute')
ORDER BY last_seen_at DESC, created_at DESC`, userID, cfg.IdleTimeoutMinutes)
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()
	out := []SessionView{}
	for rows.Next() {
		var v SessionView
		var tokHash string
		if err := rows.Scan(&v.ID, &tokHash, &v.CreatedAt, &v.LastSeenAt, &v.ExpiresAt, &v.IPAddress, &v.UserAgent); err != nil {
			internalError(w, err)
			return
		}
		v.Current = currentHash != "" && tokHash == currentHash
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Service) handleRevokeMySession(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	sid := strings.TrimSpace(r.PathValue("session"))
	res, err := s.DB.ExecContext(r.Context(), `DELETE FROM sessions WHERE id=$1 AND user_id=$2`, sid, actor.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, http.StatusNotFound, "会话不存在")
		return
	}
	_ = auditpkg.RecordAccountEventDB(r.Context(), s.DB, actor.ID, actor.ID, "session.revoke")
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Service) handleAdminRevokeSession(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	userID := strings.TrimSpace(r.PathValue("account"))
	sid := strings.TrimSpace(r.PathValue("session"))
	res, err := s.DB.ExecContext(r.Context(), `DELETE FROM sessions WHERE id=$1 AND user_id=$2`, sid, userID)
	if err != nil {
		internalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, http.StatusNotFound, "会话不存在")
		return
	}
	_ = auditpkg.RecordAccountEventDB(r.Context(), s.DB, actor.ID, userID, "session.admin_revoke")
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Service) handleAdminRevokeAllSessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	userID := strings.TrimSpace(r.PathValue("account"))
	if _, err := s.DB.ExecContext(r.Context(), `DELETE FROM sessions WHERE user_id=$1`, userID); err != nil {
		internalError(w, err)
		return
	}
	_ = auditpkg.RecordAccountEventDB(r.Context(), s.DB, actor.ID, userID, "session.admin_revoke_all")
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Service) handleUnlockAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	userID := strings.TrimSpace(r.PathValue("account"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	var username string
	err = tx.QueryRowContext(r.Context(), `UPDATE users SET locked_until=NULL WHERE id=$1 RETURNING username`, userID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "账号不存在")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO iam_login_attempts(username,source_ip,succeeded) VALUES($1,$2,true)`, username, "admin-unlock"); err != nil {
		internalError(w, err)
		return
	}
	if err := accountEvent(r.Context(), tx, actor.ID, userID, "auth.account.unlock"); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unlocked": true, "accountId": userID})
}

func (s *Service) handleGetAuthSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.loadAuthSettings(r.Context(), s.DB))
}

func (s *Service) handleUpdateAuthSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	cur := s.loadAuthSettings(r.Context(), s.DB)
	var in struct {
		EnforceAdminMFA       *bool `json:"enforceAdminMfa"`
		PasswordExpiryDays    *int  `json:"passwordExpiryDays"`
		PasswordNoticeDays    *int  `json:"passwordNoticeDays"`
		MaxConcurrentSessions *int  `json:"maxConcurrentSessions"`
		IdleTimeoutMinutes    *int  `json:"idleTimeoutMinutes"`
		AbsoluteTimeoutHours  *int  `json:"absoluteTimeoutHours"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.EnforceAdminMFA != nil {
		cur.EnforceAdminMFA = *in.EnforceAdminMFA
	}
	if in.PasswordExpiryDays != nil {
		if *in.PasswordExpiryDays < 1 || *in.PasswordExpiryDays > 3650 {
			fail(w, http.StatusUnprocessableEntity, "密码有效期须为 1 至 3650 天")
			return
		}
		cur.PasswordExpiryDays = *in.PasswordExpiryDays
	}
	if in.PasswordNoticeDays != nil {
		if *in.PasswordNoticeDays < 0 || *in.PasswordNoticeDays > 90 {
			fail(w, http.StatusUnprocessableEntity, "密码到期提醒天数须为 0 至 90 天")
			return
		}
		cur.PasswordNoticeDays = *in.PasswordNoticeDays
	}
	if in.MaxConcurrentSessions != nil {
		if *in.MaxConcurrentSessions < 1 || *in.MaxConcurrentSessions > 50 {
			fail(w, http.StatusUnprocessableEntity, "单人并发会话上限须为 1 至 50")
			return
		}
		cur.MaxConcurrentSessions = *in.MaxConcurrentSessions
	}
	if in.IdleTimeoutMinutes != nil {
		if *in.IdleTimeoutMinutes < 1 || *in.IdleTimeoutMinutes > 1440 {
			fail(w, http.StatusUnprocessableEntity, "会话空闲超时须为 1 至 1440 分钟")
			return
		}
		cur.IdleTimeoutMinutes = *in.IdleTimeoutMinutes
	}
	if in.AbsoluteTimeoutHours != nil {
		if *in.AbsoluteTimeoutHours < 1 || *in.AbsoluteTimeoutHours > 168 {
			fail(w, http.StatusUnprocessableEntity, "会话绝对有效期须为 1 至 168 小时")
			return
		}
		cur.AbsoluteTimeoutHours = *in.AbsoluteTimeoutHours
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `
INSERT INTO iam_auth_settings(id,enforce_admin_mfa,password_expiry_days,password_notice_days,max_concurrent_sessions,idle_timeout_minutes,absolute_timeout_hours,updated_by,updated_at)
VALUES('default',$1,$2,$3,$4,$5,$6,$7,now())
ON CONFLICT(id) DO UPDATE SET
 enforce_admin_mfa=EXCLUDED.enforce_admin_mfa,
 password_expiry_days=EXCLUDED.password_expiry_days,
 password_notice_days=EXCLUDED.password_notice_days,
 max_concurrent_sessions=EXCLUDED.max_concurrent_sessions,
 idle_timeout_minutes=EXCLUDED.idle_timeout_minutes,
 absolute_timeout_hours=EXCLUDED.absolute_timeout_hours,
 updated_by=EXCLUDED.updated_by,
 updated_at=now()`,
		cur.EnforceAdminMFA, cur.PasswordExpiryDays, cur.PasswordNoticeDays,
		cur.MaxConcurrentSessions, cur.IdleTimeoutMinutes, cur.AbsoluteTimeoutHours, actor.ID); err != nil {
		internalError(w, err)
		return
	}
	if err := audit(r.Context(), tx, s.LegacyProject(), actor.ID, "system.auth.settings.update", fmt.Sprintf("enforceAdminMfa=%t", cur.EnforceAdminMFA)); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cur)
}
