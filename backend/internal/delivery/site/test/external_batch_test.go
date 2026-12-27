package site_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// Keep the application's actual execution callbacks. Only the script
// transport is synthetic, so terminal writes still use the kernel transaction.
func trackedHosts(t testing.TB, n int) *sampleproduct.ClusterHarness {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_live_inventory(environment_id,service_name,target_key)
 SELECT $1,service,'node-'||lpad(i::text,4,'0') FROM generate_series(1,$2::int) i CROSS JOIN (VALUES('api'),('web')) s(service)`, h.EnvID, n); err != nil {
		t.Fatal(err)
	}
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, execution.TemplateStepAdapter{
		Dispatch: func(_ context.Context, _ string, r execution.DispatchRequest) (execution.DispatchResult, error) {
			return execution.DispatchResult{ExternalRef: "job-" + r.TargetKey}, nil
		},
		Query: func(context.Context, string, execution.QueryRequest) (execution.QueryResult, error) {
			return execution.QueryResult{Done: true, Status: execution.StatusSucceeded}, nil
		},
	})
	probe, ok := reg.Get("script")
	if !ok {
		t.Fatal("script executor not registered")
	}
	h.Server.ExecutionService().Registry.MustRegister(probe)
	return h
}

func dispatchExternal(t testing.TB, h *sampleproduct.ClusterHarness, n int, kind, name string) execution.Run {
	t.Helper()
	hosts := make([]string, n)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("node-%04d", i+1)
	}
	raw, err := json.Marshal(map[string]any{"hosts": hosts})
	if err != nil {
		t.Fatal(err)
	}
	kernel := h.Server.ExecutionService()
	run, err := kernel.CreateRun(t.Context(), execution.CreateRunRequest{
		EnvID: h.EnvID, Kind: kind, Name: name, Actor: "operator", ServiceName: "api",
		Steps: []execution.StepSpec{{Key: "one", Name: "步骤", ExecutorType: "script", Input: raw}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kernel.AdvanceRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestExternalInventoryBatchPostgres(t *testing.T) {
	h := trackedHosts(t, 75)
	kernel := h.Server.ExecutionService()
	exec := func(q string) {
		t.Helper()
		if _, err := h.DB.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_live_inventory(environment_id,service_name,target_key) VALUES('another','api','node-0076');
 CREATE TABLE external_batches(n int);
 CREATE FUNCTION count_external() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO external_batches SELECT count(*) FROM changed; RETURN NULL; END $$;
 CREATE TRIGGER count_external AFTER INSERT ON delivery_live_inventory_events
 REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION count_external()`)
	for _, tc := range []struct{ kind, name, source, summary string }{
		{execution.KindOpsJob, "任务", "ops_job", "任务"},
		{execution.KindTemplate, "", "deploy_stack", "步骤"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			exec("TRUNCATE external_batches")
			run := dispatchExternal(t, h, 100, tc.kind, tc.name)
			if _, err := kernel.AdvanceRun(t.Context(), run.ID); err != nil {
				t.Fatal(err)
			}
			var calls, inserts, events, keys, matched int
			err := h.DB.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM external_batches),
 (SELECT coalesce(sum(n),0) FROM external_batches),count(*),count(DISTINCT target_key),
 count(*) FILTER(WHERE environment_id=$2 AND source_kind=$3 AND actor='operator' AND summary=$4 AND target_key BETWEEN 'node-0001' AND 'node-0075')
 FROM delivery_live_inventory_events WHERE run_id=$1`, run.ID, h.EnvID, tc.source, tc.summary).Scan(&calls, &inserts, &events, &keys, &matched)
			if err != nil || calls != 1 || inserts != 75 || events != 75 || keys != 75 || matched != 75 {
				t.Fatalf("100 hosts, 75 tracked twice: statements=%d writes=%d events=%d keys=%d matched=%d err=%v", calls, inserts, events, keys, matched, err)
			}
		})
	}
	exec(`CREATE FUNCTION drop_external() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER drop_external BEFORE INSERT ON delivery_live_inventory_events
 FOR EACH ROW WHEN (NEW.target_key='node-0022') EXECUTE FUNCTION drop_external()`)
	run := dispatchExternal(t, h, 100, execution.KindOpsJob, "失败回滚")
	if _, err := kernel.AdvanceRun(t.Context(), run.ID); err == nil {
		t.Fatal("missed change was accepted")
	}
	var active, events int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*),(SELECT count(*) FROM delivery_live_inventory_events WHERE run_id=$1)
 FROM exec_targets WHERE run_id=$1 AND status='running'`, run.ID).Scan(&active, &events); err != nil || active != 100 || events != 0 {
		t.Fatalf("partial commit: active=%d events=%d err=%v", active, events, err)
	}
	exec("DROP TRIGGER drop_external ON delivery_live_inventory_events")
	if _, err := kernel.AdvanceRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM delivery_live_inventory_events WHERE run_id=$1`, run.ID).Scan(&events); err != nil || events != 75 {
		t.Fatalf("retry: events=%d err=%v", events, err)
	}
	t.Run("multiple steps on the same host", func(t *testing.T) {
		tx, err := h.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		target := func(name, kind, status string) execution.TerminalTarget {
			return execution.TerminalTarget{Step: &execution.Step{Name: name}, Target: &execution.Target{TargetKey: "node-0001", TargetKind: kind, Status: status}}
		}
		items := []execution.TerminalTarget{
			target("一", execution.TargetHost, execution.StatusFailed),
			target("二", execution.TargetHost, execution.StatusSucceededWithWarnings),
			target("三", execution.TargetHost, execution.StatusCancelled),
			target("四", execution.TargetHost, execution.StatusSkipped),
			target("五", execution.TargetExternal, execution.StatusSucceeded),
		}
		snapshot := execution.Run{ID: "same-host", EnvID: h.EnvID, Kind: execution.KindOpsJob}
		if err := kernel.OnTargetsTerminal(t.Context(), tx, snapshot, items); err != nil {
			t.Fatal(err)
		}
		var summaries string
		if err := tx.QueryRowContext(t.Context(), `SELECT string_agg(summary,'' ORDER BY summary COLLATE "C") FROM delivery_live_inventory_events WHERE run_id='same-host'`).Scan(&summaries); err != nil || summaries != "一二" {
			t.Fatalf("summaries=%q err=%v", summaries, err)
		}
	})
}

func BenchmarkExternalInventoryPostgres(b *testing.B) {
	h := trackedHosts(b, 1000)
	svc := h.Server.ExecutionService()
	for _, size := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				run := dispatchExternal(b, h, size, execution.KindOpsJob, "基准任务")
				b.StartTimer()
				_, err := svc.AdvanceRun(b.Context(), run.ID)
				b.StopTimer()
				if err != nil {
					b.Fatal(err)
				}
				var events int
				if err := h.DB.QueryRowContext(b.Context(), "SELECT count(*) FROM delivery_live_inventory_events WHERE run_id=$1", run.ID).Scan(&events); err != nil || events != size {
					b.Fatalf("events=%d want=%d err=%v", events, size, err)
				}
				b.StartTimer()
			}
		})
	}
}
