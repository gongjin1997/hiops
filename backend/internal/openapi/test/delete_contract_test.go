package openapi_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

type deleteInput struct {
	Revision int64  `json:"revision" label:"当前修订" desc:"仅删除当前修订" required:"true" minimum:"1"`
	Secret   string `json:"secret,omitempty" label:"确认密钥"`
	Code     string `json:"code,omitempty" label:"确认码" writeOnly:"true"`
}

func deleteSchema(t *testing.T, doc openapi.Document, path, method string) map[string]any {
	t.Helper()
	op, ok := doc.Paths[path][method].(map[string]any)
	if !ok {
		t.Fatalf("missing %s %s", method, path)
	}
	body, _ := op["requestBody"].(map[string]any)
	content, _ := body["content"].(map[string]any)
	jsonBody, _ := content["application/json"].(map[string]any)
	schema, _ := jsonBody["schema"].(map[string]any)
	if body["required"] != true || len(schema) == 0 {
		t.Fatalf("%s %s missing required JSON body", method, path)
	}
	return schema
}

func TestDeleteTypedBodyAndSharedRequest(t *testing.T) {
	const path = "/testing/{id}"
	specs := []httpx.RouteSpec{
		{Method: "DELETE", Pattern: path, OperationID: "removeTestEntry", Scope: httpx.ScopeEnvironment, Permission: "test:manage", Idempotent: true, Request: (*deleteInput)(nil), Summary: "删除测试项"},
		{Method: "POST", Pattern: path + "/probe", Request: deleteInput{}, Summary: "测试当前修订"},
	}
	before := openapi.Build(specs[1:])
	doc := openapi.Build(specs)
	if !reflect.DeepEqual(before.Paths[path+"/probe"], doc.Paths[path+"/probe"]) || !reflect.DeepEqual(before.Components.Schemas, doc.Components.Schemas) {
		t.Fatal("adding DELETE changed the existing POST or duplicated its request type")
	}
	op := doc.Paths[path]["delete"].(map[string]any)
	if op["operationId"] != "removeTestEntry" || op["x-hiops-scope"] != "environment" || !slices.Equal(op["x-hiops-permissions"].([]string), []string{"test:manage"}) || op["responses"].(map[string]any)["200"] == nil {
		t.Fatal("operation metadata changed")
	}
	if params := op["parameters"].([]map[string]any); len(params) != 2 || params[0]["name"] != "id" || params[1]["name"] != httpx.IdempotencyKeyHeader {
		t.Fatal("path or idempotency parameters changed")
	}
	schema := deleteSchema(t, doc, path, "delete")
	if schema["$ref"] != "#/components/schemas/deleteInput" || !reflect.DeepEqual(schema, deleteSchema(t, doc, path+"/probe", "post")) {
		t.Fatal("request reference mismatch")
	}
	input := doc.Components.Schemas["deleteInput"].(map[string]any)
	props := input["properties"].(map[string]any)
	revision := props["revision"].(map[string]any)
	if !slices.Equal(input["required"].([]string), []string{"revision"}) || revision["type"] != "integer" || revision["title"] != "当前修订" || revision["description"] != "仅删除当前修订" || revision["minimum"] != 1 {
		t.Fatal("revision metadata changed")
	}
	for _, key := range []string{"secret", "code"} {
		if props[key].(map[string]any)["writeOnly"] != true {
			t.Fatal("lost write-only metadata")
		}
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, nil); len(problems) != 0 {
		t.Fatal(problems)
	}
	delete(op, "requestBody")
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, nil); len(problems) != 1 || !strings.Contains(problems[0], "请求体") {
		t.Fatalf("missing declared body escaped validation: %v", problems)
	}
}

