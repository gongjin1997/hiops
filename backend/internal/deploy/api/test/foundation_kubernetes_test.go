package api_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"hiops/internal/deploy/foundation"
	"hiops/internal/testkit/sampleproduct"
)

func TestFoundationKubernetesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := configURL(h) + "/foundations"
	const preset = "kubeadm-1.37"
	all := softwareCatalog(h).Presets
	idx := slices.IndexFunc(all, func(p foundation.FoundationPreset) bool { return p.Code == preset })
	if idx < 0 || all[idx].RequiredUser != "root" || all[idx].LocalOnly {
		t.Fatal("missing cluster preset or required user")
	}
	setup := foundation.FoundationSetup{Preset: preset, ExecuteUser: "deploy"}
	users := "/api/v1/environments/" + h.EnvID + "/ops/accounts"
	h.API("POST", users, stepMap{"name": "业务账号", "username": "deploy"}, 201, nil)
	h.API("POST", path, setup, 422, nil)
	setup.ExecuteUser = "root"
	h.API("POST", path, setup, 422, nil)
	h.API("POST", users, stepMap{"name": "集群安装", "username": "root"}, 201, nil)
	var p foundation.FoundationPlan
	h.API("POST", path, setup, 201, &p)
	if !p.Available || !p.RequiresMedia || p.LocalOnly || p.InstallUser != "root" || p.CheckUser != "root" ||
		p.Version != "1.37.4" || !slices.Equal(p.Outputs, []string{"KUBE_HOST", "KUBE_PORT"}) {
		t.Fatalf("unexpected preset: %+v", p)
	}
	fields := map[string]string{}
	for _, v := range p.InstallInputs {
		if !v.Required || v.Label == "" {
			t.Fatal("incomplete field", v.Key)
		}
		fields[v.Key] = v.DefaultValue
	}
	if !maps.Equal(fields, map[string]string{"KUBE_HOST": "", "KUBE_PORT": "6443", "POD_CIDR": "10.244.0.0/16", "SERVICE_CIDR": "10.96.0.0/16"}) {
		t.Fatal(fields)
	}
	if len(p.CheckInputs) != 2 || p.CheckInputs[0].Key != "KUBE_HOST" || p.CheckInputs[1].Key != "KUBE_PORT" {
		t.Fatal("recheck should only need the API endpoint")
	}
	for _, tc := range []struct{ key, value, issue string }{
		{"KUBE_HOST", "127.0.0.1", "控制面 IPv4"},
		{"KUBE_PORT", "2379", "端口与集群组件端口冲突"},
		{"POD_CIDR", "10.42.0.0/16", "不包含控制面地址"},
		{"SERVICE_CIDR", "10.244.1.0/24", "互不重叠"},
		{"SERVICE_CIDR", "10.42.1.1/16", "请填写 IPv4 网段"},
	} {
		params := map[string]string{"KUBE_HOST": "10.42.0.11", tc.key: tc.value}
		request := foundation.FoundationStart{PlanID: p.ID, Action: foundation.Install, Host: "first", Name: "control", Parameters: params}
		var response struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		h.API("POST", path+"/instances", request, 422, &response)
		if !strings.Contains(response.Error.Message, tc.issue) {
			t.Fatalf("%s: %s", tc.value, response.Error.Message)
		}
	}
	if len(softwareCatalog(h).Instances) != 0 {
		t.Fatal("invalid networks staged an installation")
	}
}
