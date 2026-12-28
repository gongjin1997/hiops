package api_test

import (
	"bytes"
	"context"
	"database/sql"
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
	"hiops/internal/outbound"
	"hiops/internal/store"
)

type apiMap = map[string]any

func (f *apiFixture) routes() (*http.ServeMux, *execution.Service) {
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, execution.TemplateStepAdapter{UpdateConfig: func(context.Context, *sql.Tx, execution.DispatchRequest) (int, error) {
		return 0, errors.New("unrelated executor")
	}})
	reg.MustRegister(f.platform)
	routes := httpx.NewRouteRegistry(nil)
	auth := func(w http.ResponseWriter, r *http.Request, _ string) (httpx.Actor, bool) {
		if r.PathValue("environment") != apiEnv {
			httpx.Fail(w, 404, "environment")
			return httpx.Actor{}, false
		}
		return httpx.Actor{ID: apiActor, SubjectType: "user"}, true
	}
	engine := execution.NewService(execution.Options{DB: f.db, Registry: reg, Routes: routes, ProjectAuth: auth})
	srv := api.NewService(api.Options{ControlDB: f.db, ConfigCredentialKey: f.platform.Key, ExecutionService: engine, ProjectAuth: auth, Routes: routes,
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) { return f.db, apiApp, nil }})
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	engine.RegisterRoutes(mux)
	return mux, engine
}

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
			mux, _ := f.routes()
			meta := invokeAPI(t, mux, "GET", "deploy/step-types", nil, 200)
			if !bytes.Contains(meta, []byte("sendAPI")) || !bytes.Contains(meta, []byte("bodyFields")) || !bytes.Contains(meta, []byte("updateConfig")) {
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
			if !bytes.Contains(raw, []byte("apiUrl")) || bytes.Contains(raw, []byte("platformCallV1")) {
				t.Fatal("template projection")
			}
			path := "deploy/stacks"
			request := apiMap{"templateId": id}
			wantStep := "invoke"
			if mode == "group" {
				f.envClass = "production"
				invalid := apiMap{"name": "bad", "members": []any{apiMap{"templateId": id, "dependsOn": []string{"missing"}}}}
				invokeAPI(t, mux, "POST", "deploy/run-groups", invalid, 422)
				var group api.RunGroupRecord
				g := invokeAPI(t, mux, "POST", "deploy/run-groups", apiMap{"name": "collection", "members": []any{apiMap{"templateId": id}}}, 201)
				if json.Unmarshal(g, &group) != nil || group.ID == "" {
					t.Fatal("group creation failed")
				}
				path = "deploy/run-groups/" + group.ID + "/execute"
				invokeAPI(t, mux, "POST", path, apiMap{"confirmEnvironment": "wrong"}, 422)
				if f.sends.Load() != 0 || f.run.ID != "" {
					t.Fatal("group bypassed environment confirmation")
				}
				request = apiMap{"confirmEnvironment": f.envName}
				wantStep = "m1:invoke"
			}
			raw = invokeAPI(t, mux, "POST", path, request, 202)
			var st api.StackRecord
			if json.Unmarshal(raw, &st) != nil || st.Run == nil || st.Run.Status != execution.StatusSucceeded || len(st.Run.Steps) != 1 || st.Run.Steps[0].StepKey != wantStep || len(st.Run.Steps[0].Targets) != 1 || f.sends.Load() != 1 || f.reserveCount != 1 {
				t.Fatalf("terminal projection: sends=%d reservations=%d run=%s", f.sends.Load(), f.reserveCount, f.run.Status)
			}
			if bytes.Contains(raw, []byte(testMarker)) || bytes.Contains(raw, []byte("sealed")) || bytes.Contains(raw, []byte(apiBase)) || !bytes.Contains(raw, []byte(`"httpStatus":201`)) || strings.Contains(strings.Join(f.events, " "), testMarker) {
				t.Fatal("receipt leaked data or missing HTTP status")
			}
			t.Log("in-process route to kernel: one external target, one reserved send, status only")
		})
	}
}

func preparedCall(t *testing.T, f *apiFixture, raw apiMap, token string) execution.DispatchRequest {
	t.Helper()
	input, _ := json.Marshal(raw)
	var fe httpx.FieldErrors
	scope := apicall.Scope{Env: apiEnv, App: apiApp, Actor: apiActor, Step: "m1:invoke"}
	plan, _ := f.platform.Prepare(t.Context(), scope, input, "config", token, f.envName, 20, nil, &fe)
	if fe.Any() || len(plan) == 0 || bytes.Contains(plan, []byte(testMarker)) {
		t.Fatal("unexpected admission failure or clear input")
	}
	d := execution.DispatchRequest{EnvID: apiEnv, RunID: "run", StepID: "step", StepKey: scope.Step, TargetID: "target", TargetKind: execution.TargetExternal, TargetKey: "platform", Actor: apiActor, AttemptNo: 1, StepInput: plan}
	d.IdempotencyKey = f.platform.IdempotencyKey(d)
	return d
}

