package execution_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"hiops/internal/execution"
)

func TestOverallDeadlinePostgres(t *testing.T) {
	for _, mode := range []string{"before first start", "delayed", "retry due", "retry waiting", "active sibling"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := admissionService(t)
			req := admissionRequest(t, []string{"first", "second"})
			req.Policy.OverallTimeoutSeconds = 60
			req.Steps[0].Policy = execution.StepPolicy{MaxConcurrency: 1}
			switch mode {
			case "before first start":
				child := admissionRequest(t, []string{"third"}).Steps[0]
				child.Key = "child"
				child.DependsOn = []string{"apply"}
				req.Steps = []execution.StepSpec{child, req.Steps[0]}
			case "delayed":
				req.Steps[0].Policy.StartAfterSeconds = 600
			case "retry due", "retry waiting":
				req.Steps = admissionRequest(t, []string{"first"}).Steps
				req.Steps[0].Policy.RetryIntervalSeconds = 600
			}
			terminal := map[string]int{}
			s.OnTargetsTerminal = eachTerminalTarget(func(_ context.Context, _ *sql.Tx, _ execution.Run, _ execution.Step, tgt execution.Target) error {
				terminal[tgt.TargetKey]++
				return nil
			})
			calls, queries := 0, 0
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				calls++
				if mode == "active sibling" && d.TargetKey == "first" {
					return execution.DispatchResult{ExternalRef: "active"}, nil
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "first failed"}, nil
			}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				queries++
				if q.ExternalRef != "active" {
					t.Errorf("unexpected query for %q", q.ExternalRef)
				}
				return execution.QueryResult{Done: queries > 1, Status: execution.StatusSucceeded}, nil
			}})
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if mode != "before first start" {
				run = advanceProbe(t, s, run)
				var due time.Time
				if err := s.DB.QueryRowContext(ctx, `SELECT due FROM exec_runs WHERE id=$1`, run.ID).Scan(&due); err != nil {
					t.Fatal(err)
				}
				if run.Deadline == nil || due.After(*run.Deadline) {
					t.Errorf("scheduler due %s after overall deadline %v", due, run.Deadline)
				}
				if mode == "retry due" {
					retrySQL(t, s, `UPDATE exec_targets SET next_retry_at=now()-interval '1 second' WHERE run_id=$1`, run.ID)
				}
			}
			retrySQL(t, s, `UPDATE exec_runs SET deadline=now()-interval '1 second' WHERE id=$1`, run.ID)
			before := calls
			run = advanceProbe(t, s, run)
			if calls != before {
				t.Errorf("dispatched after overall deadline: %d -> %d", before, calls)
			}
			if mode == "active sibling" {
				if run.Status != execution.StatusUnconfirmed || run.Steps[0].Targets[0].Status != execution.StatusUnconfirmed || run.Steps[0].Targets[1].Status != execution.StatusCancelled || queries != 1 {
					t.Errorf("in-flight not isolated: run=%s first=%s second=%s queries=%d", run.Status, run.Steps[0].Targets[0].Status, run.Steps[0].Targets[1].Status, queries)
				}
				run = advanceProbe(t, s, run)
				if queries != 2 || calls != 1 || run.Steps[0].Targets[0].Status != execution.StatusSucceeded {
					t.Errorf("late result not reconciled: calls=%d queries=%d", calls, queries)
				}
			}
			want := execution.StatusCancelled
			if strings.HasPrefix(mode, "retry") {
				want = execution.StatusFailed
			}
			if run.Status != want || run.FinishedAt == nil || !strings.Contains(run.ErrorMessage, "超时") {
				t.Errorf("run status=%s reason=%q finished=%v want=%s", run.Status, run.ErrorMessage, run.FinishedAt, want)
			}
			for _, st := range run.Steps {
				for _, tgt := range st.Targets {
					if terminal[tgt.TargetKey] != 1 || tgt.FinishedAt == nil || tgt.NextRetryAt != nil {
						t.Errorf("incomplete terminal callback for %s: status=%s notifications=%d", tgt.TargetKey, tgt.Status, terminal[tgt.TargetKey])
					}
					if want == execution.StatusFailed {
						if tgt.MaxAttempts != 1 || tgt.AttemptCount != 1 || tgt.ErrorMessage != "first failed" {
							t.Errorf("lost failure or retained retry budget: attempts=%d/%d msg=%q", tgt.AttemptCount, tgt.MaxAttempts, tgt.ErrorMessage)
						}
					} else if mode != "active sibling" || tgt.TargetKey != "first" {
						if tgt.Status != execution.StatusCancelled || tgt.AttemptCount != 0 || len(tgt.Attempts) != 0 || !strings.Contains(tgt.ErrorMessage, "超时") {
							t.Errorf("undispatched %s: status=%s attempts=%d reason=%q", tgt.TargetKey, tgt.Status, tgt.AttemptCount, tgt.ErrorMessage)
						}
					}
				}
			}
			var locks, events int
			if err := s.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM exec_target_locks WHERE run_id=$1),
      (SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='run.deadline_reached')`, run.ID).Scan(&locks, &events); err != nil || locks != 0 || events != 1 {
				t.Errorf("locks=%d events=%d err=%v", locks, events, err)
			}
		})
	}
}

func TestDeadlineClosureAtomicPostgres(t *testing.T) {
	ctx := t.Context()
	s := admissionService(t)
	run, err := s.CreateRun(ctx, admissionRequest(t, []string{"a", "b"}))
	if err != nil {
		t.Fatal(err)
	}
	retrySQL(t, s, `UPDATE exec_runs SET deadline=now()-interval '1 second' WHERE id=$1`, run.ID)
	blocked := errors.New("simulated ledger error")
	s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error { return blocked })
	if _, err := s.AdvanceRun(ctx, run.ID); !errors.Is(err, blocked) {
		t.Fatalf("expected callback rollback, got %v", err)
	}
	got, err := s.GetRun(ctx, run.EnvID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != execution.StatusPending || got.ErrorMessage != "" || got.StartedAt != nil || got.Steps[0].Status != execution.StatusPending {
		t.Fatalf("partial expiry: %s, %q", got.Status, got.ErrorMessage)
	}
	for _, target := range got.Steps[0].Targets {
		if target.Status != execution.StatusPending || len(target.Attempts) != 0 {
			t.Fatalf("partial expiry of %s", target.TargetKey)
		}
	}
	s.OnTargetsTerminal = nil
	if got = advanceProbe(t, s, got); got.Status != execution.StatusCancelled || got.StartedAt != nil {
		t.Fatalf("recovery failed: %s started=%v", got.Status, got.StartedAt)
	}
}

func TestDeadlineDoesNotHideSkippedTargetsPostgres(t *testing.T) {
	ctx := t.Context()
	s := admissionService(t)
	req := admissionRequest(t, []string{"failed", "queued"})
	req.Steps[0].Policy = execution.StepPolicy{FailureTolerancePercent: 100, MaxConcurrency: 1}
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
		return execution.DispatchResult{Status: execution.StatusFailed, Done: true, Message: "delivery failed"}, nil
	}})
	run, err := s.CreateRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	run = advanceProbe(t, s, run)
	retrySQL(t, s, `UPDATE exec_runs SET deadline=now()-interval '1 second' WHERE id=$1`, run.ID)
	got := advanceProbe(t, s, run)
	if got.Steps[0].Targets[1].Status != execution.StatusCancelled || execution.IsSuccessLikeStatus(got.Status) || execution.IsSuccessLikeStatus(got.Steps[0].Status) {
		t.Fatalf("missed target was counted as a tolerated failure: run=%s step=%s target=%s", got.Status, got.Steps[0].Status, got.Steps[0].Targets[1].Status)
	}
}
