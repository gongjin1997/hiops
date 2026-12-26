package execution_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"hiops/internal/execution"
)

func advanceProbe(t *testing.T, s *execution.Service, run execution.Run) execution.Run {
	t.Helper()
	if _, err := s.AdvanceRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(t.Context(), run.EnvID, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAttemptIsolationPostgres(t *testing.T) {
	for _, mode := range []string{"automatic", "manual"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := admissionService(t)
			req := admissionRequest(t, []string{"cart-1"})
			req.Policy.OverallTimeoutSeconds = 600
			req.Steps[0].Policy = execution.StepPolicy{TimeoutSeconds: 90, RetryCount: 1}
			if mode == "manual" {
				req.Steps[0].Policy.RetryCount = 0
				req.Steps[0].Policy.StartAfterSeconds = 120
			}
			calls := 0
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				calls++
				switch d.AttemptNo {
				case 1:
					return execution.DispatchResult{Done: true, Status: execution.StatusFailed, ExternalRef: "job-1", Receipt: json.RawMessage(`{"receipt":"one"}`), Output: json.RawMessage(`{"result":"one"}`), Message: "first failure"}, nil
				case 2:
					current, err := s.GetRun(ctx, req.EnvID, d.RunID)
					if err != nil {
						t.Fatal(err)
					}
					tgt := current.Steps[0].Targets[0]
					if tgt.ExternalRef != "" || tgt.ErrorMessage != "" || string(tgt.Receipt) != "{}" || string(tgt.Output) != "{}" || tgt.FinishedAt != nil || tgt.NextRetryAt != nil || tgt.StartedAt == nil || tgt.Deadline == nil || tgt.Deadline.Sub(*tgt.StartedAt) != 90*time.Second {
						t.Errorf("new attempt inherited state: ref=%q msg=%q receipt=%s output=%s started=%v deadline=%v", tgt.ExternalRef, tgt.ErrorMessage, tgt.Receipt, tgt.Output, tgt.StartedAt, tgt.Deadline)
					}
					return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "second succeeded"}, nil
				default:
					t.Fatalf("unexpected dispatch %d", d.AttemptNo)
				}
				return execution.DispatchResult{}, nil
			}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				if q.ExternalRef != "job-1" || !bytes.Contains(q.Receipt, []byte("one")) {
					t.Fatalf("lost original evidence before retry: %s %s", q.ExternalRef, q.Receipt)
				}
				return execution.QueryResult{Done: true, Status: execution.StatusFailed}, nil
			}})
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "manual" {
				run = advanceProbe(t, s, run)
				if calls != 0 {
					t.Fatalf("premature first dispatch")
				}
				retrySQL(t, s, `UPDATE exec_steps SET started_at=now()-interval '1 hour' WHERE run_id=$1`, run.ID)
			}
			run = advanceProbe(t, s, run)
			if calls != 1 || run.Steps[0].Targets[0].Status != execution.StatusFailed {
				t.Fatal("expected failed first attempt")
			}
			if mode == "manual" {
				retrySQL(t, s, `UPDATE exec_runs SET deadline=now()-interval '1 hour' WHERE id=$1`, run.ID)
				retried, err := s.RetryRun(ctx, run.EnvID, run.ID, execution.ResolutionInput{ActorID: "operator"})
				if err != nil {
					t.Fatal(err)
				}
				st := retried.Steps[0]
				tgt := st.Targets[0]
				if retried.Deadline == nil || retried.Deadline.Sub(retried.UpdatedAt) != 600*time.Second || st.StartedAt != nil || tgt.StartedAt != nil || tgt.Deadline != nil || string(tgt.Receipt) != "{}" || string(tgt.Output) != "{}" {
					t.Errorf("pending retry retained stale fields: deadline=%v start=%v/%v target deadline=%v receipt=%s output=%s", retried.Deadline, st.StartedAt, tgt.StartedAt, tgt.Deadline, tgt.Receipt, tgt.Output)
				}
				run = advanceProbe(t, s, retried)
				if calls != 1 {
					t.Errorf("manual retry skipped start delay")
				}
				retrySQL(t, s, `UPDATE exec_steps SET started_at=now()-interval '1 hour' WHERE run_id=$1`, run.ID)
			} else {
				retrySQL(t, s, `UPDATE exec_targets SET next_retry_at=now()-interval '1 second' WHERE run_id=$1`, run.ID)
			}
			run = advanceProbe(t, s, run)
			tgt := run.Steps[0].Targets[0]
			if calls != 2 || run.Status != execution.StatusSucceeded || tgt.AttemptCount != 2 || tgt.ExternalRef != "" || len(tgt.Attempts) != 2 {
				t.Fatalf("retry result: calls=%d status=%s count=%d externalRef=%q attempts=%d", calls, run.Status, tgt.AttemptCount, tgt.ExternalRef, len(tgt.Attempts))
			}
			prev, next := tgt.Attempts[0], tgt.Attempts[1]
			if prev.ExternalRef != "job-1" || prev.Status != execution.StatusFailed || !bytes.Contains(prev.Output, []byte("one")) || next.Status != execution.StatusSucceeded || next.ExternalRef != "" || prev.IdempotencyKey == next.IdempotencyKey {
				t.Fatalf("attempt history corrupted: %+v", tgt.Attempts)
			}
		})
	}
}

