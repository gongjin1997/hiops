package iam_test

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"hiops/internal/iam"
)

func TestPermissionCatalogAndBuiltinRoles(t *testing.T) {
	perms := iam.AllPermissions()
	if len(perms) != 77 {
		t.Fatalf("expected 77 code-defined permissions (方案 7.3), got %d", len(perms))
	}

	seen := map[string]bool{}
	platformCount, envCount := 0, 0
	for _, p := range perms {
		if seen[p.Code] {
			t.Fatalf("duplicate permission code: %s", p.Code)
		}
		seen[p.Code] = true
		if !strings.Contains(p.Code, ".") || !strings.Contains(p.Code, ":") {
			t.Fatalf("permission %q must follow domain.resource:action format", p.Code)
		}
		if !iam.ValidPermission(p.Code) {
			t.Fatalf("iam.ValidPermission(%q) returned false", p.Code)
		}
		switch p.ScopeType {
		case iam.ScopePlatform:
			platformCount++
		case iam.ScopeEnvironment:
			envCount++
		default:
			t.Fatalf("unexpected scope type %q for permission %s", p.ScopeType, p.Code)
		}
	}
	if platformCount != 12 || envCount != 65 {
		t.Fatalf("expected 12 platform + 65 environment permissions, got %d + %d", platformCount, envCount)
	}
	if iam.ValidPermission("custom.fake:write") {
		t.Fatal("unknown permission must not validate")
	}

	roles := iam.BuiltinRoles()
	if len(roles) != 6 {
		t.Fatalf("expected 6 built-in roles, got %d", len(roles))
	}

	// platform_admin: all 12 system.*, ZERO environment permissions
	pa, ok := iam.BuiltinRoleByCode(iam.RolePlatformAdmin)
	if !ok || pa.ScopeType != iam.ScopePlatform || len(pa.Permissions) != 12 {
		t.Fatalf("unexpected platform_admin definition: %+v", pa)
	}
	for _, p := range pa.Permissions {
		if !strings.HasPrefix(p, "system.") {
			t.Fatalf("platform_admin must not hold non-system permission %s", p)
		}
	}

	// platform_auditor: read-only system permissions + oplog
	paud, ok := iam.BuiltinRoleByCode(iam.RolePlatformAuditor)
	if !ok || paud.ScopeType != iam.ScopePlatform {
		t.Fatalf("unexpected platform_auditor definition: %+v", paud)
	}
	for _, p := range paud.Permissions {
		if !strings.HasSuffix(p, ":read") {
			t.Fatalf("platform_auditor must only hold :read permissions, got %s", p)
		}
	}
	if !slices.Contains(paud.Permissions, iam.PermSystemOpLogRead) || slices.Contains(paud.Permissions, iam.PermSystemUserWrite) {
		t.Fatalf("unexpected platform_auditor permissions: %v", paud.Permissions)
	}

	// env_admin: all 65 environment permissions, ZERO platform permissions
	ea, ok := iam.BuiltinRoleByCode(iam.RoleEnvAdmin)
	if !ok || ea.ScopeType != iam.ScopeEnvironment || len(ea.Permissions) != 65 {
		t.Fatalf("unexpected env_admin definition: %+v", ea)
	}
	for _, p := range ea.Permissions {
		if strings.HasPrefix(p, "system.") {
			t.Fatalf("env_admin must not hold platform permission %s", p)
		}
	}

	// env_operator: verify exact exclusions per 方案 7.3
	eo, ok := iam.BuiltinRoleByCode(iam.RoleEnvOperator)
	if !ok || eo.ScopeType != iam.ScopeEnvironment {
		t.Fatalf("unexpected env_operator definition: %+v", eo)
	}
	operatorExcluded := []string{
		iam.PermEnvSettingsWrite,
		iam.PermEnvMemberWrite,
		iam.PermEnvPolicyWrite,
		iam.PermApprovalRequestDecide,
		iam.PermDeliveryParamReveal,
		iam.PermReleaseChangeAccept,
		iam.PermConfigItemReveal,
		iam.PermOpsScriptApprove,
		iam.PermNodeAgentWrite,
		iam.PermAuditLogRead,
	}
	for _, ex := range operatorExcluded {
		if iam.RoleCodeHasPermission(iam.RoleEnvOperator, ex) {
			t.Fatalf("env_operator must NOT hold %s", ex)
		}
	}
	for _, inc := range []string{
		iam.PermApprovalRequestCreate,
		iam.PermReleaseExecute,
		iam.PermOpsDispatchExecute,
		iam.PermOpsScriptWrite,
		iam.PermNodeServiceControl,
		iam.PermCMDBAssetWrite,
		iam.PermGatewayRuleWrite,
		iam.PermObserveAlertHandle,
	} {
		if !iam.RoleCodeHasPermission(iam.RoleEnvOperator, inc) {
			t.Fatalf("env_operator must hold %s", inc)
		}
	}

	// env_viewer vs env_auditor: audit.log:read separation
	if iam.RoleCodeHasPermission(iam.RoleEnvViewer, iam.PermAuditLogRead) {
		t.Fatal("env_viewer must NOT hold audit.log:read")
	}
	if !iam.RoleCodeHasPermission(iam.RoleEnvAuditor, iam.PermAuditLogRead) {
		t.Fatal("env_auditor MUST hold audit.log:read")
	}
	if iam.RoleCodeHasPermission(iam.RoleEnvAuditor, iam.PermReleaseExecute) || iam.RoleCodeHasPermission(iam.RoleEnvViewer, iam.PermOpsDispatchExecute) {
		t.Fatal("viewer/auditor roles must not hold write/execute permissions")
	}
}

