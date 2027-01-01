package api_test

import (
	"encoding/json"
	"hiops/internal/execution"
	"testing"
)

// 无效的步骤或目标不能被当成针对整个执行的操作。
func TestStackActionInputScope(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	f.seedRun(execution.Run{ID: "run", Status: execution.StatusFailed})
	f.seedStack("stack", "run")
	for _, path := range []string{"deploy/stacks/stack/actions/", "executions/run/actions/"} {
		for _, tc := range []struct{ action, raw, field string }{
			{"cancel", `{"confirmEnvironment":"生产"}`, "confirmEnvironment"},
			{"reconcile", `{"confirmEnvironment":"生产"}`, "confirmEnvironment"},
			{"confirm-succeeded", `{"confirmEnvironment":"生产"}`, "confirmEnvironment"},
			{"abandon", `{"confirmEnvironment":"生产"}`, "confirmEnvironment"},
			{"retry", `{"confirmEnvironment":"a","confirmEnvironment":"b"}`, "confirmEnvironment"},
			{"retry", `{"stepId":null}`, "stepId"},
			{"retry", `{"stepId":""}`, "stepId"},
			{"retry", `{"stepId":" "}`, "stepId"},
			{"retry", `{"stepId":"one","stepId":""}`, "stepId"},
			{"retry", `{"stepId":"one","StepId":"other"}`, "StepId"},
			{"retry", `{"targetId":"one"}`, "targetId"},
			{"cancel", `{"targetId":"one"}`, "targetId"},
			{"cancel", `{"stepId":"one"}`, "stepId"},
			{"confirm-succeeded", `{"targetId":null}`, "targetId"},
			{"abandon", `{"targetId":"one","targetId":"two"}`, "targetId"},
			{"abandon", `{"targetId":false}`, "targetId"},
			{"reconcile", `{"targetID":"wrong-key"}`, "targetID"},
			{"reconcile", `{"stepId":"one","targetId":""}`, "targetId"},
			{"reconcile", `null`, "body"},
		} {
			t.Run(path+tc.action+"/"+tc.field, func(t *testing.T) {
				data := invokeAPI(t, mux, "POST", path+tc.action, tc.raw, 422)
				var response struct {
					Error struct {
						Details struct{ Fields []struct{ Field string } }
					}
				}
				if err := json.Unmarshal(data, &response); err != nil || len(response.Error.Details.Fields) == 0 || response.Error.Details.Fields[0].Field != tc.field {
					t.Fatalf("missing field %s error=%v", tc.field, err)
				}
			})
		}
	}
	invokeAPI(t, mux, "POST", "deploy/stacks/stack/actions/resume", `{}`, 400)
	if f.count(`SELECT count(*) FROM exec_runs WHERE status='failed'`) != 1 || f.sends.Load() != 0 || f.reserved() != 0 {
		t.Fatal("invalid scope had side effects")
	}
}

func (f *apiFixture) seedStack(id, run string) {
	f.t.Helper()
	f.exec(`UPDATE exec_runs SET source_ref='tpl',inputs_json=`+stackInput+` WHERE id=$1`, run)
	f.exec(`INSERT INTO deploy_stacks(environment_id,id,name,template_id,template_version,template_revision,execution_run_id,created_by,created_at) VALUES('lab',$1,'stack','tpl','one','revision',$2,$3,now())`, id, run, apiActor)
}
