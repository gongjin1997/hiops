package workflow_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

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
	exec(`INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc) VALUES($1,$1,'frozen','fixture')`)
	exec(`UPDATE delivery_v2_projects SET param_snapshot_id=id WHERE id=$1`)
	exec(`UPDATE delivery_v2_plan_items SET to_version='v2',to_version_id='two',template_ref='script',template_version='2',artifact_digest='digest',spec='{"key":"value"}' WHERE project_id=$1`)
	exec(`UPDATE exec_targets SET status='succeeded',finished_at=started_at+interval '1.234 seconds' WHERE run_id=$1`)
	exec(`INSERT INTO delivery_live_inventory(env_id,service_name,target_key,version,version_id,managed_files,expected_process)
 SELECT env_id,service_name,target_key,'v1','one','{"a":"b"}','svc' FROM delivery_v2_plan_items WHERE project_id=$1 ON CONFLICT DO NOTHING`)
	run, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, id)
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
	svc := h.Server.WorkflowService()
	sync := func() error { return svc.SyncExecution(ctx, h.EnvID, run.SourceRef) }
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
	stopped := errors.New("inventory hook stopped the transaction")
	ledger := h.Server.SiteService()
	ledger.OnBeforeRecordInventoryTx = func(_ context.Context, _ *sql.Tx, entry site.LiveInventoryEntry) error {
		if entry.TargetKey == "node-49" {
			return stopped
		}
		return nil
	}
	err := sync()
	ledger.OnBeforeRecordInventoryTx = nil
	if !errors.Is(err, stopped) {
		t.Fatalf("hook not invoked: %v", err)
	}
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
 AND previous_version_id='one' AND param_snapshot_digest='frozen' AND running_spec='{"key":"value"}' AND managed_files='{"a":"b"}'`, run.ID).Scan(&batches, &updates, &valid); err != nil || batches != 1 || updates != 64 || valid != 64 {
		t.Fatalf("batches=%d updates=%d valid=%d err=%v", batches, updates, valid, err)
	}
}
