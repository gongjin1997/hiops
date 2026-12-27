package execution_test

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"hiops/internal/execution"
)

func cancelHosts(n int) []string {
	hosts := make([]string, n)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("node-%03d", i)
	}
	return hosts
}

func BenchmarkCancelPendingPostgres(b *testing.B) {
	for _, size := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s := admissionService(b)
			req := admissionRequest(b, cancelHosts(size))
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				run, err := s.CreateRun(b.Context(), req)
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				got, err := s.CancelRun(b.Context(), run.EnvID, run.ID, execution.ResolutionInput{ActorID: "user"})
				if err != nil || got.Status != execution.StatusCancelled || len(got.Steps[0].Targets) != size {
					b.Fatalf("cancel status=%s error=%v", got.Status, err)
				}
			}
		})
	}
}

func TestCancelBatchPostgres(t *testing.T) {
	for _, mode := range []string{"pending", "mixed", "omit target", "omit event", "omit step", "omit run", "omit run event", "omit lock", "omit audit"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := admissionService(t)
			req := admissionRequest(t, cancelHosts(64))
			req.Steps[0].Policy = execution.StepPolicy{MaxConcurrency: 4, RetryCount: 2, RetryIntervalSeconds: 3600}
			child := admissionRequest(t, []string{"node-001"}).Steps[0]
			child.Key = "child"
			child.DependsOn = []string{"apply"}
			req.Steps = append(req.Steps, child)
			probe := &cancelRecordingExecutor{customProbeExecutor: customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				if d.TargetKey == "node-000" {
					return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "first failed"}, nil
				}
				return execution.DispatchResult{ExternalRef: "job-" + d.TargetKey}, nil
			}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				return execution.QueryResult{Done: true, Status: execution.StatusCancelled}, nil
			}}}
			s.Registry.MustRegister(probe)
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if mode != "pending" {
				run = advanceProbe(t, s, run)
			}
			closed := map[string]string{}
			s.OnTargetsTerminal = eachTerminalTarget(func(_ context.Context, _ *sql.Tx, _ execution.Run, st execution.Step, tgt execution.Target) error {
				key := st.StepKey + "/" + tgt.TargetKey
				if _, exists := closed[key]; exists {
					t.Errorf("duplicate callback for %s", key)
				}
				closed[key] = tgt.Status
				return nil
			})
			retrySQL(t, s, `CREATE TABLE cancel_writes(name text);
 CREATE FUNCTION record_cancel() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO cancel_writes VALUES(TG_TABLE_NAME); RETURN NULL; END $$;
 CREATE TRIGGER count_updates AFTER UPDATE ON exec_targets FOR EACH STATEMENT EXECUTE FUNCTION record_cancel();
 CREATE TRIGGER count_events AFTER INSERT ON exec_events FOR EACH STATEMENT EXECUTE FUNCTION record_cancel();
 CREATE TRIGGER count_locks AFTER DELETE ON exec_target_locks FOR EACH STATEMENT EXECUTE FUNCTION record_cancel();
 CREATE FUNCTION omit_cancel() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;`)
			switch mode {
			case "omit target":
				retrySQL(t, s, `CREATE TRIGGER omit BEFORE UPDATE ON exec_targets FOR EACH ROW WHEN (OLD.target_key='node-040') EXECUTE FUNCTION omit_cancel()`)
			case "omit event":
				retrySQL(t, s, `CREATE TRIGGER omit BEFORE INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='target.cancel_requested') EXECUTE FUNCTION omit_cancel()`)
			case "omit audit":
				retrySQL(t, s, `CREATE TRIGGER omit BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION omit_cancel()`)
			case "omit lock":
				retrySQL(t, s, `CREATE TRIGGER omit BEFORE DELETE ON exec_target_locks FOR EACH ROW WHEN (OLD.target_key='node-040') EXECUTE FUNCTION omit_cancel()`)
			case "omit step":
				retrySQL(t, s, `CREATE TRIGGER omit BEFORE UPDATE ON exec_steps FOR EACH ROW WHEN (OLD.step_key='apply') EXECUTE FUNCTION omit_cancel()`)
			case "omit run event":
				retrySQL(t, s, `CREATE TRIGGER omit BEFORE INSERT ON exec_events FOR EACH ROW WHEN (NEW.event_type='run.cancel_requested') EXECUTE FUNCTION omit_cancel()`)
			case "omit run":
				retrySQL(t, s, `CREATE TRIGGER omit BEFORE UPDATE ON exec_runs FOR EACH ROW EXECUTE FUNCTION omit_cancel()`)
			}
			in := execution.ResolutionInput{ActorID: "operator", Rationale: "冻结窗口，停止后续批次"}
			stopped, stopErr := s.CancelRun(ctx, run.EnvID, run.ID, in)
			var writes, events, locks int
			if err := s.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM cancel_writes),
   (SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='target.cancel_requested'
    AND payload_json->>'actor'=$2 AND payload_json->>'rationale'=$3 AND payload_json->>'attempt'='1'),
   (SELECT count(*) FROM exec_target_locks WHERE run_id=$1)`, run.ID, in.ActorID, in.Rationale).Scan(&writes, &events, &locks); err != nil {
				t.Fatal(err)
			}
			if mode != "pending" && mode != "mixed" {
				if stopErr == nil || !strings.Contains(stopErr.Error(), "未能") || writes+events+len(probe.cancelRefs()) != 0 || locks != 64 {
					t.Fatalf("incomplete cancellation committed: err=%v writes=%d events=%d locks=%d cancels=%v", stopErr, writes, events, locks, probe.cancelRefs())
				}
				return
			}
			if stopErr != nil {
				t.Fatal(stopErr)
			}
			t.Logf("target, event and lock statements: %d", writes)
			if writes > 5 {
				t.Errorf("unbounded updates/events/lock releases: %d statements", writes)
			}
			if mode == "pending" {
				if stopped.Status != execution.StatusCancelled || len(closed) != 65 || locks+events+len(probe.cancelRefs()) != 0 {
					t.Errorf("pending status=%s callbacks=%d events=%d locks=%d", stopped.Status, len(closed), events, locks)
				}
				return
			}
			if locks != 3 || events != 3 || stopped.Status != execution.StatusUnconfirmed || stopped.Steps[1].Status != execution.StatusCancelled || !slices.Equal(probe.cancelRefs(), []string{"job-node-001", "job-node-002", "job-node-003"}) {
				t.Errorf("mixed: locks=%d events=%d run=%s child=%s cancels=%v", locks, events, stopped.Status, stopped.Steps[1].Status, probe.cancelRefs())
			}
			if len(closed) != 62 || closed["apply/node-000"] != execution.StatusFailed || closed["child/node-001"] != execution.StatusCancelled {
				t.Errorf("missing terminal callbacks: %d initial failure=%q", len(closed), closed["apply/node-000"])
			}
			if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id=$1 AND target_key IN ('node-001','node-002','node-003')`, run.ID).Scan(&locks); err != nil || locks != 3 {
				t.Errorf("lost active lock %v count=%d", err, locks)
			}
			final := advanceProbe(t, s, stopped)
			if !execution.IsTerminalStatus(final.Status) || len(closed) != 65 {
				t.Errorf("after reconciliation status=%s closed=%d", final.Status, len(closed))
			}
		})
	}
}

