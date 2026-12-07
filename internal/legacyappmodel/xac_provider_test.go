package legacyappmodel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func fixtureXACSpec() xacModelSpec {
	return xacModelSpec{App: "owner", Environment: "fixture-env", Stack: "fixture-stack",
		Template: "resource \"fixture\" {\r\n  label = \"${var.label}\"\r\n}", Inputs: []xacTemplateParam{{Key: "label", Value: "normal"}},
		Outputs: []xacTemplateParam{{Key: "result", Value: "fixture.value"}}}
}

func fixtureXACConfig(endpoint string) XACProviderConfig {
	spec := fixtureXACSpec()
	return XACProviderConfig{Endpoint: endpoint, LocalApp: spec.App, TargetEnvironment: spec.Environment,
		Authorization: "fixture-token", ValidateKey: "fixture-validate", CreateKey: "fixture-create", QueryKey: "fixture-query", Method: http.MethodGet,
		Targets: []XACTarget{{StackName: spec.Stack, TemplateSHA256: csbStackHash(spec.Template),
			Inputs: []string{"label"}, Outputs: []CSBStackParameter{{Key: "result", Value: "fixture.value"}},
			Parameters: []XACParameterRule{{Key: "label", Type: "token"}}}}}
}

func TestXACProviderRegistrationAndBoundTemplates(t *testing.T) {
	spec := fixtureXACSpec()
	cfg := fixtureXACConfig("https://FIXTURE.invalid:443/runtime")
	reg, err := NewXACProvider("qa", cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithXACProvider(reg)
	scope, binding := p.XACReceiptScope("owner"), p.XACBinding("owner")
	gotStack, err := p.prepareXAC("owner", binding, spec)
	if binding == "" || scope == "" || p.XACBinding("foreign") != "" || gotStack != spec.Stack || err != nil {
		t.Fatal("could not prepare a bound XAC target", gotStack, err)
	}
	dynamic := spec
	dynamic.Stack, dynamic.App, dynamic.Environment = "${stack}", "${app}", "${environment}"
	dynamic.Inputs = []xacTemplateParam{{Key: "label", Value: "${label}"}}
	if err := p.validateXACDefinition("owner", binding, dynamic); err != nil {
		t.Fatal("the model's exact approved definition could not be saved", err)
	}
	if _, err := p.prepareXAC("owner", binding, dynamic); !errors.Is(err, errXACTarget) {
		t.Fatal("unresolved stack was eligible for execution", err)
	}
	for name, mutate := range map[string]func(*xacModelSpec){
		"appid":             func(s *xacModelSpec) { s.App = "foreign" },
		"environment":       func(s *xacModelSpec) { s.Environment = "other-region" },
		"stack":             func(s *xacModelSpec) { s.Stack = "other-stack" },
		"template byte":     func(s *xacModelSpec) { s.Template += "\n" },
		"input declaration": func(s *xacModelSpec) { s.Inputs[0].Key = "other" },
		"input value":       func(s *xacModelSpec) { s.Inputs[0].Value = "\"\nnew text" },
		"output expression": func(s *xacModelSpec) { s.Outputs[0].Value = "other.value" },
	} {
		t.Run(name, func(t *testing.T) {
			change := spec
			change.Inputs, change.Outputs = slices.Clone(spec.Inputs), slices.Clone(spec.Outputs)
			mutate(&change)
			if _, err := p.prepareXAC("owner", binding, change); !errors.Is(err, errXACTarget) {
				t.Fatal("unbound field was accepted", err)
			}
		})
	}
	reissued := cfg
	reissued.Endpoint, reissued.Authorization = "https://fixture.invalid/runtime", "fixture-rotated"
	rotated, err := NewXACProvider("qa", reissued, nil)
	if err != nil || rotated.binding != binding || rotated.receiptScope != scope {
		t.Fatal("token rotation or TLS URL normalization lost the existing receipt scope", err)
	}
	other, err := NewXACProvider("other-qa", reissued, nil)
	if err != nil || other.binding == binding || other.receiptScope != scope {
		t.Fatal("separate runtime bindings did not retain their shared physical receipt scope", err)
	}
	marshal := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if _, err := DecodeXACProviders(marshal(map[string]XACProviderConfig{"qa": cfg, "other-qa": reissued})); !errors.Is(err, errXACRegistration) {
		t.Fatal("same physical stack registered across multiple environments", err)
	}
	for _, raw := range []string{`{"qa":{},"qa":{}}`, `{"qa":{"unknown":1}}`, `null`} {
		if _, err := DecodeXACProviders(raw); !errors.Is(err, errXACRegistration) {
			t.Fatal("invalid registration accepted", raw, err)
		}
	}
	deployBody, err := buildXACDeployBody(spec.Template, spec.Stack, spec.Inputs, spec.Outputs)
	if err != nil {
		t.Fatal(err)
	}
	attrs := deployBody["data"].(document)["attributes"].(document)
	raw, err := base64.StdEncoding.DecodeString(attrs.string("template_body"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Targets[0].Parameters = nil
	cfg.Targets[0].RenderedSHA256 = []string{csbStackHash(string(raw))}
	reg, err = NewXACProvider("qa", cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	p = p.WithXACProvider(reg)
	if _, err := p.prepareXAC("owner", p.XACBinding("owner"), spec); err != nil {
		t.Fatal("exact rendered digest was refused", err)
	}
	spec.Inputs[0].Value = "another"
	if _, err := p.prepareXAC("owner", p.XACBinding("owner"), spec); !errors.Is(err, errXACTarget) {
		t.Fatal("unregistered rendered digest was accepted", err)
	}
}

func TestXACProviderHTTPSRuntime(t *testing.T) {
	for _, tc := range []struct {
		name       string
		validation string
		response   string
		httpCode   int
		callback   string
		want       CSBStackOutcome
		wantChecks int32
		wantSends  int32
		wantCalls  int32
		preErr     error
	}{
		{name: "accepted raw Runtime", response: `{"data":{"attributes":{"job_id":"fixture-id"}}}`, want: CSBStackAccepted, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "accepted raw HTTP wrapper", response: `{"code":200,"data":"{\"data\":{\"attributes\":{\"job_id\":\"fixture-id\"}}}"}`, want: CSBStackAccepted, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "precheck illegal", validation: `{"data":{"attributes":{"is_legal":false}}}`, want: CSBStackRejected, wantChecks: 1},
		{name: "precheck dropped", validation: "disconnect", want: CSBStackNotSent, wantChecks: 1, preErr: errXACVerify},
		{name: "precheck unknown", validation: `{"data":{"attributes":{}}}`, want: CSBStackNotSent, wantChecks: 1, preErr: errXACVerify},
		{name: "authority revoked before create", callback: "deny", want: CSBStackNotSent, wantChecks: 1, wantCalls: 1},
		{name: "no callback no request", callback: "nil", want: CSBStackNotSent, wantChecks: 1},
		{name: "HTTP refusal", httpCode: 403, response: `{"data":{"attributes":{"job_id":"fixture-id"}}}`, want: CSBStackRejected, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "outer refusal with ID", response: `{"code":"403","data":{"attributes":{"job_id":"fixture-id"}}}`, want: CSBStackRejected, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "inner refusal with ID", response: `{"code":200,"data":{"success":false,"data":{"attributes":{"job_id":"fixture-id"}}}}`, want: CSBStackRejected, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "outer service failure with ID", response: `{"code":503,"data":{"attributes":{"job_id":"fixture-id"}}}`, want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "inner uncertain conflict", response: `{"code":200,"data":{"data":{"code":409,"attributes":{"job_id":"fixture-id"}}}}`, want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "complete no ID", response: `{"data":{"attributes":{}}}`, want: xacMissingID, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "null no ID", response: "null", want: xacMissingID, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "unparseable response", response: "truncated JSON", want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "contradictory ID", response: `{"jobId":"other-id","data":{"attributes":{"job_id":"fixture-id"}}}`, want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "duplicate ID fields", response: `{"data":{"attributes":{"job_id":"wrong","job_id":"fixture-id"}}}`, want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "foreign application", response: `{"data":{"attributes":{"appid":"other","job_id":"fixture-id"}}}`, want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "foreign HIC environment", response: `{"data":{"attributes":{"env":"other","job_id":"fixture-id"}}}`, want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "lost response", response: "disconnect", want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
		{name: "redirect not followed", httpCode: 307, want: CSBStackUnknown, wantChecks: 1, wantSends: 1, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := fixtureXACSpec()
			var checks, sends, callbacks atomic.Int32
			fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				verifyXACFixtureHeaders(t, r)
				switch r.Header.Get("appKey") {
				case "fixture-validate":
					checks.Add(1)
					verifyXACFixtureBody(t, r, spec, "template")
					if tc.validation == "" {
						fmt.Fprint(w, `{"data":{"attributes":{"is_legal":true}}}`)
					} else {
						writeXACFixtureReply(t, w, tc.validation)
					}
				case "fixture-create":
					sends.Add(1)
					if callbacks.Load() == 0 || checks.Load() == 0 {
						t.Error("mutating request preceded validation or authorization")
					}
					verifyXACFixtureBody(t, r, spec, "stack")
					if tc.httpCode == 307 {
						w.Header().Set("Location", "/unexpected")
					}
					if tc.httpCode != 0 {
						w.WriteHeader(tc.httpCode)
					}
					writeXACFixtureReply(t, w, tc.response)
				default:
					t.Errorf("unexpected Runtime key %q", r.Header.Get("appKey"))
				}
			}))
			defer fixture.Close()
			reg, err := NewXACProvider("qa", fixtureXACConfig(fixture.URL+"/runtime"), fixture.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			p := (*Provider)(nil).WithXACProvider(reg)
			callback := func(_ context.Context) (bool, error) {
				callbacks.Add(1)
				return tc.callback != "deny", nil
			}
			if tc.callback == "nil" {
				callback = nil
			}
			got, err := p.submitXAC(t.Context(), "owner", p.XACBinding("owner"), "trusted-account", spec, callback)
			if got.Outcome != tc.want || !errors.Is(err, tc.preErr) || (tc.want == CSBStackAccepted && got.ID != "fixture-id") {
				t.Fatalf("receipt=%+v err=%v, wanted %s %v", got, err, tc.want, tc.preErr)
			}
			if checks.Load() != tc.wantChecks || sends.Load() != tc.wantSends || callbacks.Load() != tc.wantCalls {
				t.Fatalf("validation=%d create=%d callback=%d, wanted %d/%d/%d", checks.Load(), sends.Load(), callbacks.Load(), tc.wantChecks, tc.wantSends, tc.wantCalls)
			}
		})
	}
}

func verifyXACFixtureHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	if r.URL.Path != "/runtime" || r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/json" ||
		r.Header.Get("authorization") != "fixture-token" || r.Header.Get("appid") != "owner" || r.Header.Get("userid") != "trusted-account" {
		t.Error("Runtime path or original trusted headers changed")
	}
	var hic map[string]string
	if json.Unmarshal([]byte(r.Header.Get("X-HIC-Info")), &hic) != nil ||
		len(hic) != 3 || hic["appid"] != "owner" || hic["userid"] != "trusted-account" || hic["env"] != "fixture-env" {
		t.Error("unexpected HIC identity header")
	}
}

func verifyXACFixtureBody(t *testing.T, r *http.Request, spec xacModelSpec, kind string) {
	t.Helper()
	if r.Method != http.MethodPost || r.Header.Get("jobId") != "" {
		t.Error("validation and create require POST and no job header")
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return
	}
	payload, err := decodeESImportObject(raw)
	if err != nil {
		t.Error(err)
		return
	}
	data, attrs := objectField(payload, "data"), objectField(objectField(payload, "data"), "attributes")
	template, err := base64.StdEncoding.DecodeString(attrs.string("template_body"))
	if len(data) != 2 || data.string("type") != kind || err != nil ||
		!strings.Contains(string(template), "output \"result\"") || !strings.Contains(string(template), "\r\n") {
		t.Error("invalid XAC wire data")
	}
	if kind == "template" && (len(attrs) != 1 || !strings.Contains(string(template), "${var.label}")) ||
		kind == "stack" && (len(attrs) != 2 || attrs.string("stack_name") != spec.Stack || !strings.Contains(string(template), "label = \"normal\"")) {
		t.Error("wrong template substitution or stack scope")
	}
}

func writeXACFixtureReply(t *testing.T, w http.ResponseWriter, value string) {
	t.Helper()
	if value == "disconnect" || value == "truncated JSON" {
		conn, stream, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		if value == "truncated JSON" {
			fmt.Fprint(stream, "HTTP/1.1 200 OK\r\nContent-Length: 20\r\n\r\n{")
			stream.Flush()
		}
		conn.Close()
		return
	}
	fmt.Fprint(w, value)
}

func TestXACProviderHTTPSQueryFiltersAndBindsOutput(t *testing.T) {
	const done = `{"type":"outputs","outputs":{"result":{"value":{"count":7}},"undeclared":{"value":"never publish"}}}`
	for _, tc := range []struct {
		name, status, msg, id string
		outcome               CSBStackOutcome
		terminal              bool
	}{
		{"waiting", "", "", "", CSBStackWaiting, false},
		{"running", "2", "", "remote-id", CSBStackWaiting, false},
		{"failed", "4", "", "remote-id", CSBStackFailed, true},
		{"unknown with conflicting ID", "3", done, "alien-id", CSBStackUnknown, false},
		{"invalid terminal message", "3", "", "remote-id", CSBStackFailed, true},
		{"succeeded", "3", done, "remote-id", CSBStackSucceeded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				verifyXACFixtureHeaders(t, r)
				body, _ := io.ReadAll(r.Body)
				if r.Method != http.MethodGet || len(body) != 0 || r.Header.Get("appKey") != "fixture-query" || r.Header.Get("jobId") != "remote-id" {
					t.Error("query method, payload or bound ID differs")
				}
				attrs := document{"status": tc.status, "msg": tc.msg}
				if tc.id != "" {
					attrs["job_id"] = tc.id
				}
				if err := json.NewEncoder(w).Encode(document{"data": document{"data": document{"attributes": attrs}}}); err != nil {
					t.Error(err)
				}
			}))
			defer fixture.Close()
			reg, err := NewXACProvider("qa", fixtureXACConfig(fixture.URL+"/runtime"), fixture.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			p := (*Provider)(nil).WithXACProvider(reg)
			got, err := p.queryXAC(t.Context(), "owner", p.XACBinding("owner"), "trusted-account", "remote-id", fixtureXACSpec())
			if err != nil || got.ID != "remote-id" || got.Outcome != tc.outcome || got.Terminal != tc.terminal {
				t.Fatalf("receipt=%+v err=%v, wanted %s", got, err, tc.outcome)
			}
			if tc.outcome == CSBStackSucceeded {
				value, ok := got.Outputs["result"].(map[string]any)
				if !ok || len(got.Outputs) != 1 || value["count"] != json.Number("7") {
					t.Fatalf("unapproved or altered outputs: %+v", got.Outputs)
				}
			} else if len(got.Outputs) != 0 {
				t.Fatalf("non-success returned outputs: %+v", got.Outputs)
			}
		})
	}
}

