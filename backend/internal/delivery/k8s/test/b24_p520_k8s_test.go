package k8s_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

func shaHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func writeK8sManifestFixture(t *testing.T, kitRoot, relDir string, manifest map[string]any, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(kitRoot, filepath.FromSlash(relDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	mp := filepath.Join(dir, "manifest-v2.json")
	if err := os.WriteFile(mp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(filepath.Join(relDir, "manifest-v2.json"))
}

// TestB24P520ContainerRevisionsRenderSSAFullRollbackAsyncParallelRestartAndDriftPostgres verifies
// EVERY completion criterion of P5-20 #4 and Taskbook B24 against a Fake K8s API Server + real PostgreSQL:
//  1. TestContainerStepContract covers the container step input contract.
//  2. Whitelist: Deployment + ConfigMap + Secret + Service + Ingress deploy via SSA (fieldManager=hiops, preserving third-party annotations);
//     ClusterRole / Namespace rejected at save time (422);
//  3. ${PARAM} substitution from frozen B05 parameter snapshot (never plaintext params in exec_steps);
//  4. Post-plan manifest edit rejected at start time (409 renderDigest mismatch);
//  5. Rollout timeout rolls back the ENTIRE service (Deployment + ConfigMap + deletes newly added Secret);
//  6. Stop/Cancel mid-rollout rolls back entire service and settles target cancelled;
//  7. Platform restart mid-rollout: new executor instance polls real K8s API via persisted receipt (no fake success!);
//  8. Two M3 container services roll out concurrently in parallel;
//  9. K8s drift check detects modified ConfigMap & deleted Service and flags live inventory;
//
// 10. Environment without k8s_cluster cannot deploy even if a stale platform row exists in DB.
func TestB24P520ContainerRevisionsRenderSSAFullRollbackAsyncParallelRestartAndDriftPostgres(t *testing.T) {
	ctx := context.Background()
	fakeK8s := newFakeK8sServer("b24-secret-token")
	defer fakeK8s.close()

	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	envID := h.EnvID

	// Register env-scoped k8s_cluster.
	r, b := doJSON(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), map[string]any{
		"enabled": true,
		"config": map[string]any{
			"apiServer":             fakeK8s.srv.URL,
			"namespace":             "b24-ns",
			"imageRegistryHost":     "registry.site.local/apps",
			"rolloutTimeoutSeconds": 10,
		},
		"credentials": map[string]any{"bearerToken": "b24-secret-token"},
	})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("save env k8s_cluster failed (%d): %s", r.StatusCode, b)
	}

	// 2. Cluster-scoped objects (ClusterRole, Namespace) MUST be rejected at save time (422)!
	for _, badYAML := range []string{
		"apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: bad-cr\n",
		"apiVersion: v1\nkind: Namespace\nmetadata:\n  name: bad-ns\n",
	} {
		rb, bb := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/web-a/revisions", envID), map[string]any{
			"content": badYAML,
		})
		if rb.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("B24 #2: expected 422 for cluster-scoped YAML, got %d: %s", rb.StatusCode, bb)
		}
	}

	// Create two M3 container services: web-a (Deployment + ConfigMap + Secret + Service + Ingress + ${APP_BANNER}) and web-b!
	manifestA1 := `apiVersion: v1
kind: ConfigMap
metadata:
  name: web-a-cfg
data:
  banner: "${APP_BANNER}"
  ver: "v1"
---
apiVersion: v1
kind: Secret
metadata:
  name: web-a-sec
stringData:
  apiKey: "${API_SECRET}"
---
apiVersion: v1
kind: Service
metadata:
  name: web-a-svc
spec:
  ports:
    - port: 8080
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: web-a-ing
spec:
  rules:
    - host: web-a.local
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web-a
spec:
  replicas: 2
  template:
    spec:
      containers:
        - name: web-a
          image: vendor.io/team/web-a:1.0.0
`
	manifestB1 := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web-b
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: web-b
          image: vendor.io/team/web-b:1.0.0