func TestPlatformAPIRuleIdentityAndCapability(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*apiFixture, *execution.DispatchRequest)
	}{
		{"member-revoked", func(f *apiFixture, _ *execution.DispatchRequest) { f.level = "read" }},
		{"user-disabled", func(f *apiFixture, _ *execution.DispatchRequest) { f.disabled = true }},
		{"token-revoked", func(f *apiFixture, _ *execution.DispatchRequest) { f.revoked = true }},
		{"wrong-namespace", func(f *apiFixture, _ *execution.DispatchRequest) { f.ns = "other" }},
		{"new-production-name", func(f *apiFixture, _ *execution.DispatchRequest) { f.envClass = "production"; f.envName = "changed" }},
		{"foreign-rule", func(f *apiFixture, _ *execution.DispatchRequest) { f.ruleApp = "other" }},
		{"missing-rule", func(f *apiFixture, _ *execution.DispatchRequest) { f.missing = true }},
		{"different-longest-rule", func(f *apiFixture, _ *execution.DispatchRequest) { f.ruleID = "replacement"; f.prefix += "/submit" }},
		{"same-id-rotated", func(f *apiFixture, _ *execution.DispatchRequest) { f.version = "new" }},
		{"stored-credentials-damaged", func(f *apiFixture, _ *execution.DispatchRequest) { f.broken = true }},
		{"policy-read-failed", func(f *apiFixture, _ *execution.DispatchRequest) { f.noPolicy = true }},
		{"new-app", func(f *apiFixture, _ *execution.DispatchRequest) { f.platform.MainApp = "other" }},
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
			f.auth = apicall.AuthTypeBearer
			var err error
			f.encrypted, err = apicall.SealCredentials(f.platform.Key, apiApp, f.ruleID, f.auth, apicall.APICallCredentials{Token: testMarker})
			if err != nil {
				t.Fatal("seal failed")
			}
			d := preparedCall(t, f, apiInput(), "token-id")
			if f.authReads != 0 {
				t.Fatal("credentials read before send")
			}
			tc.change(f, &d)
			result, err := f.platform.Dispatch(t.Context(), d)
			safe, _ := json.Marshal(result)
			if err != nil || result.Status != "failed" || !result.Done || !bytes.Contains(safe, []byte("not_sent")) || bytes.Contains(safe, []byte(testMarker)) || f.sends.Load() != 0 || f.reserveCount != 0 {
				t.Fatal("unauthorized request or leaked denial")
			}
		})
	}
}

