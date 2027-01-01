package execution_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"hiops/internal/execution"
)

// Neither a contradictory completion nor a lost reference proves that
// it is safe to dispatch another request.
func TestExecutorResultContractPostgres(t *testing.T) {
	for _, mode := range []string{"dispatch", "poll", "reconcile", "missing reference"} {
		for _, status := range []string{execution.StatusPending, execution.StatusRunning} {
			t.Run(mode+"/"+status, func(t *testing.T) {
				s := admissionService(t)
				calls := 0
				s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
					calls++
					switch mode {
					case "dispatch":
						return execution.DispatchResult{Done: true, Status: status, ExternalRef: "job"}, nil
					case "missing reference":
						return execution.DispatchResult{Status: status}, nil
					default:
						return execution.DispatchResult{ExternalRef: "job"}, nil
					}
				}, qHook: func(execution.QueryRequest) (execution.QueryResult, error) {
					return execution.QueryResult{Done: true, Status: status}, nil
				}})
				ctx := t.Context()
				run, err := s.CreateRun(ctx, admissionRequest(t, []string{"one"}))
				if err != nil {
					t.Fatal(err)
				}
				run = advanceProbe(t, s, run)
				switch mode {
				case "poll":
					run = advanceProbe(t, s, run)
				case "reconcile":
					run, err = s.ReconcileTarget(ctx, run.EnvID, run.ID, execution.ResolutionInput{})
					if err != nil {
						t.Fatal(err)
					}
				}
				for round := 0; round < 2; round++ {
					if round > 0 {
						run = advanceProbe(t, s, run)
					}
					tgt := run.Steps[0].Targets[0]
					if run.Status != execution.StatusUnconfirmed || tgt.Status != execution.StatusUnconfirmed || tgt.ErrorMessage == "" ||
						tgt.NextRetryAt != nil || tgt.FinishedAt != nil || tgt.AttemptCount != 1 || len(tgt.Attempts) != 1 || tgt.Attempts[0].Status != execution.StatusUnconfirmed || tgt.Attempts[0].FinishedAt != nil || calls != 1 || resolutionLocks(t, s, run.ID) != 1 {
						t.Fatalf("round=%d run=%s status=%s calls=%d attempts=%d", round, run.Status, tgt.Status, calls, tgt.AttemptCount)
					}
					if mode != "missing reference" && (tgt.ExternalRef != "job" || tgt.Attempts[0].ExternalRef != "job") {
						t.Fatal("lost reference")
					}
				}
			})
		}
	}
}

func TestReconcileRetryBudgetPostgres(t *testing.T) {
	for _, status := range []string{execution.StatusRunning, execution.StatusUnconfirmed, execution.StatusManualIntervention, "isolated"} {
		t.Run(status, func(t *testing.T) {
			s := admissionService(t)
			dispatchStatus := status
			if status == "isolated" {
				dispatchStatus = execution.StatusRunning
			}
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
				return execution.DispatchResult{Done: dispatchStatus != execution.StatusRunning, Status: dispatchStatus, ExternalRef: "job"}, nil
			}, qHook: func(execution.QueryRequest) (execution.QueryResult, error) {
				return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "failed upstream"}, nil
			}})
			ctx := t.Context()
			req := admissionRequest(t, []string{"one"})
			req.Steps[0].Policy.RetryIntervalSeconds = 3600
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			run = advanceProbe(t, s, run)
			if status == "isolated" {
				retrySQL(t, s, "UPDATE exec_runs SET status='manual_intervention',error_count=5 WHERE id=$1", run.ID)
			}
			closed := 0
			s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error {
				closed++
				return nil
			})
			run, err = s.ReconcileTarget(ctx, run.EnvID, run.ID, execution.ResolutionInput{})
			if err != nil {
				t.Fatal(err)
			}
			tgt := run.Steps[0].Targets[0]
			if tgt.Status != execution.StatusFailed || tgt.Attempts[0].Status != execution.StatusFailed || tgt.Attempts[0].FinishedAt == nil {
				t.Fatalf("missing attempt failure: %s", tgt.Status)
			}
			if status == execution.StatusRunning {
				if run.Status != execution.StatusRunning || tgt.FinishedAt != nil || tgt.NextRetryAt == nil || time.Until(*tgt.NextRetryAt) < 59*time.Minute || closed != 0 || resolutionLocks(t, s, run.ID) != 1 {
					t.Fatalf("scheduled retry: run=%s callbacks=%d next=%v", run.Status, closed, tgt.NextRetryAt)
				}
				run = advanceProbe(t, s, run)
				if run.Steps[0].Targets[0].AttemptCount != 1 {
					t.Fatal("retry started before its due time")
				}
			} else if run.Status != execution.StatusFailed || tgt.MaxAttempts != tgt.AttemptCount || tgt.FinishedAt == nil || tgt.NextRetryAt != nil || closed != 1 || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("uncertain outcome replayable: run=%s callbacks=%d budget=%d/%d", run.Status, closed, tgt.AttemptCount, tgt.MaxAttempts)
			}
		})
	}
}

