package openapi_test

import (
	"slices"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

type omitBodyFields struct {
	Note string `json:"note,omitempty" label:"说明"`
}

type requiredBodyFields struct {
	Version int64  `json:"version" required:"true" label:"数据版本" minimum:"1"`
	Secret  string `json:"secret,omitempty" label:"确认密钥" writeOnly:"true"`
}

func TestExplicitOptionalRequestBody(t *testing.T) {
	// A payload with no required fields may still be mandatory. Conversely,
	// if an optional payload is provided, its field constraints still apply.
	specs := []httpx.RouteSpec{
		{Method: "POST", Pattern: "/sample/default", Summary: "默认正文", Request: omitBodyFields{}},
		{Method: "PUT", Pattern: "/sample/update", Summary: "可选正文", Request: requiredBodyFields{}},
		{Method: "PATCH", Pattern: "/sample/patch", Summary: "显式覆盖", Request: omitBodyFields{}},
		{Method: "DELETE", Pattern: "/sample/remove", Summary: "删除记录", Request: requiredBodyFields{}},
		{Method: "DELETE", Pattern: "/sample/by-ref", Summary: "撤销登记"},
		{Method: "DELETE", Pattern: "/sample/no-body"},
		{Method: "GET", Pattern: "/sample/read"},
	}
	fragment := openapi.Fragment{
		Schemas: map[string]any{"CustomInput": map[string]any{
			"type": "object", "required": []string{"revision"},
			"properties": map[string]any{"revision": map[string]any{"type": "integer", "title": "当前修订号"}},
		}},
		Operations: map[string]openapi.OperationOverride{
			"PUT /sample/update":     {RequestBodyOptional: true},
			"PATCH /sample/patch":    {RequestBodyOptional: true, RequestSchema: "CustomInput"},
			"DELETE /sample/by-ref":  {RequestBodyOptional: true, RequestSchema: "CustomInput"},
			"DELETE /sample/no-body": {RequestBodyOptional: true},
			"GET /sample/read":       {RequestBodyOptional: true},
		},
	}
	doc := openapi.Build(specs, fragment)
	for _, tc := range []struct {
		method, path, model string
		required            bool
	}{
		{"post", "/sample/default", "omitBodyFields", true},
		{"put", "/sample/update", "requiredBodyFields", false},
		{"patch", "/sample/patch", "CustomInput", false},
		{"delete", "/sample/remove", "requiredBodyFields", true},
		{"delete", "/sample/by-ref", "CustomInput", false},
	} {
		op := doc.Paths[tc.path][tc.method].(map[string]any)
		body, ok := op["requestBody"].(map[string]any)
		if !ok || body["required"] != tc.required {
			t.Fatalf("%s required=%v, want %t", tc.path, body["required"], tc.required)
		}
		schema := body["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if schema["$ref"] != "#/components/schemas/"+tc.model {
			t.Fatalf("wrong schema for %s", tc.path)
		}
	}
	for method, path := range map[string]string{"delete": "/sample/no-body", "get": "/sample/read"} {
		if _, ok := doc.Paths[path][method].(map[string]any)["requestBody"]; ok {
			t.Errorf("option invented a request body for %s", path)
		}
	}
	model := doc.Components.Schemas["requiredBodyFields"].(map[string]any)
	fields := model["properties"].(map[string]any)
	if !slices.Equal(model["required"].([]string), []string{"version"}) || fields["version"].(map[string]any)["minimum"] != 1 || fields["secret"].(map[string]any)["writeOnly"] != true {
		t.Fatal("body presence changed field rules")
	}
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, nil); len(issues) > 0 {
		t.Fatal(issues)
	}
}

func TestOptionalRequestBodyStillValidatesFields(t *testing.T) {
	specs := []httpx.RouteSpec{{Method: "POST", Pattern: "/sample/optional", Summary: "可选说明", Request: struct {
		Reason string `json:"reason,omitempty"`
	}{}}}
	doc := openapi.Build(specs, openapi.Fragment{Operations: map[string]openapi.OperationOverride{"POST /sample/optional": {RequestBodyOptional: true}}})
	op := doc.Paths[specs[0].Pattern]["post"].(map[string]any)
	if op["requestBody"].(map[string]any)["required"] != false {
		t.Fatal("body not optional")
	}
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, nil); len(issues) != 1 || !strings.Contains(issues[0], "reason") {
		t.Fatalf("lost field validation: %v", issues)
	}
	delete(op, "requestBody")
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, nil); len(issues) != 1 || !strings.Contains(issues[0], "请求体") {
		t.Fatalf("omittable payload lost its documented schema: %v", issues)
	}
}
