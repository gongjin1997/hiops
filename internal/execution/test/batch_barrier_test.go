package execution_test

import (
	"slices"
	"testing"
	"time"

	"hiops/internal/execution"
)

// One pending peer is in the same batch as an unresolved result. It must
// still run, but the next batch must wait for a real or manual decision.
func TestBatchUnconfirmedBarrierPostgres(t *testing.T) {
	for _, status := range []string{execution.StatusUnconfirmed, execution.StatusManualIntervention} {
		for _, outcome := range []string{"confirm", "abandon", "receipt"} {
			t.Run(status+"/"+outcome, func(t *testing.T) {
				s := admissionService(t)
				hosts := cancelHosts(3)
				var dispatched []string
				received := false
				s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
					dispatched = append(dispatched, d.TargetKey)
					if d.TargetKey == hosts[0] {
						return execution.DispatchResult{Done: true, Status: status, ExternalRef: "job-000"}, nil
					}
					return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
				}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
					if q.TargetKey != hosts[0] || q.ExternalRef != "job-000" {
						t.Fatalf("unexpected query %s %s", q.TargetKey, q.ExternalRef)
					}
					if received {
						return execution.QueryResult{Done: true, Status: execution.StatusSucceeded}, nil
					}
					return execution.QueryResult{Status: execution.StatusRunning}, nil
				}})
				req := admissionRequest(t, hosts)
				req.Steps[0].Policy = execution.StepPolicy{BatchSize: 2, MaxConcurrency: 1}
				run, err := s.CreateRun(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				run = advanceProbe(t, s, run)
				if run.Status != execution.StatusRunning || !slices.Equal(dispatched, hosts[:1]) {
					t.Fatalf("first target: run=%s dispatched=%v", run.Status, dispatched)
				}
				run = advanceProbe(t, s, run)
				if !slices.Equal(dispatched, hosts[:2]) {
					t.Fatalf("same-batch peer blocked: %v", dispatched)
				}
				// Several passes before verification must not cross the barrier.
				for i := 0; i < 2; i++ {
					run = advanceProbe(t, s, run)
				}
				step := run.Steps[0]
				if !slices.Equal(dispatched, hosts[:2]) || step.Targets[2].AttemptCount != 0 || step.Targets[2].Status != execution.StatusPending || run.Status != status || step.Status != status || resolutionLocks(t, s, run.ID) != 3 {
					t.Fatalf("unresolved batch: run=%s step=%s dispatched=%v", run.Status, step.Status, dispatched)
				}
				in := execution.ResolutionInput{StepID: step.ID, TargetID: step.Targets[0].ID}
				switch outcome {
				case "confirm":
					run, err = s.ConfirmSucceeded(t.Context(), run.EnvID, run.ID, in)
				case "abandon":
					run, err = s.AbandonTarget(t.Context(), run.EnvID, run.ID, in)
				case "receipt":
					received = true
					if status == execution.StatusManualIntervention {
						run, err = s.ReconcileTarget(t.Context(), run.EnvID, run.ID, in)
					} else {
						run = advanceProbe(t, s, run)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if run.Status != execution.StatusRunning || run.Steps[0].Status != execution.StatusRunning || len(dispatched) != 2 {
					t.Fatalf("after resolution: run=%s step=%s dispatched=%v", run.Status, run.Steps[0].Status, dispatched)
				}
				run = advanceProbe(t, s, run)
				last := run.Steps[0].Targets[2]
				if outcome == "abandon" {
					if run.Status != execution.StatusFailed || last.Status != execution.StatusCancelled || last.AttemptCount != 0 || len(dispatched) != 2 {
						t.Fatalf("abandoned: run=%s last=%s dispatched=%v", run.Status, last.Status, dispatched)
					}
				} else if run.Status != execution.StatusSucceeded || last.AttemptCount != 1 || !slices.Equal(dispatched, hosts) {
					t.Fatalf("resolved: run=%s last=%s dispatched=%v", run.Status, last.Status, dispatched)
				}
				if resolutionLocks(t, s, run.ID) != 0 {
					t.Fatal("terminal run retained its locks")
				}
			})
		}
	}
}

func runDue(t *testing.T, s *execution.Service, id string) time.Time {
	t.Helper()
	var due time.Time
	if err := s.DB.QueryRowContext(t.Context(), "SELECT due FROM exec_runs WHERE id=$1", id).Scan(&due); err != nil {
		t.Fatal(err)
	}
	return due
}

