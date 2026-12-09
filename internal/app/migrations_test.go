package app

import (
	"context"
	"encoding/json"
	"hiops/internal/store"
	"os"
	"testing"
)

func TestMigrationsReplayAndFrozenRows(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	opts := Options{AdminPassword: "generated-integration-password"}
	if _, e := New(ctx, db, opts); e != nil {
		t.Fatal(e)
	}
	var a, b int
	if e := db.QueryRow("select count(*) from relay_schema_versions").Scan(&a); e != nil {
		t.Fatal(e)
	}
	if _, e := New(ctx, db, opts); e != nil {
		t.Fatal(e)
	}
	if e := db.QueryRow("select count(*) from relay_schema_versions").Scan(&b); e != nil || a != b || b < 10 {
		t.Fatalf("migration replay %d/%d %v", a, b, e)
	}
	if _, e := db.Exec("UPDATE audit_events SET target='rewrite' WHERE project_id='main'"); e == nil {
		t.Fatal("audit overwritten")
	}
	if _, e := db.Exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES('x','main','x','missing','test','x')"); e == nil {
		t.Fatal("unknown environment accepted")
	}
	if _, e := db.Exec("UPDATE relay_schema_versions SET checksum='wrong' WHERE version=1"); e != nil {
		t.Fatal(e)
	}
	if _, e := New(ctx, db, opts); e == nil {
		t.Fatal("mismatching schema hash accepted")
	}
}

func TestFreshInstallExcludesDemoAndRetiredMenus(t *testing.T) {
	db := environmentTestDB(t)
	if _, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword}); err != nil {
		t.Fatal(err)
	}
	var demoProjects, demoNodes, retiredMenus int
	var hasBootstrapKeys bool
	if err := db.QueryRow(`SELECT
 (SELECT count(*) FROM projects WHERE id='demo' OR name='演示环境'),
 (SELECT count(*) FROM nodes WHERE id='demo-local'),
 (SELECT count(*) FROM `+store.LegacyTablePrefix+`menu_item WHERE menu_item_id IN (103,220,291,349) OR url LIKE '%workspace%'),
 to_regclass('bootstrap_keys') IS NOT NULL`).Scan(&demoProjects, &demoNodes, &retiredMenus, &hasBootstrapKeys); err != nil {
		t.Fatal(err)
	}
	if demoProjects != 0 || demoNodes != 0 || retiredMenus != 0 || hasBootstrapKeys {
		t.Fatalf("fresh install leaked retired artifacts: demoProjects=%d demoNodes=%d retiredMenus=%d bootstrapKeys=%t",
			demoProjects, demoNodes, retiredMenus, hasBootstrapKeys)
	}
}

