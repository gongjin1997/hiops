package workflow_test

import (
	"context"
	"testing"
	"time"

	"hiops/internal/delivery/workflow"
	"hiops/internal/scheduler"
	"hiops/internal/testkit/sampleproduct"
)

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
