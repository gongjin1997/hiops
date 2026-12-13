package workflow_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB06StateMachineTransitionTable verifies that the centralized command-to-allowed-status
// state machine in scenarios.go covers every delivery workflow command deterministically.
func TestB06StateMachineTransitionTable(t *testing.T) {
	allStatuses := []string{
		workflow.StatusDraft,
		workflow.StatusPlanned,
		workflow.StatusApproved,
		workflow.StatusRunning,
		workflow.StatusStopped,
		workflow.StatusVerifying,
		workflow.StatusVerifyFailed,
		workflow.StatusPendingAcceptance,
		workflow.StatusAccepted,
		workflow.StatusFailed,
		workflow.StatusAbandoned,
	}
	expectedAllowed := map[string]map[string]bool{
		"plan":   {workflow.StatusDraft: true, workflow.StatusPlanned: true},
		"start":  {workflow.StatusPlanned: true, workflow.StatusApproved: true, workflow.StatusFailed: true, workflow.StatusStopped: true},
		"retry":  {workflow.StatusFailed: true, workflow.StatusStopped: true, workflow.StatusPendingAcceptance: true},
		"skip":   {workflow.StatusPlanned: true, workflow.StatusApproved: true, workflow.StatusStopped: true, workflow.StatusFailed: true, workflow.StatusPendingAcceptance: true},
		"waive":  {workflow.StatusPlanned: true, workflow.StatusApproved: true, workflow.StatusStopped: true, workflow.StatusFailed: true, workflow.StatusVerifyFailed: true, workflow.StatusPendingAcceptance: true},
		"verify": {workflow.StatusPlanned: true, workflow.StatusApproved: true, workflow.StatusPendingAcceptance: true, workflow.StatusVerifyFailed: true, workflow.StatusFailed: true, workflow.StatusStopped: true},
		"cancel": {workflow.StatusDraft: true, workflow.StatusPlanned: true, workflow.StatusApproved: true, workflow.StatusStopped: true, workflow.StatusVerifyFailed: true, workflow.StatusPendingAcceptance: true, workflow.StatusFailed: true},
		"accept": {workflow.StatusPendingAcceptance: true, workflow.StatusVerifyFailed: true, workflow.StatusPlanned: true, workflow.StatusApproved: true, workflow.StatusFailed: true},
		"replan": {workflow.StatusPlanned: true, workflow.StatusApproved: true, workflow.StatusFailed: true, workflow.StatusStopped: true},
		"stop":   {workflow.StatusRunning: true, workflow.StatusVerifying: true},
	}

	for cmd, allowSet := range expectedAllowed {
		for _, st := range allStatuses {
			err := workflow.ValidateProjectCommandState(cmd, st, false)
			wantOK := allowSet[st]
			if wantOK && err != nil {
				t.Errorf("command=%s status=%s: expected allowed, got err=%v", cmd, st, err)
			}
			if !wantOK {
				if err == nil {
					t.Errorf("command=%s status=%s: expected 409 rejection, got nil", cmd, st)
				} else {
					var ge *workflow.GateError
					if !errors.As(err, &ge) || ge.Status != http.StatusConflict {
						t.Errorf("command=%s status=%s: expected GateError 409, got %T %v", cmd, st, err, err)
					}
				}
			}
		}
	}
	// Frozen plan must reject "plan" even if status is planned.
	if err := workflow.ValidateProjectCommandState("plan", workflow.StatusPlanned, true); err == nil {
		t.Error("command=plan with planFrozen=true must be rejected")
	}
	// Z5: retired "approve" command must be rejected as unknown (400).
	if err := workflow.ValidateProjectCommandState("approve", workflow.StatusPlanned, false); err == nil {
		t.Error("Z5: command=approve must be rejected")
	}
}

