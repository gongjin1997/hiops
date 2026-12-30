package openapi_test

import (
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

func TestOpenAPIBuildWriteOnlyAndTypeScriptGen(t *testing.T) {
	t.Parallel()

	specs := []httpx.RouteSpec{
		{
			Method:        "POST",
			Pattern:       "/environments/{environment}/executions",
			Permission:    "deploy.stack:execute",
			Scope:         httpx.ScopeEnvironment,
			Idempotent:    true,
			AsyncAccepted: true,
		},
		{
			Method:     "GET",
			Pattern:    "/environments/{environment}/executions/{id}/events",
			Permission: "deploy.record:read",
			Scope:      httpx.ScopeEnvironment,
			StreamSSE:  true,
		},
	}

	doc := openapi.Build(specs, openapi.Fragment{
		Name: "test-secret",
		Schemas: map[string]any{
			"SecretInput": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":       map[string]any{"type": "string"},
					"password":   map[string]any{"type": "string"},
					"kubeconfig": map[string]any{"type": "string"},
					"hasSecret":  map[string]any{"type": "boolean"},
				},
			},
		},
	})

	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("expected OpenAPI 3.1.0, got %q", doc.OpenAPI)
	}
	if doc.Info.Version != "1.0.0" || len(doc.Servers) != 1 || doc.Servers[0].URL != "/api/v1" {
		t.Fatalf("unexpected API version or base URL: %q, %+v", doc.Info.Version, doc.Servers)
	}
	if len(doc.Paths) != 2 {
		t.Fatalf("expected 2 paths, got %d", len(doc.Paths))
	}
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("unexpected ISS-24 typos: %v", typos)
	}

	// Secret fields must be stamped writeOnly: true automatically; boolean hasSecret must NOT.
	secretSchema := doc.Components.Schemas["SecretInput"].(map[string]any)
	props := secretSchema["properties"].(map[string]any)
	for _, secretKey := range []string{"password", "kubeconfig"} {
		p := props[secretKey].(map[string]any)
		if wo, _ := p["writeOnly"].(bool); !wo {
			t.Fatalf("expected %s to have writeOnly=true, got %+v", secretKey, p)
		}
	}
	hasSecret := props["hasSecret"].(map[string]any)
	if wo, _ := hasSecret["writeOnly"].(bool); wo {
		t.Fatalf("boolean indicator hasSecret must not be writeOnly: %+v", hasSecret)
	}

	// Verify 202 Accepted, Idempotency-Key, and SSE text/event-stream metadata.
	execOp := doc.Paths["/environments/{environment}/executions"]["post"].(map[string]any)
	resps := execOp["responses"].(map[string]any)
	if _, ok := resps["202"]; !ok {
		t.Fatalf("expected 202 response on async route, got %+v", resps)
	}
	sseOp := doc.Paths["/environments/{environment}/executions/{id}/events"]["get"].(map[string]any)
	sseResp := sseOp["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)
	if _, ok := sseResp["text/event-stream"]; !ok {
		t.Fatalf("expected text/event-stream on SSE route, got %+v", sseResp)
	}

	ts := openapi.GenerateTypeScript(doc)
	for _, want := range []string{"export interface ErrorEnvelope", "export interface CommandResult", "export interface APIPaths", "/** @writeOnly */", `"/environments/{environment}/executions"`} {
		if !strings.Contains(ts, want) {
			t.Fatalf("generated TS missing %q", want)
		}
	}
}

func TestCheckISS24TyposDetectsLegacyMisspellings(t *testing.T) {
	t.Parallel()

	doc := openapi.Build([]httpx.RouteSpec{
		{Method: "GET", Pattern: "/environments/{environment}/deoloy", Permission: "deploy.record:read", Scope: httpx.ScopeEnvironment},
	})
	typos := openapi.CheckISS24Typos(doc)
	if len(typos) == 0 {
		t.Fatal("expected ISS-24 typo detector to catch 'deoloy'")
	}
}

func TestOpenAPIOperationOverrideStatusAndQueryParameters(t *testing.T) {
	t.Parallel()

	specs := []httpx.RouteSpec{
		{
			Method:     "POST",
			Pattern:    "/environments/{environment}/items/import",
			Permission: "delivery.project:write",
			Scope:      httpx.ScopeEnvironment,
			Idempotent: true,
			Summary:    "默认摘要",
		},
		{
			Method:  "GET",
			Pattern: "/system/items",
			Scope:   httpx.ScopeAuthenticated,
			Summary: "查询列表",
		},
	}

	doc := openapi.Build(specs, openapi.Fragment{
		Name: "test-override",
		Operations: map[string]openapi.OperationOverride{
			"post /environments/{environment}/items/import": {
				Summary:       "覆盖摘要",
				SuccessStatus: "201",
			},
			"GET /system/items": {
				QueryParameters: []map[string]any{
					{
						"name":     "product",
						"in":       "query",
						"required": false,
						"schema":   map[string]any{"type": "string"},
					},
				},
			},
		},
	})

	postOp := doc.Paths["/environments/{environment}/items/import"]["post"].(map[string]any)
	if postOp["summary"] != "覆盖摘要" {
		t.Errorf("summary = %q, want 覆盖摘要", postOp["summary"])
	}
	resps := postOp["responses"].(map[string]any)
	if _, ok := resps["201"]; !ok {
		t.Errorf("expected 201 response from OperationOverride, got keys %+v", resps)
	}
	if _, has200 := resps["200"]; has200 {
		t.Errorf("expected 200 to be replaced by 201")
	}

	getOp := doc.Paths["/system/items"]["get"].(map[string]any)
	params, _ := getOp["parameters"].([]map[string]any)
	if len(params) != 1 || params[0]["name"] != "product" || params[0]["in"] != "query" {
		t.Errorf("expected product query parameter, got %+v", getOp["parameters"])
	}
}

