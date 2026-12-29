package workflow_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

func writeManifestFixture(t *testing.T, rootDir, relDir string, manifest map[string]any, files map[string]string) string {
	t.Helper()
	base := filepath.Join(rootDir, filepath.FromSlash(relDir))
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		full := filepath.Join(base, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	mPath := filepath.Join(base, "manifest-v2.json")
	if err := os.WriteFile(mPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(filepath.Join(relDir, "manifest-v2.json"))
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestB02Step1NoStartStepAndDeployModeNonePostgres verifies B02 Step 1:
// 1) Importing a release/template host service without a script is rejected;
// 2) deployMode: "none" is accepted, generates a skipped plan item with reason "版本声明无需部署", and never enters live inventory;
// 3) Pre-existing version rows with template/release host services lacking a script are blocked by both GeneratePlan and non-waivable deploy_mode precheck.
func TestB02Step1NoStartStepAndDeployModeNonePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	artContent := "pkg-payload-v1\n"
	artSHA := sha256Hex(artContent)
	scriptContent := "#!/bin/sh\nset -eu\necho ok\n"
	scriptSHA := sha256Hex(scriptContent)

	// 1. Release host service without script -> import must fail!
	relBad := writeManifestFixture(t, h.KitRoot, "bad-release/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b02-bad-prod",
		"name":          "缺脚本测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "art-1", "type": "package", "name": "svc.conf",
			"service_name": "no-script-svc", "version": "1.0.0",
			"path": "/svc.conf", "checksum_sha256": artSHA, "size": len(artContent),
		}},
		"services": []map[string]any{{
			"name": "no-script-svc", "app": "b02-bad-prod", "tier": "M2",
			"deployMode": "release", "artifactRefs": []string{"art-1"},
			"defaultReplicas": 1, "deployTimeoutSeconds": 300,
		}},
	}, map[string]string{"/svc.conf": artContent})

	badResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": relBad,
	}, nil)
	_ = badResp.Body.Close()
	if badResp.StatusCode == http.StatusCreated {
		t.Fatalf("expected import of release host service without script to be rejected, got 201")
	}

	// 2. deployMode: "none" service -> import succeeds, plan marks skip ("版本声明无需部署"), never enters live inventory!
	relNone := writeManifestFixture(t, h.KitRoot, "none-mode/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b02-none-prod",
		"name":          "无需部署服务产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "art-1", "type": "package", "name": "svc.conf",
			"service_name": "meta-only-svc", "version": "1.0.0",
			"path": "/svc.conf", "checksum_sha256": artSHA, "size": len(artContent),
		}},
		"services": []map[string]any{{
			"name": "meta-only-svc", "app": "b02-none-prod", "tier": "M3",
			"deployMode": "none", "artifactRefs": []string{"art-1"},
			"defaultReplicas": 1, "deployTimeoutSeconds": 300,
		}},
	}, map[string]string{"/svc.conf": artContent})

	var noneVer version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": relNone,
	}, http.StatusCreated, &noneVer)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b02-none-proj",
		"product":         "b02-none-prod",
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": noneVer.ID,
	}, http.StatusCreated, &proj)

	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, &plan)
	if len(plan.Items) != 1 {
		t.Fatalf("expected 1 plan item for deployMode=none service, got %d", len(plan.Items))
	}
	if plan.Items[0].Action != workflow.ActionSkip || !strings.Contains(plan.Items[0].Reason, "版本声明无需部署") {
		t.Fatalf("expected deployMode=none item action=skip reason='版本声明无需部署', got action=%q reason=%q", plan.Items[0].Action, plan.Items[0].Reason)
	}

	// Run precheck -> must pass deploy_mode check, then start execution (all skipped -> pending_acceptance), live inventory must stay empty.
	var preRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{
		"versionId": noneVer.ID,
	}, http.StatusCreated, &preRun)
	if !preRun.GateSatisfied {
		t.Fatalf("expected precheck gate satisfied for deployMode=none version, got %+v", preRun)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	var liveResp struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b02-none-prod", nil, http.StatusOK, &liveResp)
	if len(liveResp.Items) != 0 {
		t.Fatalf("deployMode=none service must not enter live inventory, got %+v", liveResp.Items)
	}

	// 3. Pre-existing version in DB whose template host service has no script (e.g. legacy v1 or upgraded row):
	//    - GeneratePlan must reject (no startStep fallback!)
	//    - Precheck must fail with category "deploy_mode" and WaivePrecheckItem must reject waiving it!
	relValid := writeManifestFixture(t, h.KitRoot, "legacy-row/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b02-legacy-prod",
		"name":          "旧模板缺脚本测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "art-1", "type": "package", "name": "svc.conf",
			"service_name": "tpl-only-svc", "version": "1.0.0",
			"path": "/svc.conf", "checksum_sha256": artSHA, "size": len(artContent),
		}},
		"services": []map[string]any{{
			"name": "tpl-only-svc", "app": "b02-legacy-prod", "tier": "M2",
			"deployMode": "template", "artifactRefs": []string{"art-1"},
			"defaultReplicas": 1, "deployTimeoutSeconds": 300,
		}},
		"scripts": []map[string]any{{
			"name": "tpl-only-svc-deploy", "service": "tpl-only-svc",
			"type": "shell", "path": "/deploy.sh", "sha256": scriptSHA,
		}},
	}, map[string]string{"/svc.conf": artContent, "/deploy.sh": scriptContent})

	var legVer version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": relValid,
	}, http.StatusCreated, &legVer)

	// Simulate an existing DB version lacking script for tpl-only-svc.
	if _, err := h.DB.ExecContext(ctx, `DELETE FROM delivery_version_scripts WHERE version_id=$1`, legVer.ID); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b02-legacy-prod",
		"versionId": legVer.ID,
		"bindings": []map[string]any{{
			"serviceName": "tpl-only-svc", "hosts": []string{"host-a"}, "replicas": 1,
		}},
	}, http.StatusOK, nil)

	// Precheck must fail with deploy_mode item, and waiving it must be rejected.
	var legPre site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{
		"versionId": legVer.ID,
	}, http.StatusCreated, &legPre)
	var deployModeItem *site.PrecheckItem
	for i := range legPre.Items {
		if legPre.Items[i].Category == "deploy_mode" && legPre.Items[i].Status == site.PrecheckFailed {
			deployModeItem = &legPre.Items[i]
			break
		}
	}
	if deployModeItem == nil || deployModeItem.Waivable {
		t.Fatalf("expected failed deploy_mode precheck item, got %+v", legPre.Items)
	}
	waiveResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+legPre.ID+"/items/"+deployModeItem.ID+"/waive", map[string]any{
		"reason": "试图豁免不可豁免的部署方式检查",
	}, nil)
	_ = waiveResp.Body.Close()
	if waiveResp.StatusCode == http.StatusOK {
		t.Fatal("deploy_mode precheck failure must NOT be waivable")
	}

	// D-11: the plan is generated with the service marked, never with a silent
	// startStep, and start is refused until the row is fixed or skipped.
	var legProj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b02-legacy-proj",
		"product":         "b02-legacy-prod",
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": legVer.ID,
	}, http.StatusCreated, &legProj)
	var legPlan workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+legProj.ID+"/actions/plan", map[string]any{}, http.StatusOK, &legPlan)
	marked := 0
	for _, it := range legPlan.Items {
		if it.PlanIssue != "" {
			marked++
		}
		if it.ScriptName == "startStep" {
			t.Fatalf("plan must not fall back to startStep: %+v", it)
		}
	}
	if marked == 0 {
		t.Fatalf("expected the service without a deploy script to be marked, got %+v", legPlan.Items)
	}
	startResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+legProj.ID+"/actions/start", map[string]any{}, nil)
	startBody, _ := io.ReadAll(startResp.Body)
	_ = startResp.Body.Close()
	if startResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected start to be refused while a plan row cannot run, got %d %s", startResp.StatusCode, startBody)
	}
}

