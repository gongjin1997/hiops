package k8s_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	deploy "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"

	_ "github.com/lib/pq"
)

type fakeK8sServer struct {
	mu           sync.Mutex
	token        string
	stallRollout bool
	stallNames   map[string]bool           // name -> stalled
	objects      map[string]map[string]any // kind/ns/name -> doc
	versionHits  int
	patchHits    int
	deleteHits   int
	lastManagers []string
	srv          *httptest.Server
}

func newFakeK8sServer(token string) *fakeK8sServer {
	f := &fakeK8sServer{
		token:      token,
		stallNames: map[string]bool{},
		objects:    map[string]map[string]any{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *fakeK8sServer) close() { f.srv.Close() }

func (f *fakeK8sServer) patches() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.patchHits
}

func (f *fakeK8sServer) setStall(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stallRollout = v
	// Refresh status of existing workloads so live GET reflects current stall setting.
	for k, doc := range f.objects {
		if strings.HasPrefix(k, "Deployment/") || strings.HasPrefix(k, "StatefulSet/") ||
			strings.HasPrefix(k, "DaemonSet/") || strings.HasPrefix(k, "Job/") {
			f.refreshWorkloadStatusLocked(doc, "")
		}
	}
}

func (f *fakeK8sServer) setStallName(name string, stalled bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stallNames[name] = stalled
	for k, doc := range f.objects {
		if strings.HasSuffix(k, "/"+name) {
			f.refreshWorkloadStatusLocked(doc, name)
		}
	}
}

func (f *fakeK8sServer) currentObject(kind, ns, name string) (map[string]any, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	doc, ok := f.objects[kind+"/"+ns+"/"+name]
	if !ok {
		return nil, false
	}
	raw, _ := json.Marshal(doc)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out, true
}

func (f *fakeK8sServer) currentDeployment(ns, name string) map[string]any {
	doc, _ := f.currentObject("Deployment", ns, name)
	return doc
}

func (f *fakeK8sServer) mutateObject(kind, ns, name string, fn func(map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := kind + "/" + ns + "/" + name
	if doc, ok := f.objects[key]; ok {
		fn(doc)
	}
}

func (f *fakeK8sServer) deleteObjectDirect(kind, ns, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, kind+"/"+ns+"/"+name)
}

func (f *fakeK8sServer) refreshWorkloadStatusLocked(doc map[string]any, name string) {
	meta, _ := doc["metadata"].(map[string]any)
	if name == "" && meta != nil {
		name, _ = meta["name"].(string)
	}
	gen := float64(1)
	if meta != nil {
		if g, ok := meta["generation"].(float64); ok && g > 0 {
			gen = g
		}
	}
	desired := 1
	if sp, ok := doc["spec"].(map[string]any); ok {
		if rep, ok := sp["replicas"].(float64); ok && rep > 0 {
			desired = int(rep)
		}
	}
	stalled := f.stallRollout || f.stallNames[name]
	kind, _ := doc["kind"].(string)
	switch kind {
	case "DaemonSet":
		ready := desired
		updated := desired
		if stalled {
			ready = 0
			updated = 0
		}
		doc["status"] = map[string]any{
			"observedGeneration":     gen,
			"desiredNumberScheduled": desired,
			"updatedNumberScheduled": updated,
			"numberReady":            ready,
		}
	case "Job":
		if stalled {
			doc["status"] = map[string]any{
				"active":    1,
				"succeeded": 0,
				"failed":    0,
			}
		} else {
			doc["status"] = map[string]any{
				"active":    0,
				"succeeded": 1,
				"failed":    0,
			}
		}
	default:
		ready := desired
		updated := desired
		if stalled {
			ready = 0
			updated = 0
		}
		doc["status"] = map[string]any{
			"observedGeneration": gen,
			"replicas":           desired,
			"updatedReplicas":    updated,
			"readyReplicas":      ready,
		}
	}
}

var pluralToKind = map[string]string{
	"deployments":              "Deployment",
	"statefulsets":             "StatefulSet",
	"daemonsets":               "DaemonSet",
	"jobs":                     "Job",
	"cronjobs":                 "CronJob",
	"services":                 "Service",
	"configmaps":               "ConfigMap",
	"secrets":                  "Secret",
	"ingresses":                "Ingress",
	"persistentvolumeclaims":   "PersistentVolumeClaim",
	"serviceaccounts":          "ServiceAccount",
	"horizontalpodautoscalers": "HorizontalPodAutoscaler",
}

func parseK8sResourceURL(path string) (kind, ns, name string, ok bool) {
	// /api/v1/namespaces/{ns}/{resource}[/{name}]
	// /apis/{group}/{version}/namespaces/{ns}/{resource}[/{name}]
	parts := strings.Split(strings.Trim(path, "/"), "/")
	nsIdx := -1
	for i, p := range parts {
		if p == "namespaces" {
			nsIdx = i
			break
		}
	}
	if nsIdx < 0 || nsIdx+2 >= len(parts) {
		return "", "", "", false
	}
	ns = parts[nsIdx+1]
	res := parts[nsIdx+2]
	kind, ok = pluralToKind[res]
	if !ok {
		return "", "", "", false
	}
	if nsIdx+3 < len(parts) {
		name = parts[nsIdx+3]
	}
	return kind, ns, name, true
}

func (f *fakeK8sServer) serve(w http.ResponseWriter, r *http.Request) {
	if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/version" {
		f.mu.Lock()
		f.versionHits++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"30","gitVersion":"v1.30.4"}`))
		return
	}
	kind, ns, name, ok := parseK8sResourceURL(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	key := kind + "/" + ns + "/" + name

	switch r.Method {
	case http.MethodGet:
		doc, exists := f.objects[key]
		if !exists {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)

	case http.MethodPatch:
		// Server-Side Apply: verify fieldManager and preserve third-party annotations!
		if fm := r.URL.Query().Get("fieldManager"); fm != "" {
			f.lastManagers = append(f.lastManagers, fm)
		}
		var incoming map[string]any
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		incoming["kind"] = kind
		meta, _ := incoming["metadata"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
			incoming["metadata"] = meta
		}
		if name == "" {
			name, _ = meta["name"].(string)
			key = kind + "/" + ns + "/" + name
		}
		var gen float64 = 1
		if prev, exists := f.objects[key]; exists {
			if pm, ok := prev["metadata"].(map[string]any); ok {
				if g, ok := pm["generation"].(float64); ok {
					gen = g + 1
				}
				// SSA behavior: preserve third-party annotations not owned by fieldManager!
				if prevAnns, ok := pm["annotations"].(map[string]any); ok && len(prevAnns) > 0 {
					curAnns, _ := meta["annotations"].(map[string]any)
					if curAnns == nil {
						curAnns = map[string]any{}
						meta["annotations"] = curAnns
					}
					for ak, av := range prevAnns {
						if _, overridden := curAnns[ak]; !overridden {
							curAnns[ak] = av
						}
					}
				}
			}
		}
		meta["name"] = name
		meta["namespace"] = ns
		meta["generation"] = gen
		if kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" || kind == "Job" {
			f.refreshWorkloadStatusLocked(incoming, name)
		}
		f.objects[key] = incoming
		f.patchHits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(incoming)

	case http.MethodDelete:
		if _, exists := f.objects[key]; !exists {
			http.NotFound(w, r)
			return
		}
		delete(f.objects, key)
		f.deleteHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"Success"}`))

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func doJSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any) (*http.Response, []byte) {
	t.Helper()
	resp := h.DoRaw(method, path, body, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp, raw
}

func adoptLatestPendingManifest(t *testing.T, h *sampleproduct.ClusterHarness, envID, product, service string) k8s.ManifestRevision {
	t.Helper()
	r, b := doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/%s/%s/revisions", envID, product, service), nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("list manifest revisions for %s failed (%d): %s", service, r.StatusCode, b)
	}
	var list struct {
		Items []k8s.ManifestRevision `json:"items"`
	}
	_ = json.Unmarshal(b, &list)
	for _, rev := range list.Items {
		if rev.Status == k8s.RevisionStatusPending {
			ar, ab := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/%s/%s/revisions/%s/adopt", envID, product, service, rev.ID), map[string]any{})
			if ar.StatusCode != http.StatusOK {
				t.Fatalf("adopt manifest revision %s failed (%d): %s", rev.ID, ar.StatusCode, ab)
			}
			var adopted k8s.ManifestRevision
			_ = json.Unmarshal(ab, &adopted)
			return adopted
		}
	}
	t.Fatalf("no pending manifest revision found for %s in %+v", service, list.Items)
	return k8s.ManifestRevision{}
}

