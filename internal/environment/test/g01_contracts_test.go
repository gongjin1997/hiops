package environment_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/openapi"
)

func envHasHan(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

func assertEnvSchemaFields(t *testing.T, doc openapi.Document, ref any, wantSchema string, wantRequired []string, wantProps []string, wantWriteOnly []string) map[string]any {
	t.Helper()
	refStr, _ := ref.(string)
	if refStr != "#/components/schemas/"+wantSchema {
		t.Fatalf("schema ref = %q, want %q", refStr, "#/components/schemas/"+wantSchema)
	}
	schema, ok := doc.Components.Schemas[wantSchema].(map[string]any)
	if !ok {
		t.Fatalf("missing component schema %q", wantSchema)
	}
	var gotReq []string
	if rawReq, ok := schema["required"].([]string); ok {
		gotReq = rawReq
	}
	if !slices.Equal(gotReq, wantRequired) {
		t.Fatalf("%s required = %v, want %v", wantSchema, gotReq, wantRequired)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("%s missing properties", wantSchema)
	}
	for _, key := range wantProps {
		raw, exists := props[key]
		if !exists {
			t.Fatalf("%s missing property %q", wantSchema, key)
		}
		pm := raw.(map[string]any)
		title, _ := pm["title"].(string)
		if !envHasHan(title) {
			t.Fatalf("%s.%s must have Chinese title, got %q", wantSchema, key, title)
		}
	}
	for _, key := range wantWriteOnly {
		pm, ok := props[key].(map[string]any)
		if !ok {
			t.Fatalf("%s missing writeOnly property %q", wantSchema, key)
		}
		if pm["writeOnly"] != true {
			t.Fatalf("%s.%s must set writeOnly=true, got %#v", wantSchema, key, pm["writeOnly"])
		}
	}
	return props
}

func TestEnvironmentOpenAPIContractsAndTitlesG01(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()

	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("CheckISS24Typos found unexpected hits: %v", typos)
	}

	jsonWriteRoutes := map[string]string{
		"POST /environments/{project}/settings/commands":  "EnvSettingsCommandRequest",
		"POST /session/environment":                       "EnvSessionSelectRequest",
		"POST /system/environments":                       "EnvSystemCreateRequest",
		"PATCH /system/environments/{env}":                "EnvSystemUpdateRequest",
		"PUT /system/environments/{env}/members/{user}":   "EnvMemberSetRequest",
		"PUT /system/environments/{env}/registry":         "EnvRegistrySettingsRequest",
		"PUT /system/integrations/{kind}":                 "EnvIntegrationWriteRequest",
		"PUT /environments/{project}/integrations/{kind}": "EnvIntegrationWriteRequest",
		"PUT /system/settings/security":                   "SecuritySettingsInput",
		"PUT /system/settings/salt":                       "SaltSettingsInput",
		"PUT /system/settings/runtime":                    "RuntimeSettingsInput",
		"PUT /system/settings/retention":                  "EnvRetentionSettingsInput",
		"PUT /system/settings/site":                       "SiteSettingsInput",
	}
	nonJSONOrBodylessWriteRoutes := map[string]bool{
		"POST /system/integrations/{kind}/test":                 true,
		"POST /environments/{project}/integrations/{kind}/test": true,
		"PUT /system/environments/{env}/delivery-files/content": true,
	}
	allTitledRoutes := []string{
		"GET /environments",
		"GET /environments/{project}/settings",
		"GET /environments/{project}/settings/parameters/{environment}/{tag}",
		"GET /environments/{project}/applications",
		"GET /environments/{project}/deployment-targets",
		"GET /system/environments",
		"GET /system/environments/{env}",
		"GET /system/environments/{env}/members",
		"GET /system/environments/{env}/members/lookup",
		"DELETE /system/environments/{env}/members/{user}",
		"GET /system/environments/{env}/delivery-files",
		"GET /system/environments/{env}/delivery-files/content",
		"DELETE /system/environments/{env}/delivery-files/content",
		"GET /system/environments/{env}/registry",
		"GET /system/integrations",
		"GET /system/integrations/status",
		"GET /system/integrations/{kind}",
		"DELETE /system/integrations/{kind}",
		"GET /environments/{project}/integrations",
		"GET /environments/{project}/integrations/{kind}",
		"DELETE /environments/{project}/integrations/{kind}",
		"GET /system/settings",
		"GET /system/settings/security",
		"GET /system/settings/salt",
		"GET /system/settings/runtime",
		"GET /system/settings/retention",
		"GET /system/settings/site",
	}

	// 1. All 13 JSON body-bearing environment write routes pass ValidateDomainWriteContracts with 0 problems.
	matchJSONWrites := func(s httpx.RouteSpec) bool {
		return jsonWriteRoutes[s.Method+" "+s.Pattern] != ""
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchJSONWrites); len(problems) > 0 {
		t.Fatalf("environment write contract problems:\n%s", strings.Join(problems, "\n"))
	}

	// 2. Assert exact component schema references, required fields, Chinese labels, nested structs, and writeOnly markers.
	seenWrites := map[string]bool{}
	seenNonJSON := map[string]bool{}
	for _, s := range specs {
		key := s.Method + " " + s.Pattern
		if wantSchema, ok := jsonWriteRoutes[key]; ok {
			seenWrites[key] = true
			op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(map[string]any)
			summary, _ := op["summary"].(string)
			if !envHasHan(summary) || summary == key {
				t.Fatalf("%s missing Chinese summary, got %q", key, summary)
			}
			body := op["requestBody"].(map[string]any)
			if body["required"] != true {
				t.Fatalf("%s requestBody.required = %v, want true", key, body["required"])
			}
			ref := body["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
			switch key {
			case "POST /environments/{project}/settings/commands":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					[]string{"action"},
					[]string{"action", "slug", "name", "description", "environment", "tag", "sourceVersion", "revision", "sourceRevision", "protected", "archived", "body"},
					nil)
			case "POST /session/environment":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					[]string{"environmentId"},
					[]string{"environmentId"},
					nil)
			case "POST /system/environments":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					[]string{"name"},
					[]string{"localDeploymentParameters", "protected", "maintenanceReadOnly", "changeApprovalRequired", "defaultTarget", "name", "class", "description", "stageRoot", "revision"},
					nil)
			case "PATCH /system/environments/{env}":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					nil,
					[]string{"localDeploymentParameters", "protected", "maintenanceReadOnly", "changeApprovalRequired", "defaultTarget", "name", "class", "description", "stageRoot", "revision"},
					nil)
			case "PUT /system/environments/{env}/members/{user}":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					nil,
					[]string{"role", "level"},
					nil)
			case "PUT /system/environments/{env}/registry":
				props := assertEnvSchemaFields(t, doc, ref, wantSchema,
					[]string{"url", "namespace", "mode", "revision"},
					[]string{"url", "namespace", "mode", "tokenRealm", "allowInsecureHttp", "caCertPem", "revision", "credentials"},
					[]string{"credentials"})
				credRef := props["credentials"].(map[string]any)["$ref"]
				assertEnvSchemaFields(t, doc, credRef, "EnvRegistryCredentialsInput",
					nil,
					[]string{"username", "password", "token", "regionalProject", "accessKey", "secretKey"},
					[]string{"password", "token", "accessKey", "secretKey"})
			case "PUT /system/integrations/{kind}", "PUT /environments/{project}/integrations/{kind}":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					nil,
					[]string{"enabled", "config", "credentials"},
					[]string{"credentials"})
			case "PUT /system/settings/security":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					nil,
					[]string{"outboundStrict", "outboundAllowlist", "allowlistText", "sensitiveWords", "sensitiveWordsText", "auditRetentionDays"},
					nil)
			case "PUT /system/settings/salt":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					nil,
					[]string{"errorKeywords", "errorKeywordsText"},
					nil)
			case "PUT /system/settings/runtime":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					nil,
					[]string{"externalUrl", "parameterArchiveMonths", "manualUpload", "maintenanceTimezone", "operationLogDays"},
					nil)
			case "PUT /system/settings/retention":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					nil,
					[]string{"auditRetentionDays", "executionLogDays", "gatewayCallDays", "checkRunDays", "webhookDeliveryDays", "inventorySnapshotDays", "manualUploadTimeoutHours", "notificationDays"},
					nil)
			case "PUT /system/settings/site":
				assertEnvSchemaFields(t, doc, ref, wantSchema,
					[]string{"name", "timezone"},
					[]string{"name", "timezone"},
					nil)
			}
		}
		if nonJSONOrBodylessWriteRoutes[key] {
			seenNonJSON[key] = true
			if s.Request != nil && s.RequestMediaType != "application/octet-stream" {
				t.Fatalf("non-JSON/bodyless route %s must not fabricate RouteSpec.Request, got %T", key, s.Request)
			}
			op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(map[string]any)
			summary, _ := op["summary"].(string)
			if !envHasHan(summary) || summary == key {
				t.Fatalf("route %s missing Chinese summary, got %q", key, summary)
			}
		}
	}
	if len(seenWrites) != len(jsonWriteRoutes) {
		t.Fatalf("matched %d environment write routes, want %d", len(seenWrites), len(jsonWriteRoutes))
	}
	if len(seenNonJSON) != len(nonJSONOrBodylessWriteRoutes) {
		t.Fatalf("matched %d non-JSON/bodyless routes, want %d", len(seenNonJSON), len(nonJSONOrBodylessWriteRoutes))
	}

	// 3. All GET/DELETE environment routes must have non-empty Chinese summaries.
	for _, route := range allTitledRoutes {
		method, pattern, _ := strings.Cut(route, " ")
		pathItem, ok := doc.Paths[pattern]
		if !ok {
			t.Fatalf("route %s missing from OpenAPI paths", route)
		}
		op, ok := pathItem[strings.ToLower(method)].(map[string]any)
		if !ok {
			t.Fatalf("operation %s missing from OpenAPI path %s", method, pattern)
		}
		summary, _ := op["summary"].(string)
		if !envHasHan(summary) || summary == route {
			t.Fatalf("route %s missing Chinese summary, got %q", route, summary)
		}
	}

	// 4. Exhaustively verify EVERY route registered by environment.Service (including dbconn & filestore)
	// has a Chinese summary and every write route passes ValidateDomainWriteContracts unless explicitly non-JSON/bodyless.
	localRoutes := httpx.NewRouteRegistry("", nil)
	localEnv := &environment.Service{Routes: localRoutes}
	localMux := http.NewServeMux()
	localEnv.RegisterEnvironment(localMux)
	localEnv.RegisterSystemEnvironments(localMux)
	localKeys := map[string]bool{}
	for _, ls := range localRoutes.Specs() {
		key := ls.Method + " " + ls.Pattern
		localKeys[key] = true
		op, ok := doc.Paths[ls.Pattern][strings.ToLower(ls.Method)].(map[string]any)
		if !ok {
			t.Fatalf("environment route %s missing from OpenAPI doc", key)
		}
		summary, _ := op["summary"].(string)
		if !envHasHan(summary) || summary == key {
			t.Fatalf("environment route %s missing Chinese summary, got %q", key, summary)
		}
	}
	matchAllLocalJSON := func(s httpx.RouteSpec) bool {
		key := s.Method + " " + s.Pattern
		return localKeys[key] && !nonJSONOrBodylessWriteRoutes[key]
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchAllLocalJSON); len(problems) > 0 {
		t.Fatalf("exhaustive environment write contract problems:\n%s", strings.Join(problems, "\n"))
	}
}

