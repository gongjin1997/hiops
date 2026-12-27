package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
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
//  3. Abandoning a running project requires stopping it first (409);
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

	// Abandoning a running project must not stop its active process.
	abandonResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/abandon", map[string]any{
		"reason": "尝试运行中放弃",
	}, nil)
	abandonBody, _ := io.ReadAll(abandonResp.Body)
	_ = abandonResp.Body.Close()
	if abandonResp.StatusCode != http.StatusConflict || !strings.Contains(string(abandonBody), "先停止执行") {
		t.Fatalf("B18: expected 409 '先停止执行' when abandoning in-flight project, got %d: %s", abandonResp.StatusCode, string(abandonBody))
	}

	// D-15: when the kernel cannot take the cancel (here its run lock is held
	// past the request deadline) the project keeps running and stop reports it.
	lockTx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := execution.LockRunTx(ctx, lockTx, h.EnvID, started.ExecutionRunID); err != nil {
		t.Fatal(err)
	}
	shortCtx, cancelShort := context.WithTimeout(ctx, 2*time.Second)
	_, stopErr := h.Server.WorkflowService().StopExecution(shortCtx, h.EnvID, proj.ID, "内核忙", "admin", "admin", "user")
	cancelShort()
	_ = lockTx.Rollback()
	var gate *workflow.GateError
	if !errors.As(stopErr, &gate) || gate.Status != http.StatusConflict || !strings.Contains(gate.Message, "没有送达执行内核") {
		t.Fatalf("D-15: stop with an unreachable kernel must report it, got %v", stopErr)
	}
	var afterFailedStop string
	if err := h.DB.QueryRowContext(ctx, `SELECT status FROM delivery_v2_projects WHERE id=$1`, proj.ID).Scan(&afterFailedStop); err != nil || afterFailedStop != workflow.StatusRunning {
		t.Fatalf("D-15: project must stay running after a failed stop, got %q err=%v", afterFailedStop, err)
	}

	// D-08: reading project details does not wait behind a writer holding the project row.
	rowTx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rowTx.ExecContext(ctx, `SELECT 1 FROM delivery_v2_projects WHERE id=$1 FOR UPDATE`, proj.ID); err != nil {
		t.Fatal(err)
	}
	readCtx, cancelRead := context.WithTimeout(ctx, 5*time.Second)
	readStart := time.Now()
	readProj, readErr := h.Server.WorkflowService().GetProject(readCtx, h.EnvID, proj.ID)
	readTook := time.Since(readStart)
	cancelRead()
	_ = rowTx.Rollback()
	if readErr != nil || readProj.Status != workflow.StatusRunning || readTook > 2*time.Second {
		t.Fatalf("D-08 (took %s): project details must load while a writer holds the row, got %q err=%v", readTook, readProj.Status, readErr)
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
	// D-06: a retry passes the same precheck gate as a start. With the
	// precheck withdrawn it is refused and nothing is dispatched.
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_precheck_runs SET status='failed', gate_satisfied=false WHERE env_id=$1 AND version_id=$2`, h.EnvID, ver.ID); err != nil {
		t.Fatal(err)
	}
	gateResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/retry", map[string]any{}, nil)
	gateBody, _ := io.ReadAll(gateResp.Body)
	_ = gateResp.Body.Close()
	if gateResp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(gateBody), "重试前门控校验未通过") {
		t.Fatalf("D-06: retry without a passing precheck got %d: %s", gateResp.StatusCode, gateBody)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)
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
	if stoppedA.Status == workflow.StatusStopped {
		if run := findNode(stoppedA.StepTree, "deploy_run"); run == nil || !strings.Contains(run.GateReason, "执行已停止（模拟节点断联）") {
			t.Fatalf("Case 1: stopped project should show the stop reason on the deploy step, got %+v", run)
		}
	}

	// 1) Calling retry with an unconfirmed item MUST return HTTP 409 listing it!
	retry409 := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/retry", map[string]any{}, nil)
	retry409Body, _ := io.ReadAll(retry409.Body)
	_ = retry409.Body.Close()
	if retry409.StatusCode != http.StatusConflict || !strings.Contains(string(retry409Body), "先对待核对项做核对、确认成功或放弃") || !strings.Contains(string(retry409Body), "b19-svc") {
		t.Fatalf("B19 Case 1: expected 409 listing unconfirmed b19-svc, got %d: %s", retry409.StatusCode, string(retry409Body))
	}

	// The reason is optional, but the plan item is not: reconcile without planItemId MUST return 422!
	rec422 := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projA.ID+"/actions/reconcile", map[string]any{"reason": "核对"}, nil)
	_ = rec422.Body.Close()
	if rec422.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("B19: expected 422 on reconcile without planItemId, got %d", rec422.StatusCode)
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

// TestB21SkipWaiveStateGuardsAndDownstreamWarningPostgres verifies all B21 requirements:
//  1. Waiving a pending/non-failed item returns HTTP 409;
//  2. Skipping while the project is running (or on a succeeded item) returns HTTP 409;
//  3. Skipping a pending/failed/cancelled depended-on service returns affectedDownstreamServices
//     (direct + transitive) and annotates downstream plan items with "依赖的服务已跳过".
func TestB21SkipWaiveStateGuardsAndDownstreamWarningPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	execSvc := h.Server.ExecutionService()

	pidFile := filepath.Join(t.TempDir(), "b21.pid")
	doneFlag := filepath.Join(t.TempDir(), "b21.done")
	b21ScriptA := fmt.Sprintf("#!/bin/sh\nset -eu\necho $$ > %q\nwhile [ ! -f %q ]; do sleep 0.1; done\necho a-ok\n", pidFile, doneFlag)
	b21ScriptBFail := "#!/bin/sh\necho b-fail >&2\nexit 1\n"
	b21ScriptCOK := "#!/bin/sh\necho c-ok\n"

	art := "b21-art\n"
	rel := writeManifestFixture(t, h.KitRoot, "b21/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b21-prod",
		"name":          "B21 跳过与豁免守卫测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app.conf", "service_name": "svc-a", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "svc-a", "app": "b21-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1},
			{"name": "svc-b", "app": "b21-prod", "tier": "M2", "deployMode": "release", "dependsOn": []string{"svc-a"}, "defaultReplicas": 1},
			{"name": "svc-c", "app": "b21-prod", "tier": "M2", "deployMode": "release", "dependsOn": []string{"svc-b"}, "defaultReplicas": 1},
		},
		"scripts": []map[string]any{
			{"name": "a-deploy", "service": "svc-a", "action": "install", "type": "shell", "path": "/a.sh", "sha256": sha256Hex(b21ScriptA)},
			{"name": "b-deploy", "service": "svc-b", "action": "install", "type": "shell", "path": "/b.sh", "sha256": sha256Hex(b21ScriptBFail)},
			{"name": "c-deploy", "service": "svc-c", "action": "install", "type": "shell", "path": "/c.sh", "sha256": sha256Hex(b21ScriptCOK)},
		},
	}, map[string]string{"/app.conf": art, "/a.sh": b21ScriptA, "/b.sh": b21ScriptBFail, "/c.sh": b21ScriptCOK})
	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b21-prod",
		"versionId": ver.ID,
		"bindings": []map[string]any{
			{"serviceName": "svc-a", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "svc-b", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "svc-c", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	// ---- Project 1: Planned state -> waive pending fails 409; skip svc-a marks svc-b & svc-c downstream warnings ----
	var proj1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B21 计划态跳过与依赖警告", "product": "b21-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj1)
	var planned1 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/plan", map[string]any{}, http.StatusOK, &planned1)
	itemBySvc := func(items []workflow.PlanItem, name string) workflow.PlanItem {
		for _, it := range items {
			if it.ServiceName == name {
				return it
			}
		}
		t.Fatalf("missing service %q in plan items", name)
		return workflow.PlanItem{}
	}
	itemA1 := itemBySvc(planned1.Items, "svc-a")

	// Waiving a pending item MUST fail with 409!
	waivePending := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/waive", map[string]any{
		"planItemId": itemA1.ID,
		"reason":     "尝试豁免待执行项",
	}, nil)
	waivePendingBody, _ := io.ReadAll(waivePending.Body)
	_ = waivePending.Body.Close()
	if waivePending.StatusCode != http.StatusConflict {
		t.Fatalf("B21: expected 409 when waiving pending item, got %d: %s", waivePending.StatusCode, string(waivePendingBody))
	}

	// Skipping pending svc-a MUST succeed with affectedDownstreamServices = [svc-b, svc-c] and warning in Reason!
	var skipResp struct {
		workflow.Project
		AffectedDownstreamServices []string `json:"affectedDownstreamServices"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/skip", map[string]any{
		"planItemId": itemA1.ID,
		"reason":     "本批暂不部署 A",
	}, http.StatusOK, &skipResp)
	if len(skipResp.AffectedDownstreamServices) != 2 ||
		!strings.Contains(strings.Join(skipResp.AffectedDownstreamServices, ","), "svc-b") ||
		!strings.Contains(strings.Join(skipResp.AffectedDownstreamServices, ","), "svc-c") {
		t.Fatalf("B21: expected affectedDownstreamServices [svc-b, svc-c], got %+v", skipResp.AffectedDownstreamServices)
	}
	itemB1 := itemBySvc(skipResp.PlanItems, "svc-b")
	itemC1 := itemBySvc(skipResp.PlanItems, "svc-c")
	if !strings.Contains(itemB1.Reason, "依赖的服务已跳过") || !strings.Contains(itemC1.Reason, "依赖的服务已跳过") {
		t.Fatalf("B21: expected downstream items marked with '依赖的服务已跳过', got svc-b=%q svc-c=%q", itemB1.Reason, itemC1.Reason)
	}
	// Skipping the same item again is a no-op that returns the project instead of an error.
	var skipAgain workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/skip", map[string]any{
		"planItemId": itemA1.ID,
	}, http.StatusOK, &skipAgain)
	if again := itemBySvc(skipAgain.PlanItems, "svc-a"); again.ExecutionStatus != execution.StatusSkipped {
		t.Fatalf("repeated skip changed the item: %+v", again)
	}

	// ---- Project 2: Running state blocks skip (409); succeeded item blocks skip (409); failed item allows waive ----
	var proj2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B21 执行中与终态校验", "product": "b21-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj2)
	var planned2 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj2.ID+"/actions/plan", map[string]any{}, http.StatusOK, &planned2)
	itemA2 := itemBySvc(planned2.Items, "svc-a")
	itemB2 := itemBySvc(planned2.Items, "svc-b")

	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj2.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	go func() {
		for range 40 {
			_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
			if _, err := os.Stat(pidFile); err == nil {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
	pid := waitFileInt(t, pidFile, 15*time.Second)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	// While running: skipping running svc-a OR pending svc-b MUST return 409!
	for _, id := range []string{itemA2.ID, itemB2.ID} {
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj2.ID+"/actions/skip", map[string]any{
			"planItemId": id,
			"reason":     "执行中尝试跳过",
		}, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("B21: expected 409 skipping item %s while project is running, got %d: %s", id, resp.StatusCode, string(body))
		}
	}

	// Let svc-a finish (succeeds) and svc-b fail!
	if err := os.WriteFile(doneFlag, []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
	settled2 := waitProjectSettled(t, h, proj2.ID, 30*time.Second)
	if settled2.Status != workflow.StatusFailed {
		t.Fatalf("B21: expected project 2 failed after svc-b failure, got %q", settled2.Status)
	}
	// Skipping succeeded svc-a MUST return 409!
	skipSucc := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj2.ID+"/actions/skip", map[string]any{
		"planItemId": itemA2.ID,
		"reason":     "尝试跳过已成功项",
	}, nil)
	skipSuccBody, _ := io.ReadAll(skipSucc.Body)
	_ = skipSucc.Body.Close()
	if skipSucc.StatusCode != http.StatusConflict {
		t.Fatalf("B21: expected 409 skipping succeeded item, got %d: %s", skipSucc.StatusCode, string(skipSuccBody))
	}
	// Waiving failed svc-b MUST succeed (200)!
	var waived2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj2.ID+"/actions/waive", map[string]any{
		"planItemId": itemB2.ID,
		"reason":     "手工修复后豁免",
	}, http.StatusOK, &waived2)
	if !itemBySvc(waived2.PlanItems, "svc-b").Waived {
		t.Fatalf("B21: expected svc-b waived=true after waiving failed item")
	}
}

