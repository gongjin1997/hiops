package workflow_test

import (
	"context"
	"testing"
	"time"

	"hiops/internal/delivery/workflow"
)

// Freeze a reader after the project header and publish a replan while it
// waits. Either snapshot is usable; a header from one with the other's
// targets or waivers could offer an action against the wrong attempt.
func TestDeliveryProjectSnapshotPostgres(t *testing.T) {
	h, _, _ := callbackFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	svc := h.Server.WorkflowService()
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='failed',plan_digest='old' WHERE id='p';
    UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE id='i'`)
	writer, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, `LOCK TABLE delivery_v2_plan_items IN ACCESS EXCLUSIVE MODE;
        UPDATE delivery_v2_projects SET status='planned',execution_run_id='',plan_digest='new' WHERE id='p';
        UPDATE delivery_v2_plan_items SET execution_status='pending',execution_id='',execution_step_id='' WHERE id='i'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		p   workflow.Project
		err error
	}
	done := make(chan result, 1)
	go func() {
		p, err := svc.GetProject(ctx, h.EnvID, "p")
		done <- result{p, err}
	}()
	waitForLockWaiterOnTable(t, h.DB, "delivery_v2_plan_items", 8*time.Second)
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	check := func(p workflow.Project, err error, digest, status, item, run string) {
		t.Helper()
		if err != nil || len(p.PlanItems) != 1 {
			t.Fatalf("items=%d err=%v", len(p.PlanItems), err)
		}
		it := p.PlanItems[0]
		if p.Status != status || p.PlanDigest != digest || it.ExecutionStatus != item || it.ExecutionID != run || p.ExecutionRunID != run {
			t.Errorf("header=%s/%s/%s item=%s/%s want %s/%s/%s/%s", p.PlanDigest, p.Status, p.ExecutionRunID, it.ExecutionID, it.ExecutionStatus, digest, status, run, item)
		}
	}
	before := <-done
	check(before.p, before.err, "old", "failed", "failed", "r")
	after, err := svc.GetProject(ctx, h.EnvID, "p")
	check(after, err, "new", "planned", "pending", "")
}
