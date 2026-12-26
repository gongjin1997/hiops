package execution_test

import (
	"fmt"
	"reflect"
	"testing"

	"hiops/internal/execution"
)

// Read back the whole reservation from another connection on the first
// dispatch. The executor must never see half a batch or a previous job.
func TestAttemptBatchReservationPostgres(t *testing.T) {
	for _, n := range []int{1, 64} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, counter := countedExecution(t)
			ctx := t.Context()
			req := admissionRequest(t, cancelHosts(n))
			req.Steps[0].Policy = execution.StepPolicy{RetryCount: 1, TimeoutSeconds: 120}
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			keys := make(map[string]string, n)
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				if calls%n == 0 {
					requests := counter.calls.Load()
					t.Logf("attempt %d, %d targets: %d calls before dispatch", d.AttemptNo, n, requests)
					if requests > 14 {
						t.Errorf("per-target reservation queries: %d", requests)
					}
					current, err := s.GetRun(ctx, run.EnvID, run.ID)
					if err != nil {
						t.Fatal(err)
					}
					for _, tgt := range current.Steps[0].Targets {
						if tgt.Status != execution.StatusRunning || tgt.AttemptCount != d.AttemptNo || len(tgt.Attempts) != d.AttemptNo ||
							tgt.ExternalRef != "" || tgt.ErrorMessage != "" || string(tgt.Receipt) != "{}" || string(tgt.Output) != "{}" || tgt.FinishedAt != nil || tgt.NextRetryAt != nil || tgt.StartedAt == nil || tgt.Deadline == nil {
							t.Fatalf("incomplete reservation %s, status=%s attempt=%d", tgt.TargetKey, tgt.Status, tgt.AttemptCount)
						}
						att := tgt.Attempts[d.AttemptNo-1]
						if att.Status != execution.StatusRunning || att.IdempotencyKey == "" || att.ID == "" || att.ExternalRef != "" || !att.StartedAt.Equal(*tgt.StartedAt) || tgt.Deadline.Sub(*tgt.StartedAt).Seconds() != 120 {
							t.Fatalf("wrong current attempt %s", tgt.TargetKey)
						}
						keys[tgt.ID] = att.IdempotencyKey
					}
				}
				if d.TargetKey != fmt.Sprintf("node-%03d", calls%n) || keys[d.TargetID] != d.IdempotencyKey || execution.DefaultIdempotencyKey(d) != d.IdempotencyKey {
					t.Fatalf("wrong target or identity at dispatch %d: %s", calls, d.TargetKey)
				}
				calls++
				if d.AttemptNo == 1 {
					return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "first failed", ExternalRef: "job-" + d.TargetKey, Receipt: []byte(`{"job":"first"}`), Output: []byte(`{"version":1}`)}, nil
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
			}})
			counter.calls.Store(0)
			run = advanceProbe(t, s, run)
			if calls != n || run.Status != execution.StatusRunning {
				t.Fatalf("calls=%d status=%s", calls, run.Status)
			}
			retrySQL(t, s, "UPDATE exec_targets SET next_retry_at=now() WHERE run_id=$1 AND status='failed'", run.ID)
			before, err := s.GetRun(ctx, run.EnvID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			retrySQL(t, s, `CREATE FUNCTION omit_retry() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
   CREATE TRIGGER omit BEFORE INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='target.retry') EXECUTE FUNCTION omit_retry()`)
			if _, err := s.AdvanceRun(ctx, run.ID); err == nil || calls != n {
				t.Fatalf("advanced after missing retry event: err=%v calls=%d", err, calls)
			}
			if current, err := s.GetRun(ctx, run.EnvID, run.ID); err != nil || !reflect.DeepEqual(before, current) {
				t.Fatalf("partial retry: %v", err)
			}
			retrySQL(t, s, "DROP TRIGGER omit ON exec_events")
			counter.calls.Store(0)
			run = advanceProbe(t, s, run)
			if calls != 2*n || run.Status != execution.StatusSucceeded {
				t.Fatalf("calls=%d status=%s", calls, run.Status)
			}
			for _, tgt := range run.Steps[0].Targets {
				if len(tgt.Attempts) != 2 || tgt.Attempts[0].ExternalRef != "job-"+tgt.TargetKey || tgt.Attempts[0].IdempotencyKey == tgt.Attempts[1].IdempotencyKey {
					t.Fatalf("lost history: %s", tgt.TargetKey)
				}
			}
			var count int
			if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='target.retry' AND message='开始第 1 次重试'`, run.ID).Scan(&count); err != nil || count != n {
				t.Fatalf("retry events=%d err=%v", count, err)
			}
		})
	}
}
