package iam

import (
	"slices"
	"strings"
)

// PermissionDefinition describes one code-defined IAM permission (方案 7.3).
type PermissionDefinition struct {
	Code      string `json:"code"`
	Domain    string `json:"domain"`
	Label     string `json:"label"`
	ScopeType string `json:"scopeType"` // "platform" or "environment"
}

// BuiltinRoleDefinition describes one immutable built-in IAM role (方案 7.3).
type BuiltinRoleDefinition struct {
	ID          string   `json:"id"`
	Code        string   `json:"code"`
	Name        string   `json:"name"`
	ScopeType   string   `json:"scopeType"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
}

const (
	// Platform permissions (12)
	PermSystemEnvironmentRead   = "system.environment:read"
	PermSystemEnvironmentWrite  = "system.environment:write"
	PermSystemUserRead          = "system.user:read"
	PermSystemUserWrite         = "system.user:write"
	PermSystemRoleRead          = "system.role:read"
	PermSystemRoleWrite         = "system.role:write"
	PermSystemServiceAcctWrite  = "system.service-account:write"
	PermSystemMenuWrite         = "system.menu:write"
	PermSystemIntegrationRead   = "system.integration:read"
	PermSystemIntegrationWrite  = "system.integration:write"
	PermSystemOpLogRead         = "system.oplog:read"
	PermSystemUpgradeExecute    = "system.upgrade:execute"

	// Environment permissions (5)
	PermEnvSettingsRead  = "env.settings:read"
	PermEnvSettingsWrite = "env.settings:write"
	PermEnvMemberRead    = "env.member:read"
	PermEnvMemberWrite   = "env.member:write"
	PermEnvPolicyWrite   = "env.policy:write"

	// Approval permissions (2)
	PermApprovalRequestCreate = "approval.request:create"
	PermApprovalRequestDecide = "approval.request:decide"

	// Delivery permissions (8)
	PermDeliveryProjectRead    = "delivery.project:read"
	PermDeliveryProjectWrite   = "delivery.project:write"
	PermDeliveryProjectExecute = "delivery.project:execute"
	PermDeliveryParamRead      = "delivery.param:read"
	PermDeliveryParamWrite     = "delivery.param:write"
	PermDeliveryParamReveal    = "delivery.param:reveal"
	PermDeliveryCatalogWrite   = "delivery.catalog:write"
	PermDeliveryRuleWrite      = "delivery.rule:write"

	// Release & Flow permissions (10)
	PermReleaseRead         = "release.release:read"
	PermReleaseExecute      = "release.release:execute"
	PermReleaseRollback     = "release.release:rollback"
	PermReleaseChangeCreate = "release.change:create"
	PermReleaseChangeExec   = "release.change:execute"
	PermReleaseChangeAccept = "release.change:accept"
	PermFlowWorkflowRead    = "flow.workflow:read"
	PermFlowWorkflowWrite   = "flow.workflow:write"
	PermFlowWorkflowExecute = "flow.workflow:execute"
	PermFlowScheduleWrite   = "flow.schedule:write"

	// Deploy permissions (6)
	PermDeployTemplateRead  = "deploy.template:read"
	PermDeployTemplateWrite = "deploy.template:write"
	PermDeployComponentWrt  = "deploy.component:write"
	PermDeployStackRead     = "deploy.stack:read"
	PermDeployStackExecute  = "deploy.stack:execute"
	PermDeployStackOpsExec  = "deploy.stackops:execute"

	// CMDB / Asset permissions (5)
	PermCMDBAssetRead     = "cmdb.asset:read"
	PermCMDBAssetWrite    = "cmdb.asset:write"
	PermCMDBModelWrite    = "cmdb.model:write"
	PermCMDBRequestCreate = "cmdb.request:create"
	PermCMDBRegionWrite   = "cmdb.region:write"

	// Config permissions (7)
	PermConfigItemRead        = "config.item:read"
	PermConfigItemWrite       = "config.item:write"
	PermConfigItemReveal      = "config.item:reveal"
	PermConfigFileRead        = "config.file:read"
	PermConfigFileWrite       = "config.file:write"
	PermConfigMasterdataWrite = "config.masterdata:write"
	PermConfigDictionaryWrite = "config.dictionary:write"

	// Ops permissions (8)
	PermOpsDispatchExecute = "ops.dispatch:execute"
	PermOpsCollectExecute  = "ops.collect:execute"
	PermOpsCommandExecute  = "ops.command:execute"
	PermOpsRecordRead      = "ops.record:read"
	PermOpsScriptWrite     = "ops.script:write"
	PermOpsScriptApprove   = "ops.script:approve"
	PermOpsSoftwareWrite   = "ops.software:write"
	PermOpsAccountWrite    = "ops.account:write"

	// Node permissions (6)
	PermNodeAgentRead       = "node.agent:read"
	PermNodeAgentWrite      = "node.agent:write"
	PermNodeSaltWrite       = "node.salt:write"
	PermNodeInspectExecute  = "node.inspect:execute"
	PermNodeServiceControl  = "node.service:control"
	PermNodeSoftwareInstall = "node.software:install"

	// Gateway permissions (4)
	PermGatewayRuleRead      = "gateway.rule:read"
	PermGatewayRuleWrite     = "gateway.rule:write"
	PermGatewayUpstreamWrite = "gateway.upstream:write"
	PermGatewayCallRead      = "gateway.call:read"

	// Observe permissions (3)
	PermObserveCheckWrite  = "observe.check:write"
	PermObserveAlertHandle = "observe.alert:handle"
	PermObserveMetricRead  = "observe.metric:read"

	// Audit permissions (1)
	PermAuditLogRead = "audit.log:read"

	// Built-in role codes (6)
	RolePlatformAdmin   = "platform_admin"
	RolePlatformAuditor = "platform_auditor"
	RoleEnvAdmin        = "env_admin"
	RoleEnvOperator     = "env_operator"
	RoleEnvViewer       = "env_viewer"
	RoleEnvAuditor      = "env_auditor"

	// Scope types
	ScopePlatform    = "platform"
	ScopeEnvironment = "environment"
	ScopeApplication = "application"
	ScopeResource    = "resource"

	// Subject types
	SubjectUser           = "user"
	SubjectGroup          = "group"
	SubjectServiceAccount = "service_account"
)

var permissionCatalog = []PermissionDefinition{
	// 平台
	{PermSystemEnvironmentRead, "平台", "查看环境", ScopePlatform},
	{PermSystemEnvironmentWrite, "平台", "管理环境", ScopePlatform},
	{PermSystemUserRead, "平台", "查看用户与令牌", ScopePlatform},
	{PermSystemUserWrite, "平台", "管理用户与用户组", ScopePlatform},
	{PermSystemRoleRead, "平台", "查看角色与绑定", ScopePlatform},
	{PermSystemRoleWrite, "平台", "管理角色与绑定", ScopePlatform},
	{PermSystemServiceAcctWrite, "平台", "管理服务账号", ScopePlatform},
	{PermSystemMenuWrite, "平台", "管理菜单顺序与名称", ScopePlatform},
	{PermSystemIntegrationRead, "平台", "查看集成配置", ScopePlatform},
	{PermSystemIntegrationWrite, "平台", "管理集成配置", ScopePlatform},
	{PermSystemOpLogRead, "平台", "查看平台操作日志", ScopePlatform},
	{PermSystemUpgradeExecute, "平台", "执行平台升级", ScopePlatform},
	// 环境
	{PermEnvSettingsRead, "环境", "查看环境设置", ScopeEnvironment},
	{PermEnvSettingsWrite, "环境", "修改环境设置", ScopeEnvironment},
	{PermEnvMemberRead, "环境", "查看环境成员", ScopeEnvironment},
	{PermEnvMemberWrite, "环境", "管理环境成员与绑定", ScopeEnvironment},
	{PermEnvPolicyWrite, "环境", "管理收窄与高危策略", ScopeEnvironment},
	// 审批
	{PermApprovalRequestCreate, "审批", "提交审批申请", ScopeEnvironment},
	{PermApprovalRequestDecide, "审批", "审批决定（须非申请人）", ScopeEnvironment},
	// 交付
	{PermDeliveryProjectRead, "交付", "查看交付工程与目录", ScopeEnvironment},
	{PermDeliveryProjectWrite, "交付", "维护交付工程", ScopeEnvironment},
	{PermDeliveryProjectExecute, "交付", "执行交付工程部署", ScopeEnvironment},
	{PermDeliveryParamRead, "交付", "查看工程参数", ScopeEnvironment},
	{PermDeliveryParamWrite, "交付", "维护工程参数", ScopeEnvironment},
	{PermDeliveryParamReveal, "交付", "查看加密工程参数明文", ScopeEnvironment},
	{PermDeliveryCatalogWrite, "交付", "维护服务目录与检查项", ScopeEnvironment},
	{PermDeliveryRuleWrite, "交付", "维护制品路径规则", ScopeEnvironment},
	// 发布与编排
	{PermReleaseRead, "发布", "查看发布与变更", ScopeEnvironment},
	{PermReleaseExecute, "发布", "执行发布与取消重试", ScopeEnvironment},
	{PermReleaseRollback, "发布", "回滚发布", ScopeEnvironment},
	{PermReleaseChangeCreate, "发布", "发起变更申请", ScopeEnvironment},
	{PermReleaseChangeExec, "发布", "放行变更批次", ScopeEnvironment},
	{PermReleaseChangeAccept, "发布", "验收变更（须非申请人）", ScopeEnvironment},
	{PermFlowWorkflowRead, "发布", "查看编排与定时任务", ScopeEnvironment},
	{PermFlowWorkflowWrite, "发布", "维护编排模板", ScopeEnvironment},
	{PermFlowWorkflowExecute, "发布", "运行编排流程", ScopeEnvironment},
	{PermFlowScheduleWrite, "发布", "维护定时任务", ScopeEnvironment},
	// 部署
	{PermDeployTemplateRead, "部署", "查看部署模板与组件", ScopeEnvironment},
	{PermDeployTemplateWrite, "部署", "维护部署模板", ScopeEnvironment},
	{PermDeployComponentWrt, "部署", "维护组件模板", ScopeEnvironment},
	{PermDeployStackRead, "部署", "查看部署堆栈", ScopeEnvironment},
	{PermDeployStackExecute, "部署", "创建与执行部署堆栈", ScopeEnvironment},
	{PermDeployStackOpsExec, "部署", "执行堆栈运维命令与检查", ScopeEnvironment},
	// 资产
	{PermCMDBAssetRead, "资产", "查看资产与拓扑", ScopeEnvironment},
	{PermCMDBAssetWrite, "资产", "维护资产实例", ScopeEnvironment},
	{PermCMDBModelWrite, "资产", "维护资产模型与分组", ScopeEnvironment},
	{PermCMDBRequestCreate, "资产", "提交资源申请", ScopeEnvironment},
	{PermCMDBRegionWrite, "资产", "维护区域规则与归类", ScopeEnvironment},
	// 配置
	{PermConfigItemRead, "配置", "查看配置项与字典", ScopeEnvironment},
	{PermConfigItemWrite, "配置", "维护配置项", ScopeEnvironment},
	{PermConfigItemReveal, "配置", "查看加密配置明文", ScopeEnvironment},
	{PermConfigFileRead, "配置", "查看与读取配置文件", ScopeEnvironment},
	{PermConfigFileWrite, "配置", "维护配置文件", ScopeEnvironment},
	{PermConfigMasterdataWrite, "配置", "维护基础数据", ScopeEnvironment},
	{PermConfigDictionaryWrite, "配置", "维护数据字典", ScopeEnvironment},
	// 运维作业
	{PermOpsDispatchExecute, "运维作业", "执行文件分发", ScopeEnvironment},
	{PermOpsCollectExecute, "运维作业", "执行文件收集", ScopeEnvironment},
	{PermOpsCommandExecute, "运维作业", "执行命令与脚本作业", ScopeEnvironment},
	{PermOpsRecordRead, "运维作业", "查看作业记录与仓库", ScopeEnvironment},
	{PermOpsScriptWrite, "运维作业", "编辑与提交脚本", ScopeEnvironment},
	{PermOpsScriptApprove, "运维作业", "批准与撤销脚本", ScopeEnvironment},
	{PermOpsSoftwareWrite, "运维作业", "维护软件仓库制品", ScopeEnvironment},
	{PermOpsAccountWrite, "运维作业", "维护执行账号", ScopeEnvironment},
	// 节点
	{PermNodeAgentRead, "节点", "查看执行节点", ScopeEnvironment},
	{PermNodeAgentWrite, "节点", "接入与管理节点凭据", ScopeEnvironment},
	{PermNodeSaltWrite, "节点", "管理 Salt 与受管文件", ScopeEnvironment},
	{PermNodeInspectExecute, "节点", "执行节点巡检", ScopeEnvironment},
	{PermNodeServiceControl, "节点", "控制节点服务启停", ScopeEnvironment},
	{PermNodeSoftwareInstall, "节点", "节点软件安装", ScopeEnvironment},
	// 接口
	{PermGatewayRuleRead, "接口", "查看接口规则与路由", ScopeEnvironment},
	{PermGatewayRuleWrite, "接口", "维护接口规则与路由", ScopeEnvironment},
	{PermGatewayUpstreamWrite, "接口", "维护上游服务", ScopeEnvironment},
	{PermGatewayCallRead, "接口", "查看接口调用记录", ScopeEnvironment},
	// 监控
	{PermObserveCheckWrite, "监控", "维护与运行服务检查", ScopeEnvironment},
	{PermObserveAlertHandle, "监控", "接手与关闭告警事件", ScopeEnvironment},
	{PermObserveMetricRead, "监控", "查看运行指标与告警", ScopeEnvironment},
	// 审计
	{PermAuditLogRead, "审计", "查看环境审计日志", ScopeEnvironment},
}

var permissionIndex = func() map[string]PermissionDefinition {
	m := make(map[string]PermissionDefinition, len(permissionCatalog))
	for _, p := range permissionCatalog {
		m[p.Code] = p
	}
	return m
}()

// AllPermissions returns a copy of all code-defined permissions (方案 7.3).
func AllPermissions() []PermissionDefinition {
	out := make([]PermissionDefinition, len(permissionCatalog))
	copy(out, permissionCatalog)
	return out
}

// ValidPermission reports whether code is in the code-defined permission catalog.
func ValidPermission(code string) bool {
	_, ok := permissionIndex[code]
	return ok
}

// LookupPermission returns the permission definition by code.
func LookupPermission(code string) (PermissionDefinition, bool) {
	p, ok := permissionIndex[code]
	return p, ok
}

// BuiltinRoles returns the 6 immutable built-in roles defined in 方案 7.3.
func BuiltinRoles() []BuiltinRoleDefinition {
	platformAll := make([]string, 0, 12)
	platformRead := make([]string, 0, 5)
	envAll := make([]string, 0, 65)
	envViewer := make([]string, 0, 20)
	envAuditor := make([]string, 0, 21)
	envOperator := make([]string, 0, 55)

	operatorExcluded := map[string]bool{
		PermEnvSettingsWrite:      true,
		PermEnvMemberWrite:        true,
		PermEnvPolicyWrite:        true,
		PermApprovalRequestDecide: true,
		PermDeliveryParamReveal:   true,
		PermReleaseChangeAccept:   true,
		PermConfigItemReveal:      true,
		PermOpsScriptApprove:      true,
		PermNodeAgentWrite:        true,
		PermAuditLogRead:          true,
	}

	for _, p := range permissionCatalog {
		if p.ScopeType == ScopePlatform {
			platformAll = append(platformAll, p.Code)
			if strings.HasSuffix(p.Code, ":read") || p.Code == PermSystemOpLogRead {
				platformRead = append(platformRead, p.Code)
			}
			continue
		}
		envAll = append(envAll, p.Code)
		if strings.HasSuffix(p.Code, ":read") {
			if p.Code != PermAuditLogRead {
				envViewer = append(envViewer, p.Code)
			}
			envAuditor = append(envAuditor, p.Code)
		}
		if !operatorExcluded[p.Code] {
			envOperator = append(envOperator, p.Code)
		}
	}

	return []BuiltinRoleDefinition{
		{
			ID:          "role-" + RolePlatformAdmin,
			Code:        RolePlatformAdmin,
			Name:        "平台管理员",
			ScopeType:   ScopePlatform,
			Description: "拥有全部平台级管理权限（不自动拥有环境内业务权限，须在环境内另有绑定）",
			Permissions: platformAll,
		},
		{
			ID:          "role-" + RolePlatformAuditor,
			Code:        RolePlatformAuditor,
			Name:        "平台审计员",
			ScopeType:   ScopePlatform,
			Description: "只读查看全部平台级配置与平台操作日志",
			Permissions: platformRead,
		},
		{
			ID:          "role-" + RoleEnvAdmin,
			Code:        RoleEnvAdmin,
			Name:        "环境管理员",
			ScopeType:   ScopeEnvironment,
			Description: "拥有绑定环境内的全部权限，不受收窄策略约束",
			Permissions: envAll,
		},
		{
			ID:          "role-" + RoleEnvOperator,
			Code:        RoleEnvOperator,
			Name:        "环境操作员",
			ScopeType:   ScopeEnvironment,
			Description: "拥有环境内业务只读及交付、部署、发布、资产、配置、运维作业、节点控制、接口、监控的日常操作权限",
			Permissions: envOperator,
		},
		{
			ID:          "role-" + RoleEnvViewer,
			Code:        RoleEnvViewer,
			Name:        "只读成员",
			ScopeType:   ScopeEnvironment,
			Description: "只读查看绑定环境内的全部业务信息",
			Permissions: envViewer,
		},
		{
			ID:          "role-" + RoleEnvAuditor,
			Code:        RoleEnvAuditor,
			Name:        "环境审计员",
			ScopeType:   ScopeEnvironment,
			Description: "只读查看绑定环境内的业务信息与环境审计日志",
			Permissions: envAuditor,
		},
	}
}

// BuiltinRoleByCode returns a built-in role definition by its code.
func BuiltinRoleByCode(code string) (BuiltinRoleDefinition, bool) {
	for _, r := range BuiltinRoles() {
		if r.Code == code {
			return r, true
		}
	}
	return BuiltinRoleDefinition{}, false
}

// RoleCodeHasPermission checks statically whether a built-in role code grants perm.
func RoleCodeHasPermission(roleCode, perm string) bool {
	def, ok := BuiltinRoleByCode(roleCode)
	if !ok {
		return false
	}
	return slices.Contains(def.Permissions, perm)
}

// LegacyMemberRoleToBuiltin maps legacy memberships.role values to built-in IAM role codes.
func LegacyMemberRoleToBuiltin(legacyRole string) string {
	switch strings.ToLower(strings.TrimSpace(legacyRole)) {
	case "admin", RoleEnvAdmin:
		return RoleEnvAdmin
	case "operator", RoleEnvOperator:
		return RoleEnvOperator
	case "auditor", RoleEnvAuditor:
		return RoleEnvAuditor
	case "viewer", RoleEnvViewer:
		return RoleEnvViewer
	default:
		return ""
	}
}
