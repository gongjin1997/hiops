package jobsapi_test

import (
	"slices"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

func TestCollectionDirectoryWriteContractsG01(t *testing.T) {
	const base = "/environments/{environment}/ops/file-collect/directories"
	doc, specs := app.CollectOpenAPIWithSpecs()
	match := func(s httpx.RouteSpec) bool {
		return s.Method == "POST" && s.Pattern == base || s.Method == "DELETE" && s.Pattern == base+"/{id}"
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, match); len(problems) != 0 {
		t.Fatal(problems)
	}
	for _, tc := range []struct {
		method, path, id, status, model string
		required, titles                []string
	}{
		{"post", base, "createCollectionDirectory", "201", "CollectionDirectoryInput", []string{"name", "path"}, []string{"收集目录名称", "节点上的目录绝对路径"}},
		{"delete", base + "/{id}", "revokeCollectionDirectory", "200", "CollectionDirectoryRevision", []string{"revision"}, []string{"目录授权修订号"}},
	} {
		op := doc.Paths[tc.path][tc.method].(map[string]any)
		if op["operationId"] != tc.id || op["responses"].(map[string]any)[tc.status] == nil || !slices.Contains(op["x-hiops-permissions"].([]string), perm.PermEnvSettingsWrite) {
			t.Fatalf("%s metadata changed", tc.id)
		}
		body := op["requestBody"].(map[string]any)
		schema := body["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if body["required"] != true || schema["$ref"] != "#/components/schemas/"+tc.model {
			t.Fatalf("%s request changed", tc.id)
		}
		model := doc.Components.Schemas[tc.model].(map[string]any)
		if !slices.Equal(model["required"].([]string), tc.required) {
			t.Fatalf("%s required fields changed", tc.id)
		}
		for i, key := range tc.required {
			if model["properties"].(map[string]any)[key].(map[string]any)["title"] != tc.titles[i] {
				t.Fatalf("%s.%s title", tc.model, key)
			}
		}
	}
	for _, s := range specs {
		if match(s) && !s.Idempotent {
			t.Errorf("lost idempotency on %s", s.OperationID)
		}
	}
	const account = "/environments/{environment}/ops/accounts/{id}"
	remove, ok := doc.Paths[account]["delete"].(map[string]any)
	if !ok {
		t.Fatal("missing bodyless control route")
	}
	if _, present := remove["requestBody"]; present {
		t.Fatal("deleting an account acquired a body")
	}
}
