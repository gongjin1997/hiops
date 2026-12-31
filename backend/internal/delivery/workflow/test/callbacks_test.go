package workflow_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

func oneReceipt(step execution.Step, target execution.Target) []execution.TerminalTarget {
	return []execution.TerminalTarget{{Step: &step, Target: &target}}
}

func callbackFixture(t *testing.T) (*sampleproduct.ClusterHarness, execution.Run, execution.Step) {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,execution_run_id,verify_run_id,param_snapshot_id)
    VALUES ('p',$1,'p','sample','deploy','running','deploy_run','r','v','checks')`, h.EnvID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,execution_id,execution_step_id)
    VALUES ('i','p',$1,'svc','host:h','check','r','s')`, h.EnvID)
	run := execution.Run{ID: "r", EnvID: h.EnvID, SourceRef: "p", Kind: execution.KindDeliveryPlan, Status: execution.StatusSucceeded}
	step := execution.Step{ID: "s", RunID: "r", ExecutorType: "script", Status: execution.StatusSucceeded, Targets: []execution.Target{
		{ID: "t", RunID: "r", StepID: "s", TargetKind: execution.TargetHost, ServiceName: "svc", TargetKey: "host:h", Status: execution.StatusSucceeded},
	}}
	return h, run, step
}

// Terminal callbacks from a stopped run may still settle targets (B08).
// They must not publish a project transition after the operator moved on.
func TestDeliveryCallbacksPostgres(t *testing.T) {
	h, plan, step := callbackFixture(t)
	svc := h.Server.Workflows
	verify := plan
	verify.ID, verify.Kind = "v", execution.KindDeliveryVerify
	for _, run := range []execution.Run{plan, verify} {
		t.Run(run.Kind, func(t *testing.T) {
			ctx := t.Context()
			for _, status := range []string{workflow.StatusStopped, workflow.StatusAbandoned, workflow.StatusAccepted, workflow.StatusPendingVerification, workflow.StatusPendingAcceptance} {
				planExec(t, h.DB, `UPDATE delivery_v2_projects SET status=$1 WHERE id='p'`, status)
				tx, err := h.DB.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
					t.Fatal(err)
				}
				var after string
				var events int
				if err := tx.QueryRowContext(ctx, `SELECT status,(SELECT count(*) FROM delivery_v2_events WHERE project_id='p') FROM delivery_v2_projects WHERE id='p'`).Scan(&after, &events); err != nil {
					t.Fatal(err)
				}
				if after != status || events != 0 {
					t.Errorf("late terminal in %s: status=%s events=%d", status, after, events)
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			phase := workflow.StatusRunning
			st := step
			tgt := st.Targets[0]
			if run.Kind == execution.KindDeliveryVerify {
				phase = workflow.StatusVerifying
				st.RunID, tgt.RunID = run.ID, run.ID
				st.ExecutorType = "serviceCheck"
				st.Input = checkReceipt(h.EnvID, 0, 1, execution.StatusSucceeded).Step.Input
				planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET to_version='v1',to_version_id='one',check_status='running',check_details='{"totalChecks":1,"checks":[]}' WHERE id='i'`)
				st.Targets = []execution.Target{tgt}
			}
			planExec(t, h.DB, `UPDATE delivery_v2_projects SET status=$1 WHERE id='p'`, phase)
			for _, table := range []string{"delivery_v2_projects", "delivery_v2_plan_items", "delivery_v2_events"} {
				t.Run(table, func(t *testing.T) {
					tx, err := h.DB.BeginTx(ctx, nil)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback()
					if _, err := tx.ExecContext(ctx, `CREATE FUNCTION omit_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
    CREATE TRIGGER omit_write BEFORE UPDATE OR INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION omit_write()`); err != nil {
						t.Fatal(err)
					}
					if table == "delivery_v2_plan_items" {
						err = svc.ApplyTargetResultsTx(ctx, tx, run, oneReceipt(st, tgt))
					} else {
						err = svc.ApplyRunTerminalTx(ctx, tx, run)
					}
					var gate *workflow.GateError
					if !errors.As(err, &gate) || gate.Status != 500 {
						t.Errorf("missing %s write must stop kernel commit: %v", table, err)
					}
					var events int
					if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_events WHERE project_id='p'`).Scan(&events); err != nil || events != 0 {
						t.Errorf("events=%d err=%v", events, err)
					}
				})
			}
		})
	}
}