func TestCancelManualAttemptsPostgres(t *testing.T) {
	var queried []string
	s, run := resolutionRun(t, execution.StatusManualIntervention, &queried)
	ctx := t.Context()
	input := execution.ResolutionInput{ActorID: "operator", Rationale: "等待真实回执"}
	got, err := s.CancelRun(ctx, run.EnvID, run.ID, input)
	if err != nil || got.Status != execution.StatusUnconfirmed || resolutionLocks(t, s, run.ID) != 2 {
		t.Fatalf("premature terminal status=%s err=%v", got.Status, err)
	}
	for _, st := range got.Steps {
		tgt := st.Targets[0]
		if st.Status != execution.StatusUnconfirmed || tgt.Status != execution.StatusUnconfirmed || tgt.Attempts[0].FinishedAt != nil || tgt.ExternalRef != "job-"+tgt.TargetKey {
			t.Fatalf("lost in-flight attempt %s", st.StepKey)
		}
	}
	got, err = s.ReconcileTarget(ctx, run.EnvID, run.ID, input)
	if err != nil || got.Status != execution.StatusSucceeded || resolutionLocks(t, s, run.ID) != 0 || len(queried) != 2 {
		t.Fatalf("reconcile status=%s queried=%v err=%v", got.Status, queried, err)
	}
}
