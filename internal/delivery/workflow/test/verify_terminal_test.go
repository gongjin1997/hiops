package workflow_test

import (
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
)

func TestDeliveryCheckIncompletePostgres(t *testing.T) {
	h, run := checkFixture(t)
	ctx := t.Context()
	svc := h.Server.WorkflowService()
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,action,check_status,waived)
 SELECT label,'p',$1,'svc',label,action,state,waived FROM (VALUES
 ('skip','skip','pending',false), ('missing','check','pending',false),
 ('ready','check','passed',false), ('waived','check','waived',true),
 ('handled','check','failed',true), ('none','check','unconfigured',false)
 ) AS q(label,action,state,waived)`, h.EnvID)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for range 2 {
		if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
			t.Fatal(err)
		}
	}
	var state, step string
	var events, matched int
	if err := tx.QueryRowContext(ctx, `SELECT status,current_step,
 (SELECT count(*) FROM delivery_v2_events WHERE project_id='p'),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id='p' AND event_type='verify.completed'
 AND payload->>'passed'='3' AND payload->>'failed'='2' AND payload->>'unconfigured'='1')
 FROM delivery_v2_projects WHERE id='p'`).Scan(&state, &step, &events, &matched); err != nil {
		t.Fatal(err)
	}
	if state != workflow.StatusVerifyFailed || step != "verify" || events != 1 || matched != 1 {
		t.Fatalf("state=%s step=%s events=%d matched=%d", state, step, events, matched)
	}
	// A successful late receipt can finish the same verification. The old
	// failed event is preserved and the new transition is emitted once.
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET check_status='passed' WHERE id IN ('i','missing')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT status,(SELECT count(*) FROM delivery_v2_events WHERE project_id='p')
 FROM delivery_v2_projects WHERE id='p'`).Scan(&state, &events); err != nil || state != workflow.StatusPendingAcceptance || events != 2 {
		t.Fatalf("late receipts state=%s events=%d err=%v", state, events, err)
	}
}

func TestDeliveryCheckTerminalScopePostgres(t *testing.T) {
	h, run := checkFixture(t)
	ctx := t.Context()
	svc := h.Server.WorkflowService()
	for _, tc := range []struct{ status, env, want string }{
		{execution.StatusRunning, h.EnvID, workflow.StatusVerifying},
		{execution.StatusUnconfirmed, h.EnvID, workflow.StatusVerifying},
		{execution.StatusSucceeded, "other", workflow.StatusVerifyFailed},
		{execution.StatusFailed, h.EnvID, workflow.StatusVerifyFailed},
		{execution.StatusSucceededWithWarnings, h.EnvID, workflow.StatusPendingAcceptance},
	} {
		t.Run(tc.status, func(t *testing.T) {
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET check_status='passed',env_id=$1 WHERE id='i'`, tc.env); err != nil {
				t.Fatal(err)
			}
			run.Status = tc.status
			if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
				t.Fatal(err)
			}
			var state string
			if err := tx.QueryRowContext(ctx, `SELECT status FROM delivery_v2_projects WHERE id='p'`).Scan(&state); err != nil || state != tc.want {
				t.Fatalf("got %q want %q err=%v", state, tc.want, err)
			}
		})
	}
}
