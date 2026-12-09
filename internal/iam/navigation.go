package iam

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"sort"
	"strings"

	"hiops/internal/httpx"
)

// NavigationItemDef defines one canonical menu item from DESIGN.md §2.3.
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

// CanonicalNavigationDefs returns the exact 12 top-level and 42 second-level menus from DESIGN.md §2.3.
func CanonicalNavigationDefs() []NavigationItemDef {
	return []NavigationItemDef{
		// 12 top-level menus (all 4 Chinese chars)
		{Key: "overview", DefaultName: "运维总览", Scope: ScopeEnvironment, Path: "/console/env/{env}/overview", AnyEnvRead: true, DefaultOrder: 10},
		{Key: "approvals", DefaultName: "审批中心", Scope: ScopeEnvironment, Path: "/console/env/{env}/approvals", RequiredAnyOf: []string{PermApprovalRequestCreate, PermApprovalRequestDecide}, DefaultOrder: 20},
		{Key: "delivery", DefaultName: "交付管理", Scope: ScopeEnvironment, Path: "/console/env/{env}/delivery", DefaultOrder: 30},
		{Key: "release", DefaultName: "发布管理", Scope: ScopeEnvironment, Path: "/console/env/{env}/release", DefaultOrder: 40},
		{Key: "deploy", DefaultName: "应用部署", Scope: ScopeEnvironment, Path: "/console/env/{env}/deploy", DefaultOrder: 50},
		{Key: "assets", DefaultName: "资产管理", Scope: ScopeEnvironment, Path: "/console/env/{env}/assets", DefaultOrder: 60},
		{Key: "config", DefaultName: "配置管理", Scope: ScopeEnvironment, Path: "/console/env/{env}/config", DefaultOrder: 70},
		{Key: "ops", DefaultName: "运维作业", Scope: ScopeEnvironment, Path: "/console/env/{env}/ops", DefaultOrder: 80},
		{Key: "gateway", DefaultName: "接口管理", Scope: ScopeEnvironment, Path: "/console/env/{env}/gateway", DefaultOrder: 90},
		{Key: "observe", DefaultName: "监控告警", Scope: ScopeEnvironment, Path: "/console/env/{env}/observe", DefaultOrder: 100},
		{Key: "audit", DefaultName: "审计日志", Scope: ScopeEnvironment, Path: "/console/env/{env}/audit", RequiredAnyOf: []string{PermAuditLogRead}, DefaultOrder: 110},
		{Key: "system", DefaultName: "系统管理", Scope: ScopePlatform, Path: "/console/system", DefaultOrder: 120},

		// 交付管理 (4)
		{Key: "delivery.projects", ParentKey: "delivery", DefaultName: "交付工程", Scope: ScopeEnvironment, Path: "/console/env/{env}/delivery/projects", RequiredAnyOf: []string{PermDeliveryProjectRead}, DefaultOrder: 10},
		{Key: "delivery.params", ParentKey: "delivery", DefaultName: "工程参数", Scope: ScopeEnvironment, Path: "/console/env/{env}/delivery/params", RequiredAnyOf: []string{PermDeliveryParamRead}, DefaultOrder: 20},
		{Key: "delivery.rules", ParentKey: "delivery", DefaultName: "制品规则", Scope: ScopeEnvironment, Path: "/console/env/{env}/delivery/rules", RequiredAnyOf: []string{PermDeliveryProjectRead}, DefaultOrder: 30},
		{Key: "delivery.catalog", ParentKey: "delivery", DefaultName: "服务目录", Scope: ScopeEnvironment, Path: "/console/env/{env}/delivery/catalog", RequiredAnyOf: []string{PermDeliveryProjectRead}, DefaultOrder: 40},

		// 发布管理 (4)
		{Key: "release.releases", ParentKey: "release", DefaultName: "发布记录", Scope: ScopeEnvironment, Path: "/console/env/{env}/release/releases", RequiredAnyOf: []string{PermReleaseRead}, DefaultOrder: 10},
		{Key: "release.changes", ParentKey: "release", DefaultName: "变更管理", Scope: ScopeEnvironment, Path: "/console/env/{env}/release/changes", RequiredAnyOf: []string{PermReleaseRead}, DefaultOrder: 20},
		{Key: "release.workflows", ParentKey: "release", DefaultName: "编排流程", Scope: ScopeEnvironment, Path: "/console/env/{env}/release/workflows", RequiredAnyOf: []string{PermFlowWorkflowRead}, DefaultOrder: 30},
		{Key: "release.schedules", ParentKey: "release", DefaultName: "定时任务", Scope: ScopeEnvironment, Path: "/console/env/{env}/release/schedules", RequiredAnyOf: []string{PermFlowWorkflowRead}, DefaultOrder: 40},

		// 应用部署 (3)
		{Key: "deploy.templates", ParentKey: "deploy", DefaultName: "部署模板", Scope: ScopeEnvironment, Path: "/console/env/{env}/deploy/templates", RequiredAnyOf: []string{PermDeployTemplateRead}, DefaultOrder: 10},
		{Key: "deploy.components", ParentKey: "deploy", DefaultName: "组件模板", Scope: ScopeEnvironment, Path: "/console/env/{env}/deploy/components", RequiredAnyOf: []string{PermDeployTemplateRead}, DefaultOrder: 20},
		{Key: "deploy.stacks", ParentKey: "deploy", DefaultName: "部署堆栈", Scope: ScopeEnvironment, Path: "/console/env/{env}/deploy/stacks", RequiredAnyOf: []string{PermDeployStackRead}, DefaultOrder: 30},

		// 资产管理 (6)
		{Key: "assets.hosts", ParentKey: "assets", DefaultName: "主机资产", Scope: ScopeEnvironment, Path: "/console/env/{env}/assets/hosts", RequiredAnyOf: []string{PermCMDBAssetRead}, DefaultOrder: 10},
		{Key: "assets.nodes", ParentKey: "assets", DefaultName: "执行节点", Scope: ScopeEnvironment, Path: "/console/env/{env}/assets/nodes", RequiredAnyOf: []string{PermNodeAgentRead}, DefaultOrder: 20},
		{Key: "assets.topology", ParentKey: "assets", DefaultName: "业务拓扑", Scope: ScopeEnvironment, Path: "/console/env/{env}/assets/topology", RequiredAnyOf: []string{PermCMDBAssetRead}, DefaultOrder: 30},
		{Key: "assets.processes", ParentKey: "assets", DefaultName: "进程管理", Scope: ScopeEnvironment, Path: "/console/env/{env}/assets/processes", RequiredAnyOf: []string{PermCMDBAssetRead}, DefaultOrder: 40},
		{Key: "assets.groups", ParentKey: "assets", DefaultName: "动态分组", Scope: ScopeEnvironment, Path: "/console/env/{env}/assets/groups", RequiredAnyOf: []string{PermCMDBAssetRead}, DefaultOrder: 50},
		{Key: "assets.models", ParentKey: "assets", DefaultName: "资产模型", Scope: ScopeEnvironment, Path: "/console/env/{env}/assets/models", RequiredAnyOf: []string{PermCMDBAssetRead}, DefaultOrder: 60},

		// 配置管理 (4)
		{Key: "config.items", ParentKey: "config", DefaultName: "配置中心", Scope: ScopeEnvironment, Path: "/console/env/{env}/config/items", RequiredAnyOf: []string{PermConfigItemRead}, DefaultOrder: 10},
		{Key: "config.files", ParentKey: "config", DefaultName: "配置文件", Scope: ScopeEnvironment, Path: "/console/env/{env}/config/files", RequiredAnyOf: []string{PermConfigFileRead}, DefaultOrder: 20},
		{Key: "config.masterdata", ParentKey: "config", DefaultName: "基础数据", Scope: ScopeEnvironment, Path: "/console/env/{env}/config/masterdata", RequiredAnyOf: []string{PermConfigItemRead}, DefaultOrder: 30},
		{Key: "config.dictionaries", ParentKey: "config", DefaultName: "数据字典", Scope: ScopeEnvironment, Path: "/console/env/{env}/config/dictionaries", RequiredAnyOf: []string{PermConfigItemRead}, DefaultOrder: 40},

		// 运维作业 (7)
		{Key: "ops.dispatch", ParentKey: "ops", DefaultName: "文件分发", Scope: ScopeEnvironment, Path: "/console/env/{env}/ops/dispatch", RequiredAnyOf: []string{PermOpsDispatchExecute}, DefaultOrder: 10},
		{Key: "ops.collect", ParentKey: "ops", DefaultName: "文件收集", Scope: ScopeEnvironment, Path: "/console/env/{env}/ops/collect", RequiredAnyOf: []string{PermOpsCollectExecute}, DefaultOrder: 20},
		{Key: "ops.command", ParentKey: "ops", DefaultName: "命令执行", Scope: ScopeEnvironment, Path: "/console/env/{env}/ops/command", RequiredAnyOf: []string{PermOpsCommandExecute}, DefaultOrder: 30},
		{Key: "ops.records", ParentKey: "ops", DefaultName: "执行记录", Scope: ScopeEnvironment, Path: "/console/env/{env}/ops/records", RequiredAnyOf: []string{PermOpsRecordRead}, DefaultOrder: 40},
		{Key: "ops.scripts", ParentKey: "ops", DefaultName: "脚本仓库", Scope: ScopeEnvironment, Path: "/console/env/{env}/ops/scripts", RequiredAnyOf: []string{PermOpsRecordRead}, DefaultOrder: 50},
		{Key: "ops.software", ParentKey: "ops", DefaultName: "软件仓库", Scope: ScopeEnvironment, Path: "/console/env/{env}/ops/software", RequiredAnyOf: []string{PermOpsRecordRead}, DefaultOrder: 60},
		{Key: "ops.accounts", ParentKey: "ops", DefaultName: "执行账号", Scope: ScopeEnvironment, Path: "/console/env/{env}/ops/accounts", RequiredAnyOf: []string{PermOpsRecordRead}, DefaultOrder: 70},

		// 接口管理 (3)
		{Key: "gateway.apis", ParentKey: "gateway", DefaultName: "接口列表", Scope: ScopeEnvironment, Path: "/console/env/{env}/gateway/apis", RequiredAnyOf: []string{PermGatewayRuleRead}, DefaultOrder: 10},
		{Key: "gateway.routes", ParentKey: "gateway", DefaultName: "接口路由", Scope: ScopeEnvironment, Path: "/console/env/{env}/gateway/routes", RequiredAnyOf: []string{PermGatewayRuleRead}, DefaultOrder: 20},
		{Key: "gateway.calls", ParentKey: "gateway", DefaultName: "调用记录", Scope: ScopeEnvironment, Path: "/console/env/{env}/gateway/calls", RequiredAnyOf: []string{PermGatewayCallRead}, DefaultOrder: 30},

		// 监控告警 (3)
		{Key: "observe.alerts", ParentKey: "observe", DefaultName: "告警事件", Scope: ScopeEnvironment, Path: "/console/env/{env}/observe/alerts", RequiredAnyOf: []string{PermObserveMetricRead}, DefaultOrder: 10},
		{Key: "observe.metrics", ParentKey: "observe", DefaultName: "运行指标", Scope: ScopeEnvironment, Path: "/console/env/{env}/observe/metrics", RequiredAnyOf: []string{PermObserveMetricRead}, DefaultOrder: 20},
		{Key: "observe.checks", ParentKey: "observe", DefaultName: "服务检查", Scope: ScopeEnvironment, Path: "/console/env/{env}/observe/checks", RequiredAnyOf: []string{PermObserveMetricRead}, DefaultOrder: 30},

		// 系统管理 (8)
		{Key: "system.environments", ParentKey: "system", DefaultName: "环境管理", Scope: ScopePlatform, Path: "/console/system/environments", RequiredAnyOf: []string{PermSystemEnvironmentRead}, DefaultOrder: 10},
		{Key: "system.users", ParentKey: "system", DefaultName: "用户管理", Scope: ScopePlatform, Path: "/console/system/users", RequiredAnyOf: []string{PermSystemUserRead}, DefaultOrder: 20},
		{Key: "system.roles", ParentKey: "system", DefaultName: "角色权限", Scope: ScopePlatform, Path: "/console/system/roles", RequiredAnyOf: []string{PermSystemRoleRead}, DefaultOrder: 30},
		{Key: "system.tokens", ParentKey: "system", DefaultName: "访问令牌", Scope: ScopePlatform, Path: "/console/system/tokens", RequiredAnyOf: []string{PermSystemUserRead}, DefaultOrder: 40},
		{Key: "system.menus", ParentKey: "system", DefaultName: "菜单管理", Scope: ScopePlatform, Path: "/console/system/menus", RequiredAnyOf: []string{PermSystemMenuWrite}, DefaultOrder: 50},
		{Key: "system.integrations", ParentKey: "system", DefaultName: "集成配置", Scope: ScopePlatform, Path: "/console/system/integrations", RequiredAnyOf: []string{PermSystemIntegrationRead}, DefaultOrder: 60},
		{Key: "system.oplogs", ParentKey: "system", DefaultName: "操作日志", Scope: ScopePlatform, Path: "/console/system/oplogs", RequiredAnyOf: []string{PermSystemOpLogRead}, DefaultOrder: 70},
		{Key: "system.upgrade", ParentKey: "system", DefaultName: "平台升级", Scope: ScopePlatform, Path: "/console/system/upgrade", RequiredAnyOf: []string{PermSystemUpgradeExecute}, DefaultOrder: 80},
	}
}

