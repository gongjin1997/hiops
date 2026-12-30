package version_test

import (
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

// D-17: a disabled version leaves the picker for new projects and is refused
// as a new project's target; enabling it again restores both.
func TestD17VersionDisablePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,name,status,manifest_sha256)
 VALUES('d17-old','sample','0.1.0','old','ready','x'),('d17-new','sample','0.2.0','new','ready','x');
 INSERT INTO delivery_version_services(id,version_id,service_name,position,template_ref)
 VALUES('d17-service','d17-old','api',1,'tpl')`)
	inPicker := func(id string) bool {
		var p version.ProductVersionCandidates
		h.API(http.MethodGet, pickerURL(h.EnvID), nil, http.StatusOK, &p)
		for _, it := range p.Items {
			if it.ID == id {
				return true
			}
		}
		return false
	}
	if !inPicker("d17-old") {
		t.Fatal("version should be offered before it is disabled")
	}
	var item version.ProductVersionListItem
	h.API(http.MethodPut, "/api/v1/system/product-versions/d17-old/disabled", map[string]any{"disabled": true}, http.StatusOK, &item)
	if item.DisabledAt == nil || item.ID != "d17-old" {
		t.Fatalf("disable answer %+v", item)
	}
	if inPicker("d17-old") || !inPicker("d17-new") {
		t.Fatal("only the disabled version leaves the picker")
	}
	var list version.ProductVersionList
	h.API(http.MethodGet, "/api/v1/system/product-versions", nil, http.StatusOK, &list)
	seen := false
	for _, it := range list.Items {
		if it.ID == "d17-old" {
			seen = it.DisabledAt != nil
			if !reflect.DeepEqual(item, it) || item.ServiceCount != 1 {
				t.Errorf("disabled response does not match list: got %+v want %+v", item, it)
			}
		}
	}
	if !seen {
		t.Fatal("the version library still lists a disabled version and marks it")
	}
	res := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "d17", "product": "sample", "scenario": "deploy", "targetVersionId": "d17-old",
	}, nil)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "已停用") {
		t.Fatalf("new project on a disabled version: %d %s", res.StatusCode, raw)
	}
	const path = "/api/v1/system/product-versions/d17-old/disabled"
	for _, body := range []map[string]any{{}, {"disabled": nil}} {
		h.API(http.MethodPut, path, body, http.StatusUnprocessableEntity, nil)
	}
	var again version.ProductVersionListItem
	h.API(http.MethodPut, path, map[string]any{"disabled": true}, http.StatusOK, &again)
	if !reflect.DeepEqual(item, again) || inPicker(item.ID) {
		t.Fatalf("repeated disable changed metadata: %+v -> %+v", item, again)
	}
	item = version.ProductVersionListItem{}
	h.API(http.MethodPut, "/api/v1/system/product-versions/d17-old/disabled", map[string]any{"disabled": false}, http.StatusOK, &item)
	if item.DisabledAt != nil || !inPicker("d17-old") || item.ManifestSHA256 != "x" || item.ServiceCount != 1 || item.CreatedAt.IsZero() {
		t.Fatal("enabling puts the version back")
	}
	h.API(http.MethodPut, "/api/v1/system/product-versions/missing/disabled", map[string]any{"disabled": true}, http.StatusNotFound, nil)
}
