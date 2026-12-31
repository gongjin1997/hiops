package environment_test

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"hiops/internal/environment"
	"hiops/internal/testkit"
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

func TestRegisterEnvironmentClusterOncePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	body := func(ns string) map[string]any {
		return map[string]any{"enabled": false, "config": map[string]any{"namespace": ns}}
	}
	register := func(env, namespace string) int {
		res := h.DoRaw(http.MethodPut, "/api/v1/environments/"+env+"/integrations/k8s_cluster", body(namespace), map[string]string{"If-None-Match": "*"})
		defer res.Body.Close()
		return res.StatusCode
	}
	// 另一事务已插入但未提交，第二个请求能通过登记前的存在性检查。等它实际阻塞在写入再提交。
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var concurrent int
	testkit.InTx(t, h.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO env_integrations(scope,kind,enabled,config) VALUES ($1,'k8s_cluster',false,'{"namespace":"first"}')`, h.EnvID); err != nil {
			return err
		}
		go func() {
			defer close(done)
			concurrent = register(h.EnvID, "concurrent")
		}()
		return testkit.WaitBlockedWriter(ctx, tx, done)
	})
	<-done
	if concurrent != http.StatusPreconditionFailed {
		t.Fatalf("concurrent registration status %d", concurrent)
	}
	if register("main", "independent") != http.StatusOK || register(h.EnvID, "second") != http.StatusPreconditionFailed {
		t.Fatal("registration must depend on the target environment")
	}
	path := "/api/v1/environments/" + h.EnvID + "/integrations/k8s_cluster"
	var saved environment.IntegrationView
	h.API(http.MethodGet, path, nil, http.StatusOK, &saved)
	if saved.Config["namespace"] != "first" {
		t.Fatal("a concurrent registration replaced an existing cluster")
	}
	h.API(http.MethodPut, path, body("changed"), http.StatusOK, &saved)
	if saved.Config["namespace"] != "changed" {
		t.Fatal("explicit edit did not persist")
	}
}
