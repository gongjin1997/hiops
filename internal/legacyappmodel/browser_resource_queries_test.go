package legacyappmodel

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"liveops/internal/legacyconfigcenter"
)

func TestAppModelMetadataAndOrderQueries(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(legacyconfigcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('dp_metaresource_t','item-a','{"appId":"owner","sourceParentId":"root","sourceType":"region","sourceName":"这里","sourceObj":{"data":"region-a"}}'),
('dp_metaresource_t','child-a','{"appId":"owner","sourceParentId":"item-a","sourceType":"zone"}'),
('dp_metaresource_t','child-hidden','{"appId":"foreign","sourceParentId":"item-a","sourceType":"zone"}'),
('dp_metaresource_t','item-hidden','{"appId":"foreign","sourceParentId":"root","sourceType":"region","sourceName":"foreign"}'),
('dp_metaresource_t','item-shared','{"appId":"foreign","isShare":"Y","sourceParentId":"root","sourceType":"region","sourceName":"共享"}');
INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_subscription_t','data-a','{"serviceProjectId":"owner","orderId":"order-a","subId":"sub-a","privateAttrs":{"secret":"not-returned"}}'),
('op_subscription_t','data-b','{"appId":"foreign","serviceProjectId":"owner","orderId":"order-a","subId":"sub-a"}'),
('op_subscription_t','data-c','{"appId":"owner","orderId":"order-b","subId":"sub-b"}');`); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	path := MetaSourcePrefix + "/queryMetaSrcByType"
	call("POST", path, "owner", `{}`, "201")
	out := call("POST", path, "owner", `{"parentId":"root","sourceType":"region"}`, "200")
	roots := objectField(out, "data")
	if len(roots) != 2 || objectField(roots, "item-a").objects("childs")[0].string("sourceId") != "child-a" {
		t.Fatal(out)
	}
	out = call("POST", path, "owner", `{"parentId":"root","sourceVal":"region-a","queryAllFlage":true}`, "200")
	roots = objectField(out, "data")
	if len(roots) != 1 || objectField(objectField(objectField(roots, "item-a"), "childs"), "child-a") == nil {
		t.Fatal(out)
	}
	out = call("POST", MetaSourcePrefix+"/queryOpSubs", "owner", `{"subId":"sub-a","pageNum":1,"pageSize":1}`, "200")
	list := out.objects("data")
	if out["total"] != float64(1) || len(list) != 1 || list[0].string("dataId") != "data-a" || strings.Contains(fmt.Sprint(out), "not-returned") {
		t.Fatal(out)
	}
}
