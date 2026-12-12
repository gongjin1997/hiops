package execution_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/execution"
)

// TestB22ReconcileInvalidStatusKeepsUnconfirmedPostgres verifies B22:
// when a StepExecutor returns an unrecognized status during ReconcileTarget (or Query),
// the target MUST remain StatusUnconfirmed (never defaulted to StatusSucceeded!)
// and an event "核对结果不可识别：<raw>" is recorded.
func TestB22ReconcileInvalidStatusKeepsUnconfirmedPostgres(t *testing.T) {
	ctx := context.Background()
	th := newHarness(t)
	execSvc := th.srv.ExecutionService()

	var returnInvalid bool
	execSvc.Registry.MustRegister(&customProbeExecutor{
		typ:   "b22BadStatusProbe",
		hosts: true,
		hook: func(req execution.DispatchRequest) (execution.DispatchResult, error) {
			return execution.DispatchResult{
				Done:        false,
				Status:      execution.StatusRunning,
				ExternalRef: "ext-b22-" + req.TargetKey,
				Message:     "dispatched",
			}, nil
		},
		qHook: func(req execution.QueryRequest) (execution.QueryResult, error) {
			if returnInvalid {
				return execution.QueryResult{
					Done:    true,
					Status:  "bogus_external_state",
					Message: "unknown backend status",
				}, nil
			}
			return execution.QueryResult{Done: false, Status: execution.StatusRunning, Message: "still running"}, nil
		},
	})

	run, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
		EnvID:       th.envID,
		Kind:        execution.KindTemplate,
		Name:        "b22-reconcile-test",
		ServiceName: "svc-b22",
		Actor:       "admin",
		Steps: []execution.StepSpec{{
			Key:          "s1",
			Name:         "B22 核对非法状态步骤",
			ExecutorType: "b22BadStatusProbe",
			Input:        json.RawMessage(`{"hosts":["b22-host"]}`),
			Policy:       execution.StepPolicy{TimeoutSeconds: 30},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execSvc.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	// Force timeout -> unconfirmed.
	if _, err := th.db.ExecContext(ctx, `UPDATE exec_targets SET deadline=now()-interval '5 seconds' WHERE run_id=$1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := execSvc.AdvanceRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	cur, err := execSvc.GetRun(ctx, th.envID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != execution.StatusUnconfirmed {
		t.Fatalf("expected unconfirmed before reconcile, got %s", cur.Status)
	}
	targetID := cur.Steps[0].Targets[0].ID

	// Now stub returns invalid status during reconcile -> MUST remain unconfirmed!
	returnInvalid = true
	th.api(http.MethodPost, "/api/v1/environments/"+th.envID+"/executions/"+run.ID+"/actions/reconcile",
		map[string]any{"targetId": targetID}, nil, http.StatusOK, nil)

	after, err := execSvc.GetRun(ctx, th.envID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotTarget := after.Steps[0].Targets[0]
	if gotTarget.Status != execution.StatusUnconfirmed {
		t.Fatalf("B22: expected target to remain %q when executor returns invalid status, got %q", execution.StatusUnconfirmed, gotTarget.Status)
	}
	if after.Status != execution.StatusUnconfirmed {
		t.Fatalf("B22: expected run to remain %q, got %q", execution.StatusUnconfirmed, after.Status)
	}
	var eventMessages []string
	rows, err := th.db.QueryContext(ctx, `SELECT message FROM exec_events WHERE run_id=$1 ORDER BY seq ASC`, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			t.Fatal(err)
		}
		eventMessages = append(eventMessages, m)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	foundEv := false
	for _, m := range eventMessages {
		if strings.Contains(m, "核对结果不可识别：bogus_external_state") {
			foundEv = true
			break
		}
	}
	if !foundEv {
		t.Fatalf("B22: expected event containing '核对结果不可识别：bogus_external_state', got %v", eventMessages)
	}
}
