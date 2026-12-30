package menu

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type NavigationResponse struct {
	EnvironmentID       string           `json:"environmentId"`
	Items               []NavigationNode `json:"items"`
	PlatformPermissions []string         `json:"platformPermissions"`
	EnvPermissions      []string         `json:"envPermissions"`
	Permissions         []string         `json:"permissions"`
}

// NavService serves computed user navigation and menu-management settings (方案 7.5).
type NavService struct {
	DB                *sql.DB
	SessionCookieName string
	ActorAuth         func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	EffectiveAccess   func(ctx context.Context, userID, envID string) (perm.EffectiveAccess, error)
}

// NavigationItemDef defines one canonical menu item from DESIGN.md「导航」.
// Visibility is always computed from RequiredAnyOf permissions (never stored in menu management, ISS-18).
type NavigationItemDef struct {
	Key           string   `json:"key"`
	ParentKey     string   `json:"parentKey,omitempty"`
	DefaultName   string   `json:"defaultName"`
	Scope         string   `json:"scope"` // "environment" or "platform"
	Path          string   `json:"path"`
	RequiredAnyOf []string `json:"requiredPermissions"`
	AnyEnvRead    bool     `json:"anyEnvRead,omitempty"`
	DefaultOrder  int      `json:"defaultOrder"`
}

// NavigationNode is the computed navigation tree item returned by GET /api/v1/me/navigation.
type NavigationNode struct {
	Key         string           `json:"key"`
	Name        string           `json:"name"`
	DefaultName string           `json:"defaultName"`
	Scope       string           `json:"scope"`
	Path        string           `json:"path"`
	ShowOrder   int              `json:"showOrder"`
	Children    []NavigationNode `json:"children,omitempty"`
}

// SystemMenuSettingView is the menu-management view (ONLY order, enabled, displayName; NO visibility!).
type SystemMenuSettingView struct {
	Key         string `json:"key"`
	ParentKey   string `json:"parentKey,omitempty"`
	DefaultName string `json:"defaultName"`
	DisplayName string `json:"displayName"`
	Scope       string `json:"scope"`
	Path        string `json:"path"`
	Enabled     bool   `json:"enabled"`
	ShowOrder   int    `json:"showOrder"`
}