// Match a single concrete target and the exact SQL service, even on a shared database.
func TestDeliveryTargetBindingPostgres(t *testing.T) {
	h, run, step := callbackFixture(t)
	ctx := t.Context()
	svc := h.Server.Workflows
	planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET action='install' WHERE id='i'")
	tgt := step.Targets[0]
	for _, test := range []string{"other host", "other container", "other kind with same key", "other project", "other step", "other run", "other environment", "no owner", "padded owner", "other artifact host", "wrong SQL service", "wrong SQL target", "matching SQL"} {
		t.Run(test, func(t *testing.T) {
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			r, st, target := run, step, tgt
			var setup string
			switch test {
			case "other host":
				target.TargetKey = "host:other"
			case "other kind with same key":
				target.TargetKind = execution.TargetExternal
			case "other container":
				st.ExecutorType = "containerDeploy"
				target.TargetKind, target.TargetKey = "container", "container:other"
				setup = "UPDATE delivery_v2_plan_items SET target_kind='container',target_key='container:svc'"
			case "other project":
				setup = `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,execution_run_id)
                  SELECT 'p2',environment_id,'p2',product,scenario,status,execution_run_id FROM delivery_v2_projects WHERE id='p';
                  UPDATE delivery_v2_plan_items SET project_id='p2' WHERE id='i'`
			case "other step":
				target.StepID = "another-step"
			case "other run":
				target.RunID = "old-run"
			case "other environment":
				setup = "UPDATE delivery_v2_plan_items SET environment_id='another-env' WHERE id='i'"
			case "no owner":
				r.SourceRef = ""
			case "padded owner":
				r.SourceRef = " " + r.SourceRef + " "
			case "other artifact host":
				st.StepKey, st.ExecutorType = "artsvc:svc:svc:install:two:bundle", "sendArtifact"
				target.Status, target.TargetKey = execution.StatusFailed, "host:other"
			case "wrong SQL service", "wrong SQL target", "matching SQL":
				setup = "UPDATE delivery_v2_plan_items SET target_kind='database',target_key='database:sample/test',action='check' WHERE id='i'"
				st.StepKey, st.ExecutorType = "database", "sqlTool"
				st.Input = []byte(`{"serviceName":"svc","targetKey":"database:sample/test"}`)
				if test == "wrong SQL service" {
					st.Input = []byte(`{"serviceName":"other","targetKey":"database:sample/test"}`)
				}
				target.TargetKind, target.TargetKey = "database", "database:sample/test"
				if test == "wrong SQL target" {
					target.TargetKey = "database:sample/other"
				}
				target.Output = []byte(`{"summary":"applied","durationMs":33}`)
			}
			if setup != "" {
				if _, err := tx.ExecContext(ctx, setup); err != nil {
					t.Fatal(err)
				}
			}
			st.Targets = []execution.Target{target}
			if err := svc.ApplyTargetResultsTx(ctx, tx, r, oneReceipt(st, target)); err != nil {
				t.Fatal(err)
			}
			if test == "matching SQL" {
				if err := svc.ApplyTargetResultsTx(ctx, tx, r, oneReceipt(st, target)); err != nil {
					t.Fatal(err)
				}
			}
			var status, reason string
			var events, inventory, duration int
			err = tx.QueryRowContext(ctx, `SELECT execution_status,reason,duration_ms,
               (SELECT count(*) FROM delivery_v2_events),
               (SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id='r')
               FROM delivery_v2_plan_items WHERE id='i'`).Scan(&status, &reason, &duration, &events, &inventory)
			if err != nil {
				t.Fatal(err)
			}
			if test == "matching SQL" {
				if status != "succeeded" || events != 1 || reason != "applied" || duration != 33 {
					t.Errorf("SQL result=%s events=%d reason=%s duration=%d", status, events, reason, duration)
				}
			} else if status != "pending" || events != 0 || inventory != 0 {
				t.Errorf("misattributed receipt: status=%s events=%d inventory=%d", status, events, inventory)
			}
		})
	}
}

