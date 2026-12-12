package iam

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

var roleCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,63}$`)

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

// RegisterRBAC mounts the unified IAM RBAC, group, binding, narrowing policy,
// navigation, and menu-management /api/v1 routes with declared RouteSpecs (方案 7.3/7.5/7.9).
func (s *Service) RegisterRBAC(m *http.ServeMux) {
	// Self endpoints (authenticated)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/me", Scope: httpx.ScopeAuthenticated,
	}, s.handleMeProfile)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/me/navigation", Scope: httpx.ScopeAuthenticated,
	}, s.navService().HandleMeNavigation)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/me/permissions", Scope: httpx.ScopeAuthenticated,
		Tag: "iam", Summary: "查询当前主体在指定环境及平台作用域的有效权限项集合",
	}, s.handleMePermissions)

	// Permission catalog & roles (platform scope)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/permissions", Permission: perm.PermSystemRoleRead, Scope: httpx.ScopePlatform,
	}, s.handleListPermissions)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/roles", Permission: perm.PermSystemRoleRead, Scope: httpx.ScopePlatform,
	}, s.handleListRoles)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "POST", Pattern: "/system/roles", Permission: perm.PermSystemRoleWrite, Scope: httpx.ScopePlatform,
	}, s.handleCreateRole)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "PUT", Pattern: "/system/roles/{role}", Permission: perm.PermSystemRoleWrite, Scope: httpx.ScopePlatform,
	}, s.handleUpdateRole)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "DELETE", Pattern: "/system/roles/{role}", Permission: perm.PermSystemRoleWrite, Scope: httpx.ScopePlatform,
	}, s.handleDeleteRole)

	// Groups (platform scope)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/groups", Permission: perm.PermSystemUserRead, Scope: httpx.ScopePlatform,
	}, s.handleListGroups)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "POST", Pattern: "/system/groups", Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform,
	}, s.handleCreateGroup)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "PUT", Pattern: "/system/groups/{group}", Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform,
	}, s.handleUpdateGroup)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "DELETE", Pattern: "/system/groups/{group}", Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform,
	}, s.handleDeleteGroup)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "PUT", Pattern: "/system/groups/{group}/members", Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform,
	}, s.handleSetGroupMembers)

	// Platform-level bindings
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/bindings", Permission: perm.PermSystemRoleRead, Scope: httpx.ScopePlatform,
	}, s.handleListSystemBindings)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "POST", Pattern: "/system/bindings", Permission: perm.PermSystemRoleWrite, Scope: httpx.ScopePlatform,
	}, s.handleCreateSystemBinding)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "DELETE", Pattern: "/system/bindings/{binding}", Permission: perm.PermSystemRoleWrite, Scope: httpx.ScopePlatform,
	}, s.handleDeleteSystemBinding)

	// Environment-level bindings (environment / application / resource scopes)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{project}/bindings", Permission: perm.PermEnvMemberRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
	}, s.handleListEnvBindings)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{project}/bindings", Permission: perm.PermEnvMemberWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
	}, s.handleCreateEnvBinding)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "DELETE", Pattern: "/environments/{project}/bindings/{binding}", Permission: perm.PermEnvMemberWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
	}, s.handleDeleteEnvBinding)

	// Narrowing policies (environment scope)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/environments/{project}/policies", Permission: perm.PermEnvSettingsRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
	}, s.handleListPolicies)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "POST", Pattern: "/environments/{project}/policies", Permission: perm.PermEnvPolicyWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
	}, s.handleCreatePolicy)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "PUT", Pattern: "/environments/{project}/policies/{policy}", Permission: perm.PermEnvPolicyWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
	}, s.handleUpdatePolicy)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "DELETE", Pattern: "/environments/{project}/policies/{policy}", Permission: perm.PermEnvPolicyWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project",
	}, s.handleDeletePolicy)

	// Menu presentation management (order / enabled / displayName ONLY, no visibility, ISS-18)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/menus", Permission: perm.PermSystemMenuWrite, AnyOf: []string{perm.PermSystemEnvironmentRead}, Scope: httpx.ScopePlatform,
	}, s.navService().HandleListSystemMenus)
	s.registerDeclared(m, httpx.RouteSpec{
		Method: "PUT", Pattern: "/system/menus", Permission: perm.PermSystemMenuWrite, Scope: httpx.ScopePlatform,
	}, s.navService().HandleUpdateSystemMenus)
}

func (s *Service) handleMeProfile(w http.ResponseWriter, r *http.Request) {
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
	st, _ := s.passwordStatus(r.Context(), actor.ID)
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
WHERE ($1='' OR r.scope_type=$1)
GROUP BY r.id
ORDER BY r.builtin DESC, r.scope_type DESC, r.code ASC`, scopeFilter)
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

