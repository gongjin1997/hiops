package definition_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/definition"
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

func (s setup) post(path string, body map[string]any) (out struct{ ID string }) {
	s.Helper()
	s.API(http.MethodPost, s.env+path, body, http.StatusCreated, &out)
	return out
}

func (s setup) host(name, address string, more map[string]any) string {
	s.Helper()
	body := map[string]any{"hostName": name, "address": address, "lifecycleStatus": host.Active}
	for key, value := range more {
		body[key] = value
	}
	return s.post("/hosts", body).ID
}

func when(field, op, value string) map[string]string {
	return map[string]string{"field": field, "op": op, "value": value}
}

// 动态分组：每种条件都按现在的主机算，填错的逐项说明，被部署规划用着时不能删。
func TestDynamicGroupsPostgres(t *testing.T) {
	s := newSetup(t)
	base := s.env + "/cmdb/dynamic-groups"
	corp := s.post("/master-data", map[string]any{"name": "集团"}).ID
	east := s.post("/master-data", map[string]any{"name": "华东", "parentId": corp}).ID
	core := s.post("/master-data", map[string]any{"name": "核心区", "parentId": east}).ID
	shop := s.post("/cmdb/topology", map[string]any{"level": "business", "name": "电商"}).ID
	order := s.post("/cmdb/topology", map[string]any{"level": "cluster", "name": "订单", "parentId": shop}).ID
	assettest.Node(t, s.ClusterHarness, "web-1", "192.0.2.1")
	web := s.host("web-1", "192.0.2.1", map[string]any{"securityZoneId": core, "topologyNodeId": order, "labels": map[string]string{"用途": "网关"}})
	db := s.host("DB-1", "198.51.100.1", map[string]any{"topologyNodeId": shop, "lifecycleStatus": host.Maintenance})
	gone := s.host("web-9", "192.0.2.9", nil)
	s.API(http.MethodPost, s.env+"/hosts/batch-lifecycle", map[string]any{"hosts": []host.HostRevision{{ID: gone, Revision: 1}}, "status": host.Retired}, http.StatusOK, nil)

	label := func(op, value string) map[string]string {
		c := when("label", op, value)
		c["key"] = "用途"
		return c
	}
	for i, tc := range []struct {
		conditions []map[string]string
		want       []string
	}{
		{[]map[string]string{}, []string{db, web}},
		{[]map[string]string{when("hostName", "contains", "WEB")}, []string{web}},
		{[]map[string]string{when("hostName", "equals", "db-1")}, []string{db}},
		{[]map[string]string{when("address", "notEquals", "192.0.2.1")}, []string{db}},
		{[]map[string]string{label("equals", "网关")}, []string{web}},
		{[]map[string]string{label("notEquals", "网关")}, []string{db}},
		{[]map[string]string{when("region", "equals", east)}, []string{web}},
		{[]map[string]string{when("securityZone", "notEquals", core)}, []string{db}},
		{[]map[string]string{when("topologyNode", "equals", shop)}, []string{db, web}},
		{[]map[string]string{when("topologyNode", "notEquals", order)}, []string{db}},
		{[]map[string]string{when("lifecycleStatus", "equals", host.Maintenance)}, []string{db}},
		{[]map[string]string{when("access", "equals", "connected"), when("lifecycleStatus", "equals", host.Active)}, []string{web}},
		{[]map[string]string{when("access", "equals", "connected"), when("hostName", "contains", "db")}, []string{}},
	} {
		var out definition.CMDBGroupMembers
		s.API(http.MethodPost, base+"/preview", map[string]any{"conditions": tc.conditions}, http.StatusOK, &out)
		ids := make([]string, len(out.Items))
		for j, item := range out.Items {
			ids[j] = item.ID
		}
		if out.Items == nil || !slices.Equal(ids, tc.want) {
			t.Errorf("第 %d 组条件匹配到 %v，应为 %v", i, ids, tc.want)
		}
	}

	wrong := []map[string]string{when("rack", "equals", "x"), when("region", "contains", core), when("access", "equals", "ssh"), label("matches", ""),
		{"field": "label", "op": "equals"}, {"field": "hostName", "key": "x", "op": "equals"}}
	assettest.Refuse(t, s.ClusterHarness, http.MethodPost, base, map[string]any{"name": "", "conditions": wrong}, http.StatusUnprocessableEntity,
		`"name"`, `"conditions[0].field"`, `"conditions[1].op"`, `"conditions[1].value"`, "区域不存在", `"conditions[2].value"`, `"conditions[3].op"`, `"conditions[4].key"`, `"conditions[5].key"`, `"conditions[5].value"`)
	assettest.Refuse(t, s.ClusterHarness, http.MethodPost, base, map[string]any{"name": "x"}, http.StatusUnprocessableEntity, `"conditions"`)

	assettest.Refuse(t, s.ClusterHarness, http.MethodPost, base+"/preview", map[string]any{}, http.StatusUnprocessableEntity, `"conditions"`)
	assettest.Refuse(t, s.ClusterHarness, http.MethodPost, base+"/preview", map[string]any{"conditions": nil}, http.StatusUnprocessableEntity, `"conditions"`)

	var group definition.CMDBDynamicGroup
	s.API(http.MethodPost, base, map[string]any{"name": "网关", "conditions": []map[string]string{when("hostName", "contains", "web")}}, http.StatusCreated, &group)
	var matched definition.CMDBGroupMembers
	s.API(http.MethodGet, base+"/"+group.ID+"/members", nil, 200, &matched)
	if group.HostCount != 1 || group.UpdatedBy == "" || len(matched.Items) != 1 || matched.Items[0].ID != web || matched.Items[0].NodeID == "" {
		t.Fatalf("新建的分组不对：%+v", group)
	}
	s.API(http.MethodPut, base+"/"+group.ID, map[string]any{"name": "全部", "conditions": []map[string]string{}, "description": "都在"}, http.StatusOK, &group)
	var list definition.CMDBDynamicGroupList
	s.API(http.MethodGet, base, nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].Name != "全部" || list.Items[0].Description != "都在" || list.Items[0].HostCount != 2 {
		t.Fatalf("修改没有整条替换：%+v", list.Items)
	}
	if _, err := s.DB.Exec(`INSERT INTO delivery_site_service_bindings(id,environment_id,service_name,dynamic_group_id) VALUES('b',$1,'认证',$2)`, s.EnvID, group.ID); err != nil {
		t.Fatal(err)
	}
	assettest.Refuse(t, s.ClusterHarness, http.MethodDelete, base+"/"+group.ID, nil, http.StatusConflict, "服务“认证”正在用这个动态分组")
	if _, err := s.DB.Exec(`DELETE FROM delivery_site_service_bindings`); err != nil {
		t.Fatal(err)
	}
	assettest.RefuseSkippedDelete(t, s.ClusterHarness, base+"/"+group.ID, "cmdb_dynamic_groups", "cmdb.dynamic_group.delete")
	s.API(http.MethodDelete, base+"/"+group.ID, nil, http.StatusOK, nil)
	s.API(http.MethodGet, base+"/"+group.ID+"/members", nil, http.StatusNotFound, nil)
	s.API(http.MethodPut, base+"/"+group.ID, map[string]any{"name": "x", "conditions": []map[string]string{}}, http.StatusNotFound, nil)
	if n := assettest.Audits(t, s.ClusterHarness, "cmdb.dynamic_group.%"); n != 3 {
		t.Fatalf("审计 %d 条，应为 3", n)
	}
	reader := assettest.Member(t, s.ClusterHarness, "group-reader", "read")
	reader.API(http.MethodPost, base+"/preview", map[string]any{"conditions": []map[string]string{}}, http.StatusOK, nil)
	reader.API(http.MethodPost, base, map[string]any{"name": "x", "conditions": []map[string]string{}}, http.StatusForbidden, nil)
}

