package workflow_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func verificationReceipts(t testing.TB, h *sampleproduct.ClusterHarness, n, checks int) (execution.Run, []execution.TerminalTarget) {
	t.Helper()
	ctx := t.Context()
	id := fmt.Sprintf("checks-%d", n)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES($1,$2,'delivery_verify',$1,'succeeded')`, id, h.EnvID)
	exec(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,verify_run_id,param_snapshot_id)
 VALUES($1,$2,$1,'sample','deploy','verifying','verify',$1,$1)`, id, h.EnvID)
	exec(`INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,seq,service_name,target_key,action,to_version,to_version_id,execution_status,check_status,check_details)
 SELECT $1||'-'||n,$1,$2,n,'svc',$1||'-'||n,'check','v1','one','succeeded','running',jsonb_build_object('totalChecks',$4::int,'checks','[]'::jsonb) FROM generate_series(1,$3::int)n`, id, h.EnvID, n, checks)
	exec(`INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,product,version,version_id)
 SELECT environment_id,service_name,target_key,'sample',to_version,to_version_id FROM delivery_v2_plan_items WHERE project_id=$1`, id)
	exec(`INSERT INTO exec_steps(id,run_id,step_key,executor_type,position,status,input_json)
 SELECT $1||'-s'||j,$1,'verify:svc:'||j,'serviceCheck',j,'succeeded',jsonb_build_object(
 'envId',$3::text,'projectId',$1::text,'paramSnapshotId',$1::text,'product','sample','targetKind','host','serviceName','svc','targets',(SELECT jsonb_agg(target_key ORDER BY seq) FROM delivery_v2_plan_items WHERE project_id=$1),
 'check',jsonb_build_object('name','存活','kind','tcp','target','port-'||j),
 'checkIndex',j,'totalChecks',$2::int,'versionId','one','version','v1')
 FROM generate_series(0,$2::int-1)j`, id, checks, h.EnvID)
	exec(`INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,service_name,ordinal,status,attempt_count)
 SELECT s.id||'-'||p.seq,$1,s.id,p.target_kind,p.target_key,p.service_name,p.seq,'succeeded',1
 FROM exec_steps s JOIN delivery_v2_plan_items p ON p.project_id=s.run_id WHERE s.run_id=$1`, id)
	run, err := h.Server.Execution.GetRun(ctx, h.EnvID, id)
	if err != nil || len(run.Steps) != checks {
		t.Fatalf("fixture %s: %v", id, err)
	}
	items := make([]execution.TerminalTarget, 0, n*checks)
	for i := range run.Steps {
		step := &run.Steps[i]
		if len(step.Targets) != n {
			t.Fatalf("fixture %s: %d targets", id, len(step.Targets))
		}
		for j := range step.Targets {
			items = append(items, execution.TerminalTarget{Step: step, Target: &step.Targets[j]})
		}
	}
	return run, items
}

