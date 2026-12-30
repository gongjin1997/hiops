package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

type apiMap = map[string]any

func invokeAPI(t *testing.T, mux http.Handler, method, path string, input any, status int) []byte {
	t.Helper()
	data, _ := json.Marshal(input)
	if s, ok := input.(string); ok {
		data = []byte(s)
	}
	req := httptest.NewRequest(method, "/api/v1/environments/"+apiEnv+"/"+path, bytes.NewReader(data))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != status {
		var err struct {
			Error struct {
				Code    string
				Details struct{ Fields []httpx.FieldError }
			}
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &err)
		key := ""
		if len(err.Error.Details.Fields) > 0 {
			key = err.Error.Details.Fields[0].Field
		}
		t.Fatalf("HTTP %d want %d code=%s field=%s", rec.Code, status, err.Error.Code, key)
	}
	return rec.Body.Bytes()
}

func apiInput() apiMap {
	return apiMap{"apiUrl": apiBase + "/submit", "apiType": "POST", "bodyFormat": "json", "bodyFields": []any{
		apiMap{"key": "active", "type": "boolean", "value": false}, apiMap{"key": "serial", "type": "number", "value": 5},
		apiMap{"key": "text", "type": "string", "value": testMarker},
	}}
}

func apiTemplate(input apiMap) apiMap {
	return apiMap{"name": "ordinary", "steps": []any{apiMap{"key": "invoke", "type": "sendAPI", "name": "call", "config": input}}}
}

func saveAPI(t *testing.T, mux http.Handler, input apiMap) string {
	t.Helper()
	raw := invokeAPI(t, mux, "POST", "deploy/templates", input, 201)
	var view api.TemplateRecord
	if json.Unmarshal(raw, &view) != nil || view.ID == "" {
		t.Fatal("no template id")
	}
	return view.ID
}

func TestPlatformAPIAdmissionAndExecution(t *testing.T) {
	for _, mode := range []string{"template", "group"} {
		t.Run(mode, func(t *testing.T) {
			f := newAPIFixture(t)
			mux, engine := f.routes()
			meta := invokeAPI(t, mux, "GET", "deploy/step-types", nil, 200)
			if !bytes.Contains(meta, []byte("sendAPI")) || !bytes.Contains(meta, []byte("bodyFields")) {
				t.Fatal("step library regression")
			}
			f.platform.Send = func(req *http.Request, timeout time.Duration) (*http.Response, error) {
				f.sends.Add(1)
				data, err := io.ReadAll(req.Body)
				if err != nil || req.Method != "POST" || req.URL.String() != apiBase+"/submit" || req.Header.Get("Idempotency-Key") == "" || timeout != 30*time.Second ||
					!bytes.Contains(data, []byte(`"active":false`)) || !bytes.Contains(data, []byte(`"serial":5`)) || !bytes.Contains(data, []byte(testMarker)) {
					t.Error("outbound request projection")
				}
				return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(testMarker))}, nil
			}
			id := saveAPI(t, mux, apiTemplate(apiInput()))
			raw := invokeAPI(t, mux, "GET", "deploy/templates/"+id, nil, 200)
			if !bytes.Contains(raw, []byte("apiUrl")) {
				t.Fatal("template projection")
			}
			path := "deploy/stacks"
			request := apiMap{"templateId": id}
			wantStep := "invoke"
			if mode == "group" {
				f.exec(`UPDATE env_environments SET environment_class='production'`)
				invalid := apiMap{"name": "bad", "members": []any{apiMap{"templateId": id, "dependsOn": []string{"missing"}}}}
				invokeAPI(t, mux, "POST", "deploy/run-groups", invalid, 422)
				var group api.RunGroupRecord
				g := invokeAPI(t, mux, "POST", "deploy/run-groups", apiMap{"name": "collection", "members": []any{apiMap{"templateId": id}}}, 201)
				if json.Unmarshal(g, &group) != nil || group.ID == "" {
					t.Fatal("group creation failed")
				}
				invokeAPI(t, mux, "POST", path, apiMap{"templateKind": "group", "templateId": group.ID, "confirmEnvironment": "wrong"}, 422)
				if f.sends.Load() != 0 || f.runs() != 0 {
					t.Fatal("group bypassed environment confirmation")
				}
				request = apiMap{"templateKind": "group", "templateId": group.ID, "confirmEnvironment": apiEnv}
				wantStep = "m1:invoke"
			}
			raw = invokeAPI(t, mux, "POST", path, request, 202)
			var st api.StackRecord
			if json.Unmarshal(raw, &st) != nil || st.Run == nil || st.Run.Status != execution.StatusSucceeded || len(st.Run.Steps) != 1 || st.Run.Steps[0].StepKey != wantStep || len(st.Run.Steps[0].Targets) != 1 || f.sends.Load() != 1 || f.reserved() != 1 {
				t.Fatalf("terminal projection: sends=%d reservations=%d %s", f.sends.Load(), f.reserved(), raw)
			}
			if bytes.Contains(raw, []byte(testMarker)) || bytes.Contains(raw, []byte("sealed")) || bytes.Contains(raw, []byte(apiBase)) || !bytes.Contains(raw, []byte(`"httpStatus":201`)) {
				t.Fatal("receipt leaked data or missing HTTP status")
			}
			events, err := engine.ListEventsAfter(t.Context(), apiEnv, st.ExecutionRunID, 0, 200)
			if data, _ := json.Marshal(events); err != nil || len(events) == 0 || bytes.Contains(data, []byte(testMarker)) {
				t.Fatal("events missing or leaked data")
			}
		})
	}
}

