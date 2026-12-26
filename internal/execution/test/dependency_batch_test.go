package execution_test

import (
	"fmt"
	"slices"
	"testing"

	"hiops/internal/execution"
)

func cascadeRequest(t testing.TB, n int) execution.CreateRunRequest {
	t.Helper()
	req := admissionRequest(t, nil)
	req.Steps = []execution.StepSpec{dependencyProbe(t, "base")}
	for i := 0; i < n; i++ {
		req.Steps = append(req.Steps, dependencyProbe(t, fmt.Sprintf("child-%04d", i), req.Steps[i].Key))
	}
	slices.Reverse(req.Steps)
	return req
}

func registerFailingParent(s *execution.Service) {
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "failed"}, nil
	}})
}

func BenchmarkDependencyCascadePostgres(b *testing.B) {
	for _, n := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := admissionService(b)
			registerFailingParent(s)
			req := cascadeRequest(b, n)
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				run, err := s.CreateRun(b.Context(), req)
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				if _, err := s.AdvanceRun(b.Context(), run.ID); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				final, err := s.GetRun(b.Context(), run.EnvID, run.ID)
				if err != nil || final.Status != execution.StatusFailed || final.Steps[0].Status != execution.StatusCancelled {
					b.Fatalf("cascade incomplete: status=%s err=%v", final.Status, err)
				}
				b.StartTimer()
			}
		})
	}
}

func TestDependencyBatchPostgres(t *testing.T) {
	for _, phase := range []string{"before dispatch", "on failure"} {
		t.Run(phase, func(t *testing.T) {
			s, counter := countedExecution(t)
			registerFailingParent(s)
			n := 100
			run, err := s.CreateRun(t.Context(), cascadeRequest(t, n))
			if err != nil {
				t.Fatal(err)
			}
			if phase == "before dispatch" {
				retrySQL(t, s, "UPDATE exec_steps SET status='failed',finished_at=now() WHERE run_id=$1 AND step_key='base'", run.ID)
				retrySQL(t, s, "UPDATE exec_targets SET status='failed',finished_at=now(),max_attempts=0 WHERE run_id=$1 AND target_key='base'", run.ID)
			}
			counter.calls.Store(0)
			run = advanceProbe(t, s, run)
			calls := counter.calls.Load()
			t.Logf("advance with %d blocked dependents and read back: %d driver calls", n, calls)
			if calls > 36 {
				t.Errorf("per-step writes: %d calls", calls)
			}
			if run.Status != execution.StatusFailed || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("run=%s", run.Status)
			}
			var events int
			if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM exec_events ev JOIN exec_steps st ON st.id=ev.step_id
            WHERE ev.run_id=$1 AND ev.event_type='step.cancelled' AND ev.message=st.error_message AND ev.status='cancelled'`, run.ID).Scan(&events); err != nil || events != n {
				t.Fatalf("events=%d err=%v", events, err)
			}
			for i, st := range run.Steps[:n] {
				tgt := st.Targets[0]
				if st.Status != execution.StatusCancelled || st.ErrorMessage == "" || tgt.ErrorMessage != st.ErrorMessage || st.FinishedAt == nil || tgt.FinishedAt == nil || !st.FinishedAt.Equal(*tgt.FinishedAt) || tgt.Status != execution.StatusCancelled || tgt.AttemptCount != 0 {
					t.Fatalf("closure incomplete at %d: step=%s target=%s", i, st.Status, tgt.Status)
				}
			}
		})
	}
}

func TestDependencyBatchAtomicPostgres(t *testing.T) {
	for _, tc := range []struct{ table, when string }{
		{"exec_steps", "UPDATE ON exec_steps FOR EACH ROW WHEN (OLD.step_key='child-0002' AND NEW.status='cancelled')"},
		{"exec_targets", "UPDATE ON exec_targets FOR EACH ROW WHEN (OLD.target_key='child-0002' AND NEW.status='cancelled')"},
		{"exec_events", "INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='step.cancelled')"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			s := admissionService(t)
			registerFailingParent(s)
			run, err := s.CreateRun(t.Context(), cascadeRequest(t, 5))
			if err != nil {
				t.Fatal(err)
			}
			retrySQL(t, s, `CREATE FUNCTION omit_dependent() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
                CREATE TRIGGER omit BEFORE `+tc.when+` EXECUTE FUNCTION omit_dependent()`)
			if _, err := s.AdvanceRun(t.Context(), run.ID); err == nil {
				t.Fatal("incomplete dependency update committed")
			}
			got, err := s.GetRun(t.Context(), run.EnvID, run.ID)
			if err != nil || got.Status != execution.StatusRunning || resolutionLocks(t, s, run.ID) != 6 {
				t.Fatalf("partial cascade: status=%s err=%v", got.Status, err)
			}
			for _, st := range got.Steps[:5] {
				if st.Status != execution.StatusPending || st.Targets[0].Status != execution.StatusPending || st.FinishedAt != nil {
					t.Fatalf("partial cancellation of %s", st.StepKey)
				}
			}
		})
	}
}

func TestDependencyActiveGuardPostgres(t *testing.T) {
	s := admissionService(t)
	req := cascadeRequest(t, 1)
	req.Policy.MaxErrorCount = 1
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		if d.StepKey == "base" {
			return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
		}
		return execution.DispatchResult{ExternalRef: "running-child"}, nil
	}})
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	run = advanceProbe(t, s, run)
	run = advanceProbe(t, s, run)
	// A conflicting stored dependency must never mark a previously
	// dispatched child as unsent or release the active instance lock.
	retrySQL(t, s, "UPDATE exec_steps SET status='failed' WHERE run_id=$1 AND step_key='base'", run.ID)
	run = advanceProbe(t, s, run)
	child := run.Steps[0]
	if run.Status != execution.StatusManualIntervention || child.Status != execution.StatusRunning || child.Targets[0].Status != execution.StatusRunning || child.Targets[0].ExternalRef != "running-child" || resolutionLocks(t, s, run.ID) != 2 {
		t.Fatalf("active dependency lost: run=%s child=%s ref=%s", run.Status, child.Status, child.Targets[0].ExternalRef)
	}
}
