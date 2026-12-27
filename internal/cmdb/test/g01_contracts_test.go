package cmdb_test

import (
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

func hasHanCMDB(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func cmdbRequiredStrings(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func TestCMDBDomainG01ContractsAndTitlesOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	if typos := openapi.CheckISS24Typos(doc); len(typos) != 0 {
		t.Fatalf("unexpected ISS-24 typos: %v", typos)
	}

	wantSchemas := map[string]struct {
		schema   string
		required []string
		optional bool
	}{
		"POST /environments/{project}/region-rules/reclassify/preview": {
			schema:   "CMDBRegionReclassifyRequest",
			optional: true,
		},
		"POST /environments/{project}/region-rules/reclassify/apply": {
			schema:   "CMDBRegionReclassifyRequest",
			optional: true,
		},
	}

	matchWrite := func(spec httpx.RouteSpec) bool {
		_, ok := wantSchemas[strings.ToUpper(spec.Method)+" "+spec.Pattern]
		return ok
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchWrite); len(problems) != 0 {
		t.Fatalf("ValidateDomainWriteContracts failed for cmdb domain: %v", problems)
	}

	// Ensure no duplicate package-prefixed schemas were emitted for shared POST/PUT structs.
	for _, dupName := range []string{"CatalogCMDBRegionReclassifyRequest"} {
		if _, dup := doc.Components.Schemas[dupName]; dup {
			t.Fatalf("unexpected duplicate schema %s", dupName)
		}
	}

	cmdbRoutes := []struct {
		method, path string
	}{
		{"GET", "/environments/{project}/region-rules"},
		{"POST", "/environments/{project}/region-rules"},
		{"PUT", "/environments/{project}/region-rules/{ruleId}"},
		{"DELETE", "/environments/{project}/region-rules/{ruleId}"},
		{"POST", "/environments/{project}/region-rules/reclassify/preview"},
		{"POST", "/environments/{project}/region-rules/reclassify/apply"},
		{"GET", "/environments/{project}/hosts"},
		{"POST", "/environments/{project}/hosts"},
		{"GET", "/environments/{project}/hosts/{hostId}"},
		{"GET", "/environments/{project}/hosts/{hostId}/history"},
		{"PUT", "/environments/{project}/hosts/{hostId}/lifecycle"},
		{"GET", "/environments/{project}/hosts/{hostId}/requests"},
		{"POST", "/environments/{project}/hosts/{hostId}/requests"},
		{"POST", "/environments/{project}/hosts/{hostId}/requests/{requestId}/return"},
	}

	for _, rt := range cmdbRoutes {
		op, ok := doc.Paths[rt.path][strings.ToLower(rt.method)].(map[string]any)
		if !ok {
			t.Fatalf("missing operation %s %s in OpenAPI", rt.method, rt.path)
		}
		summary, _ := op["summary"].(string)
		if !hasHanCMDB(summary) || summary == rt.method+" "+rt.path {
			t.Fatalf("%s %s missing Chinese summary: %q", rt.method, rt.path, summary)
		}
		if want, isWrite := wantSchemas[rt.method+" "+rt.path]; isWrite {
			rb := op["requestBody"].(map[string]any)
			if gotReq, _ := rb["required"].(bool); gotReq != !want.optional {
				t.Fatalf("%s %s requestBody.required = %v, want %v", rt.method, rt.path, gotReq, !want.optional)
			}
			ref := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
			if ref != "#/components/schemas/"+want.schema {
				t.Fatalf("%s %s schema $ref = %v, want %s", rt.method, rt.path, ref, want.schema)
			}
			def := doc.Components.Schemas[want.schema].(map[string]any)
			gotReq := cmdbRequiredStrings(def["required"])
			for _, field := range want.required {
				if !slices.Contains(gotReq, field) {
					t.Fatalf("schema %s missing required field %q (got %v)", want.schema, field, gotReq)
				}
			}
		}
	}

	// 资产系统账号和“运维作业 › 执行账号”重复，旧资产清单并进了主机台账：接口文档里不再有这些路径和请求结构。
	for _, path := range []string{"/environments/{project}/cmdb/system-accounts", "/environments/{project}/cmdb/system-accounts/{id}",
		"/environments/{project}/inventory", "/environments/{project}/inventory/commands", "/environments/{project}/operations"} {
		if _, ok := doc.Paths[path]; ok {
			t.Fatalf("removed path %s still in OpenAPI", path)
		}
	}
	for _, name := range []string{"CMDBSystemAccount", "CMDBSystemAccountRequest"} {
		if _, ok := doc.Components.Schemas[name]; ok {
			t.Fatalf("removed schema %s still in OpenAPI", name)
		}
	}
}