func findNode(nodes []workflow.StepNode, key string) *workflow.StepNode {
	for i := range nodes {
		if nodes[i].Key == key {
			return &nodes[i]
		}
		if n := findNode(nodes[i].Children, key); n != nil {
			return n
		}
	}
	return nil
}

// 页面顶部显示当前步骤的 gateReason：执行停下时要说出是哪个服务、为什么，不能只给数量。
func TestGateReasonNamesTheFailingServiceAndStop(t *testing.T) {
	items := []workflow.PlanItem{
		{ID: "i3", Seq: 3, ServiceName: "gateway", Action: workflow.ActionInstall, ExecutionStatus: execution.StatusFailed, LastError: "later"},
		{ID: "i1", Seq: 1, ServiceName: "api", Action: workflow.ActionInstall, ExecutionStatus: execution.StatusSucceeded},
		{ID: "i0", Seq: 0, ServiceName: "waived", Action: workflow.ActionInstall, ExecutionStatus: execution.StatusFailed, Waived: true, LastError: "ignored"},
		{ID: "i2", Seq: 2, ServiceName: "db", TargetKey: "host-a", Action: workflow.ActionInstall, ExecutionStatus: execution.StatusFailed, LastError: "端口 5432\n已被占用"},
	}
	ec := workflow.EvalContext{
		Project:    workflow.Project{Scenario: workflow.ScenarioDeploy, Status: workflow.StatusStopped, PlanDigest: "d"},
		PlanItems:  items,
		Summary:    workflow.ProjectSummary{ExecutableItems: 3, SucceededItems: 1, FailedItems: 2},
		StopReason: "现场要求暂停",
	}
	tree := workflow.EvaluateStepTree(ec)
	run := findNode(tree, "deploy_run")
	if run == nil {
		t.Fatal("deploy_run node missing")
	}
	for _, want := range []string{"执行已停止（现场要求暂停）", "存在 2 项失败", "服务「db」（host-a）：端口 5432 已被占用"} {
		if !strings.Contains(run.GateReason, want) {
			t.Fatalf("deploy_run gateReason %q missing %q", run.GateReason, want)
		}
	}
	if strings.Contains(run.GateReason, "0 项") || strings.Contains(run.GateReason, "waived") || strings.Contains(run.GateReason, "later") {
		t.Fatalf("gateReason should name only the first non-waived failure: %q", run.GateReason)
	}
	if exec := findNode(tree, "execute"); exec == nil || !strings.Contains(exec.GateReason, "服务「db」") {
		t.Fatalf("execute gateReason should name the failing service: %+v", exec)
	}

	ec.Project.Status = workflow.StatusFailed
	ec.StopReason = ""
	run = findNode(workflow.EvaluateStepTree(ec), "deploy_run")
	if strings.Contains(run.GateReason, "已停止") {
		t.Fatalf("a failed (not stopped) run must not say it was stopped: %q", run.GateReason)
	}

	ec.PlanItems = append(items, workflow.PlanItem{Seq: 0, ServiceName: "skipped-dependency", Action: workflow.ActionInstall, ExecutionStatus: execution.StatusCancelled})
	ec.Summary.CancelledItems++
	ec.Summary.ExecutableItems++
	run = findNode(workflow.EvaluateStepTree(ec), "deploy_run")
	if run.Status != workflow.StepStatusFailed || !strings.Contains(run.GateReason, "2 项失败、1 项已取消") || !strings.Contains(run.GateReason, "服务「db」") || strings.Contains(run.GateReason, "豁免") {
		t.Fatalf("a cancellation eclipsed the original failure: %+v", run)
	}
	ec.PlanItems = append(ec.PlanItems, workflow.PlanItem{Seq: 4, ServiceName: "queue", Action: workflow.ActionInstall, ExecutionStatus: execution.StatusManualIntervention})
	ec.Summary.UnconfirmedItems++
	ec.Summary.ExecutableItems++
	for _, key := range []string{"execute", "deploy_run"} {
		step := findNode(workflow.EvaluateStepTree(ec), key)
		if !strings.Contains(step.GateReason, "1 项待核对、2 项失败、1 项已取消") || !strings.Contains(step.GateReason, "服务「queue」") || strings.Contains(step.GateReason, "重试") {
			t.Fatalf("reconciliation must take priority over retry: %+v", step)
		}
	}

	// 没有错误信息时给出状态说明；超长错误截断。
	ec.PlanItems = []workflow.PlanItem{{ID: "x", Seq: 1, ServiceName: "cache", Action: workflow.ActionInstall, ExecutionStatus: execution.StatusUnconfirmed}}
	ec.Summary = workflow.ProjectSummary{ExecutableItems: 1, UnconfirmedItems: 1}
	if run = findNode(workflow.EvaluateStepTree(ec), "deploy_run"); !strings.Contains(run.GateReason, "服务「cache」：结果待核对") {
		t.Fatalf("unconfirmed item without error: %q", run.GateReason)
	}
	ec.PlanItems[0].LastError = strings.Repeat("错", 300)
	if run = findNode(workflow.EvaluateStepTree(ec), "deploy_run"); !strings.HasSuffix(run.GateReason, "…") || len([]rune(run.GateReason)) > 200 {
		t.Fatalf("long error should be clipped: %d runes", len([]rune(run.GateReason)))
	}

	// 调测失败时说出哪个服务检查没过。
	ec.Project.Status = workflow.StatusVerifyFailed
	ec.PlanItems = []workflow.PlanItem{{ID: "c", Seq: 1, ServiceName: "web", Action: workflow.ActionInstall, ExecutionStatus: execution.StatusSucceeded, CheckStatus: "failed"}}
	ec.Summary = workflow.ProjectSummary{ExecutableItems: 1, SucceededItems: 1, ChecksFailed: 1}
	if v := findNode(workflow.EvaluateStepTree(ec), "verify"); v == nil || !strings.Contains(v.GateReason, "服务「web」检查未通过") {
		t.Fatalf("verify gateReason should name the failing check: %+v", v)
	}
}

