package workflow_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func trackReceiptWrites(t *testing.T, db *sql.DB) {
	t.Helper()
	planExec(t, db, `CREATE TABLE receipt_writes(name text, n int, issued timestamptz DEFAULT statement_timestamp());
 CREATE FUNCTION count_receipt_writes() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO receipt_writes(name,n) SELECT TG_TABLE_NAME,count(*) FROM changed; RETURN NULL; END $$;
 CREATE TRIGGER plan_update AFTER UPDATE ON delivery_v2_plan_items REFERENCING NEW TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION count_receipt_writes();
 CREATE TRIGGER inventory_update AFTER UPDATE ON delivery_live_inventory REFERENCING NEW TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION count_receipt_writes();
 CREATE TRIGGER item_event AFTER INSERT ON delivery_v2_events REFERENCING NEW TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION count_receipt_writes()`)
}

func TestDeliveryReceiptBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	svc := h.Server.Workflows
	run, all := completedReceipts(t, h, 100)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='cancelled' WHERE seq=100;
 UPDATE delivery_v2_plan_items SET action='check' WHERE seq=7;`)
	trackReceiptWrites(t, h.DB)
	var items []execution.TerminalTarget
	var order []string
	// Exercise dispatch ordering independently of plan sequence.
	slices.Reverse(all)
	for _, it := range all {
		tgt := it.Target
		switch tgt.TargetKey {
		case "node-3":
			tgt.Status, tgt.ErrorMessage = "failed", "错误，\"重试\""
		case "node-4":
			tgt.Status = "succeeded_with_warnings"
		case "node-5":
			tgt.Status = "cancelled"
		case "node-6":
			tgt.Status = "skipped"
		case "node-96":
			tgt.RunID = "stale"
		case "node-97":
			tgt.StepID = "another"
		case "node-98":
			tgt.TargetKey = "unknown"
		case "node-99":
			continue
		}
		items = append(items, it)
		switch tgt.TargetKey {
		case "node-96", "node-97", "unknown", "node-100":
			continue
		}
		order = append(order, tgt.TargetKey)
	}
	items = append(items, items...)
	// The omitted row must never be fetched FOR UPDATE by these receipts.
	other, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback()
	if _, err := other.ExecContext(ctx, "SELECT id FROM delivery_v2_plan_items WHERE seq=99 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}

	apply := func(ctx context.Context, tx *sql.Tx) error {
		return svc.ApplyTargetResultsTx(ctx, tx, run, items)
	}
	for _, tc := range []struct{ table, op, cond string }{
		{"delivery_v2_plan_items", "UPDATE", "NEW.seq=41"},
		{"delivery_live_inventory", "UPDATE", "NEW.target_key='node-41'"},
		{"delivery_v2_events", "INSERT", "NEW.payload->>'targetKey'='node-41'"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			limit, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			tx, err := h.DB.BeginTx(limit, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(limit, `CREATE FUNCTION omit_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER omit_receipt BEFORE `+tc.op+" ON "+tc.table+" FOR EACH ROW WHEN ("+tc.cond+") EXECUTE FUNCTION omit_receipt()"); err != nil {
				t.Fatal(err)
			}
			if err := apply(limit, tx); err == nil || limit.Err() != nil {
				t.Fatalf("missing %s write: %v", tc.table, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			var changes int
			if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM delivery_v2_plan_items WHERE execution_status NOT IN ('pending','cancelled'))+
 (SELECT count(*) FROM delivery_live_inventory WHERE version='v2')+(SELECT count(*) FROM delivery_v2_events)`).Scan(&changes); err != nil || changes != 0 {
				t.Fatalf("partial changes=%d err=%v", changes, err)
			}
		})
	}
	limit, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tx, err := h.DB.BeginTx(limit, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for range 2 {
		if err := apply(limit, tx); err != nil {
			t.Fatal(err)
		}
	}
	var statements, writes, plans, inventory, failures int
	var events pq.StringArray
	if err := tx.QueryRowContext(limit, `SELECT (SELECT count(*) FROM receipt_writes),(SELECT coalesce(sum(n),0) FROM receipt_writes),
 (SELECT count(*) FROM delivery_v2_plan_items WHERE seq<=95 AND duration_ms=1234 AND execution_status<>'pending'),
 (SELECT count(*) FROM delivery_live_inventory WHERE version='v2' AND version_id='two' AND previous_version='v1' AND previous_version_id='one'
 AND running_spec='{"key":"value"}' AND template_ref='script' AND template_version='2'
 AND param_snapshot_digest='frozen' AND last_execution_id=$1),
 (SELECT count(*) FROM delivery_v2_events WHERE payload->>'error'='错误，"重试"' AND status='failed'),
 (SELECT array_agg(payload->>'targetKey' ORDER BY seq) FROM delivery_v2_events WHERE project_id=$1 AND event_type='item.updated')`, run.ID).Scan(&statements, &writes, &plans, &inventory, &failures, &events); err != nil {
		t.Fatal(err)
	}
	if statements != 3 || writes != 95+91+95 || plans != 95 || inventory != 91 || failures != 1 || !slices.Equal(events, order) {
		t.Fatalf("statements=%d writes=%d plans=%d inventory=%d failed=%d events=%d ordered=%v", statements, writes, plans, inventory, failures, len(events), slices.Equal(events, order))
	}
	// All data-modifying CTEs in a client command share statement_timestamp().
	var commands int
	if err := tx.QueryRowContext(limit, `SELECT count(DISTINCT issued) FROM receipt_writes
 WHERE name IN ('delivery_v2_plan_items','delivery_v2_events')`).Scan(&commands); err != nil || commands != 1 {
		t.Fatalf("plan and event writes required %d commands: %v", commands, err)
	}
}

func TestDeliveryReceiptSinglePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	svc := h.Server.Workflows
	run, items := completedReceipts(t, h, 1)
	for _, tc := range []struct{ table, op string }{
		{"delivery_v2_plan_items", "UPDATE"}, {"delivery_live_inventory", "UPDATE"}, {"delivery_v2_events", "INSERT"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			defer testkit.SkipWrite(t, h.DB, tc.op, tc.table)()
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := svc.ApplyTargetResultsTx(ctx, tx, run, items); err == nil {
				t.Fatal("suppressed receipt accepted")
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
		})
	}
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
	var matched bool
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*)=1 FROM delivery_v2_plan_items WHERE execution_status='succeeded' AND duration_ms=1234 AND execution_id=$1)
 AND (SELECT count(*)=1 FROM delivery_live_inventory WHERE last_execution_id=$1 AND param_snapshot_digest='frozen'
   AND previous_version_id='one' AND version_id='two' AND running_spec='{"key":"value"}')
 AND (SELECT count(*)=1 AND bool_and(status='succeeded' AND payload->>'targetKey'='node-1'
   AND payload->>'planItemId'=$1||'-1' AND payload->>'status'=status) FROM delivery_v2_events WHERE project_id=$1)`, run.ID).Scan(&matched); err != nil || !matched {
		t.Fatalf("receipt, replay or rollback mismatch: matched=%t err=%v", matched, err)
	}
}

func BenchmarkDeliveryReceiptsPostgres(b *testing.B) {
	h := sampleproduct.NewClusterHarness(b, 0)
	svc := h.Server.Workflows
	ctx := b.Context()
	for _, n := range []int{1, 100, 1000} {
		run, items := completedReceipts(b, h, n)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				tx, err := h.DB.BeginTx(ctx, nil)
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				err = svc.ApplyTargetResultsTx(ctx, tx, run, items)
				b.StopTimer()
				if err != nil {
					_ = tx.Rollback()
					b.Fatal(err)
				}
				var got int
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id=$1 AND param_snapshot_digest='frozen'`, run.ID).Scan(&got); err != nil || got != n {
					_ = tx.Rollback()
					b.Fatalf("inventory=%d err=%v", got, err)
				}
				if err := tx.Rollback(); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}

