package execution_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"hiops/internal/execution"
)

func TestResultBatchPostgres(t *testing.T) {
	for _, mode := range []string{"completed", "async", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			const n = 64
			s, counter := countedExecution(t)
			req := admissionRequest(t, cancelHosts(n))
			req.Steps[0].Policy = execution.StepPolicy{}
			payload := func(key string) json.RawMessage {
				data, err := json.Marshal(map[string]string{"node": key, "text": "状态：\n完成 \"OK\"，路径 C:\\Test"})
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				done := mode == "completed" || mode == "mixed" && d.TargetKey[len(d.TargetKey)-1]%2 == 0
				result := execution.DispatchResult{ExternalRef: "job-" + d.TargetKey, Receipt: payload(d.TargetKey)}
				if done {
					result.Done = true
					result.Status = execution.StatusSucceeded
					result.Message = "已完成 " + d.TargetKey
					result.Output = payload(d.TargetKey)
				}
				return result, nil
			}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Message: "已完成 " + q.TargetKey, Output: payload(q.TargetKey)}, nil
			}})
			run, err := s.CreateRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			closed := map[string]int{}
			batches := 0
			s.OnTargetsTerminal = func(_ context.Context, _ *sql.Tx, snapshot execution.Run, items []execution.TerminalTarget) error {
				batches++
				expected := n
				if mode == "mixed" {
					expected = n / 2
				}
				if len(items) != expected {
					t.Fatalf("callback batch=%d want=%d", len(items), expected)
				}
				var prev string
				for _, item := range items {
					tgt := item.Target
					if item.Step != &snapshot.Steps[0] || tgt.StepID != item.Step.ID || tgt.TargetKey <= prev {
						t.Fatalf("invalid callback order or step: %s after %s", tgt.TargetKey, prev)
					}
					prev = tgt.TargetKey
					closed[tgt.ID]++
					if tgt.FinishedAt == nil || len(tgt.Attempts) != 1 || tgt.Attempts[0].FinishedAt == nil || !tgt.FinishedAt.Equal(*tgt.Attempts[0].FinishedAt) {
						t.Errorf("missing final timestamps: %s", tgt.TargetKey)
					}
				}
				return nil
			}
			counter.calls.Store(0)
			run = advanceProbe(t, s, run)
			t.Logf("dispatch and read back %d targets: %d calls", n, counter.calls.Load())
			// Keep one live guard before each external dispatch. All other
			// registration and writeback calls should be per step or per run.
			if calls := counter.calls.Load(); calls > n+28 {
				t.Errorf("per-target writeback: %d calls", calls)
			}
			if mode != "completed" {
				if run.Status != execution.StatusRunning {
					t.Fatalf("async run=%s", run.Status)
				}
				for _, tgt := range run.Steps[0].Targets {
					if tgt.ExternalRef != "job-"+tgt.TargetKey || tgt.Attempts[0].ExternalRef != tgt.ExternalRef || tgt.Status == execution.StatusRunning && (tgt.FinishedAt != nil || tgt.Attempts[0].FinishedAt != nil || closed[tgt.ID] != 0) {
						t.Fatalf("invalid in-flight target %s", tgt.TargetKey)
					}
				}
				counter.calls.Store(0)
				run = advanceProbe(t, s, run)
				t.Logf("poll and read back %d targets: %d calls", n, counter.calls.Load())
				if calls := counter.calls.Load(); calls > 28 {
					t.Errorf("per-target query writeback: %d calls", calls)
				}
			}
			if run.Status != execution.StatusSucceeded || len(closed) != n || resolutionLocks(t, s, run.ID) != 0 || batches != map[string]int{"completed": 1, "async": 1, "mixed": 2}[mode] {
				t.Fatalf("run=%s closed=%d batches=%d", run.Status, len(closed), batches)
			}
			for i, tgt := range run.Steps[0].Targets {
				key := fmt.Sprintf("node-%03d", i)
				if tgt.TargetKey != key || closed[tgt.ID] != 1 || tgt.Status != execution.StatusSucceeded || tgt.Attempts[0].Message != "已完成 "+key || tgt.Attempts[0].ExternalRef != "job-"+key {
					t.Fatalf("mismatched result %s", key)
				}
				for _, raw := range []json.RawMessage{tgt.Receipt, tgt.Output, tgt.Attempts[0].Output} {
					var data map[string]string
					if err := json.Unmarshal(raw, &data); err != nil || data["node"] != key || data["text"] != "状态：\n完成 \"OK\"，路径 C:\\Test" {
						t.Fatalf("mismatched receipt %s: %s err=%v", key, raw, err)
					}
				}
			}
			var completions, dispatched int
			err = s.DB.QueryRowContext(t.Context(), `SELECT count(*) FILTER (WHERE event_type='target.succeeded'),
    count(*) FILTER (WHERE event_type='target.dispatched' AND payload_json->>'externalRef' LIKE 'job-%')
   FROM exec_events WHERE run_id=$1`, run.ID).Scan(&completions, &dispatched)
			if err != nil || completions != n || dispatched != map[string]int{"completed": 0, "async": n, "mixed": n / 2}[mode] {
				t.Fatalf("events=%d/%d err=%v", completions, dispatched, err)
			}
		})
	}
}