func BenchmarkDeliveryVerifyReceiptsPostgres(b *testing.B) {
	h := sampleproduct.NewClusterHarness(b, 0)
	svc, ctx := h.Server.Workflows, b.Context()
	for _, n := range []int{1, 100, 1000} {
		run, items := verificationReceipts(b, h, n, 1)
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
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_plan_items i
 JOIN delivery_live_inventory l USING (environment_id,service_name,target_key)
 WHERE i.project_id=$1 AND check_status='passed' AND last_check_status='passed'
 AND (SELECT count(*) FROM delivery_v2_events WHERE project_id=$1)=$2`, run.ID, n).Scan(&got); err != nil || got != n {
					_ = tx.Rollback()
					b.Fatalf("receipt count=%d err=%v", got, err)
				}
				if err := tx.Rollback(); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}

func TestDeliveryVerifyReceiptBatchPostgres(t *testing.T) {
	const n = 90
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.Workflows, t.Context()
	run, items := verificationReceipts(t, h, n, 2)
	// The inventory can be missing for a probe. A concurrent upgrade or a
	// different product in the same slot must not inherit these results.
	planExec(t, h.DB, `DELETE FROM delivery_live_inventory WHERE target_key='checks-90-1';
 UPDATE delivery_live_inventory SET version_id='new' WHERE target_key='checks-90-2';
 UPDATE delivery_live_inventory SET product='other' WHERE target_key='checks-90-3';
 UPDATE delivery_live_inventory SET version_id='',version='v2' WHERE target_key='checks-90-4';
 UPDATE delivery_live_inventory SET version_id='' WHERE target_key='checks-90-5';
 UPDATE delivery_live_inventory SET version='v2' WHERE target_key='checks-90-6';
 UPDATE delivery_live_inventory SET target_kind='container' WHERE target_key='checks-90-7'`)
	trackReceiptWrites(t, h.DB)
	slices.Reverse(items)
	items[0].Target.Status, items[0].Target.ErrorMessage = execution.StatusFailed, "端口异常，\"重试\""
	var order []string
	for _, it := range items {
		order = append(order, it.Target.TargetKey)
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
	var statements, writes, plans, inventory, failures int
	var events pq.StringArray
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM receipt_writes),
 (SELECT coalesce(sum(n),0) FROM receipt_writes),
 (SELECT count(*) FROM delivery_v2_plan_items WHERE project_id=$1
  AND check_status=CASE WHEN seq=90 THEN 'failed' ELSE 'passed' END
  AND jsonb_array_length(check_details->'checks')=2 AND check_details#>>'{checks,0,target}'='port-0'
  AND check_details#>>'{checks,1,target}'='port-1'),
 (SELECT count(*) FROM delivery_live_inventory WHERE last_check_at IS NOT NULL
  AND last_check_status=CASE WHEN target_key='checks-90-90' THEN 'failed' ELSE 'passed' END),
 (SELECT count(*) FROM delivery_v2_events WHERE payload->>'message'='端口异常，"重试"' AND status='failed'
  AND message='svc [checks-90-90] 检查 存活：端口异常，"重试"'),
 (SELECT array_agg(payload->>'targetKey' ORDER BY seq) FROM delivery_v2_events WHERE project_id=$1 AND event_type='item.updated'
  AND step_key='verify' AND status=payload->>'checkStatus' AND payload->>'planItemId'=payload->>'targetKey'
  AND payload->>'serviceName'='svc' AND payload->>'checkName'='存活')`, run.ID).Scan(&statements, &writes, &plans, &inventory, &failures, &events); err != nil {
		t.Fatal(err)
	}
	if statements != 3 || writes != 4*n-7 || plans != n || inventory != n-7 || failures != 1 || !slices.Equal(events, order) {
		t.Fatalf("statements=%d writes=%d plans=%d inventory=%d failures=%d events=%d ordered=%v", statements, writes, plans, inventory, failures, len(events), slices.Equal(events, order))
	}
}

func TestDeliveryVerifyReceiptWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.Workflows, t.Context()
	run, items := verificationReceipts(t, h, 6, 1)
	for _, tc := range []struct{ table, op string }{
		{"delivery_v2_plan_items", "UPDATE"}, {"delivery_live_inventory", "UPDATE"}, {"delivery_v2_events", "INSERT"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			defer testkit.SkipWrite(t, h.DB, tc.op, tc.table)()
			for _, n := range []int{1, len(items)} {
				tx, err := h.DB.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				err = svc.ApplyTargetResultsTx(ctx, tx, run, items[:n])
				if err == nil {
					t.Errorf("accepted %d receipts despite suppressed write", n)
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			if err := svc.SyncExecution(ctx, h.EnvID, run.ID); err == nil {
				t.Error("reconciliation ignored missing write")
			}
			var unchanged bool
			if err := h.DB.QueryRowContext(ctx, `SELECT status='verifying'
 AND NOT EXISTS (SELECT FROM delivery_v2_events WHERE project_id=$1)
 AND NOT EXISTS (SELECT FROM delivery_v2_plan_items WHERE project_id=$1 AND check_status<>'running')
 AND NOT EXISTS (SELECT FROM delivery_live_inventory WHERE last_check_at IS NOT NULL)
 FROM delivery_v2_projects WHERE id=$1`, run.ID).Scan(&unchanged); err != nil || !unchanged {
				t.Fatalf("unchanged=%v err=%v", unchanged, err)
			}
		})
	}
	trackReceiptWrites(t, h.DB)
	for range 2 {
		if err := svc.SyncExecution(ctx, h.EnvID, run.ID); err != nil {
			t.Fatal(err)
		}
	}
	var complete bool
	if err := h.DB.QueryRowContext(ctx, `SELECT status='pending_acceptance'
 AND (SELECT count(*)=4 FROM receipt_writes)
 AND (SELECT count(*)=7 FROM delivery_v2_events WHERE project_id=$1)
 AND (SELECT count(*)=6 FROM delivery_v2_plan_items WHERE project_id=$1 AND check_status='passed')
 AND (SELECT count(*)=6 FROM delivery_live_inventory WHERE last_check_status='passed')
 FROM delivery_v2_projects WHERE id=$1`, run.ID).Scan(&complete); err != nil || !complete {
		t.Fatalf("reconciled=%v err=%v", complete, err)
	}
}

