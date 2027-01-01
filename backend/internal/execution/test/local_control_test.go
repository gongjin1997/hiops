package execution_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"hiops/internal/execution"
)

func TestLocalControlAtomicPostgres(t *testing.T) {
	for _, typ := range []string{"startStep", "sleepStep"} {
		for _, event := range []string{"target", "run"} {
			t.Run(typ+"/"+event, func(t *testing.T) {
				s, counter := countedExecution(t)
				ctx := t.Context()
				req := admissionRequest(t, nil)
				req.Steps = []execution.StepSpec{{Key: "start", Name: "起点", ExecutorType: typ}}
				run, err := s.CreateRun(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				failed := errors.New("injected local callback failure")
				if event == "target" {
					s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error { return failed })
				} else {
					s.OnRunTerminal = func(context.Context, *sql.Tx, execution.Run) error { return failed }
				}
				if _, err := s.AdvanceRun(ctx, run.ID); !errors.Is(err, failed) {
					t.Fatalf("callback error=%v", err)
				}
				after, err := s.GetRun(ctx, run.EnvID, run.ID)
				if err != nil || after.Status != execution.StatusPending || after.Steps[0].Status != execution.StatusPending || after.Steps[0].Targets[0].AttemptCount != 0 {
					t.Fatalf("control stuck without an external job: status=%s err=%v", after.Status, err)
				}
				s.OnTargetsTerminal = nil
				s.OnRunTerminal = nil
				retrySQL(t, s, "UPDATE exec_runs SET error_count=2,error_message='internal' WHERE id=$1", run.ID)
				counter.calls.Store(0)
				run = advanceProbe(t, s, run)
				t.Logf("control step and detail read: %d calls", counter.calls.Load())
				tgt := run.Steps[0].Targets[0]
				want := "控制步骤已完成"
				if typ == "sleepStep" {
					want = "无需等待，立即完成"
				}
				if run.Status != execution.StatusSucceeded || run.ErrorCount != 0 || run.ErrorMessage != "" || len(tgt.Attempts) != 1 || tgt.Attempts[0].Message != want || tgt.Attempts[0].FinishedAt == nil || tgt.ExternalRef != "" {
					t.Fatalf("recovery: status=%s attempts=%d ref=%s", run.Status, tgt.AttemptCount, tgt.ExternalRef)
				}
				var started int
				if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='run.started'", run.ID).Scan(&started); err != nil || started != 1 {
					t.Fatalf("start events=%d err=%v", started, err)
				}
			})
		}
	}

}

func TestLocalControlOverridePostgres(t *testing.T) {
	s := admissionService(t)
	s.DB.SetMaxOpenConns(1)
	req := admissionRequest(t, nil)
	req.Steps = []execution.StepSpec{{Key: "start", ExecutorType: "startStep"}}
	// A registry override with the same type string is still an external
	// executor. It must be able to use the only database connection.
	calls := 0
	s.Registry.MustRegister(&customProbeExecutor{typ: "startStep", hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		calls++
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		run, err := s.GetRun(ctx, d.EnvID, d.RunID)
		if err != nil || run.Steps[0].Targets[0].Status != execution.StatusRunning {
			t.Fatalf("missing committed reservation: %v", err)
		}
		return execution.DispatchResult{Done: true, Status: execution.StatusSucceededWithWarnings, Message: "custom"}, nil
	}})
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	run = advanceProbe(t, s, run)
	if run.Status != execution.StatusSucceededWithWarnings || calls != 1 {
		t.Fatalf("status=%s calls=%d", run.Status, calls)
	}
}

func TestControlInputAndReceipt(t *testing.T) {
	r := execution.NewRegistry()
	execution.RegisterBuiltins(r, execution.TemplateStepAdapter{})
	for typ, cases := range map[string][]string{
		"startStep": {`{"note":false}`, `{"hosts":["n"],"path":"/tmp/x"}`, `null`},
		"sleepStep": {`{"sleepSecond":1}`, `{"seconds":1,"sleepSecond":2}`, `{"seconds":86400,"millis":1}`, `{"millis":86400001}`, `{"seconds":null}`, `{"SECONDS":2}`, `{"millis":9223372036854775807}`},
	} {
		ctrl, ok := r.Get(typ)
		if !ok {
			t.Fatal(typ)
		}
		for _, input := range cases {
			if err := ctrl.Validate(t.Context(), []byte(input)); err == nil {
				t.Errorf("%s accepted %s", typ, input)
			}
		}
	}
	wait, _ := r.Get("sleepStep")
	for _, raw := range []string{`{}`, `{"wakeAt":"not-a-time"}`, `{"wakeAt":null}`} {
		res, err := wait.Query(t.Context(), execution.QueryRequest{Receipt: []byte(raw)})
		if err != nil || !res.Done || res.Status != execution.StatusFailed {
			t.Errorf("bad delay receipt %s: status=%s err=%v", raw, res.Status, err)
		}
	}
}

