package iam

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/password"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/totp"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

const (
	passwordHistoryDepth    = 5
	lockoutFailureThreshold = 5
	lockoutWindow           = 15 * time.Minute
	lockoutDuration         = 15 * time.Minute
)

// AuthSettings represents platform-wide authentication security settings (方案 7.2).
type AuthSettings struct {
	PasswordExpiryDays    int `json:"passwordExpiryDays"`
	PasswordNoticeDays    int `json:"passwordNoticeDays"`
	MaxConcurrentSessions int `json:"maxConcurrentSessions"`
	IdleTimeoutMinutes    int `json:"idleTimeoutMinutes"`
	AbsoluteTimeoutHours  int `json:"absoluteTimeoutHours"`
}

// IAMAuthSettingsUpdateRequest is the request payload for PUT /api/v1/system/auth/settings.
type IAMAuthSettingsUpdateRequest struct {
	PasswordExpiryDays    *int `json:"passwordExpiryDays,omitempty" label:"密码有效期（天）" minimum:"1" maximum:"3650"`
	PasswordNoticeDays    *int `json:"passwordNoticeDays,omitempty" label:"密码到期提醒天数" minimum:"0" maximum:"90"`
	MaxConcurrentSessions *int `json:"maxConcurrentSessions,omitempty" label:"单人并发会话上限" minimum:"1" maximum:"50"`
	IdleTimeoutMinutes    *int `json:"idleTimeoutMinutes,omitempty" label:"会话空闲超时（分钟）" minimum:"1" maximum:"1440"`
	AbsoluteTimeoutHours  *int `json:"absoluteTimeoutHours,omitempty" label:"会话绝对有效期（小时）" minimum:"1" maximum:"168"`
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

// AccountEnvironment is one environment an account can enter, with its level there.
type AccountEnvironment struct {
	ID    string `json:"id" label:"环境编号"`
	Name  string `json:"name" label:"环境名称"`
	Class string `json:"class" label:"环境类型"`
	Level string `json:"level" label:"权限级别"`
}

// PasswordStatus describes a user's password policy state returned with login/session/me.
type PasswordStatus struct {
	MustChangePassword    bool `json:"mustChangePassword" readOnly:"true"`
	PasswordExpired       bool `json:"passwordExpired"`
	PasswordExpiringSoon  bool `json:"passwordExpiringSoon" readOnly:"true"`
	PasswordExpiresInDays int  `json:"passwordExpiresInDays"`
	MFAEnabled            bool `json:"mfaEnabled"`
}

const authSettingsColumns = `password_expiry_days, password_notice_days, max_concurrent_sessions, idle_timeout_minutes, absolute_timeout_hours`

func scanAuthSettings(row *sql.Row) (AuthSettings, error) {
	var cfg AuthSettings
	err := row.Scan(&cfg.PasswordExpiryDays, &cfg.PasswordNoticeDays, &cfg.MaxConcurrentSessions, &cfg.IdleTimeoutMinutes, &cfg.AbsoluteTimeoutHours)
	return cfg, err
}

// 平台建库时已写入唯一的策略行。缺失或读取失败时不能假定为默认策略。
func loadAuthSettings(ctx context.Context, q AuthzQueryer) (AuthSettings, error) {
	return scanAuthSettings(q.QueryRowContext(ctx, `SELECT `+authSettingsColumns+` FROM iam_auth_settings WHERE id='default'`))
}

func (s *Service) sealSecret(owner string, plaintext []byte) ([]byte, error) {
	if err := keyring.ValidateRequiredCredentialKey(s.CredentialKey); err != nil {
		return nil, err
	}
	return keyring.SealBytes(s.CredentialKey, owner, plaintext)
}

func (s *Service) openSecret(owner string, ciphertext []byte) ([]byte, error) {
	if err := keyring.ValidateRequiredCredentialKey(s.CredentialKey); err != nil {
		return nil, err
	}
	return keyring.OpenBytes(s.CredentialKey, owner, ciphertext)
}

func checkPasswordHistoryTx(ctx context.Context, tx *sql.Tx, userID, currentHash, candidate string) error {
	const reusedMsg = "新密码不能与最近 5 次使用过的密码相同"
	reusedErr := func() error {
		return &httpx.ReleaseError{
			Status:  http.StatusUnprocessableEntity,
			Code:    httpx.ErrCodeValidationFailed,
			Message: reusedMsg,
			Details: map[string]any{"fields": []httpx.FieldError{{Field: "new", Message: reusedMsg}}},
		}
	}
	if currentHash != "" && password.Matches(currentHash, candidate) {
		return reusedErr()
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
		if password.Matches(prev, candidate) {
			return reusedErr()
		}
	}
	return rows.Err()
}

func recordPasswordHistoryTx(ctx context.Context, tx *sql.Tx, userID, hash string) error {
	if hash == "" || hash == "pending-activation" || hash == "pending-reset" || hash == "disabled" || hash == "sso-managed" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO iam_password_history(id,user_id,password_hash) VALUES($1,$2,$3)`,
		"pwh-"+store.UID(), userID, hash); err != nil {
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

func (s *Service) recordLoginAttempt(ctx context.Context, username, ip string, succeeded bool) error {
	if username == "" {
		return nil
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO iam_login_attempts(username,source_ip,succeeded) VALUES($1,$2,$3)`,
		username, ip, succeeded); err != nil {
		log.Printf("iam auth: record login attempt failed ip=%s succeeded=%t (type=%T)", ip, succeeded, err)
		return fmt.Errorf("记录登录尝试失败: %w", err)
	}
	return nil
}

