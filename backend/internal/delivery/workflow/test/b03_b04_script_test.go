package workflow_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB03ActionSpecificScriptSelectionPostgres verifies B03:
// - Manifest v2 script action (install/upgrade/rollback/uninstall) selects the right script per plan action;
// - Plan preview records scriptName matching the executed script;
// - Deploy executes auth-svc-install (HIOPS_ACTION=install); upgrade executes auth-svc-upgrade (HIOPS_ACTION=upgrade).
func TestB03ActionSpecificScriptSelectionPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	art1 := "auth-payload-1.0.0\n"
	art2 := "auth-payload-1.1.0\n"
	installSc := "#!/bin/sh\nset -eu\necho \"FROM_INSTALL_SCRIPT action=${HIOPS_ACTION}\"\n"
	upgradeSc := "#!/bin/sh\nset -eu\necho \"FROM_UPGRADE_SCRIPT action=${HIOPS_ACTION}\"\n"

	mkRel := func(verStr, artBody string, upgradeFrom []string) string {
		m := map[string]any{
			"formatVersion": 2,
			"product":       "b03-prod",
			"name":          "动作脚本测试产品",
			"version":       verStr,
			"artifactory": []map[string]any{{
				"id": "art-auth", "type": "package", "name": "auth.conf", "service_name": "auth-svc",
				"version": verStr, "path": "/auth.conf", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
			}},
			"services": []map[string]any{{
				"name": "auth-svc", "app": "b03-prod", "tier": "M2", "deployMode": "release",
				"artifactRefs": []string{"art-auth"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
			}},
			"scripts": []map[string]any{
				{"name": "auth-svc-install", "service": "auth-svc", "action": "install", "type": "shell", "path": "/install.sh", "sha256": sha256Hex(installSc)},
				{"name": "auth-svc-upgrade", "service": "auth-svc", "action": "upgrade", "type": "shell", "path": "/upgrade.sh", "sha256": sha256Hex(upgradeSc)},
			},
		}
		if len(upgradeFrom) > 0 {
			m["upgradeFrom"] = upgradeFrom
		}
		return writeManifestFixture(t, h.KitRoot, "b03/"+verStr, m, map[string]string{
			"/auth.conf":  artBody,
			"/install.sh": installSc,
			"/upgrade.sh": upgradeSc,
		})
	}

	var v1, v2 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": mkRel("1.0.0", art1, nil)}, http.StatusCreated, &v1)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": mkRel("1.1.0", art2, []string{"1.0.0"})}, http.StatusCreated, &v2)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b03-prod", "versionId": v1.ID,
		"bindings": []map[string]any{{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v1.ID}, http.StatusCreated, nil)

	// 1. Deploy v1.0.0 -> plan preview must select auth-svc-install, node output FROM_INSTALL_SCRIPT.
	var p1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b03-deploy", "product": "b03-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v1.ID,
	}, http.StatusCreated, &p1)
	var plan1 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/plan", map[string]any{}, http.StatusOK, &plan1)
	if len(plan1.Items) != 1 || plan1.Items[0].ScriptName != "auth-svc-install" {
		t.Fatalf("deploy plan preview expected scriptName=auth-svc-install, got %+v", plan1.Items)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	s1 := waitProjectSettled(t, h, p1.ID, 45*time.Second)
	if s1.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("deploy failed: %+v", s1.Summary)
	}
	var out1 string
	if err := h.DB.QueryRowContext(ctx, `SELECT coalesce(t.output_json::text,'') FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id WHERE t.run_id=$1 AND s.executor_type='script' LIMIT 1`, s1.ExecutionRunID).Scan(&out1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out1, "FROM_INSTALL_SCRIPT action=install") {
		t.Fatalf("expected install script output, got: %s", out1)
	}

	// 2. Upgrade to v1.1.0 -> plan preview must select auth-svc-upgrade, node output FROM_UPGRADE_SCRIPT!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b03-prod", "versionId": v2.ID,
		"bindings": []map[string]any{{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v2.ID}, http.StatusCreated, nil)
	var p2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b03-upgrade", "product": "b03-prod", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v2.ID,
	}, http.StatusCreated, &p2)
	var plan2 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p2.ID+"/actions/plan", map[string]any{}, http.StatusOK, &plan2)
	if len(plan2.Items) != 1 || plan2.Items[0].ScriptName != "auth-svc-upgrade" {
		t.Fatalf("upgrade plan preview expected scriptName=auth-svc-upgrade, got %+v", plan2.Items)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p2.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	s2 := waitProjectSettled(t, h, p2.ID, 45*time.Second)
	if s2.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("upgrade failed: %+v", s2.Summary)
	}
	var out2 string
	if err := h.DB.QueryRowContext(ctx, `SELECT coalesce(t.output_json::text,'') FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id WHERE t.run_id=$1 AND s.executor_type='script' LIMIT 1`, s2.ExecutionRunID).Scan(&out2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2, "FROM_UPGRADE_SCRIPT action=upgrade") {
		t.Fatalf("expected upgrade script output, got: %s", out2)
	}
}

