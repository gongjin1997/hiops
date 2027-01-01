package workflow_test

import (
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

func TestDeliveryCheckGateCompleteness(t *testing.T) {
	for _, scenario := range []string{workflow.ScenarioDeploy, workflow.ScenarioDialingTest} {
		t.Run(scenario, func(t *testing.T) {
			ec := workflow.EvalContext{
				Project:   workflow.Project{DeliveryProjectItem: workflow.DeliveryProjectItem{Scenario: scenario, Status: workflow.StatusVerifyFailed}, PlanDigest: "digest"},
				PlanItems: []workflow.PlanItem{{PlanInput: workflow.PlanInput{Action: workflow.ActionCheck, ServiceName: "catalog"}, CheckStatus: "pending"}},
				Summary:   workflow.ProjectSummary{ChecksPending: 1},
			}
			keys := []string{"execute"}
			if scenario == workflow.ScenarioDeploy {
				keys = append(keys, "verify")
			}
			for _, key := range keys {
				node := findNode(workflow.EvaluateStepTree(ec), key)
				if node == nil || node.Status != workflow.StepStatusFailed || node.GateSatisfied || node.GateReason != "服务检查结果不完整，请重新调测" {
					t.Fatalf("%s incomplete check: %+v", key, node)
				}
			}
			ec.Summary = workflow.ProjectSummary{ChecksPassed: 1}
			ec.PlanItems[0].CheckStatus = "passed"
			for _, key := range keys {
				node := findNode(workflow.EvaluateStepTree(ec), key)
				if node == nil || node.Status != workflow.StepStatusFailed || node.GateSatisfied || node.GateReason != "本轮服务调测未成功结束，请重新调测" {
					t.Fatalf("%s failed verification: %+v", key, node)
				}
			}
			ec.Project.Status = workflow.StatusPendingAcceptance
			ec.Summary = workflow.ProjectSummary{ChecksWaived: 1}
			ec.PlanItems[0].CheckStatus = "waived"
			ec.PlanItems[0].Waived = true
			for _, key := range keys {
				node := findNode(workflow.EvaluateStepTree(ec), key)
				if node == nil || node.Status != workflow.StepStatusDone || !node.GateSatisfied || node.GateReason != "" {
					t.Fatalf("%s settled check: %+v", key, node)
				}
			}
		})
	}
}

func TestDeliveryCheckIncompletePostgres(t *testing.T) {
	h, run := checkFixture(t)
	ctx := t.Context()
	svc := h.Server.Workflows
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,check_status,waived)
 SELECT label,'p',$1,'svc',label,action,state,waived FROM (VALUES
 ('skip','skip','pending',false), ('missing','check','pending',false),
 ('ready','check','passed',false), ('waived','check','waived',true),
 ('handled','check','failed',true), ('none','check','unconfigured',false)
 ) AS q(label,action,state,waived)`, h.EnvID)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for range 2 {
		if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
			t.Fatal(err)
		}
	}
	var state, step string
	var events, matched int
	if err := tx.QueryRowContext(ctx, `SELECT status,current_step,
 (SELECT count(*) FROM delivery_v2_events WHERE project_id='p'),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id='p' AND event_type='verify.completed'
 AND payload->>'passed'='1' AND payload->>'failed'='1' AND payload->>'unconfigured'='1'
 AND payload->>'pending'='2' AND payload->>'skipped'='1' AND payload->>'waived'='1')
 FROM delivery_v2_projects WHERE id='p'`).Scan(&state, &step, &events, &matched); err != nil {
		t.Fatal(err)
	}
	if state != workflow.StatusVerifyFailed || step != "verify" || events != 1 || matched != 1 {
		t.Fatalf("state=%s step=%s events=%d matched=%d", state, step, events, matched)
	}
	// A successful late receipt can finish the same verification. The old
	// failed event is preserved and the new transition is emitted once.
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET check_status='passed' WHERE id IN ('i','missing');
 UPDATE delivery_v2_plan_items SET check_status='waived' WHERE id='handled'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.QueryRowContext(ctx, `SELECT status,(SELECT count(*) FROM delivery_v2_events WHERE project_id='p')
 FROM delivery_v2_projects WHERE id='p'`).Scan(&state, &events); err != nil || state != workflow.StatusPendingAcceptance || events != 2 {
		t.Fatalf("late receipts state=%s events=%d err=%v", state, events, err)
	}
}

func TestDeliveryCheckSettledDecisionPostgres(t *testing.T) {
	h, run := checkFixture(t)
	ctx := t.Context()
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='verify_failed' WHERE id='p';
 UPDATE delivery_v2_plan_items SET action='install',execution_status='succeeded',check_status='waived',waived=true WHERE id='i'`)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, status := range []string{execution.StatusFailed, execution.StatusSucceeded} {
		if err := h.Server.Workflows.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{checkReceipt(h.EnvID, 0, 1, status)}); err != nil {
			t.Fatal(err)
		}
	}
	var intact bool
	if err := tx.QueryRowContext(ctx, `SELECT check_status='waived' AND check_details='{"checks":[],"totalChecks":1}' AND waived
 AND NOT EXISTS (SELECT FROM delivery_v2_events WHERE project_id='p' AND event_type='item.updated')
 AND NOT EXISTS (SELECT FROM delivery_live_inventory WHERE service_name='svc' AND last_check_at IS NOT NULL)
 FROM delivery_v2_plan_items WHERE id='i'`).Scan(&intact); err != nil || !intact {
		t.Fatalf("late receipt replaced a check waiver: intact=%t err=%v", intact, err)
	}
}