// 分组计数、成员和规划展开应当使用同一组条件。无关标签不参与判断。
func TestGroupProjectionsPostgres(t *testing.T) {
	s := newSetup(t)
	base := s.env + "/cmdb/dynamic-groups"
	db := s.DB
	testkit.ExecEnv(t, db, s.EnvID,
		`INSERT INTO cmdb_topology_nodes(environment_id,id,name,level,parent_id) VALUES
 ($1,'a','a','business',NULL),($1,'b','b','cluster','a'),($1,'c','c','module','b'),($1,'d','d','module','c')`,
		`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle,labels,topology_node_id) VALUES
 ($1,'1','api','192.0.2.11','active','{"机房":"Blue_%","空":""}','d'),
 ($1,'2','Web','192.0.2.12','maintenance','{"机房":"Blue11"}',NULL),
 ($1,'3','other','192.0.2.13','planned','{"无关":23}',NULL)`,
		`INSERT INTO cmdb_dynamic_groups(environment_id,id,name,conditions) VALUES
 ($1,'literal','literal','[{"field":"label","key":"机房","op":"contains","value":"UE_%"}]'),
 ($1,'empty','empty','[{"field":"label","key":"空","op":"equals","value":""}]'),
 ($1,'absent','absent','[{"field":"label","key":"空","op":"notEquals","value":""}]'),
 ($1,'child','child','[{"field":"topologyNode","op":"equals","value":"a"}]'),
 ($1,'unbound','unbound','[{"field":"topologyNode","op":"notEquals","value":"b"}]'),
 ($1,'none','none','[{"field":"hostName","op":"equals","value":"missing"}]'),
 ($1,'all','all','[]')`,
		`INSERT INTO cmdb_dynamic_groups(environment_id,id,name,conditions) SELECT $1,'more-'||i,'more-'||i,'[]' FROM generate_series(1,130) i`)
	want := map[string][]string{"literal": {"api"}, "empty": {"api"}, "absent": {"other", "Web"}, "child": {"api"}, "unbound": {"other", "Web"}, "none": {}, "all": {"api", "other", "Web"}}
	var list definition.CMDBDynamicGroupList
	s.API(http.MethodGet, base, nil, http.StatusOK, &list)
	if len(list.Items) != len(want)+130 {
		t.Fatalf("分组数 %d", len(list.Items))
	}
	var ids []string
	for _, g := range list.Items {
		if _, ok := want[g.ID]; !ok {
			want[g.ID] = want["all"]
		}
		if g.HostCount != len(want[g.ID]) {
			t.Fatalf("%s 数量 %d", g.ID, g.HostCount)
		}
		ids = append(ids, g.ID)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	got, err := definition.GroupHosts(t.Context(), tx, s.EnvID, append(ids, "missing"), true)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("规划展开 %v，错误 %v", got, err)
	}
	var members definition.CMDBGroupMembers
	s.API(http.MethodGet, base+"/literal/members", nil, http.StatusOK, &members)
	if len(members.Items) != 1 || members.Items[0].ID != "1" {
		t.Fatal(members)
	}
}

