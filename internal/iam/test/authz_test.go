package iam_test

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"hiops/internal/iam/menu"
	"hiops/internal/iam/perm"
)

func TestPermissionCatalogAndBuiltinRoles(t *testing.T) {
	perms := perm.AllPermissions()
	if len(perms) != 71 {
		t.Fatalf("expected 71 code-defined permissions, got %d", len(perms))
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
		if !perm.ValidPermission(p.Code) {
			t.Fatalf("iam.ValidPermission(%q) returned false", p.Code)
		}
		switch p.ScopeType {
		case perm.ScopePlatform:
			platformCount++
		case perm.ScopeEnvironment:
			envCount++
		default:
			t.Fatalf("unexpected scope type %q for permission %s", p.ScopeType, p.Code)
		}
	}
	if platformCount != 12 || envCount != 60 {
		t.Fatalf("expected 12 platform + 60 environment permissions, got %d + %d", platformCount, envCount)
	}
	if perm.ValidPermission("custom.fake:write") {
		t.Fatal("unknown permission must not validate")
	}

	roles := perm.BuiltinRoles()
	if len(roles) != 6 {
		t.Fatalf("expected 6 built-in roles, got %d", len(roles))
	}

	// platform_admin: all 12 system.*, ZERO environment permissions
	pa, ok := builtinRole(perm.RolePlatformAdmin)
	if !ok || pa.ScopeType != perm.ScopePlatform || len(pa.Permissions) != 12 {
		t.Fatalf("unexpected platform_admin definition: %+v", pa)
	}
	for _, p := range pa.Permissions {
		if !strings.HasPrefix(p, "system.") {
			t.Fatalf("platform_admin must not hold non-system permission %s", p)
		}
	}

	// platform_auditor: read-only system permissions + oplog
	paud, ok := builtinRole(perm.RolePlatformAuditor)
	if !ok || paud.ScopeType != perm.ScopePlatform {
		t.Fatalf("unexpected platform_auditor definition: %+v", paud)
	}
	for _, p := range paud.Permissions {
		if !strings.HasSuffix(p, ":read") {
			t.Fatalf("platform_auditor must only hold :read permissions, got %s", p)
		}
	}
	if !slices.Contains(paud.Permissions, perm.PermSystemOpLogRead) || slices.Contains(paud.Permissions, perm.PermSystemUserWrite) {
		t.Fatalf("unexpected platform_auditor permissions: %v", paud.Permissions)
	}

	// env_admin: all 60 environment permissions, ZERO platform permissions
	ea, ok := builtinRole(perm.RoleEnvAdmin)
	if !ok || ea.ScopeType != perm.ScopeEnvironment || len(ea.Permissions) != 60 {
		t.Fatalf("unexpected env_admin definition: %+v", ea)
	}
	for _, p := range ea.Permissions {
		if strings.HasPrefix(p, "system.") {
			t.Fatalf("env_admin must not hold platform permission %s", p)
		}
	}

	// env_operator: verify exact exclusions per 方案 7.3
	eo, ok := builtinRole(perm.RoleEnvOperator)
	if !ok || eo.ScopeType != perm.ScopeEnvironment {
		t.Fatalf("unexpected env_operator definition: %+v", eo)
	}
	operatorExcluded := []string{
		perm.PermEnvSettingsWrite,
		perm.PermEnvMemberWrite,
		perm.PermEnvPolicyWrite,
		perm.PermDeliveryParamReveal,
		perm.PermConfigItemReveal,
		perm.PermNodeAgentWrite,
		perm.PermAuditLogRead,
	}
	for _, ex := range operatorExcluded {
		if roleAllows(perm.RoleEnvOperator, ex) {
			t.Fatalf("env_operator must NOT hold %s", ex)
		}
	}
	for _, inc := range []string{
		perm.PermReleaseExecute,
		perm.PermOpsDispatchExecute,
		perm.PermOpsScriptWrite,
		perm.PermNodeServiceControl,
		perm.PermCMDBAssetWrite,
		perm.PermGatewayRuleWrite,
		perm.PermObserveAlertHandle,
	} {
		if !roleAllows(perm.RoleEnvOperator, inc) {
			t.Fatalf("env_operator must hold %s", inc)
		}
	}

	// env_viewer vs env_auditor: audit.log:read separation
	if roleAllows(perm.RoleEnvViewer, perm.PermAuditLogRead) {
		t.Fatal("env_viewer must NOT hold audit.log:read")
	}
	if !roleAllows(perm.RoleEnvAuditor, perm.PermAuditLogRead) {
		t.Fatal("env_auditor MUST hold audit.log:read")
	}
	if roleAllows(perm.RoleEnvAuditor, perm.PermReleaseExecute) || roleAllows(perm.RoleEnvViewer, perm.PermOpsDispatchExecute) {
		t.Fatal("viewer/auditor roles must not hold write/execute permissions")
	}
}

