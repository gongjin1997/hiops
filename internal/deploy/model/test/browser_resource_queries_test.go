package model_test

import (
	"net/http"
	"testing"

	"hiops/internal/configcenter"

	"hiops/internal/deploy/contract"
)

func TestAppModelMetadataAndOrderQueries(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('dp_metaresource_t','item-a','{"appId":"owner","sourceParentId":"root","sourceType":"region","sourceName":"这里","sourceObj":{"data":"region-a"}}'),
('dp_metaresource_t','child-a','{"appId":"owner","sourceParentId":"item-a","sourceType":"zone"}'),
('dp_metaresource_t','child-hidden','{"appId":"foreign","sourceParentId":"item-a","sourceType":"zone"}'),
('dp_metaresource_t','item-hidden','{"appId":"foreign","sourceParentId":"root","sourceType":"region","sourceName":"foreign"}'),
('dp_metaresource_t','item-shared','{"appId":"foreign","isShare":"Y","sourceParentId":"root","sourceType":"region","sourceName":"共享"}');`); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	registerModelMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	path := contract.MetaSourcePrefix + "/queryMetaSrcByType"
	call("POST", path, "owner", `{}`, "201")
	out := call("POST", path, "owner", `{"parentId":"root","sourceType":"region"}`, "200")
	roots := contract.ObjectField(out, "data")
	if len(roots) != 2 || contract.ObjectField(roots, "item-a").Objects("childs")[0].String("sourceId") != "child-a" {
		t.Fatal(out)
	}
	out = call("POST", path, "owner", `{"parentId":"root","sourceVal":"region-a","queryAllFlage":true}`, "200")
	roots = contract.ObjectField(out, "data")
	if len(roots) != 1 || contract.ObjectField(contract.ObjectField(contract.ObjectField(roots, "item-a"), "childs"), "child-a") == nil {
		t.Fatal(out)
	}
}