// CanonicalNavigationDefs returns the exact 11 top-level and 45 second-level menus from DESIGN.md「导航」.
func CanonicalNavigationDefs() []NavigationItemDef {
	return []NavigationItemDef{
		// 11 top-level menus (all 4 Chinese chars, paths per DESIGN.md「地址」)
		{Key: "overview", DefaultName: "运维总览", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/home", AnyEnvRead: true, DefaultOrder: 10},
		{Key: "delivery", DefaultName: "交付管理", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/delivery", DefaultOrder: 30},
		{Key: "release", DefaultName: "发布管理", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/release", DefaultOrder: 40},
		{Key: "deploy", DefaultName: "应用部署", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/apps", DefaultOrder: 50},
		{Key: "assets", DefaultName: "资产管理", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/assets", DefaultOrder: 60},
		{Key: "config", DefaultName: "配置中心", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/config", DefaultOrder: 70},
		{Key: "ops", DefaultName: "运维作业", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/ops", DefaultOrder: 80},
		{Key: "gateway", DefaultName: "接口管理", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/api", DefaultOrder: 90},
		{Key: "observe", DefaultName: "监控告警", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/monitor", DefaultOrder: 100},
		{Key: "audit", DefaultName: "审计日志", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/audit", RequiredAnyOf: []string{perm.PermAuditLogRead}, DefaultOrder: 110},
		{Key: "system", DefaultName: "系统管理", Scope: perm.ScopePlatform, Path: "/console/admin", DefaultOrder: 120},

		// 交付管理 (6)
		{Key: "delivery.projects", ParentKey: "delivery", DefaultName: "交付工程", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/delivery/projects", RequiredAnyOf: []string{perm.PermDeliveryProjectRead}, DefaultOrder: 10},
		{Key: "delivery.ledger", ParentKey: "delivery", DefaultName: "交付台账", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/delivery/ledger", RequiredAnyOf: []string{perm.PermDeliveryProjectRead}, DefaultOrder: 12},
		{Key: "delivery.versions", ParentKey: "delivery", DefaultName: "产品版本", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/delivery/versions", RequiredAnyOf: []string{perm.PermDeliveryProjectRead}, DefaultOrder: 15},
		{Key: "delivery.params", ParentKey: "delivery", DefaultName: "工程参数", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/delivery/params", RequiredAnyOf: []string{perm.PermDeliveryParamRead}, DefaultOrder: 20},
		{Key: "delivery.catalog", ParentKey: "delivery", DefaultName: "服务目录", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/delivery/service-catalog", RequiredAnyOf: []string{perm.PermDeliveryProjectRead}, DefaultOrder: 40},

		// 发布管理 (3)
		{Key: "release.releases", ParentKey: "release", DefaultName: "发布记录", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/release/releases", RequiredAnyOf: []string{perm.PermReleaseRead}, DefaultOrder: 10},
		{Key: "release.workflows", ParentKey: "release", DefaultName: "编排流程", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/release/workflows", RequiredAnyOf: []string{perm.PermFlowWorkflowRead}, DefaultOrder: 30},
		{Key: "release.schedules", ParentKey: "release", DefaultName: "定时任务", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/release/schedules", RequiredAnyOf: []string{perm.PermFlowWorkflowRead}, DefaultOrder: 40},

		// 应用部署 (4)
		{Key: "deploy.templates", ParentKey: "deploy", DefaultName: "部署模板", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/apps/templates", RequiredAnyOf: []string{perm.PermDeployTemplateRead}, DefaultOrder: 10},
		{Key: "deploy.rungroups", ParentKey: "deploy", DefaultName: "运行分组", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/apps/run-groups", RequiredAnyOf: []string{perm.PermDeployTemplateRead}, DefaultOrder: 15},
		{Key: "deploy.components", ParentKey: "deploy", DefaultName: "组件模板", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/apps/components", RequiredAnyOf: []string{perm.PermDeployTemplateRead}, DefaultOrder: 20},
		{Key: "deploy.stacks", ParentKey: "deploy", DefaultName: "部署堆栈", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/apps/stacks", RequiredAnyOf: []string{perm.PermDeployStackRead}, DefaultOrder: 30},

		// 资产管理 (6)
		{Key: "assets.hosts", ParentKey: "assets", DefaultName: "主机资产", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/assets/hosts", RequiredAnyOf: []string{perm.PermCMDBAssetRead}, DefaultOrder: 10},
		{Key: "assets.nodes", ParentKey: "assets", DefaultName: "执行节点", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/assets/nodes", RequiredAnyOf: []string{perm.PermNodeAgentRead}, DefaultOrder: 20},
		{Key: "assets.topology", ParentKey: "assets", DefaultName: "业务拓扑", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/assets/topology", RequiredAnyOf: []string{perm.PermCMDBAssetRead}, DefaultOrder: 30},
		{Key: "assets.processes", ParentKey: "assets", DefaultName: "进程管理", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/assets/processes", RequiredAnyOf: []string{perm.PermCMDBAssetRead}, DefaultOrder: 40},
		{Key: "assets.groups", ParentKey: "assets", DefaultName: "动态分组", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/assets/groups", RequiredAnyOf: []string{perm.PermCMDBAssetRead}, DefaultOrder: 50},
		{Key: "assets.models", ParentKey: "assets", DefaultName: "资产模型", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/assets/models", RequiredAnyOf: []string{perm.PermCMDBAssetRead}, DefaultOrder: 60},

		// 配置中心 (5)
		{Key: "config.items", ParentKey: "config", DefaultName: "参数配置", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/config/items", RequiredAnyOf: []string{perm.PermConfigItemRead}, DefaultOrder: 10},
		{Key: "config.files", ParentKey: "config", DefaultName: "配置文件", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/config/files", RequiredAnyOf: []string{perm.PermConfigFileRead}, DefaultOrder: 20},
		{Key: "config.manifests", ParentKey: "config", DefaultName: "容器清单", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/config/manifests", RequiredAnyOf: []string{perm.PermConfigFileRead}, DefaultOrder: 22},
		{Key: "config.certificates", ParentKey: "config", DefaultName: "证书管理", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/config/certificates", RequiredAnyOf: []string{perm.PermConfigItemRead}, DefaultOrder: 25},
		{Key: "config.masterdata", ParentKey: "config", DefaultName: "基础数据", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/config/master-data", RequiredAnyOf: []string{perm.PermConfigItemRead}, DefaultOrder: 30},
		{Key: "config.dictionaries", ParentKey: "config", DefaultName: "数据字典", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/config/dictionary", RequiredAnyOf: []string{perm.PermConfigItemRead}, DefaultOrder: 40},

		// 运维作业 (7)
		{Key: "ops.dispatch", ParentKey: "ops", DefaultName: "文件分发", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/ops/dispatch", RequiredAnyOf: []string{perm.PermOpsDispatchExecute}, DefaultOrder: 10},
		{Key: "ops.collect", ParentKey: "ops", DefaultName: "文件收集", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/ops/collect", RequiredAnyOf: []string{perm.PermOpsCollectExecute}, DefaultOrder: 20},
		{Key: "ops.command", ParentKey: "ops", DefaultName: "命令执行", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/ops/commands", RequiredAnyOf: []string{perm.PermOpsCommandExecute}, DefaultOrder: 30},
		{Key: "ops.records", ParentKey: "ops", DefaultName: "执行记录", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/ops/runs", RequiredAnyOf: []string{perm.PermOpsRecordRead}, DefaultOrder: 40},
		{Key: "ops.scripts", ParentKey: "ops", DefaultName: "脚本仓库", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/ops/scripts", RequiredAnyOf: []string{perm.PermOpsRecordRead}, DefaultOrder: 50},
		{Key: "ops.software", ParentKey: "ops", DefaultName: "软件仓库", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/ops/packages", RequiredAnyOf: []string{perm.PermOpsRecordRead}, DefaultOrder: 60},
		{Key: "ops.accounts", ParentKey: "ops", DefaultName: "执行账号", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/ops/accounts", RequiredAnyOf: []string{perm.PermOpsRecordRead}, DefaultOrder: 70},

		// 接口管理 (4)
		{Key: "gateway.apis", ParentKey: "gateway", DefaultName: "接口列表", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/api/apis", RequiredAnyOf: []string{perm.PermGatewayRuleRead}, DefaultOrder: 10},
		{Key: "gateway.routes", ParentKey: "gateway", DefaultName: "接口路由", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/api/routes", RequiredAnyOf: []string{perm.PermGatewayRuleRead}, DefaultOrder: 20},
		{Key: "gateway.upstreams", ParentKey: "gateway", DefaultName: "上游服务", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/api/upstreams", RequiredAnyOf: []string{perm.PermGatewayRuleRead}, DefaultOrder: 30},
		{Key: "gateway.calls", ParentKey: "gateway", DefaultName: "调用记录", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/api/calls", RequiredAnyOf: []string{perm.PermGatewayCallRead}, DefaultOrder: 40},

		// 监控告警 (3)
		{Key: "observe.alerts", ParentKey: "observe", DefaultName: "告警事件", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/monitor/alerts", RequiredAnyOf: []string{perm.PermObserveMetricRead}, DefaultOrder: 10},
		{Key: "observe.metrics", ParentKey: "observe", DefaultName: "运行指标", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/monitor/metrics", RequiredAnyOf: []string{perm.PermObserveMetricRead}, DefaultOrder: 20},
		{Key: "observe.checks", ParentKey: "observe", DefaultName: "服务检查", Scope: perm.ScopeEnvironment, Path: "/console/env/{env}/monitor/checks", RequiredAnyOf: []string{perm.PermObserveMetricRead}, DefaultOrder: 30},

		// 系统管理 (7)
		{Key: "system.environments", ParentKey: "system", DefaultName: "环境管理", Scope: perm.ScopePlatform, Path: "/console/admin/environments", RequiredAnyOf: []string{perm.PermSystemEnvironmentRead}, DefaultOrder: 10},
		{Key: "system.users", ParentKey: "system", DefaultName: "用户管理", Scope: perm.ScopePlatform, Path: "/console/admin/users", RequiredAnyOf: []string{perm.PermSystemUserRead}, DefaultOrder: 20},
		{Key: "system.tokens", ParentKey: "system", DefaultName: "访问令牌", Scope: perm.ScopePlatform, Path: "/console/admin/tokens", RequiredAnyOf: []string{perm.PermSystemUserRead}, DefaultOrder: 40},
		{Key: "system.menus", ParentKey: "system", DefaultName: "菜单管理", Scope: perm.ScopePlatform, Path: "/console/admin/navigation", RequiredAnyOf: []string{perm.PermSystemMenuWrite}, DefaultOrder: 50},
		{Key: "system.integrations", ParentKey: "system", DefaultName: "集成配置", Scope: perm.ScopePlatform, Path: "/console/admin/integrations", RequiredAnyOf: []string{perm.PermSystemIntegrationRead}, DefaultOrder: 60},
		{Key: "system.oplogs", ParentKey: "system", DefaultName: "操作日志", Scope: perm.ScopePlatform, Path: "/console/admin/operation-log", RequiredAnyOf: []string{perm.PermSystemOpLogRead}, DefaultOrder: 70},
		{Key: "system.upgrade", ParentKey: "system", DefaultName: "平台升级", Scope: perm.ScopePlatform, Path: "/console/admin/upgrade", RequiredAnyOf: []string{perm.PermSystemUpgradeExecute}, DefaultOrder: 80},
	}
}

type MenuOverride struct {
	DisplayName string
	Enabled     bool
	ShowOrder   int
}

func LoadMenuOverrides(ctx context.Context, db *sql.DB) (map[string]MenuOverride, error) {
	out := map[string]MenuOverride{}
	rows, err := db.QueryContext(ctx, `SELECT menu_key,display_name,enabled,show_order FROM iam_menu_settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var o MenuOverride
		if err := rows.Scan(&key, &o.DisplayName, &o.Enabled, &o.ShowOrder); err != nil {
			return nil, err
		}
		out[key] = o
	}
	return out, rows.Err()
}

// ComputeNavigation builds the visible navigation tree strictly from the caller's effective permissions
// and optional menu presentation overrides (displayName, enabled, showOrder).
func ComputeNavigation(platformPerms, envPerms []string, envID string, overrides map[string]MenuOverride) []NavigationNode {
	pSet := map[string]bool{}
	for _, p := range platformPerms {
		pSet[p] = true
	}
	eSet := map[string]bool{}
	hasAnyEnvRead := false
	for _, p := range envPerms {
		eSet[p] = true
		if strings.HasSuffix(p, ":read") {
			hasAnyEnvRead = true
		}
	}

	canAccess := func(def NavigationItemDef) bool {
		if def.Scope == perm.ScopePlatform {
			for _, req := range def.RequiredAnyOf {
				if pSet[req] {
					return true
				}
			}
			return false
		}
		if def.AnyEnvRead {
			return hasAnyEnvRead
		}
		for _, req := range def.RequiredAnyOf {
			if eSet[req] {
				return true
			}
		}
		return false
	}

	resolveNode := func(def NavigationItemDef) (NavigationNode, bool) {
		name := def.DefaultName
		order := def.DefaultOrder
		enabled := true
		if ov, ok := overrides[def.Key]; ok {
			enabled = ov.Enabled
			if strings.TrimSpace(ov.DisplayName) != "" {
				name = strings.TrimSpace(ov.DisplayName)
			}
			if ov.ShowOrder > 0 {
				order = ov.ShowOrder
			}
		}
		if !enabled {
			return NavigationNode{}, false
		}
		p := def.Path
		if envID != "" {
			p = strings.ReplaceAll(p, "{env}", envID)
		}
		return NavigationNode{
			Key:         def.Key,
			Name:        name,
			DefaultName: def.DefaultName,
			Scope:       def.Scope,
			Path:        p,
			ShowOrder:   order,
		}, true
	}

	defs := CanonicalNavigationDefs()
	childrenByParent := map[string][]NavigationNode{}
	topDefs := []NavigationItemDef{}
	for _, def := range defs {
		if def.ParentKey == "" {
			topDefs = append(topDefs, def)
			continue
		}
		if !canAccess(def) {
			continue
		}
		node, enabled := resolveNode(def)
		if !enabled {
			continue
		}
		childrenByParent[def.ParentKey] = append(childrenByParent[def.ParentKey], node)
	}

	result := make([]NavigationNode, 0, len(topDefs))
	for _, top := range topDefs {
		node, enabled := resolveNode(top)
		if !enabled {
			continue
		}
		children := childrenByParent[top.Key]
		if len(top.RequiredAnyOf) > 0 || top.AnyEnvRead {
			// Leaf top-level menu (运维总览 / 审批中心 / 审计日志)
			if !canAccess(top) {
				continue
			}
			result = append(result, node)
			continue
		}
		// Group top-level menu: visible iff at least one child menu is visible.
		if len(children) == 0 {
			continue
		}
		sort.SliceStable(children, func(i, j int) bool {
			if children[i].ShowOrder != children[j].ShowOrder {
				return children[i].ShowOrder < children[j].ShowOrder
			}
			return children[i].Key < children[j].Key
		})
		node.Children = children
		result = append(result, node)
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].ShowOrder != result[j].ShowOrder {
			return result[i].ShowOrder < result[j].ShowOrder
		}
		return result[i].Key < result[j].Key
	})
	return result
}

func (s NavService) HandleMeNavigation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ActorAuth(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	envID := strings.TrimSpace(q.Get("environment"))
	fromSession := false
	if envID == "" && !q.Has("environment") {
		if c, err := r.Cookie(s.SessionCookieName); err == nil {
			var selected sql.NullString
			if err := s.DB.QueryRowContext(r.Context(), `SELECT environment_id FROM iam_sessions WHERE token_hash=$1`, store.TokenDigest(c.Value)).Scan(&selected); err == nil && selected.Valid {
				envID = strings.TrimSpace(selected.String)
				fromSession = envID != ""
			}
		}
	}
	access, err := s.EffectiveAccess(r.Context(), actor.ID, envID)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	platformPerms, envPerms := access.PlatformPermissions, access.EnvPermissions
	if fromSession && len(envPerms) == 0 {
		envID = ""
	}
	overrides, err := LoadMenuOverrides(r.Context(), s.DB)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	items := ComputeNavigation(platformPerms, envPerms, envID, overrides)
	allPerms := make([]string, 0, len(platformPerms)+len(envPerms))
	allPerms = append(allPerms, platformPerms...)
	allPerms = append(allPerms, envPerms...)
	slices.Sort(allPerms)
	httpx.WriteJSON(w, http.StatusOK, NavigationResponse{
		EnvironmentID: envID, Items: items, Permissions: allPerms,
		PlatformPermissions: platformPerms, EnvPermissions: envPerms,
	})
}

func (s NavService) HandleListSystemMenus(w http.ResponseWriter, r *http.Request) {
	overrides, err := LoadMenuOverrides(r.Context(), s.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defs := CanonicalNavigationDefs()
	out := make([]SystemMenuSettingView, 0, len(defs))
	for _, def := range defs {
		item := SystemMenuSettingView{
			Key:         def.Key,
			ParentKey:   def.ParentKey,
			DefaultName: def.DefaultName,
			DisplayName: def.DefaultName,
			Scope:       def.Scope,
			Path:        def.Path,
			Enabled:     true,
			ShowOrder:   def.DefaultOrder,
		}
		if ov, ok := overrides[def.Key]; ok {
			item.Enabled = ov.Enabled
			if strings.TrimSpace(ov.DisplayName) != "" {
				item.DisplayName = strings.TrimSpace(ov.DisplayName)
			}
			if ov.ShowOrder > 0 {
				item.ShowOrder = ov.ShowOrder
			}
		}
		out = append(out, item)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

// IAMMenuSettingItemInput describes one editable menu presentation item in PUT /api/v1/system/menus.
type IAMMenuSettingItemInput struct {
	Key         string `json:"key" label:"菜单标识" required:"true"`
	DisplayName string `json:"displayName" label:"显示名称" maxLength:"16"`
	Enabled     *bool  `json:"enabled" label:"是否启用"`
	ShowOrder   int    `json:"showOrder" label:"展示顺序"`
}

// IAMMenuSettingsUpdateRequest is the request payload for PUT /api/v1/system/menus.
type IAMMenuSettingsUpdateRequest struct {
	Items []IAMMenuSettingItemInput `json:"items" label:"菜单设置列表" required:"true"`
}

func (s NavService) HandleUpdateSystemMenus(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActorAuth(w, r)
	if !ok {
		return
	}
	// Strict JSON decoding (DisallowUnknownFields): ONLY key, displayName, enabled, showOrder are accepted.
	// Visibility/permission fields are rejected (ISS-18, 方案 7.5).
	var req IAMMenuSettingsUpdateRequest
	if !httpx.Decode(w, r, &req) {
		return
	}
	if len(req.Items) == 0 || len(req.Items) > 100 {
		httpx.FailField(w, "items", "菜单设置条目数量无效")
		return
	}
	validKeys := map[string]NavigationItemDef{}
	for _, d := range CanonicalNavigationDefs() {
		validKeys[d.Key] = d
	}
	var fe httpx.FieldErrors
	for i, item := range req.Items {
		def, exists := validKeys[item.Key]
		if !exists {
			fe.Add(fmt.Sprintf("items[%d].key", i), "未知的菜单标识")
			continue
		}
		displayName := strings.TrimSpace(item.DisplayName)
		if displayName == "" {
			displayName = def.DefaultName
		}
		if len([]rune(displayName)) > 16 {
			fe.Add(fmt.Sprintf("items[%d].displayName", i), "菜单显示名称过长")
		}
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
	for _, item := range req.Items {
		def := validKeys[item.Key]
		displayName := strings.TrimSpace(item.DisplayName)
		if displayName == "" {
			displayName = def.DefaultName
		}
		enabled := true
		if item.Enabled != nil {
			enabled = *item.Enabled
		}
		order := item.ShowOrder
		if order <= 0 {
			order = def.DefaultOrder
		}
		if _, err := tx.ExecContext(r.Context(), `
INSERT INTO iam_menu_settings(menu_key,display_name,enabled,show_order,updated_by,updated_at)
VALUES($1,$2,$3,$4,$5,now())
ON CONFLICT(menu_key) DO UPDATE SET
 display_name=EXCLUDED.display_name,
 enabled=EXCLUDED.enabled,
 show_order=EXCLUDED.show_order,
 updated_by=EXCLUDED.updated_by,
 updated_at=now()`, item.Key, displayName, enabled, order, actor.ID); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if err := auditpkg.RecordAccountEvent(r.Context(), tx, actor.ID, "iam_menu_settings", "system.menu.update"); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	s.HandleListSystemMenus(w, r)
}
