package k8s_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// TestP520Item4aInlineContainerManifestRejectedAndProposalScopedPostgres verifies P5-20 #4a:
//   - ParseAndValidateManifestV2 and HTTP version import reject inline YAML (\n or apiVersion:) in containerManifest;
//   - Only a site plan for the selected product and version may propose an update.
//   - IgnoreProposal clears the pending precheck block while preserving the active revision.
func TestP520Item4aInlineContainerManifestRejectedAndProposalScopedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	envID := h.EnvID

	fakeK8s := newFakeK8sServer("item4a-token")
	defer fakeK8s.close()
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), map[string]any{
		"enabled":     true,
		"config":      map[string]any{"apiServer": fakeK8s.srv.URL, "namespace": "ns-4a"},
		"credentials": map[string]any{"bearerToken": "item4a-token"},
	}, http.StatusOK, nil)

	inlineYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: bad-inline\ndata:\n  k: v\n"
	relInline := sampleproduct.WriteManifest(t, h.KitRoot, "p520-4a-inline/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "p520-4a-inline",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "img-1", "type": "image", "name": "svc-inline", "service_name": "svc-inline", "version": "1.0.0", "path": "svc.yaml", "checksum_sha256": sampleproduct.Checksum(inlineYAML), "size": len(inlineYAML)},
		},
		"services": []map[string]any{
			{"name": "svc-inline", "app": "p520-4a-inline", "tier": "M3", "deployMode": "container", "artifactRefs": []string{"img-1"}, "containerManifest": inlineYAML},
		},
	}, map[string]string{"svc.yaml": inlineYAML})
	rBad, bBad := doJSON(t, h, http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relInline})
	if rBad.StatusCode < 400 || rBad.StatusCode >= 500 || !strings.Contains(string(bBad), "相对文件路径") {
		t.Fatalf("P5-20 #4a: expected 4xx rejecting inline YAML containerManifest, got %d: %s", rBad.StatusCode, bBad)
	}

	// Single-line apiVersion: string without newline MUST also be rejected.
	rawSingleLine := []byte(`{"formatVersion":2,"product":"p520-4a-sl","version":"1.0.0","services":[{"name":"s1","tier":"M3","deployMode":"container","containerManifest":"apiVersion: v1"}]}`)
	if _, _, _, err := version.ParseAndValidateManifestV2(rawSingleLine, nil, false); err == nil {
		t.Fatalf("P5-20 #4a: expected ParseAndValidateManifestV2 to reject single-line apiVersion: in containerManifest")
	}

	// Valid path-referenced product A (1.0.0 & 1.1.0) + separate product B sharing service name "shared-web".
	mA1 := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shared-web-cfg\ndata:\n  ver: \"a1\"\n"
	mA2 := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shared-web-cfg\ndata:\n  ver: \"a2\"\n"
	mB1 := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: beta-web-cfg\ndata:\n  ver: \"b1\"\n"
	importProd := func(relDir, prod, ver, body string) version.ProductVersion {
		rel := sampleproduct.WriteManifest(t, h.KitRoot, relDir, map[string]any{
			"formatVersion": 2,
			"product":       prod,
			"version":       ver,
			"artifactory": []map[string]any{
				{"id": "img", "type": "image", "name": "shared-web", "service_name": "shared-web", "version": ver, "path": "web.yaml", "checksum_sha256": sampleproduct.Checksum(body), "size": len(body)},
			},
			"services": []map[string]any{
				{"name": "shared-web", "app": prod, "tier": "M3", "deployMode": "container", "artifactRefs": []string{"img"}, "containerManifest": "web.yaml"},
			},
		}, map[string]string{"web.yaml": body})
		var pv version.ProductVersion
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, http.StatusCreated, &pv)
		return pv
	}

	vA1 := importProd("p520-4a-a1", "prod-alpha", "1.0.0", mA1)
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/site/plan", envID), map[string]any{
		"product":   "prod-alpha",
		"versionId": vA1.ID,
		"bindings":  []map[string]any{{"serviceName": "shared-web", "replicas": 1}},
	}, http.StatusOK, nil)
	activeA1 := adoptLatestPendingManifest(t, h, envID, "prod-alpha", "shared-web")

	// Importing unrelated prod-beta with the same service name MUST NOT create a pending proposal for envID.
	vB1 := importProd("p520-4a-b1", "prod-beta", "1.0.0", mB1)
	afterBeta := readPlanRevision(t, h, envID, "prod-alpha", "shared-web")
	if afterBeta.Pending != 0 || afterBeta.ID != activeA1.ID {
		t.Fatalf("P5-20 #4a: unrelated product changed proposal state: active=%s pending=%d", afterBeta.ID, afterBeta.Pending)
	}

	checkSameNameProducts(t, h, activeA1, vA1, vB1)

	// 引入新版本不触碰环境清单。保存该版本的目标后，已采用的修订仍然有效。
	vA2 := importProd("p520-4a-a2", "prod-alpha", "1.1.0", mA2)
	if rev := readPlanRevision(t, h, envID, "prod-alpha", "shared-web"); rev.Pending != 0 || rev.ID != activeA1.ID {
		t.Fatal("import modified the environment")
	}
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/site/plan", envID), map[string]any{
		"product": "prod-alpha", "versionId": vA2.ID, "bindings": []map[string]any{{"serviceName": "shared-web", "replicas": 1}},
	}, http.StatusOK, nil)
	rPCWarn, bPCWarn := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": vA2.ID})
	if rPCWarn.StatusCode != http.StatusCreated || !strings.Contains(string(bPCWarn), `"gateSatisfied":true`) || !strings.Contains(string(bPCWarn), "待确认的修订提议") {
		t.Fatalf("expected a passing precheck that warns about the pending 1.1.0 proposal, got (%d): %s", rPCWarn.StatusCode, bPCWarn)
	}
	var revList struct {
		Items []k8s.ManifestRevision `json:"items"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/prod-alpha/shared-web/revisions", envID), nil, http.StatusOK, &revList)
	var pendingID string
	for _, r := range revList.Items {
		if r.Status == k8s.RevisionStatusPending {
			pendingID = r.ID
			break
		}
	}
	if pendingID == "" {
		t.Fatalf("expected pending proposal for prod-alpha 1.1.0, got %+v", revList.Items)
	}
	var ignored k8s.ManifestRevision
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/prod-alpha/shared-web/revisions/%s/ignore", envID, pendingID), nil, http.StatusOK, &ignored)
	if ignored.Status != k8s.RevisionStatusIgnored {
		t.Fatalf("expected ignored status, got %s", ignored.Status)
	}
	stillActive := readPlanRevision(t, h, envID, "prod-alpha", "shared-web")
	if stillActive.ID != activeA1.ID || stillActive.Pending != 0 {
		t.Fatalf("ignoring proposal must keep activeA1 (%s), got active=%s pending=%d", activeA1.ID, stillActive.ID, stillActive.Pending)
	}
	rPCPass, bPCPass := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": vA2.ID})
	if rPCPass.StatusCode != http.StatusCreated || !strings.Contains(string(bPCPass), `"gateSatisfied":true`) || strings.Contains(string(bPCPass), "待确认的修订提议") {
		t.Fatalf("expected precheck passed after ignoring proposal, got (%d): %s", rPCPass.StatusCode, bPCPass)
	}
}

// TestP520Item4bAll12AllowedKindsAndClusterScopedRejectionPostgres verifies P5-20 #4b & #4c & #4e end-to-end
// against Fake K8s API Server for ALL 12 allowed namespace-scoped Kubernetes kinds:
// Deployment, StatefulSet, DaemonSet, Job, CronJob, Service, ConfigMap, Secret, Ingress,
// PersistentVolumeClaim, ServiceAccount, HorizontalPodAutoscaler.
func TestP520Item4bAll12AllowedKindsAndClusterScopedRejectionPostgres(t *testing.T) {
	ctx := t.Context()
	fakeK8s := newFakeK8sServer("all12-token")
	defer fakeK8s.close()

	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	envID := h.EnvID

	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), map[string]any{
		"enabled": true,
		"config": map[string]any{
			"apiServer":             fakeK8s.srv.URL,
			"namespace":             "all12-ns",
			"imageRegistryHost":     "harbor.p520.local/apps",
			"rolloutTimeoutSeconds": 10,
		},
		"credentials": map[string]any{"bearerToken": "all12-token"},
	}, http.StatusOK, nil)

	all12Manifest := `apiVersion: v1
kind: ServiceAccount
metadata:
  name: all12-sa
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: all12-cm
data:
  banner: "${ALL12_BANNER}"
  rev: "v1"
---
apiVersion: v1
kind: Secret
metadata:
  name: all12-sec
stringData:
  token: "${ALL12_SECRET}"
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: all12-pvc
spec:
  accessModes: ["ReadWriteOnce"]
---
apiVersion: v1
kind: Service
metadata:
  name: all12-svc
spec:
  ports:
    - port: 80
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: all12-ing
spec:
  rules:
    - host: all12.local
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: all12-deploy
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: app
          image: vendor.io/team/all12:0.1.0
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: all12-sts
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: sts
          image: vendor.io/team/all12:0.1.0
---
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: all12-ds
spec:
  template:
    spec:
      containers:
        - name: ds
          image: vendor.io/team/all12:0.1.0
---
apiVersion: batch/v1
kind: Job
metadata:
  name: all12-job
spec:
  template:
    spec:
      containers:
        - name: job
          image: vendor.io/team/all12:0.1.0
---
apiVersion: batch/v1
kind: CronJob
metadata:
  name: all12-cj
spec:
  schedule: "*/5 * * * *"
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: cj
              image: vendor.io/team/all12:0.1.0
---
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: all12-hpa
spec:
  minReplicas: 1
  maxReplicas: 5
`
	imgDigest := sampleproduct.Checksum(all12Manifest)
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "p520-all12/2.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "p520-all12",
		"version":       "2.0.0",
		"artifactory": []map[string]any{
			{"id": "img-all12", "type": "image", "name": "all12", "service_name": "all12", "version": "2.0.0", "path": "all12.yaml", "checksum_sha256": imgDigest, "size": len(all12Manifest)},
		},
		"services": []map[string]any{
			{"name": "all12", "app": "p520-all12", "tier": "M3", "deployMode": "container", "artifactRefs": []string{"img-all12"}, "defaultReplicas": 3, "deployTimeoutSeconds": 3, "containerManifest": "all12.yaml"},
		},
		"parameters": []map[string]any{
			{"key": "ALL12_BANNER", "scope": "environment", "type": "string", "required": true},
			{"key": "ALL12_SECRET", "scope": "service", "service": "all12", "type": "secret", "required": true},
		},
	}, map[string]string{"all12.yaml": all12Manifest})

	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, http.StatusCreated, &pv)

	// Reject 5 distinct cluster-scoped kinds at save time (422).
	for _, tc := range []struct{ apiVer, kind string }{
		{"rbac.authorization.k8s.io/v1", "ClusterRole"},
		{"rbac.authorization.k8s.io/v1", "ClusterRoleBinding"},
		{"v1", "Namespace"},
		{"v1", "PersistentVolume"},
		{"apiextensions.k8s.io/v1", "CustomResourceDefinition"},
	} {
		bad := fmt.Sprintf("apiVersion: %s\nkind: %s\nmetadata:\n  name: bad-%s\n", tc.apiVer, tc.kind, strings.ToLower(tc.kind))
		r, b := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/p520-all12/all12/revisions", envID), map[string]any{"baseRevisionId": "bad", "content": bad})
		if r.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("P5-20 #4b: expected 422 rejecting cluster-scoped %s, got %d: %s", tc.kind, r.StatusCode, b)
		}
	}

	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/site/plan", envID), map[string]any{
		"product":   "p520-all12",
		"versionId": pv.ID,
		"parameters": []map[string]any{
			{"scope": "environment", "key": "ALL12_BANNER", "value": "all12-banner-ok"},
			{"scope": "service", "service": "all12", "key": "ALL12_SECRET", "value": "all12-secret-value-99", "sensitive": true},
		},
		"bindings": []map[string]any{
			{"serviceName": "all12", "replicas": 3, "spec": map[string]string{"cpu": "600m", "memory": "768Mi", "cpuLimit": "2", "memoryLimit": "1Gi"}},
		},
	}, http.StatusOK, nil)
	original := adoptLatestPendingManifest(t, h, envID, "p520-all12", "all12")
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": pv.ID}, http.StatusCreated, nil)

	var proj workflow.Project
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects", envID), map[string]any{
		"name": "p520-all12-deploy", "product": "p520-all12", "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/plan", envID, proj.ID), map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, proj.ID), map[string]any{}, http.StatusAccepted, nil)
	settled := advanceUntilProjectSettled(t, h, envID, proj.ID, 10*time.Second)
	if settled["status"] != workflow.StatusPendingAcceptance {
		t.Fatalf("P5-20 #4b: expected all-12 deploy pending_acceptance, got %+v", settled)
	}

	// Verify ALL 12 objects exist in Fake K8s with ownership labels & SSA fieldManager=hiops.
	expectedObjects := [][2]string{
		{"ServiceAccount", "all12-sa"},
		{"ConfigMap", "all12-cm"},
		{"Secret", "all12-sec"},
		{"PersistentVolumeClaim", "all12-pvc"},
		{"Service", "all12-svc"},
		{"Ingress", "all12-ing"},
		{"Deployment", "all12-deploy"},
		{"StatefulSet", "all12-sts"},
		{"DaemonSet", "all12-ds"},
		{"Job", "all12-job"},
		{"CronJob", "all12-cj"},
		{"HorizontalPodAutoscaler", "all12-hpa"},
	}
	for _, pair := range expectedObjects {
		obj, ok := fakeK8s.currentObject(pair[0], "all12-ns", pair[1])
		if !ok {
			t.Fatalf("P5-20 #4b: missing applied object %s/%s", pair[0], pair[1])
		}
		lbls, _ := obj["metadata"].(map[string]any)["labels"].(map[string]any)
		if lbls[k8s.LabelManagedBy] != "hiops" || lbls[k8s.LabelEnv] != envID || lbls[k8s.LabelService] != "all12" {
			t.Fatalf("P5-20 #4e: %s/%s missing ownership labels: %+v", pair[0], pair[1], lbls)
		}
	}
	fakeK8s.mu.Lock()
	managers := append([]string(nil), fakeK8s.lastManagers...)
	fakeK8s.mu.Unlock()
	if len(managers) < 12 {
		t.Fatalf("expected >=12 SSA PATCH calls, got %d", len(managers))
	}
	for _, fm := range managers {
		if fm != "hiops" {
			t.Fatalf("expected fieldManager=hiops, got %q", fm)
		}
	}

	// Verify image rewrite includes env registry + version tag + @sha256 digest, replicas=3 & spec from site planning,
	// and delivery_live_inventory.artifact_digest equals plan renderDigest.
	dep, _ := fakeK8s.currentObject("Deployment", "all12-ns", "all12-deploy")
	rawDep, _ := json.Marshal(dep)
	wantImg := "harbor.p520.local/apps/all12:2.0.0@sha256:" + imgDigest
	if !strings.Contains(string(rawDep), wantImg) || !strings.Contains(string(rawDep), `"replicas":3`) || !strings.Contains(string(rawDep), `"requests":{"cpu":"600m","memory":"768Mi"}`) ||
		!strings.Contains(string(rawDep), `"limits":{"cpu":"2","memory":"1Gi"}`) {
		t.Fatalf("P5-20 #4c: expected rewritten digest image %s, replicas=3 and spec 600m/768Mi; got %s", wantImg, string(rawDep))
	}
	var planDigest, liveDigest string
	if err := h.DB.QueryRowContext(ctx, `SELECT render_digest FROM delivery_v2_plan_items WHERE project_id=$1 AND service_name='all12'`, proj.ID).Scan(&planDigest); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.QueryRowContext(ctx, `SELECT artifact_digest FROM delivery_live_inventory WHERE environment_id=$1 AND service_name='all12'`, envID).Scan(&liveDigest); err != nil {
		t.Fatal(err)
	}
	if planDigest == "" || liveDigest != planDigest {
		t.Fatalf("P5-20 #4c: live inventory digest %q != plan renderDigest %q", liveDigest, planDigest)
	}

	// Clean drift check across all 12 objects reports 0 drift.
	var cleanDrift k8s.K8sDriftReport
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/drift-check", envID), map[string]any{"product": "p520-all12", "serviceName": "all12"}, http.StatusOK, &cleanDrift)
	if cleanDrift.CheckedObjects != 12 || cleanDrift.Drifted {
		t.Fatalf("expected clean drift check across 12 objects, got %+v", cleanDrift)
	}

	// Full-service rollback on DaemonSet rollout timeout reverts ConfigMap v2->v1 AND deletes newly added v2 HPA.
	v2Manifest := strings.Replace(all12Manifest, `rev: "v1"`, `rev: "v2"`, 1) + `---
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: all12-hpa-v2-extra
spec:
  minReplicas: 2
  maxReplicas: 6
`
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/p520-all12/all12/revisions", envID), map[string]any{"content": v2Manifest, "baseRevisionId": original.ID}, http.StatusCreated, nil)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": pv.ID}, http.StatusCreated, nil)
	fakeK8s.setStallName("all12-ds", true)

	projTO := reinstallProject(t, h, &pv, "p520-all12-rb", "all12")
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, projTO.ID), map[string]any{}, http.StatusAccepted, nil)
	settledTO := advanceUntilProjectSettled(t, h, envID, projTO.ID, 12*time.Second)
	if settledTO["status"] != workflow.StatusFailed {
		t.Fatalf("expected failed after DaemonSet timeout, got %+v", settledTO)
	}
	cmRB, _ := fakeK8s.currentObject("ConfigMap", "all12-ns", "all12-cm")
	if fmt.Sprint(cmRB["data"].(map[string]any)["rev"]) != "v1" {
		t.Fatalf("expected ConfigMap rolled back to v1, got %+v", cmRB)
	}
	if _, still := fakeK8s.currentObject("HorizontalPodAutoscaler", "all12-ns", "all12-hpa-v2-extra"); still {
		t.Fatalf("expected v2 extra HPA deleted on full-service rollback")
	}
}

// TestP520Item4c4e4fFreezeDispatchFirstInstallRetryAndRestartFailurePostgres verifies:
//   - 4c: Post-freeze tamper detected at ContainerDeployExecutor.Dispatch (re-rendered digest != expectedRenderDigest, 0 K8s PATCHes);
//   - 4e: Initial install failure preserves submitted objects (no previous snapshot) and subsequent retry succeeds;
//   - 4f: Platform restart mid-rollout settles on real K8s failure/timeout with full-service rollback.
func TestP520Item4c4e4fFreezeDispatchFirstInstallRetryAndRestartFailurePostgres(t *testing.T) {
	ctx := t.Context()
	fake := newFakeK8sServer("test-only")
	defer fake.close()

	var rejectDeploy atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && rejectDeploy.Load() && strings.HasSuffix(r.URL.Path, "/deployments/web-a") {
			http.Error(w, "simulated transient apply error", http.StatusServiceUnavailable)
			return
		}
		fake.serve(w, r)
	}))
	defer srv.Close()

	h := newRolloutHarness(t, srv.URL)
	svc := h.Server.Execution
	exec, _ := svc.Registry.Get("containerDeploy")

	// 1. (4c) Post-freeze tamper caught at Dispatch: expectedRenderDigest does not match re-rendered manifest.

	revTamper := sampleproduct.SeedActiveManifest(t, h, h.EnvID, "web-a", "rollout", "rollout", manifestV1)
	tamperIn, _ := json.Marshal(map[string]any{
		"product": "rollout", "serviceName": "web-a",
		"manifestRevisionId":   revTamper.ID,
		"expectedRenderDigest": strings.Repeat("0", 64),
	})
	patchBefore := fake.patches()
	if _, err := exec.Dispatch(ctx, execution.DispatchRequest{EnvID: h.EnvID, RunID: "tamper-run", StepInput: tamperIn}); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("P5-20 #4c: expected Dispatch to reject mismatched expectedRenderDigest, got err=%v", err)
	}
	patchAfter := fake.patches()
	if patchAfter != patchBefore {
		t.Fatalf("P5-20 #4c: Dispatch must not apply any K8s object on renderDigest mismatch (patches %d->%d)", patchBefore, patchAfter)
	}

	// 2. (4e) First-install mid-apply failure preserves already submitted ConfigMap (no previous snapshot), and retry succeeds!
	rejectDeploy.Store(true)
	inV1 := rolloutInput(t, h, manifestV1)
	resFail, err := exec.Dispatch(ctx, execution.DispatchRequest{EnvID: h.EnvID, RunID: "first-try", StepInput: inV1})
	if err != nil || !resFail.Done || resFail.Status != execution.StatusFailed {
		t.Fatalf("P5-20 #4e: expected failed first install, got res=%+v err=%v", resFail, err)
	}
	if _, preserved := fake.currentObject("ConfigMap", "b24-ns", "web-a-cfg"); !preserved {
		t.Fatalf("P5-20 #4e: initial install failure must preserve submitted ConfigMap for inspection/retry")
	}
	rejectDeploy.Store(false)
	resRetry, q, err := dispatchRollout(t, exec, h.EnvID, "first-retry", inV1)
	if err != nil || resRetry.Done {
		t.Fatalf("P5-20 #4e: retry dispatch failed: done=%v err=%v", resRetry.Done, err)
	}
	resReady, err := exec.Query(ctx, q)
	if err != nil || resReady.Status != execution.StatusSucceeded {
		t.Fatalf("P5-20 #4e: retry rollout did not succeed: status=%s err=%v", resReady.Status, err)
	}

	// 3. (4f) Platform restart mid-rollout settles on real K8s timeout FAILURE + full-service rollback.
	fake.setStallName("web-a", true)
	v2 := strings.Replace(manifestV1, "ver: v1", "ver: v2", 1) + "---\napiVersion: v1\nkind: Secret\nmetadata: {name: web-a-restart-extra}\n"
	run, err := svc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: h.EnvID, Kind: execution.KindDeliveryPlan, SourceRef: "restart-fail-proj",
		Steps: []execution.StepSpec{{Key: "web-a", ExecutorType: "containerDeploy", Input: rolloutInput(t, h, v2)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,execution_run_id) VALUES('restart-fail-proj',$1,'rf','demo','deploy','running',$2)`, h.EnvID, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,target_kind,action,execution_id,execution_step_id) VALUES('rf-item','restart-fail-proj',$1,'web-a','container:rollout/web-a','container','upgrade',$2,$3)`, h.EnvID, run.ID, run.Steps[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, exists := fake.currentObject("Secret", "b24-ns", "web-a-restart-extra"); !exists {
		t.Fatal("expected v2 Secret applied before simulated restart")
	}

	// Expire rollout receipt deadline & build brand-new execution.Service + ContainerDeployExecutor (zero in-memory state).
	if _, err := h.DB.ExecContext(ctx, `UPDATE exec_targets SET receipt_json=jsonb_set(receipt_json,'{deadlineUnixMilli}','1') WHERE run_id=$1`, run.ID); err != nil {
		t.Fatal(err)
	}
	freshReg := execution.NewRegistry()
	freshReg.Register(&k8s.ContainerDeployExecutor{
		DB:            h.DB,
		CredentialKey: sampleproduct.CredentialKey,
		SiteService:   h.Server.Sites,
	})
	freshSvc := execution.NewService(execution.Options{
		DB:                h.DB,
		Registry:          freshReg,
		OnTargetsTerminal: h.Server.Workflows.ApplyTargetResultsTx,
		OnRunTerminal:     h.Server.Workflows.ApplyRunTerminalTx,
	})
	if _, err := freshSvc.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatalf("restarted AdvanceRun failed: %v", err)
	}
	gotRun, err := freshSvc.GetRun(ctx, h.EnvID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRun.Status != execution.StatusFailed {
		t.Fatalf("P5-20 #4f: restarted service expected failed after real K8s rollout timeout, got %s", gotRun.Status)
	}
	cm, _ := fake.currentObject("ConfigMap", "b24-ns", "web-a-cfg")
	if fmt.Sprint(cm["data"].(map[string]any)["ver"]) != "v1" {
		t.Fatalf("P5-20 #4f: restarted rollback did not restore ConfigMap v1: %+v", cm)
	}
	if _, still := fake.currentObject("Secret", "b24-ns", "web-a-restart-extra"); still {
		t.Fatalf("P5-20 #4f: restarted rollback did not delete newly added v2 Secret")
	}
}

// TestP520Item4gSecretDriftRedactedAndBase64LivePostgres verifies P5-20 #4g security & fidelity:
//   - Live Kubernetes Secret storing write-only stringData as base64 data produces ZERO false drift;
//   - When Secret data is tampered in cluster, drift check detects field_drifted and flags live inventory,
//     WITHOUT leaking either expected or tampered secret values into HTTP response or delivery_live_inventory_events.
func TestP520Item4gSecretDriftRedactedAndBase64LivePostgres(t *testing.T) {
	ctx := t.Context()
	fake := newFakeK8sServer("drift-token")
	defer fake.close()

	h := newRolloutHarness(t, fake.srv.URL)
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", h.EnvID), map[string]any{
		"enabled":     true,
		"config":      map[string]any{"apiServer": fake.srv.URL, "namespace": "b24-ns"},
		"credentials": map[string]any{"bearerToken": "drift-token"},
	}, http.StatusOK, nil)

	const expectedSecret = "P520-Original-Secret-Value-7788"
	const tamperedSecret = "P520-Tampered-Secret-Value-9900"
	const rawSecretVal = "P520-RawData-Secret-Value-1122"
	rawSecretB64 := base64.StdEncoding.EncodeToString([]byte(rawSecretVal))

	secManifest := fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata:
  name: web-a-secret
data:
  rawKey: %q
stringData:
  dbPass: %q
`, rawSecretB64, expectedSecret)

	exec, _ := h.Server.Execution.Registry.Get("containerDeploy")
	res, err := exec.Dispatch(ctx, execution.DispatchRequest{EnvID: h.EnvID, RunID: "sec-seed", StepInput: rolloutInput(t, h, secManifest)})
	if err != nil || !res.Done || res.Status != execution.StatusSucceeded {
		t.Fatalf("seed secret deploy failed: res=%+v err=%v", res, err)
	}

	// Simulate real Kubernetes API server converting write-only stringData into base64 data.
	fake.mutateObject("Secret", "b24-ns", "web-a-secret", func(doc map[string]any) {
		delete(doc, "stringData")
		doc["data"] = map[string]any{
			"rawKey": rawSecretB64,
			"dbPass": base64.StdEncoding.EncodeToString([]byte(expectedSecret)),
		}
	})
	var cleanRep k8s.K8sDriftReport
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/drift-check", h.EnvID), map[string]any{"product": "rollout", "serviceName": "web-a"}, http.StatusOK, &cleanRep)
	if cleanRep.Drifted || cleanRep.CheckedObjects != 1 {
		t.Fatalf("P5-20 #4g: base64 live Secret matching stringData must not false-positive drift: %+v", cleanRep)
	}

	// Tamper live Secret value in cluster -> drift MUST be reported with secret values redacted!
	fake.mutateObject("Secret", "b24-ns", "web-a-secret", func(doc map[string]any) {
		doc["data"].(map[string]any)["dbPass"] = base64.StdEncoding.EncodeToString([]byte(tamperedSecret))
	})
	rDrift, bDrift := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/drift-check", h.EnvID), map[string]any{"product": "rollout", "serviceName": "web-a"})
	if rDrift.StatusCode != http.StatusOK {
		t.Fatalf("drift-check failed (%d): %s", rDrift.StatusCode, bDrift)
	}
	var driftRep k8s.K8sDriftReport
	if err := json.Unmarshal(bDrift, &driftRep); err != nil {
		t.Fatal(err)
	}
	if !driftRep.Drifted || driftRep.DriftedCount != 1 || driftRep.Findings[0].FieldPath != "stringData.dbPass" {
		t.Fatalf("P5-20 #4g: expected 1 Secret field_drifted finding on stringData.dbPass, got %+v", driftRep)
	}
	// Verify zero plaintext secret leakage in BOTH HTTP response and persisted DB event summary!
	for _, secret := range []string{expectedSecret, tamperedSecret, rawSecretVal, rawSecretB64} {
		if strings.Contains(string(bDrift), secret) {
			t.Fatalf("P5-20 #4g SECURITY LEAK: secret %q leaked in drift HTTP response: %s", secret, string(bDrift))
		}
	}
	var eventSummary string
	if err := h.DB.QueryRowContext(ctx, `SELECT summary FROM delivery_live_inventory_events WHERE environment_id=$1 AND target_key='container:rollout/web-a' AND source_kind='k8s_drift' AND acknowledged_at IS NULL ORDER BY at DESC LIMIT 1`, h.EnvID).Scan(&eventSummary); err != nil {
		t.Fatalf("expected unacknowledged k8s_drift event in delivery_live_inventory_events: %v", err)
	}
	if !strings.Contains(eventSummary, "已脱敏") {
		t.Fatalf("expected redacted marker in drift event summary, got %q", eventSummary)
	}
	for _, secret := range []string{expectedSecret, tamperedSecret, rawSecretVal, rawSecretB64} {
		if strings.Contains(eventSummary, secret) {
			t.Fatalf("P5-20 #4g SECURITY LEAK: secret %q leaked in delivery_live_inventory_events.summary: %q", secret, eventSummary)
		}
	}
}

