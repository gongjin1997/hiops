package iam_test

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
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/sso"
	"hiops/internal/iam/token"
	"hiops/internal/testkit/contracttest"
)

func TestIAMOpenAPIContractsAndTitlesG01(t *testing.T) {
	raw, specs := app.CollectOpenAPIWithSpecs()
	doc := contracttest.New(t, raw, specs)
	login := doc.Paths["/login"]["post"].(map[string]any)
	unauthorized := login["responses"].(map[string]any)["401"].(map[string]any)
	content := unauthorized["content"].(map[string]any)["application/json"].(map[string]any)
	schema := content["schema"].(map[string]any)
	if len(schema) != 1 || schema["$ref"] != "#/components/schemas/ErrorEnvelope" || !strings.Contains(unauthorized["description"].(string), "MFA_REQUIRED") {
		t.Fatal("登录 401 应只返回 ErrorEnvelope，并标明双因素验证错误码")
	}

	jsonWriteRoutes := map[string]string{
		"POST /login":               "IAMLoginRequest",
		"POST /me/password":         "IAMPasswordChangeRequest",
		"POST /accounts":            "IAMAccountCreateRequest",
		"PATCH /accounts/{account}": "IAMAccountUpdateRequest",
		"PUT /system/menus":         "IAMMenuSettingsUpdateRequest",
		"POST /me/mfa/enable":       "IAMMFAEnableRequest",
		"POST /me/mfa/disable":      "IAMMFADisableRequest",
		"PUT /system/auth/settings": "IAMAuthSettingsUpdateRequest",
		"POST /me/tokens":           "IAMTokenCreateRequest",
		"PUT /system/sso/{kind}":    "IAMSSOProviderUpsertRequest",
		"POST /sso/ldap/login":      "IAMLDAPLoginRequest",
	}
	other := map[string]string{
		"POST /logout":                        "",
		"POST /accounts/{account}/credential": "",
		"POST /me/mfa/setup":                  "",
		"POST /accounts/{account}/unlock":     "",
		"POST /accounts/{account}/mfa/reset":  "",
	}
	allTitledRoutes := []string{
		"GET /bootstrap",
		"GET /environments/{environment}/members",
		"GET /accounts",
		"GET /me",
		"GET /me/navigation",
		"GET /me/permissions",
		"GET /system/permissions",
		"GET /system/menus",
		"GET /me/sessions",
		"DELETE /me/sessions/{session}",
		"GET /me/mfa",
		"GET /accounts/{account}/sessions",
		"DELETE /accounts/{account}/sessions/{session}",
		"DELETE /accounts/{account}/sessions",
		"GET /system/auth/settings",
		"GET /me/tokens",
		"DELETE /me/tokens/{token}",
		"GET /system/tokens",
		"DELETE /system/tokens/{token}",
		"GET /system/sso",
		"GET /sso/providers",
		"GET /sso/oidc/start",
		"GET /sso/oidc/callback",
		"GET /environments",
	}

	for key, wantSchema := range jsonWriteRoutes {
		ref := doc.JSON(key)
		switch key {
		case "POST /login":
			doc.Schema(ref, wantSchema,
				[]string{"username", "password"},
				[]string{"username", "password", "totpCode", "recoveryCode"},
				[]string{"password", "recoveryCode"})
		case "POST /me/password":
			doc.Schema(ref, wantSchema,
				[]string{"current", "new"},
				[]string{"current", "new"},
				[]string{"current", "new"})
		case "POST /accounts":
			doc.Schema(ref, wantSchema,
				[]string{"username", "name"},
				[]string{"username", "name", "email", "isAdmin"},
				nil)
		case "PATCH /accounts/{account}":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"name", "enabled", "isAdmin"},
				nil)
		case "PUT /system/menus":
			props := doc.Schema(ref, wantSchema,
				[]string{"items"},
				[]string{"items"},
				nil)
			itemRef := props["items"].(map[string]any)["items"].(map[string]any)["$ref"]
			doc.Schema(itemRef, "IAMMenuSettingItemInput",
				[]string{"key"},
				[]string{"key", "showOrder", "enabled", "displayName"},
				nil)
		case "POST /me/mfa/enable":
			doc.Schema(ref, wantSchema,
				[]string{"code"},
				[]string{"code"},
				nil)
		case "POST /me/mfa/disable":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"password", "code", "recoveryCode"},
				[]string{"password", "recoveryCode"})
		case "PUT /system/auth/settings":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"enforceAdminMfa", "passwordExpiryDays", "passwordNoticeDays", "maxConcurrentSessions", "idleTimeoutMinutes", "absoluteTimeoutHours"},
				nil)
		case "POST /me/tokens":
			doc.Schema(ref, wantSchema,
				[]string{"name"},
				[]string{"name", "expiresInDays", "expiresAt", "scopeEnvs", "scopePermissions"},
				nil)
		case "PUT /system/sso/{kind}":
			doc.Schema(ref, wantSchema,
				nil,
				[]string{"name", "enabled", "autoProvision", "config", "secret"},
				[]string{"secret"})
		case "POST /sso/ldap/login":
			doc.Schema(ref, wantSchema,
				[]string{"username", "password"},
				[]string{"username", "password"},
				[]string{"password"})
		default:
			t.Fatalf("no field checks for %s", key)
		}
	}
	for _, path := range []string{"/ui/header/user", "/ui/header/apps", "/account/password"} {
		if _, ok := doc.Paths[path]; ok {
			t.Fatalf("retired route %s is still in OpenAPI", path)
		}
	}

	localRoutes := httpx.NewRouteRegistry(nil)
	localIAM := &iam.Service{Routes: localRoutes}
	localMux := http.NewServeMux()
	localIAM.RegisterIdentity(localMux)
	localIAM.RegisterNativeAccounts(localMux)
	localIAM.RegisterRBAC(localMux)
	localIAM.RegisterAuthSecurity(localMux)
	doc.CheckRoutes(localRoutes.Specs(), other, allTitledRoutes)

	for _, ls := range localRoutes.Specs() {
		key := ls.Method + " " + ls.Pattern
		if ls.Method == http.MethodPost || ls.Method == http.MethodPut || ls.Method == http.MethodPatch {
			if _, ok := other[key]; !ok && jsonWriteRoutes[key] == "" {
				t.Fatalf("unclassified IAM write route %s", key)
			}
		}
	}
}

