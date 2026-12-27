package execution_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"hiops/internal/execution"
)

func TestLocalControlAtomicPostgres(t *testing.T) {
	for _, event := range []string{"target", "run"} {
		t.Run(event, func(t *testing.T) {
			s, counter := countedExecution(t)
			ctx := t.Context()
			req := admissionRequest(t, nil)
			req.Steps = []execution.StepSpec{{Key: "start", Name: "起点", ExecutorType: "startStep"}}
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			failed := errors.New("injected local callback failure")
			if event == "target" {
				s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error { return failed })
			} else {
				s.OnRunTerminal = func(context.Context, *sql.Tx, execution.Run) error { return failed }
			}
			if _, err := s.AdvanceRun(ctx, run.ID); !errors.Is(err, failed) {
				t.Fatalf("callback error=%v", err)
			}
			after, err := s.GetRun(ctx, run.EnvID, run.ID)
			if err != nil || after.Status != execution.StatusPending || after.Steps[0].Status != execution.StatusPending || after.Steps[0].Targets[0].AttemptCount != 0 {
				t.Fatalf("control stuck without an external job: status=%s err=%v", after.Status, err)
			}
			s.OnTargetsTerminal = nil
			s.OnRunTerminal = nil
			retrySQL(t, s, "UPDATE exec_runs SET error_count=2,error_message='internal' WHERE id=$1", run.ID)
			counter.calls.Store(0)
			run = advanceProbe(t, s, run)
			t.Logf("control step and detail read: %d calls", counter.calls.Load())
			tgt := run.Steps[0].Targets[0]
			if run.Status != execution.StatusSucceeded || run.ErrorCount != 0 || run.ErrorMessage != "" || len(tgt.Attempts) != 1 || tgt.Attempts[0].Message != "控制步骤已完成" || tgt.Attempts[0].FinishedAt == nil || tgt.ExternalRef != "" {
				t.Fatalf("recovery: status=%s attempts=%d ref=%s", run.Status, tgt.AttemptCount, tgt.ExternalRef)
			}
			var started int
			if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='run.started'", run.ID).Scan(&started); err != nil || started != 1 {
				t.Fatalf("start events=%d err=%v", started, err)
			}
		})
	}
}

func TestLocalControlOverridePostgres(t *testing.T) {
	s := admissionService(t)
	s.DB.SetMaxOpenConns(1)
	req := admissionRequest(t, nil)
	req.Steps = []execution.StepSpec{{Key: "start", ExecutorType: "startStep"}}
	// A registry override with the same type string is still an external
	// executor. It must be able to use the only database connection.
	calls := 0
	s.Registry.MustRegister(&customProbeExecutor{typ: "startStep", hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		calls++
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		run, err := s.GetRun(ctx, d.EnvID, d.RunID)
		if err != nil || run.Steps[0].Targets[0].Status != execution.StatusRunning {
			t.Fatalf("missing committed reservation: %v", err)
		}
		return execution.DispatchResult{Done: true, Status: execution.StatusSucceededWithWarnings, Message: "custom"}, nil
	}})
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	run = advanceProbe(t, s, run)
	if run.Status != execution.StatusSucceededWithWarnings || calls != 1 {
		t.Fatalf("status=%s calls=%d", run.Status, calls)
	}
}

func TestLocalControlLegacyCollectionPostgres(t *testing.T) {
	s := admissionService(t)
	req := admissionRequest(t, nil)
	req.Steps = []execution.StepSpec{{Key: "file-collect", ExecutorType: "startStep", Input: []byte(`{"path":"/demo","hosts":["demo"]}`), Policy: execution.StepPolicy{RetryCount: 1, RetryIntervalSeconds: 60}}}
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	closed := 0
	s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error {
		closed++
		return nil
	})
	run = advanceProbe(t, s, run)
	tgt := run.Steps[0].Targets[0]
	if run.Status != execution.StatusRunning || tgt.Status != execution.StatusFailed || tgt.FinishedAt != nil || tgt.NextRetryAt == nil || closed != 0 {
		t.Fatalf("legacy retry status=%s next=%v callbacks=%d", run.Status, tgt.NextRetryAt, closed)
	}
	retrySQL(t, s, "UPDATE exec_targets SET next_retry_at=now() WHERE run_id=$1", run.ID)
	run = advanceProbe(t, s, run)
	if run.Status != execution.StatusFailed || run.Steps[0].Targets[0].AttemptCount != 2 || closed != 1 {
		t.Fatalf("legacy final status=%s callbacks=%d", run.Status, closed)
	}
}