// A staging failure owns the plan item even if the next callback is a
// cancellation for the script that could no longer run.

// A transfer belongs to the script that directly depends on it. Merely
// sharing the run, service name and host does not make it that script's input.
func TestDeliveryTransferDependencyPostgres(t *testing.T) {
	for _, service := range []string{"svc", "svc:api"} {
		t.Run(service, func(t *testing.T) {
			h := sampleproduct.NewClusterHarness(t, 0)
			ctx := t.Context()
			svc := h.Server.Workflows
			id := seedSyncBatch(t, h, 5)
			planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET service_name=$1,to_version_id='two',execution_status='running'", service)
			planExec(t, h.DB, `UPDATE exec_steps SET step_key='svc:'||$1||':install:two',
depends_on=jsonb_build_array('artsvc:svc:'||$1||':install:two:bundle:code','artsvc:svc:'||$1||':install:two:extra')`, service)
			planExec(t, h.DB, `INSERT INTO exec_steps(id,run_id,step_key,executor_type,position,status)
SELECT 'stage-'||n, $2, 'artsvc:svc:'||$1||':'||suffix, 'sendArtifact', n, 'failed' FROM (VALUES
(1,'install:one:bundle:code'), (2,'remove:two:bundle:code'), (3,'install:two:bundle:code'),
(4,'install:two:unused'),(5,'install:two:extra')) t(n,suffix)`, service, id)
			planExec(t, h.DB, `INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,service_name,status,error_message,started_at,finished_at)
 SELECT 'art-'||n,$1,'stage-'||n,'host','node-'||n,$2,'failed','failed-'||n,'2026-02-01 12:00:00Z','2026-02-01 12:00:03Z'
 FROM generate_series(1,5) n`, id, service)
			planExec(t, h.DB, `UPDATE exec_targets SET service_name=$1 WHERE run_id=$2 AND step_id=$2`, service, id)
			run, err := h.Server.Execution.GetRun(ctx, h.EnvID, id)
			if err != nil {
				t.Fatal(err)
			}
			var receipts []execution.TerminalTarget
			for i := range run.Steps {
				st := &run.Steps[i]
				if st.ExecutorType == "sendArtifact" {
					receipts = append(receipts, execution.TerminalTarget{Step: st, Target: &st.Targets[0]})
				}
			}
			if len(receipts) != 5 {
				t.Fatal("missing staging targets")
			}
			check := func(path string, q interface {
				QueryRowContext(context.Context, string, ...any) *sql.Row
			}) {
				t.Helper()
				var got string
				var timed int
				err := q.QueryRowContext(ctx, `SELECT string_agg(execution_status||':'||last_error,',' ORDER BY seq),
 count(*) FILTER(WHERE duration_ms=3000 AND finished_at-started_at=interval '3 seconds')
 FROM delivery_v2_plan_items WHERE project_id=$1`, id).Scan(&got, &timed)
				if err != nil || timed != 2 || got != "running:,running:,failed:failed-3,running:,failed:failed-5" {
					t.Errorf("%s attributed transfer failures to %q, timed=%d err=%v", path, got, timed, err)
				}
			}
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := svc.ApplyTargetResultsTx(ctx, tx, run, receipts); err != nil {
				t.Fatal(err)
			}
			check("callback", tx)
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := svc.SyncExecution(ctx, h.EnvID, id); err != nil {
				t.Fatal(err)
			}
			check("poll", h.DB)
		})
	}
}