// preparedCall seals a call and starts the only target of a running run.
func preparedCall(t *testing.T, f *apiFixture, raw apiMap, token string) execution.DispatchRequest {
	t.Helper()
	input, _ := json.Marshal(raw)
	var fe httpx.FieldErrors
	scope := apicall.Scope{Env: apiEnv, Actor: apiActor, Step: "m1:invoke"}
	plan, _ := f.platform.Prepare(t.Context(), scope, input, "config", token, apiEnv, 20, nil, &fe)
	if fe.Any() || len(plan) == 0 || bytes.Contains(plan, []byte(testMarker)) {
		t.Fatal("unexpected admission failure or clear input")
	}
	d := execution.DispatchRequest{EnvID: apiEnv, RunID: "run", StepID: "step", StepKey: scope.Step, TargetID: "target", TargetKind: execution.TargetExternal, TargetKey: "platform", Actor: apiActor, StepInput: plan}
	f.seedRun(execution.Run{ID: d.RunID, Status: "running", Steps: []execution.Step{{
		ID: d.StepID, StepKey: d.StepKey, ExecutorType: execution.APICallType, Status: "running", Input: d.StepInput,
		Targets: []execution.Target{{ID: d.TargetID, TargetKey: d.TargetKey, Status: "running"}},
	}}})
	f.nextAttempt(&d)
	return d
}

// nextAttempt opens another attempt on the target, as the engine does.
func (f *apiFixture) nextAttempt(d *execution.DispatchRequest) {
	d.AttemptNo++
	d.IdempotencyKey = f.platform.IdempotencyKey(*d)
	f.exec(`UPDATE exec_targets SET status='running',attempt_count=$1,external_ref='',deadline=now()+interval '1 minute'`, d.AttemptNo)
	f.exec(`INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,idempotency_key) VALUES($1,$2,$3,$4,$5,$6)`,
		store.UID(), d.RunID, d.StepID, d.TargetID, d.AttemptNo, d.IdempotencyKey)
}

