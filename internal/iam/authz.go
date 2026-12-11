package iam

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/iam/token"

	// AuthzRequest describes a single authorization decision request (方案 7.3).
	iamperm "hiops/internal/iam/perm"
	"hiops/internal/store"
)

type AuthzRequest struct {
	SubjectType string // "user" or "service_account"
	SubjectID   string
	Permission  string
	AnyOf       []string
	ScopeType   string // "platform", "environment", "application", "resource"
	EnvID       string
	AppID       string
	ResourceID  string
	Conditions  map[string]string
}

// AuthzDecision is the outcome of an authorization evaluation.
type AuthzDecision struct {
	Allowed         bool
	HasEnvBinding   bool
	IsEnvAdmin      bool
	DeniedByPolicy  string
	MatchedRoleCode string
	Reason          string
}

type authzCtxKey struct{}

type authorizedContext struct {
	actor           httpx.Actor
	subjectType     string // IAM binding subject type: "user" or "service_account"
	authSubjectType string // Auth principal kind: "user", "personal_token", or "service_account"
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

// RequestSubjectType returns "service_account" when the authenticated request actor
// is a service account token, and "user" otherwise.
func RequestSubjectType(ctx context.Context) string {
	if ac, ok := authorizedFromContext(ctx); ok && ac.subjectType != "" {
		return ac.subjectType
	}
	return iamperm.SubjectUser
}

// AuthorizedEnvRole returns the compatibility environment role ("admin"/"operator"/"auditor"/"viewer")
// granted by AuthorizeMiddleware for envID, if present in ctx.
func AuthorizedEnvRole(ctx context.Context, envID string) (string, bool) {
	ac, ok := authorizedFromContext(ctx)
	if !ok || !ac.decision.Allowed {
		return "", false
	}
	if envID != "" && ac.envID != "" && ac.envID != envID {
		return "", false
	}
	return EffectiveRoleLabel(ac.decision.MatchedRoleCode, ac.decision.IsEnvAdmin), true
}

// EffectiveRoleLabel converts an IAM role code to the compatibility role string used by handlers.
func EffectiveRoleLabel(roleCode string, isEnvAdmin bool) string {
	if isEnvAdmin || roleCode == iamperm.RoleEnvAdmin {
		return "admin"
	}
	switch roleCode {
	case iamperm.RoleEnvOperator:
		return "operator"
	case iamperm.RoleEnvAuditor:
		return "auditor"
	case iamperm.RoleEnvViewer:
		return "viewer"
	default:
		if roleCode != "" {
			return "operator"
		}
		return "viewer"
	}
}

// AuthzQueryer abstracts *sql.DB / *sql.Tx for authorization evaluation and testing.
type AuthzQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type authzQueryer = AuthzQueryer

// EnforceSeparationOfDuties enforces 方案 7.3: approval.request:decide and release.change:accept
// cannot be executed by the applicant/requester themselves.
func EnforceSeparationOfDuties(permission, actorID, applicantID string) error {
	if permission != iamperm.PermApprovalRequestDecide && permission != iamperm.PermReleaseChangeAccept {
		return nil
	}
	if strings.TrimSpace(actorID) != "" && strings.EqualFold(strings.TrimSpace(actorID), strings.TrimSpace(applicantID)) {
		if permission == iamperm.PermReleaseChangeAccept {
			return &httpx.ReleaseError{Status: http.StatusForbidden, Message: "职责分离限制：变更验收人不能是变更申请人"}
		}
		return &httpx.ReleaseError{Status: http.StatusForbidden, Message: "职责分离限制：审批人不能审批自己提交的申请"}
	}
	return nil
}

// Evaluate computes an IAM authorization decision strictly against iam_roles,
// iam_bindings, iam_groups, and iam_policies.
func Evaluate(ctx context.Context, q AuthzQueryer, req AuthzRequest) (AuthzDecision, error) {
	if req.SubjectType == "" {
		req.SubjectType = iamperm.SubjectUser
	}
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

	groupIDs, err := subjectGroups(ctx, q, req.SubjectType, req.SubjectID)
	if err != nil {
		return AuthzDecision{}, err
	}

	if req.ScopeType == iamperm.ScopePlatform {
		return evaluatePlatform(ctx, q, req.SubjectType, req.SubjectID, groupIDs, needed)
	}
	return evaluateEnvironment(ctx, q, req, groupIDs, needed)
}

func subjectGroups(ctx context.Context, q authzQueryer, subjectType, subjectID string) ([]string, error) {
	if subjectType != iamperm.SubjectUser {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT group_id FROM iam_group_members WHERE user_id=$1`, subjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var groups []string
	for rows.Next() {
		var gid string
		if err := rows.Scan(&gid); err != nil {
			return nil, err
		}
		groups = append(groups, gid)
	}
	return groups, rows.Err()
}

func evaluatePlatform(ctx context.Context, q authzQueryer, subjectType, subjectID string, groupIDs, needed []string) (AuthzDecision, error) {
	_, roleCodes, perms, permRoles, err := loadBindingsAndPerms(ctx, q, subjectType, subjectID, groupIDs, iamperm.ScopePlatform, "", "", "")
	if err != nil {
		return AuthzDecision{}, err
	}
	for _, p := range needed {
		if perms[p] {
			matchedRole := highestRoleCode(permRoles[p])
			if matchedRole == "" {
				matchedRole = highestRoleCode(roleCodes)
			}
			return AuthzDecision{Allowed: true, MatchedRoleCode: matchedRole}, nil
		}
	}
	// If a platform-listing route also accepts an environment-scoped permission (e.g. GET /system/environments
	// for an env_admin viewing their managed environments), check whether subject holds it in any environment.
	envPerms := []string{}
	for _, p := range needed {
		if def, ok := iamperm.LookupPermission(p); ok && def.ScopeType == iamperm.ScopeEnvironment {
			envPerms = append(envPerms, p)
		}
	}
	if len(envPerms) > 0 {
		var hasAny bool
		if len(groupIDs) > 0 && subjectType == iamperm.SubjectUser {
			err := q.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_bindings b JOIN iam_role_permissions rp ON rp.role_id=b.role_id
 WHERE b.scope_type='environment' AND rp.permission=ANY($1)
   AND ((b.subject_type=$2 AND b.subject_id=$3) OR (b.subject_type='group' AND b.subject_id=ANY($4)))
)`, pq.Array(envPerms), subjectType, subjectID, pq.Array(groupIDs)).Scan(&hasAny)
			if err != nil {
				return AuthzDecision{}, err
			}
		} else {
			err := q.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_bindings b JOIN iam_role_permissions rp ON rp.role_id=b.role_id
 WHERE b.scope_type='environment' AND rp.permission=ANY($1)
   AND b.subject_type=$2 AND b.subject_id=$3
)`, pq.Array(envPerms), subjectType, subjectID).Scan(&hasAny)
			if err != nil {
				return AuthzDecision{}, err
			}
		}
		if hasAny {
			return AuthzDecision{Allowed: true, MatchedRoleCode: iamperm.RoleEnvAdmin}, nil
		}
	}
	return AuthzDecision{Allowed: false, Reason: "需要平台管理权限"}, nil
}

// HasPlatformPermission reports whether userID holds the given platform-level permission.
func (s *Service) HasPlatformPermission(ctx context.Context, userID, perm string) (bool, error) {
	dec, err := Evaluate(ctx, s.DB, AuthzRequest{
		SubjectType: iamperm.SubjectUser,
		SubjectID:   userID,
		Permission:  perm,
		ScopeType:   iamperm.ScopePlatform,
	})
	if err != nil {
		return false, err
	}
	return dec.Allowed, nil
}

func evaluateEnvironment(ctx context.Context, q authzQueryer, req AuthzRequest, groupIDs, needed []string) (AuthzDecision, error) {
	if req.EnvID == "" {
		return AuthzDecision{Allowed: false, Reason: "缺少目标环境标识"}, nil
	}

	// Check whether caller has any binding in this environment at all (for 404 vs 403 distinction).
	hasBinding, err := subjectHasAnyEnvBinding(ctx, q, req.SubjectType, req.SubjectID, groupIDs, req.EnvID)
	if err != nil {
		return AuthzDecision{}, err
	}

	roleIDs, roleCodes, perms, permRoles, err := loadBindingsAndPerms(ctx, q, req.SubjectType, req.SubjectID, groupIDs, req.ScopeType, req.EnvID, req.AppID, req.ResourceID)
	if err != nil {
		return AuthzDecision{}, err
	}

	if !hasBinding {
		return AuthzDecision{Allowed: false, HasEnvBinding: false, Reason: "环境不存在"}, nil
	}

	isEnvAdmin := roleCodes[iamperm.RoleEnvAdmin]
	matched := ""
	for _, p := range needed {
		if perms[p] {
			matched = p
			break
		}
	}
	if matched == "" {
		return AuthzDecision{
			Allowed:       false,
			HasEnvBinding: true,
			IsEnvAdmin:    isEnvAdmin,
			Reason:        "当前角色无此操作权限",
		}, nil
	}

	// Narrowing policies (deny wins over allow), except env_admin is exempt (方案 7.3).
	allowedPerm := matched
	if !isEnvAdmin {
		conds := map[string]string{}
		for k, v := range req.Conditions {
			conds[k] = v
		}
		if req.AppID != "" && conds["application"] == "" {
			conds["application"] = req.AppID
		}
		if req.ResourceID != "" && conds["resourceId"] == "" {
			conds["resourceId"] = req.ResourceID
		}
		if conds["environmentClass"] == "" {
			var envClass string
			if err := q.QueryRowContext(ctx, `SELECT coalesce(environment_class,'') FROM env_environments WHERE id=$1`, req.EnvID).Scan(&envClass); err != nil {
				if !errors.Is(err, sql.ErrNoRows) {
					log.Printf("iam authz: query environment_class failed env=%s subject=%s: %v", req.EnvID, req.SubjectID, err)
					return AuthzDecision{}, fmt.Errorf("读取环境类别失败: %w", err)
				}
			} else if envClass != "" {
				conds["environmentClass"] = envClass
			}
		}
		// Check if ALL granted candidate permissions in needed are denied by narrowing policies.
		deniedName := ""
		anyAllowedAfterPolicy := false
		for _, p := range needed {
			if !perms[p] {
				continue
			}
			polName, err := matchDenyPolicy(ctx, q, req.EnvID, req.SubjectType, req.SubjectID, groupIDs, roleIDs, roleCodes, p, conds)
			if err != nil {
				return AuthzDecision{}, err
			}
			if polName == "" {
				anyAllowedAfterPolicy = true
				allowedPerm = p
				break
			}
			if deniedName == "" {
				deniedName = polName
			}
		}
		if !anyAllowedAfterPolicy {
			return AuthzDecision{
				Allowed:        false,
				HasEnvBinding:  true,
				IsEnvAdmin:     false,
				DeniedByPolicy: deniedName,
				Reason:         fmt.Sprintf("收窄策略「%s」拒绝此操作", deniedName),
			}, nil
		}
	}

	matchedRole := highestRoleCode(permRoles[allowedPerm])
	if isEnvAdmin {
		matchedRole = iamperm.RoleEnvAdmin
	} else if matchedRole == "" {
		matchedRole = highestRoleCode(roleCodes)
	}
	return AuthzDecision{
		Allowed:         true,
		HasEnvBinding:   true,
		IsEnvAdmin:      isEnvAdmin,
		MatchedRoleCode: matchedRole,
	}, nil
}

func subjectHasAnyEnvBinding(ctx context.Context, q authzQueryer, subjectType, subjectID string, groupIDs []string, envID string) (bool, error) {
	var exists bool
	if len(groupIDs) > 0 && subjectType == iamperm.SubjectUser {
		err := q.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_bindings
 WHERE scope_env_id=$1 AND scope_type IN ('environment','application','resource')
   AND ((subject_type=$2 AND subject_id=$3) OR (subject_type='group' AND subject_id=ANY($4)))
)`, envID, subjectType, subjectID, pq.Array(groupIDs)).Scan(&exists)
		return exists, err
	}
	err := q.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT 1 FROM iam_bindings
 WHERE scope_env_id=$1 AND scope_type IN ('environment','application','resource')
   AND subject_type=$2 AND subject_id=$3
)`, envID, subjectType, subjectID).Scan(&exists)
	return exists, err
}

func loadBindingsAndPerms(
	ctx context.Context,
	q authzQueryer,
	subjectType, subjectID string,
	groupIDs []string,
	scopeType, envID, appID, resourceID string,
) (map[string]bool, map[string]bool, map[string]bool, map[string]map[string]bool, error) {
	roleIDs := map[string]bool{}
	roleCodes := map[string]bool{}
	perms := map[string]bool{}
	permRoles := map[string]map[string]bool{}

	var rows *sql.Rows
	var err error
	if scopeType == iamperm.ScopePlatform {
		if len(groupIDs) > 0 && subjectType == iamperm.SubjectUser {
			rows, err = q.QueryContext(ctx, `