// syntheticEnvDriver provides an isolated in-memory sql.Driver for pre-DB handler validation tests.
type syntheticEnvDriver struct{}

func (syntheticEnvDriver) Open(string) (driver.Conn, error) { return syntheticEnvConn{}, nil }

type syntheticEnvConn struct{}

func (syntheticEnvConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (syntheticEnvConn) Close() error                        { return nil }
func (syntheticEnvConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (syntheticEnvConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM iam_sessions") {
		return &syntheticEnvRows{
			cols: []string{"id", "name", "username", "is_admin", "last_seen_at"},
			rows: [][]driver.Value{{"u-synth-admin", "合成管理员", "synthadmin", true, time.Now()}},
		}, nil
	}
	if strings.Contains(query, "FROM env_environments") {
		return &syntheticEnvRows{
			cols: []string{"exists"},
			rows: [][]driver.Value{{true}},
		}, nil
	}
	return &syntheticEnvRows{cols: []string{"v"}}, nil
}

type syntheticEnvRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *syntheticEnvRows) Columns() []string { return r.cols }
func (r *syntheticEnvRows) Close() error      { return nil }
func (r *syntheticEnvRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func init() {
	sql.Register("hiops_synthetic_env_g01", syntheticEnvDriver{})
}

type envErrEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func assertEnvFieldErrors(t *testing.T, rec *httptest.ResponseRecorder, wantFields ...string) {
	t.Helper()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("HTTP status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	var env envErrEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal error envelope: %v (body=%s)", err, rec.Body.String())
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("error.code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
	}
	gotFields := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		if !envHasHan(f.Message) {
			t.Fatalf("field %q message must be Chinese, got %q", f.Field, f.Message)
		}
		gotFields = append(gotFields, f.Field)
	}
	for _, want := range wantFields {
		if !slices.Contains(gotFields, want) {
			t.Fatalf("details.fields = %v, missing %q (body=%s)", gotFields, want, rec.Body.String())
		}
	}
}

