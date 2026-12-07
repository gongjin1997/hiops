package legacyappmodel

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCSBStackDynamicTLS(t *testing.T) {
	const jsonSource = `{"metadata":{"name":"stack"},"spec":{"replicas":$${count},"toggle":$${enabled},"traffic":"$${mode}","fixed":{"a":1}}}`
	const yamlSource = "metadata:\n  name: stack\nspec:\n  - replicas: $${count}\n    toggle: $${enabled}\n    traffic: '$${mode}'\n  - fixed: true\n"
	const quotedNumbers = `{"metadata":{"name":"stack"},"spec":{"replicas":"$${count}","toggle":$${enabled},"traffic":"$${mode}","fixed":{"a":1}}}`
	const wrongSlot = `{"metadata":{"name":"stack"},"spec":{"replicas":1,"toggle":$${enabled},"traffic":"$${mode}","fixed":{"a":$${count}}}}`
	const duplicateKey = `{"metadata":{"name":"stack"},"spec":{"replicas":$${count},"replicas":1,"toggle":$${enabled},"traffic":"$${mode}"}}`
	const yamlAlias = "metadata:\n  name: stack\nspec:\n  - replicas: &linked $${count}\n    toggle: $${enabled}\n    traffic: '$${mode}'\n  - fixed: *linked\n"
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.Header.Get("appid") != "fixture-app" ||
			r.Header.Get("userid") != "local-actor" || r.Header.Get("appKey") != "write" {
			t.Error("wrong bound dynamic request")
		}
		want := strings.NewReplacer("$${count}", "37", "$${enabled}", "false", "$${mode}", "Canary_2")
		if r.Header.Get("Content-Type") == "application/x-yaml" {
			if string(body) != want.Replace(yamlSource) {
				t.Error("YAML wire bytes are not original replacement")
			}
		} else if r.Header.Get("Content-Type") != "application/json" || string(body) != want.Replace(jsonSource) {
			t.Error("JSON wire bytes are not original replacement")
		}
		_, _ = io.WriteString(w, `{"data":{"id":"fixture-dynamic"}}`)
	}))
	defer server.Close()
	minimum, maximum := int64(1), int64(70)
	rules := func(root string) []CSBStackParameterRule {
		return []CSBStackParameterRule{
			{Key: "count", Pointer: root + "/replicas", Kind: "integer", Min: &minimum, Max: &maximum},
			{Key: "enabled", Pointer: root + "/toggle", Kind: "boolean"},
			{Key: "mode", Pointer: root + "/traffic", Kind: "enum", Values: []string{"Canary_2", "Stable"}},
		}
	}
	target := func(format, body, root string) CSBStackTarget {
		return CSBStackTarget{StackName: "stack", BodyFormat: format, TemplateSHA256: csbStackHash(body), Parameters: rules(root)}
	}
	config := CSBStackProviderConfig{Endpoint: server.URL, LocalApp: "fixture-app", CreateKey: "write", QueryKey: "read",
		Targets: []CSBStackTarget{target("json", jsonSource, "/spec"), target("yaml", yamlSource, "/spec/0"),
			target("json", quotedNumbers, "/spec"), target("json", wrongSlot, "/spec"), target("json", duplicateKey, "/spec"),
			target("yaml", yamlAlias, "/spec/0")},
	}
	reg, err := NewCSBStackProvider("fixture-env", config, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithCSBStackProvider(reg)
	binding := p.CSBStackBinding("fixture-app")
	params := func(count, toggle, mode string) []CSBStackParameter {
		return []CSBStackParameter{{Key: "count", Value: count}, {Key: "enabled", Value: toggle}, {Key: "mode", Value: mode}}
	}
	tests := []struct {
		name, app, format, body string
		inputs                  []CSBStackParameter
		want                    CSBStackOutcome
	}{
		{"fresh arbitrary integer in range", "fixture-app", "json", jsonSource, params("37", "false", "Canary_2"), CSBStackAccepted},
		{"YAML array pointer", "fixture-app", "yaml", yamlSource, params("37", "false", "Canary_2"), CSBStackAccepted},
		{"above range", "fixture-app", "json", jsonSource, params("71", "false", "Canary_2"), CSBStackNotSent},
		{"float", "fixture-app", "json", jsonSource, params("37.0", "false", "Canary_2"), CSBStackNotSent},
		{"integer coerced into string", "fixture-app", "json", quotedNumbers, params("37", "false", "Canary_2"), CSBStackNotSent},
		{"unapproved boolean spelling", "fixture-app", "json", jsonSource, params("37", "True", "Canary_2"), CSBStackNotSent},
		{"unapproved enum", "fixture-app", "json", jsonSource, params("37", "true", "unexpected"), CSBStackNotSent},
		{"wrong slot", "fixture-app", "json", wrongSlot, params("37", "false", "Canary_2"), CSBStackNotSent},
		{"duplicate object key", "fixture-app", "json", duplicateKey, params("37", "false", "Canary_2"), CSBStackNotSent},
		{"injected YAML structure", "fixture-app", "yaml", yamlSource, params("37\n    injected: true", "false", "Canary_2"), CSBStackNotSent},
		{"ambiguous YAML alias", "fixture-app", "yaml", yamlAlias, params("37", "false", "Canary_2"), CSBStackNotSent},
		{"unregistered input", "fixture-app", "json", jsonSource, append(params("37", "false", "Canary_2"), CSBStackParameter{Key: "extra", Value: "1"}), CSBStackNotSent},
		{"foreign app", "another-app", "json", jsonSource, params("37", "false", "Canary_2"), CSBStackNotSent},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := CSBStackInput{BodyFormat: test.format, DeployBody: test.body, Inputs: test.inputs}
			actual, _ := p.SubmitCSBStack(t.Context(), test.app, binding, "local-actor", in, nil)
			if actual.Outcome != test.want {
				t.Fatalf("got %s want %s", actual.Outcome, test.want)
			}
		})
	}
	if calls.Load() != 2 {
		t.Fatal("unexpected TLS requests")
	}
	for _, pointer := range []string{"/metadata/name", "/spec/resources/0/ownerId", "/spec/endpointURL", "/spec/command", "/spec/~2"} {
		t.Run(fmt.Sprintf("deny %s", pointer), func(t *testing.T) {
			copy := config
			copy.Targets = []CSBStackTarget{target("json", jsonSource, "/spec")}
			copy.Targets[0].Parameters[0].Pointer = pointer
			if _, err := NewCSBStackProvider("fixture-env", copy, nil); err == nil {
				t.Fatal("reserved or malformed dynamic pointer accepted")
			}
		})
	}
}
