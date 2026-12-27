package workflow_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// TestB08AtomicInventoryCallbackRollbackAndConsistentReadPostgres verifies B08:
// - Injecting an error into SiteService.RecordExecutionSuccessTx rolls back the kernel target commit;
// - A concurrent reader goroutine NEVER observes plan_item='succeeded' without a matching live inventory row;
// - The subsequent advance succeeds and commits both plan_item and live inventory atomically.
func TestB08AtomicInventoryCallbackRollbackAndConsistentReadPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	artBody := "b08-atomic-payload\n"
	scBody := "#!/bin/sh\nset -eu\necho b08-ok\n"
	rel := writeManifestFixture(t, h.KitRoot, "b08/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b08-prod",
		"name":          "原子台账测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "svc.conf", "service_name": "svc-atom", "version": "1.0.0",
			"path": "/svc.conf", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "svc-atom", "app": "b08-prod", "tier": "M3", "deployMode": "release",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "svc-atom-install", "service": "svc-atom", "action": "install", "type": "shell",
			"path": "/install.sh", "sha256": sha256Hex(scBody),
		}},
	}, map[string]string{"/svc.conf": artBody, "/install.sh": scBody})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b08-prod", "versionId": ver.ID,
		"bindings": []map[string]any{{"serviceName": "svc-atom", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b08-atomic-proj", "product": "b08-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)

	// Inject a one-shot error inside RecordExecutionSuccessTx!
	var failOnce atomic.Int32
	h.Server.SiteService().OnBeforeRecordInventoryTx = func(_ context.Context, _ *sql.Tx, entry site.LiveInventoryEntry) error {
		if entry.ServiceName == "svc-atom" && failOnce.Add(1) == 1 {
			return errors.New("模拟现网台账写入故障（应触发内核事务回滚）")
		}
		return nil
	}
	defer func() { h.Server.SiteService().OnBeforeRecordInventoryTx = nil }()

	// Concurrent reader continuously asserts atomicity: NEVER plan_item=succeeded without live inventory row!
	stopReader := make(chan struct{})
	var inconsistent atomic.Int64
	var reads atomic.Int64
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stopReader:
				return
			default:
			}
			var gap int
			if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_plan_items pi
