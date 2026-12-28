package site_test

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"testing"

	"hiops/internal/cmdb/definition"
	"hiops/internal/cmdb/host"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

// 部署规划选了动态分组时，按分组现在匹配到的主机部署；主机进出分组不用再改规划。
func TestSitePlanDynamicGroupPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	env := "/api/v1/environments/" + h.EnvID
	addHost := func(name, address string) string {
		t.Helper()
		var v host.HostAssetView
		h.API(http.MethodPost, env+"/hosts", map[string]any{"hostName": name, "address": address, "lifecycleStatus": "active"}, http.StatusCreated, &v)
		return v.ID
	}
	addHost("auth-1", "192.0.2.41")
	second := addHost("auth-2", "192.0.2.42")
	addHost("other-1", "192.0.2.43")
	var group definition.CMDBDynamicGroup
	h.API(http.MethodPost, env+"/cmdb/dynamic-groups", map[string]any{
		"name": "认证主机", "conditions": []map[string]any{{"field": "hostName", "op": "contains", "value": "auth-"}},
	}, http.StatusCreated, &group)
	// Malformed, unrelated definitions must neither block this plan nor select every host.
	if _, err := h.EnvDB().Exec(`INSERT INTO cmdb_dynamic_groups(id,name,conditions,updated_by)
 VALUES('unused','未使用的分组','[{"field":"topologyNode","op":"equals","value":"missing"}]','op')`); err != nil {
		t.Fatal(err)
	}

	h.API(http.MethodPut, env+"/site/plan", map[string]any{
		"product": sampleproduct.ProductCode, "versionId": pv.ID,
		"bindings": []map[string]any{{"serviceName": "auth-svc", "hosts": []string{"other-1", "auth-1"}, "dynamicGroupId": group.ID, "replicas": 3}},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "jdbc:postgresql://127.0.0.1:5432/demo"},
			{"key": "DB_USERNAME", "scope": "environment", "value": "hiops"},
			{"key": "DB_PASSWORD", "scope": "environment", "value": "secret-pass", "sensitive": true},
		},
	}, http.StatusOK, nil)
	plan := func() (site.ServiceBinding, []string) {
		t.Helper()
		var view site.SitePlanView
		h.API(http.MethodGet, env+"/site/plan?product="+sampleproduct.ProductCode, nil, http.StatusOK, &view)
		generated := []string{}
		for _, name := range view.GeneratedHostParam["AUTH_SVC_HOSTS"].([]any) {
			generated = append(generated, name.(string))
		}
		return view.Bindings[0], generated
	}
	binding, generated := plan()
	if !slices.Equal(binding.Hosts, []string{"other-1", "auth-1"}) || !slices.Equal(binding.GroupHosts, []string{"auth-1", "auth-2"}) || !slices.Equal(generated, []string{"other-1", "auth-1", "auth-2"}) {
		t.Fatalf("plan %+v generated %v", binding, generated)
	}
	h.API(http.MethodPost, env+"/hosts/batch-lifecycle", map[string]any{"hosts": []host.HostRevision{{ID: second, Revision: 1}}, "status": "retired"}, http.StatusOK, nil)
	if _, generated = plan(); !slices.Equal(generated, []string{"other-1", "auth-1"}) {
		t.Fatalf("a retired host stays in the plan: %v", generated)
	}

	resp := h.DoRaw(http.MethodDelete, env+"/cmdb/dynamic-groups/"+group.ID, nil, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("deleting a group in use returned %d", resp.StatusCode)
	}
	// 若引用的分组消失，规划仍可读，预检必须拦住。
	if _, err := h.EnvDB().Exec(`DELETE FROM cmdb_dynamic_groups WHERE id=$1`, group.ID); err != nil {
		t.Fatal(err)
	}
	if binding, _ = plan(); !binding.GroupMissing {
		t.Fatalf("missing group not reported: %+v", binding)
	}
	var run site.PrecheckRun
	// 已丢失的分组可读，但不能重新绑定。其他有效字段也不能写入一半。
	req := sitePlanInput(sampleproduct.ProductCode)
	req.Bindings[0].DynamicGroupID = group.ID
	fields := decodeG05Fields(t, h.DoRaw(http.MethodPut, env+"/site/plan", req, nil), http.StatusUnprocessableEntity)
	if fields["bindings[0].dynamicGroupId"] == "" {
		t.Fatalf("missing group error: %v", fields)
	}
	if binding, _ = plan(); binding.ServiceName != "auth-svc" {
		t.Fatalf("invalid save changed bindings: %v", binding)
	}
	if saved, err := readSavedValues(t, h, req.Product); err != nil || saved["PORT"] != "" {
		t.Fatalf("failed binding wrote parameter: %v", err)
	}

	h.API(http.MethodPost, env+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &run)
	if !slices.ContainsFunc(run.Items, func(it site.PrecheckItem) bool {
		return it.Category == "planning_hosts" && it.Status == site.PrecheckFailed && it.ServiceName == "auth-svc"
	}) {
		t.Fatalf("precheck passed a deleted group: %+v", run.Items)
	}
}

func TestSitePlanConcurrentGroupDeletePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := *h.Server.SiteService()
	path := "/api/v1/environments/" + h.EnvID + "/cmdb/dynamic-groups"
	var group definition.CMDBDynamicGroup
	h.API(http.MethodPost, path, map[string]any{"name": "暂无匹配", "conditions": []any{}}, http.StatusCreated, &group)
	req := sitePlanInput("race")
	req.Bindings[0].DynamicGroupID = group.ID
	resolve := svc.GroupHosts
	deleted := make(chan int, 1)
	svc.GroupHosts = func(ctx context.Context, tx *sql.Tx, env string, ids []string, protect bool) (map[string][]string, error) {
		hosts, err := resolve(ctx, tx, env, ids, protect)
		if err != nil {
			return nil, err
		}
		// 分组已读出，规划尚未提交。删除必须等规划提交，再查一次引用。
		go func() {
			resp := h.DoRaw(http.MethodDelete, path+"/"+group.ID, nil, nil)
			resp.Body.Close()
			deleted <- resp.StatusCode
		}()
		waitForPlanWriter(t, tx)
		return hosts, nil
	}
	view, err := svc.SaveSitePlan(t.Context(), h.EnvID, req, "operator", "operator", "user")
	if err != nil || len(view.Bindings) != 1 || view.Bindings[0].GroupMissing {
		t.Fatalf("save group without matches: %v %v", view.Bindings, err)
	}
	if got := <-deleted; got != http.StatusConflict {
		t.Fatalf("deleted in-use group: %d", got)
	}
	req.Bindings[0].DynamicGroupID = ""
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", req, http.StatusOK, nil)
	h.API(http.MethodDelete, path+"/"+group.ID, nil, http.StatusOK, nil)
}
