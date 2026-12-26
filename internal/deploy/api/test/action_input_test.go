package api_test

import (
	"encoding/json"
	"testing"
)

// Route both action endpoints through their real request decoders. The
// execution ID deliberately does not exist. A scope error must be caught
// before the request can fall through to a whole-run operation.
func TestStackActionInputScope(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	f.docs["stack"] = []byte(`{"id":"stack","appId":"` + apiApp + `","templateId":"tpl","executionRunId":"missing"}`)
	for _, path := range []string{"deploy/stacks/stack/actions/", "executions/missing/actions/"} {
		for _, tc := range []struct{ action, raw, field string }{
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
	for _, tc := range []struct{ action, body string }{
		{"resume", `{"targetId":"one"}`},
		{"resume", `{"stepId":null}`},
		{"retry", `{"confirmEnvironment":"a","confirmEnvironment":"b"}`},
	} {
		invokeAPI(t, mux, "POST", "deploy/stacks/stack/actions/"+tc.action, tc.body, 422)
	}
	if len(f.events) != 0 || f.sends.Load() != 0 || f.reserveCount != 0 {
		t.Fatal("invalid scope had side effects")
	}
}