// 两个产品在同一环境都部署 shared-web。包括手选修订的模板和工程回滚使用的历史修订。
func checkSameNameProducts(t *testing.T, h *sampleproduct.ClusterHarness, alpha k8s.ManifestRevision, a, b version.ProductVersion) {
	t.Helper()
	ctx := t.Context()
	const svc = "shared-web"
	base := "/api/v1/environments/" + h.EnvID
	h.API("PUT", base+"/site/plan", site.SavePlanRequest{Product: b.Product, VersionID: b.ID, Bindings: []site.ServiceBinding{{ServiceName: svc, Replicas: 1}}}, 200, nil)
	pending := readPlanRevision(t, h, h.EnvID, b.Product, svc)
	if pending.ID != "" || pending.Pending != 1 {
		t.Fatalf("second product reused first product's revision: %+v", pending)
	}
	var check site.PrecheckRun
	h.API("POST", base+"/site/prechecks", map[string]string{"versionId": b.ID}, 201, &check)
	if check.GateSatisfied {
		t.Fatal("using the other product's manifest passed precheck")
	}
	beta := adoptLatestPendingManifest(t, h, h.EnvID, b.Product, svc)
	if beta.Product != b.Product || beta.Revision != 1 || alpha.Revision != 1 || alpha.ID == beta.ID {
		t.Fatal("wrong service scope")
	}
	path := base + "/k8s/manifests/" + a.Product + "/" + svc
	h.API("POST", path+"/revisions/"+beta.ID+"/adopt", nil, 404, nil)
	h.API("POST", path+"/revisions", k8s.SaveManifestRevisionRequest{BaseRevisionID: beta.ID, Content: beta.Content}, 409, nil)
	requirePreviewField(t, h, path+"/preview", k8s.ManifestPreviewRequest{RevisionID: alpha.ID, VersionID: b.ID}, "versionId")
	requirePreviewField(t, h, path+"/preview", k8s.ManifestPreviewRequest{RevisionID: beta.ID, VersionID: a.ID}, "revisionId")
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	revs, err := (site.RevisionSelection{Product: a.Product, Services: []string{svc}, Pinned: map[string]string{svc: beta.ID}}).Read(ctx, tx, h.EnvID)
	tx.Rollback()
	if err != nil || revs[svc].ID != "" {
		t.Fatal("foreign rollback binding", err)
	}
	executor, _ := h.Server.Execution.Registry.Get("containerDeploy")
	deploy := func(product string, rev k8s.ManifestRevision) error {
		t.Helper()
		input, _ := json.Marshal(map[string]string{"product": product, "serviceName": svc, "manifestRevisionId": rev.ID})
		_, err := executor.Dispatch(ctx, execution.DispatchRequest{EnvID: h.EnvID, RunID: product, StepInput: input})
		return err
	}
	if deploy(a.Product, beta) == nil {
		t.Fatal("accepted a foreign manifest at dispatch")
	}
	for _, rev := range []k8s.ManifestRevision{alpha, beta} {
		if err := deploy(rev.Product, rev); err != nil {
			t.Fatal(err)
		}
	}
	for _, rev := range []k8s.ManifestRevision{alpha, beta} {
		snap, ok, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, rev.Product, svc)
		if err != nil || !ok || snap.Product != rev.Product || snap.RevisionID != rev.ID {
			t.Fatal("wrong applied snapshot", err)
		}
		var executionID string
		if err := h.DB.QueryRowContext(ctx, `SELECT last_execution_id FROM delivery_live_inventory WHERE environment_id=$1 AND product=$2 AND service_name=$3 AND target_key='container:'||$2||'/'||$3`, h.EnvID, rev.Product, svc).Scan(&executionID); err != nil || executionID != rev.Product {
			t.Fatal("wrong deployment inventory", err)
		}
		var report k8s.K8sDriftReport
		h.API("POST", base+"/k8s/drift-check", k8s.K8sDriftCheckRequest{Product: rev.Product, ServiceName: svc}, 200, &report)
		if report.CheckedServices != 1 || report.CheckedObjects != 1 || report.Drifted {
			t.Fatalf("drift scope %+v", report)
		}
	}
}