func TestDeliverySyncTargetBindingPostgres(t *testing.T) {
	h, _, _ := callbackFixture(t)
	ctx := t.Context()
	svc := h.Server.Workflows
	planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET action='install' WHERE id='i'")
	planExec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES ('r',$1,'delivery_plan','p','running')`, h.EnvID)
	planExec(t, h.DB, `INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES ('s','r','install','script','succeeded');
    INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status) VALUES ('t1','r','s','host','host:other','succeeded')`)
	check := func(want string, writes int) {
		t.Helper()
		if err := svc.SyncExecution(ctx, h.EnvID, "p"); err != nil {
			t.Fatal(err)
		}
		var status string
		var inventory int
		if err := h.DB.QueryRowContext(ctx, `SELECT execution_status,
            (SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id='r')
            FROM delivery_v2_plan_items WHERE id='i'`).Scan(&status, &inventory); err != nil {
			t.Fatal(err)
		}
		if status != want || inventory != writes {
			t.Errorf("status=%s inventory=%d, want %s/%d", status, inventory, want, writes)
		}
	}
	check("pending", 0)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='pending';
    INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status) VALUES ('t2','r','s','host','host:also-other','succeeded')`)
	check("pending", 0)
	planExec(t, h.DB, `UPDATE exec_targets SET target_key='host:h',status='running',service_name='wrong' WHERE id='t2';
    INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES ('stage','r','artsvc:svc:svc:install:two:bundle','sendArtifact','failed');
    INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status) VALUES ('t3','r','stage','host','host:other','failed')`)
	check("pending", 0)
	planExec(t, h.DB, `UPDATE exec_targets SET service_name='svc' WHERE id='t2'`)
	check("running", 0)
	h.BindReceiptSnapshot("p")
	planExec(t, h.DB, `UPDATE exec_targets SET status='succeeded' WHERE id='t2'`)
	check("succeeded", 1)
	// A poll that beats the callback must retain the SQL summary and
	// executor duration as well as the final status.
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='pending',execution_step_id='sql',
     action='check',target_kind='database',target_key='database:sample/test' WHERE id='i';
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,input_json,status)
 VALUES ('sql','r','setup','sqlTool','{"serviceName":"svc","targetKey":"database:sample/test"}','succeeded');
 INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,service_name,status,output_json)
 VALUES ('db','r','sql','database','database:sample/test','svc','succeeded','{"summary":" applied ","durationMs":33}')`)
	check("succeeded", 1)
	var reason string
	var duration int
	if err := h.DB.QueryRowContext(ctx, "SELECT reason,duration_ms FROM delivery_v2_plan_items WHERE id='i'").Scan(&reason, &duration); err != nil || reason != "applied" || duration != 33 {
		t.Fatalf("SQL summary=%q duration=%d err=%v", reason, duration, err)
	}
}

func TestDeliveryAttemptBindingPostgres(t *testing.T) {
	h, _, _ := callbackFixture(t)
	ctx := t.Context()
	svc := h.Server.Workflows
	planExec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES ('r',$1,'delivery_plan','p','unconfirmed')`, h.EnvID)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='failed' WHERE id='p';
    UPDATE delivery_v2_plan_items SET execution_status='unconfirmed' WHERE id='i';
    INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES ('s','r','install','script','unconfirmed');
    INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status,attempt_count) VALUES ('t','r','s','host','host:other','unconfirmed',1);
    INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,message) VALUES ('a','r','s','t',1,'unconfirmed','test-attempt')`)
	read := func(want int) {
		t.Helper()
		p, err := svc.GetProject(ctx, h.EnvID, "p")
		if err != nil || len(p.PlanItems) != 1 {
			t.Fatalf("project: items=%d err=%v", len(p.PlanItems), err)
		}
		attempts := p.PlanItems[0].Attempts
		if got := p.PlanItems[0].LogTargetID; want == 0 && got != "" || want > 0 && got != "t" {
			t.Errorf("linked log to %q for %d matching attempts", got, want)
		}
		if len(attempts) != want || (want == 1 && attempts[0].Message != "test-attempt") {
			t.Errorf("attempts=%d want %d", len(attempts), want)
		}
	}
	reject := func() {
		t.Helper()
		read(0)
		if _, err := svc.ResolvePlanItem(ctx, h.EnvID, "p", "abandon-item", workflow.ActionRequest{PlanItemID: "i", Reason: "unmatched"}, "tester", "Tester", "user"); err == nil {
			t.Fatal("operator action applied to an unrelated attempt")
		}
		var status string
		if err := h.DB.QueryRowContext(ctx, `SELECT status FROM exec_targets WHERE id='t'`).Scan(&status); err != nil || status != "unconfirmed" {
			t.Fatalf("target status=%s err=%v", status, err)
		}
	}
	reject()
	planExec(t, h.DB, "UPDATE exec_targets SET target_key='host:h'")
	reject()
	planExec(t, h.DB, "UPDATE exec_targets SET service_name='other'")
	reject()
	planExec(t, h.DB, "UPDATE exec_targets SET service_name='svc'")
	read(1)
	planExec(t, h.DB, "UPDATE exec_runs SET source_ref='other'")
	reject()
	planExec(t, h.DB, "UPDATE exec_runs SET source_ref=' p '")
	reject()
	planExec(t, h.DB, `UPDATE exec_runs SET source_ref='p';
    UPDATE exec_steps SET executor_type='sqlTool',input_json='{"serviceName":"other","targetKey":"database:sample/test"}';
    UPDATE delivery_v2_plan_items SET target_kind='database',target_key='database:sample/test';
    UPDATE exec_targets SET target_kind='database',target_key='database:sample/test',service_name='svc'`)
	reject()
	planExec(t, h.DB, `UPDATE exec_steps SET input_json='{"serviceName":"svc","targetKey":"database:sample/test"}';
 UPDATE exec_targets SET target_key='database:sample/other'`)
	reject()
	planExec(t, h.DB, `UPDATE exec_targets SET target_key='database:sample/test'`)
	read(1)
	// A second, even unattempted, target makes the database step ambiguous.
	planExec(t, h.DB, `INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key) VALUES('extra','r','s','external','sqlTool:another')`)
	reject()
	planExec(t, h.DB, `DELETE FROM exec_targets WHERE id='extra'`)
	if _, err := svc.ResolvePlanItem(ctx, h.EnvID, "p", "abandon-item", workflow.ActionRequest{PlanItemID: "i", Reason: "matched"}, "tester", "Tester", "user"); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := h.DB.QueryRowContext(ctx, `SELECT status FROM exec_targets WHERE id='t'`).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("resolved target status=%s err=%v", status, err)
	}
}

// An execution with a frozen snapshot must not borrow another project's
// digest or silently record an empty digest after a failed lookup.
func TestDeliveryInventorySnapshotPostgres(t *testing.T) {
	h, run, step := callbackFixture(t)
	ctx := t.Context()
	svc := h.Server.Workflows
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET action='install' WHERE id='i';
 INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,execution_run_id)
 SELECT 'p2',environment_id,'p2',product,scenario,status,'r2' FROM delivery_v2_projects WHERE id='p';
 INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc) VALUES
 ('right','p','digest-p','fixture'),('wrong','p2','digest-p2','fixture'),('empty','p','','fixture')`)
	for _, tc := range []struct {
		name, snapshot, digest string
	}{
		{"bound", "right", "digest-p"}, {"missing", "missing", ""}, {"foreign", "wrong", ""},
		{"empty", "empty", ""}, {"unbound", "", ""}, {"no-service", "right", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := *svc
			if tc.name == "no-service" {
				worker.SiteService = nil
			}
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.ExecContext(ctx, "UPDATE delivery_v2_projects SET param_snapshot_id=$1 WHERE id='p'", tc.snapshot); err != nil {
				t.Fatal(err)
			}
			err = worker.ApplyTargetResultsTx(ctx, tx, run, oneReceipt(step, step.Targets[0]))
			if (err != nil) != (tc.digest == "") {
				t.Fatalf("snapshot=%q, expected digest=%q err=%v", tc.snapshot, tc.digest, err)
			}
			if err != nil {
				var rows int
				if err := tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM delivery_live_inventory)
				    + (SELECT count(*) FROM delivery_v2_events)
				    + (SELECT count(*) FROM delivery_v2_plan_items WHERE execution_status<>'pending')`).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("inventory/events/changed items=%d err=%v", rows, err)
				}
				return
			}
			var digest string
			if err := tx.QueryRowContext(ctx, `SELECT param_snapshot_digest FROM delivery_live_inventory WHERE environment_id=$1 AND service_name='svc' AND target_key='host:h'`, run.EnvID).Scan(&digest); err != nil || digest != tc.digest {
				t.Fatalf("inventory digest=%q want=%q err=%v", digest, tc.digest, err)
			}
		})
	}
}

// A delivery decision must share the kernel transaction. Suppress only the
// project-level evidence, leaving kernel writes and callbacks untouched.
func TestDeliveryResolutionAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.Workflows
	planExec(t, h.DB, `CREATE FUNCTION omit_delivery_decision() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RETURN NULL; END $$`)
	for _, tc := range []struct{ mode, event, action, target string }{
		{"abandon-item", "item.abandoned", "delivery.item.abandon", "failed"},
		{"confirm-succeeded", "item.confirm_succeeded", "delivery.item.confirm_succeeded", "succeeded"},
		{"reconcile", "item.reconciled", "delivery.item.reconcile", "unconfirmed"},
	} {
		for _, fault := range []string{"delivery_v2_events", "audit_env_events", ""} {
			id := tc.mode + "-" + fault
			t.Run(id, func(t *testing.T) {
				seedResolution(t, h, id)
				if fault != "" {
					predicate := "NEW.event_type='" + tc.event + "'"
					if fault == "audit_env_events" {
						predicate = "NEW.action='" + tc.action + "'"
					}
					planExec(t, h.DB, "CREATE TRIGGER omit_decision BEFORE INSERT ON "+fault+" FOR EACH ROW WHEN ("+predicate+") EXECUTE FUNCTION omit_delivery_decision()")
					defer planExec(t, h.DB, "DROP TRIGGER omit_decision ON "+fault)
				}
				before := planState(t, h)
				out, err := svc.ResolvePlanItem(ctx, h.EnvID, id, tc.mode, workflow.ActionRequest{PlanItemID: id, Reason: "已核对"}, "operator", "核对人", "user")
				if fault != "" {
					var gate *workflow.GateError
					if !errors.As(err, &gate) || gate.Status != 500 || before != planState(t, h) {
						t.Errorf("suppressed %s: err=%v, unchanged=%t", fault, err, before == planState(t, h))
					}
				} else if err != nil || out.ID != id || len(out.PlanItems) != 1 || out.PlanItems[0].ExecutionStatus != tc.target {
					t.Errorf("wrong resolution: status=%s err=%v", out.Status, err)
				}
				var status string
				var events, business, kernel int
				err = h.DB.QueryRowContext(ctx, `SELECT t.status,
 (SELECT count(*) FROM delivery_v2_events d JOIN delivery_v2_projects p ON p.id=d.project_id
  WHERE d.environment_id=$1 AND d.project_id=$2 AND d.event_type=$3 AND d.status=p.status AND d.payload->>'targetId'=$2),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action=$4),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action LIKE 'execution.%')
 FROM exec_targets t WHERE t.id=$2`, h.EnvID, id, tc.event, tc.action).Scan(&status, &events, &business, &kernel)
				want, count := tc.target, 1
				if fault != "" {
					want, count = "unconfirmed", 0
				}
				if err != nil || status != want || events != count || business != count || kernel != count {
					t.Errorf("status=%s events=%d business=%d kernel=%d want=%s/%d err=%v", status, events, business, kernel, want, count, err)
				}
			})
		}
	}
}

func seedResolution(t *testing.T, h *sampleproduct.ClusterHarness, id string) {
	t.Helper()
	planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,execution_run_id,plan_digest,param_snapshot_id)
 VALUES ($1,$2,$1,'sample','deploy','failed','deploy_run',$1,'plan',$1)`, id, h.EnvID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc) VALUES ($1,$1,'frozen','fixture')`, id)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,execution_id,execution_step_id,execution_status,attempt_count)
 VALUES ($1,$1,$2,'svc','host:'||$1,'install',$1,$1,'unconfirmed',1)`, id, h.EnvID)
	planExec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES ($1,$2,'delivery_plan',$1,'unconfirmed')`, id, h.EnvID)
	planExec(t, h.DB, `INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES ($1,$1,'install','script','unconfirmed')`, id)
	planExec(t, h.DB, `INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,service_name,status,attempt_count)
 VALUES ($1,$1,$1,'host','host:'||$1,'svc','unconfirmed',1)`, id)
	planExec(t, h.DB, `INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status)
 VALUES ($1,$1,$1,$1,1,'unconfirmed')`, id)
}

func TestDeliveryManualItemSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, mode := range []string{"reconcile", "confirm-succeeded", "abandon-item"} {
		t.Run(mode, func(t *testing.T) {
			seedResolution(t, h, mode)
			path := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + mode + "/actions/" + mode
			before := planState(t, h)
			for field, value := range map[string]any{"stepKey": "verify", "expectedExecutionRunId": "", "expectedVerifyRunId": "old", "expectedAttemptCount": 0} {
				resp := h.DoRaw(http.MethodPost, path, map[string]any{"planItemId": mode, field: value}, nil)
				resp.Body.Close()
				if resp.StatusCode != http.StatusConflict {
					t.Errorf("stale %s got %d", field, resp.StatusCode)
				}
			}
			var untouched bool
			err := h.DB.QueryRowContext(t.Context(), `SELECT
 EXISTS(SELECT FROM exec_targets WHERE id=$1 AND status='unconfirmed') AND
 NOT EXISTS(SELECT FROM exec_events WHERE run_id=$1) AND
 NOT EXISTS(SELECT FROM audit_env_events WHERE resource_id=$1 AND outcome='success')`, mode).Scan(&untouched)
			if err != nil || !untouched || before != planState(t, h) {
				t.Fatalf("stale decision changed delivery or execution, err=%v", err)
			}
			body := map[string]any{"planItemId": mode, "stepKey": "deploy_run", "expectedExecutionRunId": mode, "expectedVerifyRunId": "", "expectedAttemptCount": 1}
			resp := h.DoRaw(http.MethodPost, path, body, nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("matching snapshot got %d", resp.StatusCode)
			}
		})
	}
}

func TestDeliveryResolutionStalePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.Workflows
	for _, tc := range []struct{ name, change string }{
		{"item-retried", "UPDATE delivery_v2_plan_items SET attempt_count=attempt_count+1 WHERE id=$1"},
		{"other-run", "UPDATE delivery_v2_projects SET execution_run_id='new' WHERE id=$1"},
		{"other-step", "UPDATE delivery_v2_projects SET current_step='verify' WHERE id=$1"},
		{"other-verify", "UPDATE delivery_v2_projects SET verify_run_id='new' WHERE id=$1"},
		{"stopped", "UPDATE delivery_v2_projects SET status='stopped' WHERE id=$1"},
		{"target-retried", `WITH attempt AS (
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status)
 VALUES ($1||'-retry',$1,$1,$1,2,'unconfirmed'))
 UPDATE exec_targets SET attempt_count=2 WHERE id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedResolution(t, h, tc.name)
			lock, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback()
			if err := execution.LockRunTx(ctx, lock, h.EnvID, tc.name); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := svc.ResolvePlanItem(ctx, h.EnvID, tc.name, "confirm-succeeded", workflow.ActionRequest{
					PlanItemID: tc.name, Reason: "旧决定", StepKey: "deploy_run", ExpectedVerifyRunID: new(string),
				}, "operator", "核对人", "user")
				done <- err
			}()
			waitForLockWaiterOnTable(t, h.DB, "pg_advisory_xact_lock", 10*time.Second)
			if _, err := lock.ExecContext(ctx, tc.change, tc.name); err != nil {
				t.Fatal(err)
			}
			if err := lock.Commit(); err != nil {
				t.Fatal(err)
			}
			var gate *workflow.GateError
			select {
			case err := <-done:
				if !errors.As(err, &gate) || gate.Status != 409 {
					t.Errorf("expected stale confirmation to conflict, got %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("confirmation did not finish")
			}
			var unchanged bool
			err = h.DB.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM exec_targets WHERE id=$1 AND status='unconfirmed') AND
 EXISTS(SELECT 1 FROM delivery_v2_plan_items WHERE id=$1 AND execution_status='unconfirmed') AND
 NOT EXISTS(SELECT 1 FROM delivery_live_inventory WHERE target_key='host:'||$1) AND
 NOT EXISTS(SELECT 1 FROM exec_events WHERE run_id=$1) AND
 NOT EXISTS(SELECT 1 FROM delivery_v2_events WHERE project_id=$1) AND
 NOT EXISTS(SELECT 1 FROM audit_env_events WHERE resource_id=$1)`, tc.name).Scan(&unchanged)
			if err != nil || !unchanged {
				t.Errorf("stale decision left records: err=%v", err)
			}
		})
	}
}

func seedPendingPrerequisites(t *testing.T) *sampleproduct.ClusterHarness {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	const id = "stage-1"
	seedResolution(t, h, id)
	planExec(t, h.DB, `UPDATE exec_steps SET step_key='artsvc:svc:svc:install:two:one',executor_type='sendArtifact',
 input_json='{"artifactId":"one","filename":"first.tgz"}',position=1 WHERE id='stage-1';
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,input_json,status,position,depends_on)
 VALUES ('stage-2','stage-1','artsvc:svc:svc:install:two:two','sendArtifact',
         '{"artifactId":"two","filename":"last.tgz"}','manual_intervention',2,'[]'),
        ('deploy','stage-1','svc:svc:install:two','script','{}','pending',3,
         '["artsvc:svc:svc:install:two:one","artsvc:svc:svc:install:two:two"]');
 INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,service_name,status,attempt_count)
 VALUES ('target-2','stage-1','stage-2','host','host:stage-1','svc','manual_intervention',1),
        ('script','stage-1','deploy','host','host:stage-1','svc','pending',0);
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status)
 VALUES ('a2','stage-1','stage-2','target-2',1,'manual_intervention');
 UPDATE delivery_v2_plan_items SET execution_step_id='deploy' WHERE id='stage-1'`)
	return h
}

func TestDeliveryReceiptRunIsolationPostgres(t *testing.T) {
	h := seedPendingPrerequisites(t)
	// 重试前的绑定仍指向同一主机和步骤，不能盖掉当前批次的待核对制品和尝试记录。
	planExec(t, h.DB, `INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,message)
 VALUES('script-attempt','stage-1','deploy','script',1,'failed','first attempt');
 INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,seq,service_name,target_key,action,execution_status,execution_id,execution_step_id)
 SELECT 'stale',project_id,environment_id,seq+1,'other',target_key,action,execution_status,'previous',execution_step_id FROM delivery_v2_plan_items WHERE id='stage-1'`)
	for _, seq := range []int{100, -100} {
		planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET seq=$1 WHERE id='stale'`, seq)
		p, err := h.Server.Workflows.GetProject(t.Context(), h.EnvID, "stage-1")
		if err != nil || len(p.PlanItems) != 2 {
			t.Fatalf("read plan: items=%d err=%v", len(p.PlanItems), err)
		}
		for _, it := range p.PlanItems {
			if it.ID == "stage-1" {
				if it.LogTargetID != "stage-1" || it.PendingPrerequisite == nil || it.PendingPrerequisite.Count != 2 || it.PendingPrerequisite.ArtifactID != "one" || len(it.Attempts) != 1 || it.Attempts[0].Message != "first attempt" {
					t.Errorf("lost current run with stale seq=%d: transfer=%v attempts=%d", seq, it.PendingPrerequisite, len(it.Attempts))
				}
			} else if it.LogTargetID != "" || it.PendingPrerequisite != nil || len(it.Attempts) != 0 {
				t.Fatal("stale run inherited a receipt")
			}
		}
	}
}