func TestPlatformAPIAuthAndBoundReceipts(t *testing.T) {
	for _, kind := range []string{"none", "basic", "bearer", "hmac_sha256"} {
		t.Run(kind, func(t *testing.T) {
			f := newAPIFixture(t)
			f.auth = kind
			creds := apicall.APICallCredentials{Username: "sample", Password: testMarker, Token: testMarker, Secret: testMarker}
			var err error
			f.encrypted, err = apicall.SealCredentials(f.platform.Key, apiApp, f.ruleID, kind, creds)
			if err != nil {
				t.Fatal("sealed fixture failed")
			}
			input := apiInput()
			input["bodyFormat"] = "form"
			input["successTexts"] = []string{"accepted", "sample"}
			d := preparedCall(t, f, input, "")
			f.platform.Send = func(r *http.Request, timeout time.Duration) (*http.Response, error) {
				f.sends.Add(1)
				if f.reserveCount != 1 || timeout != 20*time.Second || r.Header.Get("Idempotency-Key") != d.IdempotencyKey {
					t.Error("send before reservation or incorrect timeout")
				}
				data, err := io.ReadAll(r.Body)
				if err != nil || !strings.Contains(string(data), "active=false") || !strings.Contains(string(data), "serial=5") {
					t.Error("form encoding mismatch")
				}
				h := r.Header.Get("Authorization")
				if kind == "none" && h != "" || kind == "basic" && !strings.HasPrefix(h, "Basic ") || kind == "bearer" && h != "Bearer "+testMarker || kind == "hmac_sha256" && (r.Header.Get(apicall.HiopsSignatureHeader) == "" || r.Header.Get(apicall.HiopsDateHeader) == "") {
					t.Error("rule auth not applied")
				}
				return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader("accepted sample " + testMarker))}, nil
			}
			outcome, err := f.platform.Dispatch(t.Context(), d)
			data, _ := json.Marshal(outcome)
			if err != nil || outcome.Status != "succeeded" || strings.Contains(string(data), testMarker) || !bytes.Contains(data, []byte(`"httpStatus":201`)) {
				t.Fatal("unexpected receipt")
			}
			d.AttemptNo++
			if f.platform.IdempotencyKey(d) != d.IdempotencyKey {
				t.Fatal("attempt changed identity")
			}
			again, _ := f.platform.Dispatch(t.Context(), d)
			if again.Status != "unconfirmed" || f.sends.Load() != 1 || f.reserveCount != 1 {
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
			f.loseCommit = scenario == "lost-commit"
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
			d.AttemptNo = 2
			again, _ := f.platform.Dispatch(t.Context(), d)
			if again.Status != "unconfirmed" || f.sends.Load() > 1 || f.loseCommit && f.sends.Load() != 0 {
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
	if success != 1 || f.sends.Load() != 1 || f.reserveCount != 1 {
		t.Fatal("concurrent duplicate send")
	}
	t.Log("eight contenders, one reservation and one in-process send")
}

func TestPlatformAPIOutboundRecheck(t *testing.T) {
	for _, mode := range []string{"mixed-addresses", "unresolved", "revoke-after-lookup", "rule-change-after-lookup", "revoked-before-lookup", "capability-lost"} {
		t.Run(mode, func(t *testing.T) {
			f := newAPIFixture(t)
			f.prefix = "https://example.invalid/allowed"
			in := apiInput()
			in["apiUrl"] = f.prefix + "/submit"
			d := preparedCall(t, f, in, "")
			if mode == "revoked-before-lookup" {
				f.disabled = true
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
					f.level = "read"
				case "rule-change-after-lookup":
					f.version = "rotated"
				case "capability-lost":
					f.platform.Send = nil
				}
				return ips, nil
			})
			defer outbound.SetOutboundLookupHostForTest(nil)
			result, err := f.platform.Dispatch(t.Context(), d)
			if err != nil || result.Status != "failed" || f.sends.Load() != 0 || f.reserveCount != 0 || (lookups == 0) != (mode == "revoked-before-lookup") {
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
		{"apiUrl", apiBase + "/submit?password=" + testMarker}, {"ruleId", "foreign"}, {"authType", "bearer"}, {"timeoutSeconds", 301},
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
	if len(f.templates) != 0 || len(f.docs) != 0 || f.run.ID != "" || f.sends.Load() != 0 {
		t.Fatal("rejection persisted")
	}
	var direct execution.CreateRunRequest
	json.Unmarshal([]byte(`{"kind":"template","sourceRef":"template-id","actor":"sample-operator","envId":"lab","steps":[{"executorType":"sendAPI","stepKey":"invoke","preparedAPI":true,"input":{"sealed":"QUJD"},"policy":{"timeoutSeconds":5}}]}`), &direct)
	base := execution.NewRegistry()
	execution.RegisterBuiltins(base, execution.TemplateStepAdapter{Supports: func(string) bool { return true }})
	unavailable, _ := base.Get("sendAPI")
	if unavailable.Validate(t.Context(), json.RawMessage("{}")) == nil {
		t.Fatal("generic adapter enabled API step")
	}
	if _, err := eng.CreateRun(t.Context(), direct); err == nil || f.run.ID != "" {
		t.Fatal("generic caller admitted")
	}
	f.missing = true
	if bytes.Contains(invokeAPI(t, mux, "GET", "deploy/step-types", nil, 200), []byte("sendAPI")) {
		t.Fatal("missing rules exposed capability")
	}
	f.missing = false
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
				if f.run.Status != want || f.run.Steps[0].Targets[0].ExternalRef == "" || bytes.Contains(raw, []byte(testMarker)) {
					t.Fatal("failed or uncertain response projected incorrectly")
				}
				if _, err := engine.RetryRun(t.Context(), apiEnv, f.run.ID, execution.ResolutionInput{ActorID: apiActor}); err == nil {
					t.Fatal("manual replay accepted")
				}
				if _, err := engine.AdvanceRun(t.Context(), f.run.ID); err != nil || f.sends.Load() != 1 {
					t.Fatal("poll repeated request")
				}
				return
			}
			d := preparedCall(t, f, apiInput(), "")
			st := execution.Step{ID: d.StepID, StepKey: d.StepKey, ExecutorType: "sendAPI", Input: d.StepInput, Policy: execution.StepPolicy{TimeoutSeconds: 20}, Status: "failed", Targets: []execution.Target{
				{ID: d.TargetID, TargetKind: "external", TargetKey: "platform", Status: "failed", AttemptCount: 1, Receipt: json.RawMessage(`{"state":"not_sent"}`)},
			}}
			f.run = execution.Run{ID: d.RunID, EnvID: apiEnv, Kind: execution.KindTemplate, Actor: apiActor, ActorType: "user", Status: "failed", SourceRef: "template-id"}
			selected := st.StepKey
			if strings.HasPrefix(mode, "downstream") {
				st.Status = "cancelled"
				target := &st.Targets[0]
				target.Status = "cancelled"
				target.AttemptCount = 0
				target.Receipt = nil
				if mode == "downstream-sent" {
					target.AttemptCount = 1
					target.Receipt = json.RawMessage(`{"state":"sending"}`)
				}
				selected = "parent"
				st.DependsOn = []string{selected}
				f.run.Steps = []execution.Step{{ID: selected, StepKey: selected, ExecutorType: "startStep", Status: "failed", Targets: []execution.Target{{ID: "parent-target", TargetKind: "external", TargetKey: "control", Status: "failed"}}}}
			}
			f.run.Steps = append(f.run.Steps, st)
			if strings.HasSuffix(mode, "revoked") {
				f.level = "read"
			}
			if mode == "downstream-changed-rule" {
				f.version = "new"
			}
			if mode == "downstream-no-capability" {
				f.platform.Send = nil
			}
			_, err := engine.RetryRun(t.Context(), apiEnv, f.run.ID, execution.ResolutionInput{StepID: selected, ActorID: apiActor})
			if mode == "not-sent" {
				if err != nil || f.run.Status != "running" {
					t.Fatal("verified unsent retry refused")
				}
				if _, err = engine.AdvanceRun(t.Context(), f.run.ID); err != nil || f.sends.Load() != 1 || f.run.Status != "succeeded" {
					t.Fatal("verified unsent retry failed")
				}
			} else if err == nil || f.run.Status != "failed" || f.sends.Load() != 0 || f.reserveCount != 0 {
				t.Fatal("retry reset a blocked member")
			}
		})
	}
}

func TestPlatformAPIReferencesAndLegacySeparation(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	input := apiInput()
	input["apiUrl"] = apiBase + "/${label}"
	input["receiveParams"] = []any{apiMap{"key": "label", "value": "${path}"}}
	input["header"] = []any{apiMap{"key": "X-Sample-Label", "value": "${label}"}}
	input["bodyFields"] = []any{apiMap{"key": "active", "type": "ref", "value": "${flag}"}}
	params := []any{apiMap{"key": "path", "type": "string", "label": "label"}, apiMap{"key": "flag", "type": "bool", "label": "flag"}}
	tpl := apiTemplate(input)
	tpl["parameters"] = params
	id := saveAPI(t, mux, tpl)
	// The call uses the same config path on disk and in the editor.
	var stored []apiMap
	if json.Unmarshal(f.templates[id][0].steps, &stored) != nil || len(stored) != 1 || stored[0]["apiUrl"] != nil || stored[0]["config"] == nil || stored[0]["platformCallV1"] != nil {
		t.Fatal("unsafe storage projection")
	}
	for _, v := range []string{"", "../outside", "a/b", "a?other=1", "a\r\nb", "${nested}"} {
		invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": id, "parameters": apiMap{"path": v, "flag": false}}, 422)
	}
	if f.sends.Load() != 0 || f.run.ID != "" {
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
	if f.sends.Load() != 1 || f.run.Status != "succeeded" {
		t.Fatal("materialized call did not run")
	}
	params[0].(apiMap)["sensitive"] = true
	invokeAPI(t, mux, "POST", "deploy/templates", tpl, 422)
	broken := f.templates[id][0]
	broken.steps = []byte(`[{"type":"sendAPI","name":"invalid","key":"invoke","config":{"platformCallV1":{"apiUrl":"` + apiBase + `","body":"` + testMarker + `"}}}]`)
	f.templates["old"] = []apiTemplateRow{broken}
	raw := invokeAPI(t, mux, "GET", "deploy/templates/old", nil, 200)
	if bytes.Contains(raw, []byte(testMarker)) || bytes.Contains(raw, []byte(apiBase)) {
		t.Fatal("legacy values exposed")
	}
	invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": "old"}, 422)
	other := f.templates[id][0]
	other.app = "foreign"
	f.templates["other"] = []apiTemplateRow{other}
	invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": "other", "parameters": apiMap{"path": "ready", "flag": true}}, 404)
	if f.sends.Load() != 1 {
		t.Fatal("legacy or foreign document invoked")
	}
}

func TestPlatformAPIDurableAdmissionKey(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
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
	if f.sends.Load() != 1 || !strings.HasPrefix(f.run.IdempotencyKey, "api-run:") {
		t.Fatal("a cache loss repeated the send")
	}
}

func TestPlatformAPIApplicationAndGroupPolicy(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	templateID := saveAPI(t, mux, apiTemplate(apiInput()))
	var group api.RunGroupRecord
	raw := invokeAPI(t, mux, "POST", "deploy/run-groups", apiMap{"name": "group", "members": []apiMap{{"key": "member", "templateId": templateID}}}, 201)
	if json.Unmarshal(raw, &group) != nil || group.ID == "" {
		t.Fatal("missing group")
	}
	f.level = "read"
	body := invokeAPI(t, mux, "POST", "deploy/run-groups/"+group.ID+"/execute", apiMap{}, 422)
	if !bytes.Contains(body, []byte("members[0].steps[0].config.apiUrl")) || bytes.Contains(body, []byte(testMarker)) {
		t.Fatal("group authorization field mismatch")
	}
	f.level = "operate"
	f.ruleApp = "another"
	invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": templateID}, 422)
	f.ruleApp = apiApp
	f.envClass = "production"
	invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": templateID}, 422)
	if f.sends.Load() != 0 || f.run.ID != "" {
		t.Fatal("denied group or stack admitted")
	}
}

func TestPlatformAPIUnconfirmedCancellation(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()
	f.platform.Send = func(r *http.Request, _ time.Duration) (*http.Response, error) {
		f.sends.Add(1)
		// A cancellation or timeout occurred while the response was in flight.
		f.run.Status = execution.StatusUnconfirmed
		st := &f.run.Steps[0]
		st.Status = execution.StatusUnconfirmed
		st.Targets[0].Status = execution.StatusUnconfirmed
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(testMarker))}, nil
	}
	id := saveAPI(t, mux, apiTemplate(apiInput()))
	data := invokeAPI(t, mux, "POST", "deploy/stacks", apiMap{"templateId": id}, 202)
	if f.run.Status != "unconfirmed" || f.run.Steps[0].Targets[0].Status != "unconfirmed" || bytes.Contains(data, []byte(testMarker)) || f.sends.Load() != 1 {
		t.Fatal("late completion overwrote cancellation")
	}
}

