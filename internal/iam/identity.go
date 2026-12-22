package iam

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	iampassword "hiops/internal/iam/password"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(IAMPasswordChangeRequest{}, schemas)
	env := []map[string]any{openapi.StringParameter("query", "environment", "环境编号，用于计算当前用户在该环境的权限", false)}
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "iam_shared_requests",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"GET /sso/oidc/callback": {AdditionalSuccess: []string{"302", "303"}, Description: "浏览器默认跳转，失败时可回到登录页。指定 format=json 或 Accept: application/json 返回 JSON。", QueryParameters: []map[string]any{openapi.StringParameter("query", "format", "设为 json 获取 JSON 响应", false)}},
			"GET /sso/oidc/start":    {AdditionalSuccess: []string{"302", "303"}, Description: "浏览器默认跳转，失败时可回到登录页。指定 format=json 返回 JSON。", QueryParameters: []map[string]any{openapi.StringParameter("query", "format", "设为 json 获取 JSON 响应", false)}},
			"POST /me/tokens":        {SuccessStatus: "201"},
			"POST /accounts":         {SuccessStatus: "201"},
			"GET /me/navigation":     {QueryParameters: env},
			"GET /me/permissions":    {QueryParameters: env},
			"GET /me":                {QueryParameters: env},
			"POST /login": {AdditionalErrors: map[string]any{"401": struct {
				Error       string `json:"error"`
				MfaRequired bool   `json:"mfaRequired"`
			}{}}, ErrorStatuses: map[string]string{"423": "账号暂时锁定", "429": "登录尝试过于频繁"}},
			"POST /me/password": {RequestSchema: "IAMPasswordChangeRequest"},
		},
	})
}

type SessionResponse struct {
	httpx.Actor
	PasswordStatus
}

type BootstrapResponse struct {
	User      *httpx.Actor `json:"user" nullable:"true"`
	Version   string       `json:"version"`
	BuildTime string       `json:"buildTime"`
	Site      struct {
		Name     string `json:"name"`
		Timezone string `json:"timezone"`
		Version  string `json:"version"`
	} `json:"site"`
}

type AccountResult struct {
	OK bool `json:"ok"`
}

type RevocationResult struct {
	Revoked bool `json:"revoked"`
}

// IAMLoginRequest is the request payload for POST /api/v1/login.
type IAMLoginRequest struct {
	Username     string `json:"username" label:"登录名" required:"true" maxLength:"48"`
	Password     string `json:"password" label:"密码" required:"true" writeOnly:"true"`
	TOTPCode     string `json:"totpCode,omitempty" label:"双因素动态验证码" maxLength:"16"`
	RecoveryCode string `json:"recoveryCode,omitempty" label:"双因素恢复码" writeOnly:"true" maxLength:"32"`
}

const activeLocalAccount = `u.account_status='active' AND u.id<>'demo-user'
AND u.password_hash NOT IN ('external-only','pending-activation','pending-reset','disabled')`

type loginAttempt struct {
	N    int
	From time.Time
}