// checkAndApplyLockout records a failed login attempt for username and locks the account
// for 15 minutes when 5 failures occur within the trailing 15-minute window (方案 7.2).
func (s *Service) checkAndApplyLockout(ctx context.Context, username, ip string) (bool, error) {
	if err := s.recordLoginAttempt(ctx, username, ip, false); err != nil {
		return false, err
	}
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
UPDATE iam_users SET locked_until = clock_timestamp() + ($2 * interval '1 second')
WHERE username=$1 AND account_status='active' RETURNING id`, username, int(lockoutDuration.Seconds())).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if aErr := auditpkg.RecordAccountEvent(ctx, s.DB, userID, userID, "auth.account.locked"); aErr != nil {
		log.Printf("iam audit auth.account.locked failed user=%s (type=%T)", userID, aErr)
	}
	return true, nil
}

// RevokeOtherSessionsTx keeps only the most recently seen session of userID. It runs when an
// administrator changes somebody's role (方案 7.2「改密、停用、角色变化时吊销其他会话」).
func RevokeOtherSessionsTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if userID == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
DELETE FROM iam_sessions
WHERE user_id=$1 AND token_hash NOT IN (
 SELECT token_hash FROM iam_sessions WHERE user_id=$1 ORDER BY last_seen_at DESC, created_at DESC LIMIT 1
)`, userID)
	return err
}