func advanceUntilProjectSettled(t *testing.T, h *sampleproduct.ClusterHarness, envID, projID string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_, _ = h.Server.Execution.AdvanceWithBurst(context.Background(), envID)
		r, b := doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s", envID, projID), nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("get project %s failed (%d): %s", projID, r.StatusCode, b)
		}
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		st, _ := out["status"].(string)
		if st != "running" && st != "verifying" {
			return out
		}
		time.Sleep(60 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for project %s to settle", projID)
	return nil
}

// 仅登记临时数据库的非敏感连接地址。用户名和口令仍由现场单独填写。
func preparedDatabase(t *testing.T, h *sampleproduct.ClusterHarness, verID, endpoint string) site.ParamValueInput {
	t.Helper()
	path := "/api/v1/environments/" + h.EnvID
	type obj = map[string]any
	var tmpl deploy.TemplateRecord
	h.API("POST", path+"/deploy/templates", obj{
		"name":       "数据库连接登记",
		"parameters": []obj{{"key": "DB_JDBC_URL", "type": "string", "required": true}},
		"steps":      []obj{{"key": "publish", "name": "登记数据库地址", "type": "updateConfig", "config": obj{"configs": []obj{{"parameter": "DB_JDBC_URL"}}}}},
	}, 201, &tmpl)
	var stack deploy.StackRecord
	h.API("POST", path+"/deploy/stacks", obj{"templateId": tmpl.ID, "parameters": obj{"DB_JDBC_URL": endpoint}}, 202, &stack)
	if run := h.WaitJob(stack.ExecutionRunID); run.Status != execution.StatusSucceeded || run.ConfigChanges() == nil || run.ConfigChanges().Changed != 1 {
		t.Fatalf("register connection: %s", run.Status)
	}
	var view site.SitePlanView
	h.API("GET", path+"/site/plan?product=sample-erp&versionId="+verID, nil, 200, &view)
	for _, v := range view.Suggestions {
		if v.Scope == "environment" && v.Key == "DB_JDBC_URL" && v.Value == endpoint {
			return site.ParamValueInput{Key: v.Key, Scope: v.Scope, ConfigSource: &v.ConfigSource}
		}
	}
	t.Fatal("no matching database endpoint from environment preparation")
	return site.ParamValueInput{}
}