func TestXACProviderDefaultQueryUsesConfiguredPostWithoutBody(t *testing.T) {
	spec := fixtureXACSpec()
	var requests atomic.Int32
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		verifyXACFixtureHeaders(t, r)
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || len(body) != 0 || r.Header.Get("jobId") != "remote-id" ||
			r.Header.Get("appKey") != "fixture-query" {
			t.Error("default detail request must use POST without a body")
		}
		fmt.Fprint(w, `{"data":{"attributes":{"status":"1"}}}`)
	}))
	defer fixture.Close()
	cfg := fixtureXACConfig(fixture.URL + "/runtime")
	cfg.Method = ""
	reg, err := NewXACProvider("qa", cfg, fixture.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithXACProvider(reg)
	got, err := p.queryXAC(t.Context(), spec.App, p.XACBinding(spec.App), "trusted-account", "remote-id", spec)
	if err != nil || got.Outcome != CSBStackWaiting || got.ID != "remote-id" || requests.Load() != 1 {
		t.Fatalf("wrong default query result: %+v %v", got, err)
	}
}

func TestXACProviderHTTPSConfirmsOnlyStoredAttempt(t *testing.T) {
	const attempt = "8f2345706d94419a80339b6925d6f1a3"
	spec := fixtureXACSpec()
	var writes, reads atomic.Int32
	var queryReply atomic.Value
	queryReply.Store("")
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifyXACFixtureHeaders(t, r)
		switch r.Header.Get("appKey") {
		case "fixture-validate":
			if r.Header.Get(xacRequestIDHeader) != "" {
				t.Error("validation leaked request correlation")
			}
			fmt.Fprint(w, `{"data":{"attributes":{"is_legal":true}}}`)
		case "fixture-create":
			writes.Add(1)
			if r.Header.Get(xacRequestIDHeader) != attempt {
				t.Error("modifying request omitted its assigned attempt")
			}
			writeXACFixtureReply(t, w, "disconnect")
		case "fixture-query":
			reads.Add(1)
			body, _ := io.ReadAll(r.Body)
			if r.Header.Get(xacRequestIDHeader) != "" || strings.Contains(string(body), attempt) ||
				strings.Contains(r.URL.String(), attempt) || r.Method != http.MethodGet || len(body) != 0 ||
				r.Header.Get("jobId") != "lost-response-id" {
				t.Error("recovery query sent the value it needs to verify or lost the bound job")
			}
			fmt.Fprint(w, queryReply.Load().(string))
		default:
			t.Error("unexpected upstream operation")
		}
	}))
	defer fixture.Close()
	reg, err := NewXACProvider("qa", fixtureXACConfig(fixture.URL+"/runtime"), fixture.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithXACProvider(reg)
	binding := p.XACBinding(spec.App)
	allow := func(context.Context) (bool, error) { return true, nil }
	for _, attempts := range [][]string{{"forged"}, {attempt, attempt}, {strings.Repeat("G", 32)}} {
		got, err := p.submitXAC(t.Context(), spec.App, binding, "trusted-account", spec, allow, attempts...)
		if !errors.Is(err, errXACTarget) || got.Outcome != CSBStackNotSent || writes.Load() != 0 {
			t.Fatalf("invalid attempt reached upstream: %+v %v", got, err)
		}
	}
	got, err := p.submitXAC(t.Context(), spec.App, binding, "trusted-account", spec, allow, attempt)
	if err != nil || got.Outcome != CSBStackUnknown || writes.Load() != 1 {
		t.Fatalf("expected one unacknowledged submission: %+v %v", got, err)
	}
	for _, tc := range []struct {
		name, row, outer string
		want             bool
	}{
		{"stored correlation", `"request_id":"` + attempt + `"`, "", true},
		{"equivalent field", `"liveops_request_id":"` + attempt + `"`, "", true},
		{"legacy response", `"status":"1"`, "", false},
		{"mismatch", `"request_id":"4f2345706d94419a80339b6925d6f1a3"`, "", false},
		{"outside attributes only", `"status":"1"`, `"request_id":"` + attempt + `",`, false},
		{"conflicting aliases", `"request_id":"` + attempt + `","liveops_request_id":"other"`, "", false},
		{"conflicting outer value", `"request_id":"` + attempt + `"`, `"request_id":"other",`, false},
		{"foreign environment", `"request_id":"` + attempt + `","env":"other"`, "", false},
		{"business refusal", `"request_id":"` + attempt + `"`, `"code":403,`, false},
		{"contradictory outer job", `"request_id":"` + attempt + `"`, `"jobId":"other",`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queryReply.Store(`{` + tc.outer + `"data":{"data":{"attributes":{"job_id":"lost-response-id","stack_name":"fixture-stack",` + tc.row + `}}}}`)
			confirmed, err := p.confirmXACRequest(t.Context(), spec.App, binding, "trusted-account", "lost-response-id", attempt, spec)
			if err != nil || confirmed != tc.want {
				t.Fatalf("got confirmation %t %v, want %t", confirmed, err, tc.want)
			}
		})
	}
	for _, attrs := range []string{
		`"job_id":"lost-response-id"`,
		`"stack_name":"fixture-stack"`,
		`"id":"lost-response-id","stackName":"fixture-stack"`,
	} {
		queryReply.Store(`{"data":{"attributes":{"request_id":"` + attempt + `",` + attrs + `}}}`)
		if confirmed, err := p.confirmXACRequest(t.Context(), spec.App, binding, "trusted-account", "lost-response-id", attempt, spec); confirmed || err != nil {
			t.Fatalf("missing original attribute was accepted: %t %v", confirmed, err)
		}
	}
	if writes.Load() != 1 || reads.Load() != 13 {
		t.Fatalf("write count %d, read count %d", writes.Load(), reads.Load())
	}
}
