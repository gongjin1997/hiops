package host_test

import (
	"fmt"
	"net/http"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/host"
	"hiops/internal/testkit"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

type setup struct {
	*testing.T
	*sampleproduct.ClusterHarness
	env string
}

func newSetup(t *testing.T) setup {
	h := sampleproduct.NewClusterHarness(t, 0)
	return setup{t, h, "/api/v1/environments/" + h.EnvID}
}

func (s setup) add(name, address string) (v host.HostAssetView) {
	s.Helper()
	s.API(http.MethodPost, s.env+"/hosts", map[string]any{"hostName": name, "address": address, "lifecycleStatus": "active"}, http.StatusCreated, &v)
	return v
}

func (s setup) get(id string) (v host.HostAssetView) {
	s.Helper()
	s.API(http.MethodGet, s.env+"/hosts/"+id, nil, http.StatusOK, &v)
	return v
}

func (s setup) edit(id string, body map[string]any) host.HostAssetView {
	s.Helper()
	body["revision"] = s.get(id).Revision
	s.API(http.MethodPut, s.env+"/hosts/"+id, body, http.StatusOK, nil)
	return s.get(id) // 空的字段不在回答里，要用新变量接
}

func (s setup) targets(ids ...string) []host.HostRevision {
	s.Helper()
	out := make([]host.HostRevision, len(ids))
	for i, id := range ids {
		out[i] = host.HostRevision{ID: id, Revision: s.get(id).Revision}
	}
	return out
}

func TestHostAssignmentSourcePostgres(t *testing.T) {
	s := newSetup(t)
	var org, region, app struct{ ID string }
	s.API(http.MethodPost, s.env+"/master-data", map[string]any{"name": "集团"}, http.StatusCreated, &org)
	s.API(http.MethodPost, s.env+"/master-data", map[string]any{"name": "华东", "parentId": org.ID}, http.StatusCreated, &region)
	s.API(http.MethodPost, s.env+"/cmdb/topology", map[string]any{"level": "business", "name": "订单"}, http.StatusCreated, &app)
	s.API(http.MethodPost, s.env+"/region-rules", map[string]any{"name": "订单归属", "enabled": true, "priority": 1, "regionId": region.ID, "topologyNodeId": app.ID, "cidrs": []string{"192.0.2.0/24"}}, http.StatusCreated, nil)
	a, b := s.add("first", "192.0.2.1"), s.add("second", "192.0.2.2")
	if a.RegionID != region.ID || a.TopologyNodeID != app.ID || a.LocationManual || a.TopologyManual {
		t.Fatalf("分类错误: %+v", a)
	}
	assign := func(regionID, nodeID string, want int, ids ...string) {
		t.Helper()
		n := s.batch("assign", map[string]any{"hosts": s.targets(ids...), "regionId": regionID, "topologyNodeId": nodeID})
		if n != want {
			t.Errorf("调整 %d 台，预期 %d 台", n, want)
		}
	}
	assign(region.ID, app.ID, 1, a.ID)
	assign(region.ID, app.ID, 1, b.ID, a.ID)
	if v := s.get(a.ID); v.Revision != a.Revision+1 || !v.LocationManual || !v.TopologyManual {
		t.Errorf("重复指定手工归属后主机变化: %+v", v)
	}
	assign("", "", 2, a.ID, b.ID)
	assign("", "", 0, b.ID, a.ID)
	for _, orig := range []host.HostAssetView{a, b} {
		v := s.get(orig.ID)
		if v.Revision != orig.Revision+2 || v.LocationManual || v.TopologyManual || v.RegionID != region.ID || v.TopologyNodeID != app.ID {
			t.Errorf("恢复规则后: %+v", v)
		}
		var history host.HistoryList
		s.API(http.MethodGet, s.env+"/hosts/"+orig.ID+"/history", nil, http.StatusOK, &history)
		if len(history.Items) != 3 || history.Items[0].Changes["区域来源"] != (host.HistoryChange{From: "人工指定", To: "规则匹配"}) || history.Items[1].Changes["业务节点来源"] != (host.HistoryChange{From: "规则匹配", To: "人工指定"}) {
			t.Errorf("归属来源变更记录: %+v", history.Items)
		}
	}
}

func TestHostBatchRevisionPostgres(t *testing.T) {
	s := newSetup(t)
	a, b := s.add("app-1", "192.0.2.10"), s.add("app-2", "192.0.2.11")
	old := s.targets(a.ID, b.ID)
	s.edit(b.ID, map[string]any{"hostName": "reassigned"})
	for path, req := range map[string]map[string]any{
		"delete":    {"hosts": old},
		"assign":    {"hosts": old, "topologyNodeId": ""},
		"lifecycle": {"hosts": old, "status": "retired"},
	} {
		s.refuse(http.MethodPost, "/batch-"+path, req, http.StatusConflict, "reassigned", "修订已变化")
		if got := s.get(a.ID); got.Revision != a.Revision || got.LifecycleStatus != host.Active {
			t.Fatalf("%s 部分写入：%+v", path, got)
		}
	}
	s.refuse(http.MethodPost, "/batch-delete", map[string]any{"hosts": []host.HostRevision{{ID: a.ID}}}, 422, "修订号")
	s.refuse(http.MethodPost, "/batch-delete", map[string]any{"ids": []string{b.ID}}, 400)
	if n := s.batch("delete", map[string]any{"hosts": s.targets(b.ID, a.ID)}); n != 2 {
		t.Fatal(n)
	}
}

func (s setup) batch(what string, body map[string]any) int {
	s.Helper()
	var out host.HostBatchResult
	s.API(http.MethodPost, s.env+"/hosts/batch-"+what, body, http.StatusOK, &out)
	return out.Changed
}

func (s setup) refuse(method, path string, body any, status int, wants ...string) {
	s.Helper()
	assettest.Refuse(s.T, s.ClusterHarness, method, s.env+"/hosts"+path, body, status, wants...)
}

func (s setup) nodeRetired(id string) (retired bool) {
	s.Helper()
	if err := s.DB.QueryRow(`SELECT retired_at IS NOT NULL FROM node_agents WHERE id=$1`, id).Scan(&retired); err != nil {
		s.Fatal(err)
	}
	return retired
}

// 登记和编辑：填错的一次报全，名称和地址在用的主机里不重复，旧版本、已接入、写进部署规划的都挡得住。
func TestHostCanonicalAddressPostgres(t *testing.T) {
	s := newSetup(t)
	node, _ := assettest.Node(t, s.ClusterHarness, "dual", "2001:db8::1")
	v := s.add("dual", " 2001:0DB8:0:0:0:0:0:1 ")
	if v.Address != "2001:db8::1" || v.NodeID != node {
		t.Fatalf("未按同一地址关联：%+v", v)
	}
	s.refuse(http.MethodPost, "", map[string]any{"hostName": "again", "address": "2001:DB8::01", "lifecycleStatus": "active"}, 422, "已有在用的主机")
	v = s.add("v4", "::ffff:192.0.2.1")
	if v.Address != "192.0.2.1" {
		t.Fatal(v.Address)
	}
	s.refuse(http.MethodPut, "/"+v.ID, map[string]any{"revision": v.Revision, "address": "2001:db8:0::1"}, 422, "已有在用的主机")
	const csv = "主机名,IP 地址\nsame,::ffff:c000:201\nextra,2001:0DB8::2\nextra2,2001:db8:0::2\n"
	got := assettest.Import(t, s.ClusterHarness, s.env+"/hosts/import", csv, "", 200)
	if got.Failed != 2 || got.Created != 1 || got.PreviewID != "" {
		t.Fatalf("导入未查出库内或表内同址主机：%+v", got)
	}
}

func TestHostEditPostgres(t *testing.T) {
	s := newSetup(t)
	var shop struct{ ID string }
	s.API(http.MethodPost, s.env+"/cmdb/topology", map[string]any{"level": "business", "name": "电商"}, http.StatusCreated, &shop)
	a, b := s.add("a", "192.0.2.1"), s.add("b", "192.0.2.2")
	if a.Revision != 1 || a.NodeID != "" || a.Labels == nil || a.LocationManual {
		t.Fatalf("新主机不对：%+v", a)
	}

	s.refuse(http.MethodPost, "", map[string]any{"hostName": "x y", "address": "999.1.1.1", "lifecycleStatus": "retired", "labels": map[string]string{"": "x"}},
		http.StatusUnprocessableEntity, `"hostName"`, `"address"`, `"lifecycleStatus"`, `"labels"`)
	s.refuse(http.MethodPost, "", map[string]any{"hostName": "a", "address": "192.0.2.9", "lifecycleStatus": "active"}, http.StatusUnprocessableEntity, `"hostName"`, "已有在用的主机")
	s.refuse(http.MethodPost, "", map[string]any{"hostName": "c", "address": "192.0.2.1", "lifecycleStatus": "active"}, http.StatusUnprocessableEntity, `"address"`)
	s.refuse(http.MethodPost, "", map[string]any{"hostName": "c", "address": "192.0.2.3", "lifecycleStatus": "active", "businessGroup": "x"}, http.StatusBadRequest)

	// 没写的字段不动，空串才清空。
	v := s.edit(a.ID, map[string]any{"hostName": "a1", "description": "主库", "topologyNodeId": shop.ID, "labels": map[string]string{"用途": "压测", "空": ""}})
	if v.HostName != "a1" || v.Address != a.Address || v.Description != "主库" || v.TopologyNodeName != "电商" || !v.TopologyManual || len(v.Labels) != 2 || v.Revision != 2 {
		t.Fatalf("编辑后 %+v", v)
	}
	if v = s.edit(a.ID, map[string]any{"description": "", "topologyNodeId": ""}); v.Description != "" || v.TopologyNodeID != "" || v.TopologyManual || v.HostName != "a1" || len(v.Labels) != 2 {
		t.Fatalf("清空后 %+v", v)
	}
	s.refuse(http.MethodPut, "/"+a.ID, map[string]any{"revision": 1, "description": "旧"}, http.StatusConflict, "请刷新后重试")
	s.refuse(http.MethodPut, "/"+a.ID, map[string]any{"revision": v.Revision, "hostName": "b"}, http.StatusUnprocessableEntity, `"hostName"`)
	s.refuse(http.MethodPut, "/"+a.ID, map[string]any{"revision": v.Revision, "topologyNodeId": "none"}, http.StatusUnprocessableEntity, `"topologyNodeId"`)
	s.refuse(http.MethodPut, "/none", map[string]any{"revision": 1}, http.StatusNotFound, "主机不存在")

	// 写进部署规划的不能改名，接入了 hiops-agent 的名称和 IP 都不能改。
	if _, err := s.DB.Exec(`INSERT INTO delivery_site_service_bindings(id,environment_id,service_name,hosts) VALUES('b1',$1,'svc',ARRAY['a1'])`, s.EnvID); err != nil {
		t.Fatal(err)
	}
	s.refuse(http.MethodPut, "/"+a.ID, map[string]any{"revision": v.Revision, "hostName": "a2"}, http.StatusUnprocessableEntity, "部署规划")
	node, _ := assettest.Node(t, s.ClusterHarness, "b", "192.0.2.2")
	if v = s.edit(b.ID, map[string]any{"description": "保存时连上节点"}); v.NodeID != node || !v.NodeOnline {
		t.Fatalf("没有连上节点：%+v", v)
	}
	s.refuse(http.MethodPut, "/"+b.ID, map[string]any{"revision": v.Revision, "address": "192.0.2.99"}, http.StatusUnprocessableEntity, `"address"`, "已接入 hiops-agent")

	// 历史写明每一项前后的内容。
	var history host.HistoryList
	s.API(http.MethodGet, s.env+"/hosts/"+a.ID+"/history", nil, http.StatusOK, &history)
	if len(history.Items) != 3 || history.Items[2].Action != "cmdb.host.create" || history.Items[1].Changes["主机名"] != (host.HistoryChange{From: "a", To: "a1"}) ||
		history.Items[0].Changes["业务节点"] != (host.HistoryChange{From: "电商"}) || history.Items[0].ActorName == "" {
		t.Fatalf("历史 %+v", history.Items)
	}

	reader := assettest.Member(t, s.ClusterHarness, "host-reader", "read")
	reader.API(http.MethodGet, s.env+"/hosts", nil, http.StatusOK, nil)
	for path, method := range map[string]string{"": http.MethodPost, "/" + a.ID: http.MethodPut, "/batch-assign": http.MethodPost, "/batch-lifecycle": http.MethodPost, "/batch-delete": http.MethodPost, "/" + a.ID + "/uses": http.MethodPost} {
		reader.API(method, s.env+"/hosts"+path, map[string]any{}, http.StatusForbidden, nil)
	}
	other := assettest.Environment(t, s.ClusterHarness, "host-other")
	s.API(http.MethodGet, "/api/v1/environments/"+other+"/hosts/"+a.ID, nil, http.StatusNotFound, nil)
}

// 批量操作：有一台不行整批都不变，原因逐台说清楚。
func TestHostBatchPostgres(t *testing.T) {
	s := newSetup(t)
	var corp, east, core struct{ ID string }
	s.API(http.MethodPost, s.env+"/master-data", map[string]any{"name": "集团"}, http.StatusCreated, &corp)
	s.API(http.MethodPost, s.env+"/master-data", map[string]any{"name": "华东", "parentId": corp.ID}, http.StatusCreated, &east)
	s.API(http.MethodPost, s.env+"/master-data", map[string]any{"name": "核心区", "parentId": east.ID}, http.StatusCreated, &core)
	a, b, c := s.add("a", "192.0.2.1"), s.add("b", "192.0.2.2"), s.add("c", "192.0.2.3")
	all := []string{a.ID, b.ID, c.ID}

	if n := s.batch("assign", map[string]any{"hosts": s.targets(all...), "securityZoneId": core.ID}); n != 3 || s.get(c.ID).RegionName != "华东" || !s.get(c.ID).LocationManual {
		t.Fatalf("调整了 %d 台：%+v", n, s.get(c.ID))
	}
	if n := s.batch("assign", map[string]any{"hosts": s.targets(all...), "regionId": east.ID}); n != 0 || s.get(a.ID).SecurityZoneID != core.ID {
		t.Fatalf("区域没变却动了 %d 台", n)
	}
	if n := s.batch("assign", map[string]any{"hosts": s.targets(a.ID), "securityZoneId": ""}); n != 1 || s.get(a.ID).RegionID != east.ID || s.get(a.ID).SecurityZoneID != "" {
		t.Fatalf("清空安全域动了 %d 台：%+v", n, s.get(a.ID))
	}
	s.refuse(http.MethodPost, "/batch-assign", map[string]any{"hosts": append(s.targets(all[:2]...), host.HostRevision{ID: "none", Revision: 1}), "regionId": ""}, http.StatusNotFound, "有 1 台主机不存在")
	s.refuse(http.MethodPost, "/batch-assign", map[string]any{"hosts": s.targets(all...)}, http.StatusUnprocessableEntity, "请至少选择一项")
	s.refuse(http.MethodPost, "/batch-assign", map[string]any{"hosts": s.targets(a.ID, a.ID), "regionId": ""}, http.StatusUnprocessableEntity, `"hosts"`)
	s.refuse(http.MethodPost, "/batch-delete", map[string]any{"hosts": []host.HostRevision{}}, http.StatusUnprocessableEntity, `"hosts"`)
	s.refuse(http.MethodPost, "/batch-lifecycle", map[string]any{"hosts": s.targets(all...), "status": "gone"}, http.StatusUnprocessableEntity, `"status"`)

	// 使用登记：一台主机同时只有一条，没归还就不能退役。
	path := "/" + c.ID + "/uses"
	s.refuse(http.MethodGet, "/missing/uses", nil, http.StatusNotFound)
	skipUse := func(op, suffix string, body map[string]any) {
		t.Helper()
		before := assettest.Audits(t, s.ClusterHarness, "cmdb.host.usage.%")
		resume := testkit.SkipWrite(t, s.DB, op, "cmdb_host_uses")
		status, _ := assettest.JSON(t, s.ClusterHarness, http.MethodPost, s.env+"/hosts"+path+suffix, body)
		resume()
		if status != http.StatusInternalServerError || assettest.Audits(t, s.ClusterHarness, "cmdb.host.usage.%") != before {
			t.Errorf("skipped %s: HTTP %d or success audit", op, status)
		}
	}
	skipUse("INSERT", "", map[string]any{"purpose": "压测"})
	var use host.HostUse
	s.API(http.MethodPost, s.env+"/hosts/"+c.ID+"/uses", map[string]any{"purpose": " 压测 "}, http.StatusCreated, &use)
	if v := s.get(c.ID); use.Purpose != "压测" || use.UserName == "" || v.ActiveUse == nil || v.ActiveUse.ID != use.ID {
		t.Fatalf("登记 %+v", use)
	}
	s.refuse(http.MethodPost, "/"+c.ID+"/uses", map[string]any{"purpose": "x"}, http.StatusConflict, "正在使用")
	s.refuse(http.MethodPost, "/"+c.ID+"/uses", map[string]any{"purpose": " "}, http.StatusUnprocessableEntity, `"purpose"`)
	retire := map[string]any{"hosts": s.targets(all...), "status": "retired", "reason": "下架"}
	s.refuse(http.MethodPost, "/batch-lifecycle", retire, http.StatusConflict, "c：还有没归还的使用登记", "这一批都没有变更")
	if v := s.get(a.ID); v.LifecycleStatus != "active" {
		t.Fatalf("整批被拒绝后还是变了：%+v", v)
	}
	s.refuse(http.MethodPost, path+"/missing/return", map[string]any{}, http.StatusConflict, "不存在或已归还")
	skipUse("UPDATE", "/"+use.ID+"/return", map[string]any{"note": "未成功"})
	if v := s.get(c.ID); v.ActiveUse == nil || v.ActiveUse.ID != use.ID {
		t.Fatal("使用登记提前归还")
	}
	s.API(http.MethodPost, s.env+"/hosts/"+c.ID+"/uses/"+use.ID+"/return", map[string]any{"note": "用完了"}, http.StatusOK, &use)
	s.refuse(http.MethodPost, "/"+c.ID+"/uses/"+use.ID+"/return", map[string]any{"note": ""}, http.StatusConflict, "已归还")
	var uses host.HostUseList
	s.API(http.MethodGet, s.env+"/hosts/"+c.ID+"/uses", nil, http.StatusOK, &uses)
	if len(uses.Items) != 1 || uses.Items[0].ReturnedAt == nil || uses.Items[0].ReturnNote != "用完了" || s.get(c.ID).ActiveUse != nil {
		t.Fatalf("使用登记 %+v", uses.Items)
	}

	if n := s.batch("lifecycle", retire); n != 3 {
		t.Fatalf("退役了 %d 台", n)
	}
	if v := s.get(b.ID); v.RetiredAt == nil || v.RetireReason != "下架" {
		t.Fatalf("退役后 %+v", v)
	}
	s.refuse(http.MethodPost, "/batch-lifecycle", retire, http.StatusConflict, "修订已变化")
	retire["hosts"] = s.targets(all...)
	if n := s.batch("lifecycle", retire); n != 0 {
		t.Fatalf("重复退役又变了 %d 台", n)
	}
	s.refuse(http.MethodPut, "/"+b.ID, map[string]any{"revision": s.get(b.ID).Revision, "description": "x"}, http.StatusConflict, "已退役")
	s.refuse(http.MethodPost, "/batch-assign", map[string]any{"hosts": s.targets(all...), "regionId": ""}, http.StatusConflict, "已退役")
	s.refuse(http.MethodPost, "/"+b.ID+"/uses", map[string]any{"purpose": "x"}, http.StatusConflict, "已退役")
	if n := assettest.Audits(t, s.ClusterHarness, "cmdb.host.retire"); n != 3 {
		t.Fatalf("退役审计 %d 条", n)
	}
}

// 先上报再匹配到主机时，快照没有变化也需要按采集到的网卡归类，但不能重写采集内容。
func TestReportLinksUnchangedInventoryPostgres(t *testing.T) {
	s := newSetup(t)
	id, token := assettest.Node(t, s.ClusterHarness, "orders", "192.0.2.1")
	report := agentproto.InventorySnapshot{OS: "linux", Arch: "arm64", CPUCount: 2, Interfaces: []agentproto.HostInterface{{Name: "eth0", Addresses: []string{"10.2.0.8"}}}}
	assettest.Report(t, s.ClusterHarness, id, token, report, http.StatusOK)
	var node struct{ ID string }
	s.API(http.MethodPost, s.env+"/cmdb/topology", map[string]any{"name": "订单", "level": "business"}, http.StatusCreated, &node)
	s.API(http.MethodPost, s.env+"/region-rules", map[string]any{"name": "内网", "enabled": true, "priority": 1, "cidrs": []string{"10.2.0.0/16"}, "topologyNodeId": node.ID}, http.StatusCreated, nil)
	if _, err := s.DB.Exec(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES ($1,'pending','orders','192.0.2.1','active')`, s.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`CREATE FUNCTION unchanged_report() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'rewritten'; END $$;
 CREATE TRIGGER unchanged_report BEFORE UPDATE OF digest ON node_reports FOR EACH ROW WHEN (NEW.digest=OLD.digest) EXECUTE FUNCTION unchanged_report()`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		assettest.Report(t, s.ClusterHarness, id, token, report, http.StatusOK)
	}
	if v := s.get("pending"); v.NodeID != id || v.TopologyNodeID != node.ID || v.TopologyManual || v.Revision != 2 {
		t.Fatalf("匹配后未归类或又增加修订：%+v", v)
	}
	report.CPUCount = 8
	report.Interfaces = nil
	assettest.Report(t, s.ClusterHarness, id, token, report, http.StatusOK)
	if v := s.get("pending"); v.CPU != 8 || len(v.Interfaces) != 0 || v.Revision != 2 {
		t.Fatalf("新采集结果没有生效：%+v", v)
	}
}

// 主机和节点：同名同地址自动连上，一起退役、一起恢复；名称让给新机器以后不能再恢复；删掉的主机别处都看不到。
func TestHostNodePostgres(t *testing.T) {
	s := newSetup(t)
	old, token := assettest.Node(t, s.ClusterHarness, "a", "192.0.2.1")
	a := s.add("a", "192.0.2.1")
	if a.NodeID != old {
		t.Fatalf("登记时没有连上节点：%+v", a)
	}
	assettest.Node(t, s.ClusterHarness, "b", "192.0.2.9")
	if b := s.add("b", "192.0.2.2"); b.NodeID != "" {
		t.Fatalf("地址对不上也连了：%+v", b)
	}

	s.batch("lifecycle", map[string]any{"hosts": s.targets(a.ID), "status": "retired"})
	if v := s.get(a.ID); !s.nodeRetired(old) || v.NodeOnline || v.NodeID != old {
		t.Fatalf("节点没有跟着退役：%+v", v)
	}
	s.batch("lifecycle", map[string]any{"hosts": s.targets(a.ID), "status": "active"})
	if v := s.get(a.ID); s.nodeRetired(old) || !v.NodeOnline || v.RetiredAt != nil {
		t.Fatalf("节点没有跟着恢复：%+v", v)
	}

	// 退役后名称给了新机器：旧主机恢复不了，新主机连新节点。
	s.batch("lifecycle", map[string]any{"hosts": s.targets(a.ID), "status": "retired"})
	if _, err := s.DB.Exec(`UPDATE node_agents SET name='a~old',address='' WHERE id=$1`, old); err != nil {
		t.Fatal(err)
	}
	fresh := s.add("a", "192.0.2.1")
	s.refuse(http.MethodPost, "/batch-lifecycle", map[string]any{"hosts": s.targets(a.ID), "status": "active"}, http.StatusConflict, "已有同名或同地址的在用主机")
	s.batch("delete", map[string]any{"hosts": s.targets(fresh.ID)})
	s.batch("lifecycle", map[string]any{"hosts": s.targets(a.ID), "status": "active"})
	if v := s.get(a.ID); v.NodeID != old || s.nodeRetired(old) {
		t.Fatalf("恢复后没有要回节点：%+v", v)
	}
	var name string
	if err := s.DB.QueryRow(`SELECT name FROM node_agents WHERE id=$1`, old).Scan(&name); err != nil || name != "a" {
		t.Fatalf("节点名称 %q %v", name, err)
	}

	// 上报的内容不变时只更新时间；乱填的不收。
	report := agentproto.InventorySnapshot{OS: "linux", Arch: "amd64", CPUCount: 4, MemoryBytes: 8 << 30, DiskBytes: 100 << 30,
		Disks:      []agentproto.HostDisk{{MountPoint: "/", TotalBytes: 100 << 30, FreeBytes: 40 << 30}},
		Interfaces: []agentproto.HostInterface{{Name: "eth0", Addresses: []string{"192.0.2.1"}}}, Processes: []string{"nginx"}}
	assettest.Report(t, s.ClusterHarness, old, token, report, http.StatusOK)
	assettest.Report(t, s.ClusterHarness, old, token, report, http.StatusOK)
	if v := s.get(a.ID); v.OSInfo != "linux" || v.CPU != 4 || len(v.Disks) != 1 || v.Interfaces[0].Addresses[0] != "192.0.2.1" {
		t.Fatalf("采集结果 %+v", v)
	}
	report.CPUCount = 0
	assettest.Report(t, s.ClusterHarness, old, token, report, http.StatusBadRequest)

	// 删除：节点跟着退役，数据留着，名称可以再登记，历史还查得到。
	if n := s.batch("delete", map[string]any{"hosts": s.targets(a.ID)}); n != 1 || !s.nodeRetired(old) {
		t.Fatalf("删除了 %d 台", n)
	}
	var list host.HostList
	s.API(http.MethodGet, s.env+"/hosts", nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].HostName != "b" {
		t.Fatalf("删除后列表 %+v", list.Items)
	}
	s.refuse(http.MethodGet, "/"+a.ID, nil, http.StatusNotFound)
	s.refuse(http.MethodGet, "/"+a.ID+"/uses", nil, http.StatusNotFound)
	s.refuse(http.MethodPost, "/batch-delete", map[string]any{"hosts": []host.HostRevision{{ID: a.ID, Revision: 1}}}, http.StatusNotFound)
	var kept bool
	if err := s.DB.QueryRow(`SELECT deleted_at IS NOT NULL FROM cmdb_hosts WHERE environment_id=$1 AND id=$2`, s.EnvID, a.ID).Scan(&kept); err != nil || !kept {
		t.Fatalf("删除的主机没有留着：%v", err)
	}
	var history host.HistoryList
	s.API(http.MethodGet, s.env+"/hosts/"+a.ID+"/history", nil, http.StatusOK, &history)
	if len(history.Items) != 6 || history.Items[0].Action != "cmdb.host.delete" {
		t.Fatalf("删除后的历史 %+v", history.Items)
	}
	if again := s.add("a", "192.0.2.1"); again.ID == a.ID || again.NodeID != "" {
		t.Fatalf("重新登记 %+v", again)
	}
}

func TestHostWriteAtomicPostgres(t *testing.T) {
	s := newSetup(t)
	for i, test := range []struct{ action, table string }{
		{"edit", "cmdb_hosts"}, {"retire", "cmdb_hosts"}, {"delete", "cmdb_hosts"},
		{"retire", "node_agents"}, {"delete", "node_agents"}, {"restore", "node_agents"},
	} {
		t.Run(test.action+"/"+test.table, func(t *testing.T) {
			name, addr := fmt.Sprintf("orders-%d", i), fmt.Sprintf("192.0.2.%d", 10+i)
			node, _ := assettest.Node(t, s.ClusterHarness, name, addr)
			before := s.add(name, addr)
			if before.NodeID != node {
				t.Fatal("node not linked")
			}
			if test.action == "restore" {
				s.batch("lifecycle", map[string]any{"hosts": s.targets(before.ID), "status": "retired"})
				before = s.get(before.ID)
			}
			count := assettest.Audits(t, s.ClusterHarness, "cmdb.host.%")
			method, path, body := http.MethodPost, "/batch-lifecycle", map[string]any{"hosts": s.targets(before.ID)}
			switch test.action {
			case "edit":
				method, path, body = http.MethodPut, "/"+before.ID, map[string]any{"description": "changed", "revision": before.Revision}
			case "delete":
				path = "/batch-delete"
			case "restore":
				body["status"] = "active"
			case "retire":
				body["status"] = "retired"
			}
			db := s.DB
			if test.table == "node_agents" {
				db = s.DB
			}
			resume := testkit.SkipWrite(t, db, "UPDATE", test.table)
			status, _ := assettest.JSON(t, s.ClusterHarness, method, s.env+"/hosts"+path, body)
			resume()
			if status != http.StatusInternalServerError || assettest.Audits(t, s.ClusterHarness, "cmdb.host.%") != count {
				t.Fatalf("incomplete %s on %s: HTTP %d or success audit", test.action, test.table, status)
			}
			if got := s.get(before.ID); got.Revision != before.Revision || got.LifecycleStatus != before.LifecycleStatus ||
				got.Description != before.Description || got.NodeID != node || s.nodeRetired(node) != (test.action == "restore") {
				t.Fatalf("partial host or node change after %s", test.action)
			}
		})
	}
}

func TestSharedSchemaHostDirectoryPostgres(t *testing.T) {
	s := newSetup(t)
	a := s.add("orders", "192.0.2.35")
	// 同编号、同地址、不同拓扑。另一环境的登记不能出现在本环境的列表、关联和停用判断中。
	other := setup{t, s.ClusterHarness, "/api/v1/environments/main"}
	if _, err := s.DB.Exec("INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES('main',$1,$2,$3,'maintenance')", a.ID, a.HostName, a.Address); err != nil {
		t.Fatal(err)
	}
	isolated := other.add("foreign", "192.0.2.36")
	s.refuse(http.MethodGet, "/"+isolated.ID, nil, http.StatusNotFound)
	if v := s.get(a.ID); v.LifecycleStatus != "active" {
		t.Fatalf("current host: %+v", v)
	}
	s.API(http.MethodPost, s.env+"/hosts/batch-delete", map[string]any{"hosts": []host.HostRevision{{ID: a.ID, Revision: a.Revision}}}, http.StatusOK, nil)
	if v := other.get(a.ID); v.LifecycleStatus != "maintenance" {
		t.Fatalf("other host: %+v", v)
	}
}
