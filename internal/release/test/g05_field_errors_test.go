package release_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/release"
)

func TestReleaseG05FieldErrorsContractOffline(t *testing.T) {
	mux := http.NewServeMux()
	svc := &release.Service{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-admin", Username: "admin"}, true
		},
		RecordAgentInventory: func(w http.ResponseWriter, r *http.Request) {},
	}
	svc.RegisterRoutes(mux)
	svc.RegisterCatalog(mux)

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
		wantFields []string
	}{
		{
			name:       "createNodeBlankFields",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/nodes",
			body:       `{"name":"","environment":"","address":""}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"name", "environment", "address"},
		},
		{
			name:       "createConfigMissingContent",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/configs",
			body:       `{"name":"","environment":"staging"}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"name", "content"},
		},
		{
			name:       "updateConfigInvalidVersionAndMissingContent",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/configs/cfg-1",
			body:       `{"expectedVersion":0}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"expectedVersion", "content"},
		},
		{
			name:       "createReleaseInvalidPackageFormat",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"packageFormat":"bad","name":"r1","application":"demo","environment":"staging","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"packageFormat"},
		},
		{
			name:       "createReleaseNegativeConcurrency",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","environment":"staging","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"],"maxConcurrentDownloads":-1,"maxConcurrentInstalls":-2}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"maxConcurrentDownloads", "maxConcurrentInstalls"},
		},
		{
			name:       "createReleaseBlankName",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":" ","application":"demo","environment":"staging","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"name"},
		},
		{
			name:       "createReleaseBadApplication",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"-bad","environment":"staging","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"application"},
		},
		{
			name:       "createReleaseBadEnvironment",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","environment":"a/b","artifactId":"a1","configVersionId":"c1","nodeIds":["n1"]}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"environment"},
		},
		{
			name:       "createReleaseMissingArtifact",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","environment":"staging","artifactId":"","configVersionId":"c1","nodeIds":["n1"]}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"artifactId"},
		},
		{
			name:       "createReleaseMissingConfigVersion",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","environment":"staging","artifactId":"a1","configVersionId":"","nodeIds":["n1"]}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"configVersionId"},
		},
		{
			name:       "createReleaseEmptyNodes",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/releases",
			body:       `{"name":"r1","application":"demo","environment":"staging","artifactId":"a1","configVersionId":"c1","nodeIds":[]}`,
			wantStatus: http.StatusBadRequest,
			wantFields: []string{"nodeIds"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("HTTP %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var env struct {
				Error struct {
					Code    string `json:"code"`
					Details struct {
						Fields []httpx.FieldError `json:"fields"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error body %s: %v", rec.Body.String(), err)
			}
			if env.Error.Code != httpx.ErrCodeValidationFailed {
				t.Fatalf("code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
			}
			got := map[string]bool{}
			for _, f := range env.Error.Details.Fields {
				if f.Field == "" || strings.TrimSpace(f.Message) == "" {
					t.Fatalf("empty field error item: %+v", f)
				}
				got[f.Field] = true
			}
			for _, wf := range tc.wantFields {
				if !got[wf] {
					t.Fatalf("missing field %q in details.fields=%+v (body=%s)", wf, env.Error.Details.Fields, rec.Body.String())
				}
			}
		})
	}
}