SELECT r.id, r.code, rp.permission
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
LEFT JOIN iam_role_permissions rp ON rp.role_id=r.id
WHERE b.scope_type='platform'
  AND ((b.subject_type=$1 AND b.subject_id=$2) OR (b.subject_type='group' AND b.subject_id=ANY($3)))`,
				subjectType, subjectID, pq.Array(groupIDs))
		} else {
			rows, err = q.QueryContext(ctx, `
SELECT r.id, r.code, rp.permission
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
LEFT JOIN iam_role_permissions rp ON rp.role_id=r.id
WHERE b.scope_type='platform' AND b.subject_type=$1 AND b.subject_id=$2`,
				subjectType, subjectID)
		}
	} else {
		// Scope coverage rule (方案 7.3):
		// - environment binding covers everything in envID
		// - application binding covers matching appID (or empty appID on body-scoped entry routes)
		// - resource binding covers matching resourceID (or empty resourceID on resource list routes)
		scopeFilter := `(b.scope_type='environment'
 OR ($4='application' AND b.scope_type='application' AND ($5='' OR b.scope_id=$5))
 OR ($4='resource' AND b.scope_type='resource' AND ($6='' OR b.scope_id=$6)))`
		if len(groupIDs) > 0 && subjectType == iamperm.SubjectUser {
			rows, err = q.QueryContext(ctx, `
