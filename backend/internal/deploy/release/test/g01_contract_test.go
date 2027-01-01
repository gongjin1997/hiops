package release_test

import (
	"hiops/internal/configcenter"
	"hiops/internal/envapi"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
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
	case "/environments/{environment}/deploy/records",
		"/environments/{environment}/artifacts/{artifact}/archive",
		"/environments/{environment}/artifacts/register",
		"/environments/{environment}/artifacts/uploads",
		"/environments/{environment}/artifacts/uploads/{upload}/parts/{offset}/{sha256}",
		"/environments/{environment}/artifacts/uploads/{upload}",
		"/environments/{environment}/releases",
		"/environments/{environment}/releases/{release}",
		"/environments/{environment}/releases/{release}/events",
		"/environments/{environment}/releases/{release}/cancel",
		"/environments/{environment}/releases/{release}/retry",
		"/environments/{environment}/releases/{release}/rollback",
		"/environments/{environment}/nodes",
		"/environments/{environment}/nodes/{node}/offline",
		"/environments/{environment}/nodes/{node}/rotate",
		"/environments/{environment}/config-center/files",
		"/environments/{environment}/config-center/files/{config}",
		"/environments/{environment}/config-center/files/{config}/versions",
		"/environments/{environment}/artifacts",
		"/environments/{environment}/artifacts/{artifact}/download":
		return true
	}
	return false
}

func TestReleaseG01OpenAPIContractsAndTitles(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()

	batch, _ := doc.Components.Schemas["ReleaseEventBatch"].(map[string]any)
	required, _ := batch["required"].([]string)
	for _, key := range []string{"items", "next", "latest", "hasMore"} {
		if !slices.Contains(required, key) {
			t.Fatalf("事件分页响应缺少必填字段 %s: %v", key, required)
		}
	}

	var matched []httpx.RouteSpec
	for _, spec := range specs {
		if isReleaseRoute(spec) {
			matched = append(matched, spec)
		}
	}
	if _, old := doc.Paths["/environments/{environment}/releases"]["get"]; old {
		t.Fatal("发布列表应由 /deploy/records 统一提供")
	}
	if len(matched) != 24 {
		t.Fatalf("expected 24 release routes, got %d", len(matched))
	}

	wantJSONWrite := map[string]struct {
		schema   string
		required bool
	}{
		"POST /environments/{environment}/artifacts/uploads":            {schema: "StartUpload", required: true},
		"POST /environments/{environment}/artifacts/register":           {schema: "ReleaseRegistration", required: true},
		"POST /environments/{environment}/artifacts/{artifact}/archive": {schema: "UploadReference", required: true},
		"POST /environments/{environment}/releases":                     {schema: "ReleaseCreateRequest", required: true},
		"POST /environments/{environment}/releases/{release}/retry":     {schema: "ReleaseActionConfirmRequest", required: true},
		"POST /environments/{environment}/releases/{release}/rollback":  {schema: "ReleaseActionConfirmRequest", required: true},
		"POST /environments/{environment}/nodes":                        {schema: "ReleaseNodeCreateRequest", required: true},
		"POST /environments/{environment}/config-center/files":          {schema: "ConfigFileCreateRequest", required: true},
		"PUT /environments/{environment}/config-center/files/{config}":  {schema: "ConfigFileUpdateRequest", required: true},
	}

	// Genuine no-body POST and non-JSON upload routes must NOT fabricate Request structs.
	noJSONBody := map[string]bool{
		"PUT /environments/{environment}/artifacts/uploads/{upload}/parts/{offset}/{sha256}": true,
		"DELETE /environments/{environment}/artifacts/uploads/{upload}":                      true,
		"POST /environments/{environment}/releases/{release}/cancel":                         true,
		"POST /environments/{environment}/nodes/{node}/offline":                              true,
		"POST /environments/{environment}/nodes/{node}/rotate":                               true,
		"PUT /environments/{environment}/artifacts/{artifact}/archive":                       true,
		"POST /environments/{environment}/artifacts":                                         true,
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

	for _, test := range []struct {
		schema  string
		confirm bool
	}{{"ReleaseCreateRequest", true}, {"ReleaseInput", false}} {
		schema, _ := doc.Components.Schemas[test.schema].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props["confirmEnvironment"]; ok != test.confirm || props["nodeIds"] == nil || props["application"] == nil {
			t.Fatalf("%s: unexpected release fields: %v", test.schema, props)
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
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minimum perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-admin", Username: "admin"}, true
		},
	}
	svc.RegisterRoutes(mux)
	svc.RegisterCatalog(mux)
	configcenter.API{API: envapi.API{ProjectAuth: svc.ProjectAuth, DB: nil}}.Register(mux)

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
			body:       `{"name":"n1","address":"192.0.2.10","unknown":true}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "createNodeMissingRequiredFields",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/nodes",
			body:       `{"name":"","address":"192.0.2.10"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "createConfigMissingUploadRejected",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/config-center/files",
			body:       `{"name":"app.conf"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "updateConfigUnknownFieldRejected",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/config-center/files/cfg-1",
			body:       `{"expectedVersion":1,"uploadId":"received","application":"app-a"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "updateConfigInvalidVersionRejected",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/config-center/files/cfg-1",
			body:       `{"expectedVersion":0,"uploadId":"received"}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "createReleaseInvalidPackageFormat",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"packageFormat":"invalid-fmt","name":"r1","application":"demo","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "createReleaseNegativeConcurrency",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"],"maxConcurrentDownloads":-1}`,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "createReleaseUnknownFieldRejected",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"],"extraField":1}`,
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
