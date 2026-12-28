package openapi_test

import (
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

type sampleCreateReq struct {
	Name        string   `json:"name" label:"工程名称" required:"true" minLength:"1" maxLength:"128"`
	Scenario    string   `json:"scenario" label:"交付场景" required:"true" enum:"deploy,upgrade,scaleOut,dialingTest,rollback"`
	PatternCode string   `json:"patternCode,omitempty" label:"标识编码" pattern:"^[a-z0-9-]+$"`
	Password    string   `json:"password,omitempty" label:"访问口令" writeOnly:"true"`
	Targets     []string `json:"targets,omitempty" label:"目标主机"`
}

type sampleCreateResp struct {
	ID   string `json:"id" label:"工程编号"`
	Name string `json:"name" label:"工程名称"`
}

func TestReflectRequestAndResponseSchemas(t *testing.T) {
	specs := []httpx.RouteSpec{
		{
			Method:   "POST",
			Pattern:  "/environments/{environment}/delivery/sample",
			Scope:    httpx.ScopeEnvironment,
			Summary:  "创建交付样例",
			Request:  sampleCreateReq{},
			Response: sampleCreateResp{},
		},
	}
	doc := openapi.Build(specs)

	if problems := openapi.ValidateDomainWriteContracts(specs, doc, func(httpx.RouteSpec) bool { return true }); len(problems) > 0 {
		t.Fatalf("expected valid contract, got problems: %v", problems)
	}

	op := doc.Paths["/environments/{environment}/delivery/sample"]["post"].(map[string]any)
	rb := op["requestBody"].(map[string]any)
	content := rb["content"].(map[string]any)
	appJSON := content["application/json"].(map[string]any)
	schemaRef := appJSON["schema"].(map[string]any)
	ref, _ := schemaRef["$ref"].(string)
	if ref == "" {
		t.Fatalf("expected $ref for request schema, got %+v", schemaRef)
	}
	schemaName := ref[len("#/components/schemas/"):]
	sch, ok := doc.Components.Schemas[schemaName].(map[string]any)
	if !ok {
		t.Fatalf("schema %s missing from components.schemas", schemaName)
	}
	props := sch["properties"].(map[string]any)
	nameProp := props["name"].(map[string]any)
	if nameProp["title"] != "工程名称" {
		t.Fatalf("expected title 工程名称, got %v", nameProp["title"])
	}
	if nameProp["maxLength"] != 128 {
		t.Fatalf("expected maxLength 128, got %v", nameProp["maxLength"])
	}
	scenProp := props["scenario"].(map[string]any)
	if enums, _ := scenProp["enum"].([]string); len(enums) != 5 {
		t.Fatalf("expected 5 scenario enum values, got %v", scenProp["enum"])
	}
	pwProp := props["password"].(map[string]any)
	if wo, _ := pwProp["writeOnly"].(bool); !wo {
		t.Fatalf("expected password writeOnly=true")
	}

	// Negative test: missing Request and English/missing summary must fail validation.
	badSpecs := []httpx.RouteSpec{
		{
			Method:  "POST",
			Pattern: "/environments/{environment}/delivery/missing",
			Scope:   httpx.ScopeEnvironment,
		},
	}
	badDoc := openapi.Build(badSpecs)
	if problems := openapi.ValidateDomainWriteContracts(badSpecs, badDoc, func(httpx.RouteSpec) bool { return true }); len(problems) < 2 {
		t.Fatalf("expected >=2 contract problems for missing Request and Summary, got %v", problems)
	}
}

type f14Node struct {
	ID string `json:"id"`
}

type f14Record struct {
	Name  string    `json:"name"`
	Nodes []f14Node `json:"nodes"`
}

// F-14: a Go type that several routes return, and the types inside it, get
// one schema each, not a new package-prefixed copy per route.
func TestBuildReflectsSharedTypeOnce(t *testing.T) {
	doc := openapi.Build([]httpx.RouteSpec{
		{Method: "GET", Pattern: "/f14/a", Scope: httpx.ScopePlatform, Response: f14Record{}},
		{Method: "GET", Pattern: "/f14/b", Scope: httpx.ScopePlatform, Response: f14Record{}},
		{Method: "POST", Pattern: "/f14/c", Scope: httpx.ScopePlatform, Request: f14Record{}, Response: f14Record{}},
	})
	for name := range doc.Components.Schemas {
		if strings.HasSuffix(name, "f14Record") && name != "f14Record" || strings.HasSuffix(name, "f14Node") && name != "f14Node" {
			t.Fatalf("shared type reflected again as %q", name)
		}
	}
	if _, ok := doc.Components.Schemas["f14Record"]; !ok {
		t.Fatal("shared response type missing from schemas")
	}
}

type f14View struct {
	Seq    int64             `json:"seq,string"`
	Name   string            `json:"name"`
	Note   string            `json:"note,omitempty"`
	Parent *f14Node          `json:"parent"`
	Nodes  []f14Node         `json:"nodes"`
	Spec   map[string]string `json:"spec,omitempty"`
	Meta   map[string]any    `json:"meta,omitempty"`
}

type f14Input struct {
	Name string `json:"name"`
}

// F-14: in the TypeScript types, a response-only type's fields that are always
// in its JSON are required, ",string" numbers are strings, and nullable or
// omitempty fields and request types stay optional.
func TestTypeScriptMarksAlwaysPresentResponseFields(t *testing.T) {
	ts := openapi.GenerateTypeScript(openapi.Build([]httpx.RouteSpec{
		{Method: "GET", Pattern: "/f14/view", Scope: httpx.ScopePlatform, Response: f14View{}},
		{Method: "POST", Pattern: "/f14/input", Scope: httpx.ScopePlatform, Request: f14Input{}, Response: f14Input{}},
	}))
	for _, want := range []string{"  seq: string;", "  name: string;", "  note?: string;", "  parent?: f14Node;", "  nodes?: f14Node[];", "  spec?: Record<string, string>;", "  meta?: Record<string, unknown>;"} {
		if !strings.Contains(ts, "export interface f14View {") || !strings.Contains(ts, want) {
			t.Fatalf("f14View lacks %q:\n%s", want, ts)
		}
	}
	i := strings.Index(ts, "export interface f14Input {")
	if i < 0 || !strings.Contains(ts[i:i+80], "name?: string;") {
		t.Fatal("a request type's fields must stay optional")
	}
}

func TestTypeScriptNullableProperty(t *testing.T) {
	for _, shape := range []any{[]string{"string", "null"}, []any{"string", "null"}} {
		doc := openapi.Build(nil)
		doc.Components.Schemas["GroupInput"] = map[string]any{"type": "object", "properties": map[string]any{"parentId": map[string]any{"type": shape}, "names": map[string]any{"type": "array", "items": map[string]any{"type": shape}}}}
		ts := openapi.GenerateTypeScript(doc)
		if !strings.Contains(ts, "parentId?: string | null;") || !strings.Contains(ts, "names?: (string | null)[];") {
			t.Fatalf("nullable property missing for %T", shape)
		}
	}
}
