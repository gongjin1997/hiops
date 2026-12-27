package execution_test

import (
	"context"
	"database/sql"
	"testing"

	"hiops/internal/execution"
)

func omitTransition(t *testing.T, s *execution.Service, when string) {
	t.Helper()
	retrySQL(t, s, `CREATE FUNCTION omit_transition() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
    CREATE TRIGGER omit BEFORE `+when+` EXECUTE FUNCTION omit_transition()`)
}

func TestStateStartAtomicPostgres(t *testing.T) {
	for _, tc := range []struct{ name, when string }{
		{"run", "UPDATE ON exec_runs FOR EACH ROW WHEN (OLD.status='pending' AND NEW.status='running')"},
		{"step", "UPDATE ON exec_steps FOR EACH ROW WHEN (OLD.status='pending' AND NEW.status='running')"},
		{"run event", "INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='run.started')"},
		{"step event", "INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='step.started')"},
		{"scheduled", "UPDATE ON exec_runs FOR EACH ROW WHEN (OLD.status='running' AND NEW.status='running')"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := admissionService(t)
			dispatched := 0
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
				dispatched++
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
			}})
			run, err := s.CreateRun(t.Context(), admissionRequest(t, []string{"one"}))
			if err != nil {
				t.Fatal(err)
			}
			omitTransition(t, s, tc.when)
			if _, err := s.AdvanceRun(t.Context(), run.ID); err == nil {
				t.Fatal("dispatched without a complete start record")
			}
			got, err := s.GetRun(t.Context(), run.EnvID, run.ID)
			if err != nil || dispatched != 0 || got.Status != execution.StatusPending || got.StartedAt != nil || got.Steps[0].StartedAt != nil || got.Steps[0].Targets[0].AttemptCount != 0 || resolutionLocks(t, s, run.ID) != 1 {
				t.Fatalf("start partially committed: run=%s dispatched=%d err=%v", got.Status, dispatched, err)
			}
		})
	}
}

func TestStateFinishAtomicPostgres(t *testing.T) {
	for _, tc := range []struct{ name, table, when string }{
		{"run", "exec_runs", "UPDATE ON exec_runs FOR EACH ROW WHEN (NEW.status='succeeded')"},
		{"step", "exec_steps", "UPDATE ON exec_steps FOR EACH ROW WHEN (NEW.status='succeeded')"},
		{"run event", "exec_events", "INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='run.succeeded')"},
		{"step event", "exec_events", "INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='step.succeeded')"},
		{"lock release", "exec_target_locks", "DELETE ON exec_target_locks FOR EACH ROW WHEN (OLD.target_key='first')"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queried []string
			s, run := resolutionRun(t, execution.StatusUnconfirmed, &queried)
			finished := 0
			s.OnRunTerminal = func(context.Context, *sql.Tx, execution.Run) error { finished++; return nil }
			omitTransition(t, s, tc.when)
			if _, err := s.ReconcileTarget(t.Context(), run.EnvID, run.ID, execution.ResolutionInput{}); err == nil {
				t.Fatal("accepted incomplete completion")
			}
			got, err := s.GetRun(t.Context(), run.EnvID, run.ID)
			if err != nil || finished != 0 || got.Status != execution.StatusUnconfirmed || got.FinishedAt != nil || resolutionLocks(t, s, run.ID) != 2 {
				t.Fatalf("incomplete finish: run=%s callbacks=%d err=%v", got.Status, finished, err)
			}
			for _, st := range got.Steps {
				if st.Status != execution.StatusUnconfirmed || st.FinishedAt != nil || st.Targets[0].FinishedAt != nil || st.Targets[0].Attempts[0].FinishedAt != nil {
					t.Fatalf("step %s ended early", st.StepKey)
				}
			}
			retrySQL(t, s, "DROP TRIGGER omit ON "+tc.table)
			got, err = s.ReconcileTarget(t.Context(), run.EnvID, run.ID, execution.ResolutionInput{})
			if err != nil || finished != 1 || got.Status != execution.StatusSucceeded || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("recovery: run=%s callbacks=%d err=%v", got.Status, finished, err)
			}
		})
	}
}
