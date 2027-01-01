package k8s_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

// 读集群规格与调测均读取本环境实际下发的对象。任何查询都不能写回集群。
func TestLiveWorkloadSpecValidationNotFoundAndReadPostgres(t *testing.T) {
	fake := sampleproduct.NewKubernetes(t, "live-spec-token")
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	path := "/api/v1/environments/" + envID + "/k8s/workloads/orders/api/live-spec"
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

	expect(path, 422, "没有已下发")
	const manifest = `apiVersion: apps/v1
kind: Deployment
metadata: {name: gateway, namespace: edge}
spec:
  replicas: 3
  template:
    spec:
      containers:
        - name: main
          image: registry.local/gateway:2.0.0
          resources:
            requests: {cpu: 500m, memory: 512Mi}
            limits: {cpu: "1", memory: 1Gi}
        - name: sidecar
          image: registry.local/agent:1.0
---
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: gateway, namespace: data}
spec: {replicas: 2}
---
apiVersion: batch/v1
kind: Job
metadata: {name: init}
spec: {completions: 2}
---
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: collector}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: conf}
`
	opts := k8s.RenderOptions{EnvID: envID, Product: "orders", ServiceName: "api", RevisionID: "r2", Namespace: "sample-erp"}
	bundle, err := k8s.RenderManifests([]byte(manifest), opts)
	if err != nil {
		t.Fatal(err)
	}
	snap := k8s.AppliedSnapshot{EnvID: envID, Product: opts.Product, ServiceName: opts.ServiceName, RevisionID: opts.RevisionID, Namespace: opts.Namespace, AppliedRunID: "run-2", RenderedDocs: bundle.Docs, RenderDigest: bundle.RenderDigest}
	if err := k8s.SaveAppliedSnapshot(t.Context(), h.DB, snap); err != nil {
		t.Fatal(err)
	}
	h.SeedInventory(t, site.LiveInventoryEntry{EnvID: envID, Product: opts.Product, ServiceName: opts.ServiceName, TargetKind: "container", TargetKey: "container:orders/api", Version: "1.0", VersionID: "version", LastExecutionID: snap.AppliedRunID, ArtifactDigest: snap.RenderDigest})
	expect(path, 422, "Kubernetes 集群")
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
`, fake.URL())
	resp, body := doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), map[string]any{
		"enabled": true, "config": map[string]any{"rolloutTimeoutSeconds": 30},
		"credentials": map[string]any{"kubeconfig": kubeconfig},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register cluster: %d %s", resp.StatusCode, body)
	}

	expect(strings.Replace(path, "/orders/", "/other/", 1), 422, "没有已下发")
	var report k8s.ServiceWorkloads
	read := func() []k8s.WorkloadStatus {
		t.Helper()
		report = k8s.ServiceWorkloads{}
		if err := json.Unmarshal(expect(path, 200), &report); err != nil || len(report.Items) != 4 || report.AppliedRunID != "run-2" {
			t.Fatalf("read live workloads: %+v %v", report, err)
		}
		return report.Items
	}
	for _, w := range read() {
		if w.Current != nil || w.Ready {
			t.Fatal("missing workload considered ready")
		}
	}
	src := k8s.WorkloadSource{EnvID: envID, Product: "orders", Service: "api", VersionID: "version", ExecutionID: "run-2", RenderDigest: snap.RenderDigest}
	check := func(target string) (k8s.ServiceWorkloads, error) {
		return src.Read(t.Context(), h.DB, h.Server.Sites.CredentialKey, target)
	}
	for _, invalid := range []string{"gateway", "only-other-service", "ConfigMap/sample-erp/conf", "../api"} {
		if _, err := check(invalid); err == nil {
			t.Fatalf("unexpected selector accepted %q", invalid)
		}
	}
	type obj = map[string]any
	for i, w := range read() {
		meta := bundle.Docs[i]["metadata"].(obj)
		meta["generation"] = 4
		bundle.Docs[i]["status"] = obj{"observedGeneration": 4, "replicas": w.Applied.DesiredReplicas, "readyReplicas": w.Applied.DesiredReplicas, "updatedReplicas": w.Applied.DesiredReplicas}
		fake.SetObject(w.Applied.Kind+"/"+w.Applied.Namespace+"/"+w.Applied.Name, bundle.Docs[i])
	}
	fake.MutateObject("Deployment", "edge", "gateway", func(doc obj) { doc["status"].(obj)["updatedReplicas"] = 0 })
	fake.MutateObject("DaemonSet", "sample-erp", "collector", func(doc obj) {
		doc["status"] = obj{"observedGeneration": 4, "desiredNumberScheduled": 2, "updatedNumberScheduled": 2, "numberReady": 2}
	})
	fake.MutateObject("Job", "sample-erp", "init", func(doc obj) {
		doc["status"] = obj{"succeeded": 1, "failed": 1, "active": 0}
	})
	items := read()
	if items[0].Ready || !items[1].Ready || items[2].Ready || items[2].Failed || !items[3].Ready {
		t.Fatalf("job incomplete or old replicas: %+v", items)
	}
	live := items[0].Current
	if live == nil || live.Generation != 4 || live.ReadyReplicas != 3 || len(live.Images) != 2 ||
		live.RunningSpec["cpu"] != "500m" || live.RunningSpec["memoryLimit"] != "1Gi" || live.RunningSpec["image"] != "registry.local/gateway:2.0.0" {
		t.Fatalf("deployment spec: %+v", live)
	}
	fake.MutateObject("Deployment", "edge", "gateway", func(doc obj) {
		doc["status"].(obj)["updatedReplicas"] = 3
		doc["status"].(obj)["replicas"] = 4
	})
	if read()[0].Ready {
		t.Fatal("surging while old pods still active")
	}
	one, err := check("StatefulSet/data/gateway")
	if err != nil || len(one.Items) != 1 || !one.Items[0].Ready || one.Items[0].Current.ReadyReplicas != 2 {
		t.Fatalf("statefulset: %+v %v", one, err)
	}
	fake.MutateObject("Job", "sample-erp", "init", func(doc obj) { doc["status"] = obj{"conditions": []obj{{"type": "Failed", "status": "True"}}} })
	if !read()[2].Failed {
		t.Fatal("failed job")
	}
	src.VersionID = "other"
	if _, err := check(""); err == nil {
		t.Fatal("wrong version")
	}
	src.VersionID = "version"
	src.ExecutionID = "old"
	if _, err := check(""); err == nil {
		t.Fatal("wrong deploy run")
	}
	fake.MutateObject("StatefulSet", "data", "gateway", func(doc obj) { doc["metadata"].(obj)["annotations"].(obj)[k8s.AnnotationProduct] = "foreign" })
	expect(path, 422, "归属")
	if fake.Writes() != 0 {
		t.Fatal("read modified cluster")
	}
}