func validateRolePermissions(scopeType string, perms []string) ([]string, string) {
	if scopeType != perm.ScopePlatform && scopeType != perm.ScopeEnvironment {
		return nil, "角色作用域必须是 platform 或 environment"
	}
	seen := map[string]bool{}
	clean := make([]string, 0, len(perms))
	for _, p := range perms {
		p = strings.TrimSpace(p)
		def, ok := perm.LookupPermission(p)
		if !ok {
			return nil, "包含未在代码目录中定义的权限项：" + p
		}
		if def.ScopeType != scopeType {
			return nil, "权限项作用域与角色作用域不匹配：" + p
		}
		if !seen[p] {
			seen[p] = true
			clean = append(clean, p)
		}
	}
	slices.Sort(clean)
	return clean, ""
}

func (s *Service) handleCreateRole(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	var in struct {
		Code        string   `json:"code"`
		Name        string   `json:"name"`
		ScopeType   string   `json:"scopeType"`
		Description string   `json:"description"`
		CloneFrom   string   `json:"cloneFrom"`
		Permissions []string `json:"permissions"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.Code = strings.ToLower(strings.TrimSpace(in.Code))
	in.Name = strings.TrimSpace(in.Name)
	if !roleCodePattern.MatchString(in.Code) || !validLabel(in.Name) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "角色编码或名称格式无效")
		return
	}
	if _, isBuiltin := perm.BuiltinRoleByCode(in.Code); isBuiltin {
		httpx.Fail(w, http.StatusConflict, "角色编码与内置角色冲突")
		return
	}

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	perms := in.Permissions
	if clone := strings.TrimSpace(in.CloneFrom); clone != "" {
		var srcID, srcScope string
		err := tx.QueryRowContext(r.Context(), `SELECT id,scope_type FROM iam_roles WHERE id=$1 OR code=$1`, clone).Scan(&srcID, &srcScope)
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "复制源角色不存在")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if in.ScopeType == "" {
			in.ScopeType = srcScope
		}
		if len(perms) == 0 {
			pRows, err := tx.QueryContext(r.Context(), `SELECT permission FROM iam_role_permissions WHERE role_id=$1`, srcID)
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			for pRows.Next() {
				var p string
				if err := pRows.Scan(&p); err != nil {
					pRows.Close()
					httpx.InternalError(w, err)
					return
				}
				perms = append(perms, p)
			}
			if err := pRows.Err(); err != nil {
				pRows.Close()
				httpx.InternalError(w, err)
				return
			}
			pRows.Close()
		}
	}
	cleanPerms, msg := validateRolePermissions(in.ScopeType, perms)
	if msg != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, msg)
		return
	}
	id := "role-" + store.UID()
	var createdAt time.Time
	err = tx.QueryRowContext(r.Context(), `
INSERT INTO iam_roles(id,code,name,scope_type,builtin,description,created_by,updated_by)
VALUES($1,$2,$3,$4,false,$5,$6,$6) RETURNING created_at`,
		id, in.Code, in.Name, in.ScopeType, strings.TrimSpace(in.Description), actor.ID).Scan(&createdAt)
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	for _, p := range cleanPerms {
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO iam_role_permissions(role_id,permission) VALUES($1,$2)`, id, p); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err := auditpkg.Record(r.Context(), tx, s.LegacyProject(), actor.ID, "system.role.create", in.Code); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, RoleView{
		ID: id, Code: in.Code, Name: in.Name, ScopeType: in.ScopeType,
		Builtin: false, Description: strings.TrimSpace(in.Description),
		Permissions: cleanPerms, CreatedAt: createdAt, UpdatedAt: createdAt,
	})
}