func TestPlatformAPIRuleIdentityAndCapability(t *testing.T) {
	const token = "sample-token"
	for _, tc := range []struct {
		name   string
		change func(*apiFixture, *execution.DispatchRequest)
	}{
		{"member-revoked", func(f *apiFixture, _ *execution.DispatchRequest) { f.setLevel(perm.LevelRead) }},
		{"user-disabled", func(f *apiFixture, _ *execution.DispatchRequest) {
			f.exec(`UPDATE iam_users SET account_status='disabled'`)
		}},
		{"token-revoked", func(f *apiFixture, _ *execution.DispatchRequest) { f.exec(`UPDATE iam_tokens SET revoked_at=now()`) }},
		{"wrong-namespace", func(f *apiFixture, _ *execution.DispatchRequest) {
			f.exec(`UPDATE env_storages SET namespace=namespace||'x'`)
			f.t.Cleanup(func() { f.exec(`UPDATE env_storages SET namespace=rtrim(namespace,'x')`) })
		}},
		{"new-production-name", func(f *apiFixture, _ *execution.DispatchRequest) {
			f.exec(`UPDATE env_environments SET environment_class='production',name='changed'`)
		}},
		{"missing-rule", func(f *apiFixture, _ *execution.DispatchRequest) { f.exec(`DELETE FROM env_api_call_rules`) }},
		{"different-longest-rule", func(f *apiFixture, _ *execution.DispatchRequest) {
			f.exec(`INSERT INTO env_api_call_rules(id,name,https_prefix,auth_type) VALUES('replacement','longer',$1,'none')`, apiBase+"/submit")
		}},
		{"same-id-rotated", func(f *apiFixture, _ *execution.DispatchRequest) { f.changeRule() }},
		{"stored-credentials-damaged", func(f *apiFixture, _ *execution.DispatchRequest) {
			f.exec(`UPDATE env_api_call_rules SET credentials_encrypted='broken'`)
		}},
		{"policy-read-failed", func(f *apiFixture, _ *execution.DispatchRequest) {
			f.exec(`ALTER TABLE system_settings RENAME TO unreadable`)
		}},
		{"capability-off", func(f *apiFixture, _ *execution.DispatchRequest) { f.platform.Send = nil }},
		{"key-unavailable", func(f *apiFixture, _ *execution.DispatchRequest) { f.platform.Key = "" }},
		{"actor-swap", func(_ *apiFixture, r *execution.DispatchRequest) { r.Actor = "other" }},
		{"member-swap", func(f *apiFixture, r *execution.DispatchRequest) {
			r.StepKey = "m2:invoke"
			r.IdempotencyKey = f.platform.IdempotencyKey(*r)
		}},
		{"environment-swap", func(f *apiFixture, r *execution.DispatchRequest) {
			r.EnvID = "other"
			r.IdempotencyKey = f.platform.IdempotencyKey(*r)
		}},
		{"host", func(_ *apiFixture, r *execution.DispatchRequest) { r.TargetKind = "host" }},
		{"corrupt", func(_ *apiFixture, r *execution.DispatchRequest) { r.StepInput = []byte(`{"sealed":"invalid"}`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAPIFixture(t)
			f.useAuth(apicall.AuthTypeBearer, apicall.APICallCredentials{Token: testMarker})
			f.exec(`INSERT INTO iam_tokens(id,name,token_prefix,token_hash,owner_type,owner_id,expires_at) VALUES('token-id','token','sample',$1,'user',$2,now()+interval '1 hour')`, store.TokenDigest(token), apiActor)
			d := preparedCall(t, f, apiInput(), "token-id")
			tc.change(f, &d)
			result, err := f.platform.Dispatch(t.Context(), d)
			safe, _ := json.Marshal(result)
			if err != nil || result.Status != "failed" || !result.Done || !bytes.Contains(safe, []byte("not_sent")) || bytes.Contains(safe, []byte(testMarker)) || f.sends.Load() != 0 || f.reserved() != 0 {
				t.Fatal("unauthorized request or leaked denial")
			}
		})
	}
}

func TestPlatformAPIAuthAndBoundReceipts(t *testing.T) {
	for _, kind := range []string{"none", "basic", "bearer", "hmac_sha256"} {
		t.Run(kind, func(t *testing.T) {
			f := newAPIFixture(t)
			if kind != apicall.AuthTypeNone {
				f.useAuth(kind, apicall.APICallCredentials{Username: "sample", Password: testMarker, Token: testMarker, Secret: testMarker})
			}
			input := apiInput()
			input["bodyFormat"] = "form"
			input["successTexts"] = []string{"accepted", "sample"}
			d := preparedCall(t, f, input, "")
			f.platform.Send = func(r *http.Request, timeout time.Duration) (*http.Response, error) {
				f.sends.Add(1)
				if f.reserved() != 1 || timeout != 20*time.Second || r.Header.Get("Idempotency-Key") != d.IdempotencyKey {
					t.Error("send before reservation or incorrect timeout")
				}
				data, err := io.ReadAll(r.Body)
				if err != nil || !strings.Contains(string(data), "active=false") || !strings.Contains(string(data), "serial=5") {
					t.Error("form encoding mismatch")
				}
				h := r.Header.Get("Authorization")
				if kind == "none" && h != "" || kind == "basic" && !strings.HasPrefix(h, "Basic ") || kind == "bearer" && h != "Bearer "+testMarker || kind == "hmac_sha256" && (r.Header.Get(httpx.HiopsSignatureHeader) == "" || r.Header.Get(httpx.HiopsDateHeader) == "") {
					t.Error("rule auth not applied")
				}
				return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader("accepted sample " + testMarker))}, nil
			}
			outcome, err := f.platform.Dispatch(t.Context(), d)
			data, _ := json.Marshal(outcome)
			if err != nil || outcome.Status != "succeeded" || strings.Contains(string(data), testMarker) || !bytes.Contains(data, []byte(`"httpStatus":201`)) {
				t.Fatal("unexpected receipt")
			}
			identity := d.IdempotencyKey
			f.exec(`UPDATE exec_attempts SET external_ref=$1`, outcome.ExternalRef)
			f.nextAttempt(&d)
			if d.IdempotencyKey != identity {
				t.Fatal("attempt changed identity")
			}
			again, _ := f.platform.Dispatch(t.Context(), d)
			if again.Status != "unconfirmed" || f.sends.Load() != 1 {
				t.Fatal("previously reserved target replayed")
			}
		})
	}
}

