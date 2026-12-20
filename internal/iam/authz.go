package iam

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	iamperm "hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// PermVersionHeader carries a deterministic opaque fingerprint of the caller's
// current authorization and menu presentation state (DESIGN.md 9.5).
const PermVersionHeader = "X-HiOPS-Perm-Version"

// AuthzRequest describes a single simplified authorization decision request (任务书 Z3).
type AuthzRequest struct {
	SubjectType string // "user"
	SubjectID   string
	Permission  string
	AnyOf       []string
	ScopeType   string // "platform" or "environment"
	EnvID       string
}

// AuthzDecision is the outcome of a simplified level-based authorization evaluation.
type AuthzDecision struct {
	Allowed         bool
	HasEnvBinding   bool
	IsEnvAdmin      bool
	MemberLevel     iamperm.Level
	MatchedRoleCode string
	Reason          string
}

type authzCtxKey struct{}

type authorizedContext struct {
	actor           httpx.Actor
	subjectType     string // "user"
	authSubjectType string // "user" or "personal_token"
	scope           httpx.ScopeKind
	envID           string
	decision        AuthzDecision
}

func withAuthorizedContext(ctx context.Context, ac authorizedContext) context.Context {
	if ac.authSubjectType != "" {
		ctx = store.WithSubjectType(ctx, ac.authSubjectType)
	} else if ac.subjectType != "" {
		ctx = store.WithSubjectType(ctx, ac.subjectType)
	}
	return context.WithValue(ctx, authzCtxKey{}, ac)
}

func authorizedFromContext(ctx context.Context) (authorizedContext, bool) {
	ac, ok := ctx.Value(authzCtxKey{}).(authorizedContext)
	return ac, ok
}

// RequestSubjectType returns the authenticated binding subject type ("user").
func RequestSubjectType(ctx context.Context) string {
	if ac, ok := authorizedFromContext(ctx); ok && ac.subjectType != "" {
		return ac.subjectType
	}
	return iamperm.SubjectUser
}

// AuthorizedEnvRole returns the compatibility environment role ("admin"/"operator"/"viewer")
// granted by AuthorizeMiddleware for envID, if present in ctx.
func AuthorizedEnvRole(ctx context.Context, envID string) (string, bool) {
	ac, ok := authorizedFromContext(ctx)
	if !ok || !ac.decision.Allowed {
		return "", false
	}
	if envID != "" && ac.envID != "" && ac.envID != envID {
		return "", false
	}
	if ac.actor.IsAdmin || ac.decision.IsEnvAdmin {
		return "admin", true
	}
	if role := iamperm.LevelToLegacyRole(ac.decision.MemberLevel); role != "" {
		return role, true
	}
	return EffectiveRoleLabel(ac.decision.MatchedRoleCode, ac.decision.IsEnvAdmin), true
}

// EffectiveRoleLabel converts an IAM role code to the compatibility role string used by handlers.
func EffectiveRoleLabel(roleCode string, isEnvAdmin bool) string {
	if isEnvAdmin || roleCode == iamperm.RoleEnvAdmin || roleCode == iamperm.RolePlatformAdmin {
		return "admin"
	}
	if lv, ok := iamperm.LegacyRoleToLevel(roleCode); ok {
		return iamperm.LevelToLegacyRole(lv)
	}
	return "viewer"
}

// AuthzQueryer abstracts *sql.DB / *sql.Tx for authorization evaluation and testing.
type AuthzQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// UserEnvLevel reads a user's single environment level directly from iam_memberships (任务书 Z3 第 3 条).
func UserEnvLevel(ctx context.Context, q AuthzQueryer, envID, userID string) (iamperm.Level, bool, error) {
	return memberEnvLevel(ctx, q, `SELECT level FROM iam_memberships WHERE project_id=$1 AND user_id=$2`, envID, userID)
}

// liveUserEnvLevel is UserEnvLevel for the route authorizer: a membership in a
// deleted environment (P6-15) no longer opens that environment's routes.
func liveUserEnvLevel(ctx context.Context, q AuthzQueryer, envID, userID string) (iamperm.Level, bool, error) {
	return memberEnvLevel(ctx, q, `SELECT m.level FROM iam_memberships m
 JOIN env_environments e ON e.id=m.project_id AND e.deleted_at IS NULL
 WHERE m.project_id=$1 AND m.user_id=$2`, envID, userID)
}