var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,47}$`)
var ranks = map[string]int{"viewer": 1, "auditor": 1, "operator": 2, "admin": 3}

func ValidPassword(v string) bool { return len(v) >= 12 && len(v) <= 72 }
func validLabel(v string) bool    { return strings.TrimSpace(v) != "" && len(v) <= 150 }

func (s *Service) RegisterIdentity(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/bootstrap", Response: BootstrapResponse{}, Scope: httpx.ScopePublic, Summary: "获取平台引导信息、当前会话与现场配置"}, func(w http.ResponseWriter, r *http.Request) {
		var current *httpx.Actor
		a, err := s.SessionActor(r)
		if err == nil {
			current = &a
		} else if !errors.Is(err, http.ErrNoCookie) && !errors.Is(err, sql.ErrNoRows) {
			httpx.InternalError(w, err)
			return
		}
		ver, builtAt := httpx.RuntimeBuildInfo()
		resp := map[string]any{
			"user":      current,
			"version":   ver,
			"buildTime": builtAt,
		}
		if s.SiteBootstrap != nil {
			resp["site"] = s.SiteBootstrap(r.Context(), ver, current != nil && current.IsAdmin)
		} else {
			resp["site"] = map[string]any{
				"name":     "",
				"timezone": "Asia/Shanghai",
				"version":  ver,
			}
		}
		httpx.WriteJSON(w, 200, resp)
	})
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/login", Response: SessionResponse{}, Scope: httpx.ScopePublic, Summary: "本地账号密码登录", Request: IAMLoginRequest{}}, s.login)
	s.registerDeclared(m, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: "/logout", Response: AccountResult{}, Scope: httpx.ScopePublic, Summary: "退出当前登录会话"}, s.logout)
	s.registerDeclared(m, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: "/account/revoke", Response: AccountResult{}, Scope: httpx.ScopeAuthenticated, Summary: "吊销当前账号全部登录会话"}, s.revokeSessions)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/session", Response: SessionResponse{}, Scope: httpx.ScopeAuthenticated, Summary: "查询当前登录会话与密码策略状态"}, func(w http.ResponseWriter, r *http.Request) {
		a, ok := s.Actor(w, r)
		if !ok {
			return
		}
		st, err := s.passwordStatus(r.Context(), s.DB, a.ID)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, 200, SessionResponse{Actor: a, PasswordStatus: st})
	})
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/audit", Response: []struct {
		Id        int64     `json:"id"`
		Actor     string    `json:"actor"`
		Action    string    `json:"action"`
		Target    string    `json:"target"`
		CreatedAt time.Time `json:"createdAt"`
	}{}, Permission: perm.PermAuditLogRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询当前环境近期审计记录"}, s.listAudit)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/members", Response: []httpx.Actor{}, Permission: perm.PermEnvMemberRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询当前环境成员列表"}, s.listMembers)
}

func (s *Service) SessionActor(r *http.Request) (httpx.Actor, error) {
	if ac, ok := authorizedFromContext(r.Context()); ok && ac.actor.ID != "" {
		return ac.actor, nil
	}
	if _, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		bt, err := s.tokenService().AuthenticateBearerToken(r)
		if err != nil {
			return httpx.Actor{}, err
		}
		a := bt.Actor
		if bt.OwnerType == perm.SubjectServiceAccount {
			a.SubjectType = store.SubjectTypeServiceAccount
		} else {
			a.SubjectType = store.SubjectTypePersonalToken
		}
		return a, nil
	}
	c, err := r.Cookie(httpx.SessionCookieName)
	if err != nil {
		return httpx.Actor{}, err
	}
	cfg, err := s.loadAuthSettingsChecked(r.Context(), s.DB)
	if err != nil {
		return httpx.Actor{}, err
	}
	tokHash := store.TokenDigest(c.Value)
	var a httpx.Actor
	var lastSeen time.Time
	err = s.DB.QueryRowContext(r.Context(), `SELECT u.id,u.name,u.username,u.is_admin,s.last_seen_at
 FROM iam_sessions s JOIN iam_users u ON u.id=s.user_id
 WHERE s.token_hash=$1 AND s.expires_at>clock_timestamp()
   AND s.last_seen_at > clock_timestamp() - ($2 * interval '1 minute')
   AND `+activeLocalAccount, tokHash, cfg.IdleTimeoutMinutes).
		Scan(&a.ID, &a.Name, &a.Username, &a.IsAdmin, &lastSeen)
	if err != nil {
		return httpx.Actor{}, err
	}
	a.SubjectType = store.SubjectTypeUser
	if time.Since(lastSeen) >= time.Minute {
		_, _ = s.DB.ExecContext(r.Context(), `UPDATE iam_sessions SET last_seen_at=clock_timestamp() WHERE token_hash=$1`, tokHash)
	}
	return a, nil
}

func (s *Service) Actor(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool) {
	a, err := s.SessionActor(r)
	if errors.Is(err, http.ErrNoCookie) {
		httpx.Fail(w, 401, "请先登录")
		return httpx.Actor{}, false
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 401, "会话已结束，请重新登录")
		return httpx.Actor{}, false
	}
	if err != nil {
		httpx.InternalError(w, err)
		return httpx.Actor{}, false
	}
	return a, true
}

// Read the session after taking the account lock so a waiter observes a
// concurrent credential or session revocation before making its change.
func LockLocalSession(r *http.Request, tx *sql.Tx, actorID string, write bool) (string, bool, error) {
	cookie, err := r.Cookie(httpx.SessionCookieName)
	if err != nil {
		return "", false, &httpx.ReleaseError{Status: 401, Message: "请先登录"}
	}
	lock := " FOR SHARE"
	if write {
		lock = " FOR NO KEY UPDATE"
	}
	ctx := r.Context()
	var hash string
	var admin bool
	err = tx.QueryRowContext(ctx, "SELECT u.password_hash,u.is_admin FROM iam_users u WHERE u.id=$1 AND "+activeLocalAccount+lock, actorID).
		Scan(&hash, &admin)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, &httpx.ReleaseError{Status: 401, Message: "会话已结束，请重新登录"}
	}
	if err != nil {
		return "", false, err
	}
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM iam_sessions
 WHERE token_hash=$1 AND user_id=$2 AND expires_at>clock_timestamp()
   AND last_seen_at > clock_timestamp() - (COALESCE((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'), 30) * interval '1 minute')
)`, store.TokenDigest(cookie.Value), actorID).Scan(&valid)
	if err != nil {
		return "", false, err
	}
	if !valid {
		return "", false, &httpx.ReleaseError{Status: 401, Message: "会话已结束，请重新登录"}
	}
	return hash, admin, nil
}