func TestStackListRefreshesEmbeddedRun(t *testing.T) {
	f := newAPIFixture(t)
	// A page and its execution details must share one read transaction.
	f.db.SetMaxOpenConns(1)
	mux, _ := f.routes()
	list := func() []api.StackRecord {
		t.Helper()
		raw := invokeAPI(t, mux, "GET", "deploy/stacks", nil, 200)
		var page struct {
			Items []api.StackRecord `json:"items"`
		}
		if json.Unmarshal(raw, &page) != nil {
			t.Fatal("invalid list")
		}
		return page.Items
	}
	for _, embedded := range []bool{true, false} {
		st := api.StackRecord{ID: "stack", ExecutionRunID: "run", Status: "running"}
		if embedded {
			st.Run = &execution.Run{ID: "run", EnvID: apiEnv, Status: "running", Steps: []execution.Step{{ID: "old", Status: "pending"}}}
		}
		f.docs["stack"], _ = json.Marshal(st)
		for _, state := range []string{"succeeded", "failed"} {
			f.run = execution.Run{ID: "run", EnvID: apiEnv, Status: state, Kind: execution.KindTemplate, Steps: []execution.Step{{ID: "step", ExecutorType: "script", Status: state, Input: json.RawMessage("{}"), Targets: []execution.Target{{ID: "target", TargetKey: "host", TargetKind: "host", Status: state, Receipt: json.RawMessage("{}"), Output: json.RawMessage("{}")}}}}}
			got := list()
			if len(got) != 1 || got[0].Status != state || got[0].Run == nil || got[0].Run.ID != st.ExecutionRunID || got[0].Run.Status != state {
				t.Fatal("stale run", embedded, state)
			}
			steps := got[0].Run.Steps
			if len(steps) != 1 || steps[0].ID != "step" || steps[0].Status != state || len(steps[0].Targets) != 1 || steps[0].Targets[0].ID != "target" || steps[0].Targets[0].Status != state {
				t.Fatal("stale nested state")
			}
		}
		for _, missing := range []execution.Run{{ID: "run", EnvID: "other", Status: "succeeded"}, {ID: "different", EnvID: apiEnv, Status: "failed"}} {
			f.run = missing
			got := list()
			if len(got) != 1 || got[0].Status != "running" || got[0].Run != nil {
				t.Fatal("a missing execution must not expose an embedded run")
			}
		}
	}
	for _, raw := range []string{`{"id":"stack","appId":"other"}`, `{"id":"stack","envId":"other"}`, `{"id":"different"}`} {
		f.docs["stack"] = []byte(raw)
		if len(list()) != 0 {
			t.Fatal("foreign row")
		}
	}
	f.docs["stack"] = []byte(`{"id":"stack","status":"pending"}`)
	if got := list(); len(got) != 1 || got[0].Run != nil || got[0].Status != "pending" {
		t.Fatal("invented run")
	}
	f.docs["stack"] = []byte(`{"id":"stack","executionRunId":"read-error","status":"pending","run":{"id":"read-error","status":"pending"}}`)
	for _, path := range []string{"deploy/stacks", "deploy/stacks/stack"} {
		if raw := invokeAPI(t, mux, "GET", path, nil, 500); bytes.Contains(raw, []byte("read-error")) {
			t.Fatal("read error returned stored snapshot")
		}
	}
	denied := httptest.NewRecorder()
	mux.ServeHTTP(denied, httptest.NewRequest("GET", "/api/v1/environments/other/deploy/stacks", nil))
	if denied.Code != 404 || strings.Contains(denied.Body.String(), "read-error") {
		t.Fatal("wrong scope")
	}
	if f.sends.Load() != 0 || f.reserveCount != 0 {
		t.Fatal("unexpected dispatch")
	}
}