func memberEnvLevel(ctx context.Context, q AuthzQueryer, query, envID, userID string) (iamperm.Level, bool, error) {
	if envID == "" || userID == "" {
		return iamperm.LevelNone, false, nil
	}
	var raw string
	err := q.QueryRowContext(ctx, query, envID, userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return iamperm.LevelNone, false, nil
	}
	if err != nil {
		return iamperm.LevelNone, false, err
	}
	lv, ok := iamperm.ParseMemberLevel(raw)
	if !ok {
		return iamperm.LevelNone, false, nil
	}
	return lv, true, nil
}

func userMaxEnvLevel(ctx context.Context, q AuthzQueryer, userID string) (iamperm.Level, bool, error) {
	if userID == "" {
		return iamperm.LevelNone, false, nil
	}
	var rank int
	err := q.QueryRowContext(ctx, `
SELECT COALESCE(MAX(CASE level WHEN 'manage' THEN 3 WHEN 'operate' THEN 2 WHEN 'read' THEN 1 ELSE 0 END), 0)
FROM iam_memberships WHERE user_id=$1`, userID).Scan(&rank)
	if err != nil {
		return iamperm.LevelNone, false, err
	}
	switch rank {
	case 3:
		return iamperm.LevelManage, true, nil
	case 2:
		return iamperm.LevelOperate, true, nil
	case 1:
		return iamperm.LevelRead, true, nil
	default:
		return iamperm.LevelNone, false, nil
	}
}

func levelToBuiltinRoleCode(lv iamperm.Level) string {
	switch lv {
	case iamperm.LevelPlatform:
		return iamperm.RolePlatformAdmin
	case iamperm.LevelManage:
		return iamperm.RoleEnvAdmin
	case iamperm.LevelOperate:
		return iamperm.RoleEnvOperator
	case iamperm.LevelRead:
		return iamperm.RoleEnvViewer
	default:
		return ""
	}
}