// LockProjectSession verifies and locks the local session and checks actor's environment level in tx (Z3/Z4).
func LockProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	_, isAdmin, err := LockLocalSession(r, tx, actor, false)
	if err != nil {
		return "", err
	}
	if isAdmin {
		var envExists bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)`, project).Scan(&envExists); err != nil {
			return "", err
		}
		if !envExists {
			return "", &httpx.ReleaseError{Status: 404, Message: "环境不存在"}
		}
		return "admin", nil
	}
	lv, hasMember, err := UserEnvLevel(r.Context(), tx, project, actor)
	if err != nil {
		return "", err
	}
	if !hasMember {
		return "", &httpx.ReleaseError{Status: 404, Message: "环境不存在"}
	}
	role := perm.LevelToLegacyRole(lv)
	if ranks[role] < ranks[minRole] {
		return "", &httpx.ReleaseError{Status: 403, Message: "当前成员级别无此操作权限"}
	}
	return role, nil
}

func (s *Service) Project(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool) {
	project := r.PathValue("project")
	if ac, ok := authorizedFromContext(r.Context()); ok && ac.decision.Allowed && (ac.envID == project || ac.scope == httpx.ScopePlatform) {
		a := ac.actor
		if a.IsAdmin {
			a.Role = "admin"
		} else if a.Role == "" {
			a.Role = EffectiveRoleLabel(ac.decision.MatchedRoleCode, ac.decision.IsEnvAdmin)
		}
		if project != "" {
			httpx.ObserveProject(r, project)
		}
		if !a.IsAdmin && minRole != "" && ranks[minRole] > 0 && ranks[a.Role] > 0 && ranks[a.Role] < ranks[minRole] {
			httpx.Fail(w, 403, "当前成员级别无此操作权限")
			return a, false
		}
		return a, true
	}
	var a httpx.Actor
	if _, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		bt, err := s.tokenService().AuthenticateBearerToken(r)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, 401, "访问令牌无效或已过期")
			return httpx.Actor{}, false
		}
		if err != nil {
			httpx.InternalError(w, err)
			return httpx.Actor{}, false
		}
		if bt.OwnerType != perm.SubjectUser {
			httpx.Fail(w, 401, "服务账号访问令牌已停用")
			return httpx.Actor{}, false
		}
		a = bt.Actor
		a.SubjectType = store.SubjectTypePersonalToken
	} else {
		var ok bool
		a, ok = s.Actor(w, r)
		if !ok {
			return a, false
		}
	}
	if a.IsAdmin {
		var envExists bool
		if err := s.DB.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)`, project).Scan(&envExists); err != nil {
			httpx.InternalError(w, err)
			return a, false
		}
		if !envExists {
			httpx.Fail(w, 404, "环境不存在")
			return a, false
		}
		a.Role = "admin"
		httpx.ObserveProject(r, project)
		return a, true
	}
	lv, hasMember, err := UserEnvLevel(r.Context(), s.DB, project, a.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return a, false
	}
	if !hasMember {
		httpx.Fail(w, 404, "环境不存在")
		return a, false
	}
	a.Role = perm.LevelToLegacyRole(lv)
	httpx.ObserveProject(r, project)
	if ranks[a.Role] < ranks[minRole] {
		httpx.Fail(w, 403, "当前成员级别无此操作权限")
		return a, false
	}
	return a, true
}
func (s *Service) cookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: httpx.SessionCookieName, Value: value, Path: "/", HttpOnly: true, Secure: s.SecureCookie, SameSite: http.SameSiteStrictMode, MaxAge: age})
}