func TestPlatformAPINoReplayOnUncertainOutcome(t *testing.T) {
	for _, scenario := range []string{"timeout", "redirect", "oversize", "mismatch", "lost-commit", "error-body"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAPIFixture(t)
			d := preparedCall(t, f, apiInput(), "")
			if scenario == "lost-commit" {
				f.exec(`CREATE FUNCTION refuse_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'lost'; END $$`)
				f.exec(`CREATE CONSTRAINT TRIGGER refuse AFTER UPDATE ON exec_targets DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse_commit()`)
			}
			f.platform.Send = func(_ *http.Request, _ time.Duration) (*http.Response, error) {
				f.sends.Add(1)
				status := 200
				payload := testMarker
				switch scenario {
				case "timeout":
					return nil, errors.New(testMarker)
				case "redirect":
					status = 307
				case "oversize":
					payload = strings.Repeat("x", apicall.MaxStepResponseBytes+1)
				case "mismatch":
					status = 503
				case "error-body":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(apiErrorReader{})}, nil
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(payload))}, nil
			}
			result, err := f.platform.Dispatch(t.Context(), d)
			want := "unconfirmed"
			if scenario == "mismatch" {
				want = "failed"
			}
			raw, _ := json.Marshal(result)
			if err != nil || result.Status != want || result.ExternalRef == "" || bytes.Contains(raw, []byte(testMarker)) {
				t.Fatal("unsafe send outcome")
			}
			if q, _ := f.platform.Query(t.Context(), execution.QueryRequest{ExternalRef: result.ExternalRef}); q.Done || q.Status != "unconfirmed" {
				t.Fatal("unsafe probe")
			}
			if scenario == "lost-commit" {
				if f.sends.Load() != 0 {
					t.Fatal("sent without a record")
				}
				return
			}
			f.nextAttempt(&d)
			again, _ := f.platform.Dispatch(t.Context(), d)
			if again.Status != "unconfirmed" || f.sends.Load() != 1 {
				t.Fatal("request replayed")
			}
		})
	}
}

type apiErrorReader struct{}

func (apiErrorReader) Read([]byte) (int, error) { return 0, errors.New(testMarker) }

func TestPlatformAPIDispatchRace(t *testing.T) {
	f := newAPIFixture(t)
	d := preparedCall(t, f, apiInput(), "")
	done := make(chan string, 8)
	for range 8 {
		go func() { res, _ := f.platform.Dispatch(t.Context(), d); done <- res.Status }()
	}
	success := 0
	for range 8 {
		if <-done == "succeeded" {
			success++
		}
	}
	if success != 1 || f.sends.Load() != 1 || f.reserved() != 1 {
		t.Fatal("concurrent duplicate send")
	}
}

func TestPlatformAPIOutboundRecheck(t *testing.T) {
	for _, mode := range []string{"mixed-addresses", "unresolved", "revoke-after-lookup", "rule-change-after-lookup", "revoked-before-lookup", "capability-lost"} {
		t.Run(mode, func(t *testing.T) {
			f := newAPIFixture(t)
			f.exec(`UPDATE env_api_call_rules SET https_prefix='https://example.invalid/allowed'`)
			in := apiInput()
			in["apiUrl"] = "https://example.invalid/allowed/submit"
			d := preparedCall(t, f, in, "")
			if mode == "revoked-before-lookup" {
				f.exec(`UPDATE iam_users SET account_status='disabled'`)
			}
			lookups := 0
			outbound.SetOutboundLookupHostForTest(func(_ context.Context, name string) ([]net.IP, error) {
				lookups++
				if name != "example.invalid" {
					t.Error("invalid test host")
				}
				ips := []net.IP{net.ParseIP("192.0.2.34")}
				switch mode {
				case "mixed-addresses":
					ips = append(ips, net.ParseIP("127.0.0.1"))
				case "unresolved":
					return nil, errors.New(testMarker)
				case "revoke-after-lookup":
					f.setLevel(perm.LevelRead)
				case "rule-change-after-lookup":
					f.changeRule()
				case "capability-lost":
					f.platform.Send = nil
				}
				return ips, nil
			})
			defer outbound.SetOutboundLookupHostForTest(nil)
			result, err := f.platform.Dispatch(t.Context(), d)
			if err != nil || result.Status != "failed" || f.sends.Load() != 0 || f.reserved() != 0 || (lookups == 0) != (mode == "revoked-before-lookup") {
				t.Fatal("live outbound or authorization gate failed")
			}
		})
	}
}

