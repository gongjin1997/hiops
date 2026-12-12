package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"hiops/internal/approval"
	"hiops/internal/httpx"
	"hiops/internal/upgrade"
)

// TestLegacyRiskApprovalProtectsInstallationHistory verifies Z4: clearing platform
// installation history succeeds directly for platform admin without any high-risk
// approval order, while still rejecting non-platform-admin callers.
func TestLegacyRiskApprovalProtectsInstallationHistory(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	envAdminUser := grantProjectionUser(t, h, admin, "main", "non-platform-admin", "admin")
	envAdmin := loginProjectionUser(t, h, envAdminUser.Username)
	if err = s.UpgradeService().RecordRunningInstallation(context.Background()); err != nil {
		t.Fatal(err)
	}
	var install string
	if err = db.QueryRow("SELECT id FROM upgrade_platform_installs").Scan(&install); err != nil {
		t.Fatal(err)
	}
	api := httpx.LegacyPrefix + "/api/v1/environments/main/operation-risk"
	request := func(method, p string, body any, cookies []*http.Cookie, status int) httpx.PortalInput {
		t.Helper()
		b, e := json.Marshal(body)
		if e != nil {
			t.Fatal(e)
		}
		r := httptest.NewRequest(method, p, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out httpx.PortalInput
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %s: got %d want %d: %s", method, p, w.Code, status, w.Body.String())
		}
		return out
	}
	// Even if legacy risk policy row is enabled, Z4 removes high-risk approval blocking.
	request("PUT", api+"/policy/"+approval.RiskClearInstallation, httpx.PortalInput{"enabled": true}, []*http.Cookie{admin}, 200)
	clear := upgrade.InstallationAPI + "/clear/" + install
	request("DELETE", clear, nil, []*http.Cookie{envAdmin}, 403)
	res := request("DELETE", clear, nil, []*http.Cookie{admin}, 200)
	if res["code"] != "200" {
		t.Fatalf("expected platform admin clear without approval order to succeed: %+v", res)
	}
	// Re-clearing already hidden record returns portal error code 5000.
	again := request("DELETE", clear, nil, []*http.Cookie{admin}, 200)
	if again["code"] != "5000" {
		t.Fatalf("expected portal code 5000 on already cleared record: %+v", again)
	}
}