func (s *Service) handleUpdateRole(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	roleRef := strings.TrimSpace(r.PathValue("role"))
	var in struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Permissions []string `json:"permissions"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var id, code, scopeType string
	var builtin bool
	var createdAt time.Time
	err = tx.QueryRowContext(r.Context(), `SELECT id,code,scope_type,builtin,created_at FROM iam_roles WHERE id=$1 OR code=$1 FOR UPDATE`, roleRef).
		Scan(&id, &code, &scopeType, &builtin, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "角色不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if builtin {
		httpx.Fail(w, http.StatusForbidden, "内置角色不可修改，可复制为自定义角色后再调整")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validLabel(in.Name) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "角色名称无效")
		return
	}
	cleanPerms, msg := validateRolePermissions(scopeType, in.Permissions)
	if msg != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, msg)
		return
	}
	var updatedAt time.Time
	if err := tx.QueryRowContext(r.Context(), `
UPDATE iam_roles SET name=$2,description=$3,updated_by=$4,updated_at=now()
WHERE id=$1 RETURNING updated_at`, id, in.Name, strings.TrimSpace(in.Description), actor.ID).Scan(&updatedAt); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM iam_role_permissions WHERE role_id=$1`, id); err != nil {
		httpx.InternalError(w, err)
		return
	}
	for _, p := range cleanPerms {
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO iam_role_permissions(role_id,permission) VALUES($1,$2)`, id, p); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err := auditpkg.Record(r.Context(), tx, s.LegacyProject(), actor.ID, "system.role.update", code); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, RoleView{
		ID: id, Code: code, Name: in.Name, ScopeType: scopeType,
		Builtin: false, Description: strings.TrimSpace(in.Description),
		Permissions: cleanPerms, CreatedAt: createdAt, UpdatedAt: updatedAt,
	})
}

func (s *Service) handleDeleteRole(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	roleRef := strings.TrimSpace(r.PathValue("role"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var id, code string
	var builtin bool
	err = tx.QueryRowContext(r.Context(), `SELECT id,code,builtin FROM iam_roles WHERE id=$1 OR code=$1 FOR UPDATE`, roleRef).Scan(&id, &code, &builtin)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "角色不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if builtin {
		httpx.Fail(w, http.StatusForbidden, "内置角色不可删除")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM iam_roles WHERE id=$1`, id); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := auditpkg.Record(r.Context(), tx, s.LegacyProject(), actor.ID, "system.role.delete", code); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Service) handleListGroups(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT g.id, g.name, g.description, g.external_source, g.external_id, g.created_at,
 COALESCE(array_agg(m.user_id ORDER BY m.user_id) FILTER (WHERE m.user_id IS NOT NULL), '{}')
FROM iam_groups g
LEFT JOIN iam_group_members m ON m.group_id=g.id
GROUP BY g.id
ORDER BY g.name`)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []GroupView{}
	for rows.Next() {
		var v GroupView
		if err := rows.Scan(&v.ID, &v.Name, &v.Description, &v.ExternalSource, &v.ExternalID, &v.CreatedAt, pq.Array(&v.MemberIDs)); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if v.MemberIDs == nil {
			v.MemberIDs = []string{}
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Service) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	var in struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		MemberIDs   []string `json:"memberIds"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validLabel(in.Name) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "用户组名称无效")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	id := "grp-" + store.UID()
	var createdAt time.Time
	err = tx.QueryRowContext(r.Context(), `
INSERT INTO iam_groups(id,name,description,created_by,updated_by)
VALUES($1,$2,$3,$4,$4) RETURNING created_at`, id, in.Name, strings.TrimSpace(in.Description), actor.ID).Scan(&createdAt)
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	members := []string{}
	for _, m := range in.MemberIDs {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO iam_group_members(group_id,user_id,created_by) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, id, m, actor.ID); err != nil {
			httpx.InventoryError(w, err)
			return
		}
		members = append(members, m)
	}
	if err := auditpkg.Record(r.Context(), tx, s.LegacyProject(), actor.ID, "system.group.create", in.Name); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, GroupView{
		ID: id, Name: in.Name, Description: strings.TrimSpace(in.Description),
		MemberIDs: members, CreatedAt: createdAt,
	})
}

