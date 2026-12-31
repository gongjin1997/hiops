package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/scheduler"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func seedSyncBatch(t testing.TB, h *sampleproduct.ClusterHarness, n int) string {
	t.Helper()
	id := fmt.Sprint("sync-", n)
	exec := func(query string, args ...any) { t.Helper(); planExec(t, h.DB, query, args...) }
	exec(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES ($1,$2,'delivery_plan',$1,'running')`, id, h.EnvID)
	exec(`INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES ($1,$1,'install','script','running')`, id)
	exec(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,execution_run_id)
           VALUES ($1,$2,$1,'sample','deploy','running','deploy_run',$1)`, id, h.EnvID)
	exec(`INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,seq,service_name,target_key,action,execution_id,execution_step_id)
           SELECT $1||'-'||n,$1,$2,n,'svc','node-'||n,'install',$1,$1 FROM generate_series(1,$3::int)n`, id, h.EnvID, n)
	exec(`INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,service_name,status,attempt_count,started_at)
           SELECT id,$1,$1,'host',target_key,service_name,'running',1,'2026-02-01T12:00:00.123456Z' FROM delivery_v2_plan_items WHERE project_id=$1`, id)
	exec(`INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status)
           SELECT id,$1,$1,id,1,'running' FROM exec_targets WHERE run_id=$1`, id)
	return id
}

func TestCanceledDeliverySyncWritePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id := seedSyncBatch(t, h, 1)
	testkit.CheckCanceledWrite(t, h.DB, h.Server.Handler(nil), h.AdminCookie,
		"/api/v1/environments/"+h.EnvID+"/delivery/projects/"+id,
		"LOCK TABLE delivery_v2_plan_items IN SHARE MODE")
}

func TestDeliverySyncBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.Workflows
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
	svc := h.Server.Workflows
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

// Prepare a rolling step with an existing previous inventory version. The
// callback below receives a real run snapshot read by the execution service.
func completedReceipts(t testing.TB, h *sampleproduct.ClusterHarness, n int) (execution.Run, []execution.TerminalTarget) {
	t.Helper()
	id := seedSyncBatch(t, h, n)
	exec := func(query string) {
		t.Helper()
		if _, err := h.DB.ExecContext(t.Context(), query, id); err != nil {
			t.Fatal(err)
		}
	}
	h.BindReceiptSnapshot(id)
	exec(`UPDATE delivery_v2_plan_items SET to_version='v2',to_version_id='two',template_ref='script',template_version='2',artifact_digest='digest',spec='{"key":"value"}' WHERE project_id=$1`)
	exec(`UPDATE exec_targets SET status='succeeded',finished_at=started_at+interval '1.234 seconds' WHERE run_id=$1`)
	exec(`INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,product,version,version_id)
 SELECT i.environment_id,i.service_name,i.target_key,p.product,'v1','one'
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id WHERE p.id=$1 ON CONFLICT DO NOTHING`)
	run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, id)
	if err != nil || len(run.Steps) != 1 || len(run.Steps[0].Targets) != n {
		t.Fatalf("fixture n=%d: %v", n, err)
	}
	step := &run.Steps[0]
	items := make([]execution.TerminalTarget, n)
	for i := range items {
		items[i] = execution.TerminalTarget{Step: step, Target: &step.Targets[i]}
	}
	return run, items
}

func TestDeliverySyncInventoryBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	run, _ := completedReceipts(t, h, 64)
	svc := h.Server.Workflows
	sync := func() error { return svc.SyncExecution(ctx, h.EnvID, run.SourceRef) }
	planExec(t, h.DB, "UPDATE delivery_v2_projects SET param_snapshot_id='' WHERE id=$1", run.ID)
	if err := sync(); err == nil {
		t.Fatal("accepted installs without a parameter snapshot")
	}
	planExec(t, h.DB, "UPDATE delivery_v2_projects SET param_snapshot_id=id WHERE id=$1", run.ID)
	planExec(t, h.DB, `CREATE TABLE inventory_batches(n int);
 CREATE FUNCTION count_ledger() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO inventory_batches SELECT count(*) FROM changed; RETURN NULL; END $$;
 CREATE TRIGGER count_ledger AFTER UPDATE ON delivery_live_inventory REFERENCING NEW TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION count_ledger();
 CREATE FUNCTION omit_ledger() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER omit_ledger BEFORE UPDATE ON delivery_live_inventory FOR EACH ROW
 WHEN (NEW.target_key='node-50') EXECUTE FUNCTION omit_ledger()`)
	if err := sync(); err == nil {
		t.Fatal("suppressed inventory update accepted")
	}
	planExec(t, h.DB, "DROP TRIGGER omit_ledger ON delivery_live_inventory")
	planExec(t, h.DB, `ALTER TABLE delivery_live_inventory ADD CONSTRAINT reject_node CHECK (target_key<>'node-49' OR version<>'v2')`)
	var pgErr *pq.Error
	if err := sync(); !errors.As(err, &pgErr) || pgErr.Constraint != "reject_node" {
		t.Fatalf("expected node-49 constraint failure: %v", err)
	}
	planExec(t, h.DB, "ALTER TABLE delivery_live_inventory DROP CONSTRAINT reject_node")
	var changed int
	if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM inventory_batches) +
 (SELECT count(*) FROM delivery_v2_plan_items WHERE execution_status<>'pending')+
 (SELECT count(*) FROM delivery_live_inventory WHERE version<>'v1')`).Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("partial updates=%d err=%v", changed, err)
	}
	for range 2 {
		if err := sync(); err != nil {
			t.Fatal(err)
		}
	}
	var batches, updates, valid int
	if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM inventory_batches),
 (SELECT coalesce(sum(n),0) FROM inventory_batches),
 count(*) FROM delivery_live_inventory WHERE last_execution_id=$1 AND version='v2' AND version_id='two' AND previous_version='v1'
 AND previous_version_id='one' AND param_snapshot_digest='frozen' AND running_spec='{"key":"value"}'`, run.ID).Scan(&batches, &updates, &valid); err != nil || batches != 1 || updates != 64 || valid != 64 {
		t.Fatalf("batches=%d updates=%d valid=%d err=%v", batches, updates, valid, err)
	}
}