func TestPendingBatchRetryDuePostgres(t *testing.T) {
	for _, mode := range []string{"retry", "deadline", "start delay", "same batch"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				return execution.DispatchResult{Done: true, Status: execution.StatusFailed}, nil
			}})
			req := admissionRequest(t, cancelHosts(2))
			policy := execution.StepPolicy{BatchSize: 1, MaxConcurrency: 1, RetryCount: 1, RetryIntervalSeconds: 3600}
			switch mode {
			case "deadline":
				req.Policy.OverallTimeoutSeconds = 1800
			case "start delay":
				policy.StartAfterSeconds = 600
			case "same batch":
				policy.BatchSize = 2
			}
			req.Steps[0].Policy = policy
			run, err := s.CreateRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			run = advanceProbe(t, s, run)
			st := run.Steps[0]
			if run.Status != execution.StatusRunning || st.Targets[1].Status != execution.StatusPending {
				t.Fatalf("status=%s peer=%s", run.Status, st.Targets[1].Status)
			}
			due := runDue(t, s, run.ID)
			want := st.Targets[0].NextRetryAt
			switch mode {
			case "deadline":
				want = run.Deadline
			case "start delay":
				start := st.StartedAt.Add(600 * time.Second)
				want = &start
			case "same batch":
				if due.After(run.UpdatedAt) {
					t.Fatalf("ready peer postponed to %s", due)
				}
				return
			}
			if want == nil || !due.Equal(*want) {
				t.Fatalf("scheduled %v, want %v", due, want)
			}
			if n, err := s.AdvanceBatch(t.Context(), run.EnvID, execution.AdvanceConfig{}); err != nil || n != 0 {
				t.Fatalf("advanced early: changed=%d err=%v", n, err)
			}
			again, err := s.GetRun(t.Context(), run.EnvID, run.ID)
			if err != nil || !again.UpdatedAt.Equal(run.UpdatedAt) {
				t.Fatalf("polled before due: %v", err)
			}
		})
	}
}

func TestBatchResolutionStopPostgres(t *testing.T) {
	for _, mode := range []string{"failure", "cancel", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			hosts := cancelHosts(3)
			req := admissionRequest(t, hosts)
			req.Steps[0].Policy = execution.StepPolicy{BatchSize: 2}
			var sent []string
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				sent = append(sent, d.TargetKey)
				status := execution.StatusSucceeded
				if d.TargetKey == hosts[0] {
					status = execution.StatusUnconfirmed
				} else if mode == "failure" {
					status = execution.StatusFailed
				}
				return execution.DispatchResult{Done: true, Status: status}, nil
			}})
			run, err := s.CreateRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			run = advanceProbe(t, s, run)
			switch mode {
			case "cancel":
				run, err = s.CancelRun(t.Context(), run.EnvID, run.ID, execution.ResolutionInput{})
				if err != nil {
					t.Fatal(err)
				}
			case "timeout":
				retrySQL(t, s, "UPDATE exec_runs SET deadline=now()-interval '1 minute' WHERE id=$1", run.ID)
			case "failure":
				if run.Status != execution.StatusRunning || runDue(t, s, run.ID).After(run.UpdatedAt) {
					t.Fatalf("postponed required stop, status=%s", run.Status)
				}
			}
			run = advanceProbe(t, s, run)
			st := run.Steps[0]
			wantLocks := len(hosts)
			if mode == "cancel" {
				// Explicit cancellation releases already closed targets.
				wantLocks = 1
				var held string
				if err := s.DB.QueryRowContext(t.Context(), "SELECT target_key FROM exec_target_locks WHERE run_id=$1", run.ID).Scan(&held); err != nil || held != hosts[0] {
					t.Fatalf("held=%s err=%v", held, err)
				}
			}
			locks := resolutionLocks(t, s, run.ID)
			if run.Status != execution.StatusUnconfirmed || st.Targets[2].Status != execution.StatusCancelled || !slices.Equal(sent, hosts[:2]) || locks != wantLocks {
				t.Fatalf("run=%s last=%s dispatched=%v locks=%d", run.Status, st.Targets[2].Status, sent, locks)
			}
			resolved, err := s.ConfirmSucceeded(t.Context(), run.EnvID, run.ID, execution.ResolutionInput{TargetID: st.Targets[0].ID})
			want := execution.StatusCancelled
			if mode == "failure" {
				want = execution.StatusFailed
			}
			if err != nil || resolved.Status != want || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("result=%s err=%v", resolved.Status, err)
			}
		})
	}
}