func (s *Service) handleUpdateGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	groupID := strings.TrimSpace(r.PathValue("group"))
	var in struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validLabel(in.Name) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "用户组名称无效")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var createdAt time.Time
	err = tx.QueryRowContext(r.Context(), `UPDATE iam_groups SET name=$2,description=$3,updated_by=$4,updated_at=now() WHERE id=$1 RETURNING created_at`,
		groupID, in.Name, strings.TrimSpace(in.Description), actor.ID).Scan(&createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "用户组不存在")
		return
	}
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	if err := auditpkg.Record(r.Context(), tx, s.LegacyProject(), actor.ID, "system.group.update", in.Name); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, GroupView{ID: groupID, Name: in.Name, Description: strings.TrimSpace(in.Description), MemberIDs: []string{}, CreatedAt: createdAt})
}

func (s *Service) handleDeleteGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	groupID := strings.TrimSpace(r.PathValue("group"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `DELETE FROM iam_groups WHERE id=$1`, groupID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "用户组不存在")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM iam_bindings WHERE subject_type='group' AND subject_id=$1`, groupID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := auditpkg.Record(r.Context(), tx, s.LegacyProject(), actor.ID, "system.group.delete", groupID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Service) handleSetGroupMembers(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	groupID := strings.TrimSpace(r.PathValue("group"))
	var in struct {
		MemberIDs []string `json:"memberIds"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var exists bool
	if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM iam_groups WHERE id=$1)`, groupID).Scan(&exists); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !exists {
		httpx.Fail(w, http.StatusNotFound, "用户组不存在")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM iam_group_members WHERE group_id=$1`, groupID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	clean := []string{}
	for _, m := range in.MemberIDs {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO iam_group_members(group_id,user_id,created_by) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, groupID, m, actor.ID); err != nil {
			httpx.InventoryError(w, err)
			return
		}
		if err := RevokeOtherSessionsTx(r.Context(), tx, m, ""); err != nil {
			httpx.InternalError(w, err)
			return
		}
		clean = append(clean, m)
	}
	if err := auditpkg.Record(r.Context(), tx, s.LegacyProject(), actor.ID, "system.group.members", groupID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"groupId": groupID, "memberIds": clean})
}

func (s *Service) handleListSystemBindings(w http.ResponseWriter, r *http.Request) {
	s.listBindingsFiltered(w, r, strings.TrimSpace(r.URL.Query().Get("scopeEnvId")), strings.TrimSpace(r.URL.Query().Get("scopeType")))
}

func (s *Service) handleListEnvBindings(w http.ResponseWriter, r *http.Request) {
	s.listBindingsFiltered(w, r, r.PathValue("project"), strings.TrimSpace(r.URL.Query().Get("scopeType")))
}