func TestPlatformAPICanonicalRoutesRejectUnsafeInput(t *testing.T) {
	f := newAPIFixture(t)
	mux, eng := f.routes()
	for _, tc := range []struct {
		field string
		value any
	}{
		{"execMachine", "remote"}, {"apiUrl", "http://192.0.2.19/allowed"}, {"apiUrl", "https://127.0.0.1/allowed"}, {"apiUrl", apiBase + "/../other"},
		{"apiUrl", apiBase + "/submit?password=" + testMarker}, {"ruleId", "foreign"}, {"authType", "bearer"}, {"timeoutSeconds", 301}, {"timeoutSeconds", "12"},
		{"header", []any{apiMap{"key": "Idempotency-Key", "value": testMarker}}}, {"header", []any{apiMap{"key": "Authorization", "value": testMarker}}},
		{"outParam", "rawResult"}, {"body", `{"x":1,"x":2}`}, {"body", `{"n":[{"x":1,"\u0078":2}]}`}, {"body", `{"plain":"${input}","password":"` + testMarker + `"}`},
		{"body", `{"${key}":"literal"}`}, {"body", "password=" + testMarker}, {testMarker, testMarker},
	} {
		input := apiInput()
		if tc.field == "body" {
			delete(input, "bodyFields")
			if strings.HasPrefix(tc.value.(string), "password=") {
				input["bodyFormat"] = "form"
			}
		}
		input[tc.field] = tc.value
		data := invokeAPI(t, mux, "POST", "deploy/templates", apiTemplate(input), 422)
		if !bytes.Contains(data, []byte("steps[0].config")) || bytes.Contains(data, []byte(testMarker)) {
			t.Fatal("invalid rejection path or input echoed")
		}
	}
	raw := `{"name":"demo","steps":[{"type":"sendAPI","config":{"apiType":"GET","apiType":"POST","apiUrl":"` + apiBase + `"}}]}`
	invokeAPI(t, mux, "POST", "deploy/templates", raw, 422)
	for _, policy := range []apiMap{{"retryCount": 1}, {"onFailure": "continue"}, {"failureTolerancePercent": 100}} {
		tpl := apiTemplate(apiInput())
		tpl["steps"].([]any)[0].(apiMap)["policy"] = policy
		invokeAPI(t, mux, "POST", "deploy/templates", tpl, 422)
	}
	if f.count(`SELECT count(*) FROM deploy_templates`) != 0 || f.runs() != 0 || f.sends.Load() != 0 {
		t.Fatal("rejection persisted")
	}
	var direct execution.CreateRunRequest
	json.Unmarshal([]byte(`{"kind":"template","sourceRef":"template-id","actor":"sample-operator","envId":"lab","steps":[{"executorType":"sendAPI","stepKey":"invoke","preparedAPI":true,"input":{"sealed":"QUJD"},"policy":{"timeoutSeconds":5}}]}`), &direct)
	base := execution.NewRegistry()
	execution.RegisterBuiltins(base, execution.TemplateStepAdapter{Dispatch: func(context.Context, string, execution.DispatchRequest) (execution.DispatchResult, error) {
		return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
	}})
	unavailable, _ := base.Get("sendAPI")
	if unavailable.Validate(t.Context(), json.RawMessage("{}")) == nil {
		t.Fatal("generic adapter enabled API step")
	}
	if _, err := eng.CreateRun(t.Context(), direct); err == nil || f.runs() != 0 {
		t.Fatal("generic caller admitted")
	}
	f.exec(`UPDATE env_api_call_rules SET deleted_at=now()`)
	if bytes.Contains(invokeAPI(t, mux, "GET", "deploy/step-types", nil, 200), []byte("sendAPI")) {
		t.Fatal("missing rules exposed capability")
	}
	f.exec(`UPDATE env_api_call_rules SET deleted_at=NULL`)
	f.platform.Send = nil
	if bytes.Contains(invokeAPI(t, mux, "GET", "deploy/step-types", nil, 200), []byte("sendAPI")) {
		t.Fatal("missing adapter exposed capability")
	}
	ctx := store.WithSubjectType(t.Context(), store.SubjectTypePersonalToken)
	req := httptest.NewRequestWithContext(ctx, "POST", "/", nil)
	if _, err := apicall.TokenID(req, f.db, apiActor, ""); err == nil {
		t.Fatal("token downgraded to session")
	}
}

