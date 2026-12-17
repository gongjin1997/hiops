package cmdb_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/cmdb"
	"hiops/internal/cmdb/catalog"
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
		"POST /environments/{project}/inventory/commands": {
			schema:   "CMDBInventoryCommandRequest",
			required: []string{"action", "reason"},
		},
		"POST /environments/{project}/region-rules/reclassify/preview": {
			schema:   "CMDBRegionReclassifyRequest",
			optional: true,
		},
		"POST /environments/{project}/region-rules/reclassify/apply": {
			schema:   "CMDBRegionReclassifyRequest",
			optional: true,
		},
		"POST /environments/{project}/cmdb/system-accounts": {
			schema:   "CMDBSystemAccountRequest",
			required: []string{"username"},
		},
		"PUT /environments/{project}/cmdb/system-accounts/{id}": {
			schema:   "CMDBSystemAccountRequest",
			required: []string{"username"},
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
	for _, dupName := range []string{"CatalogCMDBSystemAccountRequest", "CatalogCMDBRegionReclassifyRequest"} {
		if _, dup := doc.Components.Schemas[dupName]; dup {
			t.Fatalf("unexpected duplicate schema %s", dupName)
		}
	}

	cmdbRoutes := []struct {
		method, path string
	}{
		{"GET", "/environments/{project}/inventory"},
		{"POST", "/environments/{project}/inventory/commands"},
		{"GET", "/environments/{project}/inventory/{object}/history"},
		{"GET", "/environments/{project}/operations"},
		{"GET", "/environments/{project}/region-rules"},
		{"POST", "/environments/{project}/region-rules"},
		{"PUT", "/environments/{project}/region-rules/{ruleId}"},
		{"DELETE", "/environments/{project}/region-rules/{ruleId}"},
		{"POST", "/environments/{project}/region-rules/reclassify/preview"},
		{"POST", "/environments/{project}/region-rules/reclassify/apply"},
		{"GET", "/environments/{project}/hosts"},
		{"POST", "/environments/{project}/hosts"},
		{"GET", "/environments/{project}/hosts/{hostId}"},
		{"PUT", "/environments/{project}/hosts/{hostId}/lifecycle"},
		{"GET", "/environments/{project}/hosts/{hostId}/requests"},
		{"POST", "/environments/{project}/hosts/{hostId}/requests"},
		{"POST", "/environments/{project}/hosts/{hostId}/requests/{requestId}/return"},
		{"GET", "/environments/{project}/cmdb/system-accounts"},
		{"POST", "/environments/{project}/cmdb/system-accounts"},
		{"PUT", "/environments/{project}/cmdb/system-accounts/{id}"},
		{"DELETE", "/environments/{project}/cmdb/system-accounts/{id}"},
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

	// Verify writeOnly on CMDBSystemAccountRequest.password.
	acctProps := doc.Components.Schemas["CMDBSystemAccountRequest"].(map[string]any)["properties"].(map[string]any)
	if wo, _ := acctProps["password"].(map[string]any)["writeOnly"].(bool); !wo {
		t.Fatalf("CMDBSystemAccountRequest.password must declare writeOnly=true")
	}

	// Verify nested CMDBInventoryField schema is domain-prefixed with Chinese labels.
	invProps := doc.Components.Schemas["CMDBInventoryCommandRequest"].(map[string]any)["properties"].(map[string]any)
	fieldItemsRef := invProps["fields"].(map[string]any)["items"].(map[string]any)["$ref"]
	if fieldItemsRef != "#/components/schemas/CMDBInventoryField" {
		t.Fatalf("fields items $ref = %v, want CMDBInventoryField", fieldItemsRef)
	}
	nestedProps := doc.Components.Schemas["CMDBInventoryField"].(map[string]any)["properties"].(map[string]any)
	for name, raw := range nestedProps {
		title, _ := raw.(map[string]any)["title"].(string)
		if !hasHanCMDB(title) {
			t.Fatalf("CMDBInventoryField.%s missing Chinese title: %q", name, title)
		}
	}
}

func TestCMDBSystemAccountAndInventoryCommandG05Synthetic(t *testing.T) {
	reg := httpx.NewRouteRegistry("", nil)
	mux := http.NewServeMux()
	allowOp := func(w http.ResponseWriter, r *http.Request, _ string) (httpx.Actor, bool) {
		return httpx.Actor{ID: "synthetic-op", Username: "synthetic-op", Role: "operator"}, true
	}
	catalog.V1API{
		Routes:      reg,
		ProjectAuth: allowOp,
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) {
			return nil, "synthetic-app", nil
		},
	}.RegisterRoutes(mux)
	(&cmdb.NativeService{
		Routes:      reg,
		ProjectAuth: allowOp,
	}).RegisterNativeRoutes(mux)

	assertField := func(method, path string, body any, wantField string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "synth-key-1")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s %s status = %d, want 422; body=%s", method, path, w.Code, w.Body.String())
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error envelope: %v", err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("error.code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
		}
		found := false
		for _, f := range env.Error.Details.Fields {
			if f.Field == wantField {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s %s missing field %q in %+v", method, path, wantField, env.Error.Details.Fields)
		}
	}

	assertField(http.MethodPost, "/api/v1/environments/env-synth/cmdb/system-accounts", catalog.CMDBSystemAccountRequest{
		Username: "   ",
		Password: "synthetic-placeholder-not-real",
	}, "username")
	assertField(http.MethodPut, "/api/v1/environments/env-synth/cmdb/system-accounts/acct-1", catalog.CMDBSystemAccountRequest{
		Username: "",
	}, "username")
	assertField(http.MethodPost, "/api/v1/environments/env-synth/inventory/commands", cmdb.CMDBInventoryCommandRequest{
		Action: "unknown.action",
		Reason: "synthetic-reason",
	}, "action")
	assertField(http.MethodPost, "/api/v1/environments/env-synth/inventory/commands", cmdb.CMDBInventoryCommandRequest{
		Action: "asset.create",
		Reason: "",
	}, "reason")
}
