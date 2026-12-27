package execution_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"hiops/internal/execution"
)

func dependencyProbe(t testing.TB, key string, parents ...string) execution.StepSpec {
	t.Helper()
	st := admissionRequest(t, []string{key}).Steps[0]
	st.Key, st.Name, st.DependsOn, st.Policy = key, key, parents, execution.StepPolicy{}
	return st
}

func TestBlockedDependentStatusPostgres(t *testing.T) {
	for _, status := range []string{execution.StatusManualIntervention, execution.StatusUnconfirmed} {
		for _, other := range []bool{false, true} {
			name := "single chain"
			if other {
				name = "independent chain"
			}
			t.Run(status+"/"+name, func(t *testing.T) {
				s := admissionService(t)
				var dispatched []string
				s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
					dispatched = append(dispatched, d.StepKey)
					if d.StepKey == "base" {
						return execution.DispatchResult{Done: true, Status: status}, nil
					}
					return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
				}})
				req := admissionRequest(t, nil)
				req.Steps = []execution.StepSpec{dependencyProbe(t, "base"), dependencyProbe(t, "child", "base")}
				want := []string{"base"}
				if other {
					req.Steps = append(req.Steps, dependencyProbe(t, "second"), dependencyProbe(t, "next", "second"))
					want = append(want, "second", "next")
				}
				run, err := s.CreateRun(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				run = advanceProbe(t, s, run)
				if other {
					if run.Status != execution.StatusRunning || runDue(t, s, run.ID).After(run.UpdatedAt) {
						t.Fatalf("independent chain postponed: %s", run.Status)
					}
					run = advanceProbe(t, s, run)
				}
				if run.Status != status || run.Steps[1].Status != execution.StatusPending || !slices.Equal(dispatched, want) {
					t.Fatalf("decision hidden by dependency: run=%s child=%s dispatched=%v", run.Status, run.Steps[1].Status, dispatched)
				}
				if status == execution.StatusUnconfirmed && !runDue(t, s, run.ID).Equal(run.UpdatedAt.Add(500*time.Millisecond)) {
					t.Fatal("dependent step overrode the polling interval")
				}
				resolved, err := s.ConfirmSucceeded(t.Context(), run.EnvID, run.ID, execution.ResolutionInput{StepID: "base"})
				if err != nil || resolved.Status != execution.StatusRunning || runDue(t, s, run.ID).After(resolved.UpdatedAt) {
					t.Fatalf("ready chain delayed: run=%s err=%v", resolved.Status, err)
				}
				run = advanceProbe(t, s, resolved)
				if run.Status != execution.StatusSucceeded || !slices.Equal(dispatched, append(want, "child")) || resolutionLocks(t, s, run.ID) != 0 {
					t.Fatalf("run=%s dispatched=%v", run.Status, dispatched)
				}
			})
		}
	}
}

func TestDependencyRetrySchedulePostgres(t *testing.T) {
	for _, mode := range []string{"delayed start", "delayed retry", "deadline", "independent success"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				if d.StepKey == "parent" {
					return execution.DispatchResult{Done: true, Status: execution.StatusFailed}, nil
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
			}})
			req := admissionRequest(t, nil)
			parent := dependencyProbe(t, "parent")
			parent.Policy = execution.StepPolicy{RetryCount: 1, RetryIntervalSeconds: 3600}
			if mode == "delayed start" {
				parent.Policy.StartAfterSeconds = 300
			}
			if mode == "deadline" {
				req.Policy.OverallTimeoutSeconds = 60
			}
			req.Steps = []execution.StepSpec{dependencyProbe(t, "child", "parent"), parent}
			if mode == "independent success" {
				req.Steps = append(req.Steps, dependencyProbe(t, "independent"))
			}
			run, err := s.CreateRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			run = advanceProbe(t, s, run)
			if run.Status != execution.StatusRunning || run.Steps[0].Status != execution.StatusPending {
				t.Fatalf("run=%s child=%s", run.Status, run.Steps[0].Status)
			}
			want := run.Steps[1].Targets[0].NextRetryAt
			if mode == "deadline" {
				want = run.Deadline
			}
			if mode == "delayed start" {
				at := run.Steps[1].StartedAt.Add(300 * time.Second)
				want = &at
			}
			if due := runDue(t, s, run.ID); want == nil || !due.Equal(*want) {
				t.Fatalf("blocked step advanced due to %v, want %v", due, want)
			}
		})
	}
}

func TestDependencyCascadePostgres(t *testing.T) {
	for _, order := range []string{"forward", "reverse", "diamond"} {
		t.Run(order, func(t *testing.T) {
			s := admissionService(t)
			req := admissionRequest(t, nil)
			req.Steps = []execution.StepSpec{dependencyProbe(t, "base"), dependencyProbe(t, "middle", "base"), dependencyProbe(t, "last", "middle")}
			if order == "reverse" {
				slices.Reverse(req.Steps)
			}
			if order == "diamond" {
				req.Steps = []execution.StepSpec{dependencyProbe(t, "join", "left", "right"), dependencyProbe(t, "right", "base"), dependencyProbe(t, "left", "base"), dependencyProbe(t, "base")}
			}
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				if d.StepKey != "base" {
					t.Fatalf("started blocked step %s", d.StepKey)
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusFailed}, nil
			}})
			closed := make(map[string]int)
			s.OnTargetsTerminal = eachTerminalTarget(func(_ context.Context, _ *sql.Tx, _ execution.Run, st execution.Step, tgt execution.Target) error {
				closed[st.StepKey]++
				if tgt.FinishedAt == nil || st.StepKey != "base" && (tgt.AttemptCount != 0 || st.Status != execution.StatusCancelled || tgt.Status != execution.StatusCancelled) {
					t.Errorf("callback for %s: step=%s target=%s", st.StepKey, st.Status, tgt.Status)
				}
				return nil
			})
			run, err := s.CreateRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			run = advanceProbe(t, s, run)
			if run.Status != execution.StatusFailed || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("cascade did not finish in the failed pass: run=%s closed=%v", run.Status, closed)
			}
			for _, st := range run.Steps {
				if closed[st.StepKey] != 1 || st.FinishedAt == nil || st.StepKey != "base" && (st.ErrorMessage == "" || st.Targets[0].ErrorMessage != st.ErrorMessage) {
					t.Fatalf("step %s not closed exactly once: status=%s callbacks=%v", st.StepKey, st.Status, closed)
				}
			}
		})
	}
}
