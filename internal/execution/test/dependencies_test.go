package execution_test

import (
	"slices"
	"sync/atomic"
	"testing"

	"hiops/internal/execution"
)

func TestDependencyNamesPostgres(t *testing.T) {
	for _, mode := range []string{"new", "existing"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := admissionService(t)
			var early atomic.Int32
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(req execution.DispatchRequest) (execution.DispatchResult, error) {
				if req.StepKey == "child" {
					early.Add(1)
					return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "prerequisite failed"}, nil
			}})
			req := admissionRequest(t, []string{"parent-host"})
			parent := req.Steps[0]
			parent.Key = " parent "
			parent.Policy = execution.StepPolicy{}
			child := admissionRequest(t, []string{"child-host"}).Steps[0]
			child.Key = "child"
			child.DependsOn = []string{" parent ", "", "parent  "}
			req.Steps = []execution.StepSpec{child, parent}
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(child.DependsOn, []string{" parent ", "", "parent  "}) {
				t.Fatal("modified caller's dependency list")
			}
			if mode == "existing" {
				// Older versions validated trimmed names, then stored the raw keys.
				if _, err := s.DB.ExecContext(ctx, `UPDATE exec_steps SET depends_on='[" parent ","","parent  "]'
 WHERE run_id=$1 AND step_key='child'`, run.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				var canonical bool
				if err := s.DB.QueryRowContext(ctx, `SELECT depends_on='["parent"]'::jsonb FROM exec_steps
 WHERE run_id=$1 AND step_key='child'`, run.ID).Scan(&canonical); err != nil || !canonical {
					t.Errorf("stored dependencies differ from validation: %v", err)
				}
			}
			for i := 0; i < 4 && !execution.IsTerminalStatus(run.Status); i++ {
				if _, err := s.AdvanceRun(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
				run, err = s.GetRun(ctx, run.EnvID, run.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			if early.Load() != 0 || run.Status != execution.StatusFailed || run.Steps[0].Status != execution.StatusCancelled ||
				run.Steps[0].Targets[0].AttemptCount != 0 || !slices.Equal(run.Steps[0].DependsOn, []string{"parent"}) {
				t.Fatalf("premature dispatch=%d run=%s child=%s deps=%v", early.Load(), run.Status, run.Steps[0].Status, run.Steps[0].DependsOn)
			}
		})
	}
}