// TestB04ScriptTimeoutRespectsDeployTimeoutSecondsPostgres verifies B04:
// - Host script step passes deployTimeoutSeconds as input.timeout and deployTimeoutSeconds+60 as kernel step timeout;
// - A script completing within deployTimeoutSeconds succeeds;
// - A script exceeding deployTimeoutSeconds fails cleanly with "脚本执行超时（N 秒）" (NOT unconfirmed).
func TestB04ScriptTimeoutRespectsDeployTimeoutSecondsPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	artBody := "b04-payload\n"
	okScript := "#!/bin/sh\nset -eu\nsleep 1\necho b04-ok\n"
	slowScript := "#!/bin/sh\nset -eu\nsleep 15\necho b04-never\n"

	// 1. Service with deployTimeoutSeconds=200 (verifies >120s is passed verbatim & kernel gets 260s).
	rel200 := writeManifestFixture(t, h.KitRoot, "b04-200/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b04-200",
		"name":          "超时透传测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "svc.conf", "service_name": "svc-200", "version": "1.0.0",
			"path": "/svc.conf", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "svc-200", "app": "b04-200", "tier": "M3", "deployMode": "release",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 200,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "svc-200-install", "service": "svc-200", "action": "install", "type": "shell",
			"path": "/install.sh", "sha256": sha256Hex(okScript),
		}},
	}, map[string]string{"/svc.conf": artBody, "/install.sh": okScript})

	var v200 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel200}, http.StatusCreated, &v200)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b04-200", "versionId": v200.ID,
		"bindings": []map[string]any{{"serviceName": "svc-200", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v200.ID}, http.StatusCreated, nil)
	var p200 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b04-200-proj", "product": "b04-200", "scenario": workflow.ScenarioDeploy, "targetVersionId": v200.ID,
	}, http.StatusCreated, &p200)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p200.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p200.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	s200 := waitProjectSettled(t, h, p200.ID, 45*time.Second)
	if s200.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("expected 200s-timeout script to succeed, got %s (%+v)", s200.Status, s200.Summary)
	}
	var inputTimeout, stepTimeout int
	if err := h.DB.QueryRowContext(ctx, `SELECT coalesce((input_json->>'timeout')::int,0), coalesce((policy_json->>'timeoutSeconds')::int,0)
FROM exec_steps WHERE run_id=$1 AND executor_type='script' LIMIT 1`, s200.ExecutionRunID).Scan(&inputTimeout, &stepTimeout); err != nil {
		t.Fatal(err)
	}
	if inputTimeout != 200 || stepTimeout != 260 {
		t.Fatalf("expected script input.timeout=200 and kernel policy.timeoutSeconds=260, got input=%d step=%d", inputTimeout, stepTimeout)
	}

	// 2. Service with deployTimeoutSeconds=2 and script sleeping 15s -> must fail cleanly with "脚本执行超时（2 秒）" (NOT unconfirmed!).
	relSlow := writeManifestFixture(t, h.KitRoot, "b04-slow/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b04-slow",
		"name":          "脚本超时测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "svc.conf", "service_name": "svc-slow", "version": "1.0.0",
			"path": "/svc.conf", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "svc-slow", "app": "b04-slow", "tier": "M3", "deployMode": "release",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 2,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "svc-slow-install", "service": "svc-slow", "action": "install", "type": "shell",
			"path": "/install.sh", "sha256": sha256Hex(slowScript),
		}},
	}, map[string]string{"/svc.conf": artBody, "/install.sh": slowScript})

	var vSlow version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relSlow}, http.StatusCreated, &vSlow)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b04-slow", "versionId": vSlow.ID,
		"bindings": []map[string]any{{"serviceName": "svc-slow", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vSlow.ID}, http.StatusCreated, nil)
	var pSlow workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b04-slow-proj", "product": "b04-slow", "scenario": workflow.ScenarioDeploy, "targetVersionId": vSlow.ID,
	}, http.StatusCreated, &pSlow)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pSlow.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pSlow.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	sSlow := waitProjectSettled(t, h, pSlow.ID, 45*time.Second)
	if sSlow.Status != workflow.StatusFailed || len(sSlow.PlanItems) != 1 || sSlow.PlanItems[0].ExecutionStatus != "failed" {
		t.Fatalf("expected script timeout to end as failed (not unconfirmed), got status=%s items=%+v", sSlow.Status, sSlow.PlanItems)
	}
	if !strings.Contains(sSlow.PlanItems[0].LastError, "脚本执行超时（2 秒）") {
		t.Fatalf("expected LastError to contain '脚本执行超时（2 秒）', got: %q", sSlow.PlanItems[0].LastError)
	}
}
