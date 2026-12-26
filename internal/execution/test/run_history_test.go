package execution_test

import (
	"reflect"
	"testing"

	"hiops/internal/execution"
)

// A pending run cannot have an attempt before dispatch is reserved. Reading
// it should not depend on access to the historical attempts table.
func TestRunReadWithoutAttemptsPostgres(t *testing.T) {
	s := admissionService(t)
	ctx := t.Context()
	run, err := s.CreateRun(ctx, admissionRequest(t, cancelHosts(3)))
	if err != nil {
		t.Fatal(err)
	}
	writer, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, "LOCK TABLE exec_attempts IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	reader, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback()
	if _, err := reader.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRunTx(ctx, reader, run.EnvID, run.ID)
	if err != nil || !reflect.DeepEqual(got, run) {
		t.Fatalf("read status=%s err=%v", got.Status, err)
	}
}

func TestRunReadMixedHistoryPostgres(t *testing.T) {
	s := admissionService(t)
	ctx := t.Context()
	req := admissionRequest(t, cancelHosts(3))
	req.Steps[0].Policy = execution.StepPolicy{MaxConcurrency: 1, RetryCount: 1}
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		if d.AttemptNo == 1 {
			return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "attempt 1"}, nil
		}
		return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "attempt 2"}, nil
	}})
	run, err := s.CreateRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	run = advanceProbe(t, s, run)
	retrySQL(t, s, "UPDATE exec_targets SET next_retry_at=now() WHERE run_id=$1 AND status='failed'", run.ID)
	run = advanceProbe(t, s, run)
	targets := run.Steps[0].Targets
	if len(targets[0].Attempts) != 2 || targets[0].Attempts[0].Message != "attempt 1" || targets[0].Attempts[1].Message != "attempt 2" || len(targets[1].Attempts) != 0 || len(targets[2].Attempts) != 0 {
		t.Fatalf("attempt counts %d, %d, %d", len(targets[0].Attempts), len(targets[1].Attempts), len(targets[2].Attempts))
	}
}

// Measure one detail read surrounded by unrelated history from 5,000 runs.
func BenchmarkRunHistoryPostgres(b *testing.B) {
	s := admissionService(b)
	ctx := b.Context()
	if _, err := s.DB.ExecContext(ctx, `
 INSERT INTO exec_runs(id,env_id,kind,status)
  SELECT 'r'||i,'main','template','succeeded' FROM generate_series(1,5000) AS i;
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,status)
  SELECT 's'||id,id,'old','admissionProbe','succeeded' FROM exec_runs;
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status,attempt_count)
  SELECT id||'-'||i,run_id,id,'node-'||i,'succeeded',1 FROM exec_steps CROSS JOIN generate_series(1,20) AS i;
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,finished_at)
  SELECT 'a'||id,run_id,step_id,id,1,'succeeded',now() FROM exec_targets;
 ANALYZE exec_targets;
 ANALYZE exec_attempts;`); err != nil {
		b.Fatal(err)
	}
	for _, status := range []string{execution.StatusPending, execution.StatusSucceeded} {
		b.Run(status, func(b *testing.B) {
			run, err := s.CreateRun(ctx, admissionRequest(b, []string{status}))
			if err != nil {
				b.Fatal(err)
			}
			want := 0
			if status == execution.StatusSucceeded {
				if _, err := s.AdvanceRun(ctx, run.ID); err != nil {
					b.Fatal(err)
				}
				want = 1
			}
			b.ReportAllocs()
			for b.Loop() {
				got, err := s.GetRun(ctx, run.EnvID, run.ID)
				if err != nil || got.Status != status || len(got.Steps[0].Targets[0].Attempts) != want {
					b.Fatalf("read status=%s err=%v", got.Status, err)
				}
			}
		})
	}
}
