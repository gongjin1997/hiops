package host_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/cmdb/host"
	"hiops/internal/store"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

// 单台编辑和两个批量接口：旧版本、已接入、已退役、节点不存在都挡得住；有一台不行时整批不变；每次改动都有审计。
func TestHostEditAndBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	add := func(name, address string) (v host.HostAssetView) {
		t.Helper()
		doHostJSON(t, h, http.MethodPost, env+"/hosts", map[string]any{"hostName": name, "address": address}, http.StatusCreated, &v)
		return v
	}
	get := func(id string) (v host.HostAssetView) {
		t.Helper()
		doHostJSON(t, h, http.MethodGet, env+"/hosts/"+id, nil, http.StatusOK, &v)
		return v
	}
	refused := func(method, path string, body map[string]any, status int, want string) {
		t.Helper()
		got, raw := assettest.JSON(t, h, method, env+path, body)
		if got != status || !strings.Contains(string(raw), want) {
			t.Fatalf("%s %s returned %d %s, want %d with %q", method, path, got, raw, status, want)
		}
	}
	audits := func(action string) (n int) {
		t.Helper()
		if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action=$2`, h.EnvID, action).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var shop, order struct{ ID string }
	doHostJSON(t, h, http.MethodPost, env+"/cmdb/topology", map[string]any{"name": "电商"}, http.StatusCreated, &shop)
	doHostJSON(t, h, http.MethodPost, env+"/cmdb/topology", map[string]any{"name": "订单", "parentId": shop.ID}, http.StatusCreated, &order)
	a, b, c := add("edit-a", "192.0.2.11"), add("edit-b", "192.0.2.12"), add("edit-c", "192.0.2.13")

	// 编辑：改名、归类、标签一次完成；没写的字段不动，空串才清空。
	var edited host.HostAssetView
	doHostJSON(t, h, http.MethodPut, env+"/hosts/"+a.ID, map[string]any{"revision": a.Revision, "hostName": "edit-a1", "description": "主库",
		"topologyNodeId": order.ID, "labels": map[string]string{"用途": "压测"}}, http.StatusOK, &edited)
	if edited.HostName != "edit-a1" || edited.Address != a.Address || edited.Description != "主库" || edited.TopologyNodeID != order.ID ||
		edited.Labels["用途"] != "压测" || edited.Revision == a.Revision {
		t.Fatalf("edit left %+v", edited)
	}
	doHostJSON(t, h, http.MethodPut, env+"/hosts/"+a.ID, map[string]any{"revision": edited.Revision, "description": "", "topologyNodeId": ""}, http.StatusOK, nil)
	edited = get(a.ID) // 空的字段不在回答里，要用新变量接
	if edited.Description != "" || edited.TopologyNodeID != "" || edited.HostName != "edit-a1" || edited.Labels["用途"] != "压测" {
		t.Fatalf("clearing left %+v", edited)
	}
	refused(http.MethodPut, "/hosts/"+a.ID, map[string]any{"revision": a.Revision, "description": "旧"}, http.StatusConflict, "")
	refused(http.MethodPut, "/hosts/"+a.ID, map[string]any{"revision": edited.Revision, "hostName": "edit-b"}, http.StatusUnprocessableEntity, `"hostName"`)
	refused(http.MethodPut, "/hosts/"+a.ID, map[string]any{"revision": edited.Revision, "topologyNodeId": "none"}, http.StatusUnprocessableEntity, `"topologyNodeId"`)
	refused(http.MethodPut, "/hosts/"+a.ID, map[string]any{"revision": edited.Revision, "lifecycleStatus": "retired"}, http.StatusUnprocessableEntity, `"lifecycleStatus"`)
	if got := audits("cmdb.host.update"); got != 2 {
		t.Fatalf("%d edits audited, want 2", got)
	}

	// 接入了 hiops-agent，名称和 IP 不能再改，别的可以。
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen,host_asset_id)
 VALUES($1,$2,'edit-b','192.0.2.12','staging',$3,now(),$4)`, "edit-node", h.EnvID, store.UID(), b.ID); err != nil {
		t.Fatal(err)
	}
	b = get(b.ID)
	refused(http.MethodPut, "/hosts/"+b.ID, map[string]any{"revision": b.Revision, "address": "192.0.2.99"}, http.StatusUnprocessableEntity, `"address"`)
	doHostJSON(t, h, http.MethodPut, env+"/hosts/"+b.ID, map[string]any{"revision": b.Revision, "description": "已接入"}, http.StatusOK, &b)

	// 批量归类：没变化的不算；有一台不存在，一台都不动。
	all := []string{a.ID, b.ID, c.ID}
	var result host.HostBatchResult
	doHostJSON(t, h, http.MethodPost, env+"/hosts/batch-assign", map[string]any{"ids": all, "topologyNodeId": order.ID}, http.StatusOK, &result)
	if result.Changed != 3 || get(c.ID).TopologyNodeID != order.ID {
		t.Fatalf("assign changed %d", result.Changed)
	}
	doHostJSON(t, h, http.MethodPost, env+"/hosts/batch-assign", map[string]any{"ids": all, "topologyNodeId": order.ID}, http.StatusOK, &result)
	if result.Changed != 0 || audits("cmdb.host.assign") != 3 {
		t.Fatalf("repeating changed %d, audited %d", result.Changed, audits("cmdb.host.assign"))
	}
	refused(http.MethodPost, "/hosts/batch-assign", map[string]any{"ids": append(all[:2:2], "missing"), "topologyNodeId": shop.ID}, http.StatusNotFound, "")
	refused(http.MethodPost, "/hosts/batch-assign", map[string]any{"ids": all}, http.StatusUnprocessableEntity, "请至少选择一项")
	if got := get(a.ID).TopologyNodeID; got != order.ID {
		t.Fatalf("a refused batch still moved a host to %q", got)
	}

	// 批量退役：在用的挡住整批；归还以后一起退役，节点跟着退役。
	var usage host.HostReqView
	doHostJSON(t, h, http.MethodPost, env+"/hosts/"+c.ID+"/requests", map[string]any{"purpose": "压测"}, http.StatusCreated, &usage)
	retire := map[string]any{"ids": all, "status": "retired", "reason": "下架"}
	refused(http.MethodPost, "/hosts/batch-lifecycle", retire, http.StatusConflict, "edit-c")
	if got := get(a.ID).LifecycleStatus; got != "active" {
		t.Fatalf("a refused batch still set %q", got)
	}
	doHostJSON(t, h, http.MethodPost, fmt.Sprintf("%s/hosts/%s/requests/%s/return", env, c.ID, usage.ID), map[string]any{"reason": "用完了"}, http.StatusOK, nil)
	doHostJSON(t, h, http.MethodPost, env+"/hosts/batch-lifecycle", retire, http.StatusOK, &result)
	var nodeRetired bool
	if err := h.DB.QueryRow(`SELECT retired_at IS NOT NULL FROM node_agents WHERE id='edit-node'`).Scan(&nodeRetired); err != nil {
		t.Fatal(err)
	}
	if result.Changed != 3 || get(b.ID).LifecycleStatus != "retired" || !nodeRetired {
		t.Fatalf("retiring changed %d, node retired %v", result.Changed, nodeRetired)
	}
	refused(http.MethodPut, "/hosts/"+a.ID, map[string]any{"revision": get(a.ID).Revision, "description": "x"}, http.StatusConflict, "已退役")
	refused(http.MethodPost, "/hosts/batch-assign", map[string]any{"ids": all, "topologyNodeId": shop.ID}, http.StatusConflict, "已退役")

	// 只读成员三个接口都不能用。
	viewer, viewerID := loginHostUser(t, h, "host_edit_view_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", h.EnvID, viewerID), map[string]string{"role": "viewer"}, http.StatusOK, nil)
	for path, method := range map[string]string{"/hosts/" + a.ID: http.MethodPut, "/hosts/batch-assign": http.MethodPost, "/hosts/batch-lifecycle": http.MethodPost} {
		if got, raw := assettest.JSON(t, viewer, method, env+path, retire); got != http.StatusForbidden {
			t.Fatalf("a viewer calling %s got %d %s", path, got, raw)
		}
	}
}
