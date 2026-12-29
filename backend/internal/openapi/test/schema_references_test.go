package openapi_test

import (
	"slices"
	"testing"

	"hiops/internal/openapi"
)

func TestSchemaReachability(t *testing.T) {
	ref := func(name string) map[string]any { return map[string]any{"$ref": "#/components/schemas/" + name} }
	doc := openapi.Document{
		Paths: map[string]map[string]any{"/items": {"get": ref("List")}},
		Components: openapi.Components{Schemas: map[string]any{
			"List":   map[string]any{"items": ref("Item"), "description": "#/components/schemas/Unused"},
			"Item":   map[string]any{"allOf": []any{ref("List"), ref("Missing"), ref("Missing")}},
			"Unused": ref("Unused"),
		}},
	}
	want := []string{"接口引用了未登记的组件 Missing", "接口未使用的组件 Unused"}
	if got := openapi.ValidateSchemaReferences(doc); !slices.Equal(got, want) {
		t.Fatalf("issues = %v, want %v", got, want)
	}
}