// TestB06RowLockConcurrencyAndTransactionalRunPostgres verifies all 4 B06 integration cases:
// 1) 20 goroutines concurrently call StartExecution -> exactly 1 succeeds (202), 19 get 409, 1 exec_runs row;
// 2) While running: GeneratePlan, AcceptProject, Skip running item, and ReplanProject all return 409;
// 3) Fault injected after CreateRunTx before commit -> 0 orphan exec_runs rows;
// 4) Concurrent AcceptProject -> exactly 1 acceptance report row.
func TestB06RowLockConcurrencyAndTransactionalRunPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)
	// Z5: version scripts auto-register on import.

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

	var pre site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("precheck failed: %+v", pre)
	}

	// ---- Case 1: 20 goroutines simultaneously call StartExecution ----
	var proj1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b06-concurrent-start",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &proj1)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/plan", map[string]any{}, http.StatusOK, nil)

	const workers = 20
	startBarrier := make(chan struct{})
	var ok202, conflict409, other atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startBarrier
			resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/start", map[string]any{}, nil)
			_ = resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusAccepted:
				ok202.Add(1)
			case http.StatusConflict:
				conflict409.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	close(startBarrier)
	wg.Wait()

	if ok202.Load() != 1 || conflict409.Load() != workers-1 || other.Load() != 0 {
		t.Fatalf("Case 1: expected 1x202 + %dx409 + 0xother, got 202=%d 409=%d other=%d",
			workers-1, ok202.Load(), conflict409.Load(), other.Load())
	}
	var runCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs WHERE source_ref=$1`, proj1.ID).Scan(&runCount); err != nil || runCount != 1 {
		t.Fatalf("Case 1: expected exactly 1 exec_runs row for project %s, got %d err=%v", proj1.ID, runCount, err)
	}
	settled1 := waitProjectSettled(t, h, proj1.ID, 30*time.Second)
	if settled1.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("Case 1: expected pending_acceptance after settle, got %s", settled1.Status)
	}

	// ---- Case 2: While running, GeneratePlan / Accept / Skip running item / Approve all return 409 ----
	var projRun workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b06-while-running",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &projRun)
	var planRun workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projRun.ID+"/plan", map[string]any{}, http.StatusOK, &planRun)
	// Place project & first plan item into running state deterministically.
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='running', plan_frozen=true WHERE id=$1`, projRun.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='running' WHERE id=$1`, planRun.Items[0].ID); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		path string
		body map[string]any
	}{
		{"plan", "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + projRun.ID + "/plan", map[string]any{}},
		{"accept", "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + projRun.ID + "/actions/accept", map[string]any{}},
		{"skip_running", "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + projRun.ID + "/actions/skip", map[string]any{"planItemId": planRun.Items[0].ID, "reason": "尝试跳过运行中项"}},
		{"replan", "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + projRun.ID + "/actions/replan", map[string]any{}},
	} {
		resp := h.DoRaw(http.MethodPost, tc.path, tc.body, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("Case 2 (%s): expected 409 while running, got %d", tc.name, resp.StatusCode)
		}
	}

	// ---- Case 3: Fault injection after CreateRunTx before commit -> 0 orphan exec_runs ----
	var projTx workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b06-rollback-tx",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &projTx)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projTx.ID+"/plan", map[string]any{}, http.StatusOK, nil)

	wfSvc := h.Server.WorkflowService()
	wfSvc.BeforeStartCommitTx = func(_ context.Context, _ *sql.Tx, projectID, _ string) error {
		if projectID == projTx.ID {
			return errors.New("injected pre-commit failure")
		}
		return nil
	}
	t.Cleanup(func() { wfSvc.BeforeStartCommitTx = nil })

	txFailResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projTx.ID+"/actions/start", map[string]any{}, nil)
	_ = txFailResp.Body.Close()
	wfSvc.BeforeStartCommitTx = nil
	if txFailResp.StatusCode == http.StatusAccepted || txFailResp.StatusCode == http.StatusOK {
		t.Fatalf("Case 3: expected start to fail on injected pre-commit error, got %d", txFailResp.StatusCode)
	}
	var orphanRuns int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs WHERE source_ref=$1`, projTx.ID).Scan(&orphanRuns); err != nil || orphanRuns != 0 {
		t.Fatalf("Case 3: expected 0 orphan exec_runs after rollback, got %d err=%v", orphanRuns, err)
	}
	var orphanSnapshots int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_param_snapshots WHERE project_id=$1`, projTx.ID).Scan(&orphanSnapshots); err != nil || orphanSnapshots != 0 {
		t.Fatalf("Case 3: expected 0 orphan snapshots after rollback, got %d err=%v", orphanSnapshots, err)
	}
	var projTxAfter workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projTx.ID, nil, http.StatusOK, &projTxAfter)
	if projTxAfter.ParamSnapshotID != "" || projTxAfter.ExecutionRunID != "" || projTxAfter.PlanFrozen {
		t.Fatal("Case 3: rollback left snapshot, execution or frozen plan bindings")
	}
	if projTxAfter.Status != workflow.StatusPlanned {
		t.Fatalf("Case 3: expected project status to remain planned after rollback, got %s", projTxAfter.Status)
	}

	// ---- Case 4: Concurrent AcceptProject -> exactly 1 acceptance report ----
	verifyAndWaitSettled(t, h, proj1.ID, 30*time.Second)
	acceptBarrier := make(chan struct{})
	var acceptWG sync.WaitGroup
	var accept5xx atomic.Int32
	for i := 0; i < 4; i++ {
		acceptWG.Add(1)
		go func() {
			defer acceptWG.Done()
			<-acceptBarrier
			resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/accept", map[string]any{}, nil)
			_ = resp.Body.Close()
			if resp.StatusCode >= 500 {
				accept5xx.Add(1)
			}
		}()
	}
	close(acceptBarrier)
	acceptWG.Wait()
	if accept5xx.Load() != 0 {
		t.Fatalf("Case 4: concurrent accept triggered %d 5xx responses", accept5xx.Load())
	}
	var repCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_acceptance_reports WHERE project_id=$1`, proj1.ID).Scan(&repCount); err != nil || repCount != 1 {
		t.Fatalf("Case 4: expected exactly 1 acceptance report row, got %d err=%v", repCount, err)
	}
}
