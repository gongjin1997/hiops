package configcenter_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

func checkLabelMasterContracts(t *testing.T, specs []httpx.RouteSpec, doc openapi.Document) {
	t.Helper()
	const base = "/environments/{project}"
	type route struct{ model, success, permission, operation string }
	routes := map[string]route{
		"POST " + base + "/config-center/labels": {"ConfigLabelCreate", "201", "config.item:write", "postEnvironmentsProjectConfigCenterLabels"},
		"POST " + base + "/master-data":          {"MasterDataWrite", "201", "config.masterdata:write", "postEnvironmentsProjectMasterData"},
		"PUT " + base + "/master-data/{id}":      {"MasterDataWrite", "200", "config.masterdata:write", "putEnvironmentsProjectMasterDataId"},
	}
	match := func(s httpx.RouteSpec) bool { _, ok := routes[s.Method+" "+s.Pattern]; return ok }
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, match); len(issues) > 0 {
		t.Fatal(issues)
	}
	ref := func(content any) any {
		return content.(catalogDoc)["content"].(catalogDoc)["application/json"].(catalogDoc)["schema"].(catalogDoc)["$ref"]
	}
	count := 0
	for _, s := range specs {
		if !match(s) {
			continue
		}
		count++
		want := routes[s.Method+" "+s.Pattern]
		if s.EnvParam != "project" || s.Scope != httpx.ScopeEnvironment || s.Permission != want.permission || s.Request == nil || s.Response == nil || s.Idempotent {
			t.Fatalf("route metadata for %s", s.Pattern)
		}
		op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(catalogDoc)
		body := op["requestBody"].(catalogDoc)
		if op["operationId"] != want.operation || body["required"] != true || ref(body) != "#/components/schemas/"+want.model+"Request" {
			t.Fatal("wrong operation or request")
		}
		res := op["responses"].(catalogDoc)
		if ref(res[want.success]) != "#/components/schemas/"+want.model+"Response" || ref(res["400"]) != "#/components/schemas/ErrorEnvelope" || ref(res["422"]) != "#/components/schemas/ErrorEnvelope" {
			t.Fatal("wrong response")
		}
		for code := range res {
			if strings.HasPrefix(code, "2") && code != want.success {
				t.Fatalf("unexpected success %s", code)
			}
		}
	}
	if count != len(routes) {
		t.Fatal("missing write")
	}
	for _, path := range []string{"/config-center/labels/{id}", "/master-data/{id}"} {
		if _, ok := doc.Paths[base+path]["delete"].(catalogDoc)["requestBody"]; ok {
			t.Fatal("DELETE gained a body")
		}
	}
	nullable := map[string][]string{
		"ConfigLabelCreateRequest": {"environment", "description"},
		"MasterDataWriteRequest":   {"parentId", "code", "description"},
	}
	for model, attrs := range map[string][]string{
		"ConfigLabelCreateRequest":  {"name", "environment", "description"},
		"ConfigLabelCreateResponse": {"id", "confId", "name", "environment", "description", "appId", "lastUpdatedBy", "lastUpdatedDate"},
		"MasterDataWriteRequest":    {"sourceName", "sourceType", "code", "parentId", "description"},
		"MasterDataWriteResponse":   {"id", "sourceId", "sourceName", "sourceType", "parentId", "sourceParentId", "code", "description", "appId", "updatedBy", "createDate"},
	} {
		schema := doc.Components.Schemas[model].(catalogDoc)
		props := schema["properties"].(catalogDoc)
		if len(props) != len(attrs) {
			t.Fatalf("field count %s", model)
		}
		for _, key := range attrs {
			p := props[key].(catalogDoc)
			title, _ := p["title"].(string)
			if !strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				t.Fatalf("%s.%s title", model, key)
			}
			if slices.Contains(nullable[model], key) {
				if !reflect.DeepEqual(p["type"], []any{"string", "null"}) {
					t.Errorf("%s.%s must accept string and null", model, key)
				}
				desc, _ := p["description"].(string)
				if !strings.Contains(desc, "null") || !strings.Contains(desc, "空字符串") || model == "MasterDataWriteRequest" && !strings.Contains(desc, "清空") {
					t.Errorf("%s.%s missing normalization semantics", model, key)
				}
			} else if p["type"] != "string" {
				t.Errorf("%s.%s must remain string", model, key)
			}
			if key == "sourceType" && p["enum"] != nil {
				t.Fatal("custom types excluded")
			}
			if (key == "createDate" || key == "lastUpdatedDate") && p["format"] != "date-time" {
				t.Fatal("timestamp format")
			}
		}
		want := slices.Clone(attrs)
		if strings.HasSuffix(model, "Request") {
			if schema["additionalProperties"] != false {
				t.Fatal("missing strict decoding")
			}
			want = []string{"name"}
			if model == "MasterDataWriteRequest" {
				want = []string{"sourceName", "sourceType"}
			}
			for _, key := range want {
				p := props[key].(catalogDoc)
				if p["minLength"] != float64(1) || p["pattern"] != `\S` {
					t.Fatal("missing nonblank constraint")
				}
			}
		}
		var got []string
		for _, name := range schema["required"].([]any) {
			got = append(got, name.(string))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("required fields %s: %v", model, got)
		}
	}
}

func TestLabelMasterContractsOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	// Normalize the local arrays and numbers to the HTTP client's JSON types.
	raw, err := json.Marshal(doc)
	var decoded openapi.Document
	if err != nil || json.Unmarshal(raw, &decoded) != nil {
		t.Fatal("cannot decode document")
	}
	checkLabelMasterContracts(t, specs, decoded)
}

func TestLabelMasterContractsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var doc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, 200, &doc)
	checkLabelMasterContracts(t, h.Server.RegisteredAPIRoutes(), doc)
}
