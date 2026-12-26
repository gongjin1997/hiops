package flow_test

import (
	"context"
	"sync/atomic"
	"testing"

	"hiops/internal/flow"
	"hiops/internal/scheduler"
	"hiops/internal/testkit"
)

// R-15: a running flow is re-enqueued every second under one dedupe key. Only
// its latest finished reconcile row stays, so the table no longer grows by one
// row per flow per second.
func TestFlowReconcileKeepsOnlyLatestDoneRowPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(scheduler.Schema + `
CREATE TABLE flow_runs (project_id text NOT NULL, id text NOT NULL, state text NOT NULL);
INSERT INTO flow_runs VALUES ('main', 'run-1', 'running'), ('main', 'run-2', 'cancelling'), ('main', 'run-3', 'succeeded');`); err != nil {
		t.Fatal(err)
	}
	var advanced atomic.Int32
	r := scheduler.NewRunner(db, "r15")
	if err := flow.RegisterScheduledTasks(r, flow.ScheduledTasksDeps{
		ControlDB:          db,
		ExecuteDueSchedule: nil,
		AdvanceFlow: func(context.Context, string, string) error {
			advanced.Add(1)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if n, err := r.DrainKindForTest(t.Context(), flow.KindFlowReconcile, 10); err != nil || n != 2 {
			t.Fatalf("round %d drained %d err=%v, want the two active runs", i, n, err)
		}
	}
	if advanced.Load() != 8 {
		t.Fatalf("advanced %d times, want 8", advanced.Load())
	}
	var done, total int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE state='done'), count(*) FROM scheduler_tasks WHERE kind=$1`, flow.KindFlowReconcile).Scan(&done, &total); err != nil {
		t.Fatal(err)
	}
	if done != 2 || total != 2 {
		t.Fatalf("kept done=%d total=%d rows, want one latest row per active run", done, total)
	}
}