func TestBuildKeepsSharedFragmentUnmodified(t *testing.T) {
	password := map[string]any{"type": "string"}
	fragment := openapi.Fragment{Schemas: map[string]any{
		"CredentialForm": map[string]any{"type": "object", "properties": map[string]any{"password": password}},
	}}
	doc := openapi.Build(nil, fragment)
	model := doc.Components.Schemas["CredentialForm"].(map[string]any)
	props := model["properties"].(map[string]any)
	if props["password"].(map[string]any)["writeOnly"] != true || password["writeOnly"] != nil {
		t.Fatal("secret annotations should be local to the generated document")
	}
}

func TestISS24NestedSchemasAndRequestParameters(t *testing.T) {
	t.Parallel()
	type object = map[string]any
	property := func(name string) object {
		return object{"type": "object", "properties": object{name: object{"type": "string"}}}
	}
	doc := openapi.Document{
		Paths: map[string]object{"/environments/{environment}/items": {
			"post": object{
				"parameters": []object{{"name": "querAppConfig", "in": "query"}},
				"requestBody": object{"content": object{"application/json": object{
					"schema": object{"items": property("pacakge")},
				}}},
				"responses": object{"200": object{"content": object{"application/json": object{
					"schema": object{"oneOf": []any{property("statistatus")}},
				}}}},
			},
		}},
		Components: openapi.Components{Schemas: object{
			"Nested": object{"additionalProperties": object{"allOf": []object{property("dwnloadsFIleSlice")}}},
			"History": object{"properties": object{
				"status": object{"enum": []string{"sucess"}, "example": "sucess"},
			}, "description": "getDeoloyServiceList"},
		}},
	}
	hits := openapi.CheckISS24Typos(doc)
	if len(hits) != 4 {
		t.Fatalf("expected four misspelled identifiers, got %v", hits)
	}
	for _, name := range []string{"querAppConfig", "pacakge", "statistatus", "dwnloadsFIleSlice"} {
		if !strings.Contains(strings.Join(hits, "\n"), name) {
			t.Errorf("missing %s in %v", name, hits)
		}
	}
}

func TestResponseRepresentations(t *testing.T) {
	t.Parallel()
	type Result struct {
		ID string `json:"id"`
	}
	specs := []httpx.RouteSpec{
		{Method: "GET", Pattern: "/files", Response: Result{}},
		{Method: "PUT", Pattern: "/files"},
		{Method: "GET", Pattern: "/feed", StreamSSE: true},
		{Method: "POST", Pattern: "/runs", Response: Result{}},
	}
	doc := openapi.Build(specs, openapi.Fragment{Operations: map[string]openapi.OperationOverride{
		"GET /files": {SuccessMediaTypes: []string{"application/json", "application/pdf"}},
		"PUT /files": {SuccessStatus: "204", ErrorStatuses: map[string]string{"412": "文件已变化"}},
		"POST /runs": {SuccessStatus: "202", AdditionalSuccess: []string{"200"}},
	}})
	type object = map[string]any
	response := func(path, method, status string) object {
		t.Helper()
		op := doc.Paths[path][method].(object)
		r, ok := op["responses"].(object)[status].(object)
		if !ok {
			t.Fatalf("%s %s missing %s", method, path, status)
		}
		return r
	}
	get := response("/files", "get", "200")["content"].(object)
	if len(get) != 2 || get["application/pdf"].(object)["schema"].(object)["format"] != "binary" || get["application/json"].(object)["schema"].(object)["$ref"] != "#/components/schemas/Result" {
		t.Fatal("mixed response lost a representation")
	}
	if response("/files", "put", "204")["content"] != nil || response("/files", "put", "412")["content"] == nil {
		t.Fatal("bodyless success must retain structured errors")
	}
	feed := response("/feed", "get", "200")["content"].(object)
	if len(feed) != 1 || feed["text/event-stream"] == nil {
		t.Fatal("event feed must not advertise JSON")
	}
	for _, code := range []string{"200", "202"} {
		if response("/runs", "post", code)["content"].(object)["application/json"].(object)["schema"].(object)["$ref"] != "#/components/schemas/Result" {
			t.Fatalf("incorrect response for %s", code)
		}
	}
}

// 两个包的类型同名时，合并后只剩后来的那个，前一个接口的类型会悄悄变掉。
func TestSchemaConflictsAcrossFragments(t *testing.T) {
	text := map[string]any{"type": "string"}
	frags := []openapi.Fragment{
		{Name: "a", Schemas: map[string]any{"Same": text, "Clash": text}},
		{Name: "b", Schemas: map[string]any{"Same": map[string]any{"type": "string"}, "Clash": map[string]any{"type": "object"}}},
	}
	got := openapi.SchemaConflicts(frags)
	if len(got) != 1 || !strings.Contains(got[0], "Clash") || !strings.Contains(got[0], "a、b") {
		t.Fatalf("conflicts=%v", got)
	}
}
