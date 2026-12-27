package execution_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"hiops/internal/execution"
)

func retrySQL(t testing.TB, s *execution.Service, statement string, args ...any) {
	t.Helper()
	if _, err := s.DB.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

// Model a completed, failed execution with no outstanding instance locks.
// Real executor and delivery integration tests exercise the same retry path.
func failedProbeRun(t testing.TB, steps ...execution.StepSpec) (*execution.Service, execution.Run) {
	t.Helper()
	s := admissionService(t)
	req := admissionRequest(t, []string{"original"})
	if len(steps) > 0 {
		req.Steps = steps
	}
	req.Policy.OverallTimeoutSeconds = 600
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"UPDATE exec_runs SET status='failed',finished_at=now() WHERE id=$1",
		"UPDATE exec_steps SET status='failed',finished_at=now() WHERE run_id=$1",
		"UPDATE exec_targets SET status='failed',attempt_count=1,finished_at=now() WHERE run_id=$1",
		"DELETE FROM exec_target_locks WHERE run_id=$1",
	} {
		retrySQL(t, s, q, run.ID)
	}
	return s, run
}

func TestRetryRejectsChangedObservationPostgres(t *testing.T) {
	for _, tc := range []struct{ name, statement string }{
		{"running", "UPDATE exec_runs SET status='running' WHERE id=$1"},
		{"unconfirmed", "UPDATE exec_targets SET status='unconfirmed' WHERE run_id=$1"},
		{"new attempt", "UPDATE exec_targets SET attempt_count=attempt_count+1 WHERE run_id=$1"},
		{"new external work", "UPDATE exec_targets SET external_ref='job-2' WHERE run_id=$1"},
		{"source", "UPDATE exec_runs SET source_ref='changed' WHERE id=$1"},
		{"actor", "UPDATE exec_runs SET actor='other' WHERE id=$1"},
		{"service", "UPDATE exec_runs SET service_name='changed' WHERE id=$1"},
		{"new budget", "UPDATE exec_runs SET policy_json='{\"overallTimeoutSeconds\":5}' WHERE id=$1"},
		{"new step policy", "UPDATE exec_steps SET policy_json='{\"batchSize\":1}' WHERE run_id=$1"},
		{"different lock", "UPDATE exec_targets SET service_name='changed' WHERE run_id=$1"},
		{"different batch", "UPDATE exec_targets SET batch_index=batch_index+1 WHERE run_id=$1"},
		{"different retry limit", "UPDATE exec_targets SET max_attempts=max_attempts+1 WHERE run_id=$1"},
		{"external query unavailable", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, run := failedProbeRun(t)
			retrySQL(t, s, "UPDATE exec_targets SET external_ref='job-1' WHERE run_id=$1", run.ID)
			queried := false
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				queried = true
				if q.ExternalRef != "job-1" {
					t.Fatal("incorrect original reference")
				}
				if tc.statement == "" {
					return execution.QueryResult{}, errors.New("query unavailable")
				}
				// Another transaction settles or retries the target while the old
				// job is being queried outside the run lock.
				retrySQL(t, s, tc.statement, run.ID)
				return execution.QueryResult{Done: true, Status: execution.StatusFailed}, nil
			}})
			_, err := s.RetryRun(t.Context(), run.EnvID, run.ID, execution.ResolutionInput{ActorID: "operator"})
			if err == nil || !queried {
				t.Fatalf("retry not guarded: queried=%v err=%v", queried, err)
			}
			var events, locks, resets int
			if err := s.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='run.retried'),
 (SELECT count(*) FROM exec_target_locks WHERE run_id=$1),
 (SELECT count(*) FROM exec_targets WHERE run_id=$1 AND (status='pending' OR external_ref=''))`, run.ID).
				Scan(&events, &locks, &resets); err != nil || events+locks+resets != 0 {
				t.Fatalf("rejected retry changed state: events=%d locks=%d resets=%d err=%v", events, locks, resets, err)
			}
		})
	}
}

func TestRetryAttemptHistoryPostgres(t *testing.T) {
	s, run := failedProbeRun(t)
	ctx := t.Context()
	retrySQL(t, s, `INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,message,output_json,finished_at)
 SELECT 'first',run_id,step_id,id,1,status,'first failure','{"info":"output"}',now() FROM exec_targets WHERE run_id=$1`, run.ID)
	before, err := s.GetRun(ctx, run.EnvID, run.ID)
	if err != nil || len(before.Steps[0].Targets[0].Attempts) != 1 {
		t.Fatalf("attempt fixture: %v", err)
	}
	progress, err := s.GetRunProgress(ctx, run.EnvID, run.ID)
	if err != nil || progress.Steps[0].Targets[0].AttemptCount != 1 || len(progress.Steps[0].Targets[0].Attempts) != 0 {
		t.Fatalf("unexpected retry observation: %v", err)
	}
	retry, err := s.PrepareRetry(ctx, progress, execution.ResolutionInput{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A delivery retry needs the current receipts and attempt counters,
	// never the (potentially large) historical command outputs.
	writer, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, "LOCK TABLE exec_attempts IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
		t.Fatal(err)
	}
	updated, err := retry.ApplyTx(ctx, tx)
	if err != nil || updated.ID != run.ID || updated.Status != execution.StatusRunning {
		t.Fatalf("apply during history lock: status=%s err=%v", updated.Status, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	// The public result and any business callback must retain the complete history.
	var callback execution.Run
	in := execution.ResolutionInput{Origin: &execution.ActionOrigin{
		Action: "deploy.stack.retry", ResourceType: "deploy", ResourceID: "stack",
		ApplyTx: func(_ context.Context, _ *sql.Tx, observed execution.Run) error {
			callback = observed
			return nil
		},
	}}
	after, err := s.RetryRun(ctx, run.EnvID, run.ID, in)
	if err != nil || after.Status != execution.StatusRunning || !reflect.DeepEqual(callback, after) ||
		!reflect.DeepEqual(after.Steps[0].Targets[0].Attempts, before.Steps[0].Targets[0].Attempts) {
		t.Fatalf("retry lost history: status=%s err=%v", after.Status, err)
	}
}

func TestRetryRequiresTerminalProbePostgres(t *testing.T) {
	for _, status := range []string{"", "unknown", execution.StatusRunning, execution.StatusPending, execution.StatusUnconfirmed, execution.StatusManualIntervention, execution.StatusFailed, execution.StatusCancelled} {
		t.Run(status, func(t *testing.T) {
			s, run := failedProbeRun(t)
			retrySQL(t, s, "UPDATE exec_targets SET external_ref='job-1' WHERE run_id=$1", run.ID)
			calls := 0
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				calls++
				return execution.QueryResult{Done: true, Status: status}, nil
			}})
			_, err := s.RetryRun(t.Context(), run.EnvID, run.ID, execution.ResolutionInput{})
			if calls != 1 {
				t.Fatalf("queries=%d", calls)
			}
			if execution.IsTerminalStatus(status) {
				if err != nil || resolutionLocks(t, s, run.ID) != 1 {
					t.Fatalf("retry refused: %v", err)
				}
				return
			}
			if !errors.Is(err, execution.ErrRetryProbeFailed) {
				t.Fatalf("accepted ambiguous status %q: %v", status, err)
			}
			latest, err := s.GetRun(t.Context(), run.EnvID, run.ID)
			if err != nil || latest.Status != execution.StatusFailed || latest.Steps[0].Targets[0].ExternalRef != "job-1" || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("probe changed the run, status=%s err=%v", latest.Status, err)
			}
		})
	}
}

// Availability is computed from a server-side snapshot before RetryRun
// takes its per-run lock. The eligibility set must not grow in between.
func TestRetryCheckedSnapshotPostgres(t *testing.T) {
	for _, mode := range []string{"unchanged", "new failed step", "different input"} {
		t.Run(mode, func(t *testing.T) {
			s, run := failedProbeRun(t, dependencyProbe(t, "first"), dependencyProbe(t, "other"))
			retrySQL(t, s, "UPDATE exec_steps SET status='succeeded' WHERE run_id=$1 AND step_key='other'", run.ID)
			retrySQL(t, s, "UPDATE exec_targets SET status='succeeded' WHERE run_id=$1 AND target_key='other'", run.ID)
			checked, err := s.GetRun(t.Context(), run.EnvID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			selected := execution.RetryStepIDs(checked, "")
			if len(selected) != 1 || !selected[checked.Steps[0].ID] {
				t.Fatal("unexpected initial selection")
			}
			switch mode {
			case "new failed step":
				retrySQL(t, s, "UPDATE exec_steps SET status='failed' WHERE run_id=$1 AND step_key='other'", run.ID)
				retrySQL(t, s, "UPDATE exec_targets SET status='failed' WHERE run_id=$1 AND target_key='other'", run.ID)
			case "different input":
				retrySQL(t, s, `UPDATE exec_steps SET input_json='{"hosts":["new"]}' WHERE run_id=$1 AND step_key='first'`, run.ID)
			}
			got, err := s.RetryObservedRun(t.Context(), checked, execution.ResolutionInput{})
			if mode == "unchanged" {
				if err != nil || got.Status != execution.StatusRunning || got.Steps[1].Status != execution.StatusSucceeded || resolutionLocks(t, s, run.ID) != 1 {
					t.Fatalf("retry run=%s err=%v", got.Status, err)
				}
				return
			}
			if !errors.Is(err, execution.ErrRetryStateChanged) || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("changed run accepted: status=%s err=%v", got.Status, err)
			}
			var retried int
			if err := s.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='run.retried'", run.ID).Scan(&retried); err != nil || retried != 0 {
				t.Fatalf("retry events=%d err=%v", retried, err)
			}
		})
	}
}

// Recheck and reset 100 targets after ten failed attempts of 4 KiB each.
// Roll back each business transaction to keep the same input for every run.
func BenchmarkPreparedRetryPostgres(b *testing.B) {
	s, run := failedProbeRun(b, admissionRequest(b, cancelHosts(100)).Steps...)
	ctx := b.Context()
	retrySQL(b, s, "UPDATE exec_targets SET attempt_count=10,max_attempts=10 WHERE run_id=$1", run.ID)
	retrySQL(b, s, `INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,output_json,finished_at)
 SELECT id||'-'||n,run_id,step_id,id,n,status,jsonb_build_object('data',repeat('x',4096)),now()
 FROM exec_targets CROSS JOIN generate_series(1,10) n WHERE run_id=$1`, run.ID)
	b.ReportAllocs()
	for b.Loop() {
		observed, err := s.GetRunProgress(ctx, run.EnvID, run.ID)
		if err != nil {
			b.Fatal(err)
		}
		retry, err := s.PrepareRetry(ctx, observed, execution.ResolutionInput{}, nil)
		if err != nil {
			b.Fatal(err)
		}
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			b.Fatal(err)
		}
		updated, err := retry.ApplyTx(ctx, tx)
		rollbackErr := tx.Rollback()
		if err != nil || rollbackErr != nil || updated.Status != execution.StatusRunning {
			b.Fatalf("status=%s retry=%v rollback=%v", updated.Status, err, rollbackErr)
		}
	}
}