WHERE pi.project_id=$1 AND pi.execution_status='succeeded'
  AND NOT EXISTS (
    SELECT 1 FROM delivery_live_inventory inv
    WHERE inv.env_id=pi.env_id AND inv.service_name=pi.service_name AND inv.target_key=pi.target_key
  )`, proj.ID).Scan(&gap); err == nil {
				reads.Add(1)
				if gap > 0 {
					inconsistent.Add(int64(gap))
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	settled := waitProjectSettled(t, h, proj.ID, 45*time.Second)

	close(stopReader)
	<-readerDone

	if failOnce.Load() < 2 {
		t.Fatalf("expected inventory callback to fail once and succeed on retry, calls=%d", failOnce.Load())
	}
	if inconsistent.Load() != 0 {
		t.Fatalf("observed %d inconsistent snapshots (plan_item=succeeded without live inventory) across %d reads", inconsistent.Load(), reads.Load())
	}
	if settled.Status != workflow.StatusPendingAcceptance || len(settled.PlanItems) != 1 || settled.PlanItems[0].ExecutionStatus != "succeeded" {
		t.Fatalf("expected settled project pending_acceptance with succeeded item, got status=%s items=%+v", settled.Status, settled.PlanItems)
	}
	var invVer, invSnapDigest string
	if err := h.DB.QueryRowContext(ctx, `SELECT version, param_snapshot_digest FROM delivery_live_inventory WHERE env_id=$1 AND service_name='svc-atom' AND target_key=$2`,
		h.EnvID, nodeName).Scan(&invVer, &invSnapDigest); err != nil {
		t.Fatalf("expected live inventory row after atomic commit: %v", err)
	}
	if invVer != "1.0.0" || invSnapDigest == "" {
		t.Fatalf("unexpected live inventory entry: version=%q paramSnapshotDigest=%q", invVer, invSnapDigest)
	}
}

// TestB07AsyncStart202AndDeliverySyncSchedulerPostgres verifies B07:
//   - Starting a delivery project with a 30-second SQL step (`SELECT pg_sleep(30)`)
//     returns HTTP 202 in < 1 second with status=running (no synchronous AdvanceRun in HTTP request);
//   - GET /delivery/projects/{id} also returns in < 1 second without blocking on execution;
//   - Real background scheduler (`execution.advance` + `delivery.sync`) advances and settles
//     the project to pending_acceptance after ~30 seconds, emitting SSE progress events.
func TestB07AsyncStart202AndDeliverySyncSchedulerPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	h.StartScheduler()

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	sqlBody := "SELECT pg_sleep(30);\n"
	rel := writeManifestFixture(t, h.KitRoot, "b07/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b07-prod",
		"name":          "异步执行测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "sql1", "type": "sql", "name": "sleep.sql", "service_name": "db-sleep", "version": "1.0.0",
			"path": "/sleep.sql", "checksum_sha256": sha256Hex(sqlBody), "size": len(sqlBody),
		}},
		"services": []map[string]any{{
			"name": "db-sleep", "app": "b07-prod", "tier": "M1", "deployMode": "template",
			"artifactRefs": []string{"sql1"}, "sqlFile": "/sleep.sql", "sqlVersion": "1.0.0",
			"defaultReplicas": 1, "deployTimeoutSeconds": 120,
		}},
	}, map[string]string{"/sleep.sql": sqlBody})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b07-prod",
		"versionId": ver.ID,
		"bindings":  []map[string]any{},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b07-async-sql", "product": "b07-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)

	// StartExecution MUST return HTTP 202 in < 1 second (no synchronous AdvanceRun inside HTTP handler).
	startAt := time.Now()
	var started workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started)
	startElapsed := time.Since(startAt)
	t.Logf("B07 POST start %s", startElapsed)
	if startElapsed >= time.Second {
		t.Fatalf("B07: expected POST /actions/start to return 202 in < 1s, took %s", startElapsed)
	}
	if started.Status != workflow.StatusRunning {
		t.Fatalf("B07: expected immediate status=running after async start, got %s", started.Status)
	}

	if started.Summary == nil || started.Summary.ExecutableItems != 1 || len(started.PlanItems) != 1 ||
		started.CurrentStep != "deploy_run" || !started.PlanFrozen || len(started.StepTree) == 0 ||
		!slices.Contains(started.AllowedActions, "stop") || slices.Contains(started.AllowedActions, "start") {
		t.Fatal("B07: 202 response must include the admitted plan, summary and running actions")
	}
	if item := started.PlanItems[0]; item.ExecutionID != started.ExecutionRunID || item.ExecutionID == "" || item.ExecutionStepID == "" ||
		item.AttemptCount != 1 || item.ExecutionStatus != "pending" || len(item.Attempts) != 0 {
		t.Fatalf("B07: response must reflect the queued step before scheduler progress, status=%s count=%d", item.ExecutionStatus, item.AttemptCount)
	}

	// GET project while running MUST also return quickly (< 1s) without synchronously advancing.
	getAt := time.Now()
	var mid workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID, nil, http.StatusOK, &mid)
	getElapsed := time.Since(getAt)
	t.Logf("B07 GET running %s", getElapsed)
	if getElapsed >= time.Second {
		t.Fatalf("B07: expected GET project while running to return in < 1s, took %s", getElapsed)
	}

	if mid.ExecutionRunID != started.ExecutionRunID || mid.ParamSnapshotID != started.ParamSnapshotID || mid.PlanDigest != started.PlanDigest ||
		mid.SuggestedTimeoutSeconds != started.SuggestedTimeoutSeconds || mid.ScenarioLabel != started.ScenarioLabel || mid.StageCount != started.StageCount {
		t.Fatal("B07: GET and the admitted project must describe the same run, plan and scenario")
	}
	// Wait for the real background scheduler (execution.advance + delivery.sync) to finish pg_sleep(30).
	deadline := time.Now().Add(55 * time.Second)
	var settled workflow.Project
	for time.Now().Before(deadline) {
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID, nil, http.StatusOK, &settled)
		if settled.Status != workflow.StatusRunning {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if settled.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B07: expected project to settle to pending_acceptance via background scheduler, got %s (items=%+v)", settled.Status, settled.PlanItems)
	}
	if len(settled.PlanItems) != 1 || settled.PlanItems[0].ExecutionStatus != "succeeded" {
		t.Fatalf("B07: expected succeeded plan item, got %+v", settled.PlanItems)
	}
	// Verify SSE events (item.updated + execution.terminal) were recorded and streamed via ?lastEventId=0&once=1.
	var evCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND event_type IN ('item.updated','execution.terminal')`, proj.ID).Scan(&evCount); err != nil || evCount < 2 {
		t.Fatalf("B07: expected item.updated & execution.terminal SSE events in DB, got count=%d err=%v", evCount, err)
	}
	// Verify delivery.sync task kind is registered in scheduler runner.
	foundDeliverySync := false
	for _, k := range h.Server.SchedulerRunner().Kinds() {
		if k.Name == workflow.KindDeliverySync {
			foundDeliverySync = true
			break
		}
	}
	if !foundDeliverySync {
		t.Fatalf("B07: expected scheduler task kind %q to be registered", workflow.KindDeliverySync)
	}
}

// waitForLockWaiter waits deterministically via pg_stat_activity until a concurrent
// PostgreSQL session is blocked on a Lock wait touching delivery_v2_projects or
// delivery_v2_plan_items (no arbitrary sleep guessing).
func waitForLockWaiter(t *testing.T, db *sql.DB, timeout time.Duration) {
	t.Helper()
	waitForLockWaiterOnTable(t, db, "", timeout)
}

func waitForLockWaiterOnTable(t *testing.T, db *sql.DB, tableSubstr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var waiting int
		var err error
		if tableSubstr != "" {
			err = db.QueryRow(`SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database()
  AND pid <> pg_backend_pid()
  AND state = 'active'
  AND wait_event_type = 'Lock'
  AND query ILIKE $1`, "%"+tableSubstr+"%").Scan(&waiting)
		} else {
			err = db.QueryRow(`SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database()
  AND pid <> pg_backend_pid()
  AND state = 'active'
  AND wait_event_type = 'Lock'
  AND (query ILIKE '%delivery_v2_plan_items%' OR query ILIKE '%delivery_v2_projects%')`).Scan(&waiting)
		}
		if err == nil && waiting > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for concurrent transaction to block on PostgreSQL row lock (table=%q)", tableSubstr)
}

