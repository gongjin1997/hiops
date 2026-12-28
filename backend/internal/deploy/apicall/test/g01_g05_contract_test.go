package apicall_test

import (
	"context"
	"encoding/json"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/deploy/apicall"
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

func TestAPICallG01OpenAPIContractsWriteOnlyAndBodylessDelete(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	match := func(spec httpx.RouteSpec) bool {
		return strings.Contains(spec.Pattern, "/api-call-rules")
	}

	var matched []httpx.RouteSpec
	for _, spec := range specs {
		if match(spec) {
			matched = append(matched, spec)
		}
	}
	if len(matched) != 4 {
		t.Fatalf("expected 4 api-call-rules routes, got %d", len(matched))
	}

	if problems := openapi.ValidateDomainWriteContracts(specs, doc, match); len(problems) > 0 {
		t.Fatalf("api-call-rules write contract problems:\n%s", strings.Join(problems, "\n"))
	}

	for _, spec := range matched {
		item, ok := doc.Paths[spec.Pattern]
		if !ok {
			t.Fatalf("missing OpenAPI path %s", spec.Pattern)
		}
		op, ok := item[strings.ToLower(spec.Method)].(map[string]any)
		if !ok {
			t.Fatalf("missing OpenAPI operation %s %s", spec.Method, spec.Pattern)
		}
		summary, _ := op["summary"].(string)
		if strings.TrimSpace(summary) == "" || summary == spec.Method+" "+spec.Pattern || !hasHan(summary) {
			t.Fatalf("%s %s missing Chinese summary: %q", spec.Method, spec.Pattern, summary)
		}
		switch spec.Method {
		case http.MethodPost, http.MethodPut:
			rb, _ := op["requestBody"].(map[string]any)
			if req, _ := rb["required"].(bool); !req {
				t.Fatalf("%s %s expected required requestBody", spec.Method, spec.Pattern)
			}
			content, _ := rb["content"].(map[string]any)
			appJSON, _ := content["application/json"].(map[string]any)
			schema, _ := appJSON["schema"].(map[string]any)
			if schema["$ref"] != "#/components/schemas/APICallRuleInput" {
				t.Fatalf("%s %s request schema = %#v, want APICallRuleInput", spec.Method, spec.Pattern, schema)
			}
		case http.MethodDelete:
			if _, hasBody := op["requestBody"]; hasBody {
				t.Fatalf("DELETE %s must remain bodyless, got requestBody=%#v", spec.Pattern, op["requestBody"])
			}
		}
	}

	// Verify APICallCredentials secret fields carry writeOnly: true and Chinese titles.
	credSchema, ok := doc.Components.Schemas["APICallCredentials"].(map[string]any)
	if !ok {
		t.Fatalf("missing APICallCredentials schema")
	}
	credProps, _ := credSchema["properties"].(map[string]any)
	for _, secretField := range []string{"token", "password", "secret"} {
		prop, ok := credProps[secretField].(map[string]any)
		if !ok {
			t.Fatalf("APICallCredentials missing field %q", secretField)
		}
		if wo, _ := prop["writeOnly"].(bool); !wo {
			t.Fatalf("APICallCredentials.%s must set writeOnly: true, got %#v", secretField, prop)
		}
		if title, _ := prop["title"].(string); !hasHan(title) {
			t.Fatalf("APICallCredentials.%s missing Chinese title: %q", secretField, title)
		}
	}

	// Verify no duplicate package-prefixed schemas were generated.
	for name := range doc.Components.Schemas {
		if strings.HasPrefix(name, "Apicall") {
			t.Fatalf("unexpected duplicate prefixed schema %q", name)
		}
	}
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}
}