type menuOverride struct {
	DisplayName string
	Enabled     bool
	ShowOrder   int
}

func loadMenuOverrides(ctx context.Context, db *sql.DB) (map[string]menuOverride, error) {
	out := map[string]menuOverride{}
	rows, err := db.QueryContext(ctx, `SELECT menu_key,display_name,enabled,show_order FROM iam_menu_settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var o menuOverride
		if err := rows.Scan(&key, &o.DisplayName, &o.Enabled, &o.ShowOrder); err != nil {
			return nil, err
		}
		out[key] = o
	}
	return out, rows.Err()
}

// ComputeNavigation builds the visible navigation tree strictly from the caller's effective permissions
// and optional menu presentation overrides (displayName, enabled, showOrder).
func ComputeNavigation(platformPerms, envPerms []string, envID string, overrides map[string]menuOverride) []NavigationNode {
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
		if def.Scope == ScopePlatform {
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

func (s *Service) handleMeNavigation(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	envID := strings.TrimSpace(r.URL.Query().Get("environment"))
	if envID == "" {
		if c, err := r.Cookie(sessionCookieName); err == nil {
			var selected sql.NullString
			if err := s.DB.QueryRowContext(r.Context(), `SELECT environment_id FROM sessions WHERE token_hash=$1`, tokenDigest(c.Value)).Scan(&selected); err == nil && selected.Valid {
				envID = selected.String
			}
		}
	}
	platformPerms, envPerms, err := s.EffectivePermissions(r.Context(), actor.ID, envID)
	if err != nil {
		internalError(w, err)
		return
	}
	overrides, err := loadMenuOverrides(r.Context(), s.DB)
	if err != nil {
		internalError(w, err)
		return
	}
	items := ComputeNavigation(platformPerms, envPerms, envID, overrides)
	allPerms := make([]string, 0, len(platformPerms)+len(envPerms))
	allPerms = append(allPerms, platformPerms...)
	allPerms = append(allPerms, envPerms...)
	slices.Sort(allPerms)
	writeJSON(w, http.StatusOK, map[string]any{
		"environmentId":       envID,
		"items":               items,
		"platformPermissions": platformPerms,
		"envPermissions":      envPerms,
		"permissions":         allPerms,
	})
}

func (s *Service) handleListSystemMenus(w http.ResponseWriter, r *http.Request) {
	overrides, err := loadMenuOverrides(r.Context(), s.DB)
	if err != nil {
		internalError(w, err)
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
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Service) handleUpdateSystemMenus(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	// Strict JSON decoding (DisallowUnknownFields): ONLY key, displayName, enabled, showOrder are accepted.
	// Visibility/permission fields are rejected (ISS-18, 方案 7.5).
	var req struct {
		Items []struct {
			Key         string `json:"key"`
			DisplayName string `json:"displayName"`
			Enabled     *bool  `json:"enabled"`
			ShowOrder   int    `json:"showOrder"`
		} `json:"items"`
	}
	if !httpx.Decode(w, r, &req) {
		return
	}
	if len(req.Items) == 0 || len(req.Items) > 100 {
		fail(w, http.StatusUnprocessableEntity, "菜单设置条目数量无效")
		return
	}
	validKeys := map[string]NavigationItemDef{}
	for _, d := range CanonicalNavigationDefs() {
		validKeys[d.Key] = d
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	for _, item := range req.Items {
		def, exists := validKeys[item.Key]
		if !exists {
			fail(w, http.StatusUnprocessableEntity, "未知的菜单标识："+item.Key)
			return
		}
		displayName := strings.TrimSpace(item.DisplayName)
		if displayName == "" {
			displayName = def.DefaultName
		}
		if len([]rune(displayName)) > 16 {
			fail(w, http.StatusUnprocessableEntity, "菜单显示名称过长")
			return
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
			internalError(w, err)
			return
		}
	}
	if err := audit(r.Context(), tx, s.LegacyProject(), actor.ID, "system.menu.update", "iam_menu_settings"); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	s.handleListSystemMenus(w, r)
}
