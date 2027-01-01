package iam_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"hiops/internal/iam/menu"
	"hiops/internal/iam/perm"
)

func TestPermissionCatalogAndMemberLevels(t *testing.T) {
	perms := perm.AllPermissions()
	seen := map[string]bool{}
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
		level, ok := perm.LevelOf(p.Code)
		if !ok || level == perm.LevelNone {
			t.Fatalf("permission %q missing from LevelOf mapping", p.Code)
		}
		scope := perm.ScopeEnvironment
		if level == perm.LevelPlatform {
			scope = perm.ScopePlatform
		}
		if p.ScopeType != scope || strings.HasPrefix(p.Code, "system.") != (scope == perm.ScopePlatform) {
			t.Fatalf("permission %q at level %v must use %s scope", p.Code, level, scope)
		}
		if level == perm.LevelRead && !strings.HasSuffix(p.Code, ":read") {
			t.Fatalf("read must only hold :read permissions, got %s", p.Code)
		}
	}
	if perm.ValidPermission("custom.fake:write") {
		t.Fatal("unknown permission must not validate")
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
	if topCount != 10 || childCount != 38 {
		t.Fatalf("expected 10 top-level and 38 second-level menus, got %d and %d", topCount, childCount)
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

	// 1. The platform permissions alone open ONLY system management.
	platform := keySet(menu.ComputeNavigation(perm.PlatformPermissions(), nil, "main", nil))
	if !platform["system"] || !platform["system.menus"] || !platform["system.upgrade"] {
		t.Fatalf("platform administrator should see the full system menu, got %v", platform)
	}
	if platform["overview"] || platform["delivery"] || platform["ops"] || platform["audit"] {
		t.Fatalf("platform permissions must not open env menus: %v", platform)
	}
	levelNav := func(level perm.Level) map[string]bool {
		return keySet(menu.ComputeNavigation(nil, perm.EnvPermissionsForLevel(level), "main", nil))
	}

	// 2. read sees env read menus, NOT audit, NOT approvals, NOT ops execute items, NOT system.
	read := levelNav(perm.LevelRead)
	if !read["overview"] || !read["delivery.projects"] || !read["delivery.versions"] || !read["ops.records"] ||
		!read["deploy.records"] || !read["deploy.workflows"] || !read["deploy.templates"] || !read["config.files"] {
		t.Fatalf("read is missing read menus: %v", read)
	}
	if read["deploy.rungroups"] || read["deploy.components"] || read["deploy.schedules"] || read["audit"] || read["approvals"] || read["ops.command"] || read["system"] {
		t.Fatalf("read saw forbidden menus: %v", read)
	}

	// 3. operate sees ops execute items, still NOT approvals, audit or system.
	operate := levelNav(perm.LevelOperate)
	if operate["approvals"] || !operate["ops.dispatch"] || !operate["ops.command"] || operate["audit"] || operate["system"] {
		t.Fatalf("unexpected operate nav: %v", operate)
	}

	// 4. manage sees all 9 env menus including audit, still NOT approvals or system.
	manage := perm.EnvPermissionsForLevel(perm.LevelManage)
	tree := menu.ComputeNavigation(nil, manage, "main", nil)
	if len(tree) != 9 || !keySet(tree)["audit"] {
		t.Fatalf("expected 9 env top-level menus for manage, got %d", len(tree))
	}

	// 5. Overrides control displayName, enabled, showOrder only.
	overridden := menu.ComputeNavigation(nil, manage, "main", map[string]menu.MenuOverride{
		"audit":    {DisplayName: "安全审计", Enabled: true, ShowOrder: 1},
		"overview": {DisplayName: "总览", Enabled: false, ShowOrder: 10},
	})
	if len(overridden) != len(tree)-1 {
		t.Fatalf("expected disabled overview to be hidden, got %d groups", len(overridden))
	}
	if overridden[0].Key != "audit" || overridden[0].Name != "安全审计" {
		t.Fatalf("expected audit sorted first with renamed display name, got %+v", overridden[0])
	}

	// 6. Verify canonical route prefixes match DESIGN.md「地址」 (home/apps/api/monitor and /console/admin).
	wantPaths := map[string]string{
		"overview":            "/console/env/{env}/home",
		"deploy":              "/console/env/{env}/apps",
		"deploy.templates":    "/console/env/{env}/apps/templates",
		"deploy.records":      "/console/env/{env}/apps/records",
		"deploy.workflows":    "/console/env/{env}/apps/workflows",
		"config.manifests":    "/console/env/{env}/config/manifests",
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
