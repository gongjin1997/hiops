package configcenter_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/envapi"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

func hasHanConfig(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func configRequiredStrings(raw any) []string {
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

func TestConfigCenterDomainG01ContractsAndTitlesOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	if typos := openapi.CheckISS24Typos(doc); len(typos) != 0 {
		t.Fatalf("unexpected ISS-24 typos: %v", typos)
	}

	wantSchemas := map[string]struct {
		schema   string
		required []string
	}{
		"POST /environments/{environment}/dictionaries": {
			schema:   "ConfigDictionaryCreateRequest",
			required: []string{"namespace", "code"},
		},
		"PUT /environments/{environment}/dictionaries/{id}": {
			schema: "ConfigDictionaryUpdateRequest",
		},
	}

	matchWrite := func(spec httpx.RouteSpec) bool {
		_, ok := wantSchemas[strings.ToUpper(spec.Method)+" "+spec.Pattern]
		return ok
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchWrite); len(problems) != 0 {
		t.Fatalf("ValidateDomainWriteContracts failed for configcenter dictionaries: %v", problems)
	}

	routes := []struct {
		method, path string
	}{
		{"GET", "/environments/{environment}/config-files/fetch"},
		{"POST", "/environments/{environment}/config-center/items/{id}/reveal"},
		{"GET", "/environments/{environment}/dictionaries"},
		{"GET", "/environments/{environment}/dictionaries/export"},
		{"POST", "/environments/{environment}/dictionaries/import"},
		{"POST", "/environments/{environment}/dictionaries"},
		{"PUT", "/environments/{environment}/dictionaries/{id}"},
		{"DELETE", "/environments/{environment}/dictionaries/{id}"},
	}

	for _, rt := range routes {
		op, ok := doc.Paths[rt.path][strings.ToLower(rt.method)].(map[string]any)
		if !ok {
			t.Fatalf("missing operation %s %s in OpenAPI", rt.method, rt.path)
		}
		summary, _ := op["summary"].(string)
		if !hasHanConfig(summary) || summary == rt.method+" "+rt.path {
			t.Fatalf("%s %s missing Chinese summary: %q", rt.method, rt.path, summary)
		}
		if want, isWrite := wantSchemas[rt.method+" "+rt.path]; isWrite {
			rb := op["requestBody"].(map[string]any)
			if req, _ := rb["required"].(bool); !req {
				t.Fatalf("%s %s requestBody.required = false, want true", rt.method, rt.path)
			}
			ref := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
			if ref != "#/components/schemas/"+want.schema {
				t.Fatalf("%s %s schema $ref = %v, want %s", rt.method, rt.path, ref, want.schema)
			}
			def := doc.Components.Schemas[want.schema].(map[string]any)
			gotReq := configRequiredStrings(def["required"])
			for _, field := range want.required {
				if !slices.Contains(gotReq, field) {
					t.Fatalf("schema %s missing required field %q (got %v)", want.schema, field, gotReq)
				}
			}
		}
	}

	// Verify bodyless reveal and multipart binary import routes do NOT declare fabricated JSON schemas.
	for _, p := range []string{
		"/environments/{environment}/config-center/items/{id}/reveal",
		"/environments/{environment}/dictionaries/import",
	} {
		op := doc.Paths[p]["post"].(map[string]any)
		if strings.HasSuffix(p, "/reveal") {
			if _, ok := op["requestBody"]; ok {
				t.Fatal("reveal must not have a request body")
			}
			continue
		}
		content := op["requestBody"].(map[string]any)["content"].(map[string]any)
		if content["application/json"] != nil || content["multipart/form-data"] == nil {
			t.Fatalf("unexpected workbook media: %v", content)
		}
	}
}

func TestDictionaryCreateAndImportSemanticsG05Synthetic(t *testing.T) {
	svc := configcenter.DictionaryAPI{API: envapi.API{
		OpenEnvDB: func(context.Context, string) (*sql.DB, error) { return nil, nil },
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, _ perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-op", Name: "合成实施员"}, true
		},
	}}

	// 1. Invalid namespace and code return 422 VALIDATION_FAILED with details.fields.
	raw, _ := json.Marshal(configcenter.ConfigDictionaryCreateRequest{
		Namespace: "invalid-ns",
		Code:      "0",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/env-synth/dictionaries", bytes.NewReader(raw))
	req.SetPathValue("environment", "env-synth")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	svc.Create(w, req)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("Create invalid fields status = %d, want 422; body=%s", w.Code, w.Body.String())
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
		t.Fatalf("decode envelope: %v", err)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("error.code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
	}
	got := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		got = append(got, f.Field)
	}
	for _, want := range []string{"namespace", "code"} {
		if !slices.Contains(got, want) {
			t.Fatalf("Create missing field error %q in %v", want, got)
		}
	}

	// 2. Import rejects non-multipart JSON body with field=file, proving multipart .xlsx semantics.
	impReq := httptest.NewRequest(http.MethodPost, "/api/v1/environments/env-synth/dictionaries/import?namespace=platform", strings.NewReader(`{}`))
	impReq.SetPathValue("environment", "env-synth")
	impReq.Header.Set("Content-Type", "application/json")
	impW := httptest.NewRecorder()
	svc.Import(impW, impReq)
	if impW.Code != http.StatusUnprocessableEntity {
		t.Fatalf("Import non-multipart status = %d, want 422; body=%s", impW.Code, impW.Body.String())
	}
	if !strings.Contains(impW.Body.String(), `"field":"file"`) {
		t.Fatalf("Import non-multipart expected file field error, got %s", impW.Body.String())
	}
}
