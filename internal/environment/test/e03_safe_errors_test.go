package environment_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/outbound"
	"hiops/internal/software"
	"hiops/internal/testkit"
)

const envPrivateFaultMarker = "pq: SELECT private_env_marker FROM /private/env_secret.sql"

type e03EnvDriverState struct {
	mu      sync.Mutex
	failErr error
}

var e03EnvDriverGlobal = &e03EnvDriverState{}

type e03EnvDriver struct{}

func (e03EnvDriver) Open(string) (driver.Conn, error) { return e03EnvConn{}, nil }

type e03EnvConn struct{}

func (e03EnvConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (e03EnvConn) Close() error                        { return nil }
func (e03EnvConn) Begin() (driver.Tx, error)           { return e03EnvTx{}, nil }

func (e03EnvConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	e03EnvDriverGlobal.mu.Lock()
	err := e03EnvDriverGlobal.failErr
	e03EnvDriverGlobal.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return e03EnvTx{}, nil
}

func (e03EnvConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	e03EnvDriverGlobal.mu.Lock()
	err := e03EnvDriverGlobal.failErr
	e03EnvDriverGlobal.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}

func (e03EnvConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "SELECT EXISTS(") && strings.Contains(query, "FROM iam_sessions") {
		return &syntheticEnvRows{
			cols: []string{"exists"},
			rows: [][]driver.Value{{true}},
		}, nil
	}
	if strings.Contains(query, "FROM iam_sessions") {
		return &syntheticEnvRows{
			cols: []string{"id", "name", "username", "is_admin", "last_seen_at"},
			rows: [][]driver.Value{{"u-e03-admin", "合成管理员", "e03admin", true, time.Now()}},
		}, nil
	}
	if strings.Contains(query, "FROM iam_users u WHERE u.id=") {
		return &syntheticEnvRows{
			cols: []string{"password_hash", "is_admin"},
			rows: [][]driver.Value{{"hash", true}},
		}, nil
	}
	if strings.Contains(query, "FROM env_environments") && strings.Contains(query, "EXISTS") {
		return &syntheticEnvRows{
			cols: []string{"exists"},
			rows: [][]driver.Value{{true}},
		}, nil
	}
	if strings.Contains(query, "c.relname='iam_memberships'") || strings.Contains(query, "to_regclass('iam_bindings')") {
		return &syntheticEnvRows{
			cols: []string{"exists"},
			rows: [][]driver.Value{{false}},
		}, nil
	}
	e03EnvDriverGlobal.mu.Lock()
	err := e03EnvDriverGlobal.failErr
	e03EnvDriverGlobal.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if strings.Contains(query, "to_regclass") {
		return &syntheticEnvRows{
			cols: []string{"to_regclass"},
			rows: [][]driver.Value{{"env_integrations"}},
		}, nil
	}
	if strings.Contains(query, "FROM env_integrations") {
		return &syntheticEnvRows{cols: []string{"scope", "kind", "enabled", "config", "secret_enc", "last_test_status", "last_test_message", "last_tested_at", "updated_by", "updated_at"}}, nil
	}
	if strings.Contains(query, "SELECT pg_advisory_xact_lock") {
		return &syntheticEnvRows{cols: []string{"pg_advisory_xact_lock"}, rows: [][]driver.Value{{""}}}, nil
	}
	return &syntheticEnvRows{cols: []string{"v"}}, nil
}

type e03EnvTx struct{}

func (e03EnvTx) Commit() error   { return nil }
func (e03EnvTx) Rollback() error { return nil }

func init() {
	sql.Register("hiops_synthetic_env_e03", e03EnvDriver{})
}

func assertNoLeak(t *testing.T, body string, forbidden ...string) {
	t.Helper()
	for _, token := range forbidden {
		if token != "" && strings.Contains(body, token) {
			t.Fatalf("response leaked forbidden detail %q in body=%s", token, body)
		}
	}
}

