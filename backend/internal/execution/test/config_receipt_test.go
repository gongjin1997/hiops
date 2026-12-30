package execution_test

import (
	"encoding/json"
	"slices"
	"testing"

	"hiops/internal/execution"
)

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
