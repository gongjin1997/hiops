package platform

import (
	"database/sql"
	"testing"

	"liveops/internal/legacysystem"
)

func TestServiceModelNavigationPreservesCustomModules(t *testing.T) {
	db := environmentTestDB(t)
	if _, err := db.Exec(legacysystem.MenuSchema); err != nil {
		t.Fatal(err)
	}
	apply := func() {
		t.Helper()
		if _, err := db.Exec(legacysystem.ServiceModelNavigationSchema); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	var id, count int
	if err := db.QueryRow("SELECT menu_item_id FROM liveops_menu_item WHERE url='liveopsIac/' AND parent_id IS NULL AND enabled=1").Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"/homePage", "/config/envConfig", "/config/serviceConfig", "/appmodel/metaModel", "/appmodel/modelList", "/appmodel/modelLogs"} {
		if err := db.QueryRow("SELECT count(*) FROM liveops_menu_item WHERE parent_id=$1 AND url=$2 AND enabled=1 AND permission='common.default.search'", id, route).Scan(&count); err != nil || count != 1 {
			t.Fatal("missing or ambiguous page", route, count, err)
		}
	}
	// A site can rename the module, change its URL spelling, restrict it,
	// and choose exactly which children appear in its own dictionary.
	if _, err := db.Exec("DELETE FROM liveops_menu_item WHERE parent_id=$1 AND url='/config/serviceConfig'", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE liveops_menu_item SET name='本站模型',url='/liveops/liveopsIac/index.html?view=custom#/homePage',
  i18n_key=NULL,permission='custom.model',enabled=0,show_order=78,last_updated_by='custom-editor' WHERE menu_item_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	apply()
	if err := db.QueryRow(`SELECT count(*) FROM liveops_menu_item WHERE parent_id=$1`, id).Scan(&count); err != nil || count != 5 {
		t.Fatal("site menu was repopulated", count, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM liveops_menu_item WHERE menu_item_id=$1 AND name='本站模型' AND enabled=0 AND permission='custom.model' AND show_order=78", id).Scan(&count); err != nil || count != 1 {
		t.Fatal("site module changed", err)
	}
	if err := db.QueryRow("SELECT menu_item_id FROM liveops_menu_item WHERE url='liveopsIac/' AND parent_id IS NULL").Scan(&count); err != sql.ErrNoRows {
		t.Fatal("site module was shadowed by a new root", err)
	}
}
