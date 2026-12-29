package region_test

import (
	"net/http"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/host"
	"hiops/internal/cmdb/masterdata"
	"hiops/internal/cmdb/region"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func TestMatchHostname(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		want          bool
	}{
		{"web-*", "WEB-01", true}, {"*", "", true}, {"db-??", "db-01", true}, {"db-??", "db-1", false}, {"*-prod-*", "app-prod-01", true},
		{"*a*b", "xaab", true}, {"web", "web-1", false}, {"", "x", false}, {"网关*", "网关一", true},
	} {
		if got := region.MatchHostname(tc.pattern, tc.name); got != tc.want {
			t.Errorf("%q 对 %q 得到 %v", tc.pattern, tc.name, got)
		}
	}
}

type setup struct {
	*testing.T
	*sampleproduct.ClusterHarness
	env string
}

func (s setup) place(parent, name string) string {
	s.Helper()
	var out masterdata.MasterDataItem
	s.API(http.MethodPost, s.env+"/master-data", map[string]any{"parentId": parent, "name": name}, http.StatusCreated, &out)
	return out.ID
}

func (s setup) host(name, address string, more map[string]any) (out host.HostAssetView) {
	s.Helper()
	body := map[string]any{"hostName": name, "address": address, "lifecycleStatus": "active"}
	for key, value := range more {
		body[key] = value
	}
	s.API(http.MethodPost, s.env+"/hosts", body, http.StatusCreated, &out)
	return out
}

func (s setup) get(id string) (out host.HostAssetView) {
	s.Helper()
	s.API(http.MethodGet, s.env+"/hosts/"+id, nil, http.StatusOK, &out)
	return out
}

func (s setup) rule(name string, priority int, more map[string]any) (out region.RegionRule) {
	s.Helper()
	body := map[string]any{"name": name, "priority": priority, "enabled": true}
	for key, value := range more {
		body[key] = value
	}
	s.API(http.MethodPost, s.env+"/region-rules", body, http.StatusCreated, &out)
	return out
}

// 规则的增删改查：填错的一次报全，要归到的地方必须存在，只给安全域时补上区域。
func TestRegionRulesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := setup{t, h, "/api/v1/environments/" + h.EnvID}
	base := s.env + "/region-rules"
	corp := s.place("", "集团")
	east, west := s.place(corp, "华东"), s.place(corp, "华西")
	core := s.place(east, "核心区")

	low := s.rule("默认", 200, map[string]any{"cidrs": []string{" 10.1.2.3/16 ", ""}, "securityZoneId": core})
	if len(low.CIDRs) != 1 || low.CIDRs[0] != "10.1.0.0/16" || low.RegionID != east || low.SecurityZoneID != core || low.HostnamePatterns == nil || low.UpdatedBy == "" {
		t.Fatalf("保存的规则不对：%+v", low)
	}
	high := s.rule("网关", 10, map[string]any{"hostnamePatterns": []string{"gw-*"}, "labels": map[string]string{"用途": "网关"}, "regionId": west})
	var list region.RegionRuleList
	h.API(http.MethodGet, base, nil, http.StatusOK, &list)
	if len(list.Items) != 2 || list.Items[0].ID != high.ID {
		t.Fatalf("没有按匹配顺序列出：%+v", list.Items)
	}

	assettest.Refuse(t, h, http.MethodPost, base, map[string]any{"name": " ", "priority": 0, "enabled": true, "cidrs": []string{"10.0.0.0/8", "", "10.0.0.0"}, "labels": map[string]string{"a": ""}},
		http.StatusUnprocessableEntity, `"name"`, `"priority"`, `"cidrs[2]"`, "第 3 项网段格式不对", `"labels"`, `"regionId"`)
	assettest.Refuse(t, h, http.MethodPost, base, map[string]any{"name": "空", "priority": 1, "enabled": true, "regionId": east}, http.StatusUnprocessableEntity, "至少填一项")
	valid := map[string]any{"name": "x", "priority": 1, "enabled": true, "hostnamePatterns": []string{"x"}}
	for field, target := range map[string]map[string]any{
		"securityZoneId": {"regionId": west, "securityZoneId": core}, "regionId": {"regionId": core}, "topologyNodeId": {"topologyNodeId": "none"},
	} {
		body := map[string]any{}
		for _, part := range []map[string]any{valid, target} {
			for key, value := range part {
				body[key] = value
			}
		}
		assettest.Refuse(t, h, http.MethodPost, base, body, http.StatusUnprocessableEntity, `"`+field+`"`)
	}
	valid["regionId"], valid["projectId"] = east, h.EnvID
	assettest.Refuse(t, h, http.MethodPost, base, valid, http.StatusBadRequest)
	delete(valid, "projectId")
	assettest.Refuse(t, h, http.MethodPut, base+"/none", valid, http.StatusNotFound)

	valid["enabled"] = false
	var saved region.RegionRule
	h.API(http.MethodPut, base+"/"+high.ID, valid, http.StatusOK, &saved)
	if saved.Enabled || saved.Name != "x" || len(saved.Labels) != 0 || saved.RegionID != east {
		t.Fatalf("修改没有整条替换：%+v", saved)
	}
	h.API(http.MethodDelete, base+"/"+high.ID, nil, http.StatusOK, nil)
	h.API(http.MethodDelete, base+"/"+high.ID, nil, http.StatusNotFound, nil)
	if n := assettest.Audits(t, h, "cmdb.region_rule.%"); n != 4 {
		t.Fatalf("审计 %d 条，应为 4", n)
	}

	// 区域规则要管理级别才能改。
	operator := assettest.Member(t, h, "rule-operator", "operate")
	operator.API(http.MethodGet, base, nil, http.StatusOK, nil)
	operator.API(http.MethodPost, base, valid, http.StatusForbidden, nil)
	operator.API(http.MethodPost, base+"/reclassify/preview", nil, http.StatusForbidden, nil)
	other := assettest.Environment(t, h, "rule-other")
	h.API(http.MethodDelete, "/api/v1/environments/"+other+"/region-rules/"+low.ID, nil, http.StatusNotFound, nil)
}