// Evaluate computes a simplified level-based IAM decision (任务书 2.3 / Z3).
func Evaluate(ctx context.Context, q AuthzQueryer, req AuthzRequest) (AuthzDecision, error) {
	needed := make([]string, 0, 1+len(req.AnyOf))
	if req.Permission != "" {
		needed = append(needed, req.Permission)
	}
	needed = append(needed, req.AnyOf...)
	if len(needed) == 0 {
		return AuthzDecision{Allowed: true}, nil
	}
	if req.SubjectID == "" {
		return AuthzDecision{Allowed: false, Reason: "未识别的访问主体"}, nil
	}
	routeLevel, ok := iamperm.RequiredLevel(needed...)
	if !ok {
		return AuthzDecision{Allowed: false, Reason: "未识别的路由权限级别"}, nil
	}

	var isPlatformAdmin bool
	err := q.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active'`, req.SubjectID).Scan(&isPlatformAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return AuthzDecision{Allowed: false, Reason: "账号不存在或已停用"}, nil
	}
	if err != nil {
		return AuthzDecision{}, err
	}
	if isPlatformAdmin {
		if req.ScopeType != iamperm.ScopePlatform && req.EnvID != "" {
			var envExists bool
			if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)`, req.EnvID).Scan(&envExists); err != nil {
				return AuthzDecision{}, err
			}
			if !envExists {
				return AuthzDecision{Allowed: false, HasEnvBinding: false, Reason: "环境不存在"}, nil
			}
		}
		return AuthzDecision{
			Allowed:         true,
			HasEnvBinding:   true,
			IsEnvAdmin:      true,
			MemberLevel:     iamperm.LevelPlatform,
			MatchedRoleCode: iamperm.RolePlatformAdmin,
		}, nil
	}

	if req.ScopeType == iamperm.ScopePlatform {
		if routeLevel == iamperm.LevelPlatform {
			return AuthzDecision{Allowed: false, Reason: "需要平台管理员权限"}, nil
		}
		maxLv, hasAny, err := userMaxEnvLevel(ctx, q, req.SubjectID)
		if err != nil {
			return AuthzDecision{}, err
		}
		if iamperm.Decide(false, maxLv, hasAny, routeLevel) {
			return AuthzDecision{
				Allowed:         true,
				HasEnvBinding:   true,
				IsEnvAdmin:      maxLv == iamperm.LevelManage,
				MemberLevel:     maxLv,
				MatchedRoleCode: levelToBuiltinRoleCode(maxLv),
			}, nil
		}
		return AuthzDecision{Allowed: false, Reason: "需要平台管理员权限"}, nil
	}

	if req.EnvID == "" {
		return AuthzDecision{Allowed: false, Reason: "缺少目标环境标识"}, nil
	}
	memberLv, hasMember, err := UserEnvLevel(ctx, q, req.EnvID, req.SubjectID)
	if err != nil {
		return AuthzDecision{}, err
	}
	if !hasMember {
		return AuthzDecision{Allowed: false, HasEnvBinding: false, Reason: "环境不存在"}, nil
	}
	allowed := iamperm.Decide(false, memberLv, true, routeLevel)
	dec := AuthzDecision{
		Allowed:         allowed,
		HasEnvBinding:   true,
		IsEnvAdmin:      memberLv == iamperm.LevelManage,
		MemberLevel:     memberLv,
		MatchedRoleCode: levelToBuiltinRoleCode(memberLv),
	}
	if !allowed {
		dec.Reason = "当前成员级别无此操作权限"
	}
	return dec, nil
}

// HasPlatformPermission reports whether userID is an active platform administrator.
func (s *Service) HasPlatformPermission(ctx context.Context, userID, permCode string) (bool, error) {
	dec, err := Evaluate(ctx, s.DB, AuthzRequest{
		SubjectType: iamperm.SubjectUser,
		SubjectID:   userID,
		Permission:  permCode,
		ScopeType:   iamperm.ScopePlatform,
	})
	if err != nil {
		return false, err
	}
	return dec.Allowed, nil
}

// EffectiveLevelAndPermissions returns whether userID is a platform admin, their level in envID
// ("platform" / "manage" / "operate" / "read" / ""), and the expanded platform + env permissions.
func (s *Service) EffectiveLevelAndPermissions(ctx context.Context, userID, envID string) (isPlatformAdmin bool, envLevel string, platformPerms []string, envPerms []string, err error) {
	if err = s.DB.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active'`, userID).Scan(&isPlatformAdmin); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, "", []string{}, []string{}, nil
		}
		return false, "", nil, nil, err
	}
	if isPlatformAdmin {
		platformPerms = iamperm.PlatformPermissions()
		if envID != "" {
			envLevel = iamperm.MemberLevelManage
			envPerms = iamperm.EnvPermissionsForLevel(iamperm.LevelPlatform)
		} else {
			envPerms = []string{}
		}
		return true, envLevel, platformPerms, envPerms, nil
	}

	platformPerms = []string{}
	envPerms = []string{}
	if envID != "" {
		lv, hasMember, lErr := UserEnvLevel(ctx, s.DB, envID, userID)
		if lErr != nil {
			return false, "", nil, nil, lErr
		}
		if hasMember {
			envLevel = lv.String()
			envPerms = iamperm.EnvPermissionsForLevel(lv)
		}
	}
	return false, envLevel, platformPerms, envPerms, nil
}

// EffectivePermissions returns platform permissions and (when envID != "") environment permissions
// expanded strictly from the user's platform admin status or environment membership level (任务书 Z3).
func (s *Service) EffectivePermissions(ctx context.Context, userID, envID string) (platformPerms []string, envPerms []string, err error) {
	_, _, platformPerms, envPerms, err = s.EffectiveLevelAndPermissions(ctx, userID, envID)
	return platformPerms, envPerms, err
}

// isPermVersionRefreshRoute lists the shell/auth bootstrap endpoints that carry
// X-HiOPS-Perm-Version on success; business endpoints emit it only on 403/404 denials
// to avoid per-request overhead on hot data paths (DESIGN.md 9.5).
func isPermVersionRefreshRoute(pattern string) bool {
	switch pattern {
	case "/me", "/me/navigation", "/me/permissions", "/environments":
		return true
	}
	return false
}