func TestDeleteOnlyExplicitBodyOverrides(t *testing.T) {
	const path = "/testing/override/{id}"
	const key = "delete " + path
	f := openapi.Fragment{Operations: map[string]openapi.OperationOverride{
		key: {RequestSchema: "RemoveRequest", Summary: "撤销登记", SuccessStatus: "204"},
	}, Schemas: map[string]any{"RemoveRequest": map[string]any{
		"type": "object", "properties": map[string]any{"token": map[string]any{"type": "string", "title": "确认凭据"}},
	}}}
	for _, request := range []any{nil, deleteInput{}} {
		specs := []httpx.RouteSpec{{Method: "delete", Pattern: path, Request: request}}
		doc := openapi.Build(specs, f)
		op := doc.Paths[path]["delete"].(map[string]any)
		if deleteSchema(t, doc, path, "delete")["$ref"] != "#/components/schemas/RemoveRequest" || op["summary"] != "撤销登记" || op["responses"].(map[string]any)["204"] == nil {
			t.Fatal("explicit override did not take precedence")
		}
		if doc.Components.Schemas["RemoveRequest"].(map[string]any)["properties"].(map[string]any)["token"].(map[string]any)["writeOnly"] != true {
			t.Fatal("lost secret protection")
		}
		if problems := openapi.ValidateDomainWriteContracts(specs, doc, nil); len(problems) != 0 {
			t.Fatal(problems)
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		var wire openapi.Document
		if err = json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		wire.Paths[path]["delete"].(map[string]any)["summary"] = "remove"
		if problems := openapi.ValidateDomainWriteContracts(specs, wire, nil); len(problems) != 1 || !strings.Contains(problems[0], "摘要") {
			t.Fatalf("wire body not validated: %v", problems)
		}
		delete(op, "requestBody")
		if problems := openapi.ValidateDomainWriteContracts(specs, doc, nil); len(problems) != 1 || !strings.Contains(problems[0], "请求体") {
			t.Fatalf("lost override not reported: %v", problems)
		}
	}
}

func TestDeleteWithoutBodyKeepsQueryOnlyContract(t *testing.T) {
	const path = "/testing/query/{id}"
	specs := []httpx.RouteSpec{
		{Method: "DELETE", Pattern: path, Response: struct{ Count int }{}, Idempotent: true},
		{Method: "DELETE", Pattern: "/testing/plain"},
		{Method: "GET", Pattern: path, Request: deleteInput{}},
	}
	f := openapi.Fragment{Operations: map[string]openapi.OperationOverride{"DELETE " + path: {
		QueryParameters: []map[string]any{{"name": "revision", "in": "query", "required": true}},
		ResponseSchema:  "CommandResult", SuccessStatus: "202",
	}}}
	doc := openapi.Build(specs, f)
	for _, s := range specs {
		op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(map[string]any)
		if _, ok := op["requestBody"]; ok {
			t.Errorf("spurious request body on %s %s", s.Method, s.Pattern)
		}
	}
	op := doc.Paths[path]["delete"].(map[string]any)
	if params := op["parameters"].([]map[string]any); len(params) != 3 || params[2]["in"] != "query" || op["responses"].(map[string]any)["202"] == nil {
		t.Fatal("lost query or status")
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, nil); len(problems) != 0 {
		t.Fatal(problems)
	}
}

func TestDeleteContractRejectsUnlabelledNestedFields(t *testing.T) {
	type target struct {
		Revision int64 `json:"revision" required:"true"`
	}
	specs := []httpx.RouteSpec{{Method: "DELETE", Pattern: "/testing/batch", Summary: "删除样例", Request: struct {
		Targets []target `json:"targets" label:"目标列表"`
	}{}}}
	doc := openapi.Build(specs)
	if schema := deleteSchema(t, doc, specs[0].Pattern, "delete"); schema["properties"] == nil {
		t.Fatal("missing inline request")
	}
	problems := openapi.ValidateDomainWriteContracts(specs, doc, nil)
	if len(problems) != 1 || !strings.Contains(problems[0], "targets[].revision") {
		t.Fatalf("missing nested diagnostic: %v", problems)
	}
	if problems = openapi.ValidateDomainWriteContracts(specs, doc, func(httpx.RouteSpec) bool { return false }); len(problems) > 0 {
		t.Fatal("domain filter ignored")
	}
}
