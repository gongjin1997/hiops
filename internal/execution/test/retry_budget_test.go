package execution_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"hiops/internal/execution"
)

func TestStoppedRetryBudgetPostgres(t *testing.T) {
	ctx := t.Context()
	s := admissionService(t)
	req := admissionRequest(t, []string{"paused"})
	req.Steps[0].Policy.RetryCount = 3
	run, err := s.CreateRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	in := execution.ResolutionInput{ActorID: "operator"}
	if _, err := s.CancelRun(ctx, run.EnvID, run.ID, in); err != nil {
		t.Fatal(err)
	}
	retried, err := s.RetryRun(ctx, run.EnvID, run.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if max := retried.Steps[0].Targets[0].MaxAttempts; max != 1 {
		t.Fatalf("manual retry reopened %d attempts", max)
	}
	closed := 0
	s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error {
		closed++
		return nil
	})
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "failed after stop"}, nil
	}})
	got := advanceProbe(t, s, retried)
	tgt := got.Steps[0].Targets[0]
	var scheduled int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='target.retry_scheduled'`, run.ID).Scan(&scheduled); err != nil {
		t.Fatal(err)
	}
	if got.Status != execution.StatusFailed || tgt.FinishedAt == nil || tgt.NextRetryAt != nil || scheduled != 0 || closed != 1 {
		t.Errorf("exhausted run=%s finished=%v retry=%v scheduled=%d closed=%d", got.Status, tgt.FinishedAt, tgt.NextRetryAt, scheduled, closed)
	}
}

func TestToleranceStopsQueuedRetriesPostgres(t *testing.T) {
	for _, tc := range []struct {
		name                string
		failFast, withBatch bool
	}{
		{"stop batch and retry", true, true}, {"stop only remaining retry", true, false}, {"continue", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failFast := tc.failFast
			ctx := t.Context()
			s := admissionService(t)
			hosts := []string{"failed", "retrying"}
			if tc.withBatch {
				hosts = append(hosts, "next")
			}
			req := admissionRequest(t, hosts)
			req.Steps[0].Policy = execution.StepPolicy{BatchSize: 2, RetryCount: 1, RetryIntervalSeconds: 600, CancelOthersOnFailure: &failFast}
			sent := map[string]int{}
			closed := map[string]int{}
			s.OnTargetsTerminal = eachTerminalTarget(func(_ context.Context, _ *sql.Tx, _ execution.Run, _ execution.Step, tgt execution.Target) error {
				closed[tgt.TargetKey]++
				return nil
			})
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				sent[d.TargetKey]++
				switch d.TargetKey {
				case "failed":
					return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "exhausted"}, nil
				case "retrying":
					if d.AttemptNo == 1 {
						return execution.DispatchResult{ExternalRef: "job"}, nil
					}
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
			}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "first failure"}, nil
			}})
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			run = advanceProbe(t, s, run)
			retrySQL(t, s, `UPDATE exec_targets SET next_retry_at=now()-interval '1 second' WHERE run_id=$1 AND target_key='failed'`, run.ID)
			// The first target exhausts its budget at the same time that the other
			// reports a failure eligible for a delayed retry.
			run = advanceProbe(t, s, run)
			var due time.Time
			if err := s.DB.QueryRowContext(ctx, `SELECT due FROM exec_runs WHERE id=$1`, run.ID).Scan(&due); err != nil {
				t.Fatal(err)
			}
			if failFast && due.After(run.UpdatedAt) {
				t.Errorf("closure waiting for retry timer: due=%v updated=%v", due, run.UpdatedAt)
			}
			run = advanceProbe(t, s, run)
			if !failFast {
				retrySQL(t, s, `UPDATE exec_targets SET next_retry_at=now()-interval '1 second' WHERE run_id=$1 AND target_key='retrying'`, run.ID)
				run = advanceProbe(t, s, run)
				run = advanceProbe(t, s, run)
			}
			if run.Status != execution.StatusFailed || sent["failed"] != 2 || closed["failed"] != 1 || closed["retrying"] != 1 || tc.withBatch && closed["next"] != 1 {
				t.Errorf("status=%s sent=%v closed=%v due=%s", run.Status, sent, closed, due)
			}
			tgt := run.Steps[0].Targets[1]
			if failFast {
				if sent["retrying"] != 1 || sent["next"] != 0 || tgt.NextRetryAt != nil || tgt.MaxAttempts != 1 || tgt.FinishedAt == nil || tgt.ErrorMessage != "first failure" || tc.withBatch && run.Steps[0].Targets[2].Status != execution.StatusCancelled {
					t.Errorf("failure threshold left more work: sent=%v retry=%v budget=%d", sent, tgt.NextRetryAt, tgt.MaxAttempts)
				}
			} else if sent["retrying"] != 2 || sent["next"] != 1 || tgt.Status != execution.StatusSucceeded {
				t.Errorf("cancellation disabled: sent=%v retry=%s", sent, tgt.Status)
			}
		})
	}
}
