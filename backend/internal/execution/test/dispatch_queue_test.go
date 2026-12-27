package execution_test

import (
	"slices"
	"strings"
	"testing"

	"hiops/internal/execution"
)

// The phase-one reservation covers the batch. An earlier synchronous call
// can consume the budget or allow an operator to stop the run before the
// next call has even started. Run these interleavings without timer sleeps.
func TestQueuedDispatchGuardPostgres(t *testing.T) {
	for _, mode := range []string{"local stop", "other worker stop", "overall timeout", "step timeout"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := admissionService(t)
			another := execution.NewService(execution.Options{DB: s.DB, Registry: s.Registry})
			req := admissionRequest(t, []string{"first", "second", "third"})
			req.Policy.OverallTimeoutSeconds = 600
			req.Steps[0].Policy.TimeoutSeconds = 60
			var sent []string
			var polls int
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				sent = append(sent, d.TargetKey)
				if d.TargetKey == "first" {
					switch mode {
					case "local stop", "other worker stop":
						actor := s
						if mode == "other worker stop" {
							actor = another
							// No external reference has been returned for any of the three targets.
							if _, err := another.AdvanceRun(ctx, d.RunID); err != nil {
								t.Fatal(err)
							}
						}
						stopped, err := actor.CancelRun(ctx, d.EnvID, d.RunID, execution.ResolutionInput{ActorID: "operator"})
						if err != nil {
							t.Fatal(err)
						}
						if stopped.Status != execution.StatusUnconfirmed {
							t.Errorf("stopped while first dispatch still pending: %s", stopped.Status)
						}
						var held int
						if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id=$1 AND target_key='first'`, d.RunID).Scan(&held); err != nil || held != 1 {
							t.Errorf("active lock lost: %d %v", held, err)
						}
					case "overall timeout":
						retrySQL(t, s, `UPDATE exec_runs SET deadline=now()-interval '1 second' WHERE id=$1`, d.RunID)
					case "step timeout":
						retrySQL(t, s, `UPDATE exec_targets SET deadline=now()-interval '1 second' WHERE run_id=$1 AND target_key<>'first'`, d.RunID)
					}
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "committed"}, nil
			}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				polls++
				return execution.QueryResult{Done: false, Status: execution.StatusRunning}, nil
			}})
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			got := advanceProbe(t, s, run)
			if !slices.Equal(sent, []string{"first"}) || polls != 0 {
				t.Errorf("sent=%q queries without a reference=%d", sent, polls)
			}
			if got.Status != execution.StatusCancelled || got.FinishedAt == nil {
				t.Errorf("run status=%s finished=%v", got.Status, got.FinishedAt)
			}
			for _, tgt := range got.Steps[0].Targets {
				want := execution.StatusCancelled
				if tgt.TargetKey == "first" {
					want = execution.StatusSucceeded
				}
				if tgt.Status != want || tgt.FinishedAt == nil || len(tgt.Attempts) != 1 || tgt.Attempts[0].Status != want || tgt.Attempts[0].FinishedAt == nil || tgt.NextRetryAt != nil {
					t.Errorf("target %s: status=%s finished=%v attempts=%+v", tgt.TargetKey, tgt.Status, tgt.FinishedAt, tgt.Attempts)
				}
				if tgt.TargetKey != "first" && strings.Contains(mode, "timeout") && !strings.Contains(tgt.ErrorMessage, "超时") {
					t.Errorf("missing timeout reason: %q", tgt.ErrorMessage)
				}
			}
			if sentBefore := len(sent); advanceProbe(t, s, got).Status != execution.StatusCancelled || len(sent) != sentBefore {
				t.Error("later advance restarted a stopped dispatch")
			}
			var held int
			if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id=$1`, run.ID).Scan(&held); err != nil || held != 0 {
				t.Errorf("terminal locks=%d err=%v", held, err)
			}
		})
	}
}