// TestB02Step2SendArtifactDeliveryTamperAndIdempotentRetryPostgres verifies B02 Step 2:
// 3) report-worker script checks ${HIOPS_ARTIFACT_DIR}/report-worker.tar.gz exists and reads it -> succeeds;
// 4) tampering 1 byte in stored version artifact causes sendArtifact to fail with digest mismatch ("摘要不符");
// 5) retrying / re-deploying when the artifact is already staged with matching SHA-256 skips HTTP download (0 downloads).
func TestB02Step2SendArtifactDeliveryTamperAndIdempotentRetryPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	tarPayload := "REPORT-WORKER-TAR-PAYLOAD-V1\n"
	tarSHA := sha256Hex(tarPayload)
	scriptBody := "#!/bin/sh\nset -eu\ntest -s \"${HIOPS_ARTIFACT_DIR}/report-worker.tar.gz\"\ncat \"${HIOPS_ARTIFACT_DIR}/report-worker.tar.gz\"\n"
	scriptSHA := sha256Hex(scriptBody)

	relPath := writeManifestFixture(t, h.KitRoot, "b02-stage/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b02-stage-prod",
		"name":          "制品流式下发测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "art-rw-tar", "type": "package", "name": "report-worker.tar.gz",
			"service_name": "report-worker", "version": "1.0.0",
			"path": "/report-worker/1.0.0/report-worker.tar.gz", "checksum_sha256": tarSHA, "size": len(tarPayload),
		}},
		"services": []map[string]any{{
			"name": "report-worker", "app": "b02-stage-prod", "tier": "M3",
			"deployMode": "release", "artifactRefs": []string{"art-rw-tar"},
			"defaultReplicas": 1, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "report-worker-deploy", "service": "report-worker", "type": "shell",
			"path": "/scripts/report-worker-deploy.sh", "sha256": scriptSHA,
		}},
	}, map[string]string{
		"/report-worker/1.0.0/report-worker.tar.gz": tarPayload,
		"/scripts/report-worker-deploy.sh":          scriptBody,
	})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": relPath,
	}, http.StatusCreated, &ver)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b02-stage-prod",
		"versionId": ver.ID,
		"bindings": []map[string]any{{
			"serviceName": "report-worker", "hosts": []string{nodeName}, "replicas": 1,
		}},
	}, http.StatusOK, nil)
	var pre site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("expected precheck satisfied, got %+v", pre)
	}

	// Test 4 FIRST (before file is staged on host): flip 1 byte in the version store file -> must fail with "摘要不符"!
	var storageLoc string
	if err := h.DB.QueryRowContext(ctx, `SELECT storage_location FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_id='art-rw-tar'`, ver.ID).Scan(&storageLoc); err != nil {
		t.Fatal(err)
	}
	origBytes, err := os.ReadFile(storageLoc)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), origBytes...)
	tampered[0] ^= 0x01
	if err := os.WriteFile(storageLoc, tampered, 0o600); err != nil {
		t.Fatal(err)
	}

	var projTamper workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b02-tamper-proj",
		"product":         "b02-stage-prod",
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": ver.ID,
	}, http.StatusCreated, &projTamper)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projTamper.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	// 规划后的版本引用丢失时，不能省掉下发步骤继续运行部署脚本。
	const refs = `UPDATE delivery_version_services SET artifact_refs=ARRAY[$2::text] WHERE version_id=$1 AND service_name='report-worker'`
	planExec(t, h.DB, refs, ver.ID, "lost-artifact")
	start := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + projTamper.ID + "/actions/start"
	h.API(http.MethodPost, start, map[string]any{}, http.StatusConflict, nil)
	var count int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs WHERE environment_id=$1 AND source_ref=$2`, h.EnvID, projTamper.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("incomplete version started %d executions: %v", count, err)
	}
	planExec(t, h.DB, refs, ver.ID, "art-rw-tar")
	const changeRoot = `UPDATE env_environments SET stage_root=$2 WHERE id=$1`
	var root string
	if err := h.DB.QueryRowContext(ctx, `SELECT stage_root FROM env_environments WHERE id=$1`, h.EnvID).Scan(&root); err != nil {
		t.Fatal(err)
	}
	planExec(t, h.DB, changeRoot, h.EnvID, "")
	h.API(http.MethodPost, start, map[string]any{}, http.StatusConflict, nil)
	planExec(t, h.DB, changeRoot, h.EnvID, root)

	h.API(http.MethodPost, start, map[string]any{}, http.StatusAccepted, nil)
	finalTamper := waitProjectSettled(t, h, projTamper.ID, 45*time.Second)
	if finalTamper.Status != workflow.StatusFailed || len(finalTamper.PlanItems) != 1 || !strings.Contains(finalTamper.PlanItems[0].LastError, "摘要不符") {
		t.Fatalf("expected tampered artifact failure containing '摘要不符', got status=%s items=%+v", finalTamper.Status, finalTamper.PlanItems)
	}

	// Restore valid artifact bytes -> retry succeeds and script sees ${HIOPS_ARTIFACT_DIR}/report-worker.tar.gz!
	if err := os.WriteFile(storageLoc, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	h.TakeFileDownloads()
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projTamper.ID+"/actions/retry", map[string]any{}, http.StatusAccepted, nil)
	finalOK := waitProjectSettled(t, h, projTamper.ID, 45*time.Second)
	if finalOK.Status != workflow.StatusPendingAcceptance || len(finalOK.PlanItems) != 1 || finalOK.PlanItems[0].ExecutionStatus != "succeeded" {
		t.Fatalf("expected restored artifact deploy succeeded, got status=%s items=%+v", finalOK.Status, finalOK.PlanItems)
	}
	if dl := h.TakeFileDownloads(); dl != 1 {
		t.Fatalf("expected exactly 1 HTTP artifact download on initial staging, got %d", dl)
	}

	// Test 5: Re-deploy same version onto same host -> Agent already has file with matching SHA-256 -> 0 HTTP downloads!
	h.TakeFileDownloads()
	var projReuse workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b02-idempotent-proj",
		"product":         "b02-stage-prod",
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": ver.ID,
	}, http.StatusCreated, &projReuse)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projReuse.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projReuse.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	finalReuse := waitProjectSettled(t, h, projReuse.ID, 45*time.Second)
	if finalReuse.Status != workflow.StatusPendingAcceptance || len(finalReuse.PlanItems) != 1 || finalReuse.PlanItems[0].ExecutionStatus != "succeeded" {
		t.Fatalf("expected idempotent re-deploy succeeded, got status=%s items=%+v", finalReuse.Status, finalReuse.PlanItems)
	}
	if dl := h.TakeFileDownloads(); dl != 0 {
		t.Fatalf("expected 0 HTTP artifact downloads on idempotent retry/redeploy, got %d", dl)
	}
}
