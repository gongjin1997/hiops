package topology_test

import (
	"net/http"
	"sync"
	"testing"

	"hiops/internal/cmdb/topology"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

// 业务拓扑：同一个上级下不重名，不能移到自己下面，被用着时不能删，每次改动都有审计。
func TestTopologyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	base := env + "/cmdb/topology"
	node := func(parent, level, name string) map[string]any {
		return map[string]any{"parentId": parent, "level": level, "name": name, "description": ""}
	}
	edit := func(before topology.CMDBTopologyNode, parent, level, name string) map[string]any {
		body := node(parent, level, name)
		body["expectedUpdatedAt"] = before.UpdatedAt
		return body
	}
	create := func(parent, level, name string) (out topology.CMDBTopologyNode) {
		t.Helper()
		h.API(http.MethodPost, base, node(parent, level, name), http.StatusCreated, &out)
		return out
	}
	list := func() map[string]topology.CMDBTopologyNode {
		t.Helper()
		var out topology.CMDBTopologyNodeList
		h.API(http.MethodGet, base, nil, http.StatusOK, &out)
		byID := map[string]topology.CMDBTopologyNode{}
		for _, n := range out.Items {
			byID[n.ID] = n
		}
		return byID
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("新环境不该有业务节点：%+v", got)
	}

	shop, pay := create("", "business", "电商"), create("", "business", "支付")
	order, gateway := create(shop.ID, "cluster", "订单"), create(shop.ID, "cluster", "网关")
	create(pay.ID, "cluster", "网关") // 不同的上级下可以同名
	if order.ParentID != shop.ID || order.Level != "cluster" || order.UpdatedBy == "" {
		t.Fatalf("新建的节点不对：%+v", order)
	}

	assettest.Refuse(t, h, http.MethodPost, base, node(shop.ID, "cluster", "订单"), http.StatusUnprocessableEntity, `"name"`, "已有这个名称")
	assettest.Refuse(t, h, http.MethodPost, base, node("", "business", "电商"), http.StatusUnprocessableEntity, `"name"`)
	assettest.Refuse(t, h, http.MethodPost, base, node("none", "rack", " "), http.StatusUnprocessableEntity, `"name"`, `"level"`)
	assettest.Refuse(t, h, http.MethodPost, base, node("none", "module", "x"), http.StatusUnprocessableEntity, `"parentId"`)
	assettest.Refuse(t, h, http.MethodPut, base+"/"+shop.ID, edit(shop, order.ID, "business", "电商"), http.StatusUnprocessableEntity, `"parentId"`, "自己的下级")
	assettest.Refuse(t, h, http.MethodPut, base+"/"+shop.ID, edit(shop, shop.ID, "business", "电商"), http.StatusUnprocessableEntity, `"parentId"`)
	assettest.Refuse(t, h, http.MethodPut, base+"/none", node("", "business", "x"), http.StatusNotFound)

	// 改名、移动、换层级一次完成。
	assettest.Refuse(t, h, http.MethodPut, base+"/"+gateway.ID, node(order.ID, "module", "订单网关"), http.StatusUnprocessableEntity, "expectedUpdatedAt")
	h.API(http.MethodPut, base+"/"+gateway.ID, edit(gateway, order.ID, "module", "订单网关"), http.StatusOK, nil)
	assettest.Refuse(t, h, http.MethodPut, base+"/"+gateway.ID, edit(gateway, order.ID, "module", "过期更新"), http.StatusConflict, "业务节点已被修改")
	if got := list()[gateway.ID]; got.Name != "订单网关" || got.ParentID != order.ID || got.Level != "module" {
		t.Fatalf("移动后不对：%+v", got)
	}

	// 有下级、主机、规则、动态分组时都不能删，一次说清楚。
	h.API(http.MethodPost, env+"/hosts", map[string]any{"hostName": "t-1", "address": "10.1.0.1", "lifecycleStatus": "active", "topologyNodeId": order.ID}, http.StatusCreated, nil)
	h.API(http.MethodPost, env+"/region-rules", map[string]any{"name": "r", "priority": 1, "enabled": true, "hostnamePatterns": []string{"t-*"}, "topologyNodeId": order.ID}, http.StatusCreated, nil)
	h.API(http.MethodPost, env+"/cmdb/dynamic-groups", map[string]any{"name": "g", "conditions": []map[string]string{{"field": "topologyNode", "op": "equals", "value": order.ID}}}, http.StatusCreated, nil)
	assettest.Refuse(t, h, http.MethodDelete, base+"/"+order.ID, nil, http.StatusConflict, "“订单”还有1 个下级、1 台主机、1 条区域规则、1 个动态分组，不能删除")
	assettest.RefuseSkippedDelete(t, h, base+"/"+gateway.ID, "cmdb_topology_nodes", "cmdb.topology_node.delete")
	h.API(http.MethodDelete, base+"/"+gateway.ID, nil, http.StatusOK, nil)
	h.API(http.MethodDelete, base+"/"+gateway.ID, nil, http.StatusNotFound, nil)
	if n := assettest.Audits(t, h, "cmdb.topology_node.%"); n != 7 {
		t.Fatalf("审计 %d 条，应为 7", n)
	}

	// 两个人同时把对方放到自己的下级，只能成一个。
	left, right := create("", "business", "甲"), create("", "business", "乙")
	var done sync.WaitGroup
	codes := make([]int, 2)
	for i, move := range [][2]topology.CMDBTopologyNode{{left, right}, {right, left}} {
		done.Go(func() {
			codes[i], _ = assettest.JSON(t, h, http.MethodPut, base+"/"+move[0].ID, edit(move[0], move[1].ID, "cluster", move[0].Name))
		})
	}
	done.Wait()
	if codes[0]+codes[1] != http.StatusOK+http.StatusUnprocessableEntity {
		t.Fatalf("同时移动得到 %v", codes)
	}

	// 只读成员看得到，改不了；别的环境各是各的。
	reader := assettest.Member(t, h, "topo-reader", "read")
	reader.API(http.MethodGet, base, nil, http.StatusOK, nil)
	reader.API(http.MethodPost, base, node("", "business", "x"), http.StatusForbidden, nil)
	reader.API(http.MethodDelete, base+"/"+pay.ID, nil, http.StatusForbidden, nil)
	other := assettest.Environment(t, h, "topo-other")
	h.API(http.MethodDelete, "/api/v1/environments/"+other+"/cmdb/topology/"+pay.ID, nil, http.StatusNotFound, nil)
}

func TestDirectoryLocate(t *testing.T) {
	tree := topology.Directory{
		"a": {ID: "a", Name: "电商"}, "b": {ID: "b", ParentID: "a", Name: "网关"}, "c": {ID: "c", Name: "支付"}, "d": {ID: "d", ParentID: "c", Name: "网关"},
		"e": {ID: "e", ParentID: "b", Name: "边缘"},
	}
	if label := tree.Label("e"); label != "电商 / 网关 / 边缘" {
		t.Errorf("完整名称 %q", label)
	}
	for text, want := range map[string]string{"电商/网关": "b", " 支付 / 网关 ": "d", "边缘": "e", "网关": "", "没有": ""} {
		if id, reason := tree.Locate(text); id != want || (reason == "") != (want != "") {
			t.Errorf("%q 找到 %q %q", text, id, reason)
		}
	}
}