// permVersion returns a deterministic opaque fingerprint bound to the caller's
// subject identity (userID + subjectType), account status/admin flag, ONLY the
// environments visible to this caller, and ONLY the menu presentation settings
// that affect this caller. Changes to unrelated environments or inaccessible
// platform menus do not perturb this caller's version.
func (s *Service) permVersion(ctx context.Context, actor httpx.Actor) string {
	if s == nil || s.DB == nil || actor.ID == "" {
		return ""
	}
	var isAdmin bool
	var accountStatus, username string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT is_admin, account_status, username FROM iam_users WHERE id=$1`,
		actor.ID,
	).Scan(&isAdmin, &accountStatus, &username); err != nil {
		// Minimal test schemas may omit username column.
		if fallbackErr := s.DB.QueryRowContext(ctx,
			`SELECT is_admin, account_status FROM iam_users WHERE id=$1`,
			actor.ID,
		).Scan(&isAdmin, &accountStatus); fallbackErr != nil {
			return ""
		}
	}

	var envState, menuState string
	if isAdmin {
		err := s.DB.QueryRowContext(ctx, `
SELECT
  COALESCE((SELECT string_agg(id || ':' || environment_class || ':' || name, ',' ORDER BY id) FROM env_environments WHERE deleted_at IS NULL), ''),
  COALESCE((SELECT string_agg(menu_key || ':' || enabled::text || ':' || show_order::text || ':' || display_name, ',' ORDER BY menu_key) FROM iam_menu_settings), '')`,
		).Scan(&envState, &menuState)
		if err != nil {
			envState, menuState = "", ""
		}
	} else {
		err := s.DB.QueryRowContext(ctx, `
SELECT
  COALESCE((
    SELECT string_agg(e.id || '=' || m.level || ':' || e.environment_class || ':' || e.name, ',' ORDER BY e.id)
    FROM iam_memberships m
    JOIN env_environments e ON e.id = m.project_id AND e.deleted_at IS NULL
    WHERE m.user_id = $1
  ), ''),
  COALESCE((
    SELECT string_agg(menu_key || ':' || enabled::text || ':' || show_order::text || ':' || display_name, ',' ORDER BY menu_key)
    FROM iam_menu_settings
    WHERE menu_key <> 'system' AND menu_key NOT LIKE 'system.%'
      AND EXISTS (SELECT 1 FROM iam_memberships WHERE user_id = $1)
  ), '')`,
			actor.ID,
		).Scan(&envState, &menuState)
		if err != nil {
			// Minimal test schemas may omit env_environments or iam_menu_settings.
			if fallbackErr := s.DB.QueryRowContext(ctx, `
SELECT COALESCE((SELECT string_agg(project_id || '=' || role, ',' ORDER BY project_id) FROM iam_memberships WHERE user_id=$1), '')`,
				actor.ID,
			).Scan(&envState); fallbackErr != nil {
				return ""
			}
		}
	}

	payload := actor.SubjectType + "|" + actor.ID + "|" + username + "|" +
		boolText(isAdmin) + "|" + accountStatus + "\n" + envState + "\n" + menuState
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:8])
}

func boolText(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func (s *Service) writePermVersionHeader(w http.ResponseWriter, r *http.Request, actor httpx.Actor) {
	if ver := s.permVersion(r.Context(), actor); ver != "" {
		w.Header().Set(PermVersionHeader, ver)
	}
}

// isSecurityGateExemptRoute lists only the routes strictly required during
// forced password change (P5-20 #2 / docs/design/页面设计.md 7.9):
// login/logout bootstrap, reading forced-change state (/me, /session),
// changing password (/me/password, /account/password), and signing out (/logout, /account/revoke).
func isSecurityGateExemptRoute(pattern string) bool {
	switch pattern {
	case "/bootstrap", "/login", "/logout", "/session",
		"/account/password", "/account/revoke",
		"/me", "/me/password":
		return true
	}
	return false
}

// PasswordGateRequired reports whether actorID must change their password
// (forced initial/reset temporary password or expired local password).
func (s *Service) PasswordGateRequired(ctx context.Context, actorID string) (bool, error) {
	st, err := s.passwordStatus(ctx, s.DB, actorID)
	if err != nil {
		return false, err
	}
	return st.MustChangePassword || st.PasswordExpired, nil
}

// EnforcePasswordGate blocks non-exempt requests from interactive user sessions
// when forced password change or password expiry applies, failing closed on read faults.
func (s *Service) EnforcePasswordGate(w http.ResponseWriter, r *http.Request, actor httpx.Actor) bool {
	if actor.SubjectType == store.SubjectTypePersonalToken {
		return true
	}
	blocked, err := s.PasswordGateRequired(r.Context(), actor.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if blocked {
		httpx.Fail(w, http.StatusForbidden, "密码须修改后方可继续操作，请先完成改密")
		return false
	}
	return true
}

// AuthorizeMiddleware enforces a declared httpx.RouteSpec in exactly four steps (任务书 Z3):
//  1. Identify subject (personal bearer token or cookie session; service accounts disabled).
//  2. Password change gate (no forced MFA gate).
//  3. Resolve route required level from declared permissions.
//  4. Decide via perm.Decide (platform admin bypasses iam_memberships; members checked via single SQL).
func (s *Service) AuthorizeMiddleware(spec httpx.RouteSpec, next http.HandlerFunc) http.HandlerFunc {
	if spec.Scope == httpx.ScopePublic {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		// Step 1: Identify subject.
		var actor httpx.Actor
		authSubjectType := store.SubjectTypeUser
		if _, isBearer := token.IsIAMBearerToken(r.Header.Get("Authorization")); isBearer {
			bt, err := s.tokenService().AuthenticateBearerToken(r)
			if errors.Is(err, sql.ErrNoRows) {
				httpx.Fail(w, http.StatusUnauthorized, "访问令牌无效、已过期或已吊销")
				return
			}
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			if bt.OwnerType != iamperm.SubjectUser {
				httpx.Fail(w, http.StatusUnauthorized, "服务账号访问令牌已停用")
				return
			}
			actor = bt.Actor
			authSubjectType = store.SubjectTypePersonalToken
			actor.SubjectType = authSubjectType
		} else {
			var ok bool
			actor, ok = s.Actor(w, r)
			if !ok {
				return
			}
			actor.SubjectType = store.SubjectTypeUser
			// Step 2: Mandatory password-change gate (forced MFA gate removed per 任务书 2.2 / Z3).
			// Fail closed whenever password status cannot be read so a storage fault never bypasses forced password change.
			if !isSecurityGateExemptRoute(spec.Pattern) {
				if !s.EnforcePasswordGate(w, r, actor) {
					return
				}
			}
		}

		if spec.Scope == httpx.ScopeAuthenticated {
			if isPermVersionRefreshRoute(spec.Pattern) {
				s.writePermVersionHeader(w, r, actor)
			}
			ctx := withAuthorizedContext(r.Context(), authorizedContext{
				actor:           actor,
				subjectType:     iamperm.SubjectUser,
				authSubjectType: authSubjectType,
				scope:           httpx.ScopeAuthenticated,
				decision:        AuthzDecision{Allowed: true},
			})
			next(w, r.WithContext(ctx))
			return
		}

		// Step 3: Resolve route required level.
		candidates := make([]string, 0, 1+len(spec.AnyOf))
		if spec.Permission != "" {
			candidates = append(candidates, spec.Permission)
		}
		candidates = append(candidates, spec.AnyOf...)
		routeLevel, hasLevel := iamperm.RequiredLevel(candidates...)
		if !hasLevel {
			s.writePermVersionHeader(w, r, actor)
			httpx.Fail(w, http.StatusForbidden, "未识别的路由权限级别")
			return
		}

		if spec.Scope == httpx.ScopePlatform {
			// Step 4 (platform route): platform admin always allowed; non-admin only allowed if route
			// declares an environment-level AnyOf permission satisfied by their max env level.
			if iamperm.Decide(actor.IsAdmin, iamperm.LevelNone, false, routeLevel) {
				actor.Role = "admin"
				ctx := withAuthorizedContext(r.Context(), authorizedContext{
					actor:           actor,
					subjectType:     iamperm.SubjectUser,
					authSubjectType: authSubjectType,
					scope:           httpx.ScopePlatform,
					decision: AuthzDecision{
						Allowed:         true,
						HasEnvBinding:   true,
						IsEnvAdmin:      true,
						MemberLevel:     iamperm.LevelPlatform,
						MatchedRoleCode: iamperm.RolePlatformAdmin,
					},
				})
				next(w, r.WithContext(ctx))
				return
			}
			if routeLevel < iamperm.LevelPlatform {
				maxLv, hasAny, err := userMaxEnvLevel(r.Context(), s.DB, actor.ID)
				if err != nil {
					httpx.InternalError(w, err)
					return
				}
				if iamperm.Decide(false, maxLv, hasAny, routeLevel) {
					actor.Role = iamperm.LevelToLegacyRole(maxLv)
					ctx := withAuthorizedContext(r.Context(), authorizedContext{
						actor:           actor,
						subjectType:     iamperm.SubjectUser,
						authSubjectType: authSubjectType,
						scope:           httpx.ScopePlatform,
						decision: AuthzDecision{
							Allowed:         true,
							HasEnvBinding:   true,
							IsEnvAdmin:      maxLv == iamperm.LevelManage,
							MemberLevel:     maxLv,
							MatchedRoleCode: levelToBuiltinRoleCode(maxLv),
						},
					})
					next(w, r.WithContext(ctx))
					return
				}
			}
			status := spec.DenyStatus
			if status == 0 {
				status = http.StatusForbidden
			}
			s.writePermVersionHeader(w, r, actor)
			httpx.Fail(w, status, "需要平台管理员权限")
			return
		}

		// Resolve environment ID for environment-scoped routes.
		envID := ""
		if spec.EnvParam != "" {
			envID = r.PathValue(spec.EnvParam)
		}
		if envID == "" {
			envID = r.PathValue("project")
		}
		if envID == "" {
			envID = r.PathValue("env")
		}
		if envID == "" && spec.LegacyActiveEnv {
			if h := strings.TrimSpace(r.Header.Get(httpx.CanonicalEnvHeader)); h != "" {
				envID = h
			} else if h := strings.TrimSpace(r.Header.Get(httpx.LegacyEnvHeader)); h != "" {
				envID = h
			} else if s.ActiveEnvironment != nil {
				if resolved, aErr := s.ActiveEnvironment(r, actor.ID); aErr == nil && resolved != "" {
					envID = resolved
				}
			}
			if envID == "" && s.LegacyProject != nil {
				envID = s.LegacyProject()
			}
		}
		if envID == "" {
			s.writePermVersionHeader(w, r, actor)
			httpx.Fail(w, http.StatusNotFound, "环境不存在")
			return
		}

		// Step 4 (environment route): platform admin bypasses iam_memberships.
		// Routes declaring PlatformPermission validate environment existence inside the handler.
		if actor.IsAdmin {
			if spec.PlatformPermission == "" {
				var envExists bool
				if err := s.DB.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1 AND deleted_at IS NULL)`, envID).Scan(&envExists); err != nil {
					httpx.InternalError(w, err)
					return
				}
				if !envExists {
					s.writePermVersionHeader(w, r, actor)
					httpx.Fail(w, http.StatusNotFound, "环境不存在")
					return
				}
			}
			httpx.ObserveProject(r, envID)
			actor.Role = "admin"
			ctx := withAuthorizedContext(r.Context(), authorizedContext{
				actor:           actor,
				subjectType:     iamperm.SubjectUser,
				authSubjectType: authSubjectType,
				scope:           spec.Scope,
				envID:           envID,
				decision: AuthzDecision{
					Allowed:         true,
					HasEnvBinding:   true,
					IsEnvAdmin:      true,
					MemberLevel:     iamperm.LevelPlatform,
					MatchedRoleCode: iamperm.RolePlatformAdmin,
				},
			})
			next(w, r.WithContext(ctx))
			return
		}

		memberLv, hasMember, err := liveUserEnvLevel(r.Context(), s.DB, envID, actor.ID)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !hasMember {
			// Anti-enumeration contract: non-members receive 404 on environment routes.
			s.writePermVersionHeader(w, r, actor)
			httpx.Fail(w, http.StatusNotFound, "环境不存在")
			return
		}
		httpx.ObserveProject(r, envID)
		if !iamperm.Decide(false, memberLv, true, routeLevel) {
			status := spec.DenyStatus
			if status == 0 {
				status = http.StatusForbidden
			}
			s.writePermVersionHeader(w, r, actor)
			httpx.Fail(w, status, "当前成员级别无此操作权限")
			return
		}
		actor.Role = iamperm.LevelToLegacyRole(memberLv)
		ctx := withAuthorizedContext(r.Context(), authorizedContext{
			actor:           actor,
			subjectType:     iamperm.SubjectUser,
			authSubjectType: authSubjectType,
			scope:           spec.Scope,
			envID:           envID,
			decision: AuthzDecision{
				Allowed:         true,
				HasEnvBinding:   true,
				IsEnvAdmin:      memberLv == iamperm.LevelManage,
				MemberLevel:     memberLv,
				MatchedRoleCode: levelToBuiltinRoleCode(memberLv),
			},
		})
		next(w, r.WithContext(ctx))
	}
}
