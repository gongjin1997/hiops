package region_test

import (
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/region"
	"hiops/internal/testkit/sampleproduct"
	"testing"
)

func TestReclassifyApplyMatchesPreviewPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID
	create := func(name, address string) host.HostAssetView {
		var n host.HostAssetView
		h.API("POST", base+"/hosts", map[string]string{"hostName": name, "address": address}, 201, &n)
		return n
	}
	get := func(id string) host.HostAssetView {
		var n host.HostAssetView
		h.API("GET", base+"/hosts/"+id, nil, 200, &n)
		return n
	}
	first := create("pending-1", "192.0.2.221")
	var corp, east struct{ ID string }
	h.API("POST", base+"/master-data", map[string]string{"name": "示例集团"}, 201, &corp)
	h.API("POST", base+"/master-data", map[string]string{"parentId": corp.ID, "name": "华东"}, 201, &east)
	h.API("POST", base+"/region-rules", map[string]any{"name": "待定", "hostnamePatterns": []string{"pending-*"}, "targetRegion": east.ID}, 201, nil)
	path := base + "/region-rules/reclassify"
	var shown region.ReclassifyReport
	h.API("POST", path, map[string]any{}, 200, &shown)
	if shown.UpdatedHosts != 1 {
		t.Fatal(shown)
	}
	second := create("new-node", "192.0.2.222")
	h.API("PUT", base+"/region-rules/"+shown.Items[0].MatchedRuleID, map[string]any{"name": "待定", "hostnamePatterns": []string{"pending-*", "new-*"}, "targetRegion": east.ID}, 200, nil)
	apply := func(id string, status int) {
		t.Helper()
		h.API("POST", path, map[string]any{"previewId": id}, status, nil)
	}
	apply(shown.PreviewID, 409)
	if get(first.ID).RegionID != "" || get(second.ID).RegionID != "" {
		t.Fatal("a stale preview wrote part of the batch")
	}
	var preview region.ReclassifyReport
	h.API("POST", path, map[string]any{}, 200, &preview)
	if preview.PreviewID == "" || preview.PreviewID == shown.PreviewID || preview.UpdatedHosts != 2 || len(preview.Items) != 2 {
		t.Fatal(preview)
	}
	h.API("POST", path, map[string]any{"previewId": preview.PreviewID, "includeManual": true}, 409, nil)
	h.API("PUT", base+"/hosts/"+second.ID, map[string]any{"revision": second.Revision, "description": "手工修改"}, 200, nil)
	apply(preview.PreviewID, 409)
	if get(first.ID).RegionID != "" || get(second.ID).RegionID != "" {
		t.Fatal("host revision changed, expected no writes")
	}
	var current region.ReclassifyReport
	h.API("POST", path, map[string]any{}, 200, &current)
	apply(current.PreviewID, 200)
	apply(current.PreviewID, 409)
	if n := get(first.ID); n.RegionID != east.ID || n.Revision != first.Revision+1 {
		t.Fatalf("confirmed write: %+v", n)
	}
	if n := get(second.ID); n.RegionID != east.ID || n.Revision != second.Revision+2 || n.Description != "手工修改" {
		t.Fatalf("second write: %+v", n)
	}
	var done region.ReclassifyReport
	h.API("POST", path, map[string]any{}, 200, &done)
	if done.PreviewID != "" || len(done.Items) != 0 || done.MatchedHosts != 2 {
		t.Fatalf("unchanged hosts returned: %+v", done)
	}
	var none region.ReclassifyReport
	h.API("POST", path, map[string]any{"hostIds": []string{}}, 200, &none)
	if none.TotalHosts != 0 {
		t.Fatal("empty selection must not target every host")
	}
	for _, bad := range []map[string]any{{"hostIds": nil}, {"previewId": ""}, {"previewId": nil}, {"includeManual": nil}} {
		h.API("POST", path, bad, 422, nil)
	}
}