// A safety-net poll over projects waiting for an external result is a
// single pass. Unchanged work must neither refresh the project timestamp
// nor trigger another round in the same poll.
func TestDeliveryPollerIdlePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE sync_probe(project_id text);
 CREATE FUNCTION track_sync() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO sync_probe VALUES (NEW.id); RETURN NEW; END $$;
 CREATE TRIGGER track_projects AFTER UPDATE ON delivery_v2_projects FOR EACH ROW EXECUTE FUNCTION track_sync()`)
	insert := func(start, end int) {
		t.Helper()
		exec(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,status)
    SELECT 'run-'||n,$1,'delivery_plan','project-'||lpad(n::text,3,'0'),'running'
    FROM generate_series($2::int,$3::int) n`, h.EnvID, start, end)
		exec(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,execution_run_id,updated_at)
    SELECT source_ref,environment_id,source_ref,'sample','deploy','running','deploy_run',id,'2025-01-01'::timestamptz
    FROM exec_runs WHERE environment_id=$1 AND source_ref<>'' ON CONFLICT DO NOTHING`, h.EnvID)
	}
	insert(1, 1)
	r := scheduler.NewRunner(h.DB)
	svc := h.Server.Workflows
	if err := svc.RegisterScheduledTasks(r); err != nil {
		t.Fatal(err)
	}
	ran, err := r.ProcessKindOnceForTest(ctx, workflow.KindDeliverySync)
	if err != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, err)
	}
	var writes, queued int
	if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM sync_probe),
  (SELECT count(*) FROM scheduler_tasks WHERE kind=$1 AND environment_id=$2 AND state='queued')`, workflow.KindDeliverySync, h.EnvID).Scan(&writes, &queued); err != nil {
		t.Fatal(err)
	}
	if writes != 0 || queued != 0 {
		t.Errorf("one idle project: %d writes and %d extra queued polls", writes, queued)
	}
	exec(`UPDATE delivery_v2_projects SET updated_at='2024-01-01' WHERE id='project-001'; TRUNCATE sync_probe`)
	// Project 65 is ready for a transition even while the first page is
	// waiting on other writers. Releasing the lock must not be necessary.
	insert(2, 67)
	// 工程保存了执行编号并不能证明归属，执行也必须指回这个工程。
	exec(`INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,execution_status,check_status)
 VALUES('ready','project-065',$1,'api','host-65','install','succeeded','pending')`, h.EnvID)
	exec(`UPDATE exec_runs SET status='succeeded' ,source_ref=CASE id
  WHEN 'run-66' THEN '' WHEN 'run-67' THEN 'project-065' ELSE source_ref END
  WHERE id IN ('run-65','run-66','run-67')`)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT id FROM delivery_v2_projects WHERE id='project-001' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := svc.SyncActiveProjects(limited, h.EnvID); err != nil {
		t.Fatalf("blocked project stalled poll: %v", err)
	}
	var unrelated int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_projects WHERE id IN ('project-066','project-067') AND status='running'`).Scan(&unrelated); err != nil || unrelated != 2 {
		t.Fatalf("来源未填写或不属于本工程的执行改变了工程状态，仍在运行 %d 条，错误 %v", unrelated, err)
	}
	var status string
	if err := h.DB.QueryRowContext(ctx, `SELECT status,(SELECT count(*) FROM sync_probe) FROM delivery_v2_projects WHERE id='project-065'`).Scan(&status, &writes); err != nil || status != workflow.StatusPendingVerification || writes != 1 {
		t.Fatalf("last page status=%s writes=%d err=%v", status, writes, err)
	}
}