func assertInternalErrorWithRequestID(t *testing.T, rec *httptest.ResponseRecorder, forbidden ...string) {
	t.Helper()
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				RequestID string `json:"requestId"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal 500 envelope: %v (body=%s)", err, rec.Body.String())
	}
	if env.Error.Code != httpx.ErrCodeInternal || !envHasHan(env.Error.Message) {
		t.Fatalf("unexpected 500 envelope: %+v", env)
	}
	hdrID := rec.Header().Get(httpx.RequestIDHeader)
	if env.Error.Details.RequestID == "" || env.Error.Details.RequestID != hdrID {
		t.Fatalf("requestId mismatch: details=%q header=%q", env.Error.Details.RequestID, hdrID)
	}
	assertNoLeak(t, rec.Body.String(), append([]string{"pq:", "SELECT", "/private/", "private_env_marker"}, forbidden...)...)
}

func TestEnvironmentE03NoRawErrorPassThrough(t *testing.T) {
	root := filepath.Join("..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "test" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		imports := map[string]string{}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			alias := filepath.Base(p)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			imports[alias] = p
		}
		hasDotError := func(expr ast.Expr) bool {
			found := false
			ast.Inspect(expr, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" && len(c.Args) == 0 {
						found = true
						return false
					}
				}
				return !found
			})
			return found
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkgPath := ""
			if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
				pkgPath = imports[id.Name]
			}
			if pkgPath == "hiops/internal/httpx" {
				switch sel.Sel.Name {
				case "Fail", "FailCode", "FailField", "FailFields", "FailGate", "WriteJSON":
					for _, arg := range c.Args {
						if hasDotError(arg) {
							t.Errorf("%s: httpx.%s 不应直接传入 .Error() 原文", fset.Position(c.Pos()), sel.Sel.Name)
						}
					}
					if (sel.Sel.Name == "Fail" || sel.Sel.Name == "FailCode") && len(c.Args) >= 2 {
						if lit, ok := ast.Unparen(c.Args[1]).(*ast.BasicLit); ok && lit.Value == "500" {
							t.Errorf("%s: 500 错误应统一使用 httpx.InternalError", fset.Position(c.Pos()))
						}
						if s2, ok := ast.Unparen(c.Args[1]).(*ast.SelectorExpr); ok && s2.Sel.Name == "StatusInternalServerError" {
							t.Errorf("%s: 500 错误应统一使用 httpx.InternalError", fset.Position(c.Pos()))
						}
					}
				}
			}
			if sel.Sel.Name == "Add" && len(c.Args) == 2 && hasDotError(c.Args[1]) {
				t.Errorf("%s: FieldErrors.Add 不应直接传入 .Error() 原文", fset.Position(c.Pos()))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func newSyntheticEnvMux(t *testing.T, hooks ...func(context.Context, *sql.Tx, string) error) *http.ServeMux {
	t.Helper()
	e03EnvDriverGlobal.mu.Lock()
	e03EnvDriverGlobal.failErr = nil
	e03EnvDriverGlobal.mu.Unlock()
	t.Cleanup(func() {
		e03EnvDriverGlobal.mu.Lock()
		e03EnvDriverGlobal.failErr = nil
		e03EnvDriverGlobal.mu.Unlock()
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
		outbound.SetOutboundLookupHost(nil)
	})

	db, err := sql.Open("hiops_synthetic_env_e03", "")
	if err != nil {
		t.Fatalf("open synthetic env db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	iamSvc, err := iam.NewService(db, false, "", "", func() string { return "main" }, func() string { return "app" })
	if err != nil {
		t.Fatalf("new iam service: %v", err)
	}
	envSvc := &environment.Service{
		DB:            db,
		RootDB:        db,
		IAM:           iamSvc,
		Routes:        httpx.NewRouteRegistry("", nil),
		LegacyProject: func() string { return "main" },
		LegacyAppID:   func() string { return "app" },
		Delivery:      wire.Options{CredentialKey: strings.Repeat("5a", 32)},
		OnCreated:     hooks,
	}
	mux := http.NewServeMux()
	envSvc.RegisterEnvironment(mux)
	envSvc.RegisterSystemEnvironments(mux)
	return mux
}

func doSynthEnvReq(mux *http.ServeMux, method, path, body string, withAuth bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if withAuth {
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "e03-synth-session"})
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestEnvironmentE03RegistrySettingsSafeErrorsAndContract(t *testing.T) {
	mux := newSyntheticEnvMux(t)
	outbound.SetStaticOutboundPolicy(outbound.OutboundPolicy{Strict: true})
	outbound.SetOutboundLookupHost(func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "private-reg.internal":
			return []net.IP{net.ParseIP("10.99.88.77")}, nil
		case "private-realm.internal":
			return []net.IP{net.ParseIP("10.99.88.78")}, nil
		default:
			return []net.IP{net.ParseIP("203.0.113.10")}, nil
		}
	})

	// Unauthenticated request stays 401.
	if rec := doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry", `{}`, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}

	// Outbound SSRF refusal on url (private IP resolved via DNS & metadata literal): must NOT leak purpose name or IP.
	rec := doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry",
		`{"url":"https://private-reg.internal","namespace":"release","mode":"anonymous","revision":0}`, true)
	assertEnvFieldErrors(t, rec, "url")
	assertNoLeak(t, rec.Body.String(), "oci-registry", "10.99.88.77", "ErrDenied", "private-reg.internal")

	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry",
		`{"url":"https://169.254.169.254","namespace":"release","mode":"anonymous","revision":0}`, true)
	assertEnvFieldErrors(t, rec, "url")
	assertNoLeak(t, rec.Body.String(), "oci-registry", "169.254.169.254")

	// Outbound SSRF refusal on tokenRealm: must NOT leak purpose name or resolved IP.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry",
		`{"url":"https://public-reg.example","namespace":"release","tokenRealm":"https://private-realm.internal/token","mode":"anonymous","revision":0}`, true)
	assertEnvFieldErrors(t, rec, "tokenRealm")
	assertNoLeak(t, rec.Body.String(), "oci-registry", "10.99.88.78", "private-realm.internal")

	// Validation errors retain specific Chinese field messages without echoing raw errors.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry",
		`{"url":"http://public-reg.example","namespace":"release","mode":"anonymous","revision":0}`, true)
	assertEnvFieldErrors(t, rec, "url")
	if !strings.Contains(rec.Body.String(), "HTTPS") {
		t.Fatalf("expected HTTPS requirement hint, got %s", rec.Body.String())
	}

	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry",
		`{"url":"https://public-reg.example/extra/path","namespace":"release","mode":"anonymous","revision":0}`, true)
	assertEnvFieldErrors(t, rec, "url")
	if !strings.Contains(rec.Body.String(), "根地址") {
		t.Fatalf("expected root URL hint, got %s", rec.Body.String())
	}

	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry",
		`{"url":"https://public-reg.example","namespace":"release","tokenRealm":"ftp://bad-realm/token","mode":"anonymous","revision":0}`, true)
	assertEnvFieldErrors(t, rec, "tokenRealm")
	assertNoLeak(t, rec.Body.String(), "ftp://bad-realm")

	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry",
		`{"url":"https://public-reg.example","namespace":"release","mode":"anonymous","revision":0,"caCertPem":"`+strings.Repeat("A", (64<<10)+10)+`"}`, true)
	// Body exceeds DecodeLimit (24 KiB) or caCertPem error; verify safe Chinese error.
	if rec.Code != http.StatusBadRequest && rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("oversized caCertPem status = %d", rec.Code)
	}

	// Direct RegistryCredentialsWire validation returns safe Chinese without leaking password/secret.
	_, wireErr := environment.RegistryCredentialsWire(
		environment.EnvRegistryConfiguration{URL: "https://public-reg.example", Namespace: "release", Mode: "basic"},
		environment.EnvRegistryCredentialsInput{Username: "bad:user", Password: "REG_SECRET_PASSWORD_99"},
	)
	if wireErr == nil || !envHasHan(wireErr.Error()) {
		t.Fatalf("expected safe Chinese error from RegistryCredentialsWire, got %v", wireErr)
	}
	assertNoLeak(t, wireErr.Error(), "REG_SECRET_PASSWORD_99", "bad:user")

	// DB fault during write returns 500 with requestId and zero SQL leak.
	e03EnvDriverGlobal.mu.Lock()
	e03EnvDriverGlobal.failErr = errors.New(envPrivateFaultMarker)
	e03EnvDriverGlobal.mu.Unlock()
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/environments/prod/registry",
		`{"url":"https://public-reg.example","namespace":"release","mode":"anonymous","revision":0}`, true)
	assertInternalErrorWithRequestID(t, rec)
}

func TestEnvironmentE03IntegrationsValidationSafeErrors(t *testing.T) {
	mux := newSyntheticEnvMux(t)
	outbound.SetStaticOutboundPolicy(outbound.OutboundPolicy{Strict: true})
	outbound.SetOutboundLookupHost(func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "private-s3.internal":
			return []net.IP{net.ParseIP("10.99.88.71")}, nil
		case "private-k8s.internal":
			return []net.IP{net.ParseIP("10.99.88.72")}, nil
		case "private-up.internal":
			return []net.IP{net.ParseIP("10.99.88.73")}, nil
		case "private-oci.internal":
			return []net.IP{net.ParseIP("10.99.88.74")}, nil
		default:
			return []net.IP{net.ParseIP("203.0.113.10")}, nil
		}
	})

	// 1. object_store: SSRF refusal (env scope) must not leak purpose name or internal IP.
	rec := doSynthEnvReq(mux, http.MethodPut, "/api/v1/environments/main/integrations/object_store",
		`{"enabled":true,"config":{"endpoint":"https://private-s3.internal:9000","bucket":"ops","signatureVersion":"v4"},"credentials":{"accessKey":"ak","secretKey":"S3_SECRET_VAL_123"}}`, true)
	assertEnvFieldErrors(t, rec, "config.endpoint")
	assertNoLeak(t, rec.Body.String(), "object-store", "10.99.88.71", "S3_SECRET_VAL_123")

	// Plaintext secret in config rejected with 422 and never echoes secret value.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/integrations/object_store",
		`{"enabled":true,"config":{"endpoint":"https://public.example","bucket":"ops","secretKey":"PLAIN_SECRET_SHOULD_NOT_ECHO"}}`, true)
	assertEnvFieldErrors(t, rec, "config.secretKey")
	assertNoLeak(t, rec.Body.String(), "PLAIN_SECRET_SHOULD_NOT_ECHO")

	// 2. oci_registry: SSRF refusal on url & tokenRealm.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/environments/main/integrations/oci_registry",
		`{"enabled":true,"config":{"url":"https://private-oci.internal","namespace":"release","mode":"anonymous"}}`, true)
	assertEnvFieldErrors(t, rec, "config.url")
	assertNoLeak(t, rec.Body.String(), "oci-registry", "10.99.88.74")

	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/environments/main/integrations/oci_registry",
		`{"enabled":true,"config":{"url":"https://public.example","namespace":"release","tokenRealm":"https://private-oci.internal/token","mode":"anonymous"}}`, true)
	assertEnvFieldErrors(t, rec, "config.tokenRealm")
	assertNoLeak(t, rec.Body.String(), "oci-registry", "10.99.88.74")

	// 3. upstream_defaults: invalid alias must not echo untrusted payload; SSRF must not leak internal IP/purpose.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/environments/main/integrations/upstream_defaults",
		`{"enabled":true,"config":{"items":[{"alias":"bad alias secret_marker!!","baseUrl":"https://public.example","enabled":true}]}}`, true)
	assertEnvFieldErrors(t, rec, "config.items")
	assertNoLeak(t, rec.Body.String(), "secret_marker")

	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/environments/main/integrations/upstream_defaults",
		`{"enabled":true,"config":{"items":[{"alias":"svc1","baseUrl":"https://private-up.internal","enabled":true}]}}`, true)
	assertEnvFieldErrors(t, rec, "config.items")
	assertNoLeak(t, rec.Body.String(), "gateway-upstream", "10.99.88.73")

	// 4. k8s_cluster: malformed kubeconfig YAML must NOT leak yaml parser error or embedded secret token.
	badYAML := "apiVersion: [\n  token: KUBE_SECRET_TOKEN_999"
	payload, _ := json.Marshal(map[string]any{
		"enabled":     true,
		"config":      map[string]any{},
		"credentials": map[string]any{"kubeconfig": badYAML},
	})
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/environments/main/integrations/k8s_cluster", string(payload), true)
	assertEnvFieldErrors(t, rec, "credentials")
	assertNoLeak(t, rec.Body.String(), "yaml:", "unmarshal", "KUBE_SECRET_TOKEN_999")

	// k8s_cluster: mismatched client cert/key must NOT leak Go crypto/tls/x509 errors.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/environments/main/integrations/k8s_cluster",
		`{"enabled":true,"config":{"apiServer":"https://public.example:6443"},"credentials":{"clientCertPem":"not-a-cert","clientKeyPem":"PRIVATE_KEY_MARKER_777"}}`, true)
	assertEnvFieldErrors(t, rec, "credentials")
	assertNoLeak(t, rec.Body.String(), "tls:", "x509:", "failed to find", "PRIVATE_KEY_MARKER_777")

	// k8s_cluster: SSRF refusal on apiServer must NOT leak purpose or private IP.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/environments/main/integrations/k8s_cluster",
		`{"enabled":true,"config":{"apiServer":"https://private-k8s.internal:6443"},"credentials":{"bearerToken":"K8S_BEARER_888"}}`, true)
	assertEnvFieldErrors(t, rec, "config.apiServer")
	assertNoLeak(t, rec.Body.String(), "k8s-cluster", "10.99.88.72", "K8S_BEARER_888")

	// k8s_cluster on platform scope rejected with 422.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/integrations/k8s_cluster",
		`{"enabled":true,"config":{"apiServer":"https://public.example:6443"}}`, true)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("platform k8s_cluster status = %d, want 422", rec.Code)
	}

	// 5. DB fault returns 500 with requestId and zero SQL leak.
	e03EnvDriverGlobal.mu.Lock()
	e03EnvDriverGlobal.failErr = errors.New(envPrivateFaultMarker)
	e03EnvDriverGlobal.mu.Unlock()
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/integrations/delivery_storage",
		`{"enabled":true,"config":{"importDayCount":7}}`, true)
	assertInternalErrorWithRequestID(t, rec)
}

func TestEnvironmentE03SettingsAndHooksSafeErrors(t *testing.T) {
	hookCalled := false
	mux := newSyntheticEnvMux(t, func(context.Context, *sql.Tx, string) error {
		hookCalled = true
		return errors.New("pq: INSERT INTO private_hook_table (/private/hook.sql)")
	})

	// 1. PUT /system/settings/security: invalid allowlist entries must NOT echo untrusted input or leak raw error.
	rec := doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/settings/security",
		`{"allowlistText":"bad-ip-secret-marker","auditRetentionDays":30}`, true)
	assertEnvFieldErrors(t, rec, "allowlistText", "auditRetentionDays")
	assertNoLeak(t, rec.Body.String(), "bad-ip-secret-marker")
	if !strings.Contains(rec.Body.String(), "180") {
		t.Fatalf("expected 180-day compliance hint, got %s", rec.Body.String())
	}

	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/settings/security",
		`{"allowlistText":"10.0.0.1/999"}`, true)
	assertEnvFieldErrors(t, rec, "allowlistText")
	assertNoLeak(t, rec.Body.String(), "10.0.0.1/999")
	if !strings.Contains(rec.Body.String(), "CIDR") {
		t.Fatalf("expected CIDR hint, got %s", rec.Body.String())
	}

	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/settings/security",
		`{"outboundAllowlist":["169.254.169.254"]}`, true)
	assertEnvFieldErrors(t, rec, "outboundAllowlist")
	assertNoLeak(t, rec.Body.String(), "169.254.169.254")
	if !strings.Contains(rec.Body.String(), "受保护地址") {
		t.Fatalf("expected protected address hint, got %s", rec.Body.String())
	}

	// 2. PUT /system/settings/runtime: invalid timezone must NOT echo untrusted timezone value.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/settings/runtime",
		`{"maintenanceTimezone":"Mars/PrivateZoneSecret"}`, true)
	assertEnvFieldErrors(t, rec, "maintenanceTimezone")
	assertNoLeak(t, rec.Body.String(), "Mars/PrivateZoneSecret")

	// 3. PUT /system/settings/retention: auditRetentionDays upper/lower bounds preserve safe Chinese hints.
	rec = doSynthEnvReq(mux, http.MethodPut, "/api/v1/system/settings/retention",
		`{"auditRetentionDays":40000}`, true)
	assertEnvFieldErrors(t, rec, "auditRetentionDays")
	if !strings.Contains(rec.Body.String(), "36500") {
		t.Fatalf("expected max retention hint, got %s", rec.Body.String())
	}

	// 4. POST /system/environments: OnCreated hook failure uses httpx.InternalError and does not log/return raw error.
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	rec = doSynthEnvReq(mux, http.MethodPost, "/api/v1/system/environments", `{"name":"挂钩异常环境","class":"staging"}`, true)
	log.SetOutput(origOut)
	if !hookCalled {
		t.Fatal("expected OnCreated hook to run")
	}
	assertInternalErrorWithRequestID(t, rec, "private_hook_table", "/private/hook.sql")
	assertNoLeak(t, logBuf.String(), "private_hook_table", "/private/hook.sql")

	// 5. GET /system/integrations/status: DB error returns 500 with requestId and zero SQL leak.
	e03EnvDriverGlobal.mu.Lock()
	e03EnvDriverGlobal.failErr = &pq.Error{Code: "42P01", Message: envPrivateFaultMarker}
	e03EnvDriverGlobal.mu.Unlock()
	rec = doSynthEnvReq(mux, http.MethodGet, "/api/v1/system/integrations/status", "", true)
	assertInternalErrorWithRequestID(t, rec)

	// 6. dbconn.RespondError uses httpx.InternalError with matching X-Request-Id and zero leak.
	w := httptest.NewRecorder()
	dbconn.RespondError(w, &pq.Error{Code: "53300", Message: envPrivateFaultMarker})
	assertInternalErrorWithRequestID(t, w)
}

func TestEnvironmentE03IntegrationsAndRegistryEndToEndPostgres(t *testing.T) {
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	stageDir := t.TempDir()
	srv, err := app.New(context.Background(), db, app.Options{
		AdminPassword:    "EnvE03Pass!2026",
		EnvironmentDSN:   dsn,
		SoftwareStageDir: stageDir,
		Delivery: wire.Options{
			CredentialKey:        strings.Repeat("6b", 32),
			ObjectStoreCacheRoot: wire.ObjectStoreCacheRootFromStageDir(stageDir),
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() {
		srv.Close()
		software.SetStagingDirectory("")
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
		outbound.SetOutboundLookupHost(nil)
	})

	ts := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(ts.Close)

	// Log in as admin.
	loginRaw, _ := json.Marshal(map[string]string{"username": "admin", "password": "EnvE03Pass!2026"})
	resp, err := ts.Client().Post(ts.URL+"/api/v1/login", "application/json", bytes.NewReader(loginRaw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("login failed: %d %s", resp.StatusCode, body)
	}
	var sessionCookie, csrfCookie *http.Cookie
	for _, ck := range resp.Cookies() {
		switch ck.Name {
		case httpx.SessionCookieName:
			sessionCookie = ck
		case httpx.CSRFCookieName:
			csrfCookie = ck
		}
	}

	doReq := func(method, path string, body any, auth bool) (int, http.Header, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, ts.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if auth {
			req.AddCookie(sessionCookie)
			if csrfCookie != nil {
				req.AddCookie(csrfCookie)
				if method != http.MethodGet && method != http.MethodHead {
					req.Header.Set("X-CSRF-Token", csrfCookie.Value)
				}
			}
		}
		r, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		raw, _ := io.ReadAll(r.Body)
		return r.StatusCode, r.Header, raw
	}

	// Allow loopback 127.0.0.1 in outbound policy for controlled mock servers.
	code, _, raw := doReq(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("configure security allowlist: %d %s", code, raw)
	}

	// 1. Normal behavior: save & probe passing mock S3, OCI registry, upstream, K8s, and env registry.
	mockS3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<ListBucketResult/>`))
	}))
	t.Cleanup(mockS3.Close)

	mockRegStatus := http.StatusOK
	mockReg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(mockRegStatus)
	}))
	t.Cleanup(mockReg.Close)

	mockK8s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"gitVersion":"v1.31.0"}`))
	}))
	t.Cleanup(mockK8s.Close)

	const (
		s3SecretVal  = "E03_S3_SECRET_KEY_VALUE"
		regPassVal   = "E03_REG_SECRET_PASS_VALUE"
		k8sBearerVal = "E03_K8S_BEARER_SECRET_VALUE"
	)

	// Save & pass object_store probe.
	code, _, raw = doReq(http.MethodPut, "/api/v1/system/integrations/object_store", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"endpoint":         mockS3.URL,
			"bucket":           "prod-bucket",
			"signatureVersion": "v4",
		},
		"credentials": map[string]any{
			"accessKey": "e03-ak",
			"secretKey": s3SecretVal,
		},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("save object_store: %d %s", code, raw)
	}
	assertNoLeak(t, string(raw), s3SecretVal)

	code, _, raw = doReq(http.MethodPost, "/api/v1/system/integrations/object_store/test", nil, true)
	if code != http.StatusOK || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("passing object_store probe: %d %s", code, raw)
	}

	// Save & pass oci_registry probe, then verify 401 keeps safe Chinese HTTP status message.
	code, _, raw = doReq(http.MethodPut, "/api/v1/system/integrations/oci_registry", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"url":               mockReg.URL,
			"namespace":         "release",
			"mode":              "basic",
			"allowInsecureHttp": true,
		},
		"credentials": map[string]any{
			"username": "deployer",
			"password": regPassVal,
		},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("save oci_registry: %d %s", code, raw)
	}
	code, _, raw = doReq(http.MethodPost, "/api/v1/system/integrations/oci_registry/test", nil, true)
	if code != http.StatusOK || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("passing oci_registry probe: %d %s", code, raw)
	}
	mockRegStatus = http.StatusUnauthorized
	code, _, raw = doReq(http.MethodPost, "/api/v1/system/integrations/oci_registry/test", nil, true)
	if code != http.StatusOK || !strings.Contains(string(raw), `"ok":false`) || !strings.Contains(string(raw), "镜像仓库认证失败（HTTP 401）") {
		t.Fatalf("401 oci_registry probe: %d %s", code, raw)
	}

	// Save & pass k8s_cluster probe.
	code, _, raw = doReq(http.MethodPut, "/api/v1/environments/main/integrations/k8s_cluster", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"apiServer": mockK8s.URL,
			"namespace": "default",
		},
		"credentials": map[string]any{
			"bearerToken": k8sBearerVal,
		},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("save k8s_cluster: %d %s", code, raw)
	}
	code, _, raw = doReq(http.MethodPost, "/api/v1/environments/main/integrations/k8s_cluster/test", nil, true)
	if code != http.StatusOK || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("passing k8s_cluster probe: %d %s", code, raw)
	}

	// Save & verify normal env registry (revision 0 -> 1, then stale revision 0 -> 409 business conflict).
	code, _, raw = doReq(http.MethodPut, "/api/v1/system/environments/main/registry", map[string]any{
		"url":               mockReg.URL,
		"namespace":         "release",
		"mode":              "basic",
		"allowInsecureHttp": true,
		"revision":          0,
		"credentials": map[string]any{
			"username": "deployer",
			"password": regPassVal,
		},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("save env registry: %d %s", code, raw)
	}
	assertNoLeak(t, string(raw), regPassVal)
	code, _, _ = doReq(http.MethodPut, "/api/v1/system/environments/main/registry", map[string]any{
		"url":               mockReg.URL,
		"namespace":         "release",
		"mode":              "anonymous",
		"allowInsecureHttp": true,
		"revision":          0,
	}, true)
	if code != http.StatusConflict {
		t.Fatalf("stale env registry revision status = %d, want 409", code)
	}

	// 2. Failing probes (closed ports -> connection refused) must NEVER leak dial tcp, IPs, URLs, or secrets in response, DB view, or logs.
	mockS3.Close()
	mockReg.Close()
	mockK8s.Close()

	// Also save an upstream pointing at the closed server.
	code, _, raw = doReq(http.MethodPut, "/api/v1/system/integrations/upstream_defaults", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"items": []map[string]any{{
				"alias":     "dead_up",
				"baseUrl":   mockReg.URL,
				"timeoutMs": 1000,
				"enabled":   true,
			}},
		},
	}, true)
	if code != http.StatusOK {
		t.Fatalf("save upstream_defaults: %d %s", code, raw)
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	for _, probePath := range []string{
		"/api/v1/system/integrations/object_store/test",
		"/api/v1/system/integrations/oci_registry/test",
		"/api/v1/system/integrations/upstream_defaults/test",
		"/api/v1/environments/main/integrations/k8s_cluster/test",
	} {
		code, hdr, raw := doReq(http.MethodPost, probePath, nil, true)
		if code != http.StatusOK {
			log.SetOutput(origOut)
			t.Fatalf("failing probe %s status = %d, want 200; body=%s", probePath, code, raw)
		}
		var out struct {
			OK         bool   `json:"ok"`
			TestStatus string `json:"testStatus"`
			Message    string `json:"message"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			log.SetOutput(origOut)
			t.Fatalf("decode probe %s: %v", probePath, err)
		}
		if out.OK || out.TestStatus != "failed" || !envHasHan(out.Message) {
			log.SetOutput(origOut)
			t.Fatalf("unexpected probe %s result: %+v", probePath, out)
		}
		if hdr.Get(httpx.RequestIDHeader) == "" {
			log.SetOutput(origOut)
			t.Fatalf("probe %s missing %s header", probePath, httpx.RequestIDHeader)
		}
		assertNoLeak(t, string(raw), "dial tcp", "connection refused", "127.0.0.1", "Get \"http", "x509", "tls:", s3SecretVal, regPassVal, k8sBearerVal)
	}
	log.SetOutput(origOut)
	assertNoLeak(t, logBuf.String(), s3SecretVal, regPassVal, k8sBearerVal, "connection refused", "dial tcp")
	if !strings.Contains(logBuf.String(), "integration probe failed id=") {
		t.Fatalf("expected structured probe failure log with requestId, got: %s", logBuf.String())
	}

	// Verify persisted lastTestMessage in GET endpoints also contains zero leaked diagnostics or secrets.
	code, _, raw = doReq(http.MethodGet, "/api/v1/system/integrations", nil, true)
	if code != http.StatusOK {
		t.Fatalf("GET /system/integrations status = %d, want 200", code)
	}
	assertNoLeak(t, string(raw), "dial tcp", "connection refused", "Get \"http", s3SecretVal, regPassVal, k8sBearerVal)
	var listResp struct {
		Items []environment.IntegrationView `json:"items"`
	}
	if err := json.Unmarshal(raw, &listResp); err != nil {
		t.Fatalf("decode /system/integrations: %v", err)
	}
	for _, it := range listResp.Items {
		if it.LastTestStatus == "failed" {
			assertNoLeak(t, it.LastTestMessage, "dial tcp", "connection refused", "127.0.0.1", "Get \"http", s3SecretVal, regPassVal, k8sBearerVal)
			if !envHasHan(it.LastTestMessage) {
				t.Fatalf("expected Chinese lastTestMessage for %s, got %q", it.Kind, it.LastTestMessage)
			}
		}
	}

	code, _, raw = doReq(http.MethodGet, "/api/v1/system/integrations/status", nil, true)
	if code != http.StatusOK {
		t.Fatalf("GET /system/integrations/status status = %d, want 200", code)
	}
	assertNoLeak(t, string(raw), "dial tcp", "connection refused", "Get \"http", s3SecretVal, regPassVal, k8sBearerVal)

	code, _, raw = doReq(http.MethodGet, "/api/v1/environments/main/integrations/k8s_cluster", nil, true)
	if code != http.StatusOK {
		t.Fatalf("GET env k8s_cluster status = %d, want 200", code)
	}
	var k8sView environment.IntegrationView
	if err := json.Unmarshal(raw, &k8sView); err != nil {
		t.Fatalf("decode env k8s_cluster: %v", err)
	}
	assertNoLeak(t, string(raw), "dial tcp", "connection refused", "Get \"http", k8sBearerVal)
	assertNoLeak(t, k8sView.LastTestMessage, "127.0.0.1", "dial tcp", "connection refused", k8sBearerVal)

	// Verify unauthenticated caller is still rejected with 401.
	code, _, _ = doReq(http.MethodGet, "/api/v1/system/integrations", nil, false)
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /system/integrations = %d, want 401", code)
	}
}
