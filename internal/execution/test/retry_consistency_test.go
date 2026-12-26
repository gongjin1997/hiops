package execution_test

import (
	"errors"
	"testing"

	"hiops/internal/execution"
)

func retrySQL(t *testing.T, s *execution.Service, statement string, args ...any) {
	t.Helper()
	if _, err := s.DB.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

// Model a completed, failed execution with no outstanding instance locks.
// Real executor and delivery integration tests exercise the same retry path.
func failedProbeRun(t *testing.T, steps ...execution.StepSpec) (*execution.Service, execution.Run) {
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
