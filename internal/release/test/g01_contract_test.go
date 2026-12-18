package release_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/release"
)

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func isReleaseRoute(spec httpx.RouteSpec) bool {
	switch spec.Pattern {
	case "/environments/{project}/software-packages/{sha512}",
		"/environments/{project}/releases",
		"/environments/{project}/releases/{release}",
		"/environments/{project}/releases/{release}/events",
		"/environments/{project}/releases/{release}/cancel",
		"/environments/{project}/releases/{release}/retry",
		"/environments/{project}/releases/{release}/rollback",
		"/environments/{project}/nodes",
		"/environments/{project}/nodes/{node}/offline",
		"/environments/{project}/nodes/{node}/rotate",
		"/environments/{project}/configs",
		"/environments/{project}/configs/{config}",
		"/environments/{project}/configs/{config}/versions",
		"/environments/{project}/artifacts",
		"/environments/{project}/artifacts/{artifact}/download",
		"/environments/{project}/changes",
		"/environments/{project}/changes/{change}":
		return true
	}
	return false
}

func TestReleaseG01OpenAPIContractsAndTitles(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()

	var matched []httpx.RouteSpec
	for _, spec := range specs {
		if isReleaseRoute(spec) {
			matched = append(matched, spec)
		}
	}
	if len(matched) != 21 {
		t.Fatalf("expected 21 release routes, got %d", len(matched))
	}

	wantJSONWrite := map[string]struct {
		schema   string
		required bool
	}{
		"POST /environments/{project}/releases":                    {schema: "ReleaseInput", required: true},
		"POST /environments/{project}/releases/{release}/retry":    {schema: "ReleaseActionConfirmRequest", required: false},
		"POST /environments/{project}/releases/{release}/rollback": {schema: "ReleaseActionConfirmRequest", required: false},
		"POST /environments/{project}/nodes":                       {schema: "ReleaseNodeCreateRequest", required: true},
		"POST /environments/{project}/configs":                     {schema: "ReleaseConfigCreateRequest", required: true},
		"PUT /environments/{project}/configs/{config}":             {schema: "ReleaseConfigUpdateRequest", required: true},
	}

	// Genuine no-body POST and non-JSON upload routes must NOT fabricate Request structs.
	noJSONBody := map[string]bool{
		"POST /environments/{project}/releases/{release}/cancel": true,
		"POST /environments/{project}/nodes/{node}/offline":      true,
		"POST /environments/{project}/nodes/{node}/rotate":       true,
		"PUT /environments/{project}/software-packages/{sha512}": true,
		"POST /environments/{project}/artifacts":                 true,
	}

	jsonWriteMatch := func(spec httpx.RouteSpec) bool {
		_, ok := wantJSONWrite[spec.Method+" "+spec.Pattern]
		return ok
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, jsonWriteMatch); len(problems) > 0 {
		t.Fatalf("release JSON write contract problems:\n%s", strings.Join(problems, "\n"))
	}

	for _, spec := range matched {
		key := spec.Method + " " + spec.Pattern
		item, ok := doc.Paths[spec.Pattern]
		if !ok {
			t.Fatalf("missing OpenAPI path %s", spec.Pattern)
		}
		op, ok := item[strings.ToLower(spec.Method)].(map[string]any)
		if !ok {
			t.Fatalf("missing OpenAPI operation %s", key)
		}
		summary, _ := op["summary"].(string)
		if strings.TrimSpace(summary) == "" || summary == key || !hasHan(summary) {
			t.Fatalf("%s missing Chinese summary: %q", key, summary)
		}
		if want, ok := wantJSONWrite[key]; ok {
			rb, _ := op["requestBody"].(map[string]any)
			req, _ := rb["required"].(bool)
			if req != want.required {
				t.Fatalf("%s requestBody.required = %v, want %v", key, req, want.required)
			}
			content, _ := rb["content"].(map[string]any)
			appJSON, _ := content["application/json"].(map[string]any)
			schema, _ := appJSON["schema"].(map[string]any)
			if schema["$ref"] != "#/components/schemas/"+want.schema {
				t.Fatalf("%s request schema = %#v, want %s", key, schema, want.schema)
			}
		}
		if noJSONBody[key] && spec.Request != nil && spec.RequestMediaType == "" {
			t.Fatalf("%s is a no-body/non-JSON endpoint and must not fabricate spec.Request", key)
		}
	}

	// Verify zero duplicate package-prefixed schemas.
	for name := range doc.Components.Schemas {
		if strings.HasPrefix(name, "ReleaseRelease") {
			t.Fatalf("unexpected duplicate prefixed schema %q", name)
		}
	}
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}
}

func TestReleaseG01RequestDecodeSemanticsOffline(t *testing.T) {
	mux := http.NewServeMux()
	svc := &release.Service{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-admin", Username: "admin"}, true
		},
		RecordAgentInventory: func(w http.ResponseWriter, r *http.Request) {},
	}
	svc.RegisterRoutes(mux)
	svc.RegisterCatalog(mux)
	svc.RegisterChanges(mux)

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{
			name:       "createNodeUnknownFieldRejected",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/nodes",
			body:       `{"name":"n1","environment":"staging","address":"192.0.2.10","unknown":true}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "createNodeMissingRequiredFields",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/nodes",
			body:       `{"name":"","environment":"staging","address":"192.0.2.10"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "createConfigMissingContentRejected",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/configs",
			body:       `{"name":"app.conf","environment":"staging"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "updateConfigUnknownFieldRejected",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/configs/cfg-1",
			body:       `{"expectedVersion":1,"content":"K=V","application":"app-a"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "updateConfigInvalidVersionRejected",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/configs/cfg-1",
			body:       `{"expectedVersion":0,"content":"K=V"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "createReleaseInvalidPackageFormat",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"packageFormat":"invalid-fmt","name":"r1","application":"demo","environment":"staging","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "createReleaseNegativeConcurrency",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","environment":"staging","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"],"maxConcurrentDownloads":-1}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "createReleaseUnknownFieldRejected",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","environment":"staging","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"],"extraField":1}`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("%s %s got %d, want %d (%s)", tc.method, tc.path, w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
}
