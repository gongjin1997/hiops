package execution_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"hiops/internal/execution"
)

// Hold only this test schema's steps table. A concurrent reader can fetch
// the run header, but not the steps, until the whole transition commits.
func TestRunSnapshotPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s := admissionService(t)
	run, err := s.CreateRun(ctx, admissionRequest(t, []string{"one"}))
	if err != nil {
		t.Fatal(err)
	}
	writer, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, `LOCK TABLE exec_steps IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE exec_runs SET status='succeeded',finished_at=now() WHERE id=$1`,
		`UPDATE exec_steps SET status='succeeded',finished_at=now() WHERE run_id=$1`,
		`UPDATE exec_targets SET status='succeeded',attempt_count=1,finished_at=now() WHERE run_id=$1`,
		`INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,finished_at)
 SELECT 'one',run_id,step_id,id,1,'succeeded',now() FROM exec_targets WHERE run_id=$1`,
		`DELETE FROM exec_target_locks WHERE run_id=$1`,
	} {
		if _, err := writer.ExecContext(ctx, q, run.ID); err != nil {
			t.Fatal(err)
		}
	}
	type readResult struct {
		run execution.Run
		err error
	}
	done := make(chan readResult, 1)
	go func() {
		got, readErr := s.GetRun(ctx, run.EnvID, run.ID)
		done <- readResult{got, readErr}
	}()
	for {
		var blocked bool
		err := writer.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation='exec_steps'::regclass
    AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case before := <-done:
			t.Fatalf("reader did not wait for the steps: %v", before.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	check := func(got execution.Run, err error, status string, attempts int) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		st := got.Steps[0]
		tgt := st.Targets[0]
		if got.Status != status || st.Status != status || tgt.Status != status || tgt.AttemptCount != attempts || len(tgt.Attempts) != attempts {
			t.Errorf("mixed observation: run=%s step=%s target=%s attempts=%d/%d", got.Status, st.Status, tgt.Status, tgt.AttemptCount, len(tgt.Attempts))
		}
	}
	select {
	case first := <-done:
		check(first.run, first.err, execution.StatusPending, 0)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	current, err := s.GetRun(ctx, run.EnvID, run.ID)
	check(current, err, execution.StatusSucceeded, 1)
}

func TestAdvanceCommittedPostgres(t *testing.T) {
	s, counter := countedExecution(t)
	ctx := t.Context()
	create := func(host string) execution.Run {
		t.Helper()
		run, err := s.CreateRun(ctx, admissionRequest(t, []string{host}))
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	pending := create("first")
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	counter.calls.Store(0)
	if got := s.AdvanceCommitted(stopped, pending); got.ID != pending.ID || got.Status != execution.StatusPending || counter.calls.Load() != 0 {
		t.Fatal("advanced after disconnect")
	}
	got := s.AdvanceCommitted(ctx, pending)
	if got.ID != pending.ID || got.Status != execution.StatusSucceeded || len(got.Steps[0].Targets[0].Attempts) != 1 {
		t.Fatalf("missing final result: %s", got.Status)
	}
	// Do not immediately query unresolved siblings of a scoped resolution.
	for _, status := range []string{execution.StatusSucceeded, execution.StatusManualIntervention, execution.StatusUnconfirmed} {
		got.Status = status
		counter.calls.Store(0)
		if ack := s.AdvanceCommitted(ctx, got); ack.ID != got.ID || ack.Status != status || counter.calls.Load() != 0 {
			t.Fatalf("%s advanced", status)
		}
	}
	// Phase one committed a dispatch. A later failure must not hide that
	// change or falsely suggest submission failed and may be repeated.
	other := create("second")
	s.OnRunTerminal = func(context.Context, *sql.Tx, execution.Run) error { return errors.New("synthetic result failure") }
	ack := s.AdvanceCommitted(ctx, other)
	if ack.Status != execution.StatusRunning || ack.ID != other.ID || ack.Steps[0].Targets[0].AttemptCount != 1 {
		t.Fatalf("lost in-flight attempt: %s", ack.Status)
	}
}