`
	rel100 := writeK8sManifestFixture(t, h.KitRoot, "b24/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b24-prod",
		"name":          "B24 容器专项",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "img-a", "type": "image", "name": "web-a", "service_name": "web-a", "version": "1.0.0", "path": "/web-a.yaml", "checksum_sha256": shaHex(manifestA1), "size": len(manifestA1)},
			{"id": "img-b", "type": "image", "name": "web-b", "service_name": "web-b", "version": "1.0.0", "path": "/web-b.yaml", "checksum_sha256": shaHex(manifestB1), "size": len(manifestB1)},
		},
		"services": []map[string]any{
			{"name": "web-a", "app": "b24-prod", "tier": "M3", "deployMode": "container", "artifactRefs": []string{"img-a"}, "defaultReplicas": 2, "deployTimeoutSeconds": 3, "containerManifest": "/web-a.yaml"},
			{"name": "web-b", "app": "b24-prod", "tier": "M3", "deployMode": "container", "artifactRefs": []string{"img-b"}, "defaultReplicas": 1, "deployTimeoutSeconds": 10, "containerManifest": "/web-b.yaml"},
		},
		"parameters": []map[string]any{
			{"key": "APP_BANNER", "scope": "environment", "type": "string", "required": true},
			{"key": "API_SECRET", "scope": "service", "service": "web-a", "type": "secret", "required": true},
		},
	}, map[string]string{"/web-a.yaml": manifestA1, "/web-b.yaml": manifestB1})

	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel100}, http.StatusCreated, &v100)

	// Configure site plan + parameters -> auto-seeds pending proposals for web-a and web-b.
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/site/plan", envID), map[string]any{
		"product":   "b24-prod",
		"versionId": v100.ID,
		"parameters": []map[string]any{
			{"scope": "environment", "key": "APP_BANNER", "value": "hello-hiops-b24"},
			{"scope": "service", "service": "web-a", "key": "API_SECRET", "value": "top-secret-k8s-key", "sensitive": true},
		},
		"bindings": []map[string]any{
			{"serviceName": "web-a", "replicas": 2, "spec": map[string]string{"cpu": "500m", "memory": "512Mi"}},
			{"serviceName": "web-b", "replicas": 1, "spec": map[string]string{"cpu": "250m", "memory": "256Mi"}},
		},
	}, http.StatusOK, nil)

	activeA := adoptLatestPendingManifest(t, h, envID, "web-a")
	previewPath := fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/web-a/preview", envID)
	previewRequest := k8s.ManifestPreviewRequest{RevisionID: activeA.ID, VersionID: v100.ID}
	var initial k8s.ManifestPreview
	h.API(http.MethodPost, previewPath, previewRequest, http.StatusOK, &initial)
	if len(initial.RenderDigest) != 64 || len(initial.Objects) != 5 || len(initial.Warnings) != 0 ||
		strings.Contains(initial.RedactedContent, "top-secret-k8s-key") || !strings.Contains(initial.RedactedContent, "已脱敏") {
		t.Fatal("invalid preview projection before planning")
	}
	adoptLatestPendingManifest(t, h, envID, "web-b")
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)

	// 8. Parallel M3 container rollout + 2. Ingress/Secret/SSA + 3. ${PARAM} snapshot substitution!
	// Stall BOTH web-a and web-b initially so we prove BOTH enter running simultaneously in ONE advance!
	fakeK8s.setStallName("web-a", true)
	fakeK8s.setStallName("web-b", true)

	var pPar workflow.Project
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects", envID), map[string]any{
		"name": "b24-parallel-m3", "product": "b24-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pPar)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/plan", envID, pPar.ID), map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, pPar.ID), map[string]any{}, http.StatusAccepted, nil)

	// One AdvanceRun call dispatches BOTH M3 services non-blockingly!
	_, _ = h.Server.Execution.AdvanceWithBurst(ctx, envID)
	var diagProj workflow.Project
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s", envID, pPar.ID), nil, http.StatusOK, &diagProj)
	if _, okA := fakeK8s.currentObject("Deployment", "b24-ns", "web-a"); !okA {
		rawP, _ := json.Marshal(diagProj.PlanItems)
		t.Fatalf("B24 #8: expected web-a dispatched immediately (proj=%s items=%s)", diagProj.Status, string(rawP))
	}
	if _, okB := fakeK8s.currentObject("Deployment", "b24-ns", "web-b"); !okB {
		rawP, _ := json.Marshal(diagProj.PlanItems)
		t.Fatalf("B24 #8: expected web-b dispatched concurrently in parallel with stalled web-a! (proj=%s items=%s)", diagProj.Status, string(rawP))
	}
	// Verify third-party annotation preservation via SSA + ${PARAM} substitution + Secret NOT in exec_steps!
	cmA, okCM := fakeK8s.currentObject("ConfigMap", "b24-ns", "web-a-cfg")
	if !okCM || fmt.Sprint(cmA["data"].(map[string]any)["banner"]) != "hello-hiops-b24" {
		t.Fatalf("B24 #3: expected ${APP_BANNER} substituted in ConfigMap, got %+v", cmA)
	}
	secA, okSec := fakeK8s.currentObject("Secret", "b24-ns", "web-a-sec")
	if !okSec || fmt.Sprint(secA["stringData"].(map[string]any)["apiKey"]) != "top-secret-k8s-key" {
		t.Fatalf("B24 #2/#3: expected Secret deployed with substituted ${API_SECRET}, got %+v", secA)
	}
	if _, okIng := fakeK8s.currentObject("Ingress", "b24-ns", "web-a-ing"); !okIng {
		t.Fatalf("B24 #2: expected Ingress deployed cleanly")
	}
	var leakedCnt int
	_ = h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_steps WHERE input_json::text LIKE '%top-secret-k8s-key%'`).Scan(&leakedCnt)
	if leakedCnt != 0 {
		t.Fatalf("B24 #3 / B05: secret parameter leaked into exec_steps!")
	}

	// 7. Platform restart mid-rollout: create a FRESH execution.Service + ContainerDeployExecutor
	// (simulating server restart with zero in-memory state!) and verify Query reads REAL K8s state!
	freshReg := execution.NewRegistry()
	freshReg.Register(&k8s.ContainerDeployExecutor{
		DB:            h.DB,
		CredentialKey: sampleproduct.CredentialKey,
		SiteService:   h.Server.Sites,
		LoadParamSnapshot: func(ctx context.Context, snapshotID, versionID, serviceName string) (map[string]string, error) {
			snap, err := workflow.LoadParamSnapshotByID(ctx, h.DB, sampleproduct.CredentialKey, snapshotID)
			if err != nil {
				return nil, err
			}
			return site.ParamsForService(snap.Plain, versionID, serviceName, "container"), nil
		},
	})
	freshExecSvc := execution.NewService(execution.Options{
		DB:                h.DB,
		Registry:          freshReg,
		OnTargetsTerminal: h.Server.Workflows.ApplyTargetResultsTx,
		OnRunTerminal:     h.Server.Workflows.ApplyRunTerminalTx,
	})
	// While STILL stalled, freshExecSvc MUST keep project running (NOT fake-succeed)!
	_, _ = freshExecSvc.AdvanceWithBurst(ctx, envID)
	var midProj workflow.Project
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s", envID, pPar.ID), nil, http.StatusOK, &midProj)
	if midProj.Status != workflow.StatusRunning {
		t.Fatalf("B24 #7: after simulated restart while still rolling, expected status=running (no fake success), got %q", midProj.Status)
	}

	// Unstall both -> freshExecSvc settles project to pending_verification!
	fakeK8s.setStallName("web-a", false)
	fakeK8s.setStallName("web-b", false)
	_, _ = freshExecSvc.AdvanceWithBurst(ctx, envID)
	var doneProj workflow.Project
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s", envID, pPar.ID), nil, http.StatusOK, &doneProj)
	if doneProj.Status != workflow.StatusPendingVerification {
		t.Fatalf("B24 #7: expected project pending_verification after unstall on restarted service, got %q", doneProj.Status)
	}

	// Read the executor's persisted result, not just a second call to the renderer.
	var planned, snapshotID string
	if err := h.DB.QueryRowContext(ctx, `SELECT i.render_digest,p.param_snapshot_id FROM delivery_v2_plan_items i
 JOIN delivery_v2_projects p ON p.id=i.project_id WHERE i.project_id=$1 AND i.service_name='web-a'`, pPar.ID).Scan(&planned, &snapshotID); err != nil || snapshotID == "" {
		t.Fatalf("plan or frozen parameters missing: %v", err)
	}
	applied, found, err := k8s.LoadAppliedSnapshot(ctx, h.DB, envID, "web-a")
	if err != nil || !found || applied.RevisionID != activeA.ID || applied.RenderDigest != planned || planned != initial.RenderDigest {
		t.Fatalf("preview, plan and execution differ: %s %s %s", initial.RenderDigest, planned, applied.RenderDigest)
	}
	previewRequest.ParamsRef = snapshotID
	var frozen k8s.ManifestPreview
	h.API(http.MethodPost, previewPath, previewRequest, 200, &frozen)
	if frozen.RenderDigest != planned || strings.Contains(frozen.RedactedContent, "top-secret-k8s-key") {
		t.Fatal("frozen snapshot mismatch")
	}
	t.Logf("revision=%s project=%s digest preview=plan=applied=frozenPreview=%s", activeA.ID, pPar.ID, planned)

	// Add a third-party annotation to web-a Deployment to verify SSA preserves it on subsequent apply!
	fakeK8s.mutateObject("Deployment", "b24-ns", "web-a", func(d map[string]any) {
		m := d["metadata"].(map[string]any)
		m["annotations"] = map[string]any{"third-party.io/keep-me": "yes"}
	})

	// 4. Plan freeze tamper guard: generate plan, then save a NEW manifest revision -> start MUST return 409!
	var pTamper workflow.Project
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects", envID), map[string]any{
		"name": "b24-tamper", "product": "b24-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID, "selectedServices": []string{"web-a"},
	}, http.StatusCreated, &pTamper)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/plan", envID, pTamper.ID), map[string]any{"forceReinstallServices": []string{"web-a"}}, http.StatusOK, nil)

	manifestA2 := strings.ReplaceAll(manifestA1, `ver: "v1"`, `ver: "v2"`) + `---
apiVersion: v1
kind: Secret
metadata:
  name: web-a-extra-v2
stringData:
  extra: "only-in-v2"
`
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/manifests/web-a/revisions", envID), map[string]any{
		"content": manifestA2,
		"summary": "升级至 v2 并新增 extra Secret",
	}, http.StatusCreated, nil)

	// First: saving new manifest invalidates precheck (422 precheck_stale).
	rStale, bStale := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, pTamper.ID), map[string]any{})
	if rStale.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("B24 #4a: expected 422 precheck_stale after manifest edit, got %d: %s", rStale.StatusCode, bStale)
	}
	// Second: even after re-running precheck, starting the OLD plan MUST return 409 (active revision / renderDigest mismatch)!
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)
	rStart409, bStart409 := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, pTamper.ID), map[string]any{})
	if rStart409.StatusCode != http.StatusConflict {
		t.Fatalf("B24 #4b: expected 409 when manifest changed after plan generation, got %d: %s", rStart409.StatusCode, bStart409)
	}

	// 5. Rollout timeout rolls back the ENTIRE service (ConfigMap reverts v2->v1 AND newly added web-a-extra-v2 Secret is DELETED)!
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)
	fakeK8s.setStallName("web-a", true)
	var pTimeout workflow.Project
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects", envID), map[string]any{
		"name": "b24-timeout-full-rb", "product": "b24-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID, "selectedServices": []string{"web-a"},
	}, http.StatusCreated, &pTimeout)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/plan", envID, pTimeout.ID), map[string]any{"forceReinstallServices": []string{"web-a"}}, http.StatusOK, nil)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, pTimeout.ID), map[string]any{}, http.StatusAccepted, nil)

	settledTO := advanceUntilProjectSettled(t, h, envID, pTimeout.ID, 12*time.Second)
	if settledTO["status"] != "failed" {
		t.Fatalf("B24 #5: expected project failed after 3s rollout timeout, got %v", settledTO["status"])
	}
	cmAfterRB, _ := fakeK8s.currentObject("ConfigMap", "b24-ns", "web-a-cfg")
	if fmt.Sprint(cmAfterRB["data"].(map[string]any)["ver"]) != "v1" {
		t.Fatalf("B24 #5: expected ConfigMap rolled back from v2 to v1, got %+v", cmAfterRB)
	}
	if _, stillExists := fakeK8s.currentObject("Secret", "b24-ns", "web-a-extra-v2"); stillExists {
		t.Fatalf("B24 #5: expected newly added Secret web-a-extra-v2 to be DELETED during full-service rollback!")
	}
	// Verify SSA preserved third-party annotation across v2 apply AND rollback!
	depAfterRB := fakeK8s.currentDeployment("b24-ns", "web-a")
	anns, _ := depAfterRB["metadata"].(map[string]any)["annotations"].(map[string]any)
	if fmt.Sprint(anns["third-party.io/keep-me"]) != "yes" {
		t.Fatalf("B24 #2: SSA must preserve third-party annotations, got %+v", anns)
	}

	// 6. Stop/Cancel mid-rollout triggers full-service rollback & settles target cancelled!
	var pCancel workflow.Project
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects", envID), map[string]any{
		"name": "b24-cancel-rb", "product": "b24-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID, "selectedServices": []string{"web-a"},
	}, http.StatusCreated, &pCancel)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/plan", envID, pCancel.ID), map[string]any{"forceReinstallServices": []string{"web-a"}}, http.StatusOK, nil)
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/start", envID, pCancel.ID), map[string]any{}, http.StatusAccepted, nil)
	_, _ = h.Server.Execution.AdvanceWithBurst(ctx, envID)

	// Confirm v2 objects were applied, then stop execution!
	if _, existsV2 := fakeK8s.currentObject("Secret", "b24-ns", "web-a-extra-v2"); !existsV2 {
		t.Fatalf("B24 #6: expected v2 Secret applied before cancel")
	}
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/delivery/projects/%s/actions/stop", envID, pCancel.ID), map[string]any{"reason": "测试终止并整服务回滚"}, http.StatusOK, nil)
	_, _ = h.Server.Execution.AdvanceWithBurst(ctx, envID)

	if _, stillExists := fakeK8s.currentObject("Secret", "b24-ns", "web-a-extra-v2"); stillExists {
		t.Fatalf("B24 #6: expected Cancel to delete newly added v2 Secret and roll back entire service!")
	}
	cmAfterCancel, _ := fakeK8s.currentObject("ConfigMap", "b24-ns", "web-a-cfg")
	if fmt.Sprint(cmAfterCancel["data"].(map[string]any)["ver"]) != "v1" {
		t.Fatalf("B24 #6: expected ConfigMap rolled back to v1 on Cancel, got %+v", cmAfterCancel)
	}

	// 9. K8s drift check detects manual cluster tampering & deleted Service and flags live inventory!
	fakeK8s.mutateObject("ConfigMap", "b24-ns", "web-a-cfg", func(d map[string]any) {
		d["data"].(map[string]any)["banner"] = "tampered-manually"
	})
	fakeK8s.deleteObjectDirect("Service", "b24-ns", "web-a-svc")

	var driftRep k8s.K8sDriftReport
	h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/k8s/drift-check", envID), map[string]any{"serviceName": "web-a"}, http.StatusOK, &driftRep)
	if !driftRep.Drifted || driftRep.DriftedCount < 2 {
		t.Fatalf("B24 #9: expected >=2 drift findings (ConfigMap modified + Service missing), got %+v", driftRep)
	}
	var invAfterDrift struct {
		Items []struct {
			ServiceName     string `json:"serviceName"`
			ExternalChanges int    `json:"externalChanges"`
		} `json:"items"`
	}
	h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/site/inventory?product=b24-prod", envID), nil, http.StatusOK, &invAfterDrift)
	flagged := false
	for _, it := range invAfterDrift.Items {
		if it.ServiceName == "web-a" && it.ExternalChanges > 0 {
			flagged = true
		}
	}
	if !flagged {
		t.Fatalf("B24 #9: expected drifted web-a flagged with externalChanges>0 in live inventory, got %+v", invAfterDrift.Items)
	}

	// 10. Deleting env k8s_cluster makes container service unavailable even if a legacy platform row exists in DB!
	h.API(http.MethodDelete, fmt.Sprintf("/api/v1/environments/%s/integrations/k8s_cluster", envID), nil, http.StatusOK, nil)
	_, _ = h.DB.ExecContext(ctx, `INSERT INTO env_integrations(scope,kind,enabled,config) VALUES('platform','k8s_cluster',true,$1::jsonb) ON CONFLICT(scope,kind) DO UPDATE SET enabled=true`, fmt.Sprintf(`{"apiServer":%q}`, fakeK8s.srv.URL))
	rNoCluster, bNoCluster := doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/site/prechecks", envID), map[string]any{"versionId": v100.ID})
	if rNoCluster.StatusCode != http.StatusCreated || !strings.Contains(string(bNoCluster), `"gateSatisfied":false`) || !strings.Contains(string(bNoCluster), "当前环境尚未配置") {
		t.Fatalf("B24 #10: expected env without k8s_cluster to fail precheck (no platform fallback), got (%d): %s", rNoCluster.StatusCode, bNoCluster)
	}
}

