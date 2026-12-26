package node_test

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

func doJSON(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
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

func assertFields(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantFields ...string) {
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

func TestMemberLookupAndNodeEnrollFieldErrorsPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	agentBin := filepath.Join(t.TempDir(), "hiops-agent")
	if err := os.WriteFile(agentBin, []byte("test-agent-binary"), 0o755); err != nil {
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

	loginRec := doJSON(t, h, http.MethodPost, "/api/v1/login", map[string]string{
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

	// 1. Environment member lookup invalid username -> 422 details.fields=[username]
	assertFields(t, doJSON(t, h, http.MethodGet, "/api/v1/system/environments/main/members/lookup?username=!", nil, admin),
		http.StatusUnprocessableEntity, "username")

	// 2. Node enrollment invalid name/address/environment -> 422 details.fields=[name, address, environment]
	assertFields(t, doJSON(t, h, http.MethodPost, "/api/v1/environments/main/node-enrollments", map[string]any{
		"name":        "bad host!",
		"address":     "not-an-ip",
		"environment": "a/b",
	}, admin), http.StatusUnprocessableEntity, "name", "address", "environment")

	// 3. Node enrollment unregistered target environment -> 422 details.fields=[environment]
	assertFields(t, doJSON(t, h, http.MethodPost, "/api/v1/environments/main/node-enrollments", map[string]any{
		"name":        "node-01",
		"address":     "192.0.2.55",
		"environment": "nonexistent-target",
	}, admin), http.StatusUnprocessableEntity, "environment")

	// 4. Rejected requests leave no enrollment behind.
	var enrollCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM node_enrollments`).Scan(&enrollCount); err != nil {
		t.Fatal(err)
	}
	if enrollCount != 0 {
		t.Fatalf("expected 0 node enrollments after rejected writes, got %d", enrollCount)
	}
}
