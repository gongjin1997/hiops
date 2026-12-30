// Package contracttest 核对模块声明、离线接口文档和页面需要的字段。
package contracttest

import (
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

type API struct {
	openapi.Document
	t      testing.TB
	routes map[string]httpx.RouteSpec
}

func New(t testing.TB, doc openapi.Document, specs []httpx.RouteSpec) *API {
	t.Helper()
	if issues := openapi.CheckISS24Typos(doc); len(issues) != 0 {
		t.Fatalf("OpenAPI identifiers: %v", issues)
	}
	api := &API{Document: doc, t: t, routes: make(map[string]httpx.RouteSpec, len(specs))}
	for _, s := range specs {
		api.routes[s.Method+" "+s.Pattern] = s
	}
	return api
}

func HasHan(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

// Operation 同时检查路由注册和文档摘要，避免只在其中一边保留接口。
func (a *API) Operation(route string) map[string]any {
	a.t.Helper()
	s, ok := a.routes[route]
	if !ok {
		a.t.Fatalf("missing route %s", route)
	}
	op, _ := a.Paths[s.Pattern][strings.ToLower(s.Method)].(map[string]any)
	summary, _ := op["summary"].(string)
	if summary == route || !HasHan(summary) {
		a.t.Fatalf("%s missing Chinese summary: %q", route, summary)
	}
	return op
}

func (a *API) Validate(route string) {
	a.t.Helper()
	s, ok := a.routes[route]
	if !ok {
		a.t.Fatalf("missing route %s", route)
	}
	if problems := openapi.ValidateDomainWriteContracts([]httpx.RouteSpec{s}, a.Document, nil); len(problems) > 0 {
		a.t.Fatal(strings.Join(problems, "\n"))
	}
}

// CheckRoutes 逐条核对必备操作和模块注册的路由。非 JSON 请求显式列出媒体类型，空串表示无正文。
func (a *API) CheckRoutes(local []httpx.RouteSpec, other map[string]string, titles []string) {
	a.t.Helper()
	for _, key := range titles {
		a.Operation(key)
	}
	for key, media := range other {
		a.Operation(key)
		s := a.routes[key]
		if s.RequestMediaType != media || media == "" && s.Request != nil {
			a.t.Fatalf("%s unexpected body %T (%q), want %q", key, s.Request, s.RequestMediaType, media)
		}
	}
	for _, s := range local {
		key := s.Method + " " + s.Pattern
		a.Operation(key)
		if _, except := other[key]; !except {
			a.Validate(key)
		}
	}
}

func (a *API) JSON(key string) any {
	a.t.Helper()
	return a.jsonRef(key, true)
}

// Request 核对业务关心的必填项，其余字段仍由 ValidateDomainWriteContracts 逐个检查。
func (a *API) Request(key, name string, bodyRequired bool, required ...string) map[string]any {
	a.t.Helper()
	ref := a.jsonRef(key, bodyRequired)
	if ref != "#/components/schemas/"+name {
		a.t.Fatalf("%s schema ref = %v, want %s", key, ref, name)
	}
	schema, ok := a.Components.Schemas[name].(map[string]any)
	if !ok {
		a.t.Fatalf("%s missing schema %s", key, name)
	}
	actual, _ := schema["required"].([]string)
	for _, field := range required {
		if !slices.Contains(actual, field) {
			a.t.Fatalf("%s missing required field %q (got %v)", name, field, actual)
		}
	}
	props, _ := schema["properties"].(map[string]any)
	return props
}

func (a *API) jsonRef(key string, bodyRequired bool) any {
	a.t.Helper()
	op := a.Operation(key)
	a.Validate(key)
	body, _ := op["requestBody"].(map[string]any)
	if required, _ := body["required"].(bool); required != bodyRequired {
		a.t.Fatalf("%s requestBody.required = %v, want %v", key, required, bodyRequired)
	}
	content, _ := body["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	schema, _ := media["schema"].(map[string]any)
	if schema["$ref"] == nil {
		a.t.Fatalf("%s missing JSON schema ref", key)
	}
	return schema["$ref"]
}

func (a *API) Schema(ref any, name string, required, fields, writeOnly []string) map[string]any {
	a.t.Helper()
	if ref != "#/components/schemas/"+name {
		a.t.Fatalf("schema ref = %v, want %s", ref, name)
	}
	schema, _ := a.Components.Schemas[name].(map[string]any)
	got, ok := schema["required"].([]string)
	if (!ok && schema["required"] != nil) || !slices.Equal(got, required) {
		a.t.Fatalf("%s required = %v, want %v", name, schema["required"], required)
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		a.t.Fatalf("%s missing properties", name)
	}
	for _, field := range fields {
		p, _ := props[field].(map[string]any)
		title, _ := p["title"].(string)
		if !HasHan(title) {
			a.t.Fatalf("%s.%s missing Chinese title: %q", name, field, title)
		}
	}
	for _, field := range writeOnly {
		p, _ := props[field].(map[string]any)
		if p["writeOnly"] != true {
			a.t.Fatalf("%s.%s must be writeOnly", name, field)
		}
	}
	return props
}
