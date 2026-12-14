package catalog_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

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
		"name":    "核心交易集群",
		"level":   "cluster",
		"hostIds": []string{h.Agents[0].Name},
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
		"hostNames":   []string{h.Agents[0].Name},
	}, http.StatusCreated, &proc)
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/processes", envID), nil, http.StatusOK, nil)

	// 4. Dynamic groups match this environment's active host ledger (not orphan node_agents).
	var dg struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/dynamic-groups", envID), map[string]any{
		"name":         "样例节点分组",
		"matchField":   "hostName",
		"matchPattern": "sample-node",
	}, http.StatusCreated, &dg)
	// Before the node is registered in the host ledger, dynamic groups must not pull orphan node_agents.
	respBefore := h.DoRaw(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/dynamic-groups", envID), nil, nil)
	rawBefore, _ := io.ReadAll(respBefore.Body)
	_ = respBefore.Body.Close()
	if respBefore.StatusCode != http.StatusOK || strings.Contains(string(rawBefore), h.Agents[0].Name) {
		t.Fatalf("expected orphan node_agents %s not to match before host ledger registration (%d): %s", h.Agents[0].Name, respBefore.StatusCode, rawBefore)
	}
	// Register the host in this environment's host ledger and confirm dynamic group readback matches it.
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/hosts", envID), map[string]any{
		"hostName": h.Agents[0].Name,
		"address":  h.Agents[0].Address,
	}, http.StatusCreated, nil)
	resp := h.DoRaw(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/dynamic-groups", envID), nil, nil)
	rawDG, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(rawDG), h.Agents[0].Name) {
		t.Fatalf("expected dynamic group preview to match host ledger entry %s (%d): %s", h.Agents[0].Name, resp.StatusCode, rawDG)
	}

	// 5. System accounts CRUD: credential is encrypted & writeOnly (never returned in POST or GET!).
	const secretPass = "CmdbSysAcctSecret!998"
	respAcct := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/cmdb/system-accounts", envID), map[string]any{
		"username": "ops-deploy",
		"authType": "password",
		"password": secretPass,
	}, nil)
	rawAcct, _ := io.ReadAll(respAcct.Body)
	_ = respAcct.Body.Close()
	if respAcct.StatusCode != http.StatusCreated || strings.Contains(string(rawAcct), secretPass) || !strings.Contains(string(rawAcct), `"hasCredential":true`) {
		t.Fatalf("unexpected system account create response (%d): %s", respAcct.StatusCode, rawAcct)
	}
	respAcctList := h.DoRaw(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/cmdb/system-accounts", envID), nil, nil)
	rawAcctList, _ := io.ReadAll(respAcctList.Body)
	_ = respAcctList.Body.Close()
	if respAcctList.StatusCode != http.StatusOK || strings.Contains(string(rawAcctList), secretPass) {
		t.Fatalf("system account GET leaked secret or failed (%d): %s", respAcctList.StatusCode, rawAcctList)
	}

	// 6. Verify existing hosts & region-rules endpoints respond cleanly and writes produced env audit records.
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/hosts", envID), nil, http.StatusOK, nil)
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/region-rules", envID), nil, http.StatusOK, nil)

	var auditCnt int
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_type='cmdb'`, envID).Scan(&auditCnt); err != nil || auditCnt < 5 {
		t.Fatalf("expected >=5 cmdb audit events, got %d err=%v", auditCnt, err)
	}
}
