package legacyappmodel

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCSBStackJobContextAndExactWire(t *testing.T) {
	const actor = "fixture-actor"
	const app = "fixture-app"
	const enterprise = "fixture-enterprise"
	const jsonBody = "{\n  \"说明\":\"节点\", \"metadata\":{\"name\":\"fixture-stack\",\"owner\":\"[userid]\",\"appid\":\"[appid]\",\"enterpriseId\":\"[enterpriseId]\"},\n  \"labels\":[\"[userid]\",\"[appid]\"],\"input\":\"$${fixture}\"\n}\n"
	const yamlBody = "# 节点资源\nmetadata:\n  name: fixture-stack\n  owner: '[userid]'\n  appid: '[appid]'\n  enterpriseId: '[enterpriseId]'\ninput: '$${fixture}'\n"
	for _, tc := range []struct{ format, source, contentType string }{
		{"json", jsonBody, "application/json"},
		{"yaml", yamlBody, "application/x-yaml"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			// A context placeholder supplied inside a later input value is
			// literal, exactly as in the released task-creation sequence.
			rendered := strings.NewReplacer("[userid]", actor, "[appid]", app, "[enterpriseId]", enterprise).Replace(tc.source)
			rendered = strings.ReplaceAll(rendered, "$${fixture}", "输入[userid]")
			var creates, checks atomic.Int32
			remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || r.Header.Get("appid") != app || r.Header.Get("userid") != actor {
					t.Error("unexpected request identity")
				}
				switch r.Header.Get("appKey") {
				case "create":
					creates.Add(1)
					if string(raw) != rendered || r.Header.Get("Content-Type") != tc.contentType {
						t.Error("wire representation was not the approved SHA bytes")
					}
					_, _ = io.WriteString(w, `{"data":{"id":"accepted-stack"}}`)
				case "detail":
					checks.Add(1)
					if string(raw) != "{}" || r.Header.Get("id") != "accepted-stack" {
						t.Error("detail did not use the accepted ID")
					}
					_, _ = io.WriteString(w, `{"metadata":{"id":"accepted-stack","appId":"fixture-app","name":"fixture-stack","status":"SUCCESS"}}`)
				default:
					t.Error("unapproved operation was sent")
				}
			}))
			defer remote.Close()
			cfg := CSBStackProviderConfig{Endpoint: remote.URL, LocalApp: app, CreateKey: "create", QueryKey: "detail",
				JobEnterprise: enterprise, Targets: []CSBStackTarget{{StackName: "fixture-stack", BodyFormat: tc.format,
					TemplateSHA256: csbStackHash(tc.source), RenderedSHA256: []string{csbStackHash(rendered)}}}}
			registered, err := NewCSBStackProvider("env", cfg, remote.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			provider := (*Provider)(nil).WithCSBStackProvider(registered)
			binding := provider.CSBStackBinding(app)
			in := CSBStackInput{BodyFormat: tc.format, DeployBody: tc.source, Inputs: []CSBStackParameter{{Key: "fixture", Value: "输入[userid]"}}}
			if _, err := provider.PrepareCSBStack(app, binding, in); err == nil || !strings.Contains(err.Error(), "[userid]") {
				t.Fatal("missing trusted actor was accepted")
			}
			for _, who := range []string{"other-actor", "fixture-actor\n", "-fixture-actor"} {
				if outcome, err := provider.SubmitCSBStack(t.Context(), app, binding, who, in, nil); err == nil || outcome.Outcome != CSBStackNotSent {
					t.Fatal("unapproved actor reached submission preparation")
				}
			}
			if creates.Load() != 0 || checks.Load() != 0 {
				t.Fatal("unapproved context contacted the provider")
			}
			if stack, err := provider.PrepareCSBStackForActor(app, binding, actor, in); err != nil || stack != "fixture-stack" {
				t.Fatal("approved trusted context could not prepare", err)
			}
			accepted, err := provider.SubmitCSBStack(t.Context(), app, binding, actor, in, nil)
			if err != nil || accepted.Outcome != CSBStackAccepted {
				t.Fatal("approved context was not accepted", err)
			}
			got, err := provider.CheckCSBStack(t.Context(), app, binding, actor, accepted.ID, in)
			if err != nil || got.Outcome != CSBStackSucceeded || creates.Load() != 1 || checks.Load() != 1 {
				t.Fatal("approved receipt could not be checked", err)
			}
			cfg.JobEnterprise = "different-enterprise"
			other, err := NewCSBStackProvider("env", cfg, remote.Client().Transport)
			if err != nil || other.scope == binding {
				t.Fatal("changing the original job enterprise preserved its binding", err)
			}
		})
	}
}

