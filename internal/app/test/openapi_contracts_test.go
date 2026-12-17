package app_test

import (
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/openapi"
)

func TestAllRouteContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	if len(specs) == 0 {
		t.Fatal("empty API registry")
	}
	problems := openapi.ValidateAPIContracts(specs, doc)
	if len(problems) > 0 {
		t.Fatalf("%d 条声明问题\n%s", len(problems), strings.Join(problems, "\n"))
	}
	t.Logf("核对 %d 个操作，%d 条路径", len(specs), len(doc.Paths))
	for _, spec := range specs {
		if spec.NoRequestBody {
			op := doc.Paths[spec.Pattern][strings.ToLower(spec.Method)].(map[string]any)
			if _, exists := op["requestBody"]; exists || spec.Request != nil {
				t.Errorf("%s 无正文命令声明了请求体", spec.Pattern)
			}
		}
	}
}

func TestUploadContractsUseActualWireFormat(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	for _, tc := range []struct{ method, path, media, field string }{
		{"post", "/environments/{project}/dictionaries/import", "multipart/form-data", "file"},
		{"post", "/environments/{project}/artifacts", "multipart/form-data", "file"},
		{"put", "/system/environments/{env}/delivery-files/content", "application/octet-stream", ""},
		{"put", "/environments/{project}/software-packages/{sha512}", "application/gzip", ""},
		{"put", "/environments/{project}/software-packages/{sha512}", "application/octet-stream", ""},
	} {
		op := doc.Paths[tc.path][tc.method].(map[string]any)
		content := op["requestBody"].(map[string]any)["content"].(map[string]any)
		if content["application/json"] != nil || content[tc.media] == nil {
			t.Errorf("%s 媒体类型不符 %v", tc.path, content)
			continue
		}
		schema := content[tc.media].(map[string]any)["schema"].(map[string]any)
		if tc.field != "" {
			ref := strings.TrimPrefix(schema["$ref"].(string), "#/components/schemas/")
			props := doc.Components.Schemas[ref].(map[string]any)["properties"].(map[string]any)
			schema = props[tc.field].(map[string]any)
		}
		if schema["type"] != "string" || schema["format"] != "binary" {
			t.Errorf("%s 文件应为二进制 %v", tc.path, schema)
		}
	}
}