func TestStackLogsHandlesReadFailureAndEmptyEvents(t *testing.T) {
	f := newAPIFixture(t)
	mux, _ := f.routes()

	// 1. Stack row DB lookup failure must return 500 (never falsely report 404 or leak internal error).
	rawErr := invokeAPI(t, mux, "GET", "deploy/stacks/stack-read-error/logs", nil, 500)
	if bytes.Contains(rawErr, []byte(testMarker)) {
		t.Fatal("stack lookup failure leaked internal detail")
	}

	// 2. Missing stack returns 404; foreign app/env row returns 404.
	invokeAPI(t, mux, "GET", "deploy/stacks/absent/logs", nil, 404)
	for _, raw := range []string{
		`{"id":"foreign","appId":"other","executionRunId":"run"}`,
		`{"id":"foreign","appId":"` + apiApp + `","envId":"other","executionRunId":"run"}`,
	} {
		f.docs["foreign"] = []byte(raw)
		invokeAPI(t, mux, "GET", "deploy/stacks/foreign/logs", nil, 404)
	}
	delete(f.docs, "foreign")

	// 3. Stack without executionRunId returns 200 with JSON array [] (never null).
	f.docs["empty-run"] = []byte(`{"id":"empty-run","appId":"` + apiApp + `","status":"pending"}`)
	emptyRaw := invokeAPI(t, mux, "GET", "deploy/stacks/empty-run/logs", nil, 200)
	if !bytes.Contains(emptyRaw, []byte(`"events":[]`)) {
		t.Fatalf("expected non-null empty events array, got %s", string(emptyRaw))
	}

	// 4. Stack with executionRunId whose run has 0 events (or belongs to another env) returns [] (never null or foreign events).
	f.docs["stack"] = []byte(`{"id":"stack","appId":"` + apiApp + `","executionRunId":"run","status":"running"}`)
	f.run = execution.Run{ID: "run", EnvID: "other", Status: "succeeded"}
	f.events = []string{"run.succeeded"}
	foreignEvRaw := invokeAPI(t, mux, "GET", "deploy/stacks/stack/logs", nil, 200)
	if !bytes.Contains(foreignEvRaw, []byte(`"events":[]`)) {
		t.Fatalf("expected empty events array when run belongs to other env, got %s", string(foreignEvRaw))
	}

	// 5. Same-env events return cleanly in order.
	f.run = execution.Run{ID: "run", EnvID: apiEnv, Kind: execution.KindTemplate, Status: "succeeded"}
	sameEnvRaw := invokeAPI(t, mux, "GET", "deploy/stacks/stack/logs", nil, 200)
	if !bytes.Contains(sameEnvRaw, []byte(`"run.succeeded"`)) {
		t.Fatalf("expected same-env events in stack logs, got %s", string(sameEnvRaw))
	}

	f.run.Status = execution.StatusUnconfirmed
	invokeAPI(t, mux, "GET", "deploy/stacks/stack/logs", nil, 200)
	if f.detailReads != 0 {
		t.Fatalf("log polling read steps, targets or attempts %d times", f.detailReads)
	}

	// 6. Event query failure returns 500 without leaking raw error text.
	f.docs["ev-err"] = []byte(`{"id":"ev-err","appId":"` + apiApp + `","executionRunId":"events-read-error","status":"running"}`)
	f.run = execution.Run{ID: "events-read-error", EnvID: apiEnv, Kind: execution.KindTemplate, Status: "running"}
	evErrRaw := invokeAPI(t, mux, "GET", "deploy/stacks/ev-err/logs", nil, 500)
	if bytes.Contains(evErrRaw, []byte(testMarker)) {
		t.Fatal("events query failure leaked internal detail")
	}

	// 7. Nil ExecutionService with non-empty executionRunId returns 500 instead of panicking.
	routes := httpx.NewRouteRegistry(nil)
	auth := func(w http.ResponseWriter, r *http.Request, _ string) (httpx.Actor, bool) {
		return httpx.Actor{ID: apiActor, SubjectType: "user"}, true
	}
	noExecSvc := api.NewService(api.Options{
		ControlDB: f.db, ProjectAuth: auth, Routes: routes,
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) { return f.db, apiApp, nil },
	})
	noExecMux := http.NewServeMux()
	noExecSvc.RegisterRoutes(noExecMux)
	invokeAPI(t, noExecMux, "GET", "deploy/stacks/stack/logs", nil, 500)
	invokeAPI(t, noExecMux, "GET", "deploy/stacks/empty-run/logs", nil, 200)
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
	if bytes.Contains(f.docs[st.ID], []byte(secretVal)) {
		t.Fatal("sensitive parameter persisted to deploy_stacks payload")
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
	rawExec := invokeAPI(t, mux, "POST", "deploy/run-groups/"+rg.ID+"/execute", apiMap{
		"parameters": apiMap{"envTag": "staging-x", "deploySecret": secretVal},
	}, 202)
	var rgStack api.StackRecord
	if json.Unmarshal(rawExec, &rgStack) != nil || rgStack.ID == "" {
		t.Fatal("decode run group stack failed")
	}
	if bytes.Contains(rawExec, []byte(secretVal)) || bytes.Contains(f.docs[rgStack.ID], []byte(secretVal)) || rgStack.Parameters["envTag"] != "staging-x" {
		t.Fatal("run group stack leaked sensitive parameter or lost shared parameter")
	}
}

