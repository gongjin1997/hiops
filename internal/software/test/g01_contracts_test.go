package software_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/software"
)

func hasHanSoftware(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func softwareRequiredStrings(raw any) []string {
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

func TestSoftwareDomainG01ContractsAndTitlesOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	if typos := openapi.CheckISS24Typos(doc); len(typos) != 0 {
		t.Fatalf("unexpected ISS-24 typos: %v", typos)
	}

	matchWrite := func(spec httpx.RouteSpec) bool {
		return strings.ToUpper(spec.Method) == http.MethodPost && spec.Pattern == "/environments/{project}/software-artifacts"
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchWrite); len(problems) != 0 {
		t.Fatalf("ValidateDomainWriteContracts failed for software-artifacts: %v", problems)
	}

	routes := []struct {
		method, path string
	}{
		{"GET", "/environments/{project}/software-artifacts"},
		{"GET", "/environments/{project}/software-artifacts/{id}"},
		{"POST", "/environments/{project}/software-artifacts"},
		{"DELETE", "/environments/{project}/software-artifacts/{id}"},
	}

	for _, rt := range routes {
		op, ok := doc.Paths[rt.path][strings.ToLower(rt.method)].(map[string]any)
		if !ok {
			t.Fatalf("missing operation %s %s in OpenAPI", rt.method, rt.path)
		}
		summary, _ := op["summary"].(string)
		if !hasHanSoftware(summary) || summary == rt.method+" "+rt.path {
			t.Fatalf("%s %s missing Chinese summary: %q", rt.method, rt.path, summary)
		}
	}

	postOp := doc.Paths["/environments/{project}/software-artifacts"]["post"].(map[string]any)
	rb := postOp["requestBody"].(map[string]any)
	if req, _ := rb["required"].(bool); !req {
		t.Fatalf("POST /software-artifacts requestBody.required = false, want true")
	}
	ref := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
	if ref != "#/components/schemas/SoftwareArtifactCreateRequest" {
		t.Fatalf("POST /software-artifacts schema $ref = %v, want SoftwareArtifactCreateRequest", ref)
	}
	def := doc.Components.Schemas["SoftwareArtifactCreateRequest"].(map[string]any)
	gotReq := softwareRequiredStrings(def["required"])
	for _, field := range []string{"name", "storageLocation"} {
		if !slices.Contains(gotReq, field) {
			t.Fatalf("SoftwareArtifactCreateRequest missing required field %q (got %v)", field, gotReq)
		}
	}
	responses := postOp["responses"].(map[string]any)
	if _, ok := responses["201"]; !ok {
		t.Fatalf("POST /software-artifacts should declare 201 response")
	}
}

func TestSoftwareArtifactCreateValidationCompatSynthetic(t *testing.T) {
	svc := software.UnifiedArtifactService{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, _ string) (string, bool) {
			return "synthetic-op", true
		},
	}

	for _, tc := range []struct {
		name string
		body software.SoftwareArtifactCreateRequest
	}{
		{
			name: "missing_required_name_and_location",
			body: software.SoftwareArtifactCreateRequest{},
		},
		{
			name: "legacy_external_source_rejected",
			body: software.SoftwareArtifactCreateRequest{
				Name:            "demo.tgz",
				StorageLocation: "env-synth/demo.tgz",
				Source:          httpx.LegacyExternalArtifactSource,
			},
		},
		{
			name: "negative_size_rejected",
			body: software.SoftwareArtifactCreateRequest{
				Name:            "demo.tgz",
				StorageLocation: "env-synth/demo.tgz",
				SizeBytes:       -1,
			},
		},
		{
			name: "release_artifact_type_rejected",
			body: software.SoftwareArtifactCreateRequest{
				ArtifactType:    software.ArtifactTypeRelease,
				Name:            "demo.tgz",
				StorageLocation: "env-synth/demo.tgz",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.body)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/env-synth/software-artifacts", bytes.NewReader(raw))
			req.SetPathValue("project", "env-synth")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			svc.Create(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d, want 400 (compat preserved); body=%s", tc.name, w.Code, w.Body.String())
			}
		})
	}
}
