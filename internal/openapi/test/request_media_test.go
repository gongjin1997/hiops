package openapi_test

import (
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

func TestWriteContractKinds(t *testing.T) {
	type Workbook struct {
		File string `json:"file" label:"工作簿" format:"binary" required:"true"`
	}
	specs := []httpx.RouteSpec{
		{Method: "POST", Pattern: "/end", Summary: "结束会话", NoRequestBody: true},
		{Method: "POST", Pattern: "/workbook", Summary: "导入工作簿", Request: Workbook{}, RequestMediaType: "multipart/form-data"},
		{Method: "PUT", Pattern: "/blob", Summary: "上传文件", Request: []byte{}, RequestMediaType: "application/octet-stream"},
	}
	doc := openapi.Build(specs)
	if issues := openapi.ValidateAPIContracts(specs, doc); len(issues) != 0 {
		t.Fatal(issues)
	}
	if _, ok := doc.Paths["/end"]["post"].(map[string]any)["requestBody"]; ok {
		t.Fatal("bodyless action acquired a body")
	}
	fields := doc.Components.Schemas["Workbook"].(map[string]any)["properties"].(map[string]any)
	if fields["file"].(map[string]any)["format"] != "binary" {
		t.Fatal("upload format missing")
	}
	for _, s := range []httpx.RouteSpec{
		{Method: "POST", Pattern: "/new", Summary: "新增"},
		{Method: "PUT", Pattern: "/new", Summary: "替换", Request: struct {
			Name string `json:"name" label:"Name"`
		}{}},
		{Method: "PATCH", Pattern: "/new", Summary: "修改", NoRequestBody: true, Request: Workbook{}},
		{Method: "GET", Pattern: "/new"}, {Method: "DELETE", Pattern: "/new"},
	} {
		bad := []httpx.RouteSpec{s}
		if len(openapi.ValidateAPIContracts(bad, openapi.Build(bad))) == 0 {
			t.Errorf("accepted incomplete contract %+v", s)
		}
	}
}

func TestDynamicRequestChecksNestedLabels(t *testing.T) {
	specs := []httpx.RouteSpec{{Method: "POST", Pattern: "/dynamic", Summary: "提交动态数据"}}
	invalid := map[string]any{"type": "object", "properties": map[string]any{"key": map[string]any{"type": "string"}}}
	for _, schema := range []map[string]any{
		{"type": "object", "additionalProperties": false},
		{"oneOf": []any{}},
		{"oneOf": []any{invalid}},
		{"oneOf": []map[string]any{{"type": "array", "items": invalid}}},
		{"type": "object", "additionalProperties": invalid},
		{"type": "object", "additionalProperties": map[string]any{"$ref": "#/components/schemas/Missing"}},
	} {
		doc := openapi.Build(specs, openapi.Fragment{
			Schemas:    map[string]any{"Dynamic": schema},
			Operations: map[string]openapi.OperationOverride{"POST /dynamic": {RequestSchema: "Dynamic"}},
		})
		if len(openapi.ValidateAPIContracts(specs, doc)) == 0 {
			t.Errorf("accepted incomplete request: %v", schema)
		}
	}
}
