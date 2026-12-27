package execution_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"hiops/internal/execution"
)

func TestFractionalFailureTolerancePostgres(t *testing.T) {
	for _, tc := range []struct {
		targets, bad, limit int
		cancel, allowed     bool
	}{
		{3, 1, 33, true, false}, {3, 1, 33, false, false}, {3, 1, 34, true, true},
		{3, 2, 66, true, false}, {3, 2, 67, true, true}, {4, 1, 25, true, true},
		{4, 1, 24, true, false}, {4, 1, 0, true, false}, {4, 4, 100, true, true},
	} {
		t.Run(fmt.Sprintf("%d_of_%d_limit_%d_cancel_%t", tc.bad, tc.targets, tc.limit, tc.cancel), func(t *testing.T) {
			s := admissionService(t)
			hosts := make([]string, tc.targets)
			for i := range hosts {
				hosts[i] = fmt.Sprintf("node-%d", i)
			}
			req := admissionRequest(t, hosts)
			req.Steps[0].Policy = execution.StepPolicy{BatchSize: 1, FailureTolerancePercent: tc.limit, CancelOthersOnFailure: &tc.cancel}
			next := admissionRequest(t, []string{"next"}).Steps[0]
			next.Key = "next"
			next.DependsOn = []string{"apply"}
			req.Steps = append(req.Steps, next)
			sent, downstream := 0, 0
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				state := execution.StatusSucceeded
				if d.StepKey == "apply" {
					sent++
					if sent <= tc.bad {
						state = execution.StatusFailed
					}
				} else {
					downstream++
				}
				return execution.DispatchResult{Done: true, Status: state}, nil
			}})
			closed := map[string]int{}
			s.OnTargetsTerminal = eachTerminalTarget(func(_ context.Context, _ *sql.Tx, _ execution.Run, _ execution.Step, target execution.Target) error {
				closed[target.TargetKey]++
				return nil
			})
			run, err := s.CreateRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.targets+3 && !execution.IsTerminalStatus(run.Status); i++ {
				run = advanceProbe(t, s, run)
			}
			want, wantSent, wantDownstream := execution.StatusFailed, tc.targets, 0
			if tc.allowed {
				want = execution.StatusSucceededWithWarnings
				wantDownstream = 1
			} else if tc.cancel {
				wantSent = tc.bad
			}
			if run.Status != want || sent != wantSent || downstream != wantDownstream {
				t.Errorf("status=%s sent=%d downstream=%d, want %s/%d/%d", run.Status, sent, downstream, want, wantSent, wantDownstream)
			}
			for _, key := range append(hosts, "next") {
				if closed[key] != 1 {
					t.Errorf("callbacks for %s=%d", key, closed[key])
				}
			}
		})
	}
}