func (s *Service) passwordStatus(ctx context.Context, q AuthzQueryer, userID string) (PasswordStatus, error) {
	cfg, err := loadAuthSettings(ctx, q)
	if err != nil {
		return PasswordStatus{}, err
	}
	var updatedAt time.Time
	var mustChange bool
	var passHash string
	err = q.QueryRowContext(ctx, `SELECT password_hash, password_updated_at, must_change_password FROM iam_users WHERE id=$1`, userID).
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
	err = q.QueryRowContext(ctx, `SELECT enabled FROM iam_mfa WHERE user_id=$1`, userID).Scan(&mfaEnabled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PasswordStatus{}, err
	}
	if err == nil {
		st.MFAEnabled = mfaEnabled
	}
	return st, nil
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
		sessCookie, sessErr := r.Cookie(httpx.SessionCookieName)
		if sessErr != nil || sessCookie.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		csrfCookie, csrfErr := r.Cookie(httpx.CSRFCookieName)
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
			httpx.Fail(w, http.StatusForbidden, "CSRF 校验失败")
			return
		}
		// Verify token also matches the active session's bound CSRF token in DB.
		var stored string
		err := s.DB.QueryRowContext(r.Context(), `SELECT csrf_token FROM iam_sessions WHERE token_hash=$1`, store.TokenDigest(sessCookie.Value)).Scan(&stored)
		if err == nil && stored != "" && subtle.ConstantTimeCompare([]byte(stored), []byte(headerToken)) != 1 {
			httpx.Fail(w, http.StatusForbidden, "CSRF 校验失败")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isCSRFExemptPath(p string) bool {
	if strings.HasPrefix(p, "/agent/v1/") {
		return true
	}
	switch p {
	case "/api/v1/login", "/api/v1/sso/ldap/login":
		return true
	}
	return strings.HasPrefix(p, "/api/v1/sso/")
}

// RegisterAuthSecurity mounts P4-02 authentication security routes:
// /api/v1/me/password, /me/sessions, /me/mfa*, /accounts/{account}/unlock,
// /accounts/{account}/sessions*, /accounts/{account}/mfa/reset,
// /system/auth/settings, and /system/sso* + /sso/*.
func (s *Service) RegisterAuthSecurity(m *http.ServeMux) {
	// Self password & sessions
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: "/me/password", Response: AccountResult{}, Scope: httpx.ScopeAuthenticated, Summary: "修改当前用户登录密码", Request: IAMPasswordChangeRequest{}}, s.changePassword)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/me/sessions", Response: struct {
		Items []SessionView `json:"items"`
	}{}, Scope: httpx.ScopeAuthenticated, Summary: "查询当前用户的活跃登录会话列表"}, s.handleListMySessions)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "DELETE", Pattern: "/me/sessions/{session}", Response: RevocationResult{}, Scope: httpx.ScopeAuthenticated, Summary: "注销当前用户的指定登录会话"}, s.handleRevokeMySession)

	// Self TOTP MFA
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/me/mfa", Response: struct {
		Enabled           bool      `json:"enabled"`
		RecoveryRemaining int       `json:"recoveryRemaining"`
		VerifiedAt        time.Time `json:"verifiedAt,omitempty"`
	}{}, Scope: httpx.ScopeAuthenticated, Summary: "查询当前用户双因素认证状态"}, s.totpService().HandleGetMyMFA)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: "/me/mfa/setup", Response: struct {
		Secret     string `json:"secret" readOnly:"true"`
		OtpauthUri string `json:"otpauthUri"`
		Digits     int    `json:"digits"`
		Period     int    `json:"period"`
	}{}, Scope: httpx.ScopeAuthenticated, Summary: "生成当前用户双因素认证初始密钥"}, s.totpService().HandleSetupMyMFA)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: "/me/mfa/enable", Response: struct {
		Enabled       bool     `json:"enabled"`
		RecoveryCodes []string `json:"recoveryCodes" readOnly:"true"`
	}{}, Scope: httpx.ScopeAuthenticated, Summary: "验证并启用当前用户双因素认证", Request: totp.IAMMFAEnableRequest{}}, s.totpService().HandleEnableMyMFA)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: "/me/mfa/disable", Response: struct {
		Enabled bool `json:"enabled"`
	}{}, Scope: httpx.ScopeAuthenticated, Summary: "停用当前用户双因素认证", Request: totp.IAMMFADisableRequest{}}, s.totpService().HandleDisableMyMFA)

	// Admin account unlock, session management, MFA reset
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: "/accounts/{account}/unlock", Response: struct {
		Unlocked  bool   `json:"unlocked"`
		AccountId string `json:"accountId"`
	}{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "解除指定本地用户账号登录锁定"}, s.handleUnlockAccount)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/accounts/{account}/sessions", Response: struct {
		Items []SessionView `json:"items"`
	}{}, Permission: perm.PermSystemUserRead, Scope: httpx.ScopePlatform, Summary: "查询指定用户的活跃登录会话列表"}, s.handleAdminListSessions)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/accounts/{account}/environments", Response: struct {
		Items []AccountEnvironment `json:"items"`
	}{}, Permission: perm.PermSystemUserRead, Scope: httpx.ScopePlatform, Summary: "查询指定用户能进入的环境和权限级别"}, s.handleAdminListEnvironments)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "DELETE", Pattern: "/accounts/{account}/sessions", Response: RevocationResult{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "强制注销指定用户的全部登录会话"}, s.handleAdminRevokeAllSessions)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "DELETE", Pattern: "/accounts/{account}/sessions/{session}", Response: RevocationResult{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "强制注销指定用户的单个登录会话"}, s.handleAdminRevokeSession)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: "/accounts/{account}/mfa/reset", Response: struct {
		Reset bool `json:"reset"`
	}{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "管理员重置指定用户双因素认证并注销其会话"}, s.totpService().HandleAdminResetMFA)

	// Platform authentication policy settings
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/system/auth/settings", Response: AuthSettings{}, Permission: perm.PermSystemUserRead, Scope: httpx.ScopePlatform, Summary: "查询平台认证与会话安全策略"}, s.handleGetAuthSettings)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: "/system/auth/settings", Response: AuthSettings{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "更新平台认证与会话安全策略", Request: IAMAuthSettingsUpdateRequest{}}, s.handleUpdateAuthSettings)

	// Optional SSO (OIDC & LDAP)
	s.ssoService().RegisterRoutes(m)
}

