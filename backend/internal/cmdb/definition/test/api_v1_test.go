package definition_test

import (
	"fmt"
	"net/http"
	"testing"

	"hiops/internal/cmdb/definition"
	"hiops/internal/testkit/sampleproduct"
)

func TestCMDBAssetsV1ModelsTopologyProcessesDynamicGroupsAndAccountsP507Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	envID := h.EnvID

	// 1. Asset models CRUD.
	var model struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/models", envID), map[string]any{
		"code":        "app_cluster",
		"name":        "应用集群模型",
		"groupName":   "业务资源",
		"description": "P5-07 模型测试",
	}, http.StatusCreated, &model)
	if model.ID == "" || model.Code != "app_cluster" {
		t.Fatalf("unexpected created model: %+v", model)
	}
	var modelsList struct {
		Items []map[string]any `json:"items"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/models", envID), nil, http.StatusOK, &modelsList)
	if len(modelsList.Items) == 0 {
		t.Fatal("expected at least 1 model in list")
	}

	// 2. Business topology CRUD.
	var topo struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), map[string]any{
		"name":  "核心交易集群",
		"level": "cluster",
	}, http.StatusCreated, &topo)
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/topology", envID), nil, http.StatusOK, nil)

	// 3. Processes CRUD.
	var proc struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/processes", envID), map[string]any{
		"name":        "订单接口服务进程",
		"processName": "order-api",
		"port":        18080,
		"workDir":     "/opt/sample-erp/order-api",
	}, http.StatusCreated, &proc)
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/processes", envID), nil, http.StatusOK, nil)

	// 4. Dynamic groups match this environment's active host ledger (not orphan node_agents).
	var dg definition.CMDBDynamicGroupResult
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/dynamic-groups", envID), map[string]any{
		"name":       "样例节点分组",
		"conditions": []map[string]string{{"field": "hostName", "op": "contains", "value": "sample-node"}, {"field": "topologyNode", "op": "equals", "value": topo.ID}},
	}, http.StatusCreated, &dg)
	// Before the node is registered in the host ledger, dynamic groups must not pull orphan node_agents.
	members := definitionURL(envID, "dynamic-groups") + "/" + dg.ID + "/members"
	var group definition.CMDBGroupMembers
	h.API("GET", members, nil, 200, &group)
	if dg.MatchedCount != 0 || group.Total != 0 || len(group.Items) != 0 {
		t.Fatalf("unexpected orphan node: %v", group.Items)
	}
	// Register the host in this environment's host ledger and confirm dynamic group readback matches it.
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/hosts", envID), map[string]any{
		"hostName":       h.Agents[0].Name,
		"address":        h.Agents[0].Address,
		"topologyNodeId": topo.ID,
	}, http.StatusCreated, nil)
	h.API("GET", members, nil, 200, &group)
	if group.Total != 1 || len(group.Items) != 1 || group.Items[0].HostName != h.Agents[0].Name {
		t.Fatalf("group after registration: %v", group.Items)
	}

	// 5. 资产系统账号接口已删除（和“运维作业 › 执行账号”重复）：原地址不再提供。
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		gone := h.DoRaw(method, fmt.Sprintf("/api/v1/environments/%s/cmdb/system-accounts", envID), map[string]any{"username": "ops-deploy"}, nil)
		_ = gone.Body.Close()
		if gone.StatusCode != http.StatusNotFound && gone.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s system-accounts should be gone, got %d", method, gone.StatusCode)
		}
	}

	// 6. Verify existing hosts & region-rules endpoints respond cleanly and writes produced env audit records.
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/hosts", envID), nil, http.StatusOK, nil)
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/region-rules", envID), nil, http.StatusOK, nil)

	var auditCnt int
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_type='cmdb'`, envID).Scan(&auditCnt); err != nil || auditCnt < 4 {
		t.Fatalf("expected >=4 cmdb audit events, got %d err=%v", auditCnt, err)
	}
}
