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

	"hiops/internal/app"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	"hiops/internal/testkit/contracttest"
)

func TestConfigCenterDomainG01ContractsAndTitlesOffline(t *testing.T) {
	raw, specs := app.CollectOpenAPIWithSpecs()
	doc := contracttest.New(t, raw, specs)
	doc.Operation("POST /environments/{environment}/config-center/items/{id}/reveal")
	doc.Operation("GET /environments/{environment}/dictionaries")
	doc.Operation("GET /environments/{environment}/dictionaries/export")
	doc.Operation("POST /environments/{environment}/dictionaries/import")
	doc.Request("POST /environments/{environment}/dictionaries", "ConfigDictionaryCreateRequest", true, "namespace", "code")
	doc.Request("PUT /environments/{environment}/dictionaries/{id}", "ConfigDictionaryUpdateRequest", true)
	doc.Operation("DELETE /environments/{environment}/dictionaries/{id}")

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
