package legacyappmodel

import (
	"reflect"
	"testing"
)

func TestEKSCreatePlanWireContract(t *testing.T) {
	plan := EKSPlan{"benifitAppid": "tenant", "appid": "local", "enterpriseid": "org", "accountid": "acct", "outParam": "result", "unregistered": "unused"}
	// Independent expected wire spelling, including the original mixed-case keys.
	models := []string{"category", "clusterName", "clusterDesc", "clusterType", "envCode", "regionCode", "azCode", "securityAreaCode", "isSupportStorage", "buyNum", "flavorName", "flavor", "bizTypeCode", "rootVolumeType", "dataVolumeType", "networkType", "mode", "kubeProxyMode", "cpuManagerPolicy", "createdBy"}
	keys := []string{"category", "cluster_name", "cluster_desc", "cluster_type", "env_code", "region_code", "az_code", "security_area_code", "isSupportStorage", "buy_num", "flavor_name", "flavor", "biz_type_code", "rootVolumeType", "dataVolumeType", "network_type", "mode", "kubeProxyMode", "cpuManagerPolicy", "created_by"}
	expected := map[string]string{}
	for i, key := range models {
		plan[key] = "value-" + key
		expected[keys[i]] = plan[key]
	}
	wanted := map[string]any{"data": map[string]any{"type": "cluster", "id": "tenant", "attributes": map[string]any{"plan": expected}}}
	if got := plan.runtimeBody(); !reflect.DeepEqual(got, wanted) {
		t.Fatalf("unexpected resolved cluster request: %#v", got)
	}
}
func TestEKSCreatePlanPreservesPresence(t *testing.T) {
	p := EKSPlan{"clusterDesc": "", "buyNum": "02"}
	actual := p.runtimeBody()["data"].(map[string]any)
	if _, ok := actual["id"]; ok {
		t.Fatal("missing benefit app emitted")
	}
	got := actual["attributes"].(map[string]any)["plan"]
	if !reflect.DeepEqual(got, map[string]string{"cluster_desc": "", "buy_num": "02"}) {
		t.Fatalf("wire values: %#v", got)
	}
	p["benifitAppid"] = ""
	if value, ok := p.runtimeBody()["data"].(map[string]any)["id"]; !ok || value != "" {
		t.Fatal("explicit empty benefit app missing")
	}
}
