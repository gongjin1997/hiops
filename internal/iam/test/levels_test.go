package iam_test

import (
	"slices"
	"testing"

	"hiops/internal/iam/perm"
)

func TestZ1PermissionLevelsCompletenessAndTable(t *testing.T) {
	all := perm.AllPermissions()
	if len(all) == 0 {
		t.Fatal("permission catalog must not be empty")
	}
	for _, p := range all {
		lv, ok := perm.LevelOf(p.Code)
		if !ok || lv == perm.LevelNone {
			t.Fatalf("permission %q missing from LevelOf mapping", p.Code)
		}
	}

	// Spot-check exact Section 2.3 classifications for every level.
	mustBe := map[perm.Level][]string{
		perm.LevelPlatform: {
			perm.PermSystemEnvironmentRead,
			perm.PermSystemEnvironmentWrite,
			perm.PermSystemUserRead,
			perm.PermSystemUserWrite,
			perm.PermSystemRoleRead,
			perm.PermSystemRoleWrite,
			perm.PermSystemServiceAcctWrite,
			perm.PermSystemMenuWrite,
			perm.PermSystemIntegrationRead,
			perm.PermSystemIntegrationWrite,
			perm.PermSystemOpLogRead,
			perm.PermSystemUpgradeExecute,
		},
		perm.LevelManage: {
			perm.PermEnvSettingsWrite,
			perm.PermEnvMemberWrite,
			perm.PermEnvPolicyWrite,
			perm.PermDeliveryParamReveal,
			perm.PermConfigItemReveal,
			perm.PermOpsAccountWrite,
			perm.PermNodeAgentWrite,
			perm.PermNodeSaltWrite,
			perm.PermGatewayUpstreamWrite,
			perm.PermCMDBModelWrite,
			perm.PermCMDBRegionWrite,
			perm.PermAuditLogRead,
		},
		perm.LevelRead: {
			perm.PermEnvSettingsRead,
			perm.PermEnvMemberRead,
			perm.PermDeliveryProjectRead,
			perm.PermDeliveryParamRead,
			perm.PermReleaseRead,
			perm.PermFlowWorkflowRead,
			perm.PermDeployTemplateRead,
			perm.PermDeployStackRead,
			perm.PermCMDBAssetRead,
			perm.PermConfigItemRead,
			perm.PermConfigFileRead,
			perm.PermOpsRecordRead,
			perm.PermNodeAgentRead,
			perm.PermGatewayRuleRead,
			perm.PermGatewayCallRead,
			perm.PermObserveMetricRead,
		},
		perm.LevelOperate: {
			perm.PermDeliveryProjectWrite,
			perm.PermDeliveryProjectExecute,
			perm.PermDeliveryParamWrite,
			perm.PermDeliveryCatalogWrite,
			perm.PermDeliveryRuleWrite,
			perm.PermReleaseExecute,
			perm.PermReleaseRollback,
			perm.PermFlowWorkflowWrite,
			perm.PermFlowWorkflowExecute,
			perm.PermFlowScheduleWrite,
			perm.PermDeployTemplateWrite,
			perm.PermDeployComponentWrt,
			perm.PermDeployStackExecute,
			perm.PermDeployStackOpsExec,
			perm.PermCMDBAssetWrite,
			perm.PermCMDBRequestCreate,
			perm.PermConfigItemWrite,
			perm.PermConfigFileWrite,
			perm.PermConfigMasterdataWrite,
			perm.PermConfigDictionaryWrite,
			perm.PermOpsDispatchExecute,
			perm.PermOpsCollectExecute,
			perm.PermOpsCommandExecute,
			perm.PermOpsScriptWrite,
			perm.PermOpsSoftwareWrite,
			perm.PermNodeInspectExecute,
			perm.PermNodeServiceControl,
			perm.PermNodeSoftwareInstall,
			perm.PermGatewayRuleWrite,
			perm.PermObserveCheckWrite,
			perm.PermObserveAlertHandle,
		},
	}
	for wantLevel, codes := range mustBe {
		for _, code := range codes {
			got, ok := perm.LevelOf(code)
			if !ok || got != wantLevel {
				t.Fatalf("LevelOf(%q) = (%v, %v), want (%v, true)", code, got, ok, wantLevel)
			}
		}
	}

	if _, ok := perm.LevelOf("nonexistent.perm:write"); ok {
		t.Fatal("unknown permission must not resolve to a level")
	}

	readPerms := perm.EnvPermissionsForLevel(perm.LevelRead)
	opPerms := perm.EnvPermissionsForLevel(perm.LevelOperate)
	mgrPerms := perm.EnvPermissionsForLevel(perm.LevelManage)
	for _, p := range readPerms {
		if !slices.Contains(opPerms, p) {
			t.Fatalf("operate level missing read permission %q", p)
		}
	}
	for _, p := range opPerms {
		if !slices.Contains(mgrPerms, p) {
			t.Fatalf("manage level missing operate permission %q", p)
		}
	}
	if slices.Contains(readPerms, perm.PermAuditLogRead) || slices.Contains(opPerms, perm.PermAuditLogRead) {
		t.Fatal("audit.log:read must belong exclusively to manage level, not read/operate")
	}
	if !slices.Contains(mgrPerms, perm.PermAuditLogRead) {
		t.Fatal("manage level must include audit.log:read")
	}
}

func TestZ1DecideMatrix(t *testing.T) {
	type subject struct {
		name            string
		isPlatformAdmin bool
		member          perm.Level
		hasMember       bool
	}
	subjects := []subject{
		{name: "platform_admin", isPlatformAdmin: true, member: perm.LevelNone, hasMember: false},
		{name: "manage", isPlatformAdmin: false, member: perm.LevelManage, hasMember: true},
		{name: "operate", isPlatformAdmin: false, member: perm.LevelOperate, hasMember: true},
		{name: "read", isPlatformAdmin: false, member: perm.LevelRead, hasMember: true},
		{name: "non_member", isPlatformAdmin: false, member: perm.LevelNone, hasMember: false},
	}
	routes := []struct {
		name  string
		level perm.Level
	}{
		{name: "platform", level: perm.LevelPlatform},
		{name: "manage", level: perm.LevelManage},
		{name: "operate", level: perm.LevelOperate},
		{name: "read", level: perm.LevelRead},
	}
	want := map[string]map[string]bool{
		"platform_admin": {"platform": true, "manage": true, "operate": true, "read": true},
		"manage":         {"platform": false, "manage": true, "operate": true, "read": true},
		"operate":        {"platform": false, "manage": false, "operate": true, "read": true},
		"read":           {"platform": false, "manage": false, "operate": false, "read": true},
		"non_member":     {"platform": false, "manage": false, "operate": false, "read": false},
	}

	for _, s := range subjects {
		for _, r := range routes {
			t.Run(s.name+"/"+r.name, func(t *testing.T) {
				got := perm.Decide(s.isPlatformAdmin, s.member, s.hasMember, r.level)
				if got != want[s.name][r.name] {
					t.Fatalf("Decide(admin=%v, member=%v, has=%v, route=%v) = %v, want %v",
						s.isPlatformAdmin, s.member, s.hasMember, r.level, got, want[s.name][r.name])
				}
			})
		}
	}
}