func TestContainerStepContract(t *testing.T) {
	ctx := t.Context()
	e := &k8s.ContainerDeployExecutor{}
	const input = `"serviceName":"web","manifestRevisionId":"r1"`
	raw := json.RawMessage("{" + input + "}")
	if err := e.Validate(ctx, raw); err != nil {
		t.Fatal(err)
	}
	targets, err := e.ExpandTargets(ctx, execution.ExpandRequest{StepInput: raw})
	if err != nil || len(targets) != 1 || targets[0].ServiceName != "web" || targets[0].Key != "container:web" {
		t.Fatalf("targets=%v err=%v", targets, err)
	}
	for _, bad := range []string{`{}`, `{"serviceName":"web"}`, `{"manifestRevisionId":"r1"}`,
		`{` + input + `,"manifestYaml":"kind: ConfigMap"}`, `{` + input + `,"containerManifest":""}`,
		`{` + input + `,"params":{"test":"value"}}`, `{` + input + `,"params":{}}`, `{` + input + `,"envId":"lab"}`,
		`{` + input + `,"replica":3}`, `{` + input + `}{}`} {
		raw := json.RawMessage(bad)
		if err := e.Validate(ctx, raw); err == nil {
			t.Errorf("validated %s", bad)
			continue
		}
		if got, err := e.ExpandTargets(ctx, execution.ExpandRequest{StepInput: raw, ServiceName: "other", StepKey: "step"}); err == nil || len(got) > 0 {
			t.Errorf("expanded %s", bad)
		}
		if _, err := e.Dispatch(ctx, execution.DispatchRequest{StepInput: raw, EnvID: "lab"}); err == nil {
			t.Errorf("dispatched %s", bad)
		}
	}
}
