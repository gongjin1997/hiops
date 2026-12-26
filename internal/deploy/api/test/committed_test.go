package api_test

import (
	"bytes"
	"encoding/json"
	"testing"

	api "hiops/internal/deploy/api"
	"hiops/internal/execution"
)

// Inject a failure on the final post-commit read only. An already admitted
// action still has a useful acknowledgement and must never be resent.
func TestStackCommittedResponse(t *testing.T) {
	for _, action := range []string{"create", "retry", "resume"} {
		t.Run(action, func(t *testing.T) {
			f := newAPIFixture(t)
			mux, _ := f.routes()
			id := saveAPI(t, mux, apiTemplate(apiInput()))
			f.failCompletedRead = true
			path := "deploy/stacks"
			body := apiMap{"templateId": id}
			code := 202
			want := execution.StatusPending
			if action != "create" {
				d := preparedCall(t, f, apiInput(), "")
				f.run = execution.Run{ID: d.RunID, EnvID: apiEnv, Kind: execution.KindTemplate, Actor: apiActor, ActorType: "user", Status: execution.StatusFailed, SourceRef: id, Steps: []execution.Step{{
					ID: d.StepID, StepKey: d.StepKey, ExecutorType: "sendAPI", Input: d.StepInput, Policy: execution.StepPolicy{TimeoutSeconds: 20}, Status: execution.StatusFailed, Targets: []execution.Target{{
						ID: d.TargetID, TargetKind: "external", TargetKey: "platform", Status: execution.StatusFailed, AttemptCount: 1, Receipt: json.RawMessage(`{"state":"not_sent"}`),
					}},
				}}}
				f.docs["stack"], _ = json.Marshal(apiMap{"id": "stack", "appId": apiApp, "templateId": id, "executionRunId": d.RunID})
				path += "/stack/actions/" + action
				body = apiMap{"stepId": d.StepKey}
				code = 200
				want = execution.StatusRunning
			}
			raw := invokeAPI(t, mux, "POST", path, body, code)
			var ack api.StackRecord
			if json.Unmarshal(raw, &ack) != nil || ack.ID == "" || ack.ExecutionRunID == "" || ack.ExecutionRunID != f.run.ID || ack.Run == nil || ack.Run.ID != ack.ExecutionRunID || ack.Run.Status != want || ack.Status != want || len(ack.Run.Steps) != 1 || bytes.Contains(raw, []byte(testMarker)) {
				t.Fatalf("missing committed %s snapshot status=%s persisted=%s", action, ack.Status, f.run.Status)
			}
			if f.run.Status != execution.StatusSucceeded || f.sends.Load() != 1 || f.reserveCount != 1 {
				t.Fatalf("status=%s sends=%d", f.run.Status, f.sends.Load())
			}
		})
	}
}