func TestDeliveryTransferBlocksWaiverPostgres(t *testing.T) {
	h := seedPendingPrerequisites(t)
	for _, mode := range []string{"skip", "waive"} {
		t.Run(mode, func(t *testing.T) {
			// A different file can fail before this file has a receipt.
			planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE id='stage-1'")
			detail, err := h.Server.Workflows.GetProject(t.Context(), h.EnvID, "stage-1")
			if err != nil {
				t.Fatal(err)
			}
			got := detail.PlanItems[0].AllowedActions
			if !slices.Equal(got, []string{"reconcile", "confirm-succeeded", "abandon-item"}) || slices.Contains(detail.AllowedActions, "retry") {
				t.Errorf("unresolved transfer offered unrelated commands: %v %v", got, detail.AllowedActions)
			}
			before := planState(t, h)
			path := "/api/v1/environments/" + h.EnvID + "/delivery/projects/stage-1/actions/" + mode
			resp := h.DoRaw(http.MethodPost, path, map[string]any{"planItemId": "stage-1", "reason": "另一个文件失败"}, nil)
			resp.Body.Close()
			if resp.StatusCode != 409 || planState(t, h) != before {
				t.Fatalf("unresolved transfer %s returned %d", mode, resp.StatusCode)
			}
		})
	}
}

