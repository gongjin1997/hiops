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

	"hiops/internal/app"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/testkit/contracttest"
)

func TestEnvironmentOpenAPIContractsAndTitlesG01(t *testing.T) {
	raw, specs := app.CollectOpenAPIWithSpecs()
	doc := contracttest.New(t, raw, specs)

	jsonWriteRoutes := map[string]string{
		"PUT /environments/{environment}/applications/{slug}":   "ApplicationSaveRequest",
		"POST /session/environment":                             "EnvSessionSelectRequest",
		"POST /system/environments":                             "EnvSystemCreateRequest",
		"PATCH /system/environments/{environment}":              "EnvSystemUpdateRequest",
		"PUT /system/environments/{environment}/members/{user}": "EnvMemberSetRequest",
		"PUT /system/environments/{environment}/registry":       "EnvRegistrySettingsRequest",
		"PUT /system/integrations/{kind}":                       "EnvIntegrationWriteRequest",
		"PUT /environments/{environment}/integrations/{kind}":   "EnvIntegrationWriteRequest",
		"PUT /system/settings/security":                         "SecuritySettingsInput",
		"PUT /system/settings/runtime":                          "RuntimeSettingsInput",
		"PUT /system/settings/retention":                        "PolicyPatch",
		"PUT /system/settings/site":                             "SiteSettingsInput",
	}
	other := map[string]string{
		"POST /system/integrations/{kind}/test":                         "",
		"POST /environments/{environment}/integrations/{kind}/test":     "",
		"PUT /system/environments/{environment}/delivery-files/content": "application/octet-stream",
	}
	allTitledRoutes := []string{
		"GET /environments",
		"GET /environments/{environment}/settings",
		"GET /environments/{environment}/applications",
		"GET /system/environments",
		"GET /system/environments/{environment}",
		"GET /system/environments/{environment}/members",
		"GET /system/environments/{environment}/members/lookup",
		"DELETE /system/environments/{environment}/members/{user}",
		"GET /system/environments/{environment}/delivery-files",
		"GET /system/environments/{environment}/delivery-files/content",
		"DELETE /system/environments/{environment}/delivery-files/content",
		"GET /system/environments/{environment}/registry",
		"GET /system/integrations",
		"GET /system/integrations/status",
		"GET /system/integrations/{kind}",
		"DELETE /system/integrations/{kind}",
		"GET /environments/{environment}/integrations",
		"GET /environments/{environment}/integrations/{kind}",
		"DELETE /environments/{environment}/integrations/{kind}",
		"GET /system/settings",
		"GET /system/settings/runtime",
	}

	for key, wantSchema := range jsonWriteRoutes {
		ref := doc.JSON(key)
		switch key {
		case "PUT /environments/{environment}/applications/{slug}":
			doc.Schema(ref, wantSchema,
				[]string{"name"},
				[]string{"name", "description", "revision", "archived"},
				nil)
		case "POST /session/environment":
			doc.Schema(ref, wantSchema,
				[]string{"environmentId"},
				[]string{"environmentId"},
				nil)
		case "POST /system/environments":
			doc.Schema(ref, wantSchema,
				[]string{"name"},
				[]string{"localDeploymentParameters", "maintenanceReadOnly", "name", "class", "description", "stageRoot", "revision"},
				nil)
		case "PATCH /system/environments/{environment}":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"localDeploymentParameters", "maintenanceReadOnly", "name", "class", "description", "stageRoot", "revision"},
				nil)
		case "PUT /system/environments/{environment}/members/{user}":
			doc.Schema(ref, wantSchema,
				[]string{"level"},
				[]string{"level"},
				nil)
		case "PUT /system/environments/{environment}/registry":
			props := doc.Schema(ref, wantSchema,
				[]string{"url", "namespace", "mode", "revision"},
				[]string{"url", "namespace", "mode", "tokenRealm", "allowInsecureHttp", "caCertPem", "revision", "credentials"},
				[]string{"credentials"})
			credRef := props["credentials"].(map[string]any)["$ref"]
			doc.Schema(credRef, "EnvRegistryCredentialsInput",
				nil,
				[]string{"username", "password", "token", "regionalProject", "accessKey", "secretKey"},
				[]string{"password", "token", "accessKey", "secretKey"})
		case "PUT /system/integrations/{kind}", "PUT /environments/{environment}/integrations/{kind}":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"enabled", "config", "credentials"},
				[]string{"credentials"})
		case "PUT /system/settings/security":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"outboundStrict", "outboundAllowlist", "sensitiveWords", "auditRetentionDays"},
				nil)
		case "PUT /system/settings/runtime":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"externalUrl"},
				nil)
		case "PUT /system/settings/retention":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"executionLogDays", "gatewayCallDays", "checkRunDays", "webhookDeliveryDays"},
				nil)
		case "PUT /system/settings/site":
			doc.Schema(ref, wantSchema,
				[]string{"name", "timezone"},
				[]string{"name", "timezone"},
				nil)
		default:
			t.Fatalf("no field checks for %s", key)
		}
	}

	localRoutes := httpx.NewRouteRegistry(nil)
	localEnv := &environment.Service{Routes: localRoutes}
	localMux := http.NewServeMux()
	localEnv.RegisterEnvironment(localMux)
	localEnv.RegisterSystemEnvironments(localMux)
	doc.CheckRoutes(localRoutes.Specs(), other, allTitledRoutes)
	for _, route := range localRoutes.Specs() {
		switch route.Pattern {
		case "/system/settings/security", "/system/settings/retention", "/system/settings/site":
			if route.Method != http.MethodPut {
				t.Fatalf("duplicate settings endpoint: %s %s", route.Method, route.Pattern)
			}
		}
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
		if !contracttest.HasHan(f.Message) {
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

	iamSvc, err := iam.NewService(db, false)
	if err != nil {
		t.Fatalf("new iam service: %v", err)
	}
	routes := httpx.NewRouteRegistry(nil)
	envSvc := &environment.Service{
		DB: db,

		IAM:    iamSvc,
		Routes: routes,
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

	// 1. PUT /environments/{environment}/applications/{slug} checks the slug and the name, and knows its fields.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/environments/main/applications/-bad", `{"name":""}`), "slug", "name")
	if rec := doReq(http.MethodPut, "/api/v1/environments/main/applications/orders", `{"name":"订单","unknownField":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("application unknown field status = %d, want 400", rec.Code)
	}

	// 2. POST /session/environment requires environmentId.
	assertEnvFieldErrors(t, doReq(http.MethodPost, "/api/v1/session/environment", `{"environmentId":""}`), "environmentId")

	// 3. POST /system/environments validates name, class and stageRoot.
	assertEnvFieldErrors(t, doReq(http.MethodPost, "/api/v1/system/environments", `{"name":"","class":"invalid","stageRoot":"relative/path"}`), "name", "class", "stageRoot")

	// 4. PATCH /system/environments/{environment} rejects empty patch with 422 and unknown field with 400.
	if rec := doReq(http.MethodPatch, "/api/v1/system/environments/prod", `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PATCH /system/environments empty patch status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPatch, "/api/v1/system/environments/prod", `{"unknownField":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH /system/environments unknown field status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}

	// 5. PUT /system/environments/{environment}/members/{user} validates level.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/members/u-1", `{"level":"superuser"}`), "level")
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/members/u-1", `{"level":"L9"}`), "level")

	// 6. PUT /system/environments/{environment}/registry validates revision, url/namespace, mode, and caCertPem.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/registry", `{"url":"https://registry.example.com","namespace":"release","mode":"anonymous"}`), "revision")
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/registry", `{"url":"https://registry.example.com","namespace":"","mode":"anonymous","revision":0}`), "url")
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/registry", `{"url":"https://registry.example.com","namespace":"release","mode":"unknown","revision":0}`), "mode")
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/environments/prod/registry", `{"url":"https://registry.example.com","namespace":"release","mode":"anonymous","revision":0,"caCertPem":"not-a-pem"}`), "caCertPem")

	// 7. PUT /system/settings/security validates outboundAllowlist, sensitiveWords, and auditRetentionDays.
	longWord := strings.Repeat("x", 65)
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/settings/security", `{"outboundAllowlist":["not a valid host!!"],"sensitiveWords":["`+longWord+`"],"auditRetentionDays":30}`), "outboundAllowlist", "sensitiveWords", "auditRetentionDays")

	// 8. PUT /system/settings/runtime validates externalUrl.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/settings/runtime", `{"externalUrl":"ftp://invalid.local"}`), "externalUrl")

	// 10. PUT /system/settings/retention validates all four business record windows.
	assertEnvFieldErrors(t, doReq(http.MethodPut, "/api/v1/system/settings/retention", `{"executionLogDays":0,"gatewayCallDays":0,"checkRunDays":0,"webhookDeliveryDays":0}`),
		"executionLogDays", "gatewayCallDays", "checkRunDays", "webhookDeliveryDays")
}