func TestDelayedControlPostgres(t *testing.T) {
	for _, broken := range []bool{false, true} {
		s := admissionService(t)
		req := admissionRequest(t, nil)
		req.Steps = []execution.StepSpec{
			{Key: "wait", ExecutorType: "sleepStep", Input: []byte(`{"seconds":60,"millis":500}`)},
			{Key: "next", ExecutorType: "startStep", DependsOn: []string{"wait"}},
		}
		run, err := s.CreateRun(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		run = advanceProbe(t, s, run)
		target := run.Steps[0].Targets[0]
		if target.Status != execution.StatusRunning || target.ExternalRef == "" || len(target.Attempts) != 1 || target.StartedAt == nil {
			t.Fatal("timer not reserved")
		}
		var interval float64
		err = s.DB.QueryRowContext(t.Context(), `SELECT extract(epoch FROM (receipt_json->>'wakeAt')::timestamptz-started_at) FROM exec_targets WHERE id=$1`, target.ID).Scan(&interval)
		if err != nil || interval < 60.49 || interval > 60.51 {
			t.Fatalf("wake deadline not based on reservation: %.3f, %v", interval, err)
		}
		run = advanceProbe(t, s, run)
		if run.Steps[1].Targets[0].AttemptCount > 0 || run.Steps[0].Status != execution.StatusRunning {
			t.Fatal("delay skipped")
		}
		receipt := `{"wakeAt":"2000-01-01T00:00:00Z"}`
		want := execution.StatusSucceeded
		if broken {
			receipt = "{}"
			want = execution.StatusFailed
		}
		retrySQL(t, s, `UPDATE exec_targets SET receipt_json=$1 WHERE id=$2`, receipt, target.ID)
		run = advanceProbe(t, s, run)
		if run.Steps[0].Status != want || run.Steps[0].Targets[0].AttemptCount != 1 {
			t.Fatalf("delay status=%s, want %s", run.Steps[0].Status, want)
		}
		if broken {
			if run.Steps[1].Targets[0].AttemptCount > 0 || run.Status != execution.StatusFailed {
				t.Fatal("bad receipt allowed downstream step")
			}
		} else if run = advanceProbe(t, s, run); run.Status != execution.StatusSucceeded {
			t.Fatalf("run=%s", run.Status)
		}
	}
}

func TestCompiledHostTargets(t *testing.T) {
	r := execution.NewRegistry()
	execution.RegisterBuiltins(r, execution.TemplateStepAdapter{})
	for _, kind := range []string{"sendFile", "script", "sendArtifact"} {
		t.Run(kind, func(t *testing.T) {
			e, ok := r.Get(kind)
			if !ok {
				t.Fatal(kind)
			}
			req := execution.ExpandRequest{RunKind: execution.KindTemplate, ServiceName: "work"}
			for _, raw := range []string{`{"host":"one"}`, `{"nodeIds":["one"]}`, `{"hosts":[{"ip":"one"}]}`, `{"targets":["one"]}`, `{"hosts":[]}`, `{"hosts":[" one"]}`} {
				req.StepInput = []byte(raw)
				if _, err := e.ExpandTargets(t.Context(), req); err == nil {
					t.Errorf("accepted %s", raw)
				}
			}
			req.StepInput = []byte(`{"hosts":["node-2","node-1","node-2","with,comma"],"serviceName":"api"}`)
			for _, run := range []string{execution.KindTemplate, execution.KindDeliveryPlan} {
				req.RunKind = run
				service := req.ServiceName
				if run == execution.KindDeliveryPlan {
					service = "api"
				}
				targets, err := e.ExpandTargets(t.Context(), req)
				if err != nil || len(targets) != 3 {
					t.Fatalf("targets=%+v err=%v", targets, err)
				}
				for i, key := range []string{"node-2", "node-1", "with,comma"} {
					if targets[i].Key != key || targets[i].ServiceName != service || targets[i].Kind != execution.TargetHost {
						t.Errorf("%s: %+v", run, targets[i])
					}
				}
			}
		})
	}
}

func TestCompiledVerificationTargets(t *testing.T) {
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, execution.TemplateStepAdapter{})
	check, ok := reg.Get("serviceCheck")
	if !ok {
		t.Fatal("missing verification executor")
	}
	req := execution.ExpandRequest{RunKind: execution.KindDeliveryVerify}
	for _, kind := range []string{"host", "database", "container", "external", "", "invalid"} {
		req.StepInput = []byte(`{"serviceName":"orders","targetKind":"` + kind + `","targets":["database:sample/test","database:sample/test"]}`)
		targets, err := check.ExpandTargets(t.Context(), req)
		if kind == "" || kind == "invalid" {
			if err == nil {
				t.Fatal("accepted missing or invalid target kind")
			}
			continue
		}
		if err != nil || len(targets) != 1 || targets[0].Kind != kind || targets[0].ServiceName != "orders" {
			t.Fatalf("did not use declared kind %s: %+v err=%v", kind, targets, err)
		}
	}
	req.RunKind = execution.KindTemplate
	req.StepInput = []byte(`{"serviceName":"orders","targetKind":"host","targets":["a"]}`)
	if _, err := check.ExpandTargets(t.Context(), req); err == nil {
		t.Fatal("accepted a service check outside a verification project")
	}
}
