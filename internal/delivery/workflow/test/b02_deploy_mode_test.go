package workflow_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

	// Simulate an existing DB version lacking script for tpl-only-svc (like v1 env_local or pre-B02 import).
	if _, err := h.DB.ExecContext(ctx, `DELETE FROM delivery_version_scripts WHERE version_id=$1`, legVer.ID); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b02-legacy-prod",
		"versionId": legVer.ID,
		"bindings": []map[string]any{{
			"serviceName": "tpl-only-svc", "targetEnvironment": "staging", "hosts": []string{"host-a"}, "replicas": 1,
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
	if deployModeItem == nil {
		t.Fatalf("expected failed deploy_mode precheck item, got %+v", legPre.Items)
	}
	waiveResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+legPre.ID+"/items/"+deployModeItem.ID+"/waive", map[string]any{
		"reason": "试图豁免不可豁免的部署方式检查",
	}, nil)
	_ = waiveResp.Body.Close()
	if waiveResp.StatusCode == http.StatusOK {
		t.Fatal("deploy_mode precheck failure must NOT be waivable")
	}

	// GeneratePlan must also reject (422) instead of silently generating startStep!
	var legProj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b02-legacy-proj",
		"product":         "b02-legacy-prod",
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": legVer.ID,
	}, http.StatusCreated, &legProj)
	planResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+legProj.ID+"/actions/plan", map[string]any{}, nil)
	_ = planResp.Body.Close()
	if planResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected GeneratePlan to fail with 422 when host service lacks deploy script, got %d", planResp.StatusCode)
	}
}
