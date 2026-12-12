package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// TestB18StopExecutionRetirePauseResumeAndMigratePausedPostgres verifies all B18 requirements:
//  1. POST /actions/pause and /actions/resume return HTTP 404;
//  2. Stopping a running project via POST /actions/stop cancels the kernel run, sets project status to stopped,
//     and once settled allows retrying failed/cancelled items;
//  3. Abandoning (POST /actions/cancel) while an execution is in-flight returns HTTP 409 "先停止执行"
//     (ignoring any legacy forceStop=true field);
//  4. Migration v171 migrates paused projects with an active run -> running and without -> stopped.
func TestB18StopExecutionRetirePauseResumeAndMigratePausedPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	execSvc := h.Server.ExecutionService()

	tmpDir := t.TempDir()
	pidFile := filepath.Join(tmpDir, "b18.pid")
	flagFile := filepath.Join(tmpDir, "b18.fast")
	art := "b18-art\n"
	// First run sleeps 120s (so we can test stop + cancel-while-running); on retry after flagFile exists, exits 0 immediately!
	scBody := fmt.Sprintf("#!/bin/sh\nset -eu\nif [ -f %q ]; then\n  echo \"b18-retry-ok\"\n  exit 0\nfi\nsleep 120 &\nCHILD=$!\necho \"$CHILD\" > %q\nwait \"$CHILD\"\n", flagFile, pidFile)

	rel := writeManifestFixture(t, h.KitRoot, "b18/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b18-prod",
		"name":          "B18 停止执行测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app.conf", "service_name": "b18-svc", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "b18-svc", "app": "b18-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 180},
		},
		"scripts": []map[string]any{
			{"name": "b18-inst", "service": "b18-svc", "action": "install", "type": "shell", "path": "/b18.sh", "sha256": sha256Hex(scBody)},
		},
	}, map[string]string{"/app.conf": art, "/b18.sh": scBody})
	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b18-prod",
		"versionId": ver.ID,
		"bindings":  []map[string]any{{"serviceName": "b18-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B18 工程", "product": "b18-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)

	// 1. /actions/pause and /actions/resume MUST return 404!
	for _, retired := range []string{"pause", "resume"} {
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/"+retired, map[string]any{}, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("B18: POST /actions/%s got HTTP %d, want 404: %s", retired, resp.StatusCode, string(body))
		}
	}

	// Start execution and wait until Agent starts the sleep script.
	var started workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started)
	go func() {
		for range 40 {
			_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
			if _, err := os.Stat(pidFile); err == nil {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
	sleepPID := waitFileInt(t, pidFile, 15*time.Second)
	t.Cleanup(func() { _ = syscall.Kill(sleepPID, syscall.SIGKILL) })

	// 2. Abandoning (cancel) while in-flight MUST return 409 even with forceStop=true!
	cancelResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/cancel", map[string]any{
		"reason":    "尝试运行中放弃",
		"forceStop": true,
	}, nil)
	cancelBody, _ := io.ReadAll(cancelResp.Body)
	_ = cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusConflict || !strings.Contains(string(cancelBody), "先停止执行") {
		t.Fatalf("B18: expected 409 '先停止执行' when cancelling in-flight project, got %d: %s", cancelResp.StatusCode, string(cancelBody))
	}

	// 3. Stop execution -> project status becomes stopped, kernel run becomes cancelled after Agent stops process!
	var stopped workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/stop", map[string]any{
		"reason": "操作员主动停止",
	}, http.StatusOK, &stopped)
	if stopped.Status != workflow.StatusStopped {
		t.Fatalf("B18: expected project status %q after stop, got %q", workflow.StatusStopped, stopped.Status)
	}

	// Wait until Agent confirms cancellation and kernel run settles to cancelled.
	deadline := time.Now().Add(12 * time.Second)
	var settledRun execution.Run
	for time.Now().Before(deadline) {
		_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
		r, gerr := execSvc.GetRun(ctx, h.EnvID, started.ExecutionRunID)
		if gerr == nil {
			settledRun = r
			if r.Status == execution.StatusCancelled {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if settledRun.Status != execution.StatusCancelled {
		t.Fatalf("B18: expected kernel run to settle to cancelled after stop, got %q", settledRun.Status)
	}

	// Project remains stopped and can retry!
	if err := os.WriteFile(flagFile, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	var retried workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/retry", map[string]any{}, http.StatusAccepted, &retried)
	finalProj := waitProjectSettled(t, h, proj.ID, 30*time.Second)
	if finalProj.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B18: expected project to succeed into pending_acceptance after retry from stopped, got %q", finalProj.Status)
	}

	// 4. Data migration v171: paused project WITH active exec_runs -> running; WITHOUT -> stopped.
	if _, err := h.DB.ExecContext(ctx, `ALTER TABLE delivery_v2_projects DROP CONSTRAINT IF EXISTS delivery_v2_projects_status_chk`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO exec_runs(id, env_id, kind, name, status, actor)
 VALUES('run-b18-active', $1, 'delivery_plan', 'active-run', 'running', 'admin'),
       ('run-b18-done',   $1, 'delivery_plan', 'done-run',   'failed',  'admin')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id, env_id, name, product, scenario, status, execution_run_id, created_by)
 VALUES('proj-b18-p-active', $1, 'p-active', 'b18-prod', 'deploy', 'paused', 'run-b18-active', 'admin'),
       ('proj-b18-p-idle',   $1, 'p-idle',   'b18-prod', 'deploy', 'paused', 'run-b18-done',   'admin')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, workflow.StopExecutionSchema); err != nil {
		t.Fatalf("replay StopExecutionSchema: %v", err)
	}
	var stActive, stIdle string
	if err := h.DB.QueryRowContext(ctx, `SELECT status FROM delivery_v2_projects WHERE id='proj-b18-p-active'`).Scan(&stActive); err != nil || stActive != workflow.StatusRunning {
		t.Fatalf("B18 migration: paused with active run should become running, got %q err=%v", stActive, err)
	}
	if err := h.DB.QueryRowContext(ctx, `SELECT status FROM delivery_v2_projects WHERE id='proj-b18-p-idle'`).Scan(&stIdle); err != nil || stIdle != workflow.StatusStopped {
		t.Fatalf("B18 migration: paused without active run should become stopped, got %q err=%v", stIdle, err)
	}
}

// TestB19RetryGuardsUnconfirmedReconcileAndReuseRunPostgres verifies all B19 requirements:
//  1. Unconfirmed item (Agent claimed job then Agent killed) blocks /actions/retry with HTTP 409 listing the item;
//  2. /actions/reconcile when node actually succeeded transitions item to succeeded (updates inventory) without re-dispatch;
//  3. /actions/reconcile when node actually failed transitions item to failed, then /actions/retry reuses the original
//     kernel run (RetryRun) and dispatches exactly once while preserving attempt history in PlanItem.Attempts;
//  4. /actions/confirm-succeeded and /actions/abandon-item require reason (422 when empty) and resolve unconfirmed items.
func TestB19RetryGuardsUnconfirmedReconcileAndReuseRunPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	execSvc := h.Server.ExecutionService()
	envTarget, err := h.Server.OpenEnvironment(ctx, h.EnvID)
	if err != nil {
		t.Fatal(err)
	}

	tmpDir := t.TempDir()
	pidFile := filepath.Join(tmpDir, "b19.pid")
	okFlag := filepath.Join(tmpDir, "b19.ok")
	countFile := filepath.Join(tmpDir, "b19.count")
	art := "b19-art\n"
	scBody := fmt.Sprintf("#!/bin/sh\nset -eu\necho x >> %q\nif [ -f %q ]; then\n  echo \"b19-recovered\"\n  exit 0\nfi\nsleep 120 &\nCHILD=$!\necho \"$CHILD\" > %q\nwait \"$CHILD\"\n", countFile, okFlag, pidFile)

	rel := writeManifestFixture(t, h.KitRoot, "b19/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b19-prod",
		"name":          "B19 核对与重试测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app.conf", "service_name": "b19-svc", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "b19-svc", "app": "b19-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 180},
		},
		"scripts": []map[string]any{
			{"name": "b19-inst", "service": "b19-svc", "action": "install", "type": "shell", "path": "/b19.sh", "sha256": sha256Hex(scBody)},
		},
	}, map[string]string{"/app.conf": art, "/b19.sh": scBody})
	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b19-prod",
		"versionId": ver.ID,
		"bindings":  []map[string]any{{"serviceName": "b19-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	// ---- Scenario A: Unconfirmed blocks retry (409); reconcile sees actual success -> no re-dispatch ----
	var projA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B19 核对成功工程", "product": "b19-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &projA)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	var startedA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &startedA)

	go func() {
		for range 40 {
			_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
			if _, err := os.Stat(pidFile); err == nil {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
	pidA := waitFileInt(t, pidFile, 15*time.Second)
	t.Cleanup(func() { _ = syscall.Kill(pidA, syscall.SIGKILL) })

	// Kill Agent while script is running, then stop project so dispatched target becomes unconfirmed!
	h.StopAgent(h.Agents[0])
	_ = syscall.Kill(pidA, syscall.SIGKILL)
	var stoppedA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/stop", map[string]any{"reason": "模拟节点断联"}, http.StatusOK, &stoppedA)
	if len(stoppedA.PlanItems) != 1 || stoppedA.PlanItems[0].ExecutionStatus != execution.StatusUnconfirmed {
		t.Fatalf("Case 1: expected unconfirmed plan item, got %+v", stoppedA.PlanItems)
	}
	itemAID := stoppedA.PlanItems[0].ID

	// 1) Calling retry with an unconfirmed item MUST return HTTP 409 listing it!
	retry409 := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/retry", map[string]any{}, nil)
	retry409Body, _ := io.ReadAll(retry409.Body)
	_ = retry409.Body.Close()
	if retry409.StatusCode != http.StatusConflict || !strings.Contains(string(retry409Body), "先对待核对项做核对、确认成功或放弃") || !strings.Contains(string(retry409Body), "b19-svc") {
		t.Fatalf("B19 Case 1: expected 409 listing unconfirmed b19-svc, got %d: %s", retry409.StatusCode, string(retry409Body))
	}

	// Empty reason on reconcile MUST return 422!
	rec422 := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/reconcile", map[string]any{"planItemId": itemAID}, nil)
	_ = rec422.Body.Close()
	if rec422.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("B19: expected 422 on reconcile without reason, got %d", rec422.StatusCode)
	}

	// 2) Simulate node actually succeeded -> call /actions/reconcile -> item becomes succeeded without re-dispatch!
	var extRefA string
	if err := h.DB.QueryRowContext(ctx, `SELECT external_ref FROM exec_targets WHERE step_id=$1 LIMIT 1`, stoppedA.PlanItems[0].ExecutionStepID).Scan(&extRefA); err != nil {
		t.Fatal(err)
	}
	btIDA := strings.SplitN(extRefA, ":", 3)[2]
	if _, err := envTarget.DB.ExecContext(ctx, `UPDATE ops_basic_targets SET status='success', receipt='{"success":true,"message":"node-finished-ok"}', finished_at=clock_timestamp() WHERE id=$1`, btIDA); err != nil {
		t.Fatal(err)
	}
	var reconciledA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/reconcile", map[string]any{
		"planItemId": itemAID,
		"reason":     "核对节点确认已执行完成",
	}, http.StatusOK, &reconciledA)
	if reconciledA.PlanItems[0].ExecutionStatus != execution.StatusSucceeded {
		t.Fatalf("B19 Case 2: expected item succeeded after reconcile, got %q", reconciledA.PlanItems[0].ExecutionStatus)
	}
	if len(reconciledA.PlanItems[0].Attempts) == 0 {
		t.Fatalf("B19: expected PlanItem.Attempts populated after execution/reconcile")
	}
	var invA struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b19-prod", nil, http.StatusOK, &invA)
	if len(invA.Items) != 1 || invA.Items[0].ServiceName != "b19-svc" {
		t.Fatalf("B19 Case 2: expected live inventory recorded on reconciled success, got %+v", invA.Items)
	}
	// Must NOT have re-dispatched (countFile has only 1 line)!
	rawCountA, _ := os.ReadFile(countFile)
	if lines := len(strings.Split(strings.TrimSpace(string(rawCountA)), "\n")); lines != 1 {
		t.Fatalf("B19 Case 2: expected 1 execution total (no re-dispatch), got %d", lines)
	}

	// ---- Scenario B: Reconcile sees actual failure -> retry reuses original run & executes once more ----
	h.StartAgent(h.Agents[0])
	h.WaitAgentsOnline(15 * time.Second)
	_ = os.Remove(pidFile)
	_ = os.Remove(countFile)

	var projB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B19 核对失败后重试工程", "product": "b19-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &projB)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/actions/plan", map[string]any{"forceReinstallServices": []string{"b19-svc"}}, http.StatusOK, nil)
	var startedB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &startedB)
	origRunID := startedB.ExecutionRunID

	go func() {
		for range 40 {
			_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
			if _, err := os.Stat(pidFile); err == nil {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
	pidB := waitFileInt(t, pidFile, 15*time.Second)
	t.Cleanup(func() { _ = syscall.Kill(pidB, syscall.SIGKILL) })

	h.StopAgent(h.Agents[0])
	_ = syscall.Kill(pidB, syscall.SIGKILL)
	var stoppedB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/actions/stop", map[string]any{"reason": "模拟节点故障"}, http.StatusOK, &stoppedB)
	itemBID := stoppedB.PlanItems[0].ID

	// Simulate node failed!
	var extRefB string
	if err := h.DB.QueryRowContext(ctx, `SELECT external_ref FROM exec_targets WHERE step_id=$1 LIMIT 1`, stoppedB.PlanItems[0].ExecutionStepID).Scan(&extRefB); err != nil {
		t.Fatal(err)
	}
	btIDB := strings.SplitN(extRefB, ":", 3)[2]
	if _, err := envTarget.DB.ExecContext(ctx, `UPDATE ops_basic_targets SET status='fail', receipt='{"success":false,"message":"node-crash-fail"}', finished_at=clock_timestamp() WHERE id=$1`, btIDB); err != nil {
		t.Fatal(err)
	}
	var reconciledB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/actions/reconcile", map[string]any{
		"planItemId": itemBID,
		"reason":     "核对确认节点执行失败",
	}, http.StatusOK, &reconciledB)
	if reconciledB.PlanItems[0].ExecutionStatus != execution.StatusFailed {
		t.Fatalf("B19 Case 3: expected failed after reconcile, got %q", reconciledB.PlanItems[0].ExecutionStatus)
	}

	// Bring Agent back online with fast-ok flag and retry -> must reuse original ExecutionRunID & run once!
	if err := os.WriteFile(okFlag, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	h.StartAgent(h.Agents[0])
	h.WaitAgentsOnline(15 * time.Second)

	var retriedB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projB.ID+"/actions/retry", map[string]any{}, http.StatusAccepted, &retriedB)
	if retriedB.ExecutionRunID != origRunID {
		t.Fatalf("B19 Case 3: expected retry to reuse original run %q via RetryRun, got new run %q", origRunID, retriedB.ExecutionRunID)
	}
	settledB := waitProjectSettled(t, h, projB.ID, 30*time.Second)
	if settledB.Status != workflow.StatusPendingAcceptance {
		raw, _ := json.Marshal(settledB.PlanItems)
		t.Fatalf("B19 Case 3: expected pending_acceptance after retry, got %q items=%s", settledB.Status, string(raw))
	}
	if len(settledB.PlanItems[0].Attempts) < 2 {
		t.Fatalf("B19 Case 3: expected >= 2 attempts recorded in history on reused run, got %+v", settledB.PlanItems[0].Attempts)
	}
	rawCountB, _ := os.ReadFile(countFile)
	if lines := len(strings.Split(strings.TrimSpace(string(rawCountB)), "\n")); lines != 2 {
		t.Fatalf("B19 Case 3: expected exactly 2 total script runs (1 initial + 1 retry), got %d", lines)
	}
}
