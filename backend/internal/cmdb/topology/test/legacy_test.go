package topology_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

type definitionDoc = map[string]any

func TestCMDBV1ListTopologyBuiltinAndTreeCompatPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	// 1. Fresh environment must expose initial idle group with name="空闲分组" while keeping objName/objId/instId/groupType.
	var list struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), nil, http.StatusOK, &list)
	var idleNode map[string]any
	for _, n := range list.Items {
		if n["objName"] == "空闲分组" {
			idleNode = n
			break
		}
	}
	if idleNode == nil {
		t.Fatalf("expected initial seeded idle group in topology list, got %#v", list.Items)
	}
	if idleNode["name"] != "空闲分组" {
		t.Fatalf("expected initial idle group name='空闲分组', got %#v", idleNode["name"])
	}
	if idleNode["objId"] != "m_tenant" || idleNode["appid"] != "cmdb_system" || idleNode["instId"] == "" {
		t.Fatalf("legacy fields not preserved on idle group: %#v", idleNode)
	}
	if _, hasLevel := idleNode["level"]; hasLevel && idleNode["level"] != "" {
		t.Fatalf("idle group m_tenant should not be forced into a business level, got %#v", idleNode["level"])
	}

	// 2. Create canonical v1 business -> cluster -> module nodes plus legacy migrated/nested BizGroup tree nodes.
	var biz, cluster, mod struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), map[string]any{
		"name":        "交易业务",
		"level":       "business",
		"description": "核心交易",
	}, http.StatusCreated, &biz)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), map[string]any{
		"name":     "东区集群",
		"parentId": biz.ID,
		"level":    "cluster",
	}, http.StatusCreated, &cluster)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), map[string]any{
		"name":     "记账模块",
		"parentId": cluster.ID,
		"level":    "module",
	}, http.StatusCreated, &mod)

	envDB := h.EnvDB()
	legacyTreePayload := map[string]any{
		"id":        "legacy-biz-tree-82",
		"instId":    "inst-root-82",
		"instName":  "legacy-root",
		"objId":     "m_biz",
		"objName":   "遗留业务树根",
		"appid":     envID,
		"type":      1,
		"groupType": 1,
		"child": []map[string]any{
			{
				"instId":   "inst-child-82",
				"instName": "遗留集群子节点",
				"objId":    "m_set",
				"child": []map[string]any{
					{
						"instId":  "inst-leaf-82",
						"objId":   "m_module",
						"objName": "遗留模块叶节点",
					},
				},
			},
		},
	}
	legacyRaw, _ := json.Marshal(legacyTreePayload)
	if _, err := envDB.Exec(`INSERT INTO cmdb_topology_nodes(id, payload) VALUES
		('legacy-biz-tree-82', $1::jsonb),
		('legacy-null-node-82', jsonb_build_object('id','legacy-null-node-82','name',NULL,'appid',$2::text)),
		('foreign-topo-82', '{"id":"foreign-topo-82","name":"跨环境拓扑","appid":"other-env-appid"}'::jsonb)`, string(legacyRaw), envID); err != nil {
		t.Fatalf("seed legacy topology nodes: %v", err)
	}

	list.Items = nil
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), nil, http.StatusOK, &list)
	byID := map[string]map[string]any{}
	for _, n := range list.Items {
		id, _ := n["id"].(string)
		if _, ok := n["name"].(string); !ok {
			t.Fatalf("topology node %s has non-string name: %#v", id, n["name"])
		}
		byID[id] = n
	}
	if _, leaked := byID["foreign-topo-82"]; leaked {
		t.Fatal("foreign appid topology node leaked into current environment topology list")
	}
	if byID[mod.ID] == nil || byID[mod.ID]["name"] != "记账模块" || byID[mod.ID]["parentId"] != cluster.ID || byID[mod.ID]["level"] != "module" {
		t.Fatalf("unexpected v1 module node: %#v", byID[mod.ID])
	}
	if byID["legacy-null-node-82"] == nil || byID["legacy-null-node-82"]["name"] != "" {
		t.Fatalf("expected string fallback on null topology node, got %#v", byID["legacy-null-node-82"])
	}

	legacyNode := byID["legacy-biz-tree-82"]
	if legacyNode == nil {
		t.Fatal("missing legacy-biz-tree-82 in topology list")
	}
	if legacyNode["name"] != "遗留业务树根" || legacyNode["level"] != "business" || legacyNode["objName"] != "遗留业务树根" || legacyNode["instName"] != "legacy-root" {
		t.Fatalf("unexpected normalized legacy root node: %#v", legacyNode)
	}
	children, ok := legacyNode["child"].([]any)
	if !ok || len(children) != 1 {
		t.Fatalf("expected 1 nested child node, got %#v", legacyNode["child"])
	}
	child0, _ := children[0].(map[string]any)
	if child0["name"] != "遗留集群子节点" || child0["level"] != "cluster" || child0["instName"] != "遗留集群子节点" {
		t.Fatalf("unexpected normalized child0: %#v", child0)
	}
	grandChildren, ok := child0["child"].([]any)
	if !ok || len(grandChildren) != 1 {
		t.Fatalf("expected 1 nested grandchild node, got %#v", child0["child"])
	}
	leaf0, _ := grandChildren[0].(map[string]any)
	if leaf0["name"] != "遗留模块叶节点" || leaf0["level"] != "module" || leaf0["objName"] != "遗留模块叶节点" {
		t.Fatalf("unexpected normalized leaf0: %#v", leaf0)
	}
}
