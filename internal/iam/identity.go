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
)

const (
	sessionCookieName = httpx.SessionCookieName
	csrfCookieName    = httpx.CSRFCookieName
)

const activeLocalAccount = `u.account_status='active' AND u.id<>'demo-user'
AND u.password_hash NOT IN ('external-only','pending-activation','pending-reset','disabled')`

type loginAttempt struct {
	N    int
	From time.Time
}

var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,47}$`)
var ranks = map[string]int{"viewer": 1, "auditor": 1, "operator": 2, "admin": 3}

func validPassword(v string) bool { return len(v) >= 12 && len(v) <= 72 }
func validLabel(v string) bool    { return strings.TrimSpace(v) != "" && len(v) <= 150 }

func (s *Service) registerIdentity(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/bootstrap", Scope: httpx.ScopePublic}, func(w http.ResponseWriter, r *http.Request) {
		var current *Actor
		a, err := s.sessionActor(r)
		if err == nil {
			current = &a
		} else if !errors.Is(err, http.ErrNoCookie) && !errors.Is(err, sql.ErrNoRows) {
			internalError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"user": current})
	})
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/login", Scope: httpx.ScopePublic}, s.login)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/logout", Scope: httpx.ScopePublic}, s.logout)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/account/password", Scope: httpx.ScopeAuthenticated}, s.changePassword)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/account/revoke", Scope: httpx.ScopeAuthenticated}, s.revokeSessions)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/session", Scope: httpx.ScopeAuthenticated}, func(w http.ResponseWriter, r *http.Request) {
		a, ok := s.actor(w, r)
		if !ok {
			return
		}
		st, err := s.passwordStatus(r.Context(), a.ID)
		if err != nil {
			writeJSON(w, 200, a)
			return
		}
		writeJSON(w, 200, struct {
			Actor
			PasswordStatus
		}{Actor: a, PasswordStatus: st})
	})
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/audit", Permission: PermAuditLogRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.listAudit)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/members", Permission: PermEnvMemberRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.listMembers)
}

func (s *Service) sessionActor(r *http.Request) (Actor, error) {
	if ac, ok := authorizedFromContext(r.Context()); ok && ac.actor.ID != "" {
		return ac.actor, nil
	}
	if _, ok := IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		bt, err := s.authenticateBearerToken(r)
		if err != nil {
			return Actor{}, err
		}
		return bt.Actor, nil
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return Actor{}, err
	}
	cfg := s.loadAuthSettings(r.Context(), s.DB)
	tokHash := tokenDigest(c.Value)
	var a Actor
	var lastSeen time.Time
	err = s.DB.QueryRowContext(r.Context(), `SELECT u.id,u.name,u.username,u.is_admin,s.last_seen_at
 FROM iam_sessions s JOIN iam_users u ON u.id=s.user_id
 WHERE s.token_hash=$1 AND s.expires_at>clock_timestamp()
   AND s.last_seen_at > clock_timestamp() - ($2 * interval '1 minute')
   AND `+activeLocalAccount, tokHash, cfg.IdleTimeoutMinutes).
		Scan(&a.ID, &a.Name, &a.Username, &a.IsAdmin, &lastSeen)
	if err != nil {
		return Actor{}, err
	}
	if time.Since(lastSeen) >= time.Minute {
		_, _ = s.DB.ExecContext(r.Context(), `UPDATE iam_sessions SET last_seen_at=clock_timestamp() WHERE token_hash=$1`, tokHash)
	}
	return a, nil
}

func (s *Service) actor(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	a, err := s.sessionActor(r)
	if errors.Is(err, http.ErrNoCookie) {
		fail(w, 401, "请先登录")
		return Actor{}, false
	}
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 401, "会话已结束，请重新登录")
		return Actor{}, false
	}
	if err != nil {
		internalError(w, err)
		return Actor{}, false
	}
	return a, true
}

// Read the session after taking the account lock so a waiter observes a
// concurrent credential or session revocation before making its change.
func lockLocalSession(r *http.Request, tx *sql.Tx, actorID string, write bool) (string, bool, error) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", false, &releaseError{Status: 401, Message: "请先登录"}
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
		return "", false, &releaseError{Status: 401, Message: "会话已结束，请重新登录"}
	}
	if err != nil {
		return "", false, err
	}
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM iam_sessions
 WHERE token_hash=$1 AND user_id=$2 AND expires_at>clock_timestamp()
   AND last_seen_at > clock_timestamp() - (COALESCE((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'), 30) * interval '1 minute')
)`, tokenDigest(cookie.Value), actorID).Scan(&valid)
	if err != nil {
		return "", false, err
	}
	if !valid {
		return "", false, &releaseError{Status: 401, Message: "会话已结束，请重新登录"}
	}
	return hash, admin, nil
}

