package gateway_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

func TestGatewayAllRouteContracts(t *testing.T) {
	const base = "/environments/{environment}/gateway"
	const invoke = base + "/invoke/{rule}"
	doc, specs := app.CollectOpenAPIWithSpecs()
	match := func(s httpx.RouteSpec) bool { return s.Pattern == base || strings.HasPrefix(s.Pattern, base+"/") }
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, match); len(issues) > 0 {
		t.Errorf("gateway contracts: %s", strings.Join(issues, "\n"))
	}
	hasHan := func(s string) bool {
		return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
	}
	var labels func(reflect.Type)
	labels = func(typ reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct {
			return
		}
		for field := range typ.Fields() {
			if !field.IsExported() || field.Tag.Get("json") == "-" {
				continue
			}
			if !hasHan(field.Tag.Get("label")) {
				t.Errorf("%s.%s missing Chinese label", typ, field.Name)
			}
			labels(field.Type)
		}
	}
	routes, writes := 0, 0
	for _, s := range specs {
		if !match(s) {
			continue
		}
		routes++
		op, ok := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(map[string]any)
		title, _ := op["summary"].(string)
		if !ok || !hasHan(s.Summary) || !hasHan(title) {
			t.Errorf("%s %s missing Chinese title", s.Method, s.Pattern)
		}
		rb, hasBody := op["requestBody"].(map[string]any)
		switch s.Method {
		case http.MethodGet, http.MethodDelete:
			if s.Request != nil || hasBody {
				t.Errorf("unexpected body for %s %s", s.Method, s.Pattern)
			}
		case http.MethodPost, http.MethodPut, http.MethodPatch:
			writes++
			if !hasBody || s.Request == nil || rb["required"] != true {
				t.Errorf("missing required body for %s %s", s.Method, s.Pattern)
				continue
			}
			if s.Pattern == invoke {
				if _, ok := s.Request.(json.RawMessage); !ok {
					t.Error("invoke should accept raw JSON")
				}
			} else {
				labels(reflect.TypeOf(s.Request))
			}
		}
	}
	if routes != 23 || writes != 11 {
		t.Fatalf("checked %d gateway routes, %d writes", routes, writes)
	}
	// Check the same JSON representation seen by an OpenAPI client.
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Paths map[string]map[string]struct {
			Parameters  []struct{ Name, In string }
			RequestBody struct {
				Content map[string]struct {
					Schema struct {
						Ref string `json:"$ref"`
					}
				}
			}
		}
		Components struct {
			Schemas map[string]struct {
				Title string
				OneOf []struct{ Type string }
			}
		}
	}
	if err = json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	ref := wire.Paths[invoke]["post"].RequestBody.Content["application/json"].Schema.Ref
	schema := wire.Components.Schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
	kinds := map[string]bool{}
	for _, m := range schema.OneOf {
		kinds[m.Type] = true
	}
	if !hasHan(schema.Title) || !reflect.DeepEqual(kinds, map[string]bool{"object": true, "array": true, "number": true, "string": true, "boolean": true, "null": true}) {
		t.Errorf("unexpected invoke body %s: %v", ref, kinds)
	}
	const invokeType = "export type GatewayInvokeJSON = { [key: string]: GatewayInvokeJSON } | GatewayInvokeJSON[] | string | number | boolean | null;"
	if !strings.Contains(openapi.GenerateTypeScript(doc), invokeType) {
		t.Error("gateway invoke type must accept every JSON value, including null")
	}
	params := map[string]bool{}
	for _, p := range wire.Paths[base+"/rules/{id}/monitor"]["get"].Parameters {
		if p.In == "query" {
			params[p.Name] = true
		}
	}
	if !params["from"] || !params["to"] {
		t.Error("missing monitor time parameters")
	}
}

func TestGatewayInvokeJSONPostgres(t *testing.T) {
	h := newGatewayFixture(t)
	// Valid JSON reaches rule lookup. A missing rule never contacts an upstream.
	const path = "/api/v1/environments/main/gateway/invoke/absent"
	for _, payload := range []string{`{"n":1}`, `[1,null]`, `"hello"`, "3.14", "true", "null"} {
		if status := h.send("POST", path, payload).Code; status != http.StatusNotFound {
			t.Errorf("JSON %s status=%d", payload, status)
		}
	}
	for _, payload := range []string{"", "{}{}", "{", `"` + strings.Repeat("a", 1<<20) + `"`} {
		if status := h.send("POST", path, payload).Code; status != http.StatusUnprocessableEntity {
			t.Errorf("bad JSON of length %d status=%d", len(payload), status)
		}
	}
	if h.attempts != 0 {
		t.Fatal("unexpected forwarding")
	}
}
