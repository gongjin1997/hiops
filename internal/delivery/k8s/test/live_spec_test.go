package k8s_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/testkit/sampleproduct"
)

// P6-04：服务目录 › 现网实例按需读集群里的运行规格。没登记集群 422，类型、名称、命名空间不合规则 422，
// 集群里没有这个工作负载 404，Deployment 和 StatefulSet 都能读回副本数、镜像和第一个容器的资源规格。
func TestLiveWorkloadSpecValidationNotFoundAndReadPostgres(t *testing.T) {
	fake := newFakeK8sServer("live-spec-token")
	defer fake.close()
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	url := func(name, query string) string {
		return fmt.Sprintf("/api/v1/environments/%s/k8s/workloads/%s/live-spec%s", envID, name, query)
	}
	expect := func(path string, status int, contains ...string) []byte {
		t.Helper()
		resp, body := doJSON(t, h, http.MethodGet, path, nil)
		if resp.StatusCode != status {
			t.Fatalf("GET %s: want %d, got %d: %s", path, status, resp.StatusCode, body)
		}
		for _, part := range contains {
			if !strings.Contains(string(body), part) {
				t.Fatalf("GET %s: body lacks %q: %s", path, part, body)
			}
		}
		return body
	}

	expect(url("api", ""), http.StatusUnprocessableEntity, "Kubernetes 集群")

	h.AllowLocalOutbound()
	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
  - name: site
    cluster:
      server: %s
contexts:
  - name: default
    context:
      cluster: site
      user: reader
      namespace: sample-erp
users:
  - name: reader
    user:
      token: live-spec-token
`, fake.srv.URL)
	resp, body := doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), map[string]any{
		"enabled": true, "config": map[string]any{"rolloutTimeoutSeconds": 30},
		"credentials": map[string]any{"kubeconfig": kubeconfig},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register cluster: %d %s", resp.StatusCode, body)
	}

	for _, tc := range []struct{ path, field string }{
		{url("api", "?kind=Secret"), `"field":"kind"`},
		{url("api", "?kind=DaemonSet"), `"field":"kind"`},
		{url("Bad_Name", ""), `"field":"name"`},
		{url("api", "?namespace=kube.system"), `"field":"namespace"`},
		{url("api", "?namespace="+strings.Repeat("a", 64)), `"field":"namespace"`},
	} {
		expect(tc.path, http.StatusUnprocessableEntity, tc.field)
	}
	expect(url("missing", ""), http.StatusNotFound, "集群中未找到工作负载 Deployment/sample-erp/missing")

	workload := func(kind, ns, name string, replicas, ready int) map[string]any {
		return map[string]any{
			"apiVersion": "apps/v1", "kind": kind,
			"metadata": map[string]any{"name": name, "namespace": ns, "generation": 4},
			"spec": map[string]any{"replicas": replicas, "template": map[string]any{"spec": map[string]any{"containers": []any{
				map[string]any{"name": "main", "image": "registry.local/" + name + ":2.0.0", "resources": map[string]any{
					"requests": map[string]any{"cpu": "500m", "memory": "512Mi"},
					"limits":   map[string]any{"cpu": "1", "memory": "1Gi"},
				}},
				map[string]any{"name": "sidecar", "image": "registry.local/agent:1.0"},
			}}}},
			"status": map[string]any{"readyReplicas": ready},
		}
	}
	fake.mu.Lock()
	fake.objects["Deployment/sample-erp/api"] = workload("Deployment", "sample-erp", "api", 3, 2)
	fake.objects["StatefulSet/data/db.main"] = workload("StatefulSet", "data", "db.main", 2, 2)
	fake.mu.Unlock()

	var live k8s.LiveWorkloadSpec
	if err := json.Unmarshal(expect(url("api", ""), http.StatusOK), &live); err != nil {
		t.Fatal(err)
	}
	if live.Kind != "Deployment" || live.Namespace != "sample-erp" || live.Name != "api" || live.Generation != 4 ||
		live.ReadyReplicas != 2 || live.DesiredReplicas != 3 || len(live.Images) != 2 ||
		live.RunningSpec["cpu"] != "500m" || live.RunningSpec["memoryLimit"] != "1Gi" || live.RunningSpec["image"] != "registry.local/api:2.0.0" {
		t.Fatalf("unexpected deployment spec: %+v", live)
	}
	live = k8s.LiveWorkloadSpec{}
	if err := json.Unmarshal(expect(url("db.main", "?kind=StatefulSet&namespace=data"), http.StatusOK), &live); err != nil {
		t.Fatal(err)
	}
	if live.Kind != "StatefulSet" || live.Namespace != "data" || live.ReadyReplicas != 2 || live.DesiredReplicas != 2 {
		t.Fatalf("unexpected statefulset spec: %+v", live)
	}
}
