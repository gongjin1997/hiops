package observe_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

func assertCheckContracts(t *testing.T, specs []httpx.RouteSpec, doc openapi.Document) {
	t.Helper()
	const base = "/environments/{environment}/checks"
	match := func(s httpx.RouteSpec) bool {
		return s.Method == "POST" && s.Pattern == base || s.Method == "PUT" && s.Pattern == base+"/{checkId}"
	}
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, match); len(issues) != 0 {
		t.Fatal(issues)
	}
	ref := func(content any) any {
		return content.(checkBody)["content"].(checkBody)["application/json"].(checkBody)["schema"].(checkBody)["$ref"]
	}
	count := 0
	for _, s := range specs {
		if !match(s) {
			continue
		}
		count++
		if s.Request == nil || s.Response == nil || s.Permission != "observe.check:write" || s.Scope != httpx.ScopeEnvironment || s.Idempotent {
			t.Fatal("route contract changed")
		}
		op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(checkBody)
		id, status := "postEnvironmentsEnvironmentChecks", "201"
		if s.Method == "PUT" {
			id, status = "putEnvironmentsEnvironmentChecksCheckId", "200"
		}
		body := op["requestBody"].(checkBody)
		const model = "#/components/schemas/CheckDefinition"
		if op["operationId"] != id || body["required"] != true || ref(body) != model {
			t.Fatal("operation ID or request schema")
		}
		responses := op["responses"].(checkBody)
		if ref(responses[status]) != model || ref(responses["422"]) != "#/components/schemas/ErrorEnvelope" || ref(responses["400"]) != "#/components/schemas/ErrorEnvelope" {
			t.Fatal("response contract")
		}
		for code := range responses {
			if strings.HasPrefix(code, "2") && code != status {
				t.Fatalf("unexpected success status %s", code)
			}
		}
	}
	if count != 2 {
		t.Fatalf("matched %d check writes", count)
	}
	if _, ok := doc.Paths[base+"/{checkId}"]["delete"].(checkBody)["requestBody"]; ok {
		t.Fatal("DELETE gained a body")
	}
	models := doc.Components.Schemas
	properties := func(name string) checkBody {
		schema := models[name].(checkBody)
		if schema["additionalProperties"] != false {
			t.Fatalf("%s is not strict", name)
		}
		props := schema["properties"].(checkBody)
		for field, p := range props {
			title, _ := p.(checkBody)["title"].(string)
			if !strings.ContainsFunc(title, func(ch rune) bool { return unicode.Is(unicode.Han, ch) }) {
				t.Fatalf("%s.%s needs a Chinese label", name, field)
			}
		}
		return props
	}
	d, c := properties("CheckDefinition"), properties("CheckConfig")
	if !reflect.DeepEqual(models["CheckDefinition"].(checkBody)["required"], []any{"name", "checkType"}) || d["name"].(checkBody)["maxLength"] != float64(128) || d["config"].(checkBody)["$ref"] != "#/components/schemas/CheckConfig" {
		t.Fatal("definition fields")
	}
	for _, key := range []string{"projectId", "consecutiveFailures", "lastVerdict", "lastRunAt", "createdBy", "createdAt", "updatedBy", "updatedAt"} {
		if d[key].(checkBody)["readOnly"] != true {
			t.Fatalf("server field %s", key)
		}
	}
	for name, values := range map[string][]any{"scopeType": {"periodic", "service", "stack"}, "checkType": {"http", "tcp", "process", "script"}, "executor": {"platform", "node"}, "status": {"active", "disabled", "pending_config"}} {
		if !reflect.DeepEqual(d[name].(checkBody)["enum"], values) {
			t.Fatalf("enum %s", name)
		}
	}
	for name, max := range map[string]int{"startupDelaySeconds": 3600, "attempts": 20, "intervalSeconds": 300, "timeoutSeconds": 120, "passThresholdPercent": 100, "periodSeconds": 86400, "alertAfterFailures": 100} {
		prop := d[name].(checkBody)
		if prop["minimum"] != float64(0) || prop["maximum"] != float64(max) {
			t.Fatalf("bounds %s", name)
		}
	}
	if c["port"].(checkBody)["maximum"] != float64(65535) || c["minInstances"].(checkBody)["maximum"] != float64(1000) || c["method"].(checkBody)["default"] != "GET" || c["scriptId"].(checkBody)["type"] != "string" {
		t.Fatal("type-specific configuration")
	}
	for _, field := range []string{"scriptName", "scriptType", "scriptDigest"} {
		if _, ok := c[field]; ok {
			t.Fatalf("unexpected script routing field %s", field)
		}
	}
	for _, field := range []string{"headers", "scriptArgs"} {
		if c[field].(checkBody)["additionalProperties"].(checkBody)["type"] != "string" {
			t.Fatalf("map type for %s", field)
		}
	}
}

func TestCheckWriteContractsOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	// Use client-side JSON number and array representations for both documents.
	raw, err := json.Marshal(doc)
	var normalized openapi.Document
	if err != nil || json.Unmarshal(raw, &normalized) != nil {
		t.Fatal("document encoding")
	}
	assertCheckContracts(t, specs, normalized)
}

func TestCheckWriteContractsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var doc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, 200, &doc)
	assertCheckContracts(t, h.Server.RegisteredAPIRoutes(), doc)
	checkWriteState(t, h)
}