// TestP522RetryTerminalSyncRaceKeepsSucceededAndVerifyActionPostgres deterministically
// reproduces the d4d23bd5 retry.json race on real PostgreSQL 16 + real agent:
//  1. First execution: cfg-core succeeds, report-worker fails (attempt 1).
//  2. Operator fixes the injected fault and retries on the SAME kernel run (attempt 2).
//  3. During kernel terminal commit (OnTargetsTerminal -> ApplyTargetResultsTx), we hold
//     the uncommitted kernel transaction right before commit and launch a concurrent
//     GET /delivery/projects/{id} (which calls SyncExecution) until PG16 confirms it is
//     blocked on the lock, then release the kernel commit.
//  4. Before the fix, SyncExecution read stale (proj=running, target=running, item=pending)
//     outside the lock and overwrote delivery_v2_plan_items back to 'running' after the
//     kernel committed 'succeeded' + 'pending_acceptance', permanently dropping 'verify'.
//  5. After the fix, SyncExecution locks the project + plan items first and reads the fresh
//     kernel state inside the same transaction: report-worker stays 'succeeded' (count=2),
//     allowedActions contains 'verify', and POST /actions/verify succeeds.
func TestP522RetryTerminalSyncRaceKeepsSucceededAndVerifyActionPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	failMarker := filepath.Join(t.TempDir(), "report-worker.fail")
	if err := os.WriteFile(failMarker, []byte("inject-failure\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfgArt := "cfg-core-payload\n"
	rwArt := "report-worker-payload\n"
	cfgScript := "#!/bin/sh\nset -eu\necho cfg-core-ok\n"
	rwScript := fmt.Sprintf("#!/bin/sh\nset -eu\nif [ -f %q ]; then echo 'QA_INJECTED_FAILURE' >&2; exit 37; fi\necho report-worker-ok\n", failMarker)

	rel := writeManifestFixture(t, h.KitRoot, "p522-retry-race/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "p522-race",
		"name":          "P5-22 重试竞态验证产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{
				"id": "a-cfg", "type": "package", "name": "cfg.conf", "service_name": "cfg-core", "version": "1.0.0",
				"path": "/cfg.conf", "checksum_sha256": sha256Hex(cfgArt), "size": len(cfgArt),
			},
			{
				"id": "a-rw", "type": "package", "name": "rw.bin", "service_name": "report-worker", "version": "1.0.0",
				"path": "/rw.bin", "checksum_sha256": sha256Hex(rwArt), "size": len(rwArt),
			},
		},
		"services": []map[string]any{
			{
				"name": "cfg-core", "app": "p522-race", "tier": "M3", "deployMode": "release",
				"artifactRefs": []string{"a-cfg"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
				"failurePolicy": map[string]any{"retryCount": 0},
			},
			{
				"name": "report-worker", "app": "p522-race", "tier": "M3", "deployMode": "release",
				"dependsOn":    []string{"cfg-core"},
				"artifactRefs": []string{"a-rw"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
				"failurePolicy": map[string]any{"retryCount": 0},
			},
		},
		"scripts": []map[string]any{
			{
				"name": "cfg-core-install", "service": "cfg-core", "action": "install", "type": "shell",
				"path": "/cfg-install.sh", "sha256": sha256Hex(cfgScript),
			},
			{
				"name": "report-worker-install", "service": "report-worker", "action": "install", "type": "shell",
				"path": "/rw-install.sh", "sha256": sha256Hex(rwScript),
			},
		},
	}, map[string]string{
		"/cfg.conf":       cfgArt,
		"/rw.bin":         rwArt,
		"/cfg-install.sh": cfgScript,
		"/rw-install.sh":  rwScript,
	})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "p522-race", "versionId": ver.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "report-worker", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "p522-retry-race-proj", "product": "p522-race", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)

	failedProj := waitProjectSettled(t, h, proj.ID, 45*time.Second)
	if failedProj.Status != workflow.StatusFailed {
		t.Fatalf("expected initial project status=failed, got %s", failedProj.Status)
	}
	origRunID := failedProj.ExecutionRunID
	if origRunID == "" {
		t.Fatal("expected non-empty executionRunId")
	}

	// Clear injected fault so the same-run retry succeeds on report-worker.
	if err := os.Remove(failMarker); err != nil {
		t.Fatal(err)
	}

	// Pause the kernel's terminal commit inside ApplyTargetResultsTx right before commit,
	// so SyncExecution deterministically races against the uncommitted terminal transition.
	kernelEntered := make(chan struct{})
	releaseKernel := make(chan struct{})
	var barrierOnce sync.Once
	h.Server.SiteService().OnBeforeRecordInventoryTx = func(_ context.Context, _ *sql.Tx, entry site.LiveInventoryEntry) error {
		if entry.ServiceName == "report-worker" {
			barrierOnce.Do(func() {
				close(kernelEntered)
				<-releaseKernel
			})
		}
		return nil
	}
	defer func() {
		h.Server.SiteService().OnBeforeRecordInventoryTx = nil
		select {
		case <-releaseKernel:
		default:
			close(releaseKernel)
		}
	}()

	var retried workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/retry", map[string]any{}, http.StatusAccepted, &retried)
	if retried.ExecutionRunID != origRunID {
		t.Fatalf("expected same-run retry reusing run %s, got %s", origRunID, retried.ExecutionRunID)
	}

	// Drive the kernel in the background until report-worker reaches ApplyTargetResultsTx.
	advanceDone := make(chan struct{})
	go func() {
		defer close(advanceDone)
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case <-kernelEntered:
				return
			default:
			}
			_, _ = h.Server.ExecutionService().AdvanceWithBurst(ctx, h.EnvID)
			time.Sleep(25 * time.Millisecond)
		}
	}()

	select {
	case <-kernelEntered:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for retried report-worker to enter ApplyTargetResultsTx")
	}

	// Now start a concurrent SyncExecution while kernel tx is uncommitted. D-08: reading
	// details no longer waits on the lock, so the race goes through the waiting sync the
	// background scheduler uses, and the details are read right after it.
	var raceProj workflow.Project
	var raceErr error
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		if raceErr = h.Server.WorkflowService().SyncExecution(ctx, h.EnvID, proj.ID); raceErr == nil {
			raceProj, raceErr = h.Server.WorkflowService().GetProject(ctx, h.EnvID, proj.ID)
		}
	}()

	// Wait deterministically until SyncExecution is blocked on the PostgreSQL row lock held by kernel tx.
	waitForLockWaiter(t, h.DB, 10*time.Second)

	// Release kernel terminal commit; SyncExecution unblocks immediately after kernel commits.
	close(releaseKernel)
	<-advanceDone
	<-syncDone

	if raceErr != nil {
		t.Fatalf("concurrent GetProject/SyncExecution returned error: %v", raceErr)
	}

	// Assert BOTH immediate raced read AND a subsequent fresh read AND direct PG state!
	var freshProj workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID, nil, http.StatusOK, &freshProj)

	for label, p := range map[string]workflow.Project{"raced-immediate": raceProj, "fresh-after": freshProj} {
		if p.Status != workflow.StatusPendingAcceptance {
			t.Fatalf("[%s] expected project status=pending_acceptance, got %s", label, p.Status)
		}
		if !slices.Contains(p.AllowedActions, "verify") {
			t.Fatalf("[%s] expected 'verify' in allowedActions, got %v", label, p.AllowedActions)
		}
		if p.Summary == nil || p.Summary.SucceededItems != 2 || p.Summary.RunningItems != 0 {
			t.Fatalf("[%s] expected 2 succeeded and 0 running items, got summary=%+v", label, p.Summary)
		}
		for _, it := range p.PlanItems {
			if it.ExecutionStatus != execution.StatusSucceeded {
				t.Fatalf("[%s] plan item %s regressed to executionStatus=%q (attemptCount=%d, lastError=%q)",
					label, it.ServiceName, it.ExecutionStatus, it.AttemptCount, it.LastError)
			}
			if it.ServiceName == "report-worker" && (it.AttemptCount != 2 || it.LastError != "") {
				t.Fatalf("[%s] report-worker expected attemptCount=2 lastError='', got count=%d err=%q",
					label, it.AttemptCount, it.LastError)
			}
			if it.ServiceName == "cfg-core" && it.AttemptCount != 1 {
				t.Fatalf("[%s] cfg-core should not have re-executed: attemptCount=%d", label, it.AttemptCount)
			}
		}
	}

	// Direct DB cross-check: exec_runs and delivery_v2_plan_items must both be succeeded.
	var runStatus, rwItemStatus string
	var rwAttempt int
	if err := h.DB.QueryRowContext(ctx, `SELECT status FROM exec_runs WHERE id=$1`, origRunID).Scan(&runStatus); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.QueryRowContext(ctx, `SELECT execution_status, attempt_count FROM delivery_v2_plan_items WHERE project_id=$1 AND service_name='report-worker'`, proj.ID).Scan(&rwItemStatus, &rwAttempt); err != nil {
		t.Fatal(err)
	}
	if runStatus != execution.StatusSucceeded || rwItemStatus != execution.StatusSucceeded || rwAttempt != 2 {
		t.Fatalf("DB mismatch: exec_runs=%s item=%s count=%d", runStatus, rwItemStatus, rwAttempt)
	}

	// Verification entry must be genuinely executable (no 409 EXECUTION_NOT_READY).
	var verified workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/verify", map[string]any{}, http.StatusOK, &verified)
	if verified.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("expected verify (unconfigured checks) to keep pending_acceptance, got %s", verified.Status)
	}
}