// The script hasn't run yet. Only the explicitly selected artifact
// transfer can be confirmed. The second transfer must get a new decision.
func TestDeliveryPreparationResolutionPostgres(t *testing.T) {
	h := seedPendingPrerequisites(t)
	planExec(t, h.DB, `UPDATE exec_steps SET step_key='prepare:1:svc:svc:install:two',name='准备目录',executor_type='script',input_json='{}' WHERE id='stage-1';
    UPDATE exec_steps SET depends_on='["prepare:1:svc:svc:install:two","artsvc:svc:svc:install:two:two"]' WHERE id='deploy'`)
	url := "/api/v1/environments/" + h.EnvID + "/delivery/projects/stage-1"
	var detail workflow.Project
	h.API(http.MethodGet, url, nil, 200, &detail)
	p := detail.PlanItems[0].PendingPrerequisite
	if p == nil || p.Kind != "script" || p.Name != "准备目录" || p.Count != 2 {
		t.Fatalf("wrong prerequisite: %+v", p)
	}
	body := map[string]any{"planItemId": "stage-1", "reason": "已核对准备目录", "stepKey": "deploy_run", "expectedExecutionRunId": "stage-1", "expectedAttemptCount": 1,
		"expectedPrerequisiteTargetId": p.TargetID, "expectedPrerequisiteAttemptCount": p.AttemptCount}
	h.API(http.MethodPost, url+"/actions/confirm-succeeded", body, 200, nil)
	h.API(http.MethodPost, url+"/actions/confirm-succeeded", body, 409, nil)
	var updated workflow.Project
	h.API(http.MethodGet, url, nil, 200, &updated)
	next := updated.PlanItems[0].PendingPrerequisite
	if next == nil || next.Kind != "sendArtifact" || next.Filename != "last.tgz" || next.Count != 1 {
		t.Fatalf("wrong next step: %+v", next)
	}
	var live bool
	if err := h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM delivery_live_inventory WHERE last_execution_id='stage-1')`).Scan(&live); err != nil || live {
		t.Fatalf("preparation updated inventory: %v", err)
	}
}

func TestDeliveryTransferLogTargetPostgres(t *testing.T) {
	h := seedPendingPrerequisites(t)
	check := func(want string) {
		t.Helper()
		p, err := h.Server.Workflows.GetProject(t.Context(), h.EnvID, "stage-1")
		if err != nil || len(p.PlanItems) != 1 || p.PlanItems[0].LogTargetID != want || len(p.PlanItems[0].Attempts) != 0 {
			t.Fatalf("expected log for %s without a script attempt, items=%+v err=%v", want, p.PlanItems, err)
		}
	}
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='failed';
        UPDATE exec_targets SET status='failed' WHERE id='stage-1'`)
	check("target-2") // 另一份文件尚待核对。
	planExec(t, h.DB, `UPDATE exec_targets SET status='succeeded' WHERE id='target-2'`)
	check("stage-1")
	planExec(t, h.DB, `UPDATE exec_targets SET status='running' WHERE id='stage-1';
        UPDATE delivery_v2_plan_items SET execution_status='running'`)
	check("stage-1")
	planExec(t, h.DB, `UPDATE exec_targets SET service_name='other' WHERE id='stage-1'`)
	check("script")
	planExec(t, h.DB, `UPDATE exec_targets SET service_name='svc' WHERE id='stage-1';
        UPDATE exec_steps SET depends_on='[]' WHERE id='deploy'`)
	check("script")
}