func TestDeliveryVerifyReceiptBindingsPostgres(t *testing.T) {
	h, run := checkFixture(t)
	svc, ctx := h.Server.Workflows, t.Context()
	for _, name := range []string{"empty", "wrong step", "wrong executor", "wrong run", "wrong service", "wrong kind", "wrong project", "wrong product", "wrong snapshot", "missing snapshot", "wrong declared target kind", "no target kind", "wrong environment", "wrong version", "wrong version label", "plan without version", "plan without id", "plan without label", "skip", "remove", "out of bounds", "running", "missing input", "product label", "no service", "no environment", "no project", "no version", "no index", "null index", "no total", "zero total", "negative index", "no target service", "matching", "database", "container", "external"} {
		t.Run(name, func(t *testing.T) {
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			r := checkReceipt(h.EnvID, 0, 1, execution.StatusSucceeded)
			var setup string
			modify := func(key string, value any) {
				t.Helper()
				var fields map[string]any
				if err := json.Unmarshal(r.Step.Input, &fields); err != nil {
					t.Fatal(err)
				}
				if value == nil {
					delete(fields, key)
				} else {
					fields[key] = value
				}
				raw, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				r.Step.Input = raw
			}
			valid := false
			switch name {
			case "empty":
				r = execution.TerminalTarget{}
			case "wrong step":
				r.Target.StepID = "other"
			case "wrong executor":
				r.Step.ExecutorType = "script"
			case "wrong run":
				r.Target.RunID = "other"
			case "wrong service":
				r.Target.ServiceName = "other"
			case "wrong kind":
				r.Target.TargetKind = execution.TargetContainer
			case "wrong product":
				modify("product", "other")
			case "missing snapshot":
				modify("paramSnapshotId", nil)
			case "wrong snapshot":
				modify("paramSnapshotId", "other")
			case "wrong declared target kind":
				modify("targetKind", "container")
			case "no target kind":
				modify("targetKind", nil)
			case "wrong project":
				modify("projectId", "other")
			case "wrong environment":
				modify("envId", "other")
			case "plan without version":
				setup = `UPDATE delivery_v2_projects SET target_version_id='one',target_version='v1' WHERE id='p';
 UPDATE delivery_v2_plan_items SET to_version_id='',to_version='' WHERE id='i'`
			case "plan without id":
				setup = `UPDATE delivery_v2_plan_items SET to_version_id='' WHERE id='i'`
			case "plan without label":
				setup = `UPDATE delivery_v2_plan_items SET to_version='' WHERE id='i'`
			case "wrong version":
				modify("versionId", "other")
			case "wrong version label":
				modify("version", "v2")
			case "skip":
				setup = "UPDATE delivery_v2_plan_items SET action='skip' WHERE id='i'"
			case "remove":
				setup = "UPDATE delivery_v2_plan_items SET action='remove' WHERE id='i'"
			case "out of bounds":
				r = checkReceipt(h.EnvID, 2, 1, execution.StatusSucceeded)
			case "running":
				r.Target.Status = execution.StatusRunning
			case "missing input":
				r.Step.Input = nil
			case "product label":
				r.Target.ServiceName = "sample"
			case "no target service":
				r.Target.ServiceName = ""
			case "no service":
				modify("serviceName", nil)
			case "no environment":
				modify("envId", nil)
			case "no project":
				modify("projectId", nil)
			case "no version":
				modify("versionId", nil)
			case "no index":
				modify("checkIndex", nil)
			case "null index":
				modify("checkIndex", json.RawMessage("null"))
			case "no total":
				modify("totalChecks", nil)
			case "zero total":
				modify("totalChecks", 0)
			case "negative index":
				modify("checkIndex", -1)
			case "matching":
				valid = true
			case "database", "container", "external":
				modify("targetKind", name)
				r.Target.TargetKind = execution.TargetExternal
				if name == "database" {
					r.Target.TargetKey, r.Target.TargetKind = "database:sample/test", execution.TargetDatabase
				} else if name == "container" {
					r.Target.TargetKey = "container:svc"
					r.Target.TargetKind = execution.TargetContainer
				} else {
					r.Target.TargetKey = "none:svc"
				}
				if _, err := tx.ExecContext(ctx, "UPDATE delivery_v2_plan_items SET target_kind=$1,target_key=$2 WHERE id='i'", name, r.Target.TargetKey); err != nil {
					t.Fatal(err)
				}
				// 数据库是独立的现网目标。外部依赖没有实例，不能更新同名主机。
				live := name
				if live == "external" {
					live = "host"
				}
				if _, err := tx.ExecContext(ctx, `UPDATE delivery_live_inventory SET target_kind=$1,target_key=$2 WHERE service_name='svc'`, live, r.Target.TargetKey); err != nil {
					t.Fatal(err)
				}
				valid = true
			}
			if setup != "" {
				if _, err := tx.ExecContext(ctx, setup); err != nil {
					t.Fatal(err)
				}
			}
			if err := svc.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{r}); err != nil {
				t.Fatal(err)
			}
			var updated, stamped bool
			var events int
			if err := tx.QueryRowContext(ctx, `SELECT check_status='passed',
 (SELECT last_check_status='passed' FROM delivery_live_inventory WHERE service_name='svc'),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id='p') FROM delivery_v2_plan_items WHERE id='i'`).Scan(&updated, &stamped, &events); err != nil {
				t.Fatal(err)
			}
			stamp := valid && name != "external"
			if updated != valid || stamped != stamp || valid && events != 1 || !valid && events != 0 {
				t.Fatalf("updated=%t stamped=%t events=%d want update=%t stamp=%t", updated, stamped, events, valid, stamp)
			}
		})
	}
}