func TestEnforceSeparationOfDuties(t *testing.T) {
	if err := iam.EnforceSeparationOfDuties(iam.PermApprovalRequestDecide, "user-1", "user-1"); err == nil {
		t.Fatal("expected separation of duties error for identical applicant and actor on approval decide")
	}
	if err := iam.EnforceSeparationOfDuties(iam.PermReleaseChangeAccept, " user-1 ", "user-1"); err == nil {
		t.Fatal("expected separation of duties error after trimming whitespace on change accept")
	}
	if err := iam.EnforceSeparationOfDuties(iam.PermApprovalRequestDecide, "user-2", "user-1"); err != nil {
		t.Fatalf("expected distinct reviewer to succeed, got %v", err)
	}
	if err := iam.EnforceSeparationOfDuties(iam.PermReleaseChangeAccept, "user-2", ""); err != nil {
		t.Fatalf("empty applicant should not block, got %v", err)
	}
	if err := iam.EnforceSeparationOfDuties(iam.PermReleaseExecute, "user-1", "user-1"); err != nil {
		t.Fatalf("non-SoD permission should not be blocked, got %v", err)
	}
}

func TestCanonicalNavigationAndPermissionComputation(t *testing.T) {
	defs := iam.CanonicalNavigationDefs()
	topCount, childCount := 0, 0
	for _, d := range defs {
		if utf8.RuneCountInString(d.DefaultName) != 4 {
			t.Fatalf("menu %s default name %q must be exactly 4 Chinese chars (DESIGN.md §2.3)", d.Key, d.DefaultName)
		}
		if d.ParentKey == "" {
			topCount++
		} else {
			childCount++
		}
	}
	if topCount != 12 || childCount != 42 {
		t.Fatalf("expected 12 top-level and 42 second-level menus, got %d and %d", topCount, childCount)
	}

	keySet := func(nodes []iam.NavigationNode) map[string]bool {
		out := map[string]bool{}
		for _, n := range nodes {
			out[n.Key] = true
			for _, c := range n.Children {
				out[c.Key] = true
			}
		}
		return out
	}

	// 1. platform_admin with zero environment permissions sees ONLY system management.
	paDef, _ := iam.BuiltinRoleByCode(iam.RolePlatformAdmin)
	paNav := keySet(iam.ComputeNavigation(paDef.Permissions, nil, "main", nil))
	if !paNav["system"] || !paNav["system.menus"] || !paNav["system.upgrade"] {
		t.Fatalf("platform_admin should see full system menu, got %v", paNav)
	}
	if paNav["overview"] || paNav["delivery"] || paNav["ops"] || paNav["audit"] {
		t.Fatalf("platform_admin without env bindings must not see env menus: %v", paNav)
	}

	// 2. platform_auditor sees read-only system submenus, not menus/upgrade.
	paudDef, _ := iam.BuiltinRoleByCode(iam.RolePlatformAuditor)
	paudNav := keySet(iam.ComputeNavigation(paudDef.Permissions, nil, "main", nil))
	if !paudNav["system"] || !paudNav["system.oplogs"] || paudNav["system.menus"] || paudNav["system.upgrade"] {
		t.Fatalf("unexpected platform_auditor nav: %v", paudNav)
	}

	// 3. env_viewer sees env read menus, NOT audit, NOT approvals, NOT ops execute items, NOT system.
	evDef, _ := iam.BuiltinRoleByCode(iam.RoleEnvViewer)
	evNav := keySet(iam.ComputeNavigation(nil, evDef.Permissions, "main", nil))
	if !evNav["overview"] || !evNav["delivery.projects"] || !evNav["ops.records"] {
		t.Fatalf("env_viewer missing read menus: %v", evNav)
	}
	if evNav["audit"] || evNav["approvals"] || evNav["ops.command"] || evNav["system"] {
		t.Fatalf("env_viewer saw forbidden menus: %v", evNav)
	}

	// 4. env_auditor adds audit menu over env_viewer.
	eaudDef, _ := iam.BuiltinRoleByCode(iam.RoleEnvAuditor)
	eaudNav := keySet(iam.ComputeNavigation(nil, eaudDef.Permissions, "main", nil))
	if !eaudNav["audit"] || eaudNav["ops.command"] || eaudNav["system"] {
		t.Fatalf("unexpected env_auditor nav: %v", eaudNav)
	}

	// 5. env_operator sees approvals and ops execute items, still NOT audit or system.
	eoDef, _ := iam.BuiltinRoleByCode(iam.RoleEnvOperator)
	eoNav := keySet(iam.ComputeNavigation(nil, eoDef.Permissions, "main", nil))
	if !eoNav["approvals"] || !eoNav["ops.dispatch"] || !eoNav["ops.command"] || eoNav["audit"] || eoNav["system"] {
		t.Fatalf("unexpected env_operator nav: %v", eoNav)
	}

	// 6. env_admin sees all 11 env menus including approvals & audit, still NOT system.
	eaDef, _ := iam.BuiltinRoleByCode(iam.RoleEnvAdmin)
	eaTree := iam.ComputeNavigation(nil, eaDef.Permissions, "main", nil)
	if len(eaTree) != 11 {
		t.Fatalf("expected 11 env top-level menus for env_admin, got %d", len(eaTree))
	}

	// 7. Overrides control displayName, enabled, showOrder only.
	overridden := iam.ComputeNavigation(nil, eaDef.Permissions, "main", map[string]iam.MenuOverride{
		"audit":    {DisplayName: "安全审计", Enabled: true, ShowOrder: 1},
		"overview": {DisplayName: "总览", Enabled: false, ShowOrder: 10},
	})
	if len(overridden) != 10 {
		t.Fatalf("expected disabled overview to be hidden, got %d groups", len(overridden))
	}
	if overridden[0].Key != "audit" || overridden[0].Name != "安全审计" {
		t.Fatalf("expected audit sorted first with renamed display name, got %+v", overridden[0])
	}

	// 8. Verify canonical route prefixes match DESIGN.md §2.8 (home/apps/api/monitor and /console/admin).
	wantPaths := map[string]string{
		"overview":            "/console/env/{env}/home",
		"deploy":              "/console/env/{env}/apps",
		"deploy.templates":    "/console/env/{env}/apps/templates",
		"gateway":             "/console/env/{env}/api",
		"gateway.routes":      "/console/env/{env}/api/routes",
		"observe":             "/console/env/{env}/monitor",
		"observe.checks":      "/console/env/{env}/monitor/checks",
		"system":              "/console/admin",
		"system.integrations": "/console/admin/integrations",
	}
	byKey := map[string]string{}
	for _, d := range defs {
		byKey[d.Key] = d.Path
		if strings.HasPrefix(d.Path, "/console/system") {
			t.Fatalf("menu %s must use /console/admin per DESIGN.md §2.8, got %s", d.Key, d.Path)
		}
	}
	for k, want := range wantPaths {
		if byKey[k] != want {
			t.Fatalf("menu %s path = %q, want %q", k, byKey[k], want)
		}
	}
}
