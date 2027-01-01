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
 UPDATE delivery_v2_plan_items SET check_status='running',check_details='{"totalChecks":1,"checks":[]}',to_version='v1',to_version_id='one' WHERE id='i';
 INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,version,version_id,product,last_execution_id)
 SELECT environment_id,service_name,target_key,to_version,to_version_id,'sample',execution_id FROM delivery_v2_plan_items WHERE id='i'`)
	run.ID, run.Kind = "v", execution.KindDeliveryVerify
	return h, run
}

func checkReceipt(env string, index, total int, status string) execution.TerminalTarget {
	id := fmt.Sprintf("check-%d", index)
	step := &execution.Step{ID: id, RunID: "v", ExecutorType: "serviceCheck",
		Input: json.RawMessage(fmt.Sprintf(`{"envId":%q,"projectId":"p","product":"sample","paramSnapshotId":"checks","targetKind":"host","serviceName":"svc","versionId":"one","version":"v1","checkIndex":%d,"totalChecks":%d,
 "check":{"name":"存活","kind":"tcp","target":"port-%d","execution":"platform"}}`, env, index, total, index))}
	target := &execution.Target{ID: "result-" + id, StepID: id, RunID: "v", TargetKind: execution.TargetHost, TargetKey: "host:h", ServiceName: "svc", Status: status}
	return execution.TerminalTarget{Step: step, Target: target}
}

func TestDeliveryCheckSlotsPostgres(t *testing.T) {
	h, run := checkFixture(t)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET check_details='{"startedAt":"2020-05-04T03:02:01.123456Z","totalChecks":2,"checks":[]}' WHERE id='i'`)
	svc, ctx := h.Server.Workflows, t.Context()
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
	checkedAt := map[int]string{}
	read := func(want string, events int) {
		t.Helper()
		var state, inventory string
		var n int
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT check_status,check_details,
 (SELECT last_check_status FROM delivery_live_inventory WHERE environment_id=$1 AND service_name='svc' AND target_key='host:h'),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id='p' AND event_type='item.updated')
 FROM delivery_v2_plan_items WHERE id='i' AND check_details->>'totalChecks'='2'
 AND (check_details->>'startedAt')::timestamptz='2020-05-04T03:02:01.123456Z'::timestamptz
 AND (check_details->>'checkedAt')::timestamptz BETWEEN (check_details->>'startedAt')::timestamptz AND clock_timestamp()
 AND check_details#>>'{checks,0,checkIndex}'='0' AND check_details#>>'{checks,1,checkIndex}'='1'`, run.EnvID).Scan(&state, &raw, &inventory, &n); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Checks    []workflow.CheckOutcome `json:"checks"`
			CheckedAt string                  `json:"checkedAt"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if prior, seen := checkedAt[events]; seen && result.CheckedAt != prior {
			t.Fatalf("duplicate or stale receipt moved finish from %s to %s", prior, result.CheckedAt)
		}
		checkedAt[events] = result.CheckedAt
		if state != want || inventory != want || n != events || len(result.Checks) != 2 ||
			result.Checks[0].Target != "port-0" || result.Checks[1].Target != "port-1" ||
			!result.Checks[0].Passed || result.Checks[1].Passed != (want == "passed") {
			t.Fatalf("plan=%s inventory=%s events=%d checks=%+v", state, inventory, n, result.Checks)
		}
	}
	// Identical labels and kinds, distinct checks. Deliver the failure
	// first, then replay in the reverse order before the retry succeeds.
	failed := checkReceipt(h.EnvID, 1, 2, execution.StatusFailed)
	passed := checkReceipt(h.EnvID, 0, 2, execution.StatusSucceeded)
	apply(failed, passed)
	read("failed", 2)
	apply(passed, failed)
	read("failed", 2)
	retry := checkReceipt(h.EnvID, 1, 2, execution.StatusSucceededWithWarnings)
	retry.Target.AttemptCount = 2
	apply(retry)
	read("passed", 3)
	failed.Target.AttemptCount = 1
	apply(failed)
	read("passed", 3)
}

func TestDeliveryCheckFrozenCountPostgres(t *testing.T) {
	h, run := checkFixture(t)
	svc, ctx := h.Server.Workflows, t.Context()
	for _, tc := range []struct {
		name, stored string
		count        int
	}{
		{"missing count", `{"checks":[]}`, 2},
		{"different count", `{"totalChecks":2,"checks":[]}`, 1},
		{"missing index", `{"totalChecks":2,"checks":[{"name":"存活","kind":"tcp","target":"port-1","passed":true}]}`, 2},
		{"out of range", `{"totalChecks":2,"checks":[{"checkIndex":2,"passed":true}]}`, 2},
		{"duplicate index", `{"totalChecks":3,"checks":[{"checkIndex":1,"passed":true},{"checkIndex":1,"passed":true}]}`, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET check_details=$1::jsonb WHERE id='i'`, tc.stored); err != nil {
				t.Fatal(err)
			}
			item := checkReceipt(h.EnvID, 0, tc.count, execution.StatusSucceeded)
			if err := svc.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{item}); err != nil {
				t.Fatal(err)
			}
			var intact bool
			if err := tx.QueryRowContext(ctx, `SELECT check_status='running' AND check_details=$1::jsonb
 AND NOT EXISTS (SELECT FROM delivery_v2_events WHERE project_id='p')
 AND NOT EXISTS (SELECT FROM delivery_live_inventory WHERE service_name='svc' AND last_check_at IS NOT NULL)
 FROM delivery_v2_plan_items WHERE id='i'`, tc.stored).Scan(&intact); err != nil || !intact {
				t.Errorf("inconsistent receipts changed plan, inventory or events: intact=%t err=%v", intact, err)
			}
		})
	}
}

func TestDeliveryCheckReplayPostgres(t *testing.T) {
	h, run := checkFixture(t)
	svc, ctx := h.Server.Workflows, t.Context()
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	item := checkReceipt(h.EnvID, 0, 1, execution.StatusSucceeded)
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
	first := apply()
	if replay := apply(); replay != first {
		t.Fatal("replaying an identical check changed the timestamp, result or event count")
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_events WHERE project_id='p' AND status='passed'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("events=%d err=%v", n, err)
	}
}
