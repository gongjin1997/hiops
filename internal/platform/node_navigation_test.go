package platform

import (
	"database/sql"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"liveops/internal/legacysystem"
)

func TestNodeNavigationMigration(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL")
	}
	const member = "common.default.search"
	const agent = "/nodemanage/agent"
	const router = "/nodemanage/router"
	const plugin = "/nodemanage/pluginModel"
	tests := []struct {
		name, setup          string
		enableRoot           bool
		keepMQTT, keepPlugin bool
		hidePlugin           bool
		added                map[string]string
	}{
		{
			name:       "untouched installation",
			enableRoot: true,
			added:      map[string]string{agent: member, router: member},
		},
		{
			name:  "administrator saved the disabled flag",
			setup: `UPDATE liveops_menu_item SET last_updated_by='local-admin',last_updated_date=now() WHERE menu_item_id=339`,
			added: map[string]string{agent: member, router: member},
		},
		{
			name: "renamed restricted root with custom entries",
			setup: `UPDATE liveops_menu_item SET enabled=1,name='节点业务',show_order=9,permission='nodes.observe',
			 last_updated_by='local-admin',last_updated_date=now() WHERE menu_item_id=339;
			 UPDATE liveops_menu_item SET enabled=0,name='旧插件书签',show_order=17,permission='nodes.admin',
			 last_updated_by='local-admin',last_updated_date=now() WHERE menu_item_id=345;
			 UPDATE liveops_menu_item SET name='自定义网络',url='/nodemanage/network',show_order=15
			 WHERE menu_item_id=349;
			 INSERT INTO liveops_menu_item(menu_item_id,name,url,parent_id,permission,enabled,show_order) VALUES
			 (1300,'维护分组',NULL,339,'nodes.observe',1,6),
			 (1301,'已停用的代理','/liveops/nodemanage/#/nodemanage/agent?mode=local',1300,'nodes.observe',0,8)`,
			keepMQTT:   true,
			keepPlugin: true,
			added:      map[string]string{router: "nodes.observe"},
		},
		{
			name: "custom replacement root",
			setup: `INSERT INTO liveops_menu_item(menu_item_id,name,url,permission,enabled,show_order) VALUES
			 (1300,'自有节点栏目','/liveops/nodemanage/?source=custom','nodes.observe',1,16)`,
		},
		{
			name: "custom replacement root was disabled",
			setup: `INSERT INTO liveops_menu_item(menu_item_id,name,url,permission,enabled,show_order) VALUES
			 (1300,'已停用节点栏目','./nodemanage/index.html','nodes.observe',0,16)`,
		},
		{
			name:  "deleted root",
			setup: `DELETE FROM liveops_menu_item WHERE menu_item_id=339`,
		},
		{
			name: "existing plugin column controls visibility",
			setup: `INSERT INTO liveops_menu_item(menu_item_id,name,url,parent_id,permission,enabled,show_order) VALUES
			  (1300,'维护分组',NULL,339,'nodes.observe',1,6),
			  (1301,'仅内部插件','/nodemanage/pluginModel',1300,'nodes.admin',0,17)`,
			enableRoot: true,
			hidePlugin: true,
			added:      map[string]string{agent: member, router: member},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := freshIntegrationDB(t, dsn)
			if _, err := db.ExecContext(t.Context(), legacysystem.MenuSchema+"\n"+tc.setup); err != nil {
				t.Fatal(err)
			}
			want := snapshotNodeMenus(t, db)
			if tc.enableRoot {
				want[339]["enabled"] = float64(1)
			}
			want[220]["enabled"] = float64(0)
			if !tc.keepMQTT {
				want[349]["enabled"] = float64(0)
			}
			if !tc.keepPlugin {
				want[345]["url"] = plugin
			}
			if tc.hidePlugin {
				want[345]["enabled"] = float64(0)
			}
			migrate := func() {
				t.Helper()
				tx, err := db.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if _, err := tx.ExecContext(t.Context(), legacysystem.NodeNavigationSchema); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}
			migrate()
			result := snapshotNodeMenus(t, db)
			for id, row := range want {
				if !reflect.DeepEqual(result[id], row) {
					t.Errorf("existing column %d changed: got %v, want %v", id, result[id], row)
				}
			}
			added := map[string]int{}
			for id, row := range result {
				if want[id] != nil {
					continue
				}
				page, _ := row["url"].(string)
				permission, ok := tc.added[page]
				if !ok || row["parent_id"] != float64(339) || row["enabled"] != float64(1) || row["permission"] != permission {
					t.Errorf("unexpected added column %d: %v", id, row)
				}
				added[page]++
			}
			for page := range tc.added {
				if added[page] != 1 {
					t.Errorf("added %d columns for %s, want 1", added[page], page)
				}
			}
			migrate()
			if !reflect.DeepEqual(snapshotNodeMenus(t, db), result) {
				t.Fatal("replaying the migration changed existing columns")
			}
		})
	}
}

func snapshotNodeMenus(t *testing.T, db *sql.DB) map[int]map[string]any {
	t.Helper()
	var raw []byte
	if err := db.QueryRowContext(t.Context(), "SELECT jsonb_object_agg(menu_item_id,to_jsonb(m)) FROM liveops_menu_item m").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	rows := map[int]map[string]any{}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}
