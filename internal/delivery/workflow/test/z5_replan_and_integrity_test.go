package workflow_test

import (
	"context"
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

// TestZ5ZeroApprovalDeliveryReplanAndAgentDigestIntegrityPostgres verifies all 任务书 Z5 criteria:
//  1. Scenario ① runs end-to-end (import -> plan -> precheck -> generate plan -> start) with ZERO
//     script or plan approval calls; precheck has NO scripts_approved item; plan freezes atomically on start.
//  2. Version upgrade (1.1.0 with changed script digest) auto-registers the new script and executes cleanly.
//  3. ReplanProject (POST .../actions/replan) after partial success + failure preserves succeeded items as
//     history, discards failed/pending items, regenerates remaining items from live site plan, unfreezes
//     the plan back to "planned", and records audit delivery.plan.replan.
//  4. Tampering with the Agent's local signed script registry digest causes the real hiops-agent to REJECT
//     execution (Agent-side signature/digest integrity check remains intact).
func TestZ5ZeroApprovalDeliveryReplanAndAgentDigestIntegrityPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()

	// 1. Import 1.0.0 & run Scenario ① with ZERO approval actions.
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)

	// Verify script.register.from_version audit was recorded automatically upon import.
	var regAudit int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='script.register.from_version'`, h.EnvID).Scan(&regAudit); err != nil || regAudit < 1 {
		t.Fatalf("expected script.register.from_version audit on import, got count=%d err=%v", regAudit, err)
	}

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "report-worker", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "18080"},
		},
	}, http.StatusOK, nil)

	// Precheck passes with ZERO scripts_approved items.
	var pre1 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, &pre1)
	if !pre1.GateSatisfied {
		t.Fatalf("expected precheck passed without any script approval, got %+v", pre1)
	}
	for _, it := range pre1.Items {
		if it.Category == "scripts_approved" {
			t.Fatalf("Z5: precheck must not emit scripts_approved item: %+v", it)
		}
	}

	var proj1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "z5-zero-approval-deploy",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &proj1)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	// Start execution directly without /actions/approve; plan freezes atomically!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &proj1)
	if !proj1.PlanFrozen || proj1.PlanDigest == "" {
		t.Fatalf("Z5: expected plan frozen atomically on StartExecution, got frozen=%v digest=%q", proj1.PlanFrozen, proj1.PlanDigest)
	}
	settled1 := waitProjectSettled(t, h, proj1.ID, 30*time.Second)
	if settled1.Status != workflow.StatusPendingAcceptance || settled1.Summary == nil || settled1.Summary.SucceededItems != 5 {
		t.Fatalf("Z5: expected all 5 services deployed without approval, got status=%s summary=%+v", settled1.Status, settled1.Summary)
	}

	// 2. Test ReplanProject (POST .../actions/replan):
	// Create a project, simulate partial success (db-init & cfg-core succeeded) + failure (auth-svc failed),
	// update site plan to move order-api from Agents[1] to Agents[0], call replan -> succeeded items preserved,
	// failed/pending items regenerated from updated site plan, plan unfrozen (status='planned')!
	var projReplan workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "z5-replan-test",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &projReplan)
	var origPlan workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projReplan.ID+"/plan", map[string]any{}, http.StatusOK, &origPlan)
	if len(origPlan.Items) < 3 {
		t.Fatalf("expected >=3 plan items, got %d", len(origPlan.Items))
	}
	// Mark first two items succeeded and third item failed, project status=failed & frozen.
	keptID1, keptID2 := origPlan.Items[0].ID, origPlan.Items[1].ID
	failedID := origPlan.Items[2].ID
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='failed', plan_frozen=true WHERE id=$1`, projReplan.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='succeeded' WHERE id IN ($1,$2)`, keptID1, keptID2); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='failed', last_error='simulated failure' WHERE id=$1`, failedID); err != nil {
		t.Fatal(err)
	}

	// Update site plan: move report-worker onto Agents[0] before replanning.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "report-worker", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
	}, http.StatusOK, nil)

	var replanned workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projReplan.ID+"/actions/replan", map[string]any{}, http.StatusOK, &replanned)
	if replanned.Frozen {
		t.Fatalf("Z5: expected replanned project to be unfrozen (frozen=false)")
	}
	var keptFound1, keptFound2, failedStillPresent, movedWorker bool
	for _, it := range replanned.Items {
		if it.ID == keptID1 && it.ExecutionStatus == "succeeded" {
			keptFound1 = true
		}
		if it.ID == keptID2 && it.ExecutionStatus == "succeeded" {
			keptFound2 = true
		}
		if it.ID == failedID {
			failedStillPresent = true
		}
		if it.ServiceName == "report-worker" && it.TargetKey == h.Agents[0].Name && it.ExecutionStatus == "pending" {
			movedWorker = true
		}
	}
	if !keptFound1 || !keptFound2 || failedStillPresent || !movedWorker {
		t.Fatalf("Z5 replan mismatch: kept1=%v kept2=%v failedStillPresent=%v movedWorker=%v items=%+v",
			keptFound1, keptFound2, failedStillPresent, movedWorker, replanned.Items)
	}
	var replanAudit int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='delivery.plan.replan' AND resource_id=$2`, h.EnvID, projReplan.ID).Scan(&replanAudit); err != nil || replanAudit != 1 {
		t.Fatalf("Z5: expected 1 delivery.plan.replan audit, got count=%d err=%v", replanAudit, err)
	}

	// 3. Import 1.1.0 (changed order-api script digest) & upgrade with ZERO approval actions!
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v110)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v110.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "1", "memory": "512Mi"}},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "2Gi"}},
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
			{"serviceName": "report-worker", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
		},
		"parameters": []map[string]any{
			{"key": "ORDER_RATE_LIMIT", "scope": "service", "service": "order-api", "value": "300"},
		},
	}, http.StatusOK, nil)
	var pre2 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, &pre2)
	if !pre2.GateSatisfied {
		t.Fatalf("expected 1.1.0 precheck passed without approval, got %+v", pre2)
	}

	var projUpg workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "z5-upgrade-1.1.0",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioUpgrade,
		"targetVersionId": v110.ID,
	}, http.StatusCreated, &projUpg)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projUpg.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projUpg.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	settledUpg := waitProjectSettled(t, h, projUpg.ID, 30*time.Second)
	if settledUpg.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("Z5: expected 1.1.0 upgrade with changed script digest to succeed, got %s summary=%+v", settledUpg.Status, settledUpg.Summary)
	}

	// 4. Tamper with Agent local signed script cache (script-registry.signed.json) AND ops_scripts content
	// without updating sha256 -> verify real Agent refuses execution on digest/signature tamper!
	var cfgDigest string
	for _, sc := range v110.Scripts {
		if sc.Service == "cfg-core" {
			cfgDigest = strings.ToLower(sc.SHA256)
			break
		}
	}
	if cfgDigest == "" {
		t.Fatal("missing cfg-core script digest in v110")
	}
	cachePath := filepath.Join(h.Agents[0].RootDir, "script-registry.signed.json")
	rawCache, rerr := os.ReadFile(cachePath)
	if rerr != nil || !strings.Contains(string(rawCache), cfgDigest) {
		t.Fatalf("expected Agent local signed cache at %s containing %s, err=%v", cachePath, cfgDigest, rerr)
	}
	// Corrupt the cached script digest in Agent's local signed-script cache on disk.
	tamperedCache := strings.Replace(string(rawCache), cfgDigest, strings.Repeat("f", 64), 1)
	if err := os.WriteFile(cachePath, []byte(tamperedCache), 0o600); err != nil {
		t.Fatal(err)
	}
	// Also tamper content in env ops_scripts without updating sha256 so the server skips it when re-signing.
	if _, err := h.EnvDB().ExecContext(ctx, `UPDATE ops_scripts SET content = content || E'\n# tampered' WHERE lower(sha256)=$1`, cfgDigest); err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnvDB().ExecContext(ctx, `UPDATE ops_script_registry_meta SET revision = revision + 1, updated_at = now()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	var cmdOut map[string]any
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/commands", map[string]any{
		"name":         "z5-tampered-script-check",
		"hosts":        []string{h.Agents[0].Name},
		"scriptDigest": cfgDigest,
		"scriptType":   "shell",
	}, http.StatusAccepted, &cmdOut)
	runID, _ := cmdOut["runId"].(string)
	if runID == "" {
		runID, _ = cmdOut["id"].(string)
	}
	if runID == "" {
		t.Fatalf("expected runId from ops/commands, got %+v", cmdOut)
	}
	deadline := time.Now().Add(15 * time.Second)
	var finalStatus, lastErr string
	for time.Now().Before(deadline) {
		_, _ = h.Server.ExecutionService().AdvanceRun(ctx, runID)
		var runView struct {
			Status string `json:"status"`
			Error  string `json:"errorMessage"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/executions/"+runID, nil, http.StatusOK, &runView)
		finalStatus, lastErr = runView.Status, runView.Error
		if finalStatus == "failed" || finalStatus == "succeeded" || finalStatus == "succeeded_with_warnings" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if finalStatus != "failed" {
		t.Fatalf("Z5: expected real Agent to REJECT tampered script digest, got status=%s err=%q", finalStatus, lastErr)
	}
}