// Reinstalling the same version creates a new live deployment. A late
// check belongs in the first project's history, not the second run's ledger.
func TestDeliveryVerifyReceiptReinstallPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.Workflows, t.Context()
	run, items := verificationReceipts(t, h, 4, 1)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET action='install',execution_id='deploy-1' WHERE seq<=3;
 UPDATE delivery_live_inventory SET last_execution_id=CASE target_key
 WHEN 'checks-4-1' THEN 'deploy-1' WHEN 'checks-4-2' THEN 'deploy-2'
 WHEN 'checks-4-3' THEN '' ELSE 'other' END`)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := svc.ApplyTargetResultsTx(ctx, tx, run, items); err != nil {
		t.Fatal(err)
	}
	var plans, events, matching int
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_v2_plan_items WHERE check_status='passed'),
 (SELECT count(*) FROM delivery_v2_events WHERE event_type='item.updated'),
 (SELECT count(*) FROM delivery_live_inventory WHERE
 CASE WHEN target_key IN ('checks-4-2','checks-4-3') THEN last_check_status='' AND last_check_at IS NULL
 ELSE last_check_status='passed' AND last_check_at IS NOT NULL END)`).Scan(&plans, &events, &matching); err != nil {
		t.Fatal(err)
	}
	if plans != 4 || events != 4 || matching != 4 {
		t.Fatalf("plans=%d events=%d matching=%d", plans, events, matching)
	}
}