// 进程登记：主机带上现在的名称和有没有在跑，采不全或采集过期时不乱说。
func TestProcessesPostgres(t *testing.T) {
	s := newSetup(t)
	base := s.env + "/cmdb/processes"
	node, token := assettest.Node(t, s.ClusterHarness, "a", "192.0.2.1")
	a, b := s.host("a", "192.0.2.1", nil), s.host("b", "192.0.2.2", nil)
	var process definition.CMDBProcess
	save := func(name, processName string, status int, method, path string, hosts ...string) definition.CMDBProcess {
		t.Helper()
		process = definition.CMDBProcess{}
		s.API(method, path, map[string]any{"name": name, "processName": processName, "port": 80, "workDir": "/srv", "hostIds": hosts}, status, &process)
		return process
	}
	nginx := save("网关", "/usr/sbin/nginx -g daemon", http.StatusCreated, http.MethodPost, base, b, a, a)
	java := save("订单", "java", http.StatusCreated, http.MethodPost, base, a)
	if len(nginx.Hosts) != 2 || nginx.Hosts[0].HostName != "a" || nginx.Hosts[0].State != "unknown" || nginx.Port != 80 {
		t.Fatalf("登记 %+v", nginx)
	}

	states := func() map[string]string {
		t.Helper()
		var list definition.CMDBProcessList
		s.API(http.MethodGet, base, nil, http.StatusOK, &list)
		out := map[string]string{}
		for _, p := range list.Items {
			for _, h := range p.Hosts {
				out[p.Name+"@"+h.HostName] = h.State
			}
		}
		return out
	}
	assettest.Report(t, s.ClusterHarness, node, token, agentproto.InventorySnapshot{OS: "linux", Arch: "amd64", CPUCount: 1, Processes: []string{"nginx", "sshd"}}, http.StatusOK)
	if got := states(); got["网关@a"] != "running" || got["订单@a"] != "missing" || got["网关@b"] != "unknown" {
		t.Fatalf("运行情况 %v", got)
	}
	page := func(query string, total, n int) []definition.CMDBProcess {
		t.Helper()
		var list definition.CMDBProcessList
		s.API(http.MethodGet, base+"?"+query, nil, 200, &list)
		if list.Total != total || len(list.Items) != n || list.Items == nil {
			t.Fatalf("筛选 %s 有误 %+v", query, list)
		}
		return list.Items
	}
	first, second := page("pageSize=1", 2, 1), page("pageSize=1&page=2", 2, 1)
	if first[0].ID == second[0].ID {
		t.Fatal("翻页记录重复")
	}
	page("pageSize=1&page=3", 2, 0)
	page("q=%25", 0, 0)
	page("q=NGINX", 1, 1)
	page("filter[hostId]="+b+"&filter[state]=running", 0, 0)
	if got := page("filter[hostId]="+b+"&filter[state]=unknown", 1, 1); got[0].ID != nginx.ID || len(got[0].Hosts) != 2 {
		t.Fatal("不能裁掉同一进程的其他主机")
	}
	page("filter[hostId]="+a+"&filter[state]=missing", 1, 1)
	for _, q := range []string{"filter[state]=wrong", "filter[state]=running&filter[state]=missing", "filter[hostId]=%zz", "filter[missing]=wrong", "limit=5"} {
		s.API(http.MethodGet, base+"?"+q, nil, http.StatusBadRequest, nil)
	}
	assettest.CheckSelection(t, s.ClusterHarness, base, java.ID, java.Name)
	status, book := assettest.Raw(t, s.ClusterHarness, http.MethodPost, base+"/export?filter[state]=running&page=3&pageSize=1", []byte("{}"), nil)
	if status != 200 {
		t.Fatalf("导出返回 %d", status)
	}
	if preview := assettest.Import(t, s.ClusterHarness, base+"/import", string(book), "", 200); preview.Unchanged != 1 || len(preview.Rows) != 1 || preview.Rows[0].Name != nginx.Name {
		t.Fatalf("导出筛选与列表不一致 %+v", preview)
	}

	if _, err := s.DB.Exec(`UPDATE node_reports SET observed_at=now()-interval '11 minutes'`); err != nil {
		t.Fatal(err)
	}
	if got := states(); got["网关@a"] != "unknown" {
		t.Fatalf("采集过期后 %v", got)
	}

	assettest.Refuse(t, s.ClusterHarness, http.MethodPost, base, map[string]any{"name": "x", "port": 70000, "workDir": "a\nb"}, http.StatusUnprocessableEntity, `"port"`, `"workDir"`)
	assettest.Refuse(t, s.ClusterHarness, http.MethodPost, base, map[string]any{"name": "x", "hostIds": []string{a, "none"}}, http.StatusUnprocessableEntity, `"hostIds"`, "有 1 台主机不存在")
	assettest.Refuse(t, s.ClusterHarness, http.MethodPut, base+"/none", map[string]any{"name": "x"}, http.StatusNotFound)
	if save("订单", "java", http.StatusOK, http.MethodPut, base+"/"+java.ID); len(process.Hosts) != 0 {
		t.Fatalf("清空主机后 %+v", process)
	}

	// 删掉的主机从登记里消失，退役的还在。
	s.API(http.MethodPost, s.env+"/hosts/batch-delete", map[string]any{"hosts": []host.HostRevision{{ID: b, Revision: 1}}}, http.StatusOK, nil)
	page("filter[hostId]="+b, 0, 0)
	if got := states(); len(got) != 1 {
		t.Fatalf("删除主机后 %v", got)
	}
	s.API(http.MethodDelete, base+"/"+java.ID, nil, http.StatusOK, nil)
	s.API(http.MethodDelete, base+"/"+java.ID, nil, http.StatusNotFound, nil)
	if n := assettest.Audits(t, s.ClusterHarness, "cmdb.process.%"); n != 4 {
		t.Fatalf("审计 %d 条，应为 4", n)
	}
}