SELECT r.id, r.code, rp.permission
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
LEFT JOIN iam_role_permissions rp ON rp.role_id=r.id
WHERE b.scope_env_id=$1 AND `+scopeFilter+`
  AND ((b.subject_type=$2 AND b.subject_id=$3) OR (b.subject_type='group' AND b.subject_id=ANY($7)))`,
				envID, subjectType, subjectID, scopeType, appID, resourceID, pq.Array(groupIDs))
		} else {
			rows, err = q.QueryContext(ctx, `
SELECT r.id, r.code, rp.permission
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
LEFT JOIN iam_role_permissions rp ON rp.role_id=r.id
WHERE b.scope_env_id=$1 AND `+scopeFilter+`
  AND b.subject_type=$2 AND b.subject_id=$3`,
				envID, subjectType, subjectID, scopeType, appID, resourceID)
		}
	}
	if err != nil {
		return nil, nil, nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rid, rcode string
		var perm sql.NullString
		if err := rows.Scan(&rid, &rcode, &perm); err != nil {
			return nil, nil, nil, nil, err
		}
		roleIDs[rid] = true
		roleCodes[rcode] = true
		if perm.Valid && perm.String != "" {
			perms[perm.String] = true
			if permRoles[perm.String] == nil {
				permRoles[perm.String] = map[string]bool{}
			}
			permRoles[perm.String][rcode] = true
		}
	}
	return roleIDs, roleCodes, perms, permRoles, rows.Err()
}

func matchDenyPolicy(
	ctx context.Context,
	q authzQueryer,
	envID, subjectType, subjectID string,
	groupIDs []string,
	roleIDs, roleCodes map[string]bool,
	perm string,
	conds map[string]string,
) (string, error) {
	rows, err := q.QueryContext(ctx, `
