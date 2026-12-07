package platform

import (
	"context"
	"os"
	"testing"

	"liveops/internal/legacysystem"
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

func TestRetireWorkspaceMenuFromInstalledSchema(t *testing.T) {
	db := environmentTestDB(t)
	if _, err := db.Exec(legacysystem.MenuSchema + systemNavigationSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO liveops_menu_item(name,url,parent_id,enabled,permission) SELECT '旧书签','/liveops/workspace/#changes',menu_item_id,0,'common.admin.operate'
 FROM liveops_menu_item WHERE url='workspace/';
 INSERT INTO liveops_menu_item(name,url,parent_id,enabled,permission) SELECT '受限子栏目','/limited',menu_item_id,1,'common.default.search'
 FROM liveops_menu_item WHERE name='旧书签';
 INSERT INTO liveops_menu_item(name,url,parent_id,enabled,permission) SELECT '自定义业务页','config/',menu_item_id,1,'common.default.search'
 FROM liveops_menu_item WHERE url='workspace/'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := db.Exec(retireWorkspaceMenuSchema); err != nil {
			t.Fatal(err)
		}
	}
	var retired, kept, promoted, restricted int
	err := db.QueryRow(`SELECT count(*) FILTER (WHERE url LIKE '%workspace%'),
 count(*) FILTER (WHERE url IN ('systemcfg/','appdeploy/','/systemcfg/environments')),
 count(*) FILTER (WHERE name='自定义业务页' AND parent_id IS NULL AND permission='common.default.search' AND enabled=1),
 count(*) FILTER (WHERE name='受限子栏目' AND parent_id IS NULL AND permission='common.admin.operate' AND enabled=0)
 FROM liveops_menu_item`).Scan(&retired, &kept, &promoted, &restricted)
	if err != nil || retired != 0 || kept != 3 || promoted != 1 || restricted != 1 {
		t.Fatalf("workspace migration: retired left %d, surviving entries %d, custom child %d, restricted child %d: %v", retired, kept, promoted, restricted, err)
	}
}
