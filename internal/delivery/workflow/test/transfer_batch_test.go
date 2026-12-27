package workflow_test

import (
	"errors"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// A staging failure owns the plan item even if the next callback is a
// cancellation for the script that could no longer run.
func TestDeliveryTransferFailureBatchPostgres(t *testing.T) {
	const n = 48
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	svc := h.Server.WorkflowService()
	run, targets := completedReceipts(t, h, n)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='cancelled' WHERE seq=48;
 CREATE TABLE transfer_writes(n int);
 CREATE FUNCTION count_transfers() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO transfer_writes SELECT count(*) FROM changed; RETURN NULL; END $$;
 CREATE TRIGGER count_transfers AFTER UPDATE ON delivery_v2_plan_items REFERENCING NEW TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION count_transfers();
 CREATE FUNCTION omit_transfer() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER omit_transfer BEFORE UPDATE ON delivery_v2_plan_items FOR EACH ROW WHEN (NEW.seq=42 AND NEW.execution_status='failed') EXECUTE FUNCTION omit_transfer()`)
	var staging []execution.TerminalTarget
	for i, it := range targets {
		step := execution.Step{ID: "stage", RunID: run.ID, StepKey: "artsvc:svc:svc:install:two:bundle", ExecutorType: "sendArtifact"}
		if i%2 == 0 {
			step.ID = "legacy-" + it.Target.ID
			step.StepKey = "art:" + it.Target.ID + ":bundle"
		}
		t1 := *it.Target
		t1.StepID = step.ID
		t1.Status, t1.ErrorMessage = execution.StatusFailed, "分发失败"
		if i == 0 {
			unknown := t1
			unknown.Status, unknown.ErrorMessage = execution.StatusUnconfirmed, "待核对"
			staging = append(staging, execution.TerminalTarget{Step: &step, Target: &unknown})
		}
		staging = append(staging, execution.TerminalTarget{Step: &step, Target: &t1})
		it.Target.Status, it.Target.ErrorMessage = execution.StatusCancelled, "取消"
	}
	items := append(staging, targets...)
	t.Run("omitted failure", func(t *testing.T) {
		tx, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		err = svc.ApplyTargetResultsTx(ctx, tx, run, staging)
		var gate *workflow.GateError
		if !errors.As(err, &gate) || gate.Status != 500 {
			t.Fatalf("accepted partial staging results: %v", err)
		}
	})
	planExec(t, h.DB, "DROP TRIGGER omit_transfer ON delivery_v2_plan_items")
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for range 2 {
		if err := svc.ApplyTargetResultsTx(ctx, tx, run, items); err != nil {
			t.Fatal(err)
		}
	}
	var writes, failed, skipped, events int
	err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM transfer_writes WHERE n>0),
        count(*) FILTER(WHERE execution_status='failed' AND last_error='分发失败' AND finished_at IS NOT NULL),
        count(*) FILTER(WHERE execution_status='cancelled' AND seq=48),
        (SELECT count(*) FROM delivery_v2_events WHERE project_id=$1) FROM delivery_v2_plan_items WHERE project_id=$1`, run.ID).Scan(&writes, &failed, &skipped, &events)
	if err != nil || writes != 1 || failed != n-1 || skipped != 1 || events != 0 {
		t.Fatalf("writes=%d failed=%d cancelled=%d events=%d err=%v", writes, failed, skipped, events, err)
	}
}