func TestPendingRetryKeepsAPIProofPostgres(t *testing.T) {
	ctx := t.Context()
	s := admissionService(t)
	calls := 0
	s.Registry.MustRegister(&sendAPIProbeExecutor{db: s.DB, onCheck: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		calls++
		if calls == 1 {
			return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Receipt: json.RawMessage(`{"state":"not_sent"}`)}, nil
		}
		if err := execution.ReserveAPICall(ctx, s.DB, d, func(*sql.Tx) error { return nil }); err != nil {
			t.Fatal(err)
		}
		return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, ExternalRef: "api:" + d.IdempotencyKey, Receipt: json.RawMessage(`{"state":"succeeded"}`)}, nil
	}})
	req := admissionRequest(t, nil)
	req.SourceRef = "stack-1"
	req.Steps = []execution.StepSpec{{Key: "api", Name: "接口调用", ExecutorType: execution.APICallType, PreparedAPI: true, Input: json.RawMessage(`{"sealed":"opaque"}`), Policy: execution.StepPolicy{TimeoutSeconds: 30}}}
	run, err := s.CreateRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	run = advanceProbe(t, s, run)
	in := execution.ResolutionInput{ActorID: "operator"}
	for i := 0; i < 2; i++ {
		if _, err := s.RetryRun(ctx, run.EnvID, run.ID, in); err != nil {
			t.Fatalf("retry %d: %v", i+1, err)
		}
		if i == 0 {
			cancelled, err := s.CancelRun(ctx, run.EnvID, run.ID, in)
			if err != nil || cancelled.Status != execution.StatusCancelled || calls != 1 || !bytes.Contains(cancelled.Steps[0].Targets[0].Receipt, []byte("not_sent")) {
				t.Fatalf("lost preflight proof: status=%s calls=%d err=%v", cancelled.Status, calls, err)
			}
		}
	}
	run = advanceProbe(t, s, run)
	if calls != 2 || run.Status != execution.StatusSucceeded || run.Deadline != nil || len(run.Steps[0].Targets[0].Attempts) != 2 {
		t.Fatalf("calls=%d status=%s deadline=%v", calls, run.Status, run.Deadline)
	}
}

func TestAttemptStartAtomicPostgres(t *testing.T) {
	for _, hosts := range [][]string{{"second"}, {"first", "second"}} {
		for _, table := range []string{"exec_targets", "exec_attempts"} {
			t.Run(table+"/"+hosts[0], func(t *testing.T) {
				ctx := t.Context()
				s := admissionService(t)
				run, err := s.CreateRun(ctx, admissionRequest(t, hosts))
				if err != nil {
					t.Fatal(err)
				}
				// Omit one target or attempt. Even the first dispatch
				// must wait for the entire transaction to be durably recorded.
				retrySQL(t, s, `CREATE FUNCTION omit_second() RETURNS trigger LANGUAGE plpgsql AS $$
     BEGIN IF (to_jsonb(NEW)->>'target_key'='second' OR to_jsonb(NEW)->>'target_id'=(SELECT id FROM exec_targets WHERE target_key='second')) THEN RETURN NULL; END IF; RETURN NEW; END $$;
     CREATE TRIGGER omit_second BEFORE UPDATE OR INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION omit_second()`)
				calls := 0
				s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
					calls++
					return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
				}})
				if _, err := s.AdvanceRun(ctx, run.ID); err == nil || calls != 0 {
					t.Fatalf("omitted write: dispatches=%d error=%v", calls, err)
				}
				got, err := s.GetRun(ctx, run.EnvID, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got.Status != execution.StatusPending {
					t.Fatalf("partial run start %s", got.Status)
				}
				for _, target := range got.Steps[0].Targets {
					if target.Status != execution.StatusPending || target.AttemptCount != 0 || len(target.Attempts) != 0 {
						t.Fatalf("partial attempt for %s", target.TargetKey)
					}
				}
				retrySQL(t, s, `DROP TRIGGER omit_second ON `+table)
				if got = advanceProbe(t, s, got); got.Status != execution.StatusSucceeded || calls != len(hosts) {
					t.Fatalf("recovery: dispatches=%d status=%s", calls, got.Status)
				}
			})
		}
	}
}