func (s *Service) csrfCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: httpx.CSRFCookieName, Value: value, Path: "/", HttpOnly: false, Secure: s.SecureCookie, SameSite: http.SameSiteStrictMode, MaxAge: age})
}

func (s *Service) clearSessionCookies(w http.ResponseWriter) {
	s.cookie(w, "", -1)
	s.csrfCookie(w, "", -1)
}

func (s *Service) issueSession(w http.ResponseWriter, r *http.Request, actorID, verifiedHash string) (httpx.Actor, error) {
	actor, _, err := s.issueSessionWithPasswordStatus(w, r, actorID, verifiedHash)
	return actor, err
}

func (s *Service) issueSessionWithPasswordStatus(w http.ResponseWriter, r *http.Request, actorID, verifiedHash string) (httpx.Actor, PasswordStatus, error) {
	tok := store.UID() + store.UID()
	sid := "sess-" + store.UID()[:16]
	csrf := store.UID()
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return httpx.Actor{}, PasswordStatus{}, err
	}
	defer tx.Rollback()
	cfg, err := s.loadAuthSettingsChecked(ctx, tx)
	if err != nil {
		return httpx.Actor{}, PasswordStatus{}, err
	}
	var actor httpx.Actor
	err = tx.QueryRowContext(ctx, `SELECT u.id,u.name,u.username,u.is_admin FROM iam_users u WHERE u.id=$1
		AND u.password_hash=$2 AND `+activeLocalAccount+` FOR SHARE`, actorID, verifiedHash).
		Scan(&actor.ID, &actor.Name, &actor.Username, &actor.IsAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.Actor{}, PasswordStatus{}, &httpx.ReleaseError{Status: 401, Message: "账号凭据已变更，请重新登录"}
	}
	if err != nil {
		return httpx.Actor{}, PasswordStatus{}, err
	}
	// Read password status inside the same transaction BEFORE creating any session or setting cookies,
	// so a status read fault fails login cleanly without leaving a usable session (P5-20 #2).
	st, err := s.passwordStatus(ctx, tx, actor.ID)
	if err != nil {
		return httpx.Actor{}, PasswordStatus{}, err
	}

	if _, err = tx.ExecContext(ctx, `DELETE FROM iam_sessions WHERE expires_at<=clock_timestamp() OR last_seen_at <= clock_timestamp() - ($1 * interval '1 minute')`, cfg.IdleTimeoutMinutes); err != nil {
		return httpx.Actor{}, PasswordStatus{}, err
	}
	if c, e := r.Cookie(httpx.SessionCookieName); e == nil {
		if _, err = tx.ExecContext(ctx, "DELETE FROM iam_sessions WHERE token_hash=$1", store.TokenDigest(c.Value)); err != nil {
			return httpx.Actor{}, PasswordStatus{}, err
		}
	}
	ua := strings.TrimSpace(r.UserAgent())
	if len(ua) > 256 {
		ua = ua[:256]
	}
	if _, err = tx.ExecContext(ctx, `
INSERT INTO iam_sessions(token_hash,user_id,expires_at,id,created_at,last_seen_at,ip_address,user_agent,csrf_token)
VALUES ($1,$2,clock_timestamp()+($3 * interval '1 hour'),$4,clock_timestamp(),clock_timestamp(),$5,$6,$7)`, store.TokenDigest(tok), actor.ID, cfg.AbsoluteTimeoutHours, sid, clientIP(r), ua, csrf); err != nil {
		return httpx.Actor{}, PasswordStatus{}, err
	}
	// Enforce max concurrent sessions per user (方案 7.2: default 5), evicting oldest sessions.
	if _, err = tx.ExecContext(ctx, `
DELETE FROM iam_sessions
WHERE user_id=$1 AND token_hash NOT IN (
 SELECT token_hash FROM iam_sessions WHERE user_id=$1 ORDER BY created_at DESC, token_hash DESC LIMIT $2
)`, actor.ID, cfg.MaxConcurrentSessions); err != nil {
		return httpx.Actor{}, PasswordStatus{}, err
	}
	if err = tx.Commit(); err != nil {
		return httpx.Actor{}, PasswordStatus{}, err
	}
	maxAge := cfg.AbsoluteTimeoutHours * 3600
	// Keep hiops_session as the FIRST Set-Cookie header so single-cookie callers remain deterministic.
	s.cookie(w, tok, maxAge)
	s.csrfCookie(w, csrf, maxAge)
	return actor, st, nil
}
func (s *Service) login(w http.ResponseWriter, r *http.Request) {
	var in IAMLoginRequest
	if !httpx.DecodeLimit(w, r, &in, 16<<10) {
		return
	}
	if !s.allowPasswordAttempt(r) {
		httpx.Fail(w, http.StatusTooManyRequests, "登录次数过多，请稍后再试")
		return
	}
	normUser := strings.ToLower(strings.TrimSpace(in.Username))
	ip := clientIP(r)
	id, hash, err := s.verifyAccountPassword(r.Context(), normUser, in.Password)
	if err != nil {
		_ = auditpkg.RecordPlatform(r.Context(), s.DB, auditpkg.Event{
			ActorID:      normUser,
			ActorName:    normUser,
			Action:       "auth.login",
			ResourceType: "auth",
			ResourceID:   normUser,
			Outcome:      "failure",
			SourceIP:     ip,
		})
		var re *httpx.ReleaseError
		if errors.As(err, &re) && re.Status == http.StatusUnauthorized && usernamePattern.MatchString(normUser) {
			locked, lErr := s.checkAndApplyLockout(r.Context(), normUser, ip)
			if lErr != nil {
				httpx.InternalError(w, lErr)
				return
			}
			if locked {
				httpx.Fail(w, http.StatusLocked, "连续登录失败次数过多，账号已锁定 15 分钟")
				return
			}
		}
		httpx.ChangeHTTP(w, err)
		return
	}
	// A forced-change account signing in with an expired temporary password is refused
	// (docs/design/页面设计.md 7.9: 临时密码 24 小时内有效，过期后不能登录，请管理员重设).
	if err := s.checkTemporaryPassword(r.Context(), id); err != nil {
		if errors.Is(err, errTemporaryPasswordExpired) {
			_ = auditpkg.RecordPlatform(r.Context(), s.DB, auditpkg.Event{
				ActorID:      id,
				ActorName:    normUser,
				Action:       "auth.login",
				ResourceType: "auth",
				ResourceID:   id,
				Outcome:      "failure",
				SourceIP:     ip,
				Detail:       map[string]any{"reason": "temporary_password_expired"},
			})
		}
		httpx.ChangeHTTP(w, err)
		return
	}
	// Verify TOTP / recovery code when MFA is enabled on this account (方案 7.2).
	mfaEnabled, mfaOK, mfaErr := s.totpService().VerifyUserMFA(r.Context(), id, in.TOTPCode, in.RecoveryCode)
	if mfaErr != nil {
		httpx.InternalError(w, mfaErr)
		return
	}
	if mfaEnabled && !mfaOK {
		if strings.TrimSpace(in.TOTPCode) != "" || strings.TrimSpace(in.RecoveryCode) != "" {
			_ = auditpkg.RecordPlatform(r.Context(), s.DB, auditpkg.Event{
				ActorID:      id,
				ActorName:    normUser,
				Action:       "auth.mfa.verify",
				ResourceType: "auth",
				ResourceID:   id,
				Outcome:      "failure",
				SourceIP:     ip,
			})
			locked, lErr := s.checkAndApplyLockout(r.Context(), normUser, ip)
			if lErr != nil {
				httpx.InternalError(w, lErr)
				return
			}
			if locked {
				httpx.Fail(w, http.StatusLocked, "连续验证失败次数过多，账号已锁定 15 分钟")
				return
			}
		}
		httpx.WriteJSON(w, http.StatusUnauthorized, map[string]any{
			"error":       "请输入有效的双因素动态验证码或恢复码",
			"mfaRequired": true,
		})
		return
	}
	// Transparently upgrade legacy bcrypt/PBKDF2 hashes to Argon2id on successful login.
	if iampassword.NeedsRehash(hash) {
		if upgraded, hErr := iampassword.Hash(in.Password); hErr == nil {
			if _, uErr := s.DB.ExecContext(r.Context(), `UPDATE iam_users SET password_hash=$2 WHERE id=$1 AND password_hash=$3`, id, upgraded, hash); uErr == nil {
				hash = upgraded
			}
		}
	}
	if rErr := s.recordLoginAttempt(r.Context(), normUser, ip, true); rErr != nil {
		httpx.InternalError(w, rErr)
		return
	}
	_, _ = s.DB.ExecContext(r.Context(), `UPDATE iam_users SET locked_until=NULL WHERE id=$1 AND locked_until IS NOT NULL`, id)
	actor, st, err := s.issueSessionWithPasswordStatus(w, r, id, hash)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	_ = auditpkg.RecordPlatform(r.Context(), s.DB, auditpkg.Event{
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "auth.login",
		ResourceType: "auth",
		ResourceID:   actor.ID,
		Outcome:      "success",
		SourceIP:     ip,
	})
	httpx.WriteJSON(w, 200, SessionResponse{Actor: actor, PasswordStatus: st})
}