// 资产模型只读：八类资产，字段名称取自接口，数量按当前环境数。
func TestModelsPostgres(t *testing.T) {
	s := newSetup(t)
	id := s.host("a", "192.0.2.1", nil)
	s.post("/cmdb/processes", map[string]any{"name": "网关", "processName": "nginx", "hostIds": []string{id}})
	biz := s.post("/cmdb/topology", map[string]any{"level": "business", "name": "电商"}).ID
	cluster := s.post("/cmdb/topology", map[string]any{"level": "cluster", "parentId": biz, "name": "东区"}).ID
	s.post("/cmdb/topology", map[string]any{"level": "module", "parentId": cluster, "name": "订单"})
	corp := s.post("/master-data", map[string]any{"name": "集团"}).ID
	region := s.post("/master-data", map[string]any{"name": "华东", "parentId": corp}).ID
	s.post("/master-data", map[string]any{"name": "内网", "parentId": region})
	s.post("/master-data", map[string]any{"name": "外网", "parentId": region})
	var list definition.CMDBModelList
	s.API(http.MethodGet, s.env+"/cmdb/models", nil, http.StatusOK, &list)
	counts := map[string]int{}
	for _, m := range list.Items {
		counts[m.Code] = m.Count
	}
	want := map[string]int{"host": 1, "process": 1, "business": 1, "cluster": 1, "module": 1, "enterprise": 1, "region": 1, "zone": 2}
	if len(list.Items) != len(want) || !reflect.DeepEqual(counts, want) {
		t.Fatalf("资产统计 %v，应为 %v", counts, want)
	}
	for _, m := range list.Items {
		if len(m.Fields) == 0 || m.Fields[0].Name == "" {
			t.Errorf("%s 没有字段", m.Name)
		}
		for _, r := range m.Relations {
			if _, ok := counts[r.Model]; !ok {
				t.Errorf("%s 的关系指向不存在的 %s", m.Name, r.Model)
			}
		}
	}
}

