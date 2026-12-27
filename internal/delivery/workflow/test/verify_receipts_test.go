package workflow_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

func checkFixture(t *testing.T) (*sampleproduct.ClusterHarness, execution.Run) {
	t.Helper()
	h, run, _ := callbackFixture(t)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='verifying',current_step='verify' WHERE id='p';
 UPDATE delivery_v2_plan_items SET check_status='running',check_details='{"checks":[]}' WHERE id='i';
 INSERT INTO delivery_live_inventory(env_id,service_name,target_key,version)
 SELECT env_id,service_name,target_key,'1.0' FROM delivery_v2_plan_items WHERE id='i'`)
	run.ID, run.Kind = "v", execution.KindDeliveryVerify
	return h, run
}

func checkReceipt(index, total int, status string) execution.TerminalTarget {
	id := fmt.Sprintf("check-%d", index)
	step := &execution.Step{ID: id, RunID: "v", ExecutorType: "serviceCheck",
		Input: json.RawMessage(fmt.Sprintf(`{"serviceName":"svc","checkIndex":%d,"totalChecks":%d,
 "check":{"name":"存活","kind":"tcp","target":"port-%d","execution":"platform"}}`, index, total, index))}
	target := &execution.Target{ID: "result-" + id, StepID: id, RunID: "v", TargetKind: execution.TargetHost, TargetKey: "host:h", ServiceName: "svc", Status: status}
	return execution.TerminalTarget{Step: step, Target: target}
}

func TestDeliveryCheckSlotsPostgres(t *testing.T) {
	h, run := checkFixture(t)
	svc, ctx := h.Server.WorkflowService(), t.Context()
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	apply := func(items ...execution.TerminalTarget) {
		t.Helper()
		if err := svc.ApplyTargetResultsTx(ctx, tx, run, items); err != nil {
			t.Fatal(err)
		}
	}
	read := func(want string, events int) {
		t.Helper()
		var state, inventory string
		var n int
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT check_status,check_details,
 (SELECT last_check_status FROM delivery_live_inventory WHERE env_id=$1 AND service_name='svc' AND target_key='host:h'),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id='p' AND event_type='item.updated')
 FROM delivery_v2_plan_items WHERE id='i'`, run.EnvID).Scan(&state, &raw, &inventory, &n); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Checks []workflow.CheckOutcome `json:"checks"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if state != want || inventory != want || n != events || len(result.Checks) != 2 ||
			result.Checks[0].Target != "port-0" || result.Checks[1].Target != "port-1" ||
			!result.Checks[0].Passed || result.Checks[1].Passed != (want == "passed") {
			t.Fatalf("plan=%s inventory=%s events=%d checks=%+v", state, inventory, n, result.Checks)
		}
	}
	// Identical labels and kinds, distinct checks. Deliver the failure
	// first, then replay in the reverse order before the retry succeeds.
	failed := checkReceipt(1, 2, execution.StatusFailed)
	passed := checkReceipt(0, 2, execution.StatusSucceeded)
	apply(failed, passed)
	read("failed", 2)
	apply(passed, failed)
	read("failed", 2)
	retry := checkReceipt(1, 2, execution.StatusSucceededWithWarnings)
	retry.Target.AttemptCount = 2
	apply(retry)
	read("passed", 3)
	failed.Target.AttemptCount = 1
	apply(failed)
	read("passed", 3)
}

func TestDeliveryCheckLegacyPostgres(t *testing.T) {
	h, run := checkFixture(t)
	svc, ctx := h.Server.WorkflowService(), t.Context()
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET check_details='{"checks":[{"name":"存活","kind":"tcp","target":"port-1","passed":false}]}' WHERE id='i'`)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, item := range []execution.TerminalTarget{
		checkReceipt(0, 2, execution.StatusSucceeded),
		checkReceipt(1, 2, execution.StatusSucceeded),
		checkReceipt(1, 2, execution.StatusSucceeded),
	} {
		if err := svc.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{item}); err != nil {
			t.Fatal(err)
		}
	}
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT check_status='passed' AND jsonb_array_length(check_details->'checks')=2
 AND check_details#>>'{checks,0,target}'='port-0' AND check_details#>>'{checks,1,target}'='port-1'
 AND (SELECT count(*) FROM delivery_v2_events WHERE project_id='p')=2 FROM delivery_v2_plan_items WHERE id='i'`).Scan(&ok); err != nil || !ok {
		t.Fatalf("legacy checks matched=%v err=%v", ok, err)
	}
}

func TestDeliveryCheckReplayPostgres(t *testing.T) {
	h, run := checkFixture(t)
	svc, ctx := h.Server.WorkflowService(), t.Context()
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	item := checkReceipt(0, 1, execution.StatusSucceeded)
	apply := func() string {
		t.Helper()
		if err := svc.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{item}); err != nil {
			t.Fatal(err)
		}
		var evidence string
		if err := tx.QueryRowContext(ctx, `SELECT jsonb_build_array(check_status,check_details,
 (SELECT count(*) FROM delivery_v2_events WHERE project_id='p'))::text
 FROM delivery_v2_plan_items WHERE id='i'`).Scan(&evidence); err != nil {
			t.Fatal(err)
		}
		return evidence
	}
	if apply() != apply() {
		t.Fatal("replaying an identical check changed the timestamp, result or event count")
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_events WHERE project_id='p' AND status='passed'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("events=%d err=%v", n, err)
	}
}
