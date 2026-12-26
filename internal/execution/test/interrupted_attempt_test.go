package execution_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"hiops/internal/execution"
)

// The scheduler or request can stop after the executor committed work. The
// caller's cancellation must not discard that response, trigger another
// dispatch, or turn a lost response into an automatic retry.
func TestInterruptedAttemptWritebackPostgres(t *testing.T) {
	for _, mode := range []string{"committed", "no response", "started", "query completed", "query interrupted"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			worker, stop := context.WithCancel(ctx)
			defer stop()
			s := admissionService(t)
			req := admissionRequest(t, []string{"first"})
			query := mode == "query completed" || mode == "query interrupted"
			if mode == "committed" {
				req = admissionRequest(t, []string{"first", "queued"})
			}
			calls, polls := 0, 0
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true,
				hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
					calls++
					if !query {
						stop()
					}
					switch mode {
					case "committed":
						return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "committed", Output: json.RawMessage(`{"count":1}`)}, nil
					case "no response":
						return execution.DispatchResult{}, context.Canceled
					default:
						return execution.DispatchResult{ExternalRef: "job-1", Receipt: json.RawMessage(`{"job":"job-1"}`)}, nil
					}
				}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
					polls++
					stop()
					if q.ExternalRef != "job-1" {
						t.Fatalf("wrong job: %s", q.ExternalRef)
					}
					if mode == "query interrupted" && polls == 1 {
						return execution.QueryResult{}, context.Canceled
					}
					return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Message: "observed", Output: json.RawMessage(`{"count":1}`)}, nil
				}})
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if query {
				run = advanceProbe(t, s, run)
			}
			if _, err := s.AdvanceRun(worker, run.ID); !errors.Is(err, context.Canceled) {
				t.Errorf("expected interrupted caller, got %v", err)
			}
			got, err := s.GetRun(ctx, run.EnvID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			tgt := got.Steps[0].Targets[0]
			if calls != 1 || len(tgt.Attempts) != 1 || got.ErrorCount != 0 || tgt.NextRetryAt != nil {
				t.Fatalf("unexpected retry/error: calls=%d attempts=%d errors=%d retry=%v", calls, len(tgt.Attempts), got.ErrorCount, tgt.NextRetryAt)
			}
			switch mode {
			case "committed", "query completed":
				if tgt.Status != execution.StatusSucceeded || tgt.Attempts[0].Status != execution.StatusSucceeded || string(tgt.Output) != `{"count": 1}` {
					t.Errorf("lost result: target=%s attempt=%s output=%s", tgt.Status, tgt.Attempts[0].Status, tgt.Output)
				}
				if mode == "committed" && got.Steps[0].Targets[1].Status != execution.StatusCancelled {
					t.Errorf("queued target %s", got.Steps[0].Targets[1].Status)
				}
			case "no response":
				if got.Status != execution.StatusUnconfirmed || tgt.Status != execution.StatusUnconfirmed || tgt.Attempts[0].Status != execution.StatusUnconfirmed {
					t.Errorf("unknown result: run=%s target=%s attempt=%s", got.Status, tgt.Status, tgt.Attempts[0].Status)
				}
				if next := advanceProbe(t, s, got); next.Status != execution.StatusUnconfirmed || calls != 1 || polls != 0 {
					t.Errorf("lost result replayed: run=%s calls=%d polls=%d", next.Status, calls, polls)
				}
			case "started", "query interrupted":
				if tgt.ExternalRef != "job-1" || tgt.Attempts[0].ExternalRef != "job-1" || string(tgt.Receipt) != `{"job": "job-1"}` {
					t.Errorf("lost live work: ref=%q receipt=%s", tgt.ExternalRef, tgt.Receipt)
				}
				if next := advanceProbe(t, s, got); next.Status != execution.StatusSucceeded || calls != 1 {
					t.Errorf("cannot resume polling: run=%s calls=%d polls=%d", next.Status, calls, polls)
				}
			}
		})
	}
}

func TestExecutorTimeoutKeepsJobReferencePostgres(t *testing.T) {
	s := admissionService(t)
	calls, queries := 0, 0
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true,
		hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
			calls++
			// An upstream deadline can expire while the scheduler itself is healthy.
			return execution.DispatchResult{ExternalRef: "still-checkable", Receipt: json.RawMessage(`{"serial":1}`)}, context.DeadlineExceeded
		}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
			queries++
			if q.ExternalRef != "still-checkable" || string(q.Receipt) != `{"serial": 1}` {
				t.Errorf("wrong job or receipt: %s %s", q.ExternalRef, q.Receipt)
			}
			return execution.QueryResult{Done: true, Status: execution.StatusSucceeded}, nil
		}})
	run, err := s.CreateRun(t.Context(), admissionRequest(t, []string{"one"}))
	if err != nil {
		t.Fatal(err)
	}
	got := advanceProbe(t, s, run)
	tgt := got.Steps[0].Targets[0]
	if got.Status != execution.StatusUnconfirmed || tgt.ExternalRef != "still-checkable" || tgt.NextRetryAt != nil || len(tgt.Attempts) != 1 || tgt.Attempts[0].ExternalRef != tgt.ExternalRef {
		t.Fatalf("interrupted status=%s job=%s retry=%v", got.Status, tgt.ExternalRef, tgt.NextRetryAt)
	}
	if next := advanceProbe(t, s, got); next.Status != execution.StatusSucceeded || calls != 1 || queries != 1 {
		t.Fatalf("resolution status=%s calls=%d queries=%d", next.Status, calls, queries)
	}
}