func (s *Service) handleListMySessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	var currentHash string
	if c, err := r.Cookie(httpx.SessionCookieName); err == nil {
		currentHash = store.TokenDigest(c.Value)
	}
	s.writeSessionsList(w, r, actor.ID, currentHash)
}

func (s *Service) handleAdminListSessions(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.PathValue("account"))
	s.writeSessionsList(w, r, userID, "")
}

// 平台管理员不看成员表，能进入全部环境，按“管理”列出。
func (s *Service) handleAdminListEnvironments(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT p.id,p.name,p.environment_class,CASE WHEN u.is_admin THEN 'manage' ELSE m.level END
FROM iam_users u JOIN env_environments p ON p.deleted_at IS NULL
LEFT JOIN iam_memberships m ON m.environment_id=p.id AND m.user_id=u.id
WHERE u.id=$1 AND (u.is_admin OR m.user_id IS NOT NULL)
ORDER BY p.name,p.id`, strings.TrimSpace(r.PathValue("account")))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []AccountEnvironment{}
	for rows.Next() {
		var v AccountEnvironment
		if err := rows.Scan(&v.ID, &v.Name, &v.Class, &v.Level); err != nil {
			httpx.InternalError(w, err)
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Service) writeSessionsList(w http.ResponseWriter, r *http.Request, userID, currentHash string) {
	cfg, err := loadAuthSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT id, token_hash, created_at, last_seen_at, expires_at, ip_address, user_agent
FROM iam_sessions
WHERE user_id=$1 AND expires_at > clock_timestamp()
  AND last_seen_at > clock_timestamp() - ($2 * interval '1 minute')
ORDER BY last_seen_at DESC, created_at DESC`, userID, cfg.IdleTimeoutMinutes)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []SessionView{}
	for rows.Next() {
		var v SessionView
		var tokHash string
		if err := rows.Scan(&v.ID, &tokHash, &v.CreatedAt, &v.LastSeenAt, &v.ExpiresAt, &v.IPAddress, &v.UserAgent); err != nil {
			httpx.InternalError(w, err)
			return
		}
		v.Current = currentHash != "" && tokHash == currentHash
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Service) handleRevokeMySession(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	if actor.SubjectType == store.SubjectTypePersonalToken {
		httpx.Fail(w, http.StatusForbidden, "个人访问令牌不能注销登录会话，请使用浏览器登录会话操作")
		return
	}
	sid := strings.TrimSpace(r.PathValue("session"))
	var deletedHash string
	err := s.DB.QueryRowContext(r.Context(), `DELETE FROM iam_sessions WHERE id=$1 AND user_id=$2 RETURNING token_hash`, sid, actor.ID).Scan(&deletedHash)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "会话不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if c, cErr := r.Cookie(httpx.SessionCookieName); cErr == nil && store.TokenDigest(c.Value) == deletedHash {
		s.clearSessionCookies(w)
	}
	if aErr := auditpkg.RecordAccountEvent(r.Context(), s.DB, actor.ID, actor.ID, "session.revoke"); aErr != nil {
		log.Printf("iam audit session.revoke failed user=%s (type=%T)", actor.ID, aErr)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Service) handleAdminRevokeSession(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	userID := strings.TrimSpace(r.PathValue("account"))
	sid := strings.TrimSpace(r.PathValue("session"))
	res, err := s.DB.ExecContext(r.Context(), `DELETE FROM iam_sessions WHERE id=$1 AND user_id=$2`, sid, userID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "会话不存在")
		return
	}
	if aErr := auditpkg.RecordAccountEvent(r.Context(), s.DB, actor.ID, userID, "session.admin_revoke"); aErr != nil {
		log.Printf("iam audit session.admin_revoke failed actor=%s user=%s (type=%T)", actor.ID, userID, aErr)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Service) handleAdminRevokeAllSessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	userID := strings.TrimSpace(r.PathValue("account"))
	if _, err := s.DB.ExecContext(r.Context(), `DELETE FROM iam_sessions WHERE user_id=$1`, userID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if aErr := auditpkg.RecordAccountEvent(r.Context(), s.DB, actor.ID, userID, "session.admin_revoke_all"); aErr != nil {
		log.Printf("iam audit session.admin_revoke_all failed actor=%s user=%s (type=%T)", actor.ID, userID, aErr)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func (s *Service) handleUnlockAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	userID := strings.TrimSpace(r.PathValue("account"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var username string
	err = tx.QueryRowContext(r.Context(), `UPDATE iam_users SET locked_until=NULL WHERE id=$1 RETURNING username`, userID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "账号不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO iam_login_attempts(username,source_ip,succeeded) VALUES($1,$2,true)`, username, "admin-unlock"); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := auditpkg.RecordAccountEvent(r.Context(), tx, actor.ID, userID, "auth.account.unlock"); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"unlocked": true, "accountId": userID})
}

func (s *Service) handleGetAuthSettings(w http.ResponseWriter, r *http.Request) {
	cfg, err := loadAuthSettings(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

func (s *Service) handleUpdateAuthSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	var in IAMAuthSettingsUpdateRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in == (IAMAuthSettingsUpdateRequest{}) {
		httpx.Fail(w, http.StatusBadRequest, "请至少填写一项登录策略")
		return
	}
	var fe httpx.FieldErrors
	if n := in.PasswordExpiryDays; n != nil && (*n < 1 || *n > 3650) {
		fe.Add("passwordExpiryDays", "密码有效期须为 1 至 3650 天")
	}
	if n := in.PasswordNoticeDays; n != nil && (*n < 0 || *n > 90) {
		fe.Add("passwordNoticeDays", "密码到期提醒天数须为 0 至 90 天")
	}
	if n := in.MaxConcurrentSessions; n != nil && (*n < 1 || *n > 50) {
		fe.Add("maxConcurrentSessions", "单人并发会话上限须为 1 至 50")
	}
	if n := in.IdleTimeoutMinutes; n != nil && (*n < 1 || *n > 1440) {
		fe.Add("idleTimeoutMinutes", "会话空闲超时须为 1 至 1440 分钟")
	}
	if n := in.AbsoluteTimeoutHours; n != nil && (*n < 1 || *n > 168) {
		fe.Add("absoluteTimeoutHours", "会话绝对有效期须为 1 至 168 小时")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	// 只更新本次提交的字段，按数据库实际写入的结果响应。
	cur, err := scanAuthSettings(tx.QueryRowContext(r.Context(), `
UPDATE iam_auth_settings SET
 password_expiry_days=COALESCE($1,password_expiry_days),
 password_notice_days=COALESCE($2,password_notice_days),
 max_concurrent_sessions=COALESCE($3,max_concurrent_sessions),
 idle_timeout_minutes=COALESCE($4,idle_timeout_minutes),
 absolute_timeout_hours=COALESCE($5,absolute_timeout_hours),
 updated_by=$6, updated_at=now()
WHERE id='default' RETURNING `+authSettingsColumns,
		in.PasswordExpiryDays, in.PasswordNoticeDays, in.MaxConcurrentSessions, in.IdleTimeoutMinutes, in.AbsoluteTimeoutHours, actor.ID))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := auditpkg.RecordAccountEvent(r.Context(), tx, actor.ID, "default", "system.auth.settings.update"); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cur)
}