SELECT name, subject_type, subject_id, conditions, deny_permissions
FROM iam_policies
WHERE scope_env_id=$1 AND enabled=true
ORDER BY created_at, id`, envID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var name, polSubjType, polSubjID string
		var condRaw, denyRaw []byte
		if err := rows.Scan(&name, &polSubjType, &polSubjID, &condRaw, &denyRaw); err != nil {
			return "", err
		}
		if !policyMatchesSubject(polSubjType, polSubjID, subjectType, subjectID, groupIDs, roleIDs, roleCodes) {
			continue
		}
		var denyPerms []string
		if err := json.Unmarshal(denyRaw, &denyPerms); err != nil || !slices.Contains(denyPerms, perm) {
			continue
		}
		var polConds map[string]string
		if len(condRaw) > 0 && string(condRaw) != "null" {
			_ = json.Unmarshal(condRaw, &polConds)
		}
		if policyMatchesConditions(polConds, conds) {
			return name, nil
		}
	}
	return "", rows.Err()
}

func policyMatchesSubject(polType, polID, subjType, subjID string, groupIDs []string, roleIDs, roleCodes map[string]bool) bool {
	switch polType {
	case "", "all":
		return true
	case iamperm.SubjectUser, iamperm.SubjectServiceAccount:
		return polType == subjType && polID == subjID
	case iamperm.SubjectGroup:
		return slices.Contains(groupIDs, polID)
	case "role":
		return roleIDs[polID] || roleCodes[polID]
	default:
		return false
	}
}

func policyMatchesConditions(polConds, actual map[string]string) bool {
	for k, want := range polConds {
		want = strings.TrimSpace(want)
		if want == "" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(actual[k]), want) {
			return false
		}
	}
	return true
}

func firstKey(m map[string]bool) string {
	for k := range m {
		return k
	}
	return ""
}

// EffectivePermissions returns platform permissions and (when envID != "") environment permissions
// for the given user, after evaluating group bindings and unconditional narrowing policies.
func (s *Service) EffectivePermissions(ctx context.Context, userID, envID string) (platformPerms []string, envPerms []string, err error) {
	groups, err := subjectGroups(ctx, s.DB, iamperm.SubjectUser, userID)
	if err != nil {
		return nil, nil, err
	}
	// Platform permissions
	_, _, pMap, _, err := loadBindingsAndPerms(ctx, s.DB, iamperm.SubjectUser, userID, groups, iamperm.ScopePlatform, "", "", "")
	if err != nil {
		return nil, nil, err
	}
	for p := range pMap {
		platformPerms = append(platformPerms, p)
	}
	slices.Sort(platformPerms)

	// Environment permissions (NOTE: platform_admin does NOT automatically receive env permissions!)
	if envID != "" {
		eIDs, eCodes, eMap, err := loadAllEnvScopePerms(ctx, s.DB, iamperm.SubjectUser, userID, groups, envID)
		if err != nil {
			return nil, nil, err
		}
		isEnvAdmin := eCodes[iamperm.RoleEnvAdmin]
		var envClass string
		if err := s.DB.QueryRowContext(ctx, `SELECT coalesce(environment_class,'') FROM env_environments WHERE id=$1`, envID).Scan(&envClass); err != nil && !errors.Is(err, sql.ErrNoRows) {
			log.Printf("iam effective_permissions: query environment_class failed env=%s user=%s: %v", envID, userID, err)
			return nil, nil, fmt.Errorf("读取环境类别失败: %w", err)
		}
		baseConds := map[string]string{"environmentClass": envClass}
		for p := range eMap {
			if !isEnvAdmin {
				denied, dErr := matchDenyPolicy(ctx, s.DB, envID, iamperm.SubjectUser, userID, groups, eIDs, eCodes, p, baseConds)
				if dErr != nil {
					return nil, nil, dErr
				}
				if denied != "" {
					continue
				}
			}
			envPerms = append(envPerms, p)
		}
		slices.Sort(envPerms)
	}
	return platformPerms, envPerms, nil
}

func isSecurityGateExemptRoute(pattern string) bool {
	switch pattern {
	case "/bootstrap", "/login", "/logout", "/session",
		"/account/password", "/account/revoke",
		"/me", "/me/password", "/me/navigation", "/me/permissions",
		"/me/mfa", "/me/mfa/setup", "/me/mfa/enable", "/me/mfa/disable",
		"/me/sessions", "/me/sessions/{session}",
		"/ui/header/user", "/ui/header/apps":
		return true
	}
	return false
}

// AuthorizeMiddleware enforces a declared httpx.RouteSpec uniformly before invoking the handler.
func (s *Service) AuthorizeMiddleware(spec httpx.RouteSpec, next http.HandlerFunc) http.HandlerFunc {
	if spec.Scope == httpx.ScopePublic {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		var actor httpx.Actor
		subjectType := iamperm.SubjectUser
		authSubjectType := store.SubjectTypeUser
		subjectID := ""
		var bt *token.BearerTokenIdentity
		if _, isBearer := token.IsIAMBearerToken(r.Header.Get("Authorization")); isBearer {
			var err error
			bt, err = s.tokenService().AuthenticateBearerToken(r)
			if errors.Is(err, sql.ErrNoRows) {
				httpx.Fail(w, http.StatusUnauthorized, "访问令牌无效、已过期或已吊销")
				return
			}
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			actor = bt.Actor
			subjectType = bt.OwnerType
			subjectID = bt.OwnerID
			if bt.OwnerType == iamperm.SubjectServiceAccount {
				authSubjectType = store.SubjectTypeServiceAccount
			} else {
				authSubjectType = store.SubjectTypePersonalToken
			}
			actor.SubjectType = authSubjectType
		} else {
			var ok bool
			actor, ok = s.Actor(w, r)
			if !ok {
				return
			}
			subjectID = actor.ID
			actor.SubjectType = store.SubjectTypeUser
			if !isSecurityGateExemptRoute(spec.Pattern) {
				if st, err := s.passwordStatus(r.Context(), actor.ID); err == nil {
					if st.MustChangePassword || st.PasswordExpired {
						httpx.Fail(w, http.StatusForbidden, "密码须修改后方可继续操作，请先完成改密")
						return
					}
					if st.MFAEnrollmentRequired {
						httpx.Fail(w, http.StatusForbidden, "平台策略要求平台管理员必须开启双因素认证，请先完成 TOTP 绑定")
						return
					}
				}
			}
		}

		// Helper to filter required permissions against optional token permission narrowing.
		filterTokenPerms := func(candidates ...string) ([]string, bool) {
			clean := make([]string, 0, len(candidates))
			for _, p := range candidates {
				if p != "" && !slices.Contains(clean, p) {
					clean = append(clean, p)
				}
			}
			if bt == nil || len(bt.ScopePerms) == 0 {
				return clean, true
			}
			matched := make([]string, 0, len(clean))
			for _, p := range clean {
				if slices.Contains(bt.ScopePerms, p) {
					matched = append(matched, p)
				}
			}
			return matched, len(matched) > 0
		}

		if spec.Scope == httpx.ScopeAuthenticated {
			ctx := withAuthorizedContext(r.Context(), authorizedContext{
				actor:           actor,
				subjectType:     subjectType,
				authSubjectType: authSubjectType,
				scope:           httpx.ScopeAuthenticated,
				decision:        AuthzDecision{Allowed: true},
			})
			next(w, r.WithContext(ctx))
			return
		}

		// Check optional platform permission first when declared on an env-management route.
		if spec.PlatformPermission != "" && (bt == nil || len(bt.ScopeEnvs) == 0) {
			if pPerms, ok := filterTokenPerms(spec.PlatformPermission); ok && len(pPerms) > 0 {
				pDec, err := Evaluate(r.Context(), s.DB, AuthzRequest{
					SubjectType: subjectType,
					SubjectID:   subjectID,
					Permission:  pPerms[0],
					ScopeType:   iamperm.ScopePlatform,
				})
				if err != nil {
					httpx.InternalError(w, err)
					return
				}
				if pDec.Allowed {
					if spec.EnvParam != "" {
						if envID := r.PathValue(spec.EnvParam); envID != "" {
							httpx.ObserveProject(r, envID)
						}
					}
					actor.Role = "admin"
					ctx := withAuthorizedContext(r.Context(), authorizedContext{
						actor:           actor,
						subjectType:     subjectType,
						authSubjectType: authSubjectType,
						scope:           httpx.ScopePlatform,
						envID:           r.PathValue(spec.EnvParam),
						decision:        pDec,
					})
					next(w, r.WithContext(ctx))
					return
				}
			}
		}

		if spec.Scope == httpx.ScopePlatform {
			if bt != nil && len(bt.ScopeEnvs) > 0 {
				httpx.Fail(w, http.StatusForbidden, "访问令牌已收窄至指定环境，无平台级接口权限")
				return
			}
			allowedPerms, ok := filterTokenPerms(append([]string{spec.Permission}, spec.AnyOf...)...)
			if !ok {
				httpx.Fail(w, http.StatusForbidden, "访问令牌未包含此操作所需权限")
				return
			}
			dec, err := Evaluate(r.Context(), s.DB, AuthzRequest{
				SubjectType: subjectType,
				SubjectID:   subjectID,
				AnyOf:       allowedPerms,
				ScopeType:   iamperm.ScopePlatform,
			})
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			if !dec.Allowed {
				status := spec.DenyStatus
				if status == 0 {
					status = http.StatusForbidden
				}
				httpx.Fail(w, status, dec.Reason)
				return
			}
			ctx := withAuthorizedContext(r.Context(), authorizedContext{
				actor:           actor,
				subjectType:     subjectType,
				authSubjectType: authSubjectType,
				scope:           httpx.ScopePlatform,
				decision:        dec,
			})
			next(w, r.WithContext(ctx))
			return
		}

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
				if resolved, aErr := s.ActiveEnvironment(r, subjectID); aErr == nil && resolved != "" {
					envID = resolved
				}
			}
			if envID == "" && s.LegacyProject != nil {
				envID = s.LegacyProject()
			}
		}
		if envID == "" {
			httpx.Fail(w, http.StatusNotFound, "环境不存在")
			return
		}

		if bt != nil && len(bt.ScopeEnvs) > 0 && !slices.Contains(bt.ScopeEnvs, envID) {
			httpx.Fail(w, http.StatusForbidden, "访问令牌未授权访问该环境")
			return
		}
		allowedPerms, ok := filterTokenPerms(append([]string{spec.Permission}, spec.AnyOf...)...)
		if !ok {
			httpx.Fail(w, http.StatusForbidden, "访问令牌未包含此操作所需权限")
			return
		}

		req := AuthzRequest{
			SubjectType: subjectType,
			SubjectID:   subjectID,
			AnyOf:       allowedPerms,
			ScopeType:   string(spec.Scope),
			EnvID:       envID,
		}
		if spec.Scope == httpx.ScopeApplication && spec.ScopeParam != "" {
			req.AppID = r.PathValue(spec.ScopeParam)
		}
		if spec.Scope == httpx.ScopeResource && spec.ScopeParam != "" {
			req.ResourceID = r.PathValue(spec.ScopeParam)
		}
		dec, err := Evaluate(r.Context(), s.DB, req)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !dec.HasEnvBinding {
			// Match existing anti-enumeration contract: non-members see 404 on env routes.
			httpx.Fail(w, http.StatusNotFound, "环境不存在")
			return
		}
		httpx.ObserveProject(r, envID)
		if !dec.Allowed {
			status := spec.DenyStatus
			if status == 0 {
				status = http.StatusForbidden
			}
			httpx.Fail(w, status, dec.Reason)
			return
		}
		actor.Role = EffectiveRoleLabel(dec.MatchedRoleCode, dec.IsEnvAdmin)
		ctx := withAuthorizedContext(r.Context(), authorizedContext{
			actor:           actor,
			subjectType:     subjectType,
			authSubjectType: authSubjectType,
			scope:           spec.Scope,
			envID:           envID,
			decision:        dec,
		})
		next(w, r.WithContext(ctx))
	}
}

func loadAllEnvScopePerms(
	ctx context.Context,
	q authzQueryer,
	subjectType, subjectID string,
	groupIDs []string,
	envID string,
) (map[string]bool, map[string]bool, map[string]bool, error) {
	roleIDs := map[string]bool{}
	roleCodes := map[string]bool{}
	perms := map[string]bool{}
	var rows *sql.Rows
	var err error
	if len(groupIDs) > 0 && subjectType == iamperm.SubjectUser {
		rows, err = q.QueryContext(ctx, `