func TestDeliveryTransferResolutionPostgres(t *testing.T) {
	h := seedPendingPrerequisites(t)
	const id = "stage-1"
	path := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + id
	target := func(wantID, name string, remaining int) {
		t.Helper()
		var detail workflow.Project
		h.API(http.MethodGet, path, nil, 200, &detail)
		if len(detail.PlanItems) != 1 {
			t.Fatal("plan item missing")
		}
		got := detail.PlanItems[0].PendingPrerequisite
		if wantID != "" && detail.PlanItems[0].LogTargetID != wantID {
			t.Fatalf("linked wrong prerequisite log, expected %s", wantID)
		}
		if wantID == "" && got == nil {
			return
		}
		if got == nil || got.TargetID != wantID || got.Filename != name || got.AttemptCount != 1 || got.Count != remaining {
			t.Fatalf("pending transfer got %+v want %s/%s/%d", got, wantID, name, remaining)
		}
	}
	target(id, "first.tgz", 2)
	body := map[string]any{"planItemId": id, "reason": "已核对文件", "stepKey": "deploy_run", "expectedExecutionRunId": id, "expectedAttemptCount": 1}
	post := func(mode string, status int) {
		t.Helper()
		resp := h.DoRaw(http.MethodPost, path+"/actions/"+mode, body, nil)
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s returned %d, expected %d", mode, resp.StatusCode, status)
		}
	}
	before := planState(t, h)
	post("confirm-succeeded", 409)
	body["expectedPrerequisiteTargetId"] = id
	post("confirm-succeeded", 422)
	body["expectedPrerequisiteAttemptCount"] = 0
	post("abandon-item", 409)
	body["expectedPrerequisiteAttemptCount"] = 1
	body["expectedPrerequisiteTargetId"] = "script"
	post("reconcile", 409)
	if before != planState(t, h) {
		t.Fatal("stale choice changed state")
	}
	body["expectedPrerequisiteTargetId"] = id
	post("reconcile", 200)
	target(id, "first.tgz", 2)
	post("confirm-succeeded", 200)
	target("target-2", "last.tgz", 1)
	post("confirm-succeeded", 409)
	body["expectedPrerequisiteTargetId"] = "target-2"
	post("confirm-succeeded", 200)
	target("", "", 0)
	post("confirm-succeeded", 409)
	var checks, delivered, inventory, events int
	var status string
	err := h.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM exec_targets WHERE status='succeeded' AND id IN ('stage-1','target-2')),
 (SELECT count(*) FROM exec_targets WHERE status='pending' AND attempt_count=0 AND id='script'),
 (SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id='stage-1'),
 (SELECT count(DISTINCT payload->>'targetId') FROM delivery_v2_events WHERE project_id='stage-1' AND event_type='item.confirm_succeeded'),
 status FROM delivery_v2_projects WHERE id='stage-1'`).Scan(&checks, &delivered, &inventory, &events, &status)
	if err != nil || checks != 2 || delivered != 1 || inventory != 0 || events != 2 || status != "running" {
		t.Fatalf("confirmed=%d pending script=%d inventory=%d events=%d status=%q error=%v", checks, delivered, inventory, events, status, err)
	}
}

// A transfer is visible as running before the installer has its own
// timestamp. Keep the earliest observed start for this host until handoff.
func TestDeliverySyncStagingTimingPostgres(t *testing.T) {
	h, _, _ := callbackFixture(t)
	svc := h.Server.Workflows
	planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET action='install' WHERE id='i'")
	planExec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES ('r',$1,'delivery_plan','p','running')`, h.EnvID)
	planExec(t, h.DB, `INSERT INTO exec_steps(id,run_id,step_key,executor_type,status,depends_on) VALUES
    ('a','r','artsvc:svc:svc:install:two:one','sendArtifact','running','[]'),
    ('b','r','artsvc:svc:svc:install:two:two','sendArtifact','running','[]'),
    ('s','r','svc:svc:install:two','script','pending','["artsvc:svc:svc:install:two:one","artsvc:svc:svc:install:two:two"]');
    INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status,started_at,service_name) VALUES
    ('other','r','a','host','host:other','running','2026-01-02 09:00Z','svc'),
    ('one','r','a','host','host:h','running','2026-01-02 10:01Z','svc'),
    ('two','r','b','host','host:h','running','2026-01-02 10:00Z','svc'),
    ('install','r','s','host','host:h','pending',NULL,'svc')`)
	check := func(minute int) {
		t.Helper()
		if err := svc.SyncExecution(t.Context(), h.EnvID, "p"); err != nil {
			t.Fatal(err)
		}
		var status, step string
		var start, end *time.Time
		var inventory int
		if err := h.DB.QueryRowContext(t.Context(), `SELECT execution_status,execution_step_id,started_at,finished_at,
            (SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id='r')
            FROM delivery_v2_plan_items WHERE id='i'`).Scan(&status, &step, &start, &end, &inventory); err != nil {
			t.Fatal(err)
		}
		want := time.Date(2026, 1, 2, 10, minute, 0, 0, time.UTC)
		if status != "running" || step != "s" || start == nil || !start.Equal(want) || end != nil || inventory != 0 {
			t.Errorf("status=%s step=%s start=%v (want %v) end=%v inventory=%d", status, step, start, want, end, inventory)
		}
	}
	check(0)
	planExec(t, h.DB, "UPDATE exec_targets SET status='succeeded',finished_at='2026-01-02 10:01Z' WHERE id='two'")
	check(0)
	planExec(t, h.DB, `UPDATE exec_targets SET status='succeeded',finished_at='2026-01-02 10:02Z' WHERE id='one';
    UPDATE exec_targets SET status='running',started_at='2026-01-02 10:02Z' WHERE id='install'`)
	check(2)
}
