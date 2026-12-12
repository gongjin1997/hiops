package perm

import (
	"fmt"
	"slices"
	"strings"
)

// Level represents the simplified 4-tier authorization level model (任务书 2.2 / 2.3 / Z1):
//   - LevelRead ("read"): read-only environment member
//   - LevelOperate ("operate"): environment implementation/delivery/ops member
//   - LevelManage ("manage"): environment administrator
//   - LevelPlatform ("platform"): platform administrator (can perform all platform & environment operations)
type Level int

const (
	LevelNone Level = iota
	LevelRead
	LevelOperate
	LevelManage
	LevelPlatform
)

// MemberLevelStrings lists the valid non-empty environment membership levels stored in iam_memberships.level.
const (
	MemberLevelRead    = "read"
	MemberLevelOperate = "operate"
	MemberLevelManage  = "manage"
)

// String returns the canonical string identifier for a Level.
func (l Level) String() string {
	switch l {
	case LevelRead:
		return MemberLevelRead
	case LevelOperate:
		return MemberLevelOperate
	case LevelManage:
		return MemberLevelManage
	case LevelPlatform:
		return "platform"
	default:
		return ""
	}
}

// ParseMemberLevel parses a strict environment member level ("read", "operate", "manage").
func ParseMemberLevel(raw string) (Level, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case MemberLevelRead:
		return LevelRead, true
	case MemberLevelOperate:
		return LevelOperate, true
	case MemberLevelManage:
		return LevelManage, true
	default:
		return LevelNone, false
	}
}

// LegacyRoleToLevel maps legacy environment roles/built-in role codes and member levels to Level.
func LegacyRoleToLevel(raw string) (Level, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case MemberLevelManage, "admin", RoleEnvAdmin:
		return LevelManage, true
	case MemberLevelOperate, "operator", RoleEnvOperator:
		return LevelOperate, true
	case MemberLevelRead, "viewer", "auditor", RoleEnvViewer, RoleEnvAuditor:
		return LevelRead, true
	default:
		return LevelNone, false
	}
}

// LevelToLegacyRole maps an environment Level to its compatibility role label ("admin"/"operator"/"viewer").
func LevelToLegacyRole(l Level) string {
	switch l {
	case LevelPlatform, LevelManage:
		return "admin"
	case LevelOperate:
		return "operator"
	case LevelRead:
		return "viewer"
	default:
		return ""
	}
}

// permissionLevels maps every code-defined permission in permissionCatalog to its required Level (任务书 2.3).
var permissionLevels = map[string]Level{
	// 平台（system.* 全部 12 个）
	PermSystemEnvironmentRead:  LevelPlatform,
	PermSystemEnvironmentWrite: LevelPlatform,
	PermSystemUserRead:         LevelPlatform,
	PermSystemUserWrite:        LevelPlatform,
	PermSystemRoleRead:         LevelPlatform,
	PermSystemRoleWrite:        LevelPlatform,
	PermSystemServiceAcctWrite: LevelPlatform,
	PermSystemMenuWrite:        LevelPlatform,
	PermSystemIntegrationRead:  LevelPlatform,
	PermSystemIntegrationWrite: LevelPlatform,
	PermSystemOpLogRead:        LevelPlatform,
	PermSystemUpgradeExecute:   LevelPlatform,

	// 管理（任务书 2.3 指定 12 项）
	PermEnvSettingsWrite:     LevelManage,
	PermEnvMemberWrite:       LevelManage,
	PermEnvPolicyWrite:       LevelManage,
	PermDeliveryParamReveal:  LevelManage,
	PermConfigItemReveal:     LevelManage,
	PermOpsAccountWrite:      LevelManage,
	PermNodeAgentWrite:       LevelManage,
	PermNodeSaltWrite:        LevelManage,
	PermGatewayUpstreamWrite: LevelManage,
	PermCMDBModelWrite:       LevelManage,
	PermCMDBRegionWrite:      LevelManage,
	PermAuditLogRead:         LevelManage,

	// 只读（除 audit.log:read 与 system.*:read 外的全部 *:read）
	PermEnvSettingsRead:     LevelRead,
	PermEnvMemberRead:       LevelRead,
	PermDeliveryProjectRead: LevelRead,
	PermDeliveryParamRead:   LevelRead,
	PermReleaseRead:         LevelRead,
	PermFlowWorkflowRead:    LevelRead,
	PermDeployTemplateRead:  LevelRead,
	PermDeployStackRead:     LevelRead,
	PermCMDBAssetRead:       LevelRead,
	PermConfigItemRead:      LevelRead,
	PermConfigFileRead:      LevelRead,
	PermOpsRecordRead:       LevelRead,
	PermNodeAgentRead:       LevelRead,
	PermGatewayRuleRead:     LevelRead,
	PermGatewayCallRead:     LevelRead,
	PermObserveMetricRead:   LevelRead,

	// 实施（其余全部环境写/执行权限）
	PermDeliveryProjectWrite:   LevelOperate,
	PermDeliveryProjectExecute: LevelOperate,
	PermDeliveryParamWrite:     LevelOperate,
	PermDeliveryCatalogWrite:   LevelOperate,
	PermDeliveryRuleWrite:      LevelOperate,
	PermReleaseExecute:         LevelOperate,
	PermReleaseRollback:        LevelOperate,
	PermReleaseChangeCreate:    LevelOperate,
	PermReleaseChangeExec:      LevelOperate,
	PermFlowWorkflowWrite:      LevelOperate,
	PermFlowWorkflowExecute:    LevelOperate,
	PermFlowScheduleWrite:      LevelOperate,
	PermDeployTemplateWrite:    LevelOperate,
	PermDeployComponentWrt:     LevelOperate,
	PermDeployStackExecute:     LevelOperate,
	PermDeployStackOpsExec:     LevelOperate,
	PermCMDBAssetWrite:         LevelOperate,
	PermCMDBRequestCreate:      LevelOperate,
	PermConfigItemWrite:        LevelOperate,
	PermConfigFileWrite:        LevelOperate,
	PermConfigMasterdataWrite:  LevelOperate,
	PermConfigDictionaryWrite:  LevelOperate,
	PermOpsDispatchExecute:     LevelOperate,
	PermOpsCollectExecute:      LevelOperate,
	PermOpsCommandExecute:      LevelOperate,
	PermOpsScriptWrite:         LevelOperate,
	PermOpsSoftwareWrite:       LevelOperate,
	PermNodeInspectExecute:     LevelOperate,
	PermNodeServiceControl:     LevelOperate,
	PermNodeSoftwareInstall:    LevelOperate,
	PermGatewayRuleWrite:       LevelOperate,
	PermObserveCheckWrite:      LevelOperate,
	PermObserveAlertHandle:     LevelOperate,

	// 过渡映射：随 Z5 / Z7 删除对应权限项后同步移除
	PermApprovalRequestCreate: LevelOperate,
	PermApprovalRequestDecide: LevelManage,
	PermOpsScriptApprove:      LevelManage,
	PermReleaseChangeAccept:   LevelManage,
}