func (s *Service) listBindingsFiltered(w http.ResponseWriter, r *http.Request, envFilter, scopeFilter string) {
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT b.id, b.subject_type, b.subject_id, b.role_id, r.code, r.name,
 b.scope_type, b.scope_env_id, b.scope_id, b.created_by, b.created_at
FROM iam_bindings b
JOIN iam_roles r ON r.id=b.role_id
WHERE ($1='' OR b.scope_env_id=$1) AND ($2='' OR b.scope_type=$2)
ORDER BY b.created_at DESC, b.id`, envFilter, scopeFilter)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []BindingView{}
	for rows.Next() {
		var v BindingView
		if err := rows.Scan(&v.ID, &v.SubjectType, &v.SubjectID, &v.RoleID, &v.RoleCode, &v.RoleName,
			&v.ScopeType, &v.ScopeEnvID, &v.ScopeID, &v.CreatedBy, &v.CreatedAt); err != nil {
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

func (s *Service) handleCreateSystemBinding(w http.ResponseWriter, r *http.Request) {
	s.createBindingScoped(w, r, "")
}

func (s *Service) handleCreateEnvBinding(w http.ResponseWriter, r *http.Request) {
	s.createBindingScoped(w, r, r.PathValue("project"))
}

func (s *Service) createBindingScoped(w http.ResponseWriter, r *http.Request, forcedEnvID string) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	var in struct {
		SubjectType string `json:"subjectType"`
		SubjectID   string `json:"subjectId"`
		Role        string `json:"role"` // role ID or role code
		ScopeType   string `json:"scopeType"`
		ScopeEnvID  string `json:"scopeEnvId"`
		ScopeID     string `json:"scopeId"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.SubjectType == "" {
		in.SubjectType = perm.SubjectUser
	}
	if in.SubjectType != perm.SubjectUser && in.SubjectType != perm.SubjectGroup && in.SubjectType != perm.SubjectServiceAccount {
		httpx.Fail(w, http.StatusUnprocessableEntity, "主体类型无效")
		return
	}
	in.SubjectID = strings.TrimSpace(in.SubjectID)
	in.Role = strings.TrimSpace(in.Role)
	in.ScopeID = strings.TrimSpace(in.ScopeID)
	if forcedEnvID != "" {
		in.ScopeEnvID = forcedEnvID
		if in.ScopeType == "" {
			in.ScopeType = perm.ScopeEnvironment
		}
		if in.ScopeType == perm.ScopePlatform {
			httpx.Fail(w, http.StatusForbidden, "环境内接口不能创建平台级绑定")
			return
		}
	}
	in.ScopeEnvID = strings.TrimSpace(in.ScopeEnvID)
	if in.SubjectID == "" || in.Role == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "主体与角色不能为空")
		return
	}
	switch in.ScopeType {
	case perm.ScopePlatform:
		in.ScopeEnvID = ""
		in.ScopeID = ""
	case perm.ScopeEnvironment:
		if in.ScopeEnvID == "" {
			httpx.Fail(w, http.StatusUnprocessableEntity, "环境作用域必须指定环境编号")
			return
		}
		in.ScopeID = ""
	case perm.ScopeApplication, perm.ScopeResource:
		if in.ScopeEnvID == "" || in.ScopeID == "" {
			httpx.Fail(w, http.StatusUnprocessableEntity, "应用或资源作用域必须指定环境与目标对象编号")
			return
		}
	default:
		httpx.Fail(w, http.StatusUnprocessableEntity, "作用域类型无效")
		return
	}

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	var roleID, roleCode, roleName, roleScope string
	err = tx.QueryRowContext(r.Context(), `SELECT id,code,name,scope_type FROM iam_roles WHERE id=$1 OR code=$1`, in.Role).
		Scan(&roleID, &roleCode, &roleName, &roleScope)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "角色不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if (in.ScopeType == perm.ScopePlatform && roleScope != perm.ScopePlatform) || (in.ScopeType != perm.ScopePlatform && roleScope != perm.ScopeEnvironment) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "角色作用域与绑定作用域不匹配")
		return
	}
	id := "bind-" + store.UID()
	var createdAt time.Time
	err = tx.QueryRowContext(r.Context(), `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id)
DO UPDATE SET created_by=EXCLUDED.created_by
RETURNING id, created_at`,
		id, in.SubjectType, in.SubjectID, roleID, in.ScopeType, in.ScopeEnvID, in.ScopeID, actor.ID).Scan(&id, &createdAt)
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	if in.SubjectType == perm.SubjectUser {
		if in.ScopeType == perm.ScopePlatform {
			if err := syncUserIsAdminFromBindingsTx(r.Context(), tx, in.SubjectID); err != nil {
				httpx.InternalError(w, err)
				return
			}
		} else if in.ScopeType == perm.ScopeEnvironment {
			if err := RecomputeUserEnvMembershipFromBindingsTx(r.Context(), tx, in.ScopeEnvID, in.SubjectID); err != nil {
				httpx.InternalError(w, err)
				return
			}
		}
		if err := RevokeOtherSessionsTx(r.Context(), tx, in.SubjectID, ""); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	auditEnv := in.ScopeEnvID
	if auditEnv == "" {
		auditEnv = s.LegacyProject()
	}
	if err := auditpkg.Record(r.Context(), tx, auditEnv, actor.ID, "iam.binding.create", id+":"+roleCode); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, BindingView{
		ID: id, SubjectType: in.SubjectType, SubjectID: in.SubjectID,
		RoleID: roleID, RoleCode: roleCode, RoleName: roleName,
		ScopeType: in.ScopeType, ScopeEnvID: in.ScopeEnvID, ScopeID: in.ScopeID,
		CreatedBy: actor.ID, CreatedAt: createdAt,
	})
}

