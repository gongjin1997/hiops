package masterdata_test

import (
	"net/http"
	"strings"
	"testing"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func TestMasterDataTreePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	base := env + "/master-data"
	create := func(parent, name, code string) (out masterdata.MasterDataItem) {
		t.Helper()
		h.API(http.MethodPost, base, map[string]any{"parentId": parent, "name": name, "code": code}, http.StatusCreated, &out)
		return out
	}
	refused := func(method, path string, body any, fields ...string) {
		t.Helper()
		status, raw := assettest.JSON(t, h, method, path, body)
		assettest.RequireFields(t, status, raw, nil, fields...)
	}
	status := func(method, path string, body any, want int) string {
		t.Helper()
		got, raw := assettest.JSON(t, h, method, path, body)
		if got != want {
			t.Fatalf("%s %s：HTTP %d，应为 %d：%s", method, path, got, want, raw)
		}
		return string(raw)
	}
	list := func() map[string]masterdata.MasterDataItem {
		t.Helper()
		var out masterdata.MasterDataList
		h.API(http.MethodGet, base, nil, http.StatusOK, &out)
		byID := map[string]masterdata.MasterDataItem{}
		for _, item := range out.Items {
			byID[item.ID] = item
		}
		return byID
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("新环境不该有基础数据：%+v", got)
	}

	// 层级由上级决定，安全域下面不能再建。
	corp := create("", "集团", "corp")
	east := create(corp.ID, "华东", "east")
	west := create(corp.ID, "华西", "")
	core := create(east.ID, "核心区", "core")
	westCore := create(west.ID, "核心区", "core")
	for _, item := range []struct{ got, want string }{{corp.Level, masterdata.Enterprise}, {east.Level, masterdata.Region}, {core.Level, masterdata.Zone}} {
		if item.got != item.want {
			t.Fatalf("层级 %q，应为 %q", item.got, item.want)
		}
	}
	refused(http.MethodPost, base, map[string]any{"parentId": core.ID, "name": "x"}, "parentId")
	refused(http.MethodPost, base, map[string]any{"parentId": "none", "name": "x"}, "parentId")
	refused(http.MethodPost, base, map[string]any{"name": " ", "code": "a\nb"}, "name", "code")
	refused(http.MethodPost, base, map[string]any{"parentId": corp.ID, "name": "华东"}, "name")
	refused(http.MethodPost, base, map[string]any{"parentId": corp.ID, "name": "华南", "code": "east"}, "code")
	refused(http.MethodPost, base, map[string]any{"name": "集团"}, "name")
	refused(http.MethodPut, base+"/"+west.ID, map[string]any{"name": "华东"}, "name")
	status(http.MethodPut, base+"/"+west.ID, map[string]any{"name": "华西", "parentId": ""}, http.StatusBadRequest)
	status(http.MethodPut, base+"/none", map[string]any{"name": "x"}, http.StatusNotFound)

	// 主机归到安全域，区域跟着走；改名后主机上看到新名称。
	var host struct {
		ID, RegionID, RegionName, SecurityZoneID, SecurityZoneName, EnterpriseID string
	}
	h.API(http.MethodPost, env+"/hosts", map[string]any{"hostName": "md-1", "address": "10.9.0.1", "securityZoneId": core.ID}, http.StatusCreated, &host)
	if host.RegionID != east.ID || host.SecurityZoneID != core.ID || host.EnterpriseID != corp.ID {
		t.Fatalf("主机归属不对：%+v", host)
	}
	var renamed masterdata.MasterDataItem
	h.API(http.MethodPut, base+"/"+east.ID, map[string]any{"name": "华东一区", "code": "east", "description": "机房"}, http.StatusOK, &renamed)
	if renamed.Name != "华东一区" || renamed.ParentID != corp.ID || renamed.HostCount != 1 || renamed.UpdatedBy == "" {
		t.Fatalf("改名结果不对：%+v", renamed)
	}
	h.API(http.MethodGet, env+"/hosts/"+host.ID, nil, http.StatusOK, &host)
	if host.RegionName != "华东一区" {
		t.Fatalf("主机上还是旧的区域名称：%q", host.RegionName)
	}

	// 区域规则的目标要对得上。
	rule := map[string]any{"name": "按网段", "cidrs": []string{"10.10.0.0/16"}, "targetRegion": "east", "targetSecurityZone": westCore.ID}
	refused(http.MethodPost, env+"/region-rules", rule, "targetSecurityZone")
	rule["targetSecurityZone"] = core.ID
	status(http.MethodPost, env+"/region-rules", rule, http.StatusCreated)

	got := list()
	if len(got) != 5 || got[corp.ID].HostCount != 1 || got[east.ID].HostCount != 1 || got[core.ID].HostCount != 1 || got[core.ID].RuleCount != 1 || got[east.ID].RuleCount != 1 || got[west.ID].HostCount != 0 {
		t.Fatalf("数量不对：%+v", got)
	}

	// 有下级、有主机、有规则的不能删，说清楚还有什么。
	for id, reasons := range map[string][]string{corp.ID: {"2 个下级", "1 台主机"}, core.ID: {"1 台主机", "1 条区域规则"}, west.ID: {"1 个下级"}} {
		body := status(http.MethodDelete, base+"/"+id, nil, http.StatusConflict)
		for _, reason := range reasons {
			if !strings.Contains(body, reason) {
				t.Errorf("没有说明 %s：%s", reason, body)
			}
		}
	}
	status(http.MethodDelete, base+"/"+westCore.ID, nil, http.StatusOK)
	status(http.MethodDelete, base+"/"+west.ID, nil, http.StatusOK)
	status(http.MethodDelete, base+"/"+west.ID, nil, http.StatusNotFound)
	var audits int
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'cmdb.master_data.%'`, h.EnvID).Scan(&audits); err != nil || audits != 8 {
		t.Fatalf("审计 %d 条，应为 8：%v", audits, err)
	}

	// 只读成员看得到，改不了；别的环境各是各的。
	reader := assettest.Member(t, h, "md-reader", "read")
	reader.API(http.MethodGet, base, nil, http.StatusOK, nil)
	reader.API(http.MethodPost, base, map[string]any{"name": "x"}, http.StatusForbidden, nil)
	reader.API(http.MethodDelete, base+"/"+corp.ID, nil, http.StatusForbidden, nil)
	other := assettest.Environment(t, h, "md-other")
	status(http.MethodDelete, "/api/v1/environments/"+other+"/master-data/"+core.ID, nil, http.StatusNotFound)
}

func TestFindAndNormalize(t *testing.T) {
	data := masterdata.Data{
		{ID: "c", Level: masterdata.Enterprise, Name: "集团"},
		{ID: "r1", ParentID: "c", Level: masterdata.Region, Name: "华东", Code: "east"},
		{ID: "r2", ParentID: "c", Level: masterdata.Region, Name: "华西"},
		{ID: "z1", ParentID: "r1", Level: masterdata.Zone, Name: "核心区"},
		{ID: "z2", ParentID: "r2", Level: masterdata.Zone, Name: "核心区"},
	}
	id := func(n *masterdata.Node) string {
		if n == nil {
			return ""
		}
		return n.ID
	}
	for _, tc := range []struct{ got, want string }{
		{id(data.Find(masterdata.Region, "r1")), "r1"}, {id(data.Find(masterdata.Region, " east ")), "r1"}, {id(data.Find(masterdata.Region, "华西")), "r2"},
		{id(data.Find(masterdata.Zone, "核心区")), ""}, {id(data.FindIn("r2", "核心区")), "z2"}, {id(data.Find(masterdata.Zone, "r1")), ""}, {id(data.Find(masterdata.Region, "")), ""},
	} {
		if tc.got != tc.want {
			t.Errorf("找到 %q，应为 %q", tc.got, tc.want)
		}
	}
	host := catalog.Doc{"security_area_id": "z2"}
	data.Normalize(host)
	if host.Str("region_id") != "r2" || host.Str("region_code") != "华西" || host.Str("enterprise_id") != "c" || host.Str("group_name") != "核心区" {
		t.Errorf("归属没有补全：%v", host)
	}
	if names := strings.Join(data.Names(masterdata.Zone), ","); names != "核心区" || data.Count(masterdata.Zone) != 2 {
		t.Errorf("名称 %q，数量 %d", names, data.Count(masterdata.Zone))
	}
}
