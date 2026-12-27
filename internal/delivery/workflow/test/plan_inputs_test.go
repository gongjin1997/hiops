package workflow_test

import (
	"context"
	"testing"
	"time"

	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

func TestPlanHostInputProjectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	pv := snapshotVersion(t, h, "3.2.1", map[string]string{"web": `{"amVersion":"current"}`}, false)
	path, _ := snapshotPlan(t, h, pv)
	var p workflow.Project
	h.API("GET", path, nil, 200, &p)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	type result struct {
		plan workflow.DeliveryPlan
		err  error
	}
	makePlan := func(ctx context.Context) result {
		plan, err := h.Server.WorkflowService().GeneratePlan(ctx, h.EnvID, p.ID, nil, p.CreatedBy, "admin", "user")
		return result{plan, err}
	}
	// Block the second read. The transaction reading the bindings must
	// still own the inventory snapshot while the binding is being edited.
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE delivery_site_service_bindings IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan result, 1)
	go func() { done <- makePlan(ctx) }()
	waitForLockWaiterOnTable(t, h.DB, "delivery_site_service_bindings", 10*time.Second)
	var same bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT FROM pg_locks b JOIN pg_locks i ON i.pid=b.pid
 WHERE b.relation='delivery_site_service_bindings'::regclass AND NOT b.granted
 AND i.relation='delivery_live_inventory'::regclass AND i.granted)`).Scan(&same); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_site_service_bindings SET hosts='["next-host"]'
 WHERE env_id=$1 AND product=$2 AND service_name='web'`, h.EnvID, p.Product); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	first := <-done
	if !same || first.err != nil || len(first.plan.Items) != 1 || first.plan.Items[0].TargetKey != "synthetic-host" {
		t.Errorf("plan mixed inventory and binding reads: same transaction=%t, err=%v", same, first.err)
	}

	// No container is being rendered. A certificate edit or an unavailable
	// parameter view should not block this host-only planning operation.
	short, stop := context.WithTimeout(ctx, 6*time.Second)
	defer stop()
	lock, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, "LOCK TABLE delivery_site_certificates,delivery_site_param_values IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	next := makePlan(short)
	if next.err != nil || len(next.plan.Items) != 1 || next.plan.Items[0].TargetKey != "next-host" {
		t.Fatalf("host plan did not use updated binding independently of the editor: %v", next.err)
	}
}