// TestP522SyncExecutionProtectsRetryStopAndStaleRunPostgres verifies three additional
// concurrency invariants on real PostgreSQL 16:
//  1. Concurrent SyncExecution + GetProject storm during same-run RetryFailed -> kernel completion
//     never deadlocks and never overwrites the new attempt back to stale 'failed' or 'running'.
//  2. Concurrent SyncExecution racing against StopExecution + cancelled target commit never
//     overwrites project 'stopped' or plan item 'cancelled' back to 'running'.
//  3. Late callbacks from an old superseded execution run cannot mutate a newer retry run.
func TestP522SyncExecutionProtectsRetryStopAndStaleRunPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	wf := h.Server.WorkflowService()
	execSvc := h.Server.ExecutionService()

	failMarker := filepath.Join(t.TempDir(), "svc.fail")
	if err := os.WriteFile(failMarker, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	artBody := "p522-guard-payload\n"
	scBody := fmt.Sprintf("#!/bin/sh\nset -eu\nif [ -f %q ]; then echo 'FAIL_ONCE' >&2; exit 42; fi\necho ok\n", failMarker)
	rel := writeManifestFixture(t, h.KitRoot, "p522-guard/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "p522-guard",
		"name":          "P5-22 并发护栏验证产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "svc.bin", "service_name": "guard-svc", "version": "1.0.0",
			"path": "/svc.bin", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "guard-svc", "app": "p522-guard", "tier": "M3", "deployMode": "release",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "guard-svc-install", "service": "guard-svc", "action": "install", "type": "shell",
			"path": "/install.sh", "sha256": sha256Hex(scBody),
		}},
	}, map[string]string{"/svc.bin": artBody, "/install.sh": scBody})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "p522-guard", "versionId": ver.ID,
		"bindings": []map[string]any{{"serviceName": "guard-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	// ---- Subtest 1: Concurrent SyncExecution storm during same-run RetryFailed + kernel finish ----
	t.Run("ConcurrentSyncStormDuringRetry", func(t *testing.T) {
		var proj workflow.Project
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
			"name": "p522-storm-proj", "product": "p522-guard", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
		}, http.StatusCreated, &proj)
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)

		failed := waitProjectSettled(t, h, proj.ID, 45*time.Second)
		if failed.Status != workflow.StatusFailed {
			t.Fatalf("expected failed, got %s", failed.Status)
		}
		if err := os.Remove(failMarker); err != nil {
			t.Fatal(err)
		}

		stopStorm := make(chan struct{})
		var stormErrs atomic.Int64
		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stopStorm:
						return
					default:
					}
					if err := wf.SyncExecution(ctx, h.EnvID, proj.ID); err != nil {
						stormErrs.Add(1)
					}
					if _, err := wf.GetProject(ctx, h.EnvID, proj.ID); err != nil {
						stormErrs.Add(1)
					}
				}
			}()
		}

		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/retry", map[string]any{}, http.StatusAccepted, nil)
		settled := waitProjectSettled(t, h, proj.ID, 45*time.Second)
		close(stopStorm)
		wg.Wait()

		if stormErrs.Load() != 0 {
			t.Fatalf("expected 0 errors/deadlocks during concurrent SyncExecution storm, got %d", stormErrs.Load())
		}
		if settled.Status != workflow.StatusPendingAcceptance || len(settled.PlanItems) != 1 ||
			settled.PlanItems[0].ExecutionStatus != execution.StatusSucceeded || settled.PlanItems[0].AttemptCount != 2 ||
			!slices.Contains(settled.AllowedActions, "verify") {
			t.Fatalf("unexpected settled state after storm: status=%s actions=%v items=%+v",
				settled.Status, settled.AllowedActions, settled.PlanItems)
		}
	})

	// ---- Subtest 2: SyncExecution racing against StopExecution + cancelled target commit ----
	t.Run("SyncRaceAgainstStopAndCancelCommit", func(t *testing.T) {
		if err := os.WriteFile(failMarker, []byte("1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var proj workflow.Project
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
			"name": "p522-stop-race-proj", "product": "p522-guard", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
		}, http.StatusCreated, &proj)
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)

		// Settle initial failure, then reset DB rows to represent an active running execution
		// racing a concurrent Stop+Cancel commit vs SyncExecution.
		failed := waitProjectSettled(t, h, proj.ID, 45*time.Second)
		runID := failed.ExecutionRunID
		stepID := failed.PlanItems[0].ExecutionStepID

		if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='running', current_step='deploy_run' WHERE id=$1`, proj.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='pending', last_error='', finished_at=NULL WHERE project_id=$1`, proj.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `UPDATE exec_runs SET status='running', finished_at=NULL WHERE id=$1`, runID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `UPDATE exec_steps SET status='running', finished_at=NULL WHERE id=$1`, stepID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `UPDATE exec_targets SET status='running', finished_at=NULL, error_message='' WHERE step_id=$1`, stepID); err != nil {
			t.Fatal(err)
		}

		// Hold an uncommitted transaction simulating Stop + Cancel terminal writeback.
		txCancel, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer txCancel.Rollback()

		now := time.Now().UTC()
		if _, err := txCancel.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='stopped', updated_at=$2 WHERE env_id=$1 AND id=$3`, h.EnvID, now, proj.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := txCancel.ExecContext(ctx, `UPDATE exec_targets SET status='cancelled', error_message='操作员停止执行', finished_at=$2 WHERE step_id=$1`, stepID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := txCancel.ExecContext(ctx, `UPDATE exec_steps SET status='cancelled', finished_at=$2 WHERE id=$1`, stepID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := txCancel.ExecContext(ctx, `UPDATE exec_runs SET status='cancelled', finished_at=$2 WHERE id=$1`, runID, now); err != nil {
			t.Fatal(err)
		}
		runSnap, err := execSvc.GetRunTx(ctx, txCancel, h.EnvID, runID)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range runSnap.Steps {
			if st.ID != stepID {
				continue
			}
			for _, tgt := range st.Targets {
				if err := wf.ApplyTargetResultsTx(ctx, txCancel, runSnap, oneReceipt(st, tgt)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := wf.ApplyRunTerminalTx(ctx, txCancel, runSnap); err != nil {
			t.Fatal(err)
		}

		// Launch concurrent SyncExecution while txCancel holds locks (uncommitted!).
		syncDone := make(chan error, 1)
		go func() {
			syncDone <- wf.SyncExecution(ctx, h.EnvID, proj.ID)
		}()
		waitForLockWaiter(t, h.DB, 10*time.Second)

		if err := txCancel.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-syncDone; err != nil {
			t.Fatalf("SyncExecution error: %v", err)
		}

		after, err := wf.GetProject(ctx, h.EnvID, proj.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Status != workflow.StatusStopped {
			t.Fatalf("SyncExecution overwrote stopped project to %q", after.Status)
		}
		if len(after.PlanItems) != 1 || after.PlanItems[0].ExecutionStatus != execution.StatusCancelled {
			t.Fatalf("SyncExecution overwrote cancelled plan item: %+v", after.PlanItems)
		}

		// ---- Subtest 3: Stale superseded run callbacks cannot mutate a newer retry run ----
		staleRun := runSnap
		staleRun.ID = "stale-superseded-run-id"
		staleRun.Status = execution.StatusFailed
		txStale, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer txStale.Rollback()
		for _, st := range staleRun.Steps {
			if st.ID != stepID {
				continue
			}
			for _, tgt := range st.Targets {
				tgt.Status = execution.StatusFailed
				tgt.ErrorMessage = "STALE_RUN_SHOULD_BE_IGNORED"
				if err := wf.ApplyTargetResultsTx(ctx, txStale, staleRun, oneReceipt(st, tgt)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := wf.ApplyRunTerminalTx(ctx, txStale, staleRun); err != nil {
			t.Fatal(err)
		}
		if err := txStale.Commit(); err != nil {
			t.Fatal(err)
		}

		afterStale, err := wf.GetProject(ctx, h.EnvID, proj.ID)
		if err != nil {
			t.Fatal(err)
		}
		if afterStale.Status != workflow.StatusStopped || afterStale.PlanItems[0].ExecutionStatus != execution.StatusCancelled || afterStale.PlanItems[0].LastError == "STALE_RUN_SHOULD_BE_IGNORED" {
			t.Fatalf("stale run callback mutated newer project/item: status=%s items=%+v", afterStale.Status, afterStale.PlanItems)
		}
	})
}

// TestP522ReverseLockOrderSameTxInterleavePostgres explicitly tests reverse lock-order
// interleaving between SyncExecution (project -> plan items) and the kernel's same-tx
// terminal hooks (ApplyTargetResultsTx + ApplyRunTerminalTx, called in the same DB tx by
// internal/execution/engine.go Phase 1/Phase 3 and internal/execution/actions.go).
// Without ApplyTargetResultsTx locking delivery_v2_projects before delivery_v2_plan_items,
// BOTH subtests deterministically trigger a PostgreSQL 40P01 AB-BA deadlock.
func TestP522ReverseLockOrderSameTxInterleavePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	wf := h.Server.WorkflowService()
	execSvc := h.Server.ExecutionService()

	failMarker := filepath.Join(t.TempDir(), "lockorder.fail")
	if err := os.WriteFile(failMarker, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	artBody := "p522-lockorder-payload\n"
	scBody := fmt.Sprintf("#!/bin/sh\nset -eu\nif [ -f %q ]; then exit 29; fi\necho ok\n", failMarker)
	rel := writeManifestFixture(t, h.KitRoot, "p522-lockorder/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "p522-lockorder",
		"name":          "P5-22 反向加锁交错验证产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "svc.bin", "service_name": "lock-svc", "version": "1.0.0",
			"path": "/svc.bin", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "lock-svc", "app": "p522-lockorder", "tier": "M3", "deployMode": "release",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "lock-svc-install", "service": "lock-svc", "action": "install", "type": "shell",
			"path": "/install.sh", "sha256": sha256Hex(scBody),
		}},
	}, map[string]string{"/svc.bin": artBody, "/install.sh": scBody})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "p522-lockorder", "versionId": ver.ID,
		"bindings": []map[string]any{{"serviceName": "lock-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	setupRunningRetryState := func(t *testing.T, name string) (string, string, string) {
		t.Helper()
		var proj workflow.Project
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
			"name": name, "product": "p522-lockorder", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
		}, http.StatusCreated, &proj)
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)

		failed := waitProjectSettled(t, h, proj.ID, 45*time.Second)
		if failed.Status != workflow.StatusFailed || len(failed.PlanItems) != 1 {
			t.Fatalf("expected initial failed single-item project, got status=%s items=%d", failed.Status, len(failed.PlanItems))
		}
		runID := failed.ExecutionRunID
		stepID := failed.PlanItems[0].ExecutionStepID

		// Place project + kernel run into active in-flight retry attempt #2 right before Phase-3 terminal commit.
		if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='running', current_step='deploy_run' WHERE id=$1`, proj.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='running', attempt_count=2, last_error='', finished_at=NULL WHERE project_id=$1`, proj.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `UPDATE exec_runs SET status='running', finished_at=NULL WHERE id=$1`, runID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `UPDATE exec_steps SET status='running', finished_at=NULL WHERE id=$1`, stepID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `UPDATE exec_targets SET status='running', attempt_count=2, finished_at=NULL, error_message='' WHERE step_id=$1`, stepID); err != nil {
			t.Fatal(err)
		}
		return proj.ID, runID, stepID
	}

	// Direction A: Kernel tx executes ApplyTargetResultsTx first and pauses BEFORE calling
	// ApplyRunTerminalTx in the SAME transaction, while SyncExecution starts concurrently.
	// Because ApplyTargetResultsTx locks delivery_v2_projects BEFORE delivery_v2_plan_items,
	// SyncExecution blocks on delivery_v2_projects (no AB-BA cycle) and sees committed
	// terminal state after txKernel finishes ApplyRunTerminalTx + Commit.
	t.Run("KernelTargetBeforeRunTerminalVsSyncExecution", func(t *testing.T) {
		projID, runID, stepID := setupRunningRetryState(t, "p522-dir-a")

		txKernel, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer txKernel.Rollback()
		if _, err := txKernel.ExecContext(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
			t.Fatal(err)
		}
		if err := execution.LockRunTx(ctx, txKernel, h.EnvID, runID); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if _, err := txKernel.ExecContext(ctx, `UPDATE exec_targets SET status='succeeded', error_message='', finished_at=$2, updated_at=$2 WHERE step_id=$1`, stepID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := txKernel.ExecContext(ctx, `UPDATE exec_steps SET status='succeeded', error_message='', finished_at=$2, updated_at=$2 WHERE id=$1`, stepID, now); err != nil {
			t.Fatal(err)
		}
		if _, err := txKernel.ExecContext(ctx, `UPDATE exec_runs SET status='succeeded', error_message='', finished_at=$2, updated_at=$2 WHERE id=$1`, runID, now); err != nil {
			t.Fatal(err)
		}
		runSnap, err := execSvc.GetRunTx(ctx, txKernel, h.EnvID, runID)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range runSnap.Steps {
			if st.ID != stepID {
				continue
			}
			for _, tgt := range st.Targets {
				if err := wf.ApplyTargetResultsTx(ctx, txKernel, runSnap, oneReceipt(st, tgt)); err != nil {
					t.Fatalf("ApplyTargetResultsTx failed: %v", err)
				}
			}
		}

		// Pause here: AFTER ApplyTargetResultsTx, BEFORE ApplyRunTerminalTx in the SAME txKernel!
		syncCtx, cancelSync := context.WithTimeout(ctx, 8*time.Second)
		defer cancelSync()
		syncErrCh := make(chan error, 1)
		go func() {
			syncErrCh <- wf.SyncExecution(syncCtx, h.EnvID, projID)
		}()

		// Confirm deterministically that SyncExecution is blocked specifically on delivery_v2_projects
		// (proving ApplyTargetResultsTx already acquired delivery_v2_projects before delivery_v2_plan_items).
		waitForLockWaiterOnTable(t, h.DB, "delivery_v2_projects", 5*time.Second)

		// Now call ApplyRunTerminalTx in the SAME txKernel — must succeed immediately without deadlock!
		if err := wf.ApplyRunTerminalTx(ctx, txKernel, runSnap); err != nil {
			t.Fatalf("ApplyRunTerminalTx deadlocked or failed: %v", err)
		}
		if err := txKernel.Commit(); err != nil {
			t.Fatalf("txKernel commit failed: %v", err)
		}
		if err := <-syncErrCh; err != nil {
			t.Fatalf("concurrent SyncExecution failed (deadlock/timeout?): %v", err)
		}

		got, err := wf.GetProject(ctx, h.EnvID, projID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != workflow.StatusPendingAcceptance || len(got.PlanItems) != 1 ||
			got.PlanItems[0].ExecutionStatus != execution.StatusSucceeded ||
			got.PlanItems[0].AttemptCount != 2 || !slices.Contains(got.AllowedActions, "verify") {
			t.Fatalf("Direction A mismatch: status=%s actions=%v items=%+v", got.Status, got.AllowedActions, got.PlanItems)
		}
	})

	// Direction B: Workflow/SyncExecution-ordered transaction acquires delivery_v2_projects FOR UPDATE
	// first and pauses BEFORE acquiring delivery_v2_plan_items FOR UPDATE, while the kernel's same-tx
	// terminal callback pair (ApplyTargetResultsTx + ApplyRunTerminalTx) runs concurrently.
	// Without ApplyTargetResultsTx locking delivery_v2_projects first, txKernel would lock
	// delivery_v2_plan_items and block on delivery_v2_projects inside ApplyRunTerminalTx, causing
	// txWorkflow's subsequent delivery_v2_plan_items FOR UPDATE to deadlock (SQLSTATE 40P01).
	t.Run("WorkflowProjectLockBeforeItemsVsSameTxKernelCallbacks", func(t *testing.T) {
		projID, runID, stepID := setupRunningRetryState(t, "p522-dir-b")

		txWorkflow, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer txWorkflow.Rollback()
		if _, err := txWorkflow.ExecContext(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
			t.Fatal(err)
		}
		// Step 1 of SyncExecution order: lock delivery_v2_projects FOR UPDATE first.
		var lockedStatus string
		if err := txWorkflow.QueryRowContext(ctx, `SELECT status FROM delivery_v2_projects WHERE env_id=$1 AND id=$2 FOR UPDATE`, h.EnvID, projID).Scan(&lockedStatus); err != nil {
			t.Fatal(err)
		}

		// Launch concurrent kernel Phase-3 same-tx callbacks (ApplyTargetResultsTx + ApplyRunTerminalTx).
		kernelErrCh := make(chan error, 1)
		go func() {
			kCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			txK, err := h.DB.BeginTx(kCtx, nil)
			if err != nil {
				kernelErrCh <- err
				return
			}
			defer txK.Rollback()
			if _, err := txK.ExecContext(kCtx, `SET LOCAL lock_timeout = '5s'`); err != nil {
				kernelErrCh <- err
				return
			}
			if err := execution.LockRunTx(kCtx, txK, h.EnvID, runID); err != nil {
				kernelErrCh <- err
				return
			}
			now := time.Now().UTC()
			if _, err := txK.ExecContext(kCtx, `UPDATE exec_targets SET status='succeeded', error_message='', finished_at=$2, updated_at=$2 WHERE step_id=$1`, stepID, now); err != nil {
				kernelErrCh <- err
				return
			}
			if _, err := txK.ExecContext(kCtx, `UPDATE exec_steps SET status='succeeded', error_message='', finished_at=$2, updated_at=$2 WHERE id=$1`, stepID, now); err != nil {
				kernelErrCh <- err
				return
			}
			if _, err := txK.ExecContext(kCtx, `UPDATE exec_runs SET status='succeeded', error_message='', finished_at=$2, updated_at=$2 WHERE id=$1`, runID, now); err != nil {
				kernelErrCh <- err
				return
			}
			runSnap, err := execSvc.GetRunTx(kCtx, txK, h.EnvID, runID)
			if err != nil {
				kernelErrCh <- err
				return
			}
			for _, st := range runSnap.Steps {
				if st.ID != stepID {
					continue
				}
				for _, tgt := range st.Targets {
					if err := wf.ApplyTargetResultsTx(kCtx, txK, runSnap, oneReceipt(st, tgt)); err != nil {
						kernelErrCh <- fmt.Errorf("ApplyTargetResultsTx: %w", err)
						return
					}
				}
			}
			if err := wf.ApplyRunTerminalTx(kCtx, txK, runSnap); err != nil {
				kernelErrCh <- fmt.Errorf("ApplyRunTerminalTx: %w", err)
				return
			}
			kernelErrCh <- txK.Commit()
		}()

		// Confirm deterministically that txK is blocked specifically on delivery_v2_projects
		// inside ApplyTargetResultsTx (before touching delivery_v2_plan_items).
		waitForLockWaiterOnTable(t, h.DB, "delivery_v2_projects", 5*time.Second)

		// Step 2 of SyncExecution order: acquire delivery_v2_plan_items FOR UPDATE — must NOT deadlock or time out!
		var itemStatus string
		if err := txWorkflow.QueryRowContext(ctx, `SELECT execution_status FROM delivery_v2_plan_items WHERE project_id=$1 ORDER BY seq ASC FOR UPDATE`, projID).Scan(&itemStatus); err != nil {
			t.Fatalf("delivery_v2_plan_items FOR UPDATE deadlocked or timed out: %v", err)
		}
		if itemStatus != execution.StatusRunning {
			t.Fatalf("expected uncommitted itemStatus=running before kernel acquired project lock, got %q", itemStatus)
		}
		if err := txWorkflow.Commit(); err != nil {
			t.Fatal(err)
		}

		// Kernel tx now unblocks cleanly and commits ApplyTargetResultsTx + ApplyRunTerminalTx.
		if err := <-kernelErrCh; err != nil {
			t.Fatalf("concurrent kernel same-tx callbacks failed (deadlock/timeout?): %v", err)
		}

		// Trailing SyncExecution must not regress committed terminal state.
		if err := wf.SyncExecution(ctx, h.EnvID, projID); err != nil {
			t.Fatalf("trailing SyncExecution failed: %v", err)
		}
		got, err := wf.GetProject(ctx, h.EnvID, projID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != workflow.StatusPendingAcceptance || len(got.PlanItems) != 1 ||
			got.PlanItems[0].ExecutionStatus != execution.StatusSucceeded ||
			got.PlanItems[0].AttemptCount != 2 || !slices.Contains(got.AllowedActions, "verify") {
			t.Fatalf("Direction B mismatch: status=%s actions=%v items=%+v", got.Status, got.AllowedActions, got.PlanItems)
		}
	})
}

// A cancelled response read must not leave a committed retry behind. Block
// the last projection read until another connection can inspect visibility.
func TestDeliveryRetrySnapshotPostgres(t *testing.T) {
	for _, latest := range []bool{false, true} {
		t.Run(fmt.Sprintf("latest=%t", latest), func(t *testing.T) {
			f, first := failedRollingGroup(t)
			h := f.h
			before := planState(t, h)
			lock, err := h.DB.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback()
			if _, err := lock.ExecContext(t.Context(), "LOCK TABLE delivery_acceptance_reports IN ACCESS EXCLUSIVE MODE"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := h.Server.WorkflowService().RetryFailed(ctx, h.EnvID, first.ID, latest, first.CreatedBy, "admin", "user")
				done <- err
			}()
			waitForLockWaiterOnTable(t, h.DB, "delivery_acceptance_reports", 8*time.Second)
			var visible string
			if err := lock.QueryRowContext(ctx, "SELECT status FROM delivery_v2_projects WHERE id=$1", first.ID).Scan(&visible); err != nil {
				t.Fatal(err)
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Error("response snapshot succeeded while blocked")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("read did not stop on cancellation")
			}
			if err := lock.Rollback(); err != nil {
				t.Fatal(err)
			}
			if visible != workflow.StatusFailed || before != planState(t, h) {
				t.Fatalf("cancelled retry committed before its response was readable: visible=%s", visible)
			}
			// The same failed attempt must remain eligible after rollback.
			var next workflow.Project
			h.API("POST", f.path+"/actions/retry", map[string]any{"useLatestParams": latest}, 202, &next)
			if next.Status != workflow.StatusRunning || len(next.PlanItems) != 2 || next.ExecutionRunID == "" || (first.ExecutionRunID != next.ExecutionRunID) != latest {
				t.Fatalf("unexpected retry response: status=%s items=%d", next.Status, len(next.PlanItems))
			}
			for _, it := range next.PlanItems {
				if it.ExecutionID != next.ExecutionRunID || it.AttemptCount != 2 || it.ExecutionStatus != "pending" {
					t.Fatalf("unexpected admitted attempt: status=%s attempt=%d", it.ExecutionStatus, it.AttemptCount)
				}
			}
		})
	}
}
