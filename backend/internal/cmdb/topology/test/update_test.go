package topology_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func TestTopologyUpdateMovesNodePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	shop, pay := addTopo(t, h, "电商", ""), addTopo(t, h, "支付", "")
	order := addTopo(t, h, "订单", shop)
	gateway := addTopo(t, h, "网关", order)
	at := func(id string) string { return topoURL(h) + "/" + url.PathEscape(id) }

	var got struct{ ID, Name, ParentID, Level, Description, UpdatedBy string }
	raw := topoCall(t, h, "PUT", at(order), topologyDoc{
		"expectedName": "订单", "name": " 交易 ", "parentId": pay, "level": "cluster", "description": "收单和退款",
	}, 200)
	if json.Unmarshal(raw, &got) != nil || got.ID != order || got.Name != "交易" || got.ParentID != pay ||
		got.Level != "cluster" || got.Description != "收单和退款" || got.UpdatedBy == "" {
		t.Fatalf("修改结果不对：%s", raw)
	}
	// 没给的字段不改；空字符串表示移到最上层。
	topoCall(t, h, "PUT", at(order), topologyDoc{"expectedName": "交易", "name": "交易", "parentId": ""}, 200)
	var page struct{ Items []topologyDoc }
	if json.Unmarshal(topoCall(t, h, "GET", topoURL(h), nil, 200), &page) != nil {
		t.Fatal("读不出业务拓扑")
	}
	seen := map[string]topologyDoc{}
	for _, node := range page.Items {
		seen[node["id"].(string)] = node
	}
	if n := seen[order]; n["parentId"] != "" || n["level"] != "cluster" || n["description"] != "收单和退款" || n["editable"] != true {
		t.Fatalf("移动后的节点不对：%v", n)
	}
	if seen[gateway]["parentId"] != order {
		t.Fatal("移动节点把它的下级丢了")
	}

	for name, tc := range map[string]struct {
		id     string
		body   topologyDoc
		status int
		text   string
	}{
		"移到自己下面":  {order, topologyDoc{"expectedName": "交易", "name": "交易", "parentId": order}, 422, "自己的下级"},
		"移到自己的下级": {order, topologyDoc{"expectedName": "交易", "name": "交易", "parentId": gateway}, 422, "自己的下级"},
		"上级不存在":   {order, topologyDoc{"expectedName": "交易", "name": "交易", "parentId": "nobody"}, 422, "独立父节点"},
		"原名已经变了":  {order, topologyDoc{"expectedName": "订单", "name": "交易"}, 409, "节点名称已变更"},
		"名称是空的":   {order, topologyDoc{"expectedName": "交易", "name": " "}, 422, "拓扑节点名称"},
		"没有这个节点":  {"nobody", topologyDoc{"expectedName": "交易", "name": "交易"}, 404, "拓扑节点不存在"},
		"有不认识的字段": {order, topologyDoc{"expectedName": "交易", "name": "交易", "hostIds": []string{}}, 422, "hostIds"},
	} {
		if raw := topoCall(t, h, "PUT", at(tc.id), tc.body, tc.status); !strings.Contains(string(raw), tc.text) {
			t.Errorf("%s：没有说明原因：%s", name, raw)
		}
	}

	var audits int
	if err := h.EnvDB().QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='cmdb.topology.update'
 AND resource_id=$2 AND outcome='success'`, h.EnvID, order).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("审计条数 %d（%v），应当只有两次成功的修改", audits, err)
	}
	var moved string
	if err := h.EnvDB().QueryRow(`SELECT detail->'changes'->'上级'->>'to' FROM audit_env_events WHERE environment_id=$1
 AND action='cmdb.topology.update' ORDER BY id LIMIT 1`, h.EnvID).Scan(&moved); err != nil || moved != "支付" {
		t.Fatalf("审计里的上级应当写名称，得到 %q（%v）", moved, err)
	}
}