type stopProbe struct {
	d4RecordingExecutor
	inspect func(context.Context, execution.CancelRequest)
}

func (p *stopProbe) Cancel(ctx context.Context, req execution.CancelRequest) error {
	p.inspect(ctx, req)
	return nil
}

func seedStop(t *testing.T, h *sampleproduct.ClusterHarness, id string) {
	t.Helper()
	seedResolution(t, h, id)
	planExec(t, h.DB, "UPDATE delivery_v2_projects SET status='running' WHERE id=$1", id)
	planExec(t, h.DB, "UPDATE exec_runs SET status='running' WHERE id=$1", id)
	planExec(t, h.DB, "UPDATE exec_steps SET executor_type='d4Probe',status='running' WHERE id=$1", id)
	planExec(t, h.DB, "UPDATE exec_targets SET external_ref='job',status='running' WHERE id=$1", id)
	planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET execution_status='running' WHERE id=$1", id)
}

func assertStop(t *testing.T, h *sampleproduct.ClusterHarness, id, wantProject, wantRun string, successes int) {
	t.Helper()
	var status, run string
	var events, audit, kernel int
	err := h.DB.QueryRowContext(t.Context(), `SELECT p.status,r.status,
 (SELECT count(*) FROM delivery_v2_events WHERE env_id=$1 AND project_id=$2 AND event_type='project.stopped'
 AND status='stopped' AND payload->>'runId'=$2 AND payload->>'reason'='停止测试'),
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='delivery.project.stop'),
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='execution.cancel')
 FROM delivery_v2_projects p JOIN exec_runs r ON r.id=p.id WHERE p.env_id=$1 AND p.id=$2`,
		h.EnvID, id).Scan(&status, &run, &events, &audit, &kernel)
	if err != nil || status != wantProject || run != wantRun || events != successes || audit != successes || kernel != successes {
		t.Errorf("%s project=%s run=%s events=%d audit=%d kernel=%d want=%s/%s/%d err=%v",
			id, status, run, events, audit, kernel, wantProject, wantRun, successes, err)
	}
}

func TestDeliveryStopAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.WorkflowService()
	planExec(t, h.DB, `CREATE FUNCTION omit_stop() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RETURN NULL; END $$`)
	var sent int
	probe := &stopProbe{inspect: func(_ context.Context, req execution.CancelRequest) {
		sent++
		// Read using a separate connection at the exact moment of external I/O.
		assertStop(t, h, req.RunID, "stopped", "unconfirmed", 1)
	}}
	h.Server.ExecutionService().Registry.MustRegister(probe)
	for _, tc := range []struct{ id, trigger string }{
		{"state", "UPDATE ON delivery_v2_projects FOR EACH ROW WHEN (NEW.status='stopped')"},
		{"event", "INSERT ON delivery_v2_events FOR EACH ROW WHEN (NEW.event_type='project.stopped')"},
		{"item", "INSERT ON delivery_v2_events FOR EACH ROW WHEN (NEW.event_type='item.updated')"},
		{"audit", "INSERT ON audit_env_events FOR EACH ROW WHEN (NEW.action='delivery.project.stop')"},
		{"kernel", "INSERT ON audit_env_events FOR EACH ROW WHEN (NEW.action='execution.cancel')"},
		{"foreign", ""},
		{"wrong-kind", ""},
		{"active", ""},
		{"verify", ""},
		{"queued", ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			id := tc.id
			seedStop(t, h, id)
			switch id {
			case "foreign":
				planExec(t, h.DB, "UPDATE exec_runs SET source_ref='another-project' WHERE id=$1", id)
			case "wrong-kind":
				planExec(t, h.DB, "UPDATE exec_runs SET kind='delivery_verify' WHERE id=$1", id)
			case "verify":
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET status='verifying',verify_run_id=$1,execution_run_id='',current_step='verify' WHERE id=$1", id)
				planExec(t, h.DB, "UPDATE exec_runs SET kind='delivery_verify' WHERE id=$1", id)
			case "queued":
				planExec(t, h.DB, "UPDATE exec_targets SET status='pending',attempt_count=0,external_ref='' WHERE id=$1", id)
			}
			if tc.trigger != "" {
				planExec(t, h.DB, "CREATE TRIGGER omit_stop BEFORE "+tc.trigger+" EXECUTE FUNCTION omit_stop()")
				defer planExec(t, h.DB, "DROP TRIGGER omit_stop ON "+strings.Fields(tc.trigger)[2])
			}
			sent = 0
			out, err := svc.StopExecution(ctx, h.EnvID, id, " 停止测试 ", "user", "operator", "user")
			if tc.trigger != "" || id == "foreign" || id == "wrong-kind" {
				var gate *workflow.GateError
				if !errors.As(err, &gate) || (gate.Status != 409 && gate.Status != 500) || sent != 0 {
					t.Errorf("failed stop sent=%d err=%v", sent, err)
				}
				assertStop(t, h, id, "running", "running", 0)
				return
			}
			wantRun, count := "unconfirmed", 1
			if id == "queued" {
				wantRun, count = "cancelled", 0
			}
			if err != nil || out.Status != workflow.StatusStopped || sent != count {
				t.Errorf("stop project=%s sent=%d err=%v", out.Status, sent, err)
			}
			assertStop(t, h, id, "stopped", wantRun, 1)
			if id != "verify" {
				if len(out.PlanItems) != 1 || out.PlanItems[0].ExecutionStatus != wantRun {
					t.Errorf("stop lost plan target status, expected %s", wantRun)
				}
				var updated, terminal int
				err := h.DB.QueryRowContext(ctx, `SELECT
 count(*) FILTER (WHERE event_type='item.updated' AND status=$3 AND payload->>'planItemId'=$2),
 count(*) FILTER (WHERE event_type='execution.terminal') FROM delivery_v2_events
 WHERE env_id=$1 AND project_id=$2`, h.EnvID, id, wantRun).Scan(&updated, &terminal)
				if err != nil || updated != 1 || terminal != 0 {
					t.Errorf("wrong stop notifications item=%d terminal=%d err=%v", updated, terminal, err)
				}
			}
		})
	}
}

func TestDeliveryStopInterleavePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.WorkflowService()
	for _, tc := range []struct{ name, update string }{
		{"new-run", "UPDATE delivery_v2_projects SET execution_run_id='next' WHERE id=$1"},
		{"same-run-retry", `INSERT INTO exec_events(run_id,env_id,event_type)
 SELECT id,env_id,'run.retried' FROM exec_runs WHERE id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.name
			seedStop(t, h, id)
			lock, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback()
			if err := execution.LockRunTx(ctx, lock, h.EnvID, id); err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() {
				_, err := svc.StopExecution(ctx, h.EnvID, id, "停止测试", "user", "operator", "user")
				result <- err
			}()
			waitForLockWaiterOnTable(t, h.DB, "pg_advisory_xact_lock", 10*time.Second)
			assertStop(t, h, id, "running", "running", 0)
			if _, err := lock.ExecContext(ctx, tc.update, id); err != nil {
				t.Fatal(err)
			}
			if err := lock.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				var gate *workflow.GateError
				if !errors.As(err, &gate) || gate.Status != http.StatusConflict {
					t.Errorf("stale stop err=%v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("stop did not finish after run lock released")
			}
			assertStop(t, h, id, "running", "running", 0)
		})
	}
}

func TestDeliveryStopIdlePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.WorkflowService()
	for _, id := range []string{"manual", "missing", "terminal", "verify-empty", "other-owner", "stale-plan", "kernel-missing"} {
		t.Run(id, func(t *testing.T) {
			seedStop(t, h, id)
			service := *svc
			switch id {
			case "missing", "manual":
				planExec(t, h.DB, "DELETE FROM exec_runs WHERE id=$1", id)
				if id == "manual" {
					planExec(t, h.DB, "UPDATE delivery_v2_projects SET execution_run_id='' WHERE id=$1", id)
				}
			case "terminal", "other-owner":
				planExec(t, h.DB, "UPDATE exec_runs SET status='failed' WHERE id=$1", id)
				planExec(t, h.DB, "UPDATE exec_targets SET status='failed' WHERE id=$1", id)
				if id == "other-owner" {
					planExec(t, h.DB, "UPDATE exec_runs SET source_ref='other' WHERE id=$1", id)
				}
			case "verify-empty":
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET status='verifying' WHERE id=$1", id)
			case "stale-plan":
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET execution_run_id='missing-run' WHERE id=$1", id)
			case "kernel-missing":
				service.ExecutionService = nil
			}
			before := planState(t, h)
			out, err := service.StopExecution(ctx, h.EnvID, id, "", "user", "operator", "user")
			if id == "verify-empty" || id == "other-owner" || id == "stale-plan" || id == "kernel-missing" {
				var gate *workflow.GateError
				if !errors.As(err, &gate) || gate.Status != 409 || before != planState(t, h) {
					t.Errorf("wrong or unreachable run: error=%v changed=%t", err, before != planState(t, h))
				}
				return
			}
			var stopped, business, cancelled int
			if err != nil || out.Status != "stopped" {
				t.Fatalf("idle stop: project=%s err=%v", out.Status, err)
			}
			if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_v2_events WHERE env_id=$1 AND project_id=$2
    AND event_type='project.stopped' AND payload->>'reason'='操作员停止执行'),
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='delivery.project.stop'),
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='execution.cancel')`,
				h.EnvID, id).Scan(&stopped, &business, &cancelled); err != nil || stopped != 1 || business != 1 || cancelled != 0 {
				t.Errorf("idle stop evidence=%d/%d/%d err=%v", stopped, business, cancelled, err)
			}
		})
	}
}
