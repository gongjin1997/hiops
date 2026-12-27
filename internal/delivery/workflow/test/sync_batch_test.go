package workflow_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"hiops/internal/testkit/sampleproduct"
)

func seedSyncBatch(t testing.TB, h *sampleproduct.ClusterHarness, n int) string {
	t.Helper()
	ctx := t.Context()
	id := fmt.Sprint("sync-", n)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO exec_runs(id,env_id,kind,source_ref,status) VALUES ($1,$2,'delivery_plan',$1,'running')`, id, h.EnvID)
	exec(`INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES ($1,$1,'install','script','running')`, id)
	exec(`INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step,execution_run_id)
           VALUES ($1,$2,$1,'sample','deploy','running','deploy_run',$1)`, id, h.EnvID)
	exec(`INSERT INTO delivery_v2_plan_items(id,project_id,env_id,seq,service_name,target_key,action,execution_id,execution_step_id)
           SELECT $1||'-'||n,$1,$2,n,'svc','node-'||n,'install',$1,$1 FROM generate_series(1,$3::int)n`, id, h.EnvID, n)
	exec(`INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status,attempt_count,started_at)
           SELECT id,$1,$1,'host',target_key,'running',1,'2026-02-01T12:00:00.123456Z' FROM delivery_v2_plan_items WHERE project_id=$1`, id)
	exec(`INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status)
           SELECT id,$1,$1,id,1,'running' FROM exec_targets WHERE run_id=$1`, id)
	return id
}

func TestDeliverySyncBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.WorkflowService()
	ctx := t.Context()
	id := seedSyncBatch(t, h, 100)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='running' WHERE seq=1;
        UPDATE delivery_v2_plan_items SET execution_status='cancelled' WHERE seq=2;
        UPDATE exec_targets SET started_at=NULL WHERE target_key='node-3';
        UPDATE exec_targets SET status='failed',finished_at=started_at+interval '1.234 seconds',error_message='first, "message"' WHERE target_key='node-4';
        CREATE TABLE sync_batches(changed int);
        CREATE FUNCTION track_item_batch() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN INSERT INTO sync_batches SELECT count(*) FROM changed; RETURN NULL; END $$;
        CREATE TRIGGER track_items AFTER UPDATE ON delivery_v2_plan_items REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION track_item_batch();
        CREATE FUNCTION miss_item() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.seq=99 THEN RETURN NULL; END IF; RETURN NEW; END $$;
        CREATE TRIGGER miss_update BEFORE UPDATE ON delivery_v2_plan_items FOR EACH ROW EXECUTE FUNCTION miss_item()`)
	if err := svc.SyncExecution(ctx, h.EnvID, id); err == nil {
		t.Fatal("accepted partial item updates")
	}
	var pending int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_plan_items WHERE execution_status='pending'`).Scan(&pending); err != nil || pending != 98 {
		t.Fatalf("rollback: pending=%d err=%v", pending, err)
	}
	planExec(t, h.DB, "DROP TRIGGER miss_update ON delivery_v2_plan_items")
	for range 2 {
		if err := svc.SyncExecution(ctx, h.EnvID, id); err != nil {
			t.Fatal(err)
		}
	}
	var batches, changed, valid int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(changed),0) FROM sync_batches`).Scan(&batches, &changed); err != nil || batches != 1 || changed != 99 {
		t.Errorf("expected one batch of 99 changes; got %d statements and %d rows (err=%v)", batches, changed, err)
	}
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_plan_items i JOIN exec_targets t ON t.id=i.id
      WHERE (i.seq=2 AND i.execution_status='cancelled' AND i.started_at IS NULL) OR
        (i.seq<>2 AND i.execution_status=t.status AND i.last_error=t.error_message
        AND i.started_at IS NOT DISTINCT FROM t.started_at AND i.finished_at IS NOT DISTINCT FROM t.finished_at
        AND i.duration_ms=CASE WHEN i.seq=4 THEN 1234 ELSE 0 END)`).Scan(&valid); err != nil || valid != 100 {
		t.Errorf("aligned rows=%d err=%v", valid, err)
	}

	// A terminal item can be held for an independent operation. It is
	// immutable to this poll and must not block the remaining targets.
	writer, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, "SELECT id FROM delivery_v2_plan_items WHERE project_id=$1 AND seq=2 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	planExec(t, h.DB, "UPDATE exec_targets SET status='unconfirmed' WHERE target_key='node-5'")
	limit, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := svc.SyncExecution(limit, h.EnvID, id); err != nil {
		t.Fatalf("stalled behind a terminal item: %v", err)
	}
	var state string
	if err := h.DB.QueryRowContext(ctx, "SELECT execution_status FROM delivery_v2_plan_items WHERE project_id=$1 AND seq=5", id).Scan(&state); err != nil || state != "unconfirmed" {
		t.Fatalf("remaining target=%s err=%v", state, err)
	}

}

func BenchmarkDeliverySyncPostgres(b *testing.B) {
	h := sampleproduct.NewClusterHarness(b, 0)
	svc := h.Server.WorkflowService()
	ctx := b.Context()
	for _, n := range []int{1, 100, 1000} {
		id := seedSyncBatch(b, h, n)
		for _, mode := range []string{"progress", "idle", "detail"} {
			b.Run(fmt.Sprintf("%s%d", mode, n), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if mode == "progress" {
						b.StopTimer()
						if _, err := h.DB.ExecContext(ctx, "UPDATE delivery_v2_plan_items SET execution_status='pending',started_at=NULL WHERE project_id=$1", id); err != nil {
							b.Fatal(err)
						}
						b.StartTimer()
					}
					if mode == "detail" {
						p, err := svc.GetProject(ctx, h.EnvID, id)
						if err != nil || len(p.PlanItems) != n || len(p.PlanItems[n-1].Attempts) != 1 {
							b.Fatalf("details: rows=%d err=%v", len(p.PlanItems), err)
						}
					} else if err := svc.SyncExecution(ctx, h.EnvID, id); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
