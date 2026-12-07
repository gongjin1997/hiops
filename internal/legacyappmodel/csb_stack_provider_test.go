package legacyappmodel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCSBStackTLSContract(t *testing.T) {
	const (
		app      = "local-fixture"
		actor    = "original-actor"
		id       = "external-job-1"
		source   = `{"metadata":{"name":"fixture-stack"},"scope":"$${region}"}`
		rendered = `{"metadata":{"name":"fixture-stack"},"scope":"批准"}`
		yamlBody = "metadata:\n  name: fixture-stack\nversion: v1\n"
	)
	var creates, reads, iams atomic.Int32
	var mode atomic.Value
	mode.Store("ok")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/gateway" || r.URL.RawQuery != "" || r.Header.Get("Idempotency-Key") != "" {
			t.Error("unexpected authorized gateway operation")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error("could not read request")
			return
		}
		selected := mode.Load().(string)
		switch r.Header.Get("appKey") {
		case "registered-iam":
			iams.Add(1)
			if r.Header.Get("appid") != "iam-fixture" || r.Header.Get("userid") != "createService" ||
				r.Header.Get("authorization") != "" || r.Header.Get("Content-Type") != "application/json" {
				t.Error("wrong IAM scope")
			}
			parsed, _ := decodeESImportObject(body)
			data, _ := parsed["data"].(map[string]any)
			attributes, _ := data["attributes"].(map[string]any)
			attr := document(attributes)
			if data["type"] != "JWT-Token" || attr.string("project") != "iam-fixture" ||
				attr.string("method") != "CREATE" || attr.string("enterprise") != "fixture-tenant" ||
				attr.string("account") != "fixture-account" || attr.string("secret") != "fixture-secret" {
				t.Error("wrong IAM request body")
			}
			if selected == "bad-iam" {
				_, _ = io.WriteString(w, `{"access_token":null}`)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"fixture-token"}`)
			return
		case "registered-create", "registered-query":
			if r.Header.Get("appid") != app || r.Header.Get("userid") != actor || r.Header.Get("authorization") != "fixture-token" {
				t.Error("wrong operation identity")
			}
		default:
			t.Error("unknown operation key")
			return
		}
		if r.Header.Get("appKey") == "registered-create" {
			creates.Add(1)
			expect, contentType := rendered, "application/json"
			if selected == "yaml" {
				expect, contentType = yamlBody, "application/x-yaml"
			}
			if string(body) != expect || r.Header.Get("Content-Type") != contentType || r.Header.Get("id") != "" {
				t.Error("create did not use approved raw bytes and Content-Type")
			}
			switch selected {
			case "drop":
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error("could not drop connection")
					return
				}
				_ = conn.Close()
			case "reject":
				w.WriteHeader(http.StatusUnprocessableEntity)
			case "redirect":
				http.Redirect(w, r, "/unregistered", http.StatusTemporaryRedirect)
			case "ambiguous-create":
				_, _ = io.WriteString(w, `{"data":{"id":"external-job-1","appid":"foreign"}}`)
			case "invalid-create":
				_, _ = io.WriteString(w, `{"id":"external-job-1"}`)
			default:
				_, _ = io.WriteString(w, `{"data":{"id":"external-job-1","appid":"local-fixture","stackName":"fixture-stack"}}`)
			}
			return
		}
		reads.Add(1)
		if string(body) != "{}" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("id") != id {
			t.Error("query did not use original receipt ID header")
		}
		switch selected {
		case "minimal":
			_, _ = io.WriteString(w, `{"metadata":{"status":"SUCCESS"}}`)
		case "foreign":
			_, _ = io.WriteString(w, `{"metadata":{"status":"SUCCESS","id":"external-job-1","appid":"foreign","name":"fixture-stack"}}`)
		case "mismatch":
			_, _ = io.WriteString(w, `{"metadata":{"status":"SUCCESS","id":"external-job-1","appid":"local-fixture","name":"fixture-stack"},"stackName":"other"}`)
		case "many":
			_, _ = io.WriteString(w, `{"metadata":{"status":"SUCCESS","id":"external-job-1","appid":"local-fixture","name":"fixture-stack"},"list":[{"id":"external-job-1"},{"id":"external-job-1"}]}`)
		case "query-reject":
			w.WriteHeader(http.StatusForbidden)
		case "duplicate":
			_, _ = io.WriteString(w, `{"metadata":{"status":"SUCCESS","status":"FAILED","id":"external-job-1","appid":"local-fixture","name":"fixture-stack"}}`)
		default:
			_, _ = fmt.Fprintf(w, `{"metadata":{"status":%q,"id":"external-job-1","appid":"local-fixture","name":"fixture-stack"},"success":{"vm":{"attribute.dot":"old","missing":"old"},"network":{"value":{"ok":true}},"private-result":{"errorInfo":"redact me"}},"imported":{"vm":{"attribute.dot":[false,2]}}}`, selected)
		}
	}))
	defer server.Close()
	out := []CSBStackOutput{{Key: "alias", Value: "vm.attribute.dot"}, {Key: "missing", Value: "vm.missing"}, {Key: "typed", Value: "network.value"}}
	cfg := CSBStackProviderConfig{
		Endpoint: server.URL + "/gateway", Method: "GET", LocalApp: app, ProviderApp: "iam-fixture", CreateKey: "registered-create", QueryKey: "registered-query",
		IAM: &RuntimeGlobalParameterIAMConfig{TokenKey: "registered-iam", Enterprise: "fixture-tenant", Account: "fixture-account", Secret: "fixture-secret"},
		Targets: []CSBStackTarget{
			{StackName: "fixture-stack", BodyFormat: "json", TemplateSHA256: csbStackHash(source), RenderedSHA256: []string{csbStackHash(rendered)}, Outputs: out},
			{StackName: "fixture-stack", BodyFormat: "yaml", TemplateSHA256: csbStackHash(yamlBody)},
		},
	}
	reg, err := NewCSBStackProvider("fixture-environment", cfg, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithCSBStackProvider(reg)
	binding := p.CSBStackBinding(app)
	in := CSBStackInput{BodyFormat: "JSON", DeployBody: source, Inputs: []CSBStackParameter{{Key: "region", Value: "批准"}}, Outputs: out}
	yaml := CSBStackInput{BodyFormat: "YAML", DeployBody: yamlBody}
	if name, err := p.ValidateCSBStackTemplate(app, binding, in); err != nil || name != "fixture-stack" {
		t.Fatal("source rejected")
	}
	unapproved := in
	unapproved.Inputs = []CSBStackParameter{{Key: "region", Value: "unregistered-resource"}}
	if _, err := p.ValidateCSBStackTemplate(app, binding, unapproved); err != nil {
		t.Fatal("source preflight tried to select runtime input")
	}
	if _, err := p.PrepareCSBStack(app, binding, unapproved); err == nil {
		t.Fatal("unapproved scope was accepted")
	}
	for _, test := range []struct {
		mode                string
		app, binding, actor string
		input               CSBStackInput
		guard               func(context.Context) (bool, error)
		outcome             CSBStackOutcome
	}{
		{"ok", "foreign", binding, actor, in, nil, CSBStackNotSent},
		{"ok", app, binding + "invalid", actor, in, nil, CSBStackNotSent},
		{"ok", app, binding, "actor\nforged", in, nil, CSBStackNotSent},
		{"ok", app, binding, actor, unapproved, nil, CSBStackNotSent},
		{"bad-iam", app, binding, actor, in, nil, CSBStackNotSent},
		{"ok", app, binding, actor, in, func(context.Context) (bool, error) { return false, nil }, CSBStackNotSent},
		{"ok", app, binding, actor, in, nil, CSBStackAccepted},
		{"yaml", app, binding, actor, yaml, nil, CSBStackAccepted},
		{"drop", app, binding, actor, in, nil, CSBStackUnknown},
		{"reject", app, binding, actor, in, nil, CSBStackRejected},
		{"redirect", app, binding, actor, in, nil, CSBStackUnknown},
		{"invalid-create", app, binding, actor, in, nil, CSBStackUnknown},
		{"ambiguous-create", app, binding, actor, in, nil, CSBStackUnknown},
	} {
		mode.Store(test.mode)
		got, _ := p.SubmitCSBStack(t.Context(), test.app, test.binding, test.actor, test.input, test.guard)
		if got.Outcome != test.outcome || got.Outcome == CSBStackAccepted && got.ID != id || got.Outcome != CSBStackAccepted && got.ID != "" {
			t.Fatalf("create %s: got %v, want %v", test.mode, got.Outcome, test.outcome)
		}
	}
	if creates.Load() != 7 || reads.Load() != 0 || iams.Load() != 9 {
		t.Fatal("unexpected create, query or IAM count")
	}
	if got, _ := p.CheckCSBStack(t.Context(), app, binding, actor, "", in); got.Outcome != CSBStackNotSent {
		t.Fatal("query without durable ID")
	}
	for _, test := range []struct {
		status   string
		outcome  CSBStackOutcome
		terminal bool
	}{
		{"minimal", CSBStackUnknown, false}, {"foreign", CSBStackUnknown, false}, {"mismatch", CSBStackUnknown, false},
		{"many", CSBStackUnknown, false}, {"duplicate", CSBStackUnknown, false}, {"query-reject", CSBStackRejected, false},
		{"BUILDING", CSBStackWaiting, false}, {"UPDATING", CSBStackWaiting, false}, {"INIT", CSBStackWaiting, false},
		{"RUNNING", CSBStackWaiting, false}, {"DELETING", CSBStackWaiting, false}, {"DELETE_FAIL", CSBStackFailed, false},
		{"CANCELED", CSBStackFailed, true}, {"FAILED", CSBStackFailed, true}, {"DELETED", CSBStackFailed, true},
		{"success", CSBStackUnknown, false}, {"SUCCESS", CSBStackSucceeded, true},
	} {
		mode.Store(test.status)
		got, err := p.CheckCSBStack(t.Context(), app, binding, actor, id, in)
		if err != nil || got.Outcome != test.outcome || got.Terminal != test.terminal {
			t.Fatalf("query %s: got %v terminal %t, want %v terminal %t", test.status, got.Outcome, got.Terminal, test.outcome, test.terminal)
		}
		if got.Outcome == CSBStackSucceeded {
			actual, _ := json.Marshal(got.Outputs)
			if string(actual) != `{"alias":[false,2],"missing":null,"typed":{"ok":true}}` || got.ResourceCounts["success"] != 2 || got.ResourceCounts["imported"] != 1 {
				t.Fatal("wrong typed output or overlay")
			}
		}
	}
	cfg.QueryScope = "id"
	idOnly, err := NewCSBStackProvider("fixture-environment", cfg, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	idProvider := p.WithCSBStackProvider(idOnly)
	mode.Store("minimal")
	got, err := idProvider.CheckCSBStack(t.Context(), app, idProvider.CSBStackBinding(app), actor, id, in)
	if err != nil || got.Outcome != CSBStackSucceeded {
		t.Fatal("registered ID-only compatibility was not applied")
	}
	mode.Store("foreign")
	got, err = idProvider.CheckCSBStack(t.Context(), app, idProvider.CSBStackBinding(app), actor, id, in)
	if err != nil || got.Outcome != CSBStackUnknown {
		t.Fatal("foreign identity overrode compatibility")
	}
	if creates.Load() != 7 || reads.Load() != 19 {
		t.Fatal("readback repeated a write")
	}
}

func TestCSBStackDuplicateOwnership(t *testing.T) {
	const body = `{"metadata":{"name":"fixture-stack"}}`
	first := CSBStackProviderConfig{Endpoint: "https://EXAMPLE.invalid/gateway", LocalApp: "fixture-app", CreateKey: "create", QueryKey: "read",
		Targets: []CSBStackTarget{{StackName: "fixture-stack", BodyFormat: "json", TemplateSHA256: csbStackHash(body)}}}
	second := first
	second.Endpoint = "https://example.invalid:443/gateway"
	check := func(valid bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]CSBStackProviderConfig{"environment1": first, "environment2": second})
		_, err := DecodeCSBStackProviders(string(raw))
		if (err == nil) != valid {
			t.Fatal("configuration write scope differs from its actual owner")
		}
	}
	check(false)
	second.LocalApp = "another-app"
	check(true)
	second.LocalApp = first.LocalApp
	second.Endpoint = "https://different.invalid/gateway"
	check(true)
	second.Endpoint = "http://different.invalid/gateway"
	check(false)

	p, err := NewCSBStackProvider("environment1", first, nil)
	if err != nil {
		t.Fatal(err)
	}
	provider := (*Provider)(nil).WithCSBStackProvider(p)
	changed := CSBStackInput{BodyFormat: "json", DeployBody: strings.Replace(body, "fixture-stack", "other", 1)}
	if _, err := provider.PrepareCSBStack(first.LocalApp, provider.CSBStackBinding(first.LocalApp), changed); err == nil {
		t.Fatal("unregistered template changed target")
	}
}

func TestCSBStackReceiptScopeRetainsPhysicalOwner(t *testing.T) {
	cfg := CSBStackProviderConfig{
		Endpoint: "https://registered.invalid/gateway", LocalApp: "app-1", ProviderApp: "app-iam",
		CreateKey: "create", QueryKey: "query",
		IAM:     &RuntimeGlobalParameterIAMConfig{TokenKey: "token", Enterprise: "tenant", Account: "actor", Secret: "original"},
		Targets: []CSBStackTarget{{StackName: "stack", BodyFormat: "json", TemplateSHA256: csbStackHash("first")}},
	}
	makeProvider := func(env string) *Provider {
		reg, err := NewCSBStackProvider(env, cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		return (*Provider)(nil).WithCSBStackProvider(reg)
	}
	first := makeProvider("env-1")
	cfg.IAM.Account, cfg.IAM.Secret = "new-account", "new-secret"
	cfg.QueryScope, cfg.QueryKey = "id", "new-query"
	cfg.Targets[0].TemplateSHA256 = csbStackHash("second")
	next := makeProvider("env-2")
	if first.CSBStackReceiptScope(cfg.LocalApp) != next.CSBStackReceiptScope(cfg.LocalApp) ||
		first.CSBStackBinding(cfg.LocalApp) == next.CSBStackBinding(cfg.LocalApp) {
		t.Fatal("changed approval, query or credential rebound the remote ID namespace")
	}
	cfg.IAM.Enterprise = "different-owner"
	if next.CSBStackReceiptScope(cfg.LocalApp) == makeProvider("env-2").CSBStackReceiptScope(cfg.LocalApp) {
		t.Fatal("different authenticated tenants shared a receipt namespace")
	}
}