// 依次替换执行器输入、实际生效的清单和集群回退标记。未能确认交付结果时不能封存报告。
func withInconsistentContainerReceipts(t *testing.T, h *sampleproduct.ClusterHarness, projectID string, blocked func()) {
	t.Helper()
	var step, target, input, output string
	if err := h.DB.QueryRow(`SELECT s.id,t.id,s.input_json,t.output_json
 FROM delivery_v2_plan_items i JOIN exec_steps s ON s.id=i.execution_step_id
 JOIN exec_targets t ON t.step_id=s.id AND t.target_key=i.target_key
 WHERE i.project_id=$1 AND i.target_kind='container'`, projectID).Scan(&step, &target, &input, &output); err != nil {
		t.Fatal(err)
	}
	update := func(q, id, original, patch string) {
		t.Helper()
		if _, err := h.DB.Exec(q, id, original, patch); err != nil {
			t.Fatal(err)
		}
	}
	check := func(q, id, original string, patches ...string) {
		t.Helper()
		for _, patch := range patches {
			update(q, id, original, patch)
			blocked()
		}
		update(q, id, original, "{}")
	}
	check(`UPDATE exec_steps SET input_json=$2::jsonb || $3::jsonb WHERE id=$1`, step, input,
		`{"managedByWorkflow":false}`, `{"product":"other-product"}`, `{"manifestRevisionId":"other"}`, `{"expectedRenderDigest":"other"}`)
	check(`UPDATE exec_targets SET output_json=$2::jsonb || $3::jsonb WHERE id=$1`, target, output,
		`{"revisionId":"other"}`, `{"renderDigest":"other"}`, `{"rolledBack":true}`)
}