func TestPlatformAPIStateAndManualRetry(t *testing.T) {
	for _, mode := range []string{"response-lost", "upstream-failed", "not-sent", "failed-revoked", "downstream-revoked", "downstream-sent", "downstream-changed-rule", "downstream-no-capability"} {
		t.Run(mode, func(t *testing.T) {
			f := newAPIFixture(t)
			mux, engine := f.routes()
			if mode == "response-lost" || mode == "upstream-failed" {
				f.platform.Send = func(*http.Request, time.Duration) (*http.Response, error) {
					f.sends.Add(1)
					if mode == "response-lost" {
						return nil, errors.New(testMarker)
					}
					return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(testMarker))}, nil
				}
				id := saveAPI(t, mux, apiTemplate(apiInput()))
				raw := invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": id}, 202)
				want := execution.StatusFailed
				if mode == "response-lost" {
					want = execution.StatusUnconfirmed
				}
				run := f.run(engine)
				if run.Status != want || run.Steps[0].Targets[0].ExternalRef == "" || bytes.Contains(raw, []byte(testMarker)) {
					t.Fatal("failed or uncertain response projected incorrectly")
				}
				if _, err := engine.RetryRun(t.Context(), apiEnv, run.ID, execution.ResolutionInput{ActorID: apiActor}); err == nil {
					t.Fatal("manual replay accepted")
				}
				if _, err := engine.AdvanceRun(t.Context(), run.ID); err != nil || f.sends.Load() != 1 {
					t.Fatal("poll repeated request")
				}
				return
			}
			d := preparedCall(t, f, apiInput(), "")
			f.exec(`DELETE FROM exec_attempts`)
			f.exec(`UPDATE exec_runs SET status='failed'`)
			f.exec(`UPDATE exec_steps SET status='failed'`)
			f.exec(`UPDATE exec_targets SET status='failed',receipt_json='{"state":"not_sent"}'`)
			selected := d.StepKey
			if strings.HasPrefix(mode, "downstream") {
				selected = "parent"
				f.exec(`UPDATE exec_steps SET status='cancelled',position=1,depends_on='["parent"]'`)
				f.exec(`UPDATE exec_targets SET status='cancelled',attempt_count=0,receipt_json='{}'`)
				if mode == "downstream-sent" {
					f.exec(`UPDATE exec_targets SET attempt_count=1,receipt_json='{"state":"sending"}'`)
				}
				f.exec(`INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES('parent',$1,'parent','startStep','failed')`, d.RunID)
				f.exec(`INSERT INTO exec_targets(id,run_id,step_id,target_key,status) VALUES('parent-target',$1,'parent','control','failed')`, d.RunID)
			}
			if strings.HasSuffix(mode, "revoked") {
				f.setLevel(perm.LevelRead)
			}
			if mode == "downstream-changed-rule" {
				f.changeRule()
			}
			if mode == "downstream-no-capability" {
				f.platform.Send = nil
			}
			_, err := engine.RetryRun(t.Context(), apiEnv, d.RunID, execution.ResolutionInput{StepID: selected, ActorID: apiActor})
			if mode == "not-sent" {
				if err != nil || f.run(engine).Status != "running" {
					t.Fatal("verified unsent retry refused")
				}
				if _, err = engine.AdvanceRun(t.Context(), d.RunID); err != nil || f.sends.Load() != 1 || f.run(engine).Status != "succeeded" {
					t.Fatal("verified unsent retry failed")
				}
			} else if err == nil || f.run(engine).Status != "failed" || f.sends.Load() != 0 || f.reserved() != 0 {
				t.Fatal("retry reset a blocked member")
			}
		})
	}
}