func TestDeliveryCheckTerminalScopePostgres(t *testing.T) {
	h, run := checkFixture(t)
	addOtherProject(t, h)
	ctx := t.Context()
	svc := h.Server.Workflows
	for _, tc := range []struct{ status, project, want string }{
		{execution.StatusRunning, "p", workflow.StatusVerifying},
		{execution.StatusUnconfirmed, "p", workflow.StatusVerifying},
		{execution.StatusSucceeded, "other-p", workflow.StatusVerifyFailed},
		{execution.StatusFailed, "p", workflow.StatusVerifyFailed},
		{execution.StatusSkipped, "p", workflow.StatusVerifyFailed},
		{execution.StatusSucceededWithWarnings, "p", workflow.StatusPendingAcceptance},
	} {
		t.Run(tc.status, func(t *testing.T) {
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items AS i
 SET check_status='passed',environment_id=p.environment_id,project_id=p.id
 FROM delivery_v2_projects p WHERE p.id=$1 AND i.id='i'`, tc.project); err != nil {
				t.Fatal(err)
			}
			run.Status = tc.status
			if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
				t.Fatal(err)
			}
			var state string
			if err := tx.QueryRowContext(ctx, `SELECT status FROM delivery_v2_projects WHERE id='p'`).Scan(&state); err != nil || state != tc.want {
				t.Fatalf("got %q want %q err=%v", state, tc.want, err)
			}
		})
	}
}

func TestDeliveryCheckRunGatePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	svc := h.Server.Workflows
	seedCheckVersion(t, h)
	for _, tc := range []struct {
		name, status, target string
	}{
		{"kernel failure", execution.StatusFailed, execution.StatusSucceeded},
		{"cancelled", execution.StatusCancelled, execution.StatusSucceededWithWarnings},
		{"skipped run", execution.StatusSkipped, execution.StatusSucceeded},
		{"skipped target", execution.StatusSucceededWithWarnings, execution.StatusSkipped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, path := prepareVerification(t, h, tc.name, true)
			proj, err := svc.VerifyProject(ctx, h.EnvID, id, planOperator("tester"), workflow.ActionRequest{})
			if err != nil {
				t.Fatal(err)
			}
			run, err := h.Server.Execution.GetRun(ctx, h.EnvID, proj.VerifyRunID)
			if err != nil || len(run.Steps) != 1 || len(run.Steps[0].Targets) != 1 {
				t.Fatal("expected one check", err)
			}
			step := &run.Steps[0]
			tgt := &step.Targets[0]
			run.Status, tgt.Status = tc.status, tc.target
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "UPDATE exec_runs SET status=$2,finished_at=now() WHERE id=$1", run.ID, run.Status); err != nil {
				t.Fatal(err)
			}
			if err := svc.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{{Step: step, Target: tgt}}); err != nil {
				t.Fatal(err)
			}
			// Model the kernel's terminal transaction, including the release
			// required for a fresh verification of the same instance.
			if err := execution.ReleaseTargetLocksTx(ctx, tx, run.ID); err != nil {
				t.Fatal(err)
			}
			if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			p, err := svc.GetProject(ctx, h.EnvID, id)
			if err != nil {
				t.Fatal(err)
			}
			if p.Status != workflow.StatusVerifyFailed || p.Summary.CanAccept || p.Summary.AcceptBlocker == "" ||
				slices.Contains(p.AllowedActions, "accept") || !slices.Contains(p.AllowedActions, "verify") {
				t.Errorf("incorrect run gate: status=%s summary=%+v actions=%v", p.Status, p.Summary, p.AllowedActions)
			}
			if node := findNode(p.StepTree, "execute"); node == nil || node.Status != workflow.StepStatusFailed || node.GateSatisfied || node.GateReason == "" {
				t.Errorf("run failure not visible: %+v", node)
			}
			if tc.target == execution.StatusSkipped && (p.Summary.ChecksFailed != 1 || p.Summary.ChecksPassed != 0 || p.Summary.ChecksSkipped != 0) {
				t.Error("a check skipped by the kernel is neither successful nor an operator decision")
			}
			before := planState(t, h)
			resp := h.DoRaw("POST", strings.TrimSuffix(path, "verify")+"accept", map[string]any{}, nil)
			resp.Body.Close()
			if resp.StatusCode != 409 {
				t.Fatalf("accept after failed verification returned %d", resp.StatusCode)
			}
			if planState(t, h) != before {
				t.Fatal("failed check changed during acceptance")
			}
			next, err := svc.VerifyProject(ctx, h.EnvID, id, planOperator("tester"), workflow.ActionRequest{})
			if err != nil || next.VerifyRunID == run.ID || next.Status != workflow.StatusVerifying || next.Summary.CanAccept {
				t.Fatalf("cannot restart verification: status=%s err=%v", next.Status, err)
			}
		})
	}
}