func (s *Service) handleDeleteSystemBinding(w http.ResponseWriter, r *http.Request) {
	s.deleteBindingScoped(w, r, "")
}

func (s *Service) handleDeleteEnvBinding(w http.ResponseWriter, r *http.Request) {
	s.deleteBindingScoped(w, r, r.PathValue("project"))
}

func (s *Service) deleteBindingScoped(w http.ResponseWriter, r *http.Request, forcedEnvID string) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	bindingID := strings.TrimSpace(r.PathValue("binding"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var deletedSubType, deletedSubID, deletedScopeType, deletedEnvID string
	var delErr error
	if forcedEnvID != "" {
		delErr = tx.QueryRowContext(r.Context(), `DELETE FROM iam_bindings WHERE id=$1 AND scope_env_id=$2 RETURNING subject_type, subject_id, scope_type, scope_env_id`, bindingID, forcedEnvID).Scan(&deletedSubType, &deletedSubID, &deletedScopeType, &deletedEnvID)
	} else {
		delErr = tx.QueryRowContext(r.Context(), `DELETE FROM iam_bindings WHERE id=$1 RETURNING subject_type, subject_id, scope_type, scope_env_id`, bindingID).Scan(&deletedSubType, &deletedSubID, &deletedScopeType, &deletedEnvID)
	}
	if errors.Is(delErr, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "绑定不存在")
		return
	}
	if delErr != nil {
		httpx.InternalError(w, delErr)
		return
	}
	if deletedSubType == perm.SubjectUser {
		if deletedScopeType == perm.ScopePlatform {
			if err := syncUserIsAdminFromBindingsTx(r.Context(), tx, deletedSubID); err != nil {
				httpx.InternalError(w, err)
				return
			}
		} else if deletedScopeType == perm.ScopeEnvironment {
			if err := RecomputeUserEnvMembershipFromBindingsTx(r.Context(), tx, deletedEnvID, deletedSubID); err != nil {
				httpx.InternalError(w, err)
				return
			}
		}
		if err := cleanupRevokedUserEnvPointersTx(r.Context(), tx, deletedEnvID, deletedSubID); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if err := RevokeOtherSessionsTx(r.Context(), tx, deletedSubID, ""); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	auditEnv := forcedEnvID
	if auditEnv == "" {
		auditEnv = s.LegacyProject()
	}
	if err := auditpkg.Record(r.Context(), tx, auditEnv, actor.ID, "iam.binding.delete", bindingID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Service) handleListPolicies(w http.ResponseWriter, r *http.Request) {
	envID := r.PathValue("project")
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT id, name, scope_env_id, subject_type, subject_id, conditions, deny_permissions, enabled, description, created_at, updated_at
FROM iam_policies WHERE scope_env_id=$1 ORDER BY created_at DESC, id`, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []PolicyView{}
	for rows.Next() {
		var v PolicyView
		var condRaw, denyRaw []byte
		if err := rows.Scan(&v.ID, &v.Name, &v.ScopeEnvID, &v.SubjectType, &v.SubjectID, &condRaw, &denyRaw, &v.Enabled, &v.Description, &v.CreatedAt, &v.UpdatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		v.Conditions = map[string]string{}
		_ = json.Unmarshal(condRaw, &v.Conditions)
		v.DenyPermissions = []string{}
		_ = json.Unmarshal(denyRaw, &v.DenyPermissions)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

type policyMutationInput struct {
	Name            string            `json:"name"`
	SubjectType     string            `json:"subjectType"`
	SubjectID       string            `json:"subjectId"`
	Conditions      map[string]string `json:"conditions"`
	DenyPermissions []string          `json:"denyPermissions"`
	Enabled         *bool             `json:"enabled"`
	Description     string            `json:"description"`
}

func validatePolicyInput(in *policyMutationInput) string {
	in.Name = strings.TrimSpace(in.Name)
	if !validLabel(in.Name) {
		return "收窄策略名称无效"
	}
	if in.SubjectType == "" {
		in.SubjectType = "all"
	}
	switch in.SubjectType {
	case "all":
		in.SubjectID = ""
	case perm.SubjectUser, perm.SubjectGroup, "role", perm.SubjectServiceAccount:
		in.SubjectID = strings.TrimSpace(in.SubjectID)
		if in.SubjectID == "" {
			return "收窄策略主体编号不能为空"
		}
	default:
		return "收窄策略主体类型无效"
	}
	if len(in.DenyPermissions) == 0 {
		return "收窄策略至少需要指定一个拒绝权限项"
	}
	clean, msg := validateRolePermissions(perm.ScopeEnvironment, in.DenyPermissions)
	if msg != "" {
		return msg
	}
	in.DenyPermissions = clean
	if in.Conditions == nil {
		in.Conditions = map[string]string{}
	}
	return ""
}

func (s *Service) handleCreatePolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	envID := r.PathValue("project")
	var in policyMutationInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	if msg := validatePolicyInput(&in); msg != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, msg)
		return
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	condJSON, _ := json.Marshal(in.Conditions)
	denyJSON, _ := json.Marshal(in.DenyPermissions)
	id := "pol-" + store.UID()
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var createdAt time.Time
	err = tx.QueryRowContext(r.Context(), `
INSERT INTO iam_policies(id,name,scope_env_id,subject_type,subject_id,conditions,deny_permissions,enabled,description,created_by,updated_by)
VALUES($1,$2,$3,$4,$5,$6::jsonb,$7::jsonb,$8,$9,$10,$10) RETURNING created_at`,
		id, in.Name, envID, in.SubjectType, in.SubjectID, string(condJSON), string(denyJSON), enabled, strings.TrimSpace(in.Description), actor.ID).Scan(&createdAt)
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	if err := auditpkg.Record(r.Context(), tx, envID, actor.ID, "iam.policy.create", id); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, PolicyView{
		ID: id, Name: in.Name, ScopeEnvID: envID, SubjectType: in.SubjectType, SubjectID: in.SubjectID,
		Conditions: in.Conditions, DenyPermissions: in.DenyPermissions, Enabled: enabled,
		Description: strings.TrimSpace(in.Description), CreatedAt: createdAt, UpdatedAt: createdAt,
	})
}

func (s *Service) handleUpdatePolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	envID, polID := r.PathValue("project"), strings.TrimSpace(r.PathValue("policy"))
	var in policyMutationInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	if msg := validatePolicyInput(&in); msg != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, msg)
		return
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	condJSON, _ := json.Marshal(in.Conditions)
	denyJSON, _ := json.Marshal(in.DenyPermissions)
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var createdAt, updatedAt time.Time
	err = tx.QueryRowContext(r.Context(), `
UPDATE iam_policies SET name=$3,subject_type=$4,subject_id=$5,conditions=$6::jsonb,deny_permissions=$7::jsonb,enabled=$8,description=$9,updated_by=$10,updated_at=now()
WHERE id=$1 AND scope_env_id=$2 RETURNING created_at, updated_at`,
		polID, envID, in.Name, in.SubjectType, in.SubjectID, string(condJSON), string(denyJSON), enabled, strings.TrimSpace(in.Description), actor.ID).Scan(&createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "收窄策略不存在")
		return
	}
	if err != nil {
		httpx.InventoryError(w, err)
		return
	}
	if err := auditpkg.Record(r.Context(), tx, envID, actor.ID, "iam.policy.update", polID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, PolicyView{
		ID: polID, Name: in.Name, ScopeEnvID: envID, SubjectType: in.SubjectType, SubjectID: in.SubjectID,
		Conditions: in.Conditions, DenyPermissions: in.DenyPermissions, Enabled: enabled,
		Description: strings.TrimSpace(in.Description), CreatedAt: createdAt, UpdatedAt: updatedAt,
	})
}

func (s *Service) handleDeletePolicy(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	envID, polID := r.PathValue("project"), strings.TrimSpace(r.PathValue("policy"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `DELETE FROM iam_policies WHERE id=$1 AND scope_env_id=$2`, polID, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "收窄策略不存在")
		return
	}
	if err := auditpkg.Record(r.Context(), tx, envID, actor.ID, "iam.policy.delete", polID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
