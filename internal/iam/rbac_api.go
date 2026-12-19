package iam

import (
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/perm"
)

type RoleView struct {
	ID          string    `json:"id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	ScopeType   string    `json:"scopeType"`
	Builtin     bool      `json:"builtin"`
	Description string    `json:"description"`
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type GroupView struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	ExternalSource string    `json:"externalSource,omitempty"`
	ExternalID     string    `json:"externalId,omitempty"`
	MemberIDs      []string  `json:"memberIds"`
	CreatedAt      time.Time `json:"createdAt"`
}

type BindingView struct {
	ID          string    `json:"id"`
	SubjectType string    `json:"subjectType"`
	SubjectID   string    `json:"subjectId"`
	RoleID      string    `json:"roleId"`
	RoleCode    string    `json:"roleCode"`
	RoleName    string    `json:"roleName"`
	ScopeType   string    `json:"scopeType"`
	ScopeEnvID  string    `json:"scopeEnvId,omitempty"`
	ScopeID     string    `json:"scopeId,omitempty"`
	CreatedBy   string    `json:"createdBy,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

type PolicyView struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	ScopeEnvID      string            `json:"scopeEnvId"`
	SubjectType     string            `json:"subjectType"`
	SubjectID       string            `json:"subjectId,omitempty"`
	Conditions      map[string]string `json:"conditions"`
	DenyPermissions []string          `json:"denyPermissions"`
	Enabled         bool              `json:"enabled"`
	Description     string            `json:"description"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// RegisterRBAC mounts the simplified IAM self, built-in role catalog,
// navigation, and menu-management /api/v1 routes (Z7).
func (s *Service) RegisterRBAC(m *http.ServeMux) {
	// Self endpoints (authenticated)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/me", Scope: httpx.ScopeAuthenticated,
		Summary: "查询当前登录用户信息、权限与安全状态",
	}, s.handleMeProfile)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/me/navigation", Scope: httpx.ScopeAuthenticated,
		Summary: "查询当前用户可见导航菜单与有效权限",
	}, s.navService().HandleMeNavigation)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/me/permissions", Scope: httpx.ScopeAuthenticated,
		Tag: "iam", Summary: "查询当前主体在指定环境及平台作用域的有效权限项集合",
	}, s.handleMePermissions)

	// Permission catalog & built-in roles (read-only per Z7; custom roles/groups/bindings/policies removed)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/permissions", Permission: perm.PermSystemRoleRead, Scope: httpx.ScopePlatform,
		Summary: "查询平台全部内置权限项目录",
	}, s.handleListPermissions)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/roles", Permission: perm.PermSystemRoleRead, Scope: httpx.ScopePlatform,
		Summary: "查询平台内置角色列表",
	}, s.handleListRoles)

	// Menu presentation management (order / enabled / displayName ONLY, no visibility, ISS-18)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/menus", Permission: perm.PermSystemMenuWrite, AnyOf: []string{perm.PermSystemEnvironmentRead}, Scope: httpx.ScopePlatform,
		Summary: "查询平台菜单展示配置列表",
	}, s.navService().HandleListSystemMenus)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "PUT", Pattern: "/system/menus", Permission: perm.PermSystemMenuWrite, Scope: httpx.ScopePlatform,
		Summary: "批量更新平台菜单展示配置",
		Request: menu.IAMMenuSettingsUpdateRequest{},
	}, s.navService().HandleUpdateSystemMenus)
}

func (s *Service) handleMeProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	envID := strings.TrimSpace(r.URL.Query().Get("environment"))
	isPA, envLevel, platformPerms, envPerms, err := s.EffectiveLevelAndPermissions(r.Context(), actor.ID, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	st, err := s.passwordStatus(r.Context(), s.DB, actor.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":                actor,
		"isPlatformAdmin":     isPA,
		"level":               envLevel,
		"platformPermissions": platformPerms,
		"envPermissions":      envPerms,
		"security":            st,
	})
}

func (s *Service) handleMePermissions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	envID := strings.TrimSpace(r.URL.Query().Get("environment"))
	isPA, envLevel, platformPerms, envPerms, err := s.EffectiveLevelAndPermissions(r.Context(), actor.ID, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"environment":         envID,
		"isPlatformAdmin":     isPA,
		"level":               envLevel,
		"platformPermissions": platformPerms,
		"envPermissions":      envPerms,
	})
}

func (s *Service) handleListPermissions(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": perm.AllPermissions()})
}

func (s *Service) handleListRoles(w http.ResponseWriter, r *http.Request) {
	scopeFilter := strings.TrimSpace(r.URL.Query().Get("scopeType"))
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT r.id, r.code, r.name, r.scope_type, r.builtin, r.description, r.created_at, r.updated_at,
 COALESCE(array_agg(rp.permission ORDER BY rp.permission) FILTER (WHERE rp.permission IS NOT NULL), '{}')
FROM iam_roles r
LEFT JOIN iam_role_permissions rp ON rp.role_id=r.id
WHERE r.builtin=true AND ($1='' OR r.scope_type=$1)
GROUP BY r.id
ORDER BY r.scope_type DESC, r.code ASC`, scopeFilter)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []RoleView{}
	for rows.Next() {
		var v RoleView
		if err := rows.Scan(&v.ID, &v.Code, &v.Name, &v.ScopeType, &v.Builtin, &v.Description, &v.CreatedAt, &v.UpdatedAt, pq.Array(&v.Permissions)); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if v.Permissions == nil {
			v.Permissions = []string{}
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}