// syntheticIAMDriver provides an isolated in-memory sql.Driver for pre-DB handler validation tests.
type syntheticIAMDriver struct{}

func (syntheticIAMDriver) Open(string) (driver.Conn, error) { return syntheticIAMConn{}, nil }

type syntheticIAMConn struct{}

func (syntheticIAMConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (syntheticIAMConn) Close() error                        { return nil }
func (syntheticIAMConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (syntheticIAMConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM iam_sessions") {
		return &syntheticRows{
			cols: []string{"id", "name", "username", "is_admin", "last_seen_at"},
			rows: [][]driver.Value{{"u-synth-admin", "合成管理员", "synthadmin", true, time.Now()}},
		}, nil
	}
	return &syntheticRows{cols: []string{"v"}}, nil
}

type syntheticRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *syntheticRows) Columns() []string { return r.cols }
func (r *syntheticRows) Close() error      { return nil }
func (r *syntheticRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func init() {
	sql.Register("hiops_synthetic_iam_g01", syntheticIAMDriver{})
}

type errEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func assertFieldErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, wantFields ...string) {
	t.Helper()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("HTTP status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	var env errEnvelope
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

func TestIAMHandlerDecodeAndValidationG05(t *testing.T) {
	db, err := sql.Open("hiops_synthetic_iam_g01", "")
	if err != nil {
		t.Fatalf("open synthetic db: %v", err)
	}
	defer db.Close()

	svc, err := iam.NewService(db, false)
	if err != nil {
		t.Fatalf("new iam service: %v", err)
	}
	svc.Routes = httpx.NewRouteRegistry(nil)
	mux := http.NewServeMux()
	svc.RegisterIdentity(mux)
	svc.RegisterNativeAccounts(mux)
	svc.RegisterRBAC(mux)
	svc.RegisterAuthSecurity(mux)

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "synth-session-cookie"})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. POST /accounts rejects invalid username + empty name with G05 field errors, and unknown JSON keys with 400.
	assertFieldErrorResponse(t, doReq(http.MethodPost, "/api/v1/accounts", `{"username":"!bad","name":"   "}`), "username", "name")
	if rec := doReq(http.MethodPost, "/api/v1/accounts", `{"username":"alice","name":"Alice","unknownField":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /accounts unknown field status = %d, want 400", rec.Code)
	}

	// 2. PATCH /accounts/{account} rejects empty patch with 422 VALIDATION_FAILED and blank name with G05 field error.
	if rec := doReq(http.MethodPatch, "/api/v1/accounts/u-1", `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PATCH /accounts empty body status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	assertFieldErrorResponse(t, doReq(http.MethodPatch, "/api/v1/accounts/u-1", `{"name":"  "}`), "name")

	// 3. POST /me/password decodes lowercase current/new and report G05 field error on new.
	if rec := doReq(http.MethodPost, "/api/v1/account/password", "{}"); rec.Code != http.StatusNotFound {
		t.Fatalf("password alias returned %d", rec.Code)
	}
	{
		ep := "/api/v1/me/password"
		assertFieldErrorResponse(t, doReq(http.MethodPost, ep, `{"current":"OldSynthetic1!","new":"weak"}`), "new")
		if rec := doReq(http.MethodPost, ep, `{"currentPassword":"x","newPassword":"y"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %s legacy wrong field names status = %d, want 400", ep, rec.Code)
		}
	}

	// 4. PUT /system/auth/settings validates all 5 numeric bounds with G05 details.fields.
	assertFieldErrorResponse(t,
		doReq(http.MethodPut, "/api/v1/system/auth/settings", `{"passwordExpiryDays":0,"passwordNoticeDays":99,"maxConcurrentSessions":0,"idleTimeoutMinutes":9999,"absoluteTimeoutHours":999}`),
		"passwordExpiryDays", "passwordNoticeDays", "maxConcurrentSessions", "idleTimeoutMinutes", "absoluteTimeoutHours")

	// 5. PUT /system/menus validates items list, item key, and displayName length via menu.NavService.
	nav := menu.NavService{
		ActorAuth: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) {
			return httpx.Actor{ID: "u-synth-admin", Name: "合成管理员", IsAdmin: true}, true
		},
	}
	navReq := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/system/menus", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		nav.HandleUpdateSystemMenus(rec, req)
		return rec
	}
	assertFieldErrorResponse(t, navReq(`{"items":[]}`), "items")
	longName := strings.Repeat("菜", 17)
	assertFieldErrorResponse(t, navReq(`{"items":[{"key":""},{"key":"overview","displayName":"`+longName+`"}]}`), "items[0].key", "items[1].displayName")

	// 6. POST /me/tokens validates name, expiresInDays, and expiresAt with G05 field errors.
	tokSvc := token.Service{
		Routes: httpx.NewRouteRegistry(nil),
		ActorAuth: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) {
			return httpx.Actor{ID: "u-synth-admin", Name: "合成管理员", SubjectType: "user"}, true
		},
	}
	tokMux := http.NewServeMux()
	tokSvc.RegisterTokens(tokMux)
	tokReq := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/me/tokens", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		tokMux.ServeHTTP(rec, req)
		return rec
	}
	assertFieldErrorResponse(t, tokReq(`{"name":" ","expiresInDays":999}`), "name", "expiresInDays")
	assertFieldErrorResponse(t, tokReq(`{"name":"ci-token","expiresAt":"not-a-timestamp"}`), "expiresAt")

	// 7. PUT /system/sso/{kind} validates nested OIDC and LDAP config fields with G05 details.fields.
	ssoSvc := sso.Service{
		Routes: httpx.NewRouteRegistry(nil),
		ActorAuth: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) {
			return httpx.Actor{ID: "u-synth-admin", Name: "合成管理员", IsAdmin: true}, true
		},
	}
	ssoMux := http.NewServeMux()
	ssoSvc.RegisterRoutes(ssoMux)
	ssoReq := func(kind, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/system/sso/"+kind, bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		ssoMux.ServeHTTP(rec, req)
		return rec
	}
	assertFieldErrorResponse(t, ssoReq("oidc", `{"enabled":true,"config":{}}`), "config.issuer")
	assertFieldErrorResponse(t, ssoReq("oidc", `{"enabled":false,"config":{"idTokenSigningAlg":"NONE"}}`), "config.idTokenSigningAlg")
	assertFieldErrorResponse(t, ssoReq("ldap", `{"enabled":true,"config":{"url":"ldap://ldap.local:389"}}`), "config.baseDn")
}
