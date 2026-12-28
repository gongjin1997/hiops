package site_test

import (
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
		h.API(http.MethodPost, env+"/hosts", map[string]any{"hostName": name, "address": address}, http.StatusCreated, &v)
		return v.ID
	}
	addHost("auth-1", "192.0.2.41")
	second := addHost("auth-2", "192.0.2.42")
	addHost("other-1", "192.0.2.43")
	var group definition.CMDBDynamicGroupResult
	h.API(http.MethodPost, env+"/cmdb/dynamic-groups", map[string]any{
		"name": "认证主机", "conditions": []map[string]any{{"field": "hostName", "op": "contains", "value": "auth-"}},
	}, http.StatusCreated, &group)
	// Malformed, unrelated definitions must neither block this plan nor select every host.
	if _, err := h.EnvDB().Exec(`INSERT INTO cmdb_dynamic_groups(id,payload) VALUES('unused',jsonb_build_object('id','unused','appid',$1::text,'conditions',null))`, h.EnvServer().LegacyAppID()); err != nil {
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
	h.API(http.MethodPut, env+"/hosts/"+second+"/lifecycle", map[string]any{"revision": 1, "status": "retired"}, http.StatusOK, nil)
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
	h.API(http.MethodPost, env+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &run)
	if !slices.ContainsFunc(run.Items, func(it site.PrecheckItem) bool {
		return it.Category == "planning_hosts" && it.Status == site.PrecheckFailed && it.ServiceName == "auth-svc"
	}) {
		t.Fatalf("precheck passed a deleted group: %+v", run.Items)
	}
}