func TestExecutorResultAtomicPostgres(t *testing.T) {
	for _, table := range []string{"exec_attempts", "exec_targets", "exec_events"} {
		t.Run(table, func(t *testing.T) {
			ctx := t.Context()
			var queried []string
			s, run := resolutionRun(t, execution.StatusUnconfirmed, &queried)
			op := "UPDATE"
			if table == "exec_events" {
				op = "INSERT"
			}
			retrySQL(t, s, `CREATE FUNCTION omit_result() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
  CREATE TRIGGER omit BEFORE `+op+` ON `+table+` FOR EACH ROW EXECUTE FUNCTION omit_result()`)
			called := 0
			s.OnTargetsTerminal = eachTerminalTarget(func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error {
				called++
				return nil
			})
			if _, err := s.ReconcileTarget(ctx, run.EnvID, run.ID, execution.ResolutionInput{}); err == nil {
				t.Fatal("accepted incomplete result")
			}
			after, err := s.GetRun(ctx, run.EnvID, run.ID)
			if err != nil || after.Status != execution.StatusUnconfirmed || called != 0 || resolutionLocks(t, s, run.ID) != 2 {
				t.Fatalf("partially settled run=%s calls=%d err=%v", after.Status, called, err)
			}
			for _, st := range after.Steps {
				target := st.Targets[0]
				if target.Status != execution.StatusUnconfirmed || target.Attempts[0].Status != execution.StatusUnconfirmed || target.Attempts[0].FinishedAt != nil {
					t.Fatalf("partial target %s", target.TargetKey)
				}
			}
		})
	}
}

func TestCommittedEnvironmentParameters(t *testing.T) {
	run := execution.Run{Kind: execution.KindTemplate, ID: "run", EnvID: "lab", Status: execution.StatusFailed}
	step := func(name, key string) execution.Step {
		t.Helper()
		target := execution.Target{ID: "target-" + name, RunID: run.ID, StepID: name, TargetKind: execution.TargetExternal, TargetKey: "config", Status: execution.StatusSucceeded}
		batch := execution.DefaultIdempotencyKey(execution.DispatchRequest{EnvID: run.EnvID, RunID: run.ID, StepKey: name, TargetKind: target.TargetKind, TargetKey: target.TargetKey})
		raw, err := json.Marshal(map[string]any{"targetId": target.ID, "batchId": batch, "count": 1, "changed": 1, "parameterNames": []string{key}})
		if err != nil {
			t.Fatal(err)
		}
		target.Receipt = raw
		return execution.Step{RunID: run.ID, ID: name, StepKey: name, ExecutorType: "updateConfig", Status: execution.StatusSucceeded, Targets: []execution.Target{target}}
	}
	mq, db, failed := step("mq", "MQ_HOST"), step("db", "DB_PORT"), step("failed", "OTHER")
	failed.Status = execution.StatusFailed
	run.Steps = []execution.Step{mq, db, failed}
	if changes := run.ConfigChanges(); changes == nil || changes.Count != 2 || changes.Changed != 2 || !slices.Equal(changes.ParameterNames, []string{"DB_PORT", "MQ_HOST"}) {
		t.Fatalf("completed steps must retain their receipts: %+v", changes)
	}
	for _, breakReceipt := range []func(*execution.Step){
		func(s *execution.Step) { s.ExecutorType = "script" },
		func(s *execution.Step) { s.Status = execution.StatusSkipped },
		func(s *execution.Step) { s.StepKey = "wrong" },
		func(s *execution.Step) { s.Targets[0].ID = "other" },
		func(s *execution.Step) { s.Targets[0].RunID = "another" },
		func(s *execution.Step) { s.Targets[0].Status = execution.StatusFailed },
		func(s *execution.Step) { s.Targets[0].Receipt = nil },
		func(s *execution.Step) { s.Targets[0].Receipt = mq.Targets[0].Receipt },
	} {
		run.Steps = []execution.Step{step("db", "DB_PORT")}
		breakReceipt(&run.Steps[0])
		if run.ConfigChanges() != nil {
			t.Errorf("invalid receipt was accepted for %+v", run.Steps[0])
		}
	}
}

func TestFailureReasonPicksTheUsefulLine(t *testing.T) {
	for name, tc := range map[string]struct{ message, want string }{
		"平台自己的一句话原样保留": {"目标执行超过截止时间", "目标执行超过截止时间"},
		"只有一行输出时去掉前缀":  {"节点运维脚本失败 /bin/sh: 2: python3: not found", "/bin/sh: 2: python3: not found"},
		"原因在中间，后面是收尾": {
			"节点运维脚本失败 解压安装包\n启动 redis\nbind: Address already in use 0.0.0.0:6379\n恢复原来的配置\n+ exit 1\n",
			"bind: Address already in use 0.0.0.0:6379",
		},
		"中文原因": {"节点运维脚本失败 检查端口\n端口 6379 已被占用\n已退出 1", "端口 6379 已被占用"},
		"Python 堆栈取最后的异常": {
			"节点运维脚本失败 Traceback (most recent call last):\n  File \"<stdin>\", line 3, in <module>\nPermissionError: [Errno 13] Permission denied: '/data'",
			"PermissionError: [Errno 13] Permission denied: '/data'",
		},
		"终端颜色去掉":  {"节点运维脚本失败 start\n\x1b[31mERROR: disk is full\x1b[0m\r\n", "ERROR: disk is full"},
		"没有像原因的行": {"节点运维脚本失败 第一步\n第二步\n----\nexit 3", "第二步"},
		"只有收尾行":   {"节点运维脚本失败 exit 3", ""},
		"空":       {"  \n", ""},
	} {
		if got := execution.FailureReason(tc.message); got != tc.want {
			t.Errorf("%s：得到 %q，应为 %q", name, got, tc.want)
		}
	}
	long := execution.FailureReason("error: " + strings.Repeat("长", 400))
	if n := utf8.RuneCountInString(long); n != 161 || !strings.HasSuffix(long, "…") {
		t.Errorf("过长的原因没有截断：%d 字", n)
	}
}