func checkContainerRollbackEvidence(t *testing.T, h *sampleproduct.ClusterHarness, projectID, acceptPath string) {
	t.Helper()
	withInconsistentContainerReceipts(t, h, projectID, func() { h.API("POST", acceptPath, map[string]any{}, 422, nil) })
	var reports int
	if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_acceptance_reports WHERE project_id=$1`, projectID).Scan(&reports); err != nil || reports != 0 {
		t.Fatalf("inconsistent rollback generated %d reports: %v", reports, err)
	}
}

func TestK8sClusterIntegrationAndContainerDeliveryE2EPostgres(t *testing.T) {
	fakeK8s := newFakeK8sServer("k8s-super-secret-token-2026")
	defer fakeK8s.close()

	// Spin up cluster harness with 0 node agents (proving D1: platform calls K8s API directly without any node agent!)
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	jdbcURL, dbUser, dbPass, _ := h.PGTargetSchema()
	// 合成健康端点只在实际下发给模拟集群的清单中带有现场连接地址时返回成功。
	encodedAddress, _ := json.Marshal(jdbcURL)
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := json.Marshal(fakeK8s.currentDeployment("sample-erp", "gateway-k8s"))
		if err != nil || !bytes.Contains(raw, encodedAddress) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("gateway-ready"))
	}))
	t.Cleanup(probe.Close)

	for _, name := range []string{"1.0.0", "1.1.0"} {
		built, err := sampleproduct.BuildVersion(h.KitRoot, name, sampleproduct.BuildOptions{IncludeContainer: true})
		if err != nil {
			t.Fatal(err)
		}
		m := &built.ManifestV2
		m.Services = slices.DeleteFunc(m.Services, func(s version.ServiceSpec) bool { return s.DeployMode != "container" && s.SQLFile == "" })
		for i := range m.Services {
			m.Services[i].DependsOn = nil
		}
		// 样例包只保留容器和数据库服务，同时移除主机服务专属参数。
		m.Parameters = slices.DeleteFunc(m.Parameters, func(p version.ParamDefinition) bool {
			return p.Scope == "service" && !slices.ContainsFunc(m.Services, func(s version.ServiceSpec) bool { return s.Name == p.Service })
		})
		// 同一版本也提供主机脚本。选择 Kubernetes 后全程不需要节点或制品分发。
		host := m.Scripts[0]
		host.Name, host.Service = "gateway-host", "gateway-k8s"
		m.Scripts = []version.ScriptEntry{host}
		m.Parameters = append(m.Parameters,
			version.ParamDefinition{Service: "gateway-k8s", Key: "JAVA_HOME", Scope: "service", Type: "string", Required: true, TargetKind: "host"},
			version.ParamDefinition{Service: "gateway-k8s", Key: "POD_REGION", Scope: "service", Type: "string", Required: true, DefaultValue: "isolated", TargetKind: "container"})
		for i := range m.Services {
			if m.Services[i].Name == "gateway-k8s" {
				m.Services[i].DeployMode = "dual"
				m.Services[i].Checks = []version.CheckSpec{{Name: "核对网关", Kind: "http", Execution: "platform", Target: probe.URL, ExpectedCode: 200, ExpectedContent: "gateway-ready", TimeoutSeconds: 5}}
			}
		}
		raw, err := json.MarshalIndent(built.ManifestV2, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(built.ManifestV2Path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Outbound guard test: unallowlisted metadata address must be rejected!
	resp, body := doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), map[string]any{
		"enabled": true,
		"config":  map[string]any{"apiServer": "http://169.254.169.254/latest"},
		"credentials": map[string]any{
			"bearerToken": "tok",
		},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for metadata apiServer, got %d: %s", resp.StatusCode, body)
	}

	// P5-20 #4: Platform-level k8s_cluster MUST be rejected (env-only!).
	resp, body = doJSON(t, h, http.MethodPut, "/api/v1/system/integrations/k8s_cluster", map[string]any{
		"enabled": true,
		"config":  map[string]any{"apiServer": fakeK8s.srv.URL},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("P5-20 #4: expected 422 for platform-level k8s_cluster, got %d: %s", resp.StatusCode, body)
	}

	h.AllowLocalOutbound()

	// 2. Register environment-scoped k8s_cluster integration using kubeconfig YAML (writeOnly + keyring encryption).
	kubeconfigYAML := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
  - name: site-k8s
    cluster:
      server: %s
contexts:
  - name: default
    context:
      cluster: site-k8s
      user: deployer
      namespace: sample-erp
users:
  - name: deployer
    user:
      token: k8s-super-secret-token-2026
`, fakeK8s.srv.URL)

	resp, body = doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), map[string]any{
		"enabled": true,
		"config": map[string]any{
			"imageRegistryHost":     "harbor.site.local/prod",
			"rolloutTimeoutSeconds": 30,
		},
		"credentials": map[string]any{
			"kubeconfig": kubeconfigYAML,
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save k8s_cluster integration failed (%d): %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "k8s-super-secret-token-2026") {
		t.Fatalf("writeOnly violation: k8s token leaked in PUT response: %s", body)
	}

	// Verify GET never leaks secret & reports hasCredentials=true & parsed apiServer/namespace.
	resp, body = doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), "k8s-super-secret-token-2026") || !strings.Contains(string(body), `"hasCredentials":true`) {
		t.Fatalf("unexpected k8s_cluster GET response (%d): %s", resp.StatusCode, body)
	}

	// Changing apiServer without re-entering credentials must be rejected (422).
	resp, body = doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), map[string]any{
		"enabled": true,
		"config": map[string]any{
			"apiServer":         fakeK8s.srv.URL + "/other",
			"imageRegistryHost": "harbor.site.local/prod",
		},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 when changing apiServer without credentials, got %d: %s", resp.StatusCode, body)
	}

	// Test live K8s connectivity probe via POST .../test.
	resp, body = doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster/test", envID), map[string]any{})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("k8s_cluster test probe failed (%d): %s", resp.StatusCode, body)
	}

	// P5-20 #4 / U03: Platform /system/integrations/status MUST NOT include k8sCluster in integrations (k8s is env-only!).
	resp, body = doJSON(t, h, http.MethodGet, "/api/v1/system/integrations/status", nil)
	var sysStatus struct {
		Integrations map[string]any `json:"integrations"`
	}
	_ = json.Unmarshal(body, &sysStatus)
	if resp.StatusCode != http.StatusOK || sysStatus.Integrations["k8sCluster"] != nil {
		t.Fatalf("platform integrations status should NOT expose platform k8sCluster (%d): %s", resp.StatusCode, body)
	}

	// 3. Import sample-erp 1.0.0 first, bind gateway-k8s -> auto-seeds pending manifest proposal for 1.0.0!
	importVersion := func(ver string) string {
		r, b := doJSON(t, h, http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
			"sourcePath": ver + "/" + sampleproduct.ProductCode + "/manifest-v2.json",
		})
		if r.StatusCode != http.StatusCreated && r.StatusCode != http.StatusOK {
			t.Fatalf("import %s failed (%d): %s", ver, r.StatusCode, b)
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(b, &out)
		return out.ID
	}
	v100ID := importVersion("1.0.0")

	resp, body = doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/site/plan", envID), map[string]any{
		"product":   "sample-erp",
		"versionId": v100ID,
		"parameters": []site.ParamValueInput{
			preparedDatabase(t, h, v100ID, jdbcURL),
			{Scope: "environment", Key: "DB_USERNAME", Value: dbUser},
			{Scope: "environment", Key: "DB_PASSWORD", Value: dbPass, Sensitive: true},
		},
		"bindings": []map[string]any{
			{
				"serviceName": "gateway-k8s", "targetKind": "container",
				"replicas": 2,
				"spec":     map[string]string{"cpu": "500m", "memory": "512Mi", "cpuLimit": "1000m", "memoryLimit": "1Gi"},
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save site plan failed (%d): %s", resp.StatusCode, body)
	}

	// Precheck BEFORE adopting the pending proposal MUST FAIL on k8s_manifest!
	rPCFail, bPCFail := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": v100ID})
	if rPCFail.StatusCode != http.StatusCreated || !strings.Contains(string(bPCFail), `"gateSatisfied":false`) || !strings.Contains(string(bPCFail), `"k8s_manifest"`) {
		t.Fatalf("P5-20 #4: expected precheck to fail while manifest proposal is pending, got (%d): %s", rPCFail.StatusCode, bPCFail)
	}

	// Adopt 1.0.0 proposal -> now precheck passes cleanly!
	rev100 := adoptLatestPendingManifest(t, h, envID, "sample-erp", "gateway-k8s")

	runAndPassPrecheck := func(verID, project string) {
		r, b := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{
			"versionId": verID, "projectId": project,
		})
		if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusCreated {
			t.Fatalf("precheck failed (%d): %s", r.StatusCode, b)
		}
		var pc struct {
			GateSatisfied bool `json:"gateSatisfied"`
			Items         []struct {
				Category string `json:"category"`
				Status   string `json:"status"`
			} `json:"items"`
		}
		_ = json.Unmarshal(b, &pc)
		k8sPassed := false
		for _, it := range pc.Items {
			if it.Category == "k8s_cluster" && it.Status == "passed" {
				k8sPassed = true
			}
			if it.Status == "failed" {
				t.Fatalf("unexpected precheck failure: category=%s body=%s", it.Category, b)
			}
		}
		if !k8sPassed || !pc.GateSatisfied {
			t.Fatalf("expected k8s_cluster precheck passed & gateSatisfied, got: %s", b)
		}
	}
	runAndPassPrecheck(v100ID, "")

	var scaleID string
	runContainerWorkflow := func(name, scenario, verID string) map[string]any {
		payload := map[string]any{
			"name":             name,
			"product":          "sample-erp",
			"scenario":         scenario,
			"selectedServices": []string{"gateway-k8s"},
		}
		if verID != "" {
			payload["targetVersionId"] = verID
		}
		r, b := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects", envID), payload)
		if r.StatusCode != http.StatusCreated && r.StatusCode != http.StatusOK {
			t.Fatalf("create project %s failed (%d): %s", name, r.StatusCode, b)
		}
		var proj struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(b, &proj)

		planPath := fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/plan", envID, proj.ID)
		var preview workflow.DeliveryPlan
		h.API("POST", planPath, map[string]any{}, http.StatusOK, &preview)
		if scenario == "rollback" {
			if len(preview.Items) != 1 || preview.Items[0].TargetKind != "container" || preview.Items[0].Replicas != 4 || preview.Items[0].Spec["cpu"] != "2" || preview.Items[0].Spec["memory"] != "2Gi" || preview.Items[0].Spec["image"] != "" {
				t.Fatal("rollback lost running container size or carried over the current image")
			}
			if preview.Items[0].ManifestRevisionID != rev100.ID || !strings.Contains(preview.Items[0].Reason, "R"+fmt.Sprint(rev100.Revision)) {
				t.Fatal("rollback ignored the last successful manifest revision for this version")
			}
			runAndPassPrecheck(v100ID, proj.ID)
			// 最近一次交付这个版本的是扩容，不能退而引用初次安装或现行清单。
			withInconsistentContainerReceipts(t, h, scaleID, func() {
				r, b := doJSON(t, h, "POST", strings.TrimSuffix(planPath, "/plan")+"/actions/start", map[string]any{})
				if r.StatusCode != 409 || !bytes.Contains(b, []byte("K8S_HISTORY_UNAVAILABLE")) {
					t.Fatalf("invalid previous deployment evidence did not block rollback: %d", r.StatusCode)
				}
			})
			// 预检结束后有人扩容或调整规格，旧计划不能把容量改回去。
			for _, change := range []struct {
				n   int
				cpu string
			}{{5, "2"}, {4, "3"}, {4, "2"}} {
				res, err := h.DB.ExecContext(t.Context(), `UPDATE delivery_live_inventory SET running_replicas=$2,running_spec=jsonb_set(running_spec,'{cpu}',to_jsonb($3::text)) WHERE environment_id=$1 AND service_name='gateway-k8s'`, envID, change.n, change.cpu)
				if err != nil {
					t.Fatal(err)
				}
				if n, err := res.RowsAffected(); n != 1 || err != nil {
					t.Fatalf("expected one workload, got %d err=%v", n, err)
				}
				if change.n != 4 || change.cpu != "2" {
					r, b := doJSON(t, h, "POST", strings.TrimSuffix(planPath, "/plan")+"/actions/start", map[string]any{})
					if r.StatusCode != http.StatusConflict || !bytes.Contains(b, []byte("副本数或资源规格")) {
						t.Fatalf("stale rollback admitted or wrong cause: %d", r.StatusCode)
					}
				}
			}
		}
		if scenario == "upgrade" {
			next := adoptLatestPendingManifest(t, h, envID, "sample-erp", "gateway-k8s")
			if next.SourceVersionID != verID {
				t.Fatal("wrong version proposed for upgrade")
			}
			h.API("POST", planPath, map[string]any{}, http.StatusOK, nil)
			runAndPassPrecheck(verID, proj.ID)
		}
		r, b = doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, proj.ID), map[string]any{})
		if r.StatusCode != http.StatusAccepted {
			t.Fatalf("start %s failed (%d): %s", name, r.StatusCode, b)
		}
		out := advanceUntilProjectSettled(t, h, envID, proj.ID, 15*time.Second)
		if out["status"] != workflow.StatusPendingVerification || out["currentStep"] != "verify" {
			t.Fatalf("expected project %s status=pending_verification after async K8s deploy, got %v", name, out["status"])
		}
		actions := "/api/v1/environments/" + envID + "/delivery/projects/" + proj.ID + "/actions/"
		h.API("POST", actions+"verify", map[string]any{}, http.StatusAccepted, nil)
		checked := advanceUntilProjectSettled(t, h, envID, proj.ID, 15*time.Second)
		if checked["status"] != workflow.StatusPendingAcceptance || checked["currentStep"] != "accept" {
			t.Fatalf("verification of %s: %v/%v", name, checked["status"], checked["currentStep"])
		}
		if scenario == "rollback" {
			checkContainerRollbackEvidence(t, h, proj.ID, actions+"accept")
		}
		var report workflow.AcceptanceReport
		h.API("POST", actions+"accept", map[string]any{}, http.StatusOK, &report)
		if report.PlanDigest != out["planDigest"] || report.ReportDigest == "" {
			t.Fatalf("acceptance of %s did not match the deployed plan", name)
		}
		return out
	}

	// 4. Scenario ① Deploy gateway-k8s 1.0.0 directly via Server-Side Apply (ZERO node agents!).
	runContainerWorkflow("k8s-deploy-1.0.0", "deploy", v100ID)

	dep100 := fakeK8s.currentDeployment("sample-erp", "gateway-k8s")
	rawDep100, _ := json.Marshal(dep100)
	if !bytes.Contains(rawDep100, []byte("harbor.site.local/prod/gateway-k8s:1.0.0")) {
		t.Fatalf("expected rewritten image harbor.site.local/prod/gateway-k8s:1.0.0 in K8s Deployment, got: %s", rawDep100)
	}
	if !bytes.Contains(rawDep100, []byte(`"app.kubernetes.io/managed-by":"hiops"`)) {
		t.Fatalf("expected HiOPS ownership labels on applied Deployment, got: %s", rawDep100)
	}

	// Verify /k8s/workloads/gateway-k8s/live-spec AND /site/inventory/running-specs match K8s API!
	resp, body = doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/k8s/workloads/gateway-k8s/live-spec?namespace=sample-erp", envID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"readyReplicas":2`) || !strings.Contains(string(body), `"harbor.site.local/prod/gateway-k8s:1.0.0"`) {
		t.Fatalf("unexpected live-spec after 1.0.0 deploy (%d): %s", resp.StatusCode, body)
	}
	resp, body = doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/site/inventory/running-specs?product=sample-erp", envID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"runningReplicas":2`) || !strings.Contains(string(body), `"cpu":"500m"`) {
		t.Fatalf("unexpected running-specs after 1.0.0 deploy (%d): %s", resp.StatusCode, body)
	}

	// 5. Scenario ③ Scale-Out: bump gateway-k8s replicas 2 -> 4 and spec 500m/512Mi -> 2/2Gi!
	resp, body = doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/site/plan", envID), map[string]any{
		"product": "sample-erp",
		"bindings": []map[string]any{
			{
				"serviceName": "gateway-k8s", "targetKind": "container",
				"replicas": 4,
				"spec":     map[string]string{"cpu": "2", "memory": "2Gi", "cpuLimit": "4", "memoryLimit": "4Gi"},
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update site plan for scaleOut failed (%d): %s", resp.StatusCode, body)
	}
	runAndPassPrecheck(v100ID, "")
	scaled := runContainerWorkflow("k8s-scaleout-4", "scaleOut", "")
	scaleID, _ = scaled["id"].(string)
	if scaled["targetVersionId"] != v100ID || scaleID == "" {
		t.Fatalf("扩容没有沿用在用的网关版本，得到 %v", scaled["targetVersionId"])
	}

	resp, body = doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/site/inventory/running-specs?product=sample-erp", envID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"runningReplicas":4`) || !strings.Contains(string(body), `"cpu":"2"`) || !strings.Contains(string(body), `"memory":"2Gi"`) {
		t.Fatalf("expected running-specs updated to 4 replicas & 2/2Gi after scaleOut (%d): %s", resp.StatusCode, body)
	}

	// 6. Scenario ② Upgrade (1.0.0 -> 1.1.0): planning for 1.1.0 creates pending proposal -> adopt -> upgrade -> rollback to rev100!
	fakeK8s.setStall(false)
	v110ID := importVersion("1.1.0")
	if rev := readPlanRevision(t, h, envID, "sample-erp", "gateway-k8s"); rev.Pending != 0 || rev.ID != rev100.ID {
		t.Fatal("import changed the active site")
	}
	runContainerWorkflow("k8s-upgrade-1.1.0", "upgrade", v110ID)

	dep110 := fakeK8s.currentDeployment("sample-erp", "gateway-k8s")
	rawDep110, _ := json.Marshal(dep110)
	if !bytes.Contains(rawDep110, []byte("harbor.site.local/prod/gateway-k8s:1.1.0")) {
		t.Fatalf("expected upgraded image 1.1.0 in K8s Deployment, got: %s", rawDep110)
	}

	// 目标版本上次成功下发的修订已变成历史，回滚无需切换现场当前采用的修订。
	activeBefore := readPlanRevision(t, h, envID, "sample-erp", "gateway-k8s")
	if activeBefore.ID == "" || activeBefore.ID == rev100.ID {
		t.Fatal("expected a different adopted revision after upgrade")
	}
	// 下次计划选主机，只装一个实例。当前版本回退仍要检查集群、保留现网四个副本。
	h.API("PUT", fmt.Sprintf("/api/v1/environments/%s/site/plan", envID), map[string]any{
		"product": "sample-erp", "versionId": v100ID, "bindings": []map[string]any{{"serviceName": "gateway-k8s", "targetKind": "host", "hosts": []string{"next-jar"}, "replicas": 1}},
	}, 200, nil)
	runContainerWorkflow("k8s-rollback-1.0.0", "rollback", "")
	if activeAfter := readPlanRevision(t, h, envID, "sample-erp", "gateway-k8s"); activeAfter.ID != activeBefore.ID {
		t.Fatal("rollback changed adopted manifest for future deployments")
	}
	depBack100 := fakeK8s.currentDeployment("sample-erp", "gateway-k8s")
	rawBack100, _ := json.Marshal(depBack100)
	if !bytes.Contains(rawBack100, []byte("harbor.site.local/prod/gateway-k8s:1.0.0")) {
		t.Fatalf("expected rolled-back image 1.0.0 in K8s Deployment, got: %s", rawBack100)
	}
	resp, body = doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/site/inventory?product=sample-erp", envID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"version":"1.0.0"`) || !strings.Contains(string(body), `"targetKind":"container"`) || !strings.Contains(string(body), `"runningReplicas":4`) || !strings.Contains(string(body), `"memory":"2Gi"`) {
		t.Fatalf("expected live inventory back on 1.0.0 container after rollback (%d): %s", resp.StatusCode, body)
	}
}