func TestCSBStackContextPreflightKeepsDeclaredStructure(t *testing.T) {
	const app = "fixture-app"
	const actor = "fixture-actor"
	minimum, maximum := int64(1), int64(5)
	for _, tc := range []struct {
		name, format, body, slot string
		allowed                  bool
	}{
		{"trusted values", "json", `{"metadata":{"name":"fixture-stack","userid":"[userid]","appid":"[appid]","enterpriseId":"[enterpriseId]"},"spec":{"size":$${limit}}}`, "/spec/size", true},
		{"changed object key", "json", `{"metadata":{"name":"fixture-stack"},"spec":{"[userid]":"owner","size":$${limit}}}`, "/spec/size", false},
		{"changed YAML node kind", "yaml", "metadata:\n  name: fixture-stack\n  uid: [userid]\nspec:\n  size: $${limit}\n", "/spec/size", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := CSBStackProviderConfig{Endpoint: "https://example.invalid/registered", LocalApp: app, CreateKey: "create", QueryKey: "detail",
				JobEnterprise: "registered-job-enterprise", Targets: []CSBStackTarget{{StackName: "fixture-stack", BodyFormat: tc.format,
					TemplateSHA256: csbStackHash(tc.body), Parameters: []CSBStackParameterRule{
						{Key: "limit", Pointer: tc.slot, Kind: "integer", Min: &minimum, Max: &maximum},
					}}}}
			registered, err := NewCSBStackProvider("env", cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			provider := (*Provider)(nil).WithCSBStackProvider(registered)
			binding := provider.CSBStackBinding(app)
			in := CSBStackInput{BodyFormat: tc.format, DeployBody: tc.body, Inputs: []CSBStackParameter{{Key: "limit", Value: "${predecessor.result}"}}}
			_, err = provider.ValidateCSBStackTemplateForActor(app, binding, actor, in)
			if (err == nil) != tc.allowed {
				t.Fatal("preflight did not preserve the registered structure", err)
			}
			if !tc.allowed {
				return
			}
			if _, err := provider.PrepareCSBStackForActor(app, binding, actor, in); err == nil {
				t.Fatal("unresolved predecessor value passed final validation")
			}
			in.Inputs[0].Value = "3"
			_, sent, err := provider.renderCSBStack(app, binding, actor, in)
			if err != nil || !json.Valid([]byte(sent)) || !strings.Contains(sent, `"size":3`) {
				t.Fatal("resolved value could not pass the fixed rule", err)
			}
			cfg.JobEnterprise = ""
			cfg.ProviderApp = "iam-project"
			cfg.IAM = &RuntimeGlobalParameterIAMConfig{TokenKey: "iam", Enterprise: "iam-enterprise", Account: "principal", Secret: "fixture"}
			noEnterprise, err := NewCSBStackProvider("env", cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			provider = provider.WithCSBStackProvider(noEnterprise)
			if _, err := provider.ValidateCSBStackTemplateForActor(app, provider.CSBStackBinding(app), actor, in); err == nil ||
				!strings.Contains(err.Error(), "jobEnterprise") {
				t.Fatal("IAM enterprise was wrongly used to shadow the original job enterprise")
			}
		})
	}
}