func (s *Service) allowPasswordAttempt(r *http.Request) bool {
	if s.limiter == nil {
		return true
	}
	addr, _, _ := net.SplitHostPort(r.RemoteAddr)
	now := time.Now()
	s.limiter.mu.Lock()
	defer s.limiter.mu.Unlock()
	for k, a := range s.limiter.attempts {
		if now.Sub(a.From) >= time.Minute {
			delete(s.limiter.attempts, k)
		}
	}
	a := s.limiter.attempts[addr]
	if a.N >= 20 {
		return false
	}
	if a.N == 0 {
		a.From = now
	}
	a.N++
	s.limiter.attempts[addr] = a
	return true
}

func (s *Service) verifyAccountPassword(ctx context.Context, username, password string) (string, string, error) {
	var id, hash string
	var lockedUntil sql.NullTime
	username = strings.ToLower(strings.TrimSpace(username))
	if usernamePattern.MatchString(username) {
		err := s.DB.QueryRowContext(ctx, "SELECT u.id,u.password_hash,u.locked_until FROM iam_users u WHERE u.username=$1 AND "+activeLocalAccount, username).
			Scan(&id, &hash, &lockedUntil)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
	}
	if id != "" && lockedUntil.Valid && lockedUntil.Time.After(time.Now()) {
		return "", "", &httpx.ReleaseError{Status: http.StatusLocked, Message: "账号已因多次登录失败被锁定，请稍后再试或联系管理员解锁"}
	}
	usable := id != "" && hash != "sso-managed"
	if !usable && s.limiter != nil {
		hash = s.limiter.dummyPassword
	}
	if !iampassword.Matches(hash, password) || !usable {
		return "", "", &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "账号或密码有误"}
	}
	return id, hash, nil
}
func (s *Service) logout(w http.ResponseWriter, r *http.Request) {
	actor, _ := s.SessionActor(r)
	if err := s.EndSession(w, r); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if actor.ID != "" {
		_ = auditpkg.RecordPlatform(r.Context(), s.DB, auditpkg.Event{
			ActorID:      actor.ID,
			ActorName:    actor.Name,
			Action:       "auth.logout",
			ResourceType: "auth",
			ResourceID:   actor.ID,
			Outcome:      "success",
			SourceIP:     clientIP(r),
		})
	}
	httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Service) EndSession(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(httpx.SessionCookieName); err == nil {
		if _, err = s.DB.ExecContext(r.Context(), "DELETE FROM iam_sessions WHERE token_hash=$1", store.TokenDigest(c.Value)); err != nil {
			return err
		}
	}
	s.clearSessionCookies(w)
	return nil
}

func (s *Service) listMembers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.Project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT u.id,u.username,u.name,m.role FROM iam_memberships m JOIN iam_users u ON m.user_id=u.id WHERE m.project_id=$1 ORDER BY u.name`, r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []httpx.Actor{}
	for rows.Next() {
		var a httpx.Actor
		if err := rows.Scan(&a.ID, &a.Username, &a.Name, &a.Role); err != nil {
			httpx.InternalError(w, err)
			return
		}
		out = append(out, a)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func (s *Service) listAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.Project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT e.id,COALESCE(u.name,nullif(e.actor_name,''),e.actor_id),e.action,e.resource_id,e.occurred_at FROM audit_env_events e LEFT JOIN iam_users u ON u.id=e.actor_id WHERE e.project_id=$1 ORDER BY e.id DESC LIMIT 300`, r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var actor, action, target string
		var at time.Time
		if err := rows.Scan(&id, &actor, &action, &target, &at); err != nil {
			httpx.InternalError(w, err)
			return
		}
		out = append(out, map[string]any{"id": id, "actor": actor, "action": action, "target": target, "createdAt": at})
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}