func (s *Service) project(w http.ResponseWriter, r *http.Request, minRole string) (Actor, bool) {
	project := r.PathValue("project")
	if ac, ok := authorizedFromContext(r.Context()); ok && ac.decision.Allowed && (ac.envID == project || ac.scope == httpx.ScopePlatform) {
		a := ac.actor
		// Keep internal role ranking consistent when a multi-action handler checks a stricter role
		// (e.g. changesAct / inventoryCommand checking "admin" vs "operator" per body action).
		if a.Role == "" {
			a.Role = EffectiveRoleLabel(ac.decision.MatchedRoleCode, ac.decision.IsEnvAdmin)
		}
		if project != "" {
			httpx.ObserveProject(r, project)
		}
		if minRole != "" && ranks[minRole] > 0 && ranks[a.Role] > 0 && ranks[a.Role] < ranks[minRole] {
			// If the route itself declared an exact single permission that was already authorized
			// for a custom role, allow; for built-in roles (viewer/auditor/operator) respect stricter handler checks.
			if _, isBuiltin := BuiltinRoleByCode(ac.decision.MatchedRoleCode); isBuiltin {
				fail(w, 403, "当前角色无此操作权限")
				return a, false
			}
		}
		return a, true
	}
	var a Actor
	subjectType := SubjectUser
	if _, ok := IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		bt, err := s.authenticateBearerToken(r)
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 401, "访问令牌无效或已过期")
			return Actor{}, false
		}
		if err != nil {
			internalError(w, err)
			return Actor{}, false
		}
		a = bt.Actor
		if bt.OwnerType != "" {
			subjectType = bt.OwnerType
		}
	} else {
		var ok bool
		a, ok = s.actor(w, r)
		if !ok {
			return a, false
		}
	}
	var err error
	if subjectType == SubjectUser {
		err = s.DB.QueryRowContext(r.Context(), "SELECT role FROM iam_memberships WHERE project_id=$1 AND user_id=$2", project, a.ID).Scan(&a.Role)
	} else {
		err = sql.ErrNoRows
	}
	if errors.Is(err, sql.ErrNoRows) {
		// Fall back to IAM bindings (direct or group) for custom roles or service accounts.
		var groups []string
		var gErr error
		if subjectType == SubjectUser {
			groups, gErr = subjectGroups(r.Context(), s.DB, SubjectUser, a.ID)
		}
		if gErr == nil {
			envCodes, bErr := loadEnvScopeRoles(r.Context(), s.DB, subjectType, a.ID, groups, project)
			if bErr == nil && len(envCodes) > 0 {
				a.Role = EffectiveRoleLabel(highestRoleCode(envCodes), envCodes[RoleEnvAdmin])
				err = nil
			} else if bErr == nil {
				if hasAny, hErr := subjectHasAnyEnvBinding(r.Context(), s.DB, subjectType, a.ID, groups, project); hErr == nil && hasAny {
					// Application-only or resource-only bindings grant base entry as viewer;
					// application/resource handlers verify exact target scope.
					a.Role = "viewer"
					err = nil
				}
			}
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "环境不存在")
		return a, false
	}
	if err != nil {
		internalError(w, err)
		return a, false
	}
	httpx.ObserveProject(r, project)
	if ranks[a.Role] < ranks[minRole] {
		fail(w, 403, "当前角色无此操作权限")
		return a, false
	}
	return a, true
}
func (s *Service) cookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: value, Path: "/", HttpOnly: true, Secure: s.SecureCookie, SameSite: http.SameSiteStrictMode, MaxAge: age})
}

func (s *Service) csrfCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: csrfCookieName, Value: value, Path: "/", HttpOnly: false, Secure: s.SecureCookie, SameSite: http.SameSiteStrictMode, MaxAge: age})
}

func (s *Service) clearSessionCookies(w http.ResponseWriter) {
	s.cookie(w, "", -1)
	s.csrfCookie(w, "", -1)
}

