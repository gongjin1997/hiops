package environment_test

import (
	"testing"

	"hiops/internal/environment"
	"hiops/internal/testkit/sampleproduct"
)

// The image address of a cluster: its own setting, else the registry of its environment, else the platform's.
func TestClusterImageAddressFollowsTheEnvironmentRegistry(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.API("PUT", "/api/v1/system/settings/security", map[string]any{
		"outboundStrict": true, "outboundAllowlist": []string{"127.0.0.1"},
	}, 200, nil)
	expect := func(want string) {
		t.Helper()
		got, ok, err := environment.ResolveK8sCluster(t.Context(), h.DB, "", h.EnvID)
		if err != nil || !ok || got.ImageRegistryHost != want {
			t.Fatalf("image address %q (found %v, %v), want %q", got.ImageRegistryHost, ok, err, want)
		}
	}
	save := func(scope, kind, config string) {
		t.Helper()
		if _, err := h.DB.Exec(`INSERT INTO env_integrations(scope,kind,config) VALUES($1,$2,$3)
ON CONFLICT (scope,kind) DO UPDATE SET config=excluded.config`, scope, kind, config); err != nil {
			t.Fatal(err)
		}
	}

	save(h.EnvID, "k8s_cluster", `{"apiServer":"https://cluster.invalid","namespace":"lab"}`)
	expect("")
	save("platform", "oci_registry", `{"url":"https://platform.invalid","namespace":"shared","mode":"anonymous"}`)
	expect("platform.invalid/shared")
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/registry", map[string]any{
		"url": "https://127.0.0.1:5443", "namespace": "team", "mode": "anonymous", "revision": 0,
	}, 200, nil)
	expect("127.0.0.1:5443/team")
	save(h.EnvID, "k8s_cluster", `{"apiServer":"https://cluster.invalid","namespace":"lab","imageRegistryHost":"own.invalid/x"}`)
	expect("own.invalid/x")
}
