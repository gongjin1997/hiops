package execution_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"hiops/internal/execution"
)

// An executor may return a durable job reference and an error when the
// acknowledgement is incomplete. Reconcile it before any further send.
func TestDispatchErrorWithReferencePostgres(t *testing.T) {
	for _, mode := range []string{"accepted", "contradictory", "cancelled in flight"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			sends, polls := 0, 0
			probe := &cancelRecordingExecutor{customProbeExecutor: customProbeExecutor{typ: "admissionProbe", hosts: true,
				hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
					sends++
					if mode == "cancelled in flight" {
						if _, err := s.CancelRun(t.Context(), d.EnvID, d.RunID, execution.ResolutionInput{}); err != nil {
							t.Fatal(err)
						}
					}
					return execution.DispatchResult{Done: mode == "contradictory", Status: execution.StatusFailed, ExternalRef: "active-001", Receipt: []byte(`{"job":1}`)}, errors.New("incomplete response")
				}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
					polls++
					if q.ExternalRef != "active-001" || string(q.Receipt) != `{"job": 1}` {
						t.Errorf("missing evidence for %s: %s", q.ExternalRef, q.Receipt)
					}
					return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "job failed"}, nil
				}}}
			s.Registry.MustRegister(probe)
			run, err := s.CreateRun(t.Context(), admissionRequest(t, []string{"one"}))
			if err != nil {
				t.Fatal(err)
			}
			run = advanceProbe(t, s, run)
			tgt := run.Steps[0].Targets[0]
			if run.Status != execution.StatusUnconfirmed || tgt.Status != execution.StatusUnconfirmed || tgt.ExternalRef != "active-001" || tgt.Attempts[0].Status != tgt.Status || tgt.Attempts[0].ExternalRef != tgt.ExternalRef || tgt.NextRetryAt != nil || tgt.Attempts[0].FinishedAt != nil || resolutionLocks(t, s, run.ID) != 1 {
				t.Fatalf("run=%s ref=%s retry=%v", run.Status, tgt.ExternalRef, tgt.NextRetryAt)
			}
			refs := probe.cancelRefs()
			if mode == "cancelled in flight" {
				if len(refs) != 1 || refs[0] != "active-001" {
					t.Fatalf("missing stop signal: %v", refs)
				}
			} else if len(refs) != 0 {
				t.Fatalf("unexpected stop: %v", refs)
			}
			run = advanceProbe(t, s, run)
			tgt = run.Steps[0].Targets[0]
			if run.Status != execution.StatusFailed || sends != 1 || polls != 1 || tgt.NextRetryAt != nil || tgt.MaxAttempts != 1 || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("status=%s sends=%d polls=%d", run.Status, sends, polls)
			}
		})
	}
}

func TestDispatchOutcomeAtomicPostgres(t *testing.T) {
	for _, mode := range []string{"accepted", "failed", "retry"} {
		for _, tc := range []struct{ name, when string }{
			{"attempt", "UPDATE ON exec_attempts FOR EACH ROW"},
			{"target", "UPDATE ON exec_targets FOR EACH ROW WHEN (OLD.status='running')"},
			{"event", "INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type LIKE 'target.%')"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				s := admissionService(t)
				calls, closed := 0, 0
				s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
					calls++
					if mode == "accepted" {
						return execution.DispatchResult{ExternalRef: "job-1", Message: "accepted"}, nil
					}
					return execution.DispatchResult{}, errors.New("backend refused dispatch")
				}})
				req := admissionRequest(t, []string{"one"})
				if mode != "retry" {
					req.Steps[0].Policy = execution.StepPolicy{}
				}
				run, err := s.CreateRun(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				omitTransition(t, s, tc.when)
				s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error {
					closed++
					return nil
				})
				if _, err := s.AdvanceRun(t.Context(), run.ID); err == nil {
					t.Fatal("accepted a partial dispatch outcome")
				}
				after, err := s.GetRun(t.Context(), run.EnvID, run.ID)
				if err != nil || calls != 1 || closed != 0 || after.Status != execution.StatusRunning || resolutionLocks(t, s, run.ID) != 1 {
					t.Fatalf("run=%s calls=%d closed=%d err=%v", after.Status, calls, closed, err)
				}
				tgt := after.Steps[0].Targets[0]
				if tgt.Status != execution.StatusRunning || tgt.ExternalRef != "" || tgt.NextRetryAt != nil || tgt.FinishedAt != nil || tgt.Attempts[0].Status != tgt.Status || tgt.Attempts[0].ExternalRef != "" || tgt.Attempts[0].FinishedAt != nil {
					t.Fatalf("partial outcome: status=%s ref=%s retry=%v", tgt.Status, tgt.ExternalRef, tgt.NextRetryAt)
				}
			})
		}
	}
}

func TestDispatchLateStopAfterWriteFailurePostgres(t *testing.T) {
	s := admissionService(t)
	s.DB.SetMaxOpenConns(1)
	run, err := s.CreateRun(t.Context(), admissionRequest(t, []string{"one"}))
	if err != nil {
		t.Fatal(err)
	}
	omitTransition(t, s, "INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='target.dispatched')")
	probe := &cancelRecordingExecutor{customProbeExecutor: customProbeExecutor{typ: "admissionProbe", hosts: true,
		hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
			if _, err := s.CancelRun(t.Context(), d.EnvID, d.RunID, execution.ResolutionInput{}); err != nil {
				t.Fatal(err)
			}
			return execution.DispatchResult{ExternalRef: "late-start"}, nil
		}}}
	s.Registry.MustRegister(probe)
	if _, err := s.AdvanceRun(t.Context(), run.ID); err == nil {
		t.Fatal("omitted acknowledgement event")
	}
	refs := probe.cancelRefs()
	if len(refs) != 1 || refs[0] != "late-start" {
		t.Fatalf("lost previously committed cancel: %v", refs)
	}
	got, err := s.GetRun(t.Context(), run.EnvID, run.ID)
	if err != nil || got.Status != execution.StatusUnconfirmed || got.Steps[0].Targets[0].ExternalRef != "" || resolutionLocks(t, s, run.ID) != 1 {
		t.Fatalf("partial acknowledgement: run=%s err=%v", got.Status, err)
	}
}