func (s *Service) issueSession(w http.ResponseWriter, r *http.Request, actorID, verifiedHash string) (Actor, error) {
	tok := uid() + uid()
	sid := "sess-" + uid()[:16]
	csrf := uid()
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Actor{}, err
	}
	defer tx.Rollback()
	cfg := s.loadAuthSettings(ctx, tx)
	var actor Actor
	err = tx.QueryRowContext(ctx, `SELECT u.id,u.name,u.username,u.is_admin FROM iam_users u WHERE u.id=$1
		AND u.password_hash=$2 AND `+activeLocalAccount+` FOR SHARE`, actorID, verifiedHash).
		Scan(&actor.ID, &actor.Name, &actor.Username, &actor.IsAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return Actor{}, &releaseError{Status: 401, Message: "账号凭据已变更，请重新登录"}
	}
	if err != nil {
		return Actor{}, err
	}

	if _, err = tx.ExecContext(ctx, `DELETE FROM iam_sessions WHERE expires_at<=clock_timestamp() OR last_seen_at <= clock_timestamp() - ($1 * interval '1 minute')`, cfg.IdleTimeoutMinutes); err != nil {
		return Actor{}, err
	}
	if c, e := r.Cookie(sessionCookieName); e == nil {
		if _, err = tx.ExecContext(ctx, "DELETE FROM iam_sessions WHERE token_hash=$1", tokenDigest(c.Value)); err != nil {
			return Actor{}, err
		}
	}
	ua := strings.TrimSpace(r.UserAgent())
	if len(ua) > 256 {
		ua = ua[:256]
	}
	if _, err = tx.ExecContext(ctx, `
INSERT INTO iam_sessions(token_hash,user_id,expires_at,id,created_at,last_seen_at,ip_address,user_agent,csrf_token)
VALUES ($1,$2,clock_timestamp()+($3 * interval '1 hour'),$4,clock_timestamp(),clock_timestamp(),$5,$6,$7)`, tokenDigest(tok), actor.ID, cfg.AbsoluteTimeoutHours, sid, clientIP(r), ua, csrf); err != nil {
		return Actor{}, err
	}
	// Enforce max concurrent sessions per user (方案 7.2: default 5), evicting oldest sessions.
	if _, err = tx.ExecContext(ctx, `
DELETE FROM iam_sessions
WHERE user_id=$1 AND token_hash NOT IN (
 SELECT token_hash FROM iam_sessions WHERE user_id=$1 ORDER BY created_at DESC, token_hash DESC LIMIT $2
)`, actor.ID, cfg.MaxConcurrentSessions); err != nil {
		return Actor{}, err
	}
	if err = tx.Commit(); err != nil {
		return Actor{}, err
	}
	maxAge := cfg.AbsoluteTimeoutHours * 3600
	// Keep hiops_session as the FIRST Set-Cookie header so single-cookie callers remain deterministic.
	s.cookie(w, tok, maxAge)
	s.csrfCookie(w, csrf, maxAge)
	return actor, nil
}
func (s *Service) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username     string `json:"username"`
		Password     string `json:"password"`
		TOTPCode     string `json:"totpCode"`
		RecoveryCode string `json:"recoveryCode"`
	}
	if !decodeLimit(w, r, &in, 16<<10) {
		return
	}
	if !s.allowPasswordAttempt(r) {
		fail(w, http.StatusTooManyRequests, "登录次数过多，请稍后再试")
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
		var re *releaseError
		if errors.As(err, &re) && re.Status == http.StatusUnauthorized && usernamePattern.MatchString(normUser) {
			locked, lErr := s.checkAndApplyLockout(r.Context(), normUser, ip)
			if lErr != nil {
				internalError(w, lErr)
				return
			}
			if locked {
				fail(w, http.StatusLocked, "连续登录失败次数过多，账号已锁定 15 分钟")
				return
			}
		}
		changeHTTP(w, err)
		return
	}
	// Verify TOTP / recovery code when MFA is enabled on this account (方案 7.2).
	mfaEnabled, mfaOK, mfaErr := s.verifyUserMFA(r.Context(), id, in.TOTPCode, in.RecoveryCode)
	if mfaErr != nil {
		internalError(w, mfaErr)
		return
	}
	if mfaEnabled && !mfaOK {
		_ = auditpkg.RecordPlatform(r.Context(), s.DB, auditpkg.Event{
			ActorID:      id,
			ActorName:    normUser,
			Action:       "auth.mfa.verify",
			ResourceType: "auth",
			ResourceID:   id,
			Outcome:      "failure",
			SourceIP:     ip,
		})
		if strings.TrimSpace(in.TOTPCode) != "" || strings.TrimSpace(in.RecoveryCode) != "" {
			locked, lErr := s.checkAndApplyLockout(r.Context(), normUser, ip)
			if lErr != nil {
				internalError(w, lErr)
				return
			}
			if locked {
				fail(w, http.StatusLocked, "连续验证失败次数过多，账号已锁定 15 分钟")
				return
			}
		} else if rErr := s.recordLoginAttempt(r.Context(), normUser, ip, false); rErr != nil {
			internalError(w, rErr)
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":       "请输入有效的双因素动态验证码或恢复码",
			"mfaRequired": true,
		})
		return
	}
	// Transparently upgrade legacy bcrypt/PBKDF2 hashes to Argon2id on successful login.
	if needsPasswordRehash(hash) {
		if upgraded, hErr := hashAccountPassword(in.Password); hErr == nil {
			if _, uErr := s.DB.ExecContext(r.Context(), `UPDATE iam_users SET password_hash=$2 WHERE id=$1 AND password_hash=$3`, id, upgraded, hash); uErr == nil {
				hash = upgraded
			}
		}
	}
	if rErr := s.recordLoginAttempt(r.Context(), normUser, ip, true); rErr != nil {
		internalError(w, rErr)
		return
	}
	_, _ = s.DB.ExecContext(r.Context(), `UPDATE iam_users SET locked_until=NULL WHERE id=$1 AND locked_until IS NOT NULL`, id)
	actor, err := s.issueSession(w, r, id, hash)
	if err != nil {
		changeHTTP(w, err)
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
	st, err := s.passwordStatus(r.Context(), actor.ID)
	if err != nil {
		writeJSON(w, 200, actor)
		return
	}
	writeJSON(w, 200, struct {
		Actor
		PasswordStatus
	}{Actor: actor, PasswordStatus: st})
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
		return "", "", &releaseError{Status: http.StatusLocked, Message: "账号已因多次登录失败被锁定，请稍后再试或联系管理员解锁"}
	}
	usable := id != "" && hash != "sso-managed"
	if !usable && s.limiter != nil {
		hash = s.limiter.dummyPassword
	}
	if !matchesAccountPassword(hash, password) || !usable {
		return "", "", &releaseError{Status: http.StatusUnauthorized, Message: "账号或密码有误"}
	}
	return id, hash, nil
}
func (s *Service) logout(w http.ResponseWriter, r *http.Request) {
	actor, _ := s.sessionActor(r)
	if err := s.endSession(w, r); err != nil {
		internalError(w, err)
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
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Service) endSession(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(sessionCookieName); err == nil {
		if _, err = s.DB.ExecContext(r.Context(), "DELETE FROM iam_sessions WHERE token_hash=$1", tokenDigest(c.Value)); err != nil {
			return err
		}
	}
	s.clearSessionCookies(w)
	return nil
}

func (s *Service) listMembers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT u.id,u.username,u.name,m.role FROM iam_memberships m JOIN iam_users u ON m.user_id=u.id WHERE m.project_id=$1 ORDER BY u.name`, r.PathValue("project"))
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()
	out := []Actor{}
	for rows.Next() {
		var a Actor
		if err := rows.Scan(&a.ID, &a.Username, &a.Name, &a.Role); err != nil {
			internalError(w, err)
			return
		}
		out = append(out, a)
	}
	if err = rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, out)
}
func lockMembershipAdmin(r *http.Request, tx *sql.Tx, p, actorID string) (bool, error) {
	ctx := r.Context()
	if err := lockReleaseProject(ctx, tx, p); err != nil {
		return false, err
	}
	var id, role string
	if err := tx.QueryRowContext(ctx, "SELECT id FROM env_environments WHERE id=$1 FOR UPDATE", p).Scan(&id); err != nil {
		return false, err
	}
	_, admin, err := lockLocalSession(r, tx, actorID, false)
	if err != nil {
		return false, err
	}
	err = tx.QueryRowContext(ctx, "SELECT role FROM iam_memberships WHERE project_id=$1 AND user_id=$2", p, actorID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		var hasEnvAdmin bool
		if bErr := tx.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_bindings b JOIN iam_roles r ON r.id=b.role_id
 WHERE b.scope_env_id=$1 AND b.scope_type='environment' AND r.code=$2
   AND ((b.subject_type='user' AND b.subject_id=$3)
     OR (b.subject_type='group' AND b.subject_id IN (SELECT group_id FROM iam_group_members WHERE user_id=$3)))
)`, p, RoleEnvAdmin, actorID).Scan(&hasEnvAdmin); bErr != nil {
			return false, bErr
		}
		if hasEnvAdmin {
			role = "admin"
			err = nil
		}
	}
	if errors.Is(err, sql.ErrNoRows) || (err == nil && role != "admin") {
		return false, &releaseError{Status: 403, Message: "需要环境管理员权限"}
	}
	return admin, err
}
func (s *Service) listAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT e.id,COALESCE(u.name,nullif(e.actor_name,''),e.actor_id),e.action,e.resource_id,e.occurred_at FROM audit_env_events e LEFT JOIN iam_users u ON u.id=e.actor_id WHERE e.project_id=$1 ORDER BY e.id DESC LIMIT 300`, r.PathValue("project"))
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id int64
		var actor, action, target string
		var at time.Time
		if err := rows.Scan(&id, &actor, &action, &target, &at); err != nil {
			internalError(w, err)
			return
		}
		out = append(out, map[string]any{"id": id, "actor": actor, "action": action, "target": target, "createdAt": at})
	}
	if err = rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, out)
}