// 归类：登记时就归，优先级小的先匹配，人工定过的不动，预览不改数据，采集到的网卡地址也算。
func TestReclassifyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := setup{t, h, "/api/v1/environments/" + h.EnvID}
	corp := s.place("", "集团")
	east, west := s.place(corp, "华东"), s.place(corp, "华西")
	core := s.place(east, "核心区")
	var biz struct{ ID string }
	h.API(http.MethodPost, s.env+"/cmdb/topology", map[string]any{"level": "business", "name": "电商"}, http.StatusCreated, &biz)

	early := s.host("gw-0", "10.1.0.9", nil)
	manual := s.host("gw-9", "10.1.0.8", map[string]any{"regionId": west})
	s.rule("网关", 10, map[string]any{"hostnamePatterns": []string{"gw-*"}, "cidrs": []string{"10.1.0.0/16"}, "securityZoneId": core, "topologyNodeId": biz.ID})
	s.rule("华西", 20, map[string]any{"cidrs": []string{"10.0.0.0/8"}, "regionId": west})
	s.rule("压测", 5, map[string]any{"labels": map[string]string{"用途": "压测"}, "regionId": west})

	if v := s.host("gw-1", "10.1.0.1", nil); v.RegionID != east || v.SecurityZoneID != core || v.TopologyNodeName != "电商" || v.RuleName != "网关" || v.LocationManual || v.TopologyManual {
		t.Fatalf("登记时没有归类：%+v", v)
	}
	if v := s.host("web-1", "10.1.0.2", map[string]any{"labels": map[string]string{"用途": "压测"}}); v.RuleName != "压测" {
		t.Fatalf("没有按优先级匹配：%+v", v)
	}
	if v := s.host("out", "192.0.2.1", nil); v.RegionID != "" || v.RuleName != "" {
		t.Fatalf("没有命中的主机也归了类：%+v", v)
	}

	var preview, applied region.ReclassifyReport
	h.API(http.MethodPost, s.env+"/region-rules/reclassify/preview", nil, http.StatusOK, &preview)
	if preview.PreviewID == "" || preview.TotalHosts != 5 || preview.MatchedHosts != 4 || len(preview.Items) != 2 {
		t.Fatalf("预览 %+v", preview)
	}
	for _, item := range preview.Items {
		if item.After.TopologyNode != "电商" || item.RuleName != "网关" || item.HostName == "gw-9" && item.After.Region != "华西" || item.HostName == "gw-0" && item.After.SecurityZone != "核心区" {
			t.Errorf("预览里 %+v", item)
		}
	}
	if v := s.get(early.ID); v.RegionID != "" {
		t.Fatalf("预览改了数据：%+v", v)
	}
	apply := s.env + "/region-rules/reclassify/apply"
	assettest.Refuse(t, h, http.MethodPost, apply, map[string]string{}, 422, "previewId")
	assettest.Refuse(t, h, http.MethodPost, apply, map[string]string{"previewId": "old"}, 409, "重新预览")
	if s.get(early.ID).RegionID != "" || assettest.Audits(t, h, "cmdb.region_rule.reclassify") != 0 {
		t.Fatal("预览失效不能改主机或记成功审计")
	}
	// 模拟一行归属未写入。其他主机和整批审计都要回滚，原预览仍可使用。
	db := h.EnvDB()
	if _, err := db.Exec(`CREATE FUNCTION reject_placement() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
	CREATE TRIGGER reject_placement BEFORE UPDATE ON cmdb_hosts FOR EACH ROW WHEN (OLD.name='gw-0') EXECUTE FUNCTION reject_placement()`); err != nil {
		t.Fatal(err)
	}
	assettest.Refuse(t, h, http.MethodPost, apply, map[string]string{"previewId": preview.PreviewID}, 409, "未全部写入")
	if v := s.get(manual.ID); v.TopologyNodeID != "" || v.Revision != manual.Revision || assettest.Audits(t, h, "cmdb.region_rule.reclassify") != 0 {
		t.Fatalf("归类未整批回滚：%+v", v)
	}
	if _, err := db.Exec("DROP TRIGGER reject_placement ON cmdb_hosts"); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodPost, apply, map[string]string{"previewId": preview.PreviewID}, http.StatusOK, &applied)
	if len(applied.Items) != 2 || s.get(early.ID).SecurityZoneID != core {
		t.Fatalf("没有应用：%+v", applied)
	}
	if v := s.get(manual.ID); v.RegionID != west || !v.LocationManual || v.TopologyNodeID != biz.ID || v.Revision != manual.Revision+1 {
		t.Errorf("重新归类应保留人工区域、修改业务节点并更新修订：%+v", v)
	}
	assettest.Refuse(t, h, http.MethodPost, apply, map[string]string{"previewId": preview.PreviewID}, 409, "重新预览")
	h.API(http.MethodPost, s.env+"/region-rules/reclassify/preview", nil, http.StatusOK, &preview)
	h.API(http.MethodPost, apply, map[string]string{"previewId": preview.PreviewID}, http.StatusOK, &applied)
	if len(applied.Items) != 0 || assettest.Audits(t, h, "cmdb.region_rule.reclassify") != 2 {
		t.Fatalf("重复归类又改了一次：%+v", applied)
	}

	// 预览不增加修订，但实际变更归属后必须拒绝先前选中的主机和已打开的表单。
	if v := s.get(early.ID); v.Revision != early.Revision+1 {
		t.Errorf("重复归类不应增加修订：%+v", v)
	}
	assettest.Refuse(t, h, http.MethodPost, s.env+"/hosts/batch-lifecycle", map[string]any{"hosts": []host.HostRevision{{ID: manual.ID, Revision: manual.Revision}}, "status": "maintenance"}, http.StatusConflict, "修订已变化")
	assettest.Refuse(t, h, http.MethodPut, s.env+"/hosts/"+manual.ID, map[string]any{"revision": manual.Revision, "regionId": ""}, http.StatusConflict, "修订已变化")
	// 清空人工定的区域，又归规则管。同一次编辑中重新归类只增加一次修订。
	h.API(http.MethodPut, s.env+"/hosts/"+manual.ID, map[string]any{"revision": manual.Revision + 1, "regionId": ""}, http.StatusOK, nil)
	if v := s.get(manual.ID); v.RegionID != east || v.LocationManual || v.Revision != manual.Revision+2 {
		t.Fatalf("清空后没有重新归类：%+v", v)
	}

	// 登记的地址对不上，采集到的网卡地址对上了也算。
	out := s.host("nat", "192.0.2.2", nil)
	id, token := assettest.Node(t, h, "nat", "192.0.2.2")
	report := agentproto.InventorySnapshot{OS: "linux", Arch: "amd64", CPUCount: 2,
		Interfaces: []agentproto.HostInterface{{Name: "eth0", Addresses: []string{"fe80::1", "10.9.0.1"}}}}
	assettest.Report(t, h, id, token, report, http.StatusOK)
	report.CPUCount = 4
	assettest.Report(t, h, id, token, report, http.StatusOK)
	if v := s.get(out.ID); v.RegionID != west || v.NodeID != id || v.CPU != 4 || v.Revision != out.Revision+1 {
		t.Fatalf("采集以后没有归类：%+v", v)
	}
}