func TestCanonicalNavigationAndPermissionComputation(t *testing.T) {
	defs := menu.CanonicalNavigationDefs()
	topCount, childCount := 0, 0
	for _, d := range defs {
		if utf8.RuneCountInString(d.DefaultName) != 4 {
			t.Fatalf("menu %s default name %q must be exactly 4 Chinese chars (DESIGN.md「导航」)", d.Key, d.DefaultName)
		}
		if d.ParentKey == "" {
			topCount++
		} else {
			childCount++
		}
	}
	if topCount != 11 || childCount != 44 {
		t.Fatalf("expected 11 top-level and 44 second-level menus, got %d and %d", topCount, childCount)
	}

	keySet := func(nodes []menu.NavigationNode) map[string]bool {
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
	paDef, _ := builtinRole(perm.RolePlatformAdmin)
	paNav := keySet(menu.ComputeNavigation(paDef.Permissions, nil, "main", nil))
	if !paNav["system"] || !paNav["system.menus"] || !paNav["system.upgrade"] {
		t.Fatalf("platform_admin should see full system menu, got %v", paNav)
	}
	if paNav["overview"] || paNav["delivery"] || paNav["ops"] || paNav["audit"] {
		t.Fatalf("platform_admin without env bindings must not see env menus: %v", paNav)
	}

	// 2. platform_auditor sees read-only system submenus, not menus/upgrade.
	paudDef, _ := builtinRole(perm.RolePlatformAuditor)
	paudNav := keySet(menu.ComputeNavigation(paudDef.Permissions, nil, "main", nil))
	if !paudNav["system"] || !paudNav["system.oplogs"] || paudNav["system.menus"] || paudNav["system.upgrade"] {
		t.Fatalf("unexpected platform_auditor nav: %v", paudNav)
	}

	// 3. env_viewer sees env read menus, NOT audit, NOT approvals, NOT ops execute items, NOT system.
	evDef, _ := builtinRole(perm.RoleEnvViewer)
	evNav := keySet(menu.ComputeNavigation(nil, evDef.Permissions, "main", nil))
	if !evNav["overview"] || !evNav["delivery.projects"] || !evNav["delivery.versions"] || !evNav["ops.records"] {
		t.Fatalf("env_viewer missing read menus: %v", evNav)
	}
	if evNav["audit"] || evNav["approvals"] || evNav["ops.command"] || evNav["system"] {
		t.Fatalf("env_viewer saw forbidden menus: %v", evNav)
	}

	// 4. env_auditor adds audit menu over env_viewer.
	eaudDef, _ := builtinRole(perm.RoleEnvAuditor)
	eaudNav := keySet(menu.ComputeNavigation(nil, eaudDef.Permissions, "main", nil))
	if !eaudNav["audit"] || eaudNav["ops.command"] || eaudNav["system"] {
		t.Fatalf("unexpected env_auditor nav: %v", eaudNav)
	}

	// 5. env_operator sees ops execute items, still NOT approvals, audit or system.
	eoDef, _ := builtinRole(perm.RoleEnvOperator)
	eoNav := keySet(menu.ComputeNavigation(nil, eoDef.Permissions, "main", nil))
	if eoNav["approvals"] || !eoNav["ops.dispatch"] || !eoNav["ops.command"] || eoNav["audit"] || eoNav["system"] {
		t.Fatalf("unexpected env_operator nav: %v", eoNav)
	}

	// 6. env_admin sees all 10 env menus including audit, still NOT approvals or system.
	eaDef, _ := builtinRole(perm.RoleEnvAdmin)
	eaTree := menu.ComputeNavigation(nil, eaDef.Permissions, "main", nil)
	if len(eaTree) != 10 {
		t.Fatalf("expected 10 env top-level menus for env_admin, got %d", len(eaTree))
	}

	// 7. Overrides control displayName, enabled, showOrder only.
	overridden := menu.ComputeNavigation(nil, eaDef.Permissions, "main", map[string]menu.MenuOverride{
		"audit":    {DisplayName: "安全审计", Enabled: true, ShowOrder: 1},
		"overview": {DisplayName: "总览", Enabled: false, ShowOrder: 10},
	})
	if len(overridden) != 9 {
		t.Fatalf("expected disabled overview to be hidden, got %d groups", len(overridden))
	}
	if overridden[0].Key != "audit" || overridden[0].Name != "安全审计" {
		t.Fatalf("expected audit sorted first with renamed display name, got %+v", overridden[0])
	}

	// 8. Verify canonical route prefixes match DESIGN.md「地址」 (home/apps/api/monitor and /console/admin).
	wantPaths := map[string]string{
		"overview":            "/console/env/{env}/home",
		"deploy":              "/console/env/{env}/apps",
		"deploy.templates":    "/console/env/{env}/apps/templates",
		"gateway":             "/console/env/{env}/api",
		"gateway.routes":      "/console/env/{env}/api/routes",
		"gateway.upstreams":   "/console/env/{env}/api/upstreams",
		"observe":             "/console/env/{env}/monitor",
		"observe.checks":      "/console/env/{env}/monitor/checks",
		"system":              "/console/admin",
		"system.integrations": "/console/admin/integrations",
	}
	byKey := map[string]string{}
	for _, d := range defs {
		byKey[d.Key] = d.Path
		if strings.HasPrefix(d.Path, "/console/system") {
			t.Fatalf("menu %s must use /console/admin per DESIGN.md「地址」, got %s", d.Key, d.Path)
		}
	}
	for k, want := range wantPaths {
		if byKey[k] != want {
			t.Fatalf("menu %s path = %q, want %q", k, byKey[k], want)
		}
	}
}

func builtinRole(code string) (perm.BuiltinRoleDefinition, bool) {
	for _, r := range perm.BuiltinRoles() {
		if r.Code == code {
			return r, true
		}
	}
	return perm.BuiltinRoleDefinition{}, false
}

func roleAllows(code, permission string) bool {
	r, _ := builtinRole(code)
	return slices.Contains(r.Permissions, permission)
}
