package configcenter_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

func assertItemWriteContracts(t *testing.T, specs []httpx.RouteSpec, doc openapi.Document) {
	t.Helper()
	const path = "/environments/{project}/config-center/items"
	match := func(s httpx.RouteSpec) bool {
		return s.Method == "POST" && s.Pattern == path || s.Method == "PUT" && s.Pattern == path+"/{id}"
	}
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, match); len(issues) > 0 {
		t.Fatal(issues)
	}
	type obj = map[string]any
	ref := func(body any) any {
		return body.(obj)["content"].(obj)["application/json"].(obj)["schema"].(obj)["$ref"]
	}
	count := 0
	for _, s := range specs {
		if !match(s) {
			continue
		}
		count++
		if s.Permission != "config.item:write" || s.Scope != httpx.ScopeEnvironment || s.EnvParam != "project" || s.Idempotent || s.Request == nil || s.Response == nil {
			t.Fatalf("%s registration", s.Method)
		}
		op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(obj)
		id, request, success := "postEnvironmentsProjectConfigCenterItems", "ConfigItemCreateRequest", "201"
		if s.Method == "PUT" {
			id, request, success = "putEnvironmentsProjectConfigCenterItemsId", "ConfigItemUpdateRequest", "200"
		}
		rb := op["requestBody"].(obj)
		if op["operationId"] != id || rb["required"] != true || ref(rb) != "#/components/schemas/"+request {
			t.Fatalf("%s operation or body", s.Method)
		}
		responses := op["responses"].(obj)
		if ref(responses[success]) != "#/components/schemas/ConfigItemWriteResponse" {
			t.Fatal("write response reference")
		}
		for code := range responses {
			if strings.HasPrefix(code, "2") && code != success {
				t.Fatalf("unexpected success code %s", code)
			}
		}
		for _, code := range []string{"400", "403", "404", "409", "422"} {
			if ref(responses[code]) != "#/components/schemas/ErrorEnvelope" {
				t.Fatalf("response %s", code)
			}
		}
		model := doc.Components.Schemas[request].(obj)
		attrs := model["properties"].(obj)
		if !reflect.DeepEqual(model["required"], []any{"key"}) || len(attrs) != 8 || model["additionalProperties"] != false {
			t.Fatal("request fields")
		}
		for _, key := range []string{"labelId", "key", "name", "type", "value", "secretValue", "sensitive", "description"} {
			p := attrs[key].(obj)
			title, _ := p["title"].(string)
			if !strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				t.Fatalf("%s title", key)
			}
			if key != "sensitive" && p["not"].(obj)["type"] != "string" {
				t.Fatalf("%s character check must apply only to strings", key)
			}
			if key == "key" {
				if p["type"] != "string" || p["minLength"] != float64(1) || p["pattern"] != `\S` {
					t.Fatal("key contract")
				}
				continue
			}
			typ := "string"
			if key == "sensitive" {
				typ = "boolean"
			}
			desc, _ := p["description"].(string)
			if !reflect.DeepEqual(p["type"], []any{typ, "null"}) || !strings.Contains(desc, "null") {
				t.Fatalf("%s nullable type and description", key)
			}
		}
		for field, limit := range map[string]int{"key": 256, "name": 256, "labelId": 128} {
			variants := attrs[field].(obj)["anyOf"].([]any)
			padded := regexp.MustCompile(variants[1].(obj)["pattern"].(string))
			bound := strings.Repeat("界", limit)
			if variants[0].(obj)["maxLength"] != float64(limit) || !padded.MatchString(" "+bound+" ") || padded.MatchString(" "+bound+"x ") {
				t.Fatalf("%s trimmed character limit", field)
			}
		}
		if attrs["secretValue"].(obj)["writeOnly"] != true || attrs["type"].(obj)["pattern"] == nil || model["if"] == nil || model["then"] == nil || model["else"] == nil {
			t.Fatal("sensitive input rules")
		}
		flag, hasDefault := attrs["sensitive"].(obj)["default"]
		if hasDefault != (s.Method == "POST") || hasDefault && flag != false {
			t.Fatal("PUT must inherit sensitivity when omitted")
		}
	}
	if count != 2 {
		t.Fatal("missing configuration item writes")
	}
	result := doc.Components.Schemas["ConfigItemWriteResponse"].(obj)
	props := result["properties"].(obj)
	keys := []string{"id", "paramsId", "confId", "labelId", "key", "name", "type", "sensitive", "description", "appId", "updatedBy", "updatedAt", "value", "hasValue"}
	required := result["required"].([]any)
	if len(props) != len(keys) || len(required) != len(keys) || result["additionalProperties"] != false {
		t.Fatal("write response field set")
	}
	for _, key := range keys {
		p := props[key].(obj)
		typ := "string"
		if key == "sensitive" || key == "hasValue" {
			typ = "boolean"
		}
		title, _ := p["title"].(string)
		if p["type"] != typ || !slices.Contains(required, any(key)) || !strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
			t.Fatalf("response %s contract", key)
		}
	}
	if props["type"].(obj)["enum"] != nil || props["updatedAt"].(obj)["format"] != "date-time" || result["then"].(obj)["properties"].(obj)["value"].(obj)["const"] != "" {
		t.Fatal("legacy type, timestamp or redaction rule")
	}
}

func TestItemWriteContractsOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	// Compare the same JSON representation used by an HTTP client.
	raw, err := json.Marshal(doc)
	var decoded openapi.Document
	if err != nil || json.Unmarshal(raw, &decoded) != nil {
		t.Fatal("OpenAPI encoding")
	}
	assertItemWriteContracts(t, specs, decoded)
}

func TestItemWriteContractsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var doc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, 200, &doc)
	assertItemWriteContracts(t, h.Server.RegisteredAPIRoutes(), doc)
}