func TestResultBatchAtomicPostgres(t *testing.T) {
	for _, table := range []string{"exec_targets", "exec_attempts", "exec_events"} {
		t.Run(table, func(t *testing.T) {
			s := admissionService(t)
			ctx := t.Context()
			run, err := s.CreateRun(ctx, admissionRequest(t, []string{"one", "two", "three"}))
			if err != nil {
				t.Fatal(err)
			}
			op := "UPDATE"
			if table == "exec_events" {
				op = "INSERT"
			}
			retrySQL(t, s, `CREATE FUNCTION omit_batch_result() RETURNS trigger LANGUAGE plpgsql AS $$
    BEGIN IF COALESCE(to_jsonb(NEW)->>'target_id',to_jsonb(NEW)->>'id')=(SELECT id FROM exec_targets WHERE target_key='two')
     THEN RETURN NULL; END IF; RETURN NEW; END $$;
    CREATE TRIGGER omit BEFORE `+op+` ON `+table+` FOR EACH ROW WHEN (NEW.status='succeeded') EXECUTE FUNCTION omit_batch_result()`)
			closed := 0
			s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error {
				closed++
				return nil
			})
			if _, err := s.AdvanceRun(ctx, run.ID); err == nil {
				t.Fatal("accepted incomplete result")
			}
			current, err := s.GetRun(ctx, run.EnvID, run.ID)
			if err != nil || current.Status != execution.StatusRunning || closed != 0 || resolutionLocks(t, s, run.ID) != 3 {
				t.Fatalf("partial write: run=%s closed=%d err=%v", current.Status, closed, err)
			}
			for _, tgt := range current.Steps[0].Targets {
				if tgt.Status != execution.StatusRunning || tgt.Attempts[0].Status != execution.StatusRunning || tgt.Attempts[0].FinishedAt != nil {
					t.Fatalf("changed %s", tgt.TargetKey)
				}
			}
		})
	}
}

func TestResultBatchLateWritebackPostgres(t *testing.T) {
	for _, mode := range []string{"dispatch", "query"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			ctx := t.Context()
			run, err := s.CreateRun(ctx, admissionRequest(t, []string{"one", "two", "three"}))
			if err != nil {
				t.Fatal(err)
			}
			stop := func() {
				stopped, err := s.CancelRun(ctx, run.EnvID, run.ID, execution.ResolutionInput{Rationale: "during last call"})
				if err != nil || stopped.Status != execution.StatusUnconfirmed {
					t.Fatalf("stop=%s err=%v", stopped.Status, err)
				}
			}
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				if mode == "query" {
					return execution.DispatchResult{ExternalRef: "job-" + d.TargetKey}, nil
				}
				if d.TargetKey == "three" {
					stop()
				}
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
			}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				if q.TargetKey == "three" {
					stop()
					// A human decision for a single target wins over its stale query.
					if _, err := s.AbandonTarget(ctx, run.EnvID, run.ID, execution.ResolutionInput{TargetID: run.Steps[0].Targets[0].ID, Rationale: "confirmed failure"}); err != nil {
						t.Fatal(err)
					}
				}
				return execution.QueryResult{Done: true, Status: execution.StatusSucceeded}, nil
			}})
			run = advanceProbe(t, s, run)
			want, late := execution.StatusSucceeded, 3
			if mode == "query" {
				run = advanceProbe(t, s, run)
				want, late = execution.StatusFailed, 2
			}
			var events int
			if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='target.late_writeback'", run.ID).Scan(&events); err != nil {
				t.Fatal(err)
			}
			if run.Status != want || run.Steps[0].Targets[0].Attempts[0].Status != want || events != late || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("run=%s attempt=%s late=%d", run.Status, run.Steps[0].Targets[0].Attempts[0].Status, events)
			}
		})
	}
}