SELECT r.id, r.code, rp.permission
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
LEFT JOIN iam_role_permissions rp ON rp.role_id=r.id
WHERE b.scope_env_id=$1 AND b.scope_type IN ('environment','application','resource')
  AND ((b.subject_type=$2 AND b.subject_id=$3) OR (b.subject_type='group' AND b.subject_id=ANY($4)))`,
			envID, subjectType, subjectID, pq.Array(groupIDs))
	} else {
		rows, err = q.QueryContext(ctx, `
SELECT r.id, r.code, rp.permission
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
LEFT JOIN iam_role_permissions rp ON rp.role_id=r.id
WHERE b.scope_env_id=$1 AND b.scope_type IN ('environment','application','resource')
  AND b.subject_type=$2 AND b.subject_id=$3`,
			envID, subjectType, subjectID)
	}
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rid, rcode string
		var perm sql.NullString
		if err := rows.Scan(&rid, &rcode, &perm); err != nil {
			return nil, nil, nil, err
		}
		roleIDs[rid] = true
		roleCodes[rcode] = true
		if perm.Valid && perm.String != "" {
			perms[perm.String] = true
		}
	}
	return roleIDs, roleCodes, perms, rows.Err()
}

func highestRoleCode(m map[string]bool) string {
	for _, code := range []string{iamperm.RolePlatformAdmin, iamperm.RolePlatformAuditor, iamperm.RoleEnvAdmin, iamperm.RoleEnvOperator, iamperm.RoleEnvAuditor, iamperm.RoleEnvViewer} {
		if m[code] {
			return code
		}
	}
	return firstKey(m)
}

func loadEnvScopeRoles(ctx context.Context, q authzQueryer, subjectType, subjectID string, groupIDs []string, envID string) (map[string]bool, error) {
	roleCodes := map[string]bool{}
	var rows *sql.Rows
	var err error
	if len(groupIDs) > 0 && subjectType == iamperm.SubjectUser {
		rows, err = q.QueryContext(ctx, `
