package platform

import (
	"context"
	"os"
	"testing"
)

func TestMigrationsReplayAndFrozenRows(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL")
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
 (SELECT count(*) FROM liveops_menu_item WHERE menu_item_id IN (103,220,291,349) OR url LIKE '%workspace%'),
 to_regclass('bootstrap_keys') IS NOT NULL`).Scan(&demoProjects, &demoNodes, &retiredMenus, &hasBootstrapKeys); err != nil {
		t.Fatal(err)
	}
	if demoProjects != 0 || demoNodes != 0 || retiredMenus != 0 || hasBootstrapKeys {
		t.Fatalf("fresh install leaked retired artifacts: demoProjects=%d demoNodes=%d retiredMenus=%d bootstrapKeys=%t",
			demoProjects, demoNodes, retiredMenus, hasBootstrapKeys)
	}
}
