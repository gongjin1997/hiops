package api_test

import (
	"bytes"
	"encoding/json"
	"testing"

	api "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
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

func TestStackActionAuditAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	db := h.EnvDB()
	var tpl api.TemplateRecord
	h.API("POST", base+"/templates", api.DeployTemplateCreateRequest{Name: "audit", Steps: []api.TemplateStep{{Key: "start", Name: "start", Type: "startStep", Policy: execution.StepPolicy{StartAfterSeconds: 600}}}}, 201, &tpl)
	var st api.StackRecord
	h.API("POST", base+"/stacks", apiMap{"templateId": tpl.ID}, 202, &st)
	if st.ID == "" || st.ExecutionRunID == "" || st.Status != execution.StatusRunning {
		t.Fatalf("admission status=%s", st.Status)
	}
	writeFixture(t, h.DB, `CREATE FUNCTION skip_stack_audit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.action IN ('deploy.stack.cancel','deploy.stack.retry') THEN RETURN NULL; END IF; RETURN NEW; END $$`)
	for _, action := range []string{"cancel", "retry"} {
		path := base + "/stacks/" + st.ID + "/actions/" + action
		writeFixture(t, h.DB, `CREATE TRIGGER omit_stack BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION skip_stack_audit()`)
		before := deploymentState(t, db)
		resp := h.DoRaw("POST", path, apiMap{}, nil)
		resp.Body.Close()
		if after := deploymentState(t, db); resp.StatusCode != 409 || after != before {
			t.Fatalf("%s HTTP %d before=%s after=%s", action, resp.StatusCode, before, after)
		}
		writeFixture(t, h.DB, `DROP TRIGGER omit_stack ON audit_env_events`)
		var updated api.StackRecord
		h.API("POST", path, apiMap{}, 200, &updated)
		want := execution.StatusCancelled
		if action == "retry" {
			want = execution.StatusRunning
		}
		if updated.Status != want || updated.ExecutionRunID != st.ExecutionRunID {
			t.Fatalf("%s after recovery status=%s", action, updated.Status)
		}
		var count int
		if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events d
   JOIN audit_env_events e ON e.environment_id=d.environment_id AND e.actor_id=d.actor_id AND e.resource_id=d.detail->>'executionRunId'
   WHERE d.environment_id=$1 AND d.action=$2 AND d.resource_id=$3 AND d.resource_type='deploy'
    AND e.action=$4 AND e.resource_id=$5 AND e.resource_type='execution'`, h.EnvID, "deploy.stack."+action, st.ID, "execution."+action, st.ExecutionRunID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("linked %s audits=%d err=%v", action, count, err)
		}
	}
}