func TestDeliveryTransferFailureBatchPostgres(t *testing.T) {
	const n = 48
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	svc := h.Server.Workflows
	run, targets := completedReceipts(t, h, n)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='cancelled' WHERE seq=48;
 CREATE TABLE transfer_writes(n int);
 CREATE FUNCTION count_transfers() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO transfer_writes SELECT count(*) FROM changed; RETURN NULL; END $$;
 CREATE TRIGGER count_transfers AFTER UPDATE ON delivery_v2_plan_items REFERENCING NEW TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION count_transfers();
 CREATE FUNCTION omit_transfer() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER omit_transfer BEFORE UPDATE ON delivery_v2_plan_items FOR EACH ROW WHEN (NEW.seq=42 AND NEW.execution_status='failed') EXECUTE FUNCTION omit_transfer()`)
	planExec(t, h.DB, `UPDATE exec_steps SET depends_on='["artsvc:svc:svc:install:two:bundle"]' WHERE run_id=$1`, run.ID)
	planExec(t, h.DB, `INSERT INTO exec_steps(id,run_id,step_key,executor_type,status)
 VALUES ('stage',$1,'artsvc:svc:svc:install:two:bundle','sendArtifact','failed')`, run.ID)
	var staging []execution.TerminalTarget
	for i, it := range targets {
		step := execution.Step{ID: "stage", RunID: run.ID, StepKey: "artsvc:svc:svc:install:two:bundle", ExecutorType: "sendArtifact"}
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

// A successful install consumes the frozen digest. Failures, pure checks,
// stale bindings and absent targets must not depend on that snapshot.
func TestDeliveryReceiptOneBindingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.Workflows, t.Context()
	run, items := completedReceipts(t, h, 2)
	for _, name := range []string{"install", "failed", "check", "finished", "stale", "missing", "ambiguous"} {
		t.Run(name, func(t *testing.T) {
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := tx.ExecContext(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			tgt := *items[0].Target
			state := "pending"
			wantEvent := 0
			switch name {
			case "install":
				state = "succeeded"
				wantEvent = 1
			case "failed", "check":
				exec("UPDATE delivery_v2_projects SET param_snapshot_id='missing' WHERE id=$1", run.ID)
				if name == "failed" {
					tgt.Status = execution.StatusFailed
					tgt.ErrorMessage = "下发失败"
				} else {
					exec("UPDATE delivery_v2_plan_items SET action='check' WHERE target_key=$1", tgt.TargetKey)
				}
				state = tgt.Status
				wantEvent = 1
			case "stale":
				exec("UPDATE delivery_v2_projects SET execution_run_id='stale' WHERE id=$1", run.ID)
			case "missing":
				tgt.TargetKey = "absent"
			case "finished":
				exec("UPDATE delivery_v2_projects SET status='accepted' WHERE id=$1", run.ID)
			case "ambiguous":
				exec(`INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,execution_id,execution_step_id)
 SELECT 'copy',project_id,environment_id,'other',target_key,action,execution_id,execution_step_id
 FROM delivery_v2_plan_items WHERE target_key=$1`, tgt.TargetKey)
			}
			err = svc.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{{Step: items[0].Step, Target: &tgt}})
			if name == "ambiguous" {
				if err == nil {
					t.Fatal("ambiguous target changed multiple services")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var got string
			var events, inventory int
			err = tx.QueryRowContext(ctx, `SELECT execution_status,
 (SELECT count(*) FROM delivery_v2_events WHERE project_id=$1),
 (SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id=$1)
 FROM delivery_v2_plan_items WHERE project_id=$1 AND target_key=$2 AND service_name='svc'`, run.ID, items[0].Target.TargetKey).Scan(&got, &events, &inventory)
			wantInventory := 0
			if name == "install" {
				wantInventory = 1
			}
			if err != nil || got != state || events != wantEvent || inventory != wantInventory {
				t.Fatalf("state=%s events=%d inventory=%d err=%v", got, events, inventory, err)
			}
			// Observe the actual snapshot lock from another transaction.
			other, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Rollback()
			_, err = other.ExecContext(ctx, "SELECT id FROM delivery_v2_param_snapshots WHERE project_id=$1 FOR UPDATE NOWAIT", run.ID)
			var pgErr *pq.Error
			if name == "install" {
				if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
					t.Fatalf("frozen digest unlocked: %v", err)
				}
			} else if err != nil {
				t.Fatalf("unneeded snapshot lock: %v", err)
			}
		})
	}
}
