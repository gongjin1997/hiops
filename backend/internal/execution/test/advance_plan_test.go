package execution_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"hiops/internal/execution"
)

// A malformed plan must not reserve any target before validation finishes.
func TestAdvancePlanIsolationPostgres(t *testing.T) {
	for _, mode := range []string{"missing executor", "missing dependency", "cycle", "self dependency", "padded dependency", "blank dependency", "padded key", "null dependencies"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			ctx := t.Context()
			calls := 0
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
				calls++
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
			}})
			req := admissionRequest(t, []string{"one"})
			req.Policy.MaxErrorCount = 1
			second := admissionRequest(t, []string{"two"}).Steps[0]
			second.Key = "other"
			req.Steps = append(req.Steps, second)
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "null dependencies":
				retrySQL(t, s, `UPDATE exec_steps SET depends_on='null' WHERE id=$1`, run.Steps[1].ID)
			case "padded dependency":
				retrySQL(t, s, `UPDATE exec_steps SET depends_on='[" apply "]' WHERE id=$1`, run.Steps[1].ID)
			case "blank dependency":
				retrySQL(t, s, `UPDATE exec_steps SET depends_on='[""]' WHERE id=$1`, run.Steps[1].ID)
			case "padded key":
				retrySQL(t, s, `UPDATE exec_steps SET step_key=' other ' WHERE id=$1`, run.Steps[1].ID)
			case "missing executor":
				retrySQL(t, s, "UPDATE exec_steps SET executor_type='retired' WHERE id=$1", run.Steps[1].ID)
			case "missing dependency":
				retrySQL(t, s, `UPDATE exec_steps SET depends_on='["absent"]' WHERE id=$1`, run.Steps[1].ID)
			case "self dependency":
				retrySQL(t, s, `UPDATE exec_steps SET depends_on='["other"]' WHERE id=$1`, run.Steps[1].ID)
			case "cycle":
				retrySQL(t, s, `UPDATE exec_steps SET depends_on=CASE WHEN step_key='apply' THEN '["other"]'::jsonb ELSE '["apply"]'::jsonb END WHERE run_id=$1`, run.ID)
			}
			got := advanceProbe(t, s, run)
			if got.Status != execution.StatusManualIntervention || got.ErrorCount != 1 || got.ManualReason == "" || calls != 0 || resolutionLocks(t, s, run.ID) != 2 {
				t.Fatalf("dispatch before validated plan: status=%s errors=%d calls=%d", got.Status, got.ErrorCount, calls)
			}
			for _, step := range got.Steps {
				tgt := step.Targets[0]
				if step.Status != execution.StatusPending || step.StartedAt != nil || tgt.Status != execution.StatusPending || tgt.AttemptCount != 0 || len(tgt.Attempts) != 0 {
					t.Fatalf("phantom reservation for %s: step=%s target=%s attempts=%d", step.StepKey, step.Status, tgt.Status, tgt.AttemptCount)
				}
			}
			if abandoned, err := s.AbandonTarget(ctx, run.EnvID, run.ID, execution.ResolutionInput{}); err != nil || abandoned.Status != execution.StatusFailed || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("failed to close isolated run: status=%s err=%v", abandoned.Status, err)
			}
		})
	}
}

func TestAdvancePlanRecoveryPostgres(t *testing.T) {
	s := admissionService(t)
	ctx := t.Context()
	req := admissionRequest(t, []string{"one"})
	st := admissionRequest(t, []string{"two"}).Steps[0]
	st.Key = "other"
	req.Steps = append(req.Steps, st)
	run, err := s.CreateRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	retrySQL(t, s, "UPDATE exec_steps SET executor_type='upgradeProbe' WHERE id=$1", run.Steps[1].ID)
	run = advanceProbe(t, s, run)
	if run.Status != execution.StatusRunning || run.ErrorCount != 1 || run.Steps[0].Targets[0].AttemptCount != 0 {
		t.Fatalf("status=%s count=%d", run.Status, run.ErrorCount)
	}
	s.Registry.MustRegister(&customProbeExecutor{typ: "upgradeProbe", hosts: true})
	run = advanceProbe(t, s, run)
	if run.Status != execution.StatusSucceeded || run.ErrorCount != 0 || run.ErrorMessage != "" || resolutionLocks(t, s, run.ID) != 0 {
		t.Fatalf("status=%s count=%d message=%q", run.Status, run.ErrorCount, run.ErrorMessage)
	}
	for _, step := range run.Steps {
		if len(step.Targets[0].Attempts) != 1 || step.Targets[0].Attempts[0].Status != execution.StatusSucceeded {
			t.Fatalf("not executed once: %s", step.StepKey)
		}
	}
}

func TestInternalErrorTruncationPostgres(t *testing.T) {
	s := admissionService(t)
	req := admissionRequest(t, []string{"one"})
	req.Policy.MaxErrorCount = 1
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true,
		hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
			return execution.DispatchResult{ExternalRef: "job"}, nil
		}, qHook: func(execution.QueryRequest) (execution.QueryResult, error) {
			return execution.QueryResult{}, errors.New(strings.Repeat("失败", 300))
		}})
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	run = advanceProbe(t, s, advanceProbe(t, s, run))
	if run.Status != execution.StatusManualIntervention || len(run.ErrorMessage) > 1000 || !utf8.ValidString(run.ErrorMessage) || !strings.HasSuffix(run.ErrorMessage, "...") {
		t.Fatalf("unexpected status=%s message length=%d", run.Status, len(run.ErrorMessage))
	}
}

func TestAdvancePlanExpiredPostgres(t *testing.T) {
	for _, active := range []bool{false, true} {
		name := "queued"
		if active {
			name = "dispatched"
		}
		t.Run(name, func(t *testing.T) {
			s := admissionService(t)
			ctx := t.Context()
			req := admissionRequest(t, []string{"one"})
			req.Policy.MaxErrorCount = 1
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
				return execution.DispatchResult{ExternalRef: "job"}, nil
			}})
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			want := execution.StatusCancelled
			if active {
				run = advanceProbe(t, s, run)
				want = execution.StatusSucceeded
			}
			// These old dependency names should neither prevent timeout closure
			// nor make us lose an already dispatched job's real result.
			retrySQL(t, s, `UPDATE exec_steps SET depends_on='["missing"]' WHERE run_id=$1`, run.ID)
			retrySQL(t, s, `UPDATE exec_runs SET deadline=now()-interval '1 second' WHERE id=$1`, run.ID)
			run = advanceProbe(t, s, run)
			if run.Status != want || run.ErrorCount != 0 || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("active=%v status=%s count=%d", active, run.Status, run.ErrorCount)
			}
		})
	}
}
