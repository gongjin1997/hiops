package execution_test

import (
	"hiops/internal/execution"
	"testing"
)

func timedOutProbe(t testing.TB, n int, done *bool) (*execution.Service, *queryCounter, execution.Run) {
	t.Helper()
	s, counter := countedExecution(t)
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		return execution.DispatchResult{ExternalRef: "job-" + d.TargetKey, Message: "accepted", Receipt: []byte(`{"accepted":true}`)}, nil
	}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
		if q.ExternalRef != "job-"+q.TargetKey {
			t.Fatalf("wrong job for %s", q.TargetKey)
		}
		if !*done {
			return execution.QueryResult{Status: execution.StatusRunning}, nil
		}
		return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Message: "completed"}, nil
	}})
	req := admissionRequest(t, cancelHosts(n))
	req.Steps[0].Policy = execution.StepPolicy{RetryCount: 1}
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), "UPDATE exec_targets SET deadline=now()-interval '1 minute' WHERE run_id=$1", run.ID); err != nil {
		t.Fatal(err)
	}
	counter.calls.Store(0)
	return s, counter, run
}

func TestTimeoutBatchPostgres(t *testing.T) {
	for _, mode := range []string{"single", "all", "mixed", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			done := false
			n := 64
			if mode == "single" {
				n = 1
			}
			expired := n
			s, counter, run := timedOutProbe(t, n, &done)
			switch mode {
			case "mixed":
				expired = n / 2
				retrySQL(t, s, "UPDATE exec_targets SET deadline=NULL WHERE run_id=$1 AND ordinal>=$2", run.ID, expired)
			case "cancel":
				var err error
				run, err = s.CancelRun(t.Context(), run.EnvID, run.ID, execution.ResolutionInput{})
				if err != nil {
					t.Fatal(err)
				}
			}
			counter.calls.Store(0)
			run = advanceProbe(t, s, run)
			calls := counter.calls.Load()
			t.Logf("timeout and read back %d targets: %d calls", n, calls)
			if calls > 23 {
				t.Errorf("individual timeout writes: %d calls", calls)
			}
			want := execution.StatusUnconfirmed
			if mode == "mixed" {
				want = execution.StatusRunning
			}
			if run.Status != want || resolutionLocks(t, s, run.ID) != n {
				t.Fatalf("run=%s", run.Status)
			}
			for i, tgt := range run.Steps[0].Targets {
				want := execution.StatusRunning
				if i < expired {
					want = execution.StatusUnconfirmed
				}
				if tgt.Status != want || (mode != "cancel" && tgt.Attempts[0].Status != want) || tgt.FinishedAt != nil || tgt.Attempts[0].FinishedAt != nil || tgt.ExternalRef != "job-"+tgt.TargetKey || tgt.Attempts[0].ExternalRef != tgt.ExternalRef || tgt.Attempts[0].Message != "accepted" {
					t.Errorf("target %s=%s, attempt=%s ref=%s", tgt.TargetKey, tgt.Status, tgt.Attempts[0].Status, tgt.ExternalRef)
					break
				}
			}
			done = true
			counter.calls.Store(0)
			run = advanceProbe(t, s, run)
			calls = counter.calls.Load()
			t.Logf("late results and read back %d targets: %d calls", n, calls)
			if calls > 28 {
				t.Errorf("individual late writes: %d calls", calls)
			}
			if run.Status != execution.StatusSucceeded || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("final run=%s", run.Status)
			}
			for _, tgt := range run.Steps[0].Targets {
				if tgt.AttemptCount != 1 || tgt.Status != execution.StatusSucceeded || tgt.Attempts[0].Status != tgt.Status || tgt.Attempts[0].FinishedAt == nil || tgt.ExternalRef != "job-"+tgt.TargetKey || string(tgt.Receipt) != `{"accepted": true}` {
					t.Fatalf("late target %s=%s attempt count=%d receipt=%s", tgt.TargetKey, tgt.Status, tgt.AttemptCount, tgt.Receipt)
				}
			}
			var timeouts, late, normal int
			err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FILTER(WHERE event_type='target.unconfirmed'),count(*) FILTER(WHERE event_type='target.late_writeback'),count(*) FILTER(WHERE event_type='target.succeeded') FROM exec_events WHERE run_id=$1`, run.ID).Scan(&timeouts, &late, &normal)
			wantTimeouts := expired
			if mode == "cancel" {
				wantTimeouts = 0
			}
			if err != nil || timeouts != wantTimeouts || late != expired || normal != n-expired {
				t.Fatalf("timeouts=%d late=%d normal=%d err=%v", timeouts, late, normal, err)
			}
		})
	}
}

func TestTimeoutBatchAtomicPostgres(t *testing.T) {
	for _, tc := range []struct{ name, when string }{
		{"attempt", "UPDATE ON exec_attempts FOR EACH ROW WHEN (NEW.status='unconfirmed')"},
		{"target", "UPDATE ON exec_targets FOR EACH ROW WHEN (OLD.target_key='node-001' AND NEW.status='unconfirmed')"},
		{"event", "INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='target.unconfirmed')"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := false
			s, _, run := timedOutProbe(t, 3, &done)
			omitTransition(t, s, tc.when)
			if _, err := s.AdvanceRun(t.Context(), run.ID); err == nil {
				t.Fatal("missing timeout write accepted")
			}
			run, err := s.GetRun(t.Context(), run.EnvID, run.ID)
			if err != nil || run.Status != execution.StatusRunning || resolutionLocks(t, s, run.ID) != 3 {
				t.Fatalf("run=%s err=%v", run.Status, err)
			}
			for _, tgt := range run.Steps[0].Targets {
				if tgt.Status != execution.StatusRunning || tgt.Attempts[0].Status != execution.StatusRunning || tgt.ErrorMessage != "" {
					t.Fatalf("partial timeout: %s", tgt.TargetKey)
				}
			}
		})
	}
}
