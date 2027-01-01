package iam

import (
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/perm"
)

type MeResponse struct {
	perm.EffectiveAccess
	User     httpx.Actor    `json:"user"`
	Security PasswordStatus `json:"security"`
}

type PermissionResponse struct {
	perm.EffectiveAccess
	Environment string `json:"environment"`
}

func (s *Service) RegisterRBAC(m *http.ServeMux) {
	// Self endpoints (authenticated)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "GET", Pattern: "/me", Response: MeResponse{}, Scope: httpx.ScopeAuthenticated,
		Summary: "查询当前登录用户信息、权限与安全状态",
	}, s.handleMeProfile)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "GET", Pattern: "/me/navigation", Response: menu.NavigationResponse{}, Scope: httpx.ScopeAuthenticated,
		Summary: "查询当前用户可见导航菜单与有效权限",
	}, s.navService().HandleMeNavigation)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "GET", Pattern: "/me/permissions", Response: PermissionResponse{}, Scope: httpx.ScopeAuthenticated,
		Tag: "iam", Summary: "查询当前主体在指定环境及平台作用域的有效权限项集合",
	}, s.handleMePermissions)

	// Permission catalog
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/permissions", Permission: perm.PermSystemRoleRead, Scope: httpx.ScopePlatform,
		Summary: "查询平台全部内置权限项目录（每项带最低成员级别）", OperationID: "getSystemPermissions",
		Response: PermissionCatalog{},
	}, s.handleListPermissions)
	// Menu presentation management (order / enabled / displayName ONLY, no visibility, ISS-18)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "GET", Pattern: "/system/menus", Response: struct {
			Items []menu.SystemMenuSettingView `json:"items"`
		}{}, Permission: perm.PermSystemMenuWrite, AnyOf: []string{perm.PermSystemEnvironmentRead}, Scope: httpx.ScopePlatform,
		Summary: "查询平台菜单展示配置列表",
	}, s.navService().HandleListSystemMenus)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: "PUT", Pattern: "/system/menus", Response: struct {
			Items []menu.SystemMenuSettingView `json:"items"`
		}{}, Permission: perm.PermSystemMenuWrite, Scope: httpx.ScopePlatform,
		Summary: "批量更新平台菜单展示配置",
		Request: menu.IAMMenuSettingsUpdateRequest{},
	}, s.navService().HandleUpdateSystemMenus)
}

func (s *Service) myAccess(w http.ResponseWriter, r *http.Request) (httpx.Actor, PermissionResponse, bool) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.Actor(w, r)
	if !ok {
		return actor, PermissionResponse{}, false
	}
	envID := strings.TrimSpace(r.URL.Query().Get("environment"))
	access, err := s.effectiveAccess(r.Context(), actor.ID, envID)
	if err != nil {
		httpx.ReadError(w, r, err)
		return actor, PermissionResponse{}, false
	}
	return actor, PermissionResponse{EffectiveAccess: access, Environment: envID}, true
}

func (s *Service) handleMeProfile(w http.ResponseWriter, r *http.Request) {
	// ServeMux 把 HEAD 交给同一个 GET 路由。授权中间件已写入版本头，
	// 不再查询权限明细、密码状态或生成用户资料正文。
	if r.Method == http.MethodHead {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := s.Actor(w, r); ok {
			httpx.WriteJSON(w, http.StatusOK, nil)
		}
		return
	}
	actor, permissions, ok := s.myAccess(w, r)
	if !ok {
		return
	}
	st, err := s.passwordStatus(r.Context(), s.DB, actor.ID)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, MeResponse{EffectiveAccess: permissions.EffectiveAccess, User: actor, Security: st})
}

func (s *Service) handleMePermissions(w http.ResponseWriter, r *http.Request) {
	if _, permissions, ok := s.myAccess(w, r); ok {
		httpx.WriteJSON(w, http.StatusOK, permissions)
	}
}

// PermissionCatalogItem 是权限目录的一项，带上服务端判权用的最低级别（perm.LevelOf）：
// read 只读、operate 实施、manage 管理、platform 平台管理员。
type PermissionCatalogItem struct {
	perm.PermissionDefinition
	Level string `json:"level"`
}

// PermissionCatalog 是 GET /system/permissions 的响应：成员分区的“级别说明”按它列出每个级别能做什么。
type PermissionCatalog struct {
	Items []PermissionCatalogItem `json:"items"`
}

func (s *Service) handleListPermissions(w http.ResponseWriter, _ *http.Request) {
	defs := perm.AllPermissions()
	out := PermissionCatalog{Items: make([]PermissionCatalogItem, 0, len(defs))}
	for _, def := range defs {
		// 启动时 ValidateLevelCatalog 保证每一项都登记了级别
		level, _ := perm.LevelOf(def.Code)
		out.Items = append(out.Items, PermissionCatalogItem{PermissionDefinition: def, Level: level.String()})
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
