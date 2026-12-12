package workflow_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