func TestAPICallG05FieldErrorsAndHTTPValidation(t *testing.T) {
	// 1) Unit checks on NormalizeInput returning structured *httpx.FieldErrors.
	unitCases := []struct {
		name      string
		input     apicall.APICallRuleInput
		wantField string
	}{
		{
			name:      "emptyName",
			input:     apicall.APICallRuleInput{Name: " ", HTTPSPrefix: "https://api.example.invalid/v1/", AuthType: apicall.AuthTypeNone},
			wantField: "name",
		},
		{
			name:      "nonHTTPSPrefix",
			input:     apicall.APICallRuleInput{Name: "rule-1", HTTPSPrefix: "http://api.example.invalid/v1/", AuthType: apicall.AuthTypeNone},
			wantField: "httpsPrefix",
		},
		{
			name:      "badAuthType",
			input:     apicall.APICallRuleInput{Name: "rule-1", HTTPSPrefix: "https://api.example.invalid/v1/", AuthType: "custom"},
			wantField: "authType",
		},
		{
			name:      "bearerMissingToken",
			input:     apicall.APICallRuleInput{Name: "rule-1", HTTPSPrefix: "https://api.example.invalid/v1/", AuthType: apicall.AuthTypeBearer},
			wantField: "credentials.token",
		},
		{
			name:      "basicMissingUsername",
			input:     apicall.APICallRuleInput{Name: "rule-1", HTTPSPrefix: "https://api.example.invalid/v1/", AuthType: apicall.AuthTypeBasic, Credentials: apicall.APICallCredentials{Password: "synthetic-cred-fixture"}},
			wantField: "credentials.username",
		},
		{
			name:      "basicMissingPassword",
			input:     apicall.APICallRuleInput{Name: "rule-1", HTTPSPrefix: "https://api.example.invalid/v1/", AuthType: apicall.AuthTypeBasic, Credentials: apicall.APICallCredentials{Username: "deployer"}},
			wantField: "credentials.password",
		},
		{
			name:      "hmacMissingSecret",
			input:     apicall.APICallRuleInput{Name: "rule-1", HTTPSPrefix: "https://api.example.invalid/v1/", AuthType: apicall.AuthTypeHMACSHA256},
			wantField: "credentials.secret",
		},
	}
	for _, tc := range unitCases {
		t.Run("unit/"+tc.name, func(t *testing.T) {
			in := tc.input
			err := apicall.NormalizeInput(&in, true)
			fe, ok := httpx.AsFieldErrors(err)
			if !ok {
				t.Fatalf("expected *httpx.FieldErrors, got %T (%v)", err, err)
			}
			found := false
			for _, item := range fe.List() {
				if item.Field == tc.wantField && item.Message != "" {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected field %q in %+v", tc.wantField, fe.List())
			}
		})
	}

	// 2) Synthetic HTTP handler verification without any database or network.
	mux := http.NewServeMux()
	svc := apicall.APIService{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minimum perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-admin", Username: "admin"}, true
		},
		OpenEnvScope: func(ctx context.Context, project string) (apicall.EnvScope, error) {
			t.Fatalf("OpenEnvScope should not be called on invalid form input")
			return apicall.EnvScope{}, nil
		},
	}
	svc.RegisterRoutes(mux)

	t.Run("http/malformedJSON400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/api-call-rules", strings.NewReader("{"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("got %d, want 400: %s", w.Code, w.Body.String())
		}
	})

	t.Run("http/createG05FieldErrors422", func(t *testing.T) {
		payload := `{"name":"rule-bearer","httpsPrefix":"https://api.example.invalid/v1/","authType":"bearer","credentials":{}}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/api-call-rules", strings.NewReader(payload))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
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
		if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) == 0 || env.Error.Details.Fields[0].Field != "credentials.token" {
			t.Fatalf("unexpected 422 payload: %+v", env)
		}
	})

	t.Run("http/updateG05FieldErrors422", func(t *testing.T) {
		payload := `{"name":"rule-put","httpsPrefix":"http://insecure.example.invalid/v1/","authType":"none"}`
		req := httptest.NewRequest(http.MethodPut, "/api/v1/environments/main/api-call-rules/rule-1", strings.NewReader(payload))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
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
		if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) == 0 || env.Error.Details.Fields[0].Field != "httpsPrefix" {
			t.Fatalf("unexpected 422 payload: %+v", env)
		}
	})
}
