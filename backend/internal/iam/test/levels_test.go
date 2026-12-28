package iam_test

import (
	"slices"
	"testing"

	"hiops/internal/iam/perm"
)

func TestZ1PermissionLevelsCompletenessAndTable(t *testing.T) {
	// Check every grant against the same reviewed permission matrix.
	mustBe := map[perm.Level][]string{
		perm.LevelPlatform: {
			perm.PermSystemEnvironmentRead,
			perm.PermSystemEnvironmentWrite,
			perm.PermSystemUserRead,
			perm.PermSystemUserWrite,
			perm.PermSystemRoleRead,
			perm.PermSystemMenuWrite,
			perm.PermSystemIntegrationRead,
			perm.PermSystemIntegrationWrite,
			perm.PermSystemOpLogRead,
			perm.PermSystemUpgradeExecute,
		},
		perm.LevelManage: {
			perm.PermEnvSettingsWrite,
			perm.PermEnvMemberWrite,
			perm.PermDeliveryParamReveal,
			perm.PermConfigItemReveal,
			perm.PermOpsAccountWrite,
			perm.PermNodeAgentWrite,
			perm.PermGatewayUpstreamWrite,
			perm.PermCMDBGroupWrite,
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
			perm.PermCMDBUseWrite,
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
			perm.PermGatewayRuleWrite,
			perm.PermObserveCheckWrite,
			perm.PermObserveAlertHandle,
		},
	}
	checked := make(map[string]bool)
	for wantLevel, codes := range mustBe {
		for _, code := range codes {
			if checked[code] || !perm.ValidPermission(code) {
				t.Fatalf("duplicate or unregistered permission %q in matrix", code)
			}
			checked[code] = true
			got, ok := perm.LevelOf(code)
			if !ok || got != wantLevel {
				t.Fatalf("LevelOf(%q) = (%v, %v), want (%v, true)", code, got, ok, wantLevel)
			}
		}
	}
	for _, p := range perm.AllPermissions() {
		if !checked[p.Code] {
			t.Errorf("permission %q missing from level matrix", p.Code)
		}
	}
	if _, ok := perm.LevelOf("nonexistent.perm:write"); ok {
		t.Fatal("unknown permission must not resolve to a level")
	}

	platform := mustBe[perm.LevelPlatform]
	slices.Sort(platform)
	if got := perm.PlatformPermissions(); !slices.Equal(got, platform) {
		t.Fatalf("platform grants = %v, want %v", got, platform)
	}
	var want []string
	for _, level := range []perm.Level{perm.LevelNone, perm.LevelRead, perm.LevelOperate, perm.LevelManage, perm.LevelPlatform} {
		if level != perm.LevelPlatform {
			want = append(want, mustBe[level]...)
			slices.Sort(want)
		}
		if got := perm.EnvPermissionsForLevel(level); !slices.Equal(got, want) {
			t.Fatalf("environment grants at %v = %v, want %v", level, got, want)
		}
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
