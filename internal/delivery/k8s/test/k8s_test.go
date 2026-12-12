package k8s_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/k8s"
	"hiops/internal/environment"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"

	_ "github.com/lib/pq"
)

type fakeK8sServer struct {
	mu           sync.Mutex
	token        string
	stallRollout bool
	deployments  map[string]map[string]any // ns/name -> doc
	versionHits  int
	applyHits    int
	srv          *httptest.Server
}

func newFakeK8sServer(token string) *fakeK8sServer {
	f := &fakeK8sServer{
		token:       token,
		deployments: map[string]map[string]any{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *fakeK8sServer) close() { f.srv.Close() }

func (f *fakeK8sServer) setStall(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stallRollout = v
}

func (f *fakeK8sServer) currentDeployment(ns, name string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := json.Marshal(f.deployments[ns+"/"+name])
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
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
	// /apis/apps/v1/namespaces/{ns}/deployments[/{name}]
	const prefix = "/apis/apps/v1/namespaces/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[1] != "deployments" {
		http.NotFound(w, r)
		return
	}
	ns := parts[0]
	var name string
	if len(parts) >= 3 {
		name = parts[2]
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	switch r.Method {
	case http.MethodGet:
		doc, ok := f.deployments[ns+"/"+name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)

	case http.MethodPost, http.MethodPut:
		var doc map[string]any
		if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		meta, _ := doc["metadata"].(map[string]any)
		if name == "" && meta != nil {
			name, _ = meta["name"].(string)
		}
		key := ns + "/" + name
		var gen float64 = 1
		if prev, exists := f.deployments[key]; exists {
			if pm, ok := prev["metadata"].(map[string]any); ok {
				if g, ok := pm["generation"].(float64); ok {
					gen = g + 1
				}
			}
		}
		if meta == nil {
			meta = map[string]any{}
			doc["metadata"] = meta
		}
		meta["name"] = name
		meta["namespace"] = ns
		meta["generation"] = gen
		desired := 1
		if sp, ok := doc["spec"].(map[string]any); ok {
			if rep, ok := sp["replicas"].(float64); ok && rep > 0 {
				desired = int(rep)
			}
		}
		ready := desired
		updated := desired
		if f.stallRollout {
			ready = 0
			updated = 0
		}
		doc["status"] = map[string]any{
			"observedGeneration": gen,
			"replicas":           desired,
			"updatedReplicas":    updated,
			"readyReplicas":      ready,
		}
		f.deployments[key] = doc
		f.applyHits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func openIsolatedTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL 未设置")
	}
	adminDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open admin db: %v", err)
	}
	t.Cleanup(func() { _ = adminDB.Close() })
	schema := "k8s_mig_" + strings.ToLower(store.UID()[:10])
	if _, err := adminDB.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() { _, _ = adminDB.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE") })
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	db, err := sql.Open("postgres", dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatalf("open isolated db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestK8sClusterMigrationV152ThreeWayPostgres(t *testing.T) {
	ctx := context.Background()
	migs := app.SchemaMigrations()

	// 1. Fresh install + idempotent replay
	db1 := openIsolatedTestDB(t)
	tx, err := db1.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, migs); err != nil {
		t.Fatalf("fresh ApplyMigrations: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx2, err := db1.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx2, migs); err != nil {
		t.Fatalf("replay ApplyMigrations: %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db1.ExecContext(ctx, `INSERT INTO env_integrations(scope,kind,enabled,config) VALUES('platform','k8s_cluster',true,'{"apiServer":"https://k8s.local"}'::jsonb)`); err != nil {
		t.Fatalf("insert k8s_cluster after fresh install: %v", err)
	}

	// 2. Step upgrade from v151 -> v152 with pre-existing row preserved
	db2 := openIsolatedTestDB(t)
	var upTo151 []store.Migration
	for _, m := range migs {
		if m.Version <= 151 {
			upTo151 = append(upTo151, m)
		}
	}
	tx3, err := db2.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx3, upTo151); err != nil {
		t.Fatalf("apply <=151: %v", err)
	}
	if _, err := tx3.ExecContext(ctx, `INSERT INTO env_integrations(scope,kind,enabled,config) VALUES('platform','oci_registry',true,'{"url":"https://harbor.local"}'::jsonb)`); err != nil {
		t.Fatalf("seed oci_registry at v151: %v", err)
	}
	if err := tx3.Commit(); err != nil {
		t.Fatal(err)
	}

	tx4, err := db2.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx4, migs); err != nil {
		t.Fatalf("upgrade 151->152: %v", err)
	}
	if err := tx4.Commit(); err != nil {
		t.Fatal(err)
	}
	var ociCnt int
	if err := db2.QueryRowContext(ctx, `SELECT count(*) FROM env_integrations WHERE kind='oci_registry'`).Scan(&ociCnt); err != nil || ociCnt != 1 {
		t.Fatalf("existing oci_registry row not preserved: cnt=%d err=%v", ociCnt, err)
	}
	if _, err := db2.ExecContext(ctx, `INSERT INTO env_integrations(scope,kind,enabled,config) VALUES('main','k8s_cluster',true,'{"apiServer":"https://k8s.site.local"}'::jsonb)`); err != nil {
		t.Fatalf("insert k8s_cluster after v152 upgrade: %v", err)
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

func TestK8sClusterIntegrationAndContainerDeliveryE2EPostgres(t *testing.T) {
	ctx := context.Background()
	fakeK8s := newFakeK8sServer("k8s-super-secret-token-2026")
	defer fakeK8s.close()

	// Spin up cluster harness with 0 node agents (proving D1: platform calls K8s API directly without any node agent!)
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	jdbcURL, dbUser, dbPass, _ := h.PGTargetSchema()

	// Build sample-erp 1.0.0 and 1.1.0 WITH container service gateway-k8s into h.KitRoot,
	// keeping only container & database services in this zero-agent K8s-only test so B15 non-waivable
	// planning_hosts does not require host agents!
	stripHostServices := func(built *sampleproduct.BuiltVersion) {
		var keepSvcs []sampleproduct.ServiceSpec
		for _, sv := range built.ManifestV2.Services {
			if sv.DeployMode == "container" || sv.SQLFile != "" {
				sv.DependsOn = nil
				keepSvcs = append(keepSvcs, sv)
			}
		}
		built.ManifestV2.Services = keepSvcs
		built.ManifestV2.Scripts = nil
		raw, err := json.MarshalIndent(built.ManifestV2, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(built.ManifestV2Path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b100, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{IncludeContainer: true})
	if err != nil {
		t.Fatalf("build 1.0.0 with container: %v", err)
	}
	stripHostServices(b100)
	b110, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{IncludeContainer: true})
	if err != nil {
		t.Fatalf("build 1.1.0 with container: %v", err)
	}
	stripHostServices(b110)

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

	// Allow loopback 127.0.0.1 in platform outbound security settings (loopback test server & PG).
	h.AllowLocalOutbound()

	// 2. Register k8s_cluster integration using kubeconfig YAML (writeOnly + keyring encryption).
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
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get k8s_cluster failed (%d): %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "k8s-super-secret-token-2026") || !strings.Contains(string(body), `"hasCredentials":true`) {
		t.Fatalf("unexpected k8s_cluster GET response: %s", body)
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

	// Verify system integrations status exposes k8sCluster single-source card.
	resp, body = doJSON(t, h, http.MethodGet, "/api/v1/system/integrations/status", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"k8sCluster"`) {
		t.Fatalf("system integrations status missing k8sCluster (%d): %s", resp.StatusCode, body)
	}

	// 3. Import sample-erp 1.0.0 and 1.1.0, configure site parameters + gateway-k8s binding, approve scripts.
	importVersion := func(ver string) string {
		r, b := doJSON(t, h, http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
			"manifestRelPath": ver + "/" + sampleproduct.ProductCode + "/manifest-v2.json",
		})
		if r.StatusCode != http.StatusCreated && r.StatusCode != http.StatusOK {
			t.Fatalf("import %s failed (%d): %s", ver, r.StatusCode, b)
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(b, &out)
		if out.ID == "" {
			t.Fatalf("missing version id in %s", b)
		}
		// Z5: version scripts auto-register on import; no /scripts/approve step required.
		return out.ID
	}
	v100ID := importVersion("1.0.0")
	v110ID := importVersion("1.1.0")

	// Set required env & service parameters + gateway-k8s initial site binding (2 replicas, 500m / 512Mi).
	resp, body = doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/site/plan", envID), map[string]any{
		"product": "sample-erp",
		"parameters": []map[string]any{
			{"scope": "environment", "key": "DB_JDBC_URL", "value": jdbcURL},
			{"scope": "environment", "key": "DB_USERNAME", "value": dbUser},
			{"scope": "environment", "key": "DB_PASSWORD", "value": dbPass, "sensitive": true},
			{"scope": "service", "service": "order-api", "key": "ORDER_RATE_LIMIT", "value": "200"},
		},
		"bindings": []map[string]any{
			{
				"serviceName": "gateway-k8s",
				"replicas":    2,
				"spec":        map[string]string{"cpu": "500m", "memory": "512Mi", "cpuLimit": "1000m", "memoryLimit": "1Gi"},
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save site plan failed (%d): %s", resp.StatusCode, body)
	}

	// Run precheck for container-only version (k8s_cluster must pass with 0 node agents!).
	runAndPassPrecheck := func(verID string) {
		r, b := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{
			"versionId": verID,
		})
		if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusCreated {
			t.Fatalf("precheck failed (%d): %s", r.StatusCode, b)
		}
		var pc struct {
			ID            string `json:"id"`
			GateSatisfied bool   `json:"gateSatisfied"`
			Items         []struct {
				ID       string `json:"id"`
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
	runAndPassPrecheck(v100ID)

	// Helper to run a Track-2 project for gateway-k8s to completion.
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

		r, b = doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/plan", envID, proj.ID), map[string]any{})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("plan %s failed (%d): %s", name, r.StatusCode, b)
		}
		r, b = doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, proj.ID), map[string]any{})
		if r.StatusCode != http.StatusAccepted {
			t.Fatalf("start %s failed (%d): %s", name, r.StatusCode, b)
		}
		// B07: StartExecution returns 202 asynchronously; advance kernel to drive K8s deploy.
		_, _ = h.Server.ExecutionService().AdvanceWithBurst(context.Background(), envID)
		r, b = doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s", envID, proj.ID), nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("get project %s failed (%d): %s", name, r.StatusCode, b)
		}
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		if out["status"] != "pending_acceptance" {
			t.Fatalf("expected project %s status=pending_acceptance after async K8s deploy, got %v: %s", name, out["status"], b)
		}
		return out
	}

	// 4. Scenario ① Deploy gateway-k8s 1.0.0 directly to Fake K8s API (ZERO node agents!).
	runContainerWorkflow("k8s-deploy-1.0.0", "deploy", v100ID)

	dep100 := fakeK8s.currentDeployment("sample-erp", "gateway-k8s")
	rawDep100, _ := json.Marshal(dep100)
	if !bytes.Contains(rawDep100, []byte("harbor.site.local/prod/gateway-k8s:1.0.0")) {
		t.Fatalf("expected rewritten image harbor.site.local/prod/gateway-k8s:1.0.0 in K8s Deployment, got: %s", rawDep100)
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
				"serviceName": "gateway-k8s",
				"replicas":    4,
				"spec":        map[string]string{"cpu": "2", "memory": "2Gi", "cpuLimit": "4", "memoryLimit": "4Gi"},
			},
		},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("update site plan for scaleOut failed (%d): %s", resp.StatusCode, body)
	}
	// B15: Changing site plan invalidates previous precheck input_digest -> re-run precheck before scaleOut!
	runAndPassPrecheck(v100ID)
	runContainerWorkflow("k8s-scaleout-4", "scaleOut", v100ID)

	resp, body = doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/site/inventory/running-specs?product=sample-erp", envID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"runningReplicas":4`) || !strings.Contains(string(body), `"cpu":"2"`) || !strings.Contains(string(body), `"memory":"2Gi"`) {
		t.Fatalf("expected running-specs updated to 4 replicas & 2/2Gi after scaleOut (%d): %s", resp.StatusCode, body)
	}

	// 6. Rollout timeout auto-rollback verification!
	cluster, ok, err := environment.ResolveK8sCluster(ctx, h.Server.DB, h.Server.ServerOptions().Delivery.CredentialKey, envID)
	if err != nil || !ok {
		t.Fatalf("ResolveK8sCluster failed: ok=%v err=%v", ok, err)
	}
	fakeK8s.setStall(true)
	badManifest := []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: gateway-k8s
  namespace: sample-erp
spec:
  replicas: 4
  template:
    spec:
      containers:
        - name: gateway
          image: sample-erp/gateway-k8s:bad-9.9.9
`)
	resRB, errRB := k8s.DeployManifests(ctx, cluster, badManifest, k8s.ApplyOptions{
		RolloutTimeout: 300 * time.Millisecond,
		PollInterval:   50 * time.Millisecond,
	})
	if errRB == nil || !resRB.RolledBack {
		t.Fatalf("expected rollout timeout error with RolledBack=true, got res=%+v err=%v", resRB, errRB)
	}
	// Verify K8s cluster was automatically rolled back to 1.0.0!
	depAfterRB := fakeK8s.currentDeployment("sample-erp", "gateway-k8s")
	rawAfterRB, _ := json.Marshal(depAfterRB)
	if !bytes.Contains(rawAfterRB, []byte("harbor.site.local/prod/gateway-k8s:1.0.0")) || bytes.Contains(rawAfterRB, []byte("bad-9.9.9")) {
		t.Fatalf("expected K8s Deployment auto-rolled back to 1.0.0, got: %s", rawAfterRB)
	}

	// 7. Scenario ② Upgrade (1.0.0 -> 1.1.0) & Scenario ⑤ Rollback (1.1.0 -> 1.0.0)!
	fakeK8s.setStall(false)
	runAndPassPrecheck(v110ID)
	runContainerWorkflow("k8s-upgrade-1.1.0", "upgrade", v110ID)

	dep110 := fakeK8s.currentDeployment("sample-erp", "gateway-k8s")
	rawDep110, _ := json.Marshal(dep110)
	if !bytes.Contains(rawDep110, []byte("harbor.site.local/prod/gateway-k8s:1.1.0")) {
		t.Fatalf("expected upgraded image 1.1.0 in K8s Deployment, got: %s", rawDep110)
	}

	// Now execute Track-2 Scenario ⑤ rollback (back to 1.0.0)!
	runContainerWorkflow("k8s-rollback-1.0.0", "rollback", "")
	depBack100 := fakeK8s.currentDeployment("sample-erp", "gateway-k8s")
	rawBack100, _ := json.Marshal(depBack100)
	if !bytes.Contains(rawBack100, []byte("harbor.site.local/prod/gateway-k8s:1.0.0")) {
		t.Fatalf("expected rolled-back image 1.0.0 in K8s Deployment, got: %s", rawBack100)
	}
	resp, body = doJSON(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/site/inventory?product=sample-erp", envID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"version":"1.0.0"`) || !strings.Contains(string(body), `"targetKind":"container"`) {
		t.Fatalf("expected live inventory back on 1.0.0 container after rollback (%d): %s", resp.StatusCode, body)
	}
}