func TestBuiltInSeedDataIntegrity(t *testing.T) {
	db := environmentTestDB(t)
	if _, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword}); err != nil {
		t.Fatal(err)
	}

	// 1. Built-in menu & i18n tables must start empty (menus come from navigation definitions).
	var menuRows, menuI18nRows int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM `+store.LegacyTablePrefix+`menu_item), (SELECT count(*) FROM `+store.LegacyTablePrefix+`menu_i18n)`).Scan(&menuRows, &menuI18nRows); err != nil {
		t.Fatal(err)
	}
	if menuRows != 0 || menuI18nRows != 0 {
		t.Fatalf("fresh install must not seed menu tables: items=%d i18n=%d", menuRows, menuI18nRows)
	}

	// 2. Built-in dictionary: single config_dictionaries table only (legacy tables dropped), exact row count, unique codes, referential integrity, neutral labels, no retired product catalog.
	var oldPlatExists, oldDelivExists bool
	if err := db.QueryRow(`SELECT to_regclass('sys_data_dictionary_t') IS NOT NULL, to_regclass('legacy_deploy_config') IS NOT NULL`).Scan(&oldPlatExists, &oldDelivExists); err != nil {
		t.Fatal(err)
	}
	if oldPlatExists || oldDelivExists {
		t.Fatalf("legacy dictionary tables must be dropped after v112: sys_data_dictionary_t=%t legacy_deploy_config=%t", oldPlatExists, oldDelivExists)
	}
	dictRows, err := db.Query(`SELECT code, name, parent_code, coalesce(description,''), coalesce(ext_value1,'') FROM config_dictionaries WHERE namespace='platform' ORDER BY dic_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer dictRows.Close()
	type dictEntry struct {
		code, name, parent, desc, ext1 string
	}
	entries := map[string]dictEntry{}
	totalDict := 0
	for dictRows.Next() {
		var e dictEntry
		if err := dictRows.Scan(&e.code, &e.name, &e.parent, &e.desc, &e.ext1); err != nil {
			t.Fatal(err)
		}
		if _, dup := entries[e.code]; dup {
			t.Fatalf("duplicate dictionary code %q", e.code)
		}
		entries[e.code] = e
		totalDict++
	}
	if err := dictRows.Err(); err != nil {
		t.Fatal(err)
	}
	// 52 rows from dictionary.sql + 3 filePermission modes (0600, 0640, 0644) from basic Salt migration.
	if totalDict != 55 {
		t.Fatalf("expected 55 built-in dictionary rows, got %d", totalDict)
	}
	if _, hasRetiredGroup := entries["PROD_CONFIG"]; hasRetiredGroup {
		t.Fatal("retired product catalog group must not be seeded")
	}
	wantRoots := map[string]bool{
		"filePermission": true, "taskStatus": true, "task": true, "shellType": true,
		"serviceType": true, "instructionType": true, "scriptType": true, "hostStatus": true,
		"FileTypeWhiteListGroup": true,
	}
	for code, e := range entries {
		if e.parent == "0" {
			if !wantRoots[code] {
				t.Fatalf("unexpected built-in dictionary root %q (%q)", code, e.name)
			}
			continue
		}
		if _, ok := entries[e.parent]; !ok {
			t.Fatalf("dictionary code %q references missing parent %q", code, e.parent)
		}
	}
	if e := entries["0102"]; e.name != "执行通道异常" || e.desc != "执行通道异常" || e.ext1 != "channelErrorJob" {
		t.Fatalf("serviceType 0102 not neutralized: %+v", e)
	}
	if e := entries["0104"]; e.name != "执行超时" || e.desc != "执行通道超时" || e.ext1 != "timeOutJob" {
		t.Fatalf("serviceType 0104 not neutralized: %+v", e)
	}

	// 3. Built-in artifact path rules: single unified delivery_artifact_rulesets / delivery_artifact_rules tables
	// (legacy path_ruleset / path_rule tables dropped), one neutral example ruleset "通用交付" with 6 valid rules.
	var hasLegacySets, hasLegacyRules bool
	if err := db.QueryRow(`SELECT to_regclass('` + store.LegacyTablePrefix + `path_ruleset') IS NOT NULL, to_regclass('` + store.LegacyTablePrefix + `path_rule') IS NOT NULL`).Scan(&hasLegacySets, &hasLegacyRules); err != nil || hasLegacySets || hasLegacyRules {
		t.Fatalf("legacy artifact rule tables still exist: sets=%t rules=%t err=%v", hasLegacySets, hasLegacyRules, err)
	}
	setRows, err := db.Query(`SELECT id, name FROM delivery_artifact_rulesets ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer setRows.Close()
	sets := map[string]string{}
	for setRows.Next() {
		var id, name string
		if err := setRows.Scan(&id, &name); err != nil {
			t.Fatal(err)
		}
		if _, dup := sets[id]; dup {
			t.Fatalf("duplicate path ruleset key %q", id)
		}
		sets[id] = name
	}
	if err := setRows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(sets) != 1 || sets["general-delivery-default"] != "通用交付" {
		t.Fatalf("expected single neutral example ruleset, got %v", sets)
	}

	ruleRows, err := db.Query(`SELECT id, ruleset_id, name, coalesce(name_cn,''), coalesce(storage_rule,''), variables::text FROM delivery_artifact_rules ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer ruleRows.Close()
	ruleIDs := map[string]bool{}
	ruleNames := map[string]bool{}
	gotCN := map[string]bool{}
	for ruleRows.Next() {
		var id, rulesetID, name, nameCN, storeRule, varsRaw string
		if err := ruleRows.Scan(&id, &rulesetID, &name, &nameCN, &storeRule, &varsRaw); err != nil {
			t.Fatal(err)
		}
		if ruleIDs[id] {
			t.Fatalf("duplicate path rule id %q", id)
		}
		ruleIDs[id] = true
		if ruleNames[name] {
			t.Fatalf("duplicate path rule name %q", name)
		}
		ruleNames[name] = true
		if _, ok := sets[rulesetID]; !ok {
			t.Fatalf("path rule %q references missing ruleset %s", id, rulesetID)
		}
		if storeRule == "" {
			t.Fatalf("path rule %q has empty object store rule", id)
		}
		var vars []map[string]string
		if err := json.Unmarshal([]byte(varsRaw), &vars); err != nil || len(vars) == 0 {
			t.Fatalf("path rule %q has invalid variables %s: %v", id, varsRaw, err)
		}
		for _, v := range vars {
			if v["varname"] == "" || v["scope"] == "" || v["mapfield"] == "" {
				t.Fatalf("path rule %q variable incomplete: %v", id, v)
			}
		}
		gotCN[nameCN] = true
	}
	if err := ruleRows.Err(); err != nil {
		t.Fatal(err)
	}
	wantCN := []string{"镜像", "基础镜像", "交付清单", "部署模板", "部署包", "环境参数"}
	if len(ruleIDs) != len(wantCN) {
		t.Fatalf("expected %d built-in path rules, got %d (%v)", len(wantCN), len(ruleIDs), gotCN)
	}
	for _, label := range wantCN {
		if !gotCN[label] {
			t.Fatalf("missing built-in path rule %q in %v", label, gotCN)
		}
	}
}