func TestStackRunOwnershipAndCrossReferenceBinding(t *testing.T) {
	f := newAPIFixture(t)
	f.db.SetMaxOpenConns(3)
	mux, _ := f.routes()
	f.events = []string{"run.succeeded"}

	cases := []struct {
		name      string
		st        api.StackRecord
		otherDoc  []byte
		run       execution.Run
		wantMatch bool
		logsCode  int
	}{
		{
			name:      "valid-template-binding",
			st:        api.StackRecord{ID: "stack", TemplateID: "tpl-A", TemplateVersion: "v1", TemplateRevision: "rev-1", ExecutionRunID: "r1", Status: "pending"},
			run:       execution.Run{ID: "r1", EnvID: apiEnv, Kind: execution.KindTemplate, SourceRef: "tpl-A", Status: "succeeded", Inputs: json.RawMessage(`{"templateId":"tpl-A","templateVersion":"v1","templateRevision":"rev-1"}`)},
			wantMatch: true,
			logsCode:  200,
		},
		{
			name:      "different-template-source",
			st:        api.StackRecord{ID: "stack", TemplateID: "tpl-A", TemplateVersion: "v1", ExecutionRunID: "r1", Status: "pending"},
			run:       execution.Run{ID: "r1", EnvID: apiEnv, Kind: execution.KindTemplate, SourceRef: "tpl-B", Status: "succeeded"},
			wantMatch: false,
			logsCode:  409,
		},
		{
			name:      "different-kind",
			st:        api.StackRecord{ID: "stack", TemplateID: "tpl-A", TemplateVersion: "v1", ExecutionRunID: "r1", Status: "pending"},
			run:       execution.Run{ID: "r1", EnvID: apiEnv, Kind: execution.KindOpsJob, SourceRef: "tpl-A", Status: "succeeded"},
			wantMatch: false,
			logsCode:  409,
		},
		{
			name:      "different-fixed-version-and-revision",
			st:        api.StackRecord{ID: "stack", TemplateID: "tpl-A", TemplateVersion: "v1", TemplateRevision: "rev-1", ExecutionRunID: "r1", Status: "pending"},
			run:       execution.Run{ID: "r1", EnvID: apiEnv, Kind: execution.KindTemplate, SourceRef: "tpl-A", Status: "succeeded", Inputs: json.RawMessage(`{"templateId":"tpl-A","templateVersion":"v2","templateRevision":"rev-2"}`)},
			wantMatch: false,
			logsCode:  409,
		},
		{
			name:      "shared-run-owned-by-another-stack",
			st:        api.StackRecord{ID: "stack", TemplateID: "tpl-A", TemplateVersion: "v1", TemplateRevision: "rev-1", ExecutionRunID: "r1", Status: "pending"},
			otherDoc:  []byte(`{"id":"stack-2","appId":"` + apiApp + `","templateId":"tpl-A","templateVersion":"v1","templateRevision":"rev-1","executionRunId":"r1"}`),
			run:       execution.Run{ID: "r1", EnvID: apiEnv, Kind: execution.KindTemplate, SourceRef: "tpl-A", Status: "succeeded", Inputs: json.RawMessage(`{"templateId":"tpl-A","templateVersion":"v1","templateRevision":"rev-1"}`)},
			wantMatch: false,
			logsCode:  409,
		},
		{
			name: "mismatched-embedded-snapshot-on-read-error",
			st: api.StackRecord{
				ID: "stack", TemplateID: "tpl-A", TemplateVersion: "v1", ExecutionRunID: "read-error", Status: "pending",
				Run: &execution.Run{ID: "other-run", EnvID: apiEnv, Kind: execution.KindTemplate, SourceRef: "tpl-B", Status: "succeeded"},
			},
			run:       execution.Run{ID: "r1", EnvID: apiEnv, Kind: execution.KindTemplate, SourceRef: "tpl-A", Status: "succeeded"},
			wantMatch: false,
			logsCode:  500,
		},
		{
			name: "missing-ref-strips-foreign-embedded-snapshot",
			st: api.StackRecord{
				ID: "stack", TemplateID: "tpl-A", TemplateVersion: "v1", ExecutionRunID: "", Status: "pending",
				Run: &execution.Run{ID: "other-run", EnvID: apiEnv, Kind: execution.KindTemplate, SourceRef: "tpl-B", Status: "succeeded"},
			},
			run:       execution.Run{ID: "r1", EnvID: apiEnv, Kind: execution.KindTemplate, SourceRef: "tpl-A", Status: "succeeded"},
			wantMatch: false,
			logsCode:  200,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.docs = map[string][]byte{}
			f.docs["stack"], _ = json.Marshal(struct {
				api.StackRecord
				App string `json:"appId"`
			}{tc.st, apiApp})
			if len(tc.otherDoc) > 0 {
				f.docs["stack-2"] = tc.otherDoc
			}
			f.run = tc.run

			// List & detail projection checks.
			for _, path := range []string{"deploy/stacks", "deploy/stacks/stack"} {
				if tc.st.ExecutionRunID == "read-error" {
					raw := invokeAPI(t, mux, "GET", path, nil, 500)
					if bytes.Contains(raw, []byte("other-run")) {
						t.Fatal("read error returned unrelated steps")
					}
					continue
				}
				raw := invokeAPI(t, mux, "GET", path, nil, 200)
				var got api.StackRecord
				if path == "deploy/stacks" {
					var page struct {
						Items []api.StackRecord `json:"items"`
					}
					if json.Unmarshal(raw, &page) != nil || len(page.Items) != 1 {
						t.Fatalf("unexpected list response for %s", tc.name)
					}
					got = page.Items[0]
				} else if json.Unmarshal(raw, &got) != nil {
					t.Fatalf("unexpected detail response for %s", tc.name)
				}
				if tc.wantMatch {
					if got.Run == nil || got.Run.ID != tc.run.ID || got.Status != "succeeded" {
						t.Fatalf("%s (%s): valid run not projected", tc.name, path)
					}
				} else if got.Run != nil || got.Status == "succeeded" {
					t.Fatalf("%s (%s): unrelated execution projected", tc.name, path)
				}
			}

			// Logs endpoint must reject or return empty events, never foreign events.
			logsRaw := invokeAPI(t, mux, "GET", "deploy/stacks/stack/logs", nil, tc.logsCode)
			if tc.wantMatch {
				if !bytes.Contains(logsRaw, []byte(`"run.succeeded"`)) {
					t.Fatalf("%s: expected own events in logs", tc.name)
				}
			} else if bytes.Contains(logsRaw, []byte(`"run.succeeded"`)) {
				t.Fatalf("%s: foreign events leaked in stack logs", tc.name)
			}

			// Control actions (cancel/retry) must never touch an unrelated execution run.
			if !tc.wantMatch {
				f.run.Status = execution.StatusRunning
				invokeAPI(t, mux, "POST", "deploy/stacks/stack/actions/cancel", apiMap{}, 409)
				if f.run.Status != execution.StatusRunning {
					t.Fatalf("%s: cancel mutated unrelated run", tc.name)
				}
			}
		})
	}
}