func init() {
	if err := ValidateLevelCatalog(); err != nil {
		panic(err)
	}
}

// ValidateLevelCatalog verifies every code-defined permission in permissions.go has a valid
// level entry and no orphaned codes exist in permissionLevels (任务书 Z1 启动时检查).
func ValidateLevelCatalog() error {
	for _, def := range permissionCatalog {
		lv, ok := permissionLevels[def.Code]
		if !ok || lv == LevelNone {
			return fmt.Errorf("iam/perm: 权限项 %q 未登记对应级别", def.Code)
		}
		if def.ScopeType == ScopePlatform && lv != LevelPlatform {
			return fmt.Errorf("iam/perm: 平台权限项 %q 必须归属平台级别，实际为 %v", def.Code, lv)
		}
	}
	for code := range permissionLevels {
		if !ValidPermission(code) {
			return fmt.Errorf("iam/perm: 级别表包含未在权限目录定义的编码 %q", code)
		}
	}
	return nil
}

// LevelOf returns the required authorization Level for a permission code (任务书 Z1).
func LevelOf(code string) (Level, bool) {
	lv, ok := permissionLevels[code]
	return lv, ok
}

// Decide evaluates the simplified authorization rule (任务书 2.3 / Z1):
//
//	允许 = 是平台管理员 || (路由级别 != 平台 && 本人在该环境的级别 >= 路由级别)
func Decide(isPlatformAdmin bool, member Level, hasMember bool, route Level) bool {
	if isPlatformAdmin {
		return true
	}
	if route == LevelPlatform || route == LevelNone {
		return false
	}
	return hasMember && member >= route
}

// RequiredLevel resolves the minimum Level needed to satisfy any of the provided permission codes.
func RequiredLevel(codes ...string) (Level, bool) {
	lowest := LevelNone
	found := false
	for _, code := range codes {
		code = strings.TrimSpace(code)
		if code == "" {
			continue
		}
		lv, ok := LevelOf(code)
		if !ok {
			continue
		}
		if !found || lv < lowest {
			lowest = lv
			found = true
		}
	}
	return lowest, found
}

// MaxEnvPermissionLevel computes the highest environment Level implied by a set of permissions.
// Used during Z2 data migration when converting custom environment roles to manage/operate/read.
func MaxEnvPermissionLevel(codes []string) (Level, bool) {
	highest := LevelNone
	for _, code := range codes {
		lv, ok := LevelOf(strings.TrimSpace(code))
		if !ok || lv == LevelPlatform || lv == LevelNone {
			continue
		}
		if lv > highest {
			highest = lv
		}
	}
	if highest == LevelNone {
		return LevelNone, false
	}
	return highest, true
}

// PlatformPermissions returns all sorted platform-level permission codes.
func PlatformPermissions() []string {
	out := make([]string, 0, 12)
	for _, def := range permissionCatalog {
		if lv, ok := permissionLevels[def.Code]; ok && lv == LevelPlatform {
			out = append(out, def.Code)
		}
	}
	slices.Sort(out)
	return out
}

// EnvPermissionsForLevel returns all sorted environment permission codes granted to a member
// holding level (read < operate < manage; platform admin receives all environment permissions).
func EnvPermissionsForLevel(level Level) []string {
	if level == LevelNone {
		return nil
	}
	effective := level
	if effective == LevelPlatform {
		effective = LevelManage
	}
	out := make([]string, 0, len(permissionCatalog))
	for _, def := range permissionCatalog {
		lv, ok := permissionLevels[def.Code]
		if !ok || lv == LevelPlatform || lv == LevelNone {
			continue
		}
		if effective >= lv {
			out = append(out, def.Code)
		}
	}
	slices.Sort(out)
	return out
}