// 新建和修改都要区分「目标不存在」和「数据库没有写入」。
func TestNamedAssetWritesPostgres(t *testing.T) {
	s := newSetup(t)
	hostID := s.host("orders", "192.0.2.44", nil)
	node := s.post("/cmdb/topology", map[string]any{"level": "business", "name": "订单"}).ID
	for _, tc := range []struct {
		table, path string
		fields      map[string]any
	}{
		{"cmdb_dynamic_groups", "/cmdb/dynamic-groups", map[string]any{"conditions": []any{}}},
		{"cmdb_processes", "/cmdb/processes", map[string]any{"processName": "orders", "port": 8080, "hostIds": []string{hostID}}},
		{"cmdb_region_rules", "/region-rules", map[string]any{"enabled": true, "priority": 2, "cidrs": []string{"192.0.2.0/24"}, "topologyNodeId": node}},
		{"cmdb_topology_nodes", "/cmdb/topology", map[string]any{"level": "business"}},
	} {
		t.Run(tc.table, func(t *testing.T) {
			path := s.env + tc.path
			skipped := func(verb, method, path string) {
				t.Helper()
				n := assettest.Audits(t, s.ClusterHarness, "cmdb.%")
				resume := testkit.SkipWrite(t, s.DB, verb, tc.table)
				status, _ := assettest.JSON(t, s.ClusterHarness, method, path, tc.fields)
				resume()
				if status != http.StatusInternalServerError || assettest.Audits(t, s.ClusterHarness, "cmdb.%") != n {
					t.Errorf("%s %s: HTTP %d or success audit", verb, tc.table, status)
				}
			}
			tc.fields["name"] = "新增"
			skipped("INSERT", http.MethodPost, path)
			var row struct{ ID, UpdatedAt string }
			s.API(http.MethodPost, path, tc.fields, http.StatusCreated, &row)
			tc.fields["name"] = "修改"
			if tc.table == "cmdb_topology_nodes" {
				tc.fields["expectedUpdatedAt"] = row.UpdatedAt
			}
			skipped("UPDATE", http.MethodPut, path+"/"+row.ID)
			s.API(http.MethodPut, path+"/missing", tc.fields, http.StatusNotFound, nil)
			s.API(http.MethodPut, path+"/"+row.ID, tc.fields, http.StatusOK, nil)
		})
	}
}