SELECT r.code
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
WHERE b.scope_env_id=$1 AND b.scope_type='environment'
  AND ((b.subject_type=$2 AND b.subject_id=$3) OR (b.subject_type='group' AND b.subject_id=ANY($4)))`,
			envID, subjectType, subjectID, pq.Array(groupIDs))
	} else {
		rows, err = q.QueryContext(ctx, `
SELECT r.code
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
WHERE b.scope_env_id=$1 AND b.scope_type='environment'
  AND b.subject_type=$2 AND b.subject_id=$3`,
			envID, subjectType, subjectID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, err
		}
		roleCodes[code] = true
	}
	return roleCodes, rows.Err()
}

// HasResourceScopePermission reports whether userID has perm via any resource or environment
// binding in envID (used by legacy CMDB write gate before per-resource check).
func (s *Service) HasResourceScopePermission(ctx context.Context, userID, envID, perm string) (bool, error) {
	if envID == "" {
		envID = s.LegacyProject()
	}
	dec, err := Evaluate(ctx, s.DB, AuthzRequest{
		SubjectType: iamperm.SubjectUser,
		SubjectID:   userID,
		Permission:  perm,
		ScopeType:   iamperm.ScopeResource,
		EnvID:       envID,
	})
	if err != nil {
		return false, err
	}
	return dec.Allowed, nil
}

// AuthorizeResourceScope checks whether the authenticated request actor is permitted to perform
// perm (e.g. cmdb.asset:write) on a specific resource (model, topology node, or resource group)
// in envID via IAM environment/resource bindings and narrowing policies (ISS-17).
func (s *Service) AuthorizeResourceScope(ctx context.Context, r *http.Request, envID, resourceID, perm string) (bool, error) {
	actor, err := s.SessionActor(r)
	if err != nil {
		return false, nil
	}
	if envID == "" {
		envID = s.LegacyProject()
	}
	dec, err := Evaluate(ctx, s.DB, AuthzRequest{
		SubjectType: iamperm.SubjectUser,
		SubjectID:   actor.ID,
		Permission:  perm,
		ScopeType:   iamperm.ScopeResource,
		EnvID:       envID,
		ResourceID:  resourceID,
	})
	if err != nil {
		return false, err
	}
	return dec.Allowed, nil
}

// MigrateCMDBRolesToResourceBindingsTx converts legacy CMDB instance permission roles
// (cmdb_instances WHERE kind='cmdb_role') into IAM resource-scope bindings (ISS-17, 方案 7.8).
func MigrateCMDBRolesToResourceBindingsTx(ctx context.Context, tx *sql.Tx, envID, actor string) (int, error) {
	var hasCMDB, hasIAM bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances') IS NOT NULL, to_regclass('iam_bindings') IS NOT NULL`).Scan(&hasCMDB, &hasIAM); err != nil || !hasCMDB || !hasIAM {
		return 0, err
	}
	// Ensure a custom/built-in role exists for resource-level asset write & read.
	var opRoleID, viewRoleID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM iam_roles WHERE code=$1`, iamperm.RoleEnvOperator).Scan(&opRoleID); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT id FROM iam_roles WHERE code=$1`, iamperm.RoleEnvViewer).Scan(&viewRoleID); err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind='cmdb_role'`)
	if err != nil {
		return 0, err
	}
	var payloads [][]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return 0, err
		}
		payloads = append(payloads, raw)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	created := 0
	for _, raw := range payloads {
		var doc struct {
			Enabled     string   `json:"enabled"`
			Accounts    []string `json:"w3AccountList"`
			ModelConfig []struct {
				ModelPermList []struct {
					UniqueID   string   `json:"uniqueId"`
					Operations []string `json:"operations"`
				} `json:"modelPermList"`
			} `json:"modelConfig"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || doc.Enabled == "0" {
			continue
		}
		for _, acct := range doc.Accounts {
			acct = strings.TrimSpace(acct)
			if acct == "" {
				continue
			}
			// Resolve username or user id to users.id if present, otherwise bind by account string.
			var userID string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM iam_users WHERE id=$1 OR lower(username)=lower($1) LIMIT 1`, acct).Scan(&userID); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					userID = acct
				} else {
					return created, err
				}
			}
			for _, g := range doc.ModelConfig {
				for _, m := range g.ModelPermList {
					resID := strings.TrimSpace(m.UniqueID)
					if resID == "" {
						continue
					}
					roleID := viewRoleID
					for _, op := range m.Operations {
						if op == "save" || op == "update" || op == "delete" {
							roleID = opRoleID
							break
						}
					}
					res, err := tx.ExecContext(ctx, `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
VALUES($1,'user',$2,$3,'resource',$4,$5,$6)
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING`,
						"bind-res-"+store.UID(), userID, roleID, envID, resID, actor)
					if err != nil {
						return created, err
					}
					if n, _ := res.RowsAffected(); n > 0 {
						created++
					}
				}
			}
		}
	}
	return created, nil
}