func TestEnvironmentHandlerDecodeAndValidationG05(t *testing.T) {
	db, err := sql.Open("hiops_synthetic_env_g01", "")
	if err != nil {
		t.Fatalf("open synthetic db: %v", err)
	}
	defer db.Close()

	iamSvc, err := iam.NewService(db, false, "", "", func() string { return "main" }, func() string { return "app" })
	if err != nil {
		t.Fatalf("new iam service: %v", err)
	}
	routes := httpx.NewRouteRegistry("", nil)
	envSvc := &environment.Service{
		DB:            db,
		RootDB:        db,
		IAM:           iamSvc,
		Routes:        routes,
		LegacyProject: func() string { return "main" },
		LegacyAppID:   func() string { return "app" },
	}
	mux := http.NewServeMux()
	envSvc.RegisterEnvironment(mux)
	envSvc.RegisterSystemEnvironments(mux)

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "synth-session-cookie"})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. POST /environments/{project}/settings/commands rejects unknown action with G05 field error.
	assertEnvFieldErrors(t, doReq(http.MethodPost, "/api/v1/environments/main/settings/commands", `{"action":"invalid"}`), "action")
	if rec := doReq(http.MethodPost, "/api/v1/environments/main/settings/commands", `{"action":"app","unknownField":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("settings/commands unknown field status = %d, want 400", rec.Code)
	}

	// 2. POST /session/environment requires environmentId.
	assertEnvFieldErrors(t, doReq(http.MethodPost, "/api/v1/session/environment", `{"environmentId":""}`), "environmentId")

	// 3. POST /system/environments validates name, class, defaultTarget, and stageRoot.
	assertEnvFieldErrors(t, doReq(http.MethodPost, "/api/v1/system/environments", `{"name":"","class":"invalid","defaultTarget":"invalid","stageRoot":"relative/path"}`), "name", "class", "defaultTarget", "stageRoot")

	// 4. PATCH /system/environments/{env} rejects empty patch with 422 and unknown field with 400.
	if rec := doReq(http.MethodPatch, "/api/v1/system/environments/prod", `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PATCH /system/environments empty patch status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPatch, "/api/v1/system/environments/prod", `{"unknownField":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH /system/environments unknown field status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}

	// 5. PUT /system/environments/{env}/members/{user} validates role/level.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/members/u-1", `{"role":"superuser"}`), "level")
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/members/u-1", `{"level":"L9"}`), "level")

	// 6. PUT /system/environments/{env}/registry validates revision, url/namespace, mode, and caCertPem.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/registry", `{"url":"https://registry.example.com","namespace":"release","mode":"anonymous"}`), "revision")
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/registry", `{"url":"https://registry.example.com","namespace":"","mode":"anonymous","revision":0}`), "url")
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/registry", `{"url":"https://registry.example.com","namespace":"release","mode":"unknown","revision":0}`), "mode")
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/registry", `{"url":"https://registry.example.com","namespace":"release","mode":"anonymous","revision":0,"caCertPem":"not-a-pem"}`), "caCertPem")

	// 7. PUT /system/settings/security validates outboundAllowlist, sensitiveWords, and auditRetentionDays.
	longWord := strings.Repeat("x", 65)
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/settings/security", `{"outboundAllowlist":["not a valid host!!"],"sensitiveWords":["`+longWord+`"],"auditRetentionDays":30}`), "outboundAllowlist", "sensitiveWords", "auditRetentionDays")

	// 8. PUT /system/settings/salt validates keyword length.
	longKW := strings.Repeat("k", 129)
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/settings/salt", `{"errorKeywords":["`+longKW+`"]}`), "errorKeywords")

	// 9. PUT /system/settings/runtime validates externalUrl, parameterArchiveMonths, maintenanceTimezone, and operationLogDays.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/settings/runtime", `{"externalUrl":"ftp://invalid.local","parameterArchiveMonths":-1,"maintenanceTimezone":"Mars/Olympus","operationLogDays":-2}`), "externalUrl", "parameterArchiveMonths", "maintenanceTimezone", "operationLogDays")

	// 10. PUT /system/settings/retention validates audit floor and every retention range.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/settings/retention", `{"auditRetentionDays":179,"executionLogDays":0,"gatewayCallDays":0,"checkRunDays":0,"webhookDeliveryDays":0,"inventorySnapshotDays":0,"manualUploadTimeoutHours":0,"notificationDays":0}`),
		"auditRetentionDays", "executionLogDays", "gatewayCallDays", "checkRunDays", "webhookDeliveryDays", "inventorySnapshotDays", "manualUploadTimeoutHours", "notificationDays")
}
