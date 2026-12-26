package execution_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"

	"hiops/internal/execution"
)

func TestRunTerminalCallbackSnapshotPostgres(t *testing.T) {
	for _, mode := range []string{"completed", "failed prerequisite"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			req := admissionRequest(t, []string{"one"})
			req.Steps[0].Policy = execution.StepPolicy{}
			child := admissionRequest(t, []string{"two"}).Steps[0]
			child.Key = "child"
			child.DependsOn = []string{"apply"}
			req.Steps = append(req.Steps, child)
			if mode == "failed prerequisite" {
				s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
					return execution.DispatchResult{Status: execution.StatusFailed, Done: true, Message: "failure"}, nil
				}})
			}
			run, err := s.CreateRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			finished, targets := 0, 0
			s.OnTargetTerminal = func(_ context.Context, _ *sql.Tx, _ execution.Run, _ execution.Step, tgt execution.Target) error {
				targets++
				if len(tgt.Attempts) != tgt.AttemptCount || tgt.FinishedAt == nil {
					t.Errorf("target history missing for %s", tgt.TargetKey)
				}
				return nil
			}
			s.OnRunTerminal = func(ctx context.Context, tx *sql.Tx, final execution.Run) error {
				finished++
				current, err := s.GetRunTx(ctx, tx, run.EnvID, run.ID)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(final, current) {
					t.Errorf("callback differs from ledger: run updated=%v/%v last step finished=%v/%v", final.UpdatedAt, current.UpdatedAt, final.Steps[1].FinishedAt, current.Steps[1].FinishedAt)
				}
				return nil
			}
			for i := 0; i < 3 && !execution.IsTerminalStatus(run.Status); i++ {
				run = advanceProbe(t, s, run)
			}
			if finished != 1 || targets != 2 {
				t.Errorf("terminal callbacks: runs=%d targets=%d", finished, targets)
			}
		})
	}
}

func benchmarkAdvance(b *testing.B, req execution.CreateRunRequest) {
	s := admissionService(b)
	s.OnTargetTerminal = func(_ context.Context, _ *sql.Tx, _ execution.Run, _ execution.Step, tgt execution.Target) error {
		if tgt.Status != execution.StatusSucceeded || len(tgt.Attempts) != 1 {
			return fmt.Errorf("incorrect history: status=%s attempts=%d", tgt.Status, len(tgt.Attempts))
		}
		return nil
	}
	s.OnRunTerminal = func(context.Context, *sql.Tx, execution.Run) error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		run, err := s.CreateRun(b.Context(), req)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		for range req.Steps {
			if _, err := s.AdvanceRun(b.Context(), run.ID); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		final, err := s.GetRun(b.Context(), run.EnvID, run.ID)
		if err != nil || final.Status != execution.StatusSucceeded {
			b.Fatalf("status=%s err=%v", final.Status, err)
		}
		b.StartTimer()
	}
}

func BenchmarkAdvanceTargetsPostgres(b *testing.B) {
	for _, n := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			req := admissionRequest(b, cancelHosts(n))
			req.Steps[0].Policy = execution.StepPolicy{}
			benchmarkAdvance(b, req)
		})
	}
}

func BenchmarkAdvanceStepsPostgres(b *testing.B) {
	for _, n := range []int{1, 20, 100} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			req := admissionRequest(b, nil)
			req.Steps = nil
			for i := 0; i < n; i++ {
				st := execution.StepSpec{Key: fmt.Sprintf("step-%03d", i), Name: "控制", ExecutorType: "startStep"}
				if i > 0 {
					st.DependsOn = []string{req.Steps[i-1].Key}
				}
				req.Steps = append(req.Steps, st)
			}
			benchmarkAdvance(b, req)
		})
	}
}
