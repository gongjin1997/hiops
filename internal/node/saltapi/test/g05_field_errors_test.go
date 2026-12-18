package saltapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func doG05JSON(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertG05Fields(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantFields ...string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("HTTP %d, want %d: %s", rec.Code, wantStatus, rec.Body.String())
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
		t.Fatalf("decode body %s: %v", rec.Body.String(), err)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("code=%q want %q: %s", env.Error.Code, httpx.ErrCodeValidationFailed, rec.Body.String())
	}
	got := map[string]bool{}
	for _, f := range env.Error.Details.Fields {
		got[f.Field] = true
	}
	for _, wf := range wantFields {
		if !got[wf] {
			t.Fatalf("missing field %q in %+v (body=%s)", wf, env.Error.Details.Fields, rec.Body.String())
		}
	}
}

func TestG05SaltMemberLookupAndNodeEnrollFieldErrorsPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	agentBin := filepath.Join(t.TempDir(), "hiops-agent")
	if err := os.WriteFile(agentBin, []byte("g05-test-agent-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(agentBin, 0o755); err != nil {
		t.Fatal(err)
	}

	const adminPass = "G05Admin!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:         adminPass,
		EnvironmentDSN:        dsn,
		EnrollmentAgentBinary: agentBin,
		Delivery:              delivwire.Options{CredentialKey: strings.Repeat("9a", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler(nil)

	loginRec := doG05JSON(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin",
		"password": adminPass,
	}, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var admin *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == httpx.SessionCookieName {
			admin = c
		}
	}
	if admin == nil {
		t.Fatal("missing admin session cookie")
	}

	// 1. Salt delete binding missing assetId -> 422 details.fields=[assetId]
	assertG05Fields(t, doG05JSON(t, h, http.MethodDelete, "/api/v1/environments/main/salt/bindings", nil, admin),
		http.StatusUnprocessableEntity, "assetId")

	// 2. Salt upsert managed file for unbound assetId -> 422 details.fields=[assetId]
	assertG05Fields(t, doG05JSON(t, h, http.MethodPut, "/api/v1/environments/main/salt/managed-files", map[string]any{
		"assetId":     "unbound-host-01",
		"source":      "salt://file/app.conf",
		"destination": "/opt/hiops/files/app.conf",
		"sha256":      strings.Repeat("a", 64),
	}, admin), http.StatusUnprocessableEntity, "assetId")

	// 3. Salt delete managed file missing assetId & ruleVersion -> 422 details.fields=[assetId, ruleVersion]
	assertG05Fields(t, doG05JSON(t, h, http.MethodDelete, "/api/v1/environments/main/salt/managed-files", nil, admin),
		http.StatusUnprocessableEntity, "assetId", "ruleVersion")

	// 4. Environment member lookup invalid username -> 422 details.fields=[username]
	assertG05Fields(t, doG05JSON(t, h, http.MethodGet, "/api/v1/system/environments/main/members/lookup?username=!", nil, admin),
		http.StatusUnprocessableEntity, "username")

	// 5. Node enrollment invalid name/address/environment -> 422 details.fields=[name, address, environment]
	assertG05Fields(t, doG05JSON(t, h, http.MethodPost, "/api/v1/environments/main/node-enrollments", map[string]any{
		"name":        "bad host!",
		"address":     "not-an-ip",
		"environment": "a/b",
	}, admin), http.StatusUnprocessableEntity, "name", "address", "environment")

	// 6. Node enrollment unregistered target environment -> 422 details.fields=[environment]
	assertG05Fields(t, doG05JSON(t, h, http.MethodPost, "/api/v1/environments/main/node-enrollments", map[string]any{
		"name":        "node-g05-01",
		"address":     "192.0.2.55",
		"environment": "nonexistent-target",
	}, admin), http.StatusUnprocessableEntity, "environment")

	// 7. Verify rejected writes persisted zero rows in salt managed files and node enrollments.
	var listResp struct {
		Items []json.RawMessage `json:"items"`
	}
	filesRec := doG05JSON(t, h, http.MethodGet, "/api/v1/environments/main/salt/managed-files", nil, admin)
	if filesRec.Code != http.StatusOK {
		t.Fatalf("GET salt/managed-files failed: %d %s", filesRec.Code, filesRec.Body.String())
	}
	if err := json.Unmarshal(filesRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode salt/managed-files: %v", err)
	}
	if len(listResp.Items) != 0 {
		t.Fatalf("expected 0 managed file rules after rejected writes, got %d", len(listResp.Items))
	}
	var enrollCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM node_enrollments`).Scan(&enrollCount); err != nil {
		t.Fatal(err)
	}
	if enrollCount != 0 {
		t.Fatalf("expected 0 node enrollments after rejected writes, got %d", enrollCount)
	}
}
