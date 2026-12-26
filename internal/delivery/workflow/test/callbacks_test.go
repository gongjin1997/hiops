package workflow_test

import (
	"errors"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

func callbackFixture(t *testing.T) (*sampleproduct.ClusterHarness, execution.Run, execution.Step) {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step,execution_run_id,verify_run_id)
    VALUES ('p',$1,'p','sample','deploy','running','deploy_run','r','v')`, h.EnvID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,action,execution_id,execution_step_id)
    VALUES ('i','p',$1,'svc','host:h','check','r','s')`, h.EnvID)
	run := execution.Run{ID: "r", EnvID: h.EnvID, SourceRef: "p", Kind: execution.KindDeliveryPlan, Status: execution.StatusSucceeded}
	step := execution.Step{ID: "s", RunID: "r", ExecutorType: "script", Status: execution.StatusSucceeded, Targets: []execution.Target{
		{ID: "t", RunID: "r", StepID: "s", ServiceName: "svc", TargetKey: "host:h", Status: execution.StatusSucceeded},
	}}
	return h, run, step
}

// Terminal callbacks from a stopped run may still settle targets (B08).
// They must not publish a project transition after the operator moved on.
func TestDeliveryCallbacksPostgres(t *testing.T) {
	h, plan, step := callbackFixture(t)
	svc := h.Server.WorkflowService()
	verify := plan
	verify.ID, verify.Kind = "v", execution.KindDeliveryVerify
	for _, run := range []execution.Run{plan, verify} {
		t.Run(run.Kind, func(t *testing.T) {
			ctx := t.Context()
			for _, status := range []string{workflow.StatusStopped, workflow.StatusAbandoned, workflow.StatusAccepted, workflow.StatusPendingAcceptance} {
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
						err = svc.ApplyTargetResultTx(ctx, tx, run, st, tgt)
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