func TestPlatformAPIParameterReferences(t *testing.T) {
	f := newAPIFixture(t)
	mux, engine := f.routes()
	input := apiInput()
	input["apiUrl"] = apiBase + "/${label}"
	input["receiveParams"] = []any{apiMap{"key": "label", "value": "${path}"}}
	input["header"] = []any{apiMap{"key": "X-Sample-Label", "value": "${label}"}}
	input["bodyFields"] = []any{apiMap{"key": "active", "type": "ref", "value": "${flag}"}}
	params := []any{apiMap{"key": "path", "type": "string", "label": "label"}, apiMap{"key": "flag", "type": "bool", "label": "flag"}}
	tpl := apiTemplate(input)
	tpl["parameters"] = params
	id := saveAPI(t, mux, tpl)
	for _, v := range []string{"", "../outside", "a/b", "a?other=1", "a\r\nb", "${nested}"} {
		invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": id, "parameters": apiMap{"path": v, "flag": false}}, 422)
	}
	if f.sends.Load() != 0 || f.runs() != 0 {
		t.Fatal("invalid expansion created run")
	}
	f.platform.Send = func(r *http.Request, _ time.Duration) (*http.Response, error) {
		f.sends.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"active":false}` || r.Header.Get("X-Sample-Label") != "ready" || r.URL.String() != apiBase+"/ready" {
			t.Error("parameter encoding mismatch")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(testMarker))}, nil
	}
	stackData := invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": id, "parameters": apiMap{"path": "ready", "flag": false}}, 202)
	if bytes.Contains(stackData, []byte("ready")) || bytes.Contains(stackData, []byte(`"flag"`)) {
		t.Fatal("materialized input leaked in stack")
	}
	if f.sends.Load() != 1 || f.run(engine).Status != "succeeded" {
		t.Fatal("materialized call did not run")
	}
	params[0].(apiMap)["sensitive"] = true
	invokeAPI(t, mux, "POST", "deploy/templates", tpl, 422)
}

func TestPlatformAPIDurableAdmissionKey(t *testing.T) {
	f := newAPIFixture(t)
	mux, engine := f.routes()
	id := saveAPI(t, mux, apiTemplate(apiInput()))
	in, _ := json.Marshal(apiMap{"templateId": id})
	// Deliberately omit the HTTP response cache in this test. A previously
	// committed execution still prevents replay after a lost HTTP response.
	for _, status := range []int{202, 409} {
		req := httptest.NewRequest("POST", "/api/v1/environments/"+apiEnv+"/deploy/stacks", bytes.NewReader(in))
		req.Header.Set(httpx.IdempotencyKeyHeader, "opaque-admission-marker")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != status || bytes.Contains(rec.Body.Bytes(), []byte("opaque-admission-marker")) {
			t.Fatalf("durable admission HTTP %d", rec.Code)
		}
	}
	if f.sends.Load() != 1 || f.run(engine).IdempotencyKey != execution.DeploymentKey(apiActor, "opaque-admission-marker") {
		t.Fatal("a cache loss repeated the send")
	}
}

func TestPlatformAPIGroupPolicy(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	templateID := saveAPI(t, mux, apiTemplate(apiInput()))
	var group api.RunGroupRecord
	raw := invokeAPI(t, mux, "POST", "deploy/run-groups", apiMap{"name": "group", "members": []apiMap{{"key": "member", "templateId": templateID}}}, 201)
	if json.Unmarshal(raw, &group) != nil || group.ID == "" {
		t.Fatal("missing group")
	}
	f.setLevel(perm.LevelRead)
	body := invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateKind": "group", "templateId": group.ID}, 422)
	if !bytes.Contains(body, []byte("members[0].steps[0].config.apiUrl")) || bytes.Contains(body, []byte(testMarker)) {
		t.Fatal("group authorization field mismatch")
	}
	f.setLevel(perm.LevelOperate)
	f.exec(`UPDATE env_environments SET environment_class='production'`)
	invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": templateID}, 422)
	if f.sends.Load() != 0 || f.runs() != 0 {
		t.Fatal("denied group or stack admitted")
	}
}

func TestPlatformAPIUnconfirmedCancellation(t *testing.T) {
	f := newAPIFixture(t)
	mux, engine := f.routes()
	f.platform.Send = func(*http.Request, time.Duration) (*http.Response, error) {
		f.sends.Add(1)
		// A cancellation or timeout occurred while the response was in flight.
		for _, table := range []string{"exec_runs", "exec_steps", "exec_targets"} {
			f.exec(`UPDATE ` + table + ` SET status='unconfirmed'`)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(testMarker))}, nil
	}
	id := saveAPI(t, mux, apiTemplate(apiInput()))
	data := invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": id}, 202)
	run := f.run(engine)
	if run.Status != "unconfirmed" || run.Steps[0].Targets[0].Status != "unconfirmed" || bytes.Contains(data, []byte(testMarker)) || f.sends.Load() != 1 {
		t.Fatal("late completion overwrote cancellation")
	}
}

func TestStackStatusAndLogs(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	list := func() []api.DeploymentRecord {
		t.Helper()
		var page api.DeploymentPage
		if json.Unmarshal(invokeAPI(t, mux, "GET", "deploy/records", nil, 200), &page) != nil {
			t.Fatal("invalid list")
		}
		return page.Items
	}
	f.seedRun(execution.Run{ID: "run", Status: "running", Steps: []execution.Step{{
		ID: "step", StepKey: "step", ExecutorType: "startStep", Status: "running", Targets: []execution.Target{{ID: "target", TargetKey: "control", Status: "running"}},
	}}})
	f.seedStack("stack", "run")
	// The list and the details always show the state of the run itself.
	for _, state := range []string{"running", "succeeded", "failed"} {
		f.exec(`UPDATE exec_runs SET status=$1,started_at=now()`, state)
		f.exec(`UPDATE exec_targets SET status=$1`, state)
		if got := list(); len(got) != 1 || got[0].Status != state || got[0].StartedAt == "" {
			t.Fatalf("list %+v, want %s", got, state)
		}
		var st api.StackRecord
		if json.Unmarshal(invokeAPI(t, mux, "GET", "deploy/stacks/stack", nil, 200), &st) != nil || st.Status != state || st.Run == nil || st.Run.Steps[0].Targets[0].Status != state {
			t.Fatalf("details %+v, want %s", st, state)
		}
	}
	if raw := invokeAPI(t, mux, "GET", "deploy/stacks/stack/logs", nil, 200); !bytes.Contains(raw, []byte(`"events":[]`)) {
		t.Fatalf("events must be an empty list: %s", raw)
	}
	f.exec(`INSERT INTO exec_events(run_id,environment_id,event_type) VALUES('run',$1,'run.succeeded')`, apiEnv)
	if raw := invokeAPI(t, mux, "GET", "deploy/stacks/stack/logs", nil, 200); !bytes.Contains(raw, []byte(`"run.succeeded"`)) {
		t.Fatalf("missing event: %s", raw)
	}
	// Events belong to the verified execution, even if the stack draft cannot be decoded.
	f.exec(`UPDATE deploy_stacks SET parameters='{"unrelated":{}}' WHERE id='stack'`)
	invokeAPI(t, mux, "GET", "deploy/stacks/stack", nil, 500)
	if raw := invokeAPI(t, mux, "GET", "deploy/stacks/stack/logs", nil, 200); !bytes.Contains(raw, []byte(`"run.succeeded"`)) || bytes.Contains(raw, []byte("unrelated")) {
		t.Fatalf("logs depended on a stack document: %s", raw)
	}
	f.exec(`UPDATE deploy_stacks SET parameters='{}' WHERE id='stack'`)
	invokeAPI(t, mux, "GET", "deploy/stacks/absent", nil, 404)
	invokeAPI(t, mux, "GET", "deploy/stacks/absent/logs", nil, 404)
	f.exec(`ALTER TABLE exec_events RENAME TO unreadable`)
	if raw := invokeAPI(t, mux, "GET", "deploy/stacks/stack/logs", nil, 500); bytes.Contains(raw, []byte("exec_events")) {
		t.Fatal("events query failure leaked internal detail")
	}
	f.exec(`ALTER TABLE deploy_stacks RENAME TO deploy_stacks_unreadable`)
	if raw := invokeAPI(t, mux, "GET", "deploy/stacks/stack", nil, 500); bytes.Contains(raw, []byte("deploy_stacks")) {
		t.Fatal("stack query failure leaked internal detail")
	}
	if f.sends.Load() != 0 {
		t.Fatal("unexpected dispatch")
	}
}

func TestStackAndRunGroupNeverPersistSensitiveParameters(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	const secretVal = "TOP_SECRET_STACK_PARAM_9182"

	// 1. Single-template stack must never store or return sensitive parameter values in stack.parameters.
	tplID := saveAPI(t, mux, apiMap{
		"name": "sensitive-param-tpl",
		"parameters": []any{
			apiMap{"key": "envTag", "type": "string", "defaultValue": "staging-x"},
			apiMap{"key": "deploySecret", "type": "string", "sensitive": true},
		},
		"steps": []any{apiMap{"key": "begin", "type": "startStep", "name": "开始"}},
	})
	rawCreate := invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{
		"templateId": tplID,
		"parameters": apiMap{"envTag": "staging-x", "deploySecret": secretVal},
	}, 202)
	var st api.StackRecord
	if json.Unmarshal(rawCreate, &st) != nil || st.ID == "" {
		t.Fatal("decode created stack failed")
	}
	if bytes.Contains(rawCreate, []byte(secretVal)) || st.Parameters["deploySecret"] != "" || st.Parameters["envTag"] != "staging-x" {
		t.Fatal("single stack creation leaked sensitive parameter or lost shared parameter")
	}
	rawGet := invokeAPI(t, mux, "GET", "deploy/stacks/"+st.ID, nil, 200)
	if bytes.Contains(rawGet, []byte(secretVal)) {
		t.Fatal("GET /deploy/stacks/{id} leaked sensitive parameter")
	}

	// 2. Run-group execution must redact any parameter marked sensitive on ANY member template.
	plainTplID := saveAPI(t, mux, apiMap{
		"name": "plain-member-tpl",
		"parameters": []any{
			apiMap{"key": "envTag", "type": "string", "defaultValue": "staging-x"},
			apiMap{"key": "deploySecret", "type": "string"},
		},
		"steps": []any{apiMap{"key": "begin", "type": "startStep", "name": "开始"}},
	})
	var rg api.RunGroupRecord
	rawRG := invokeAPI(t, mux, "POST", "deploy/run-groups", apiMap{
		"name": "sensitive-rg",
		"members": []any{
			apiMap{"key": "m1", "templateId": tplID},
			apiMap{"key": "m2", "templateId": plainTplID},
		},
	}, 201)
	if json.Unmarshal(rawRG, &rg) != nil || rg.ID == "" {
		t.Fatal("decode run group failed")
	}
	rawExec := invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateKind": "group", "templateId": rg.ID,
		"parameters": apiMap{"envTag": "staging-x", "deploySecret": secretVal},
	}, 202)
	var rgStack api.StackRecord
	if json.Unmarshal(rawExec, &rgStack) != nil || rgStack.ID == "" {
		t.Fatal("decode run group stack failed")
	}
	if bytes.Contains(rawExec, []byte(secretVal)) || rgStack.Parameters["envTag"] != "staging-x" {
		t.Fatal("run group stack leaked sensitive parameter or lost shared parameter")
	}
	if f.count(`SELECT (SELECT count(*) FROM deploy_stacks s WHERE strpos(s::text,$1)>0)+(SELECT count(*) FROM exec_runs r WHERE strpos(r::text,$1)>0)`, secretVal) != 0 {
		t.Fatal("sensitive parameter stored")
	}
}
