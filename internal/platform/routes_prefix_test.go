package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hiops/internal/webui"
)

func TestCanonicalRoutePrefixesAndLegacyAgentCompatibility(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	db := freshIntegrationDB(t, dsn)
	const password = "hiops-route-prefix-fixture-pw"
	s, err := New(context.Background(), db, Options{AdminPassword: password})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(webui.Handler())

	// 1. Canonical page and static asset prefixes.
	for _, p := range []string{"/login", "/activate", "/account", "/console", "/console/overview", "/assets/login-illustration.png"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d want=200", p, rec.Code)
		}
	}

	// 2. Canonical /api/v1/ authentication & core route table.
	var bootstrap map[string]any
	identityRequest(t, h, http.MethodGet, "/api/v1/bootstrap", nil, nil, http.StatusOK, &bootstrap)
	if bootstrap["user"] != nil {
		t.Fatalf("unexpected anonymous bootstrap: %v", bootstrap)
	}

	loginRes := identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{"username": "admin", "password": password}, nil, http.StatusOK, nil)
	if len(loginRes.Result().Cookies()) == 0 {
		t.Fatal("POST /api/v1/login did not issue session cookie")
	}
	cookie := loginRes.Result().Cookies()[0]

	canonicalAPIGets := []string{
		"/api/v1/session",
		"/api/v1/accounts",
		"/api/v1/environments",
		"/api/v1/system/environments",
		"/api/v1/system/integrations/status",
		"/api/v1/environments/main/overview",
		"/api/v1/environments/main/audit",
		"/api/v1/environments/main/members",
		"/api/v1/environments/main/nodes",
		"/api/v1/environments/main/configs",
		"/api/v1/environments/main/artifacts",
		"/api/v1/environments/main/releases",
		"/api/v1/environments/main/changes",
		"/api/v1/environments/main/inventory",
		"/api/v1/environments/main/operations",
		"/api/v1/environments/main/settings",
		"/api/v1/environments/main/workflows",
		"/api/v1/environments/main/schedules",
		"/api/v1/environments/main/telemetry",
		"/api/v1/environments/main/incidents",
		"/api/v1/environments/main/gateway",
		"/api/v1/environments/main/node-enrollments",
		"/api/v1/environments/main/host-services",
	}
	for _, p := range canonicalAPIGets {
		rec := identityRequest(t, h, http.MethodGet, p, nil, cookie, http.StatusOK, nil)
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET %s: Cache-Control=%q want=no-store", p, rec.Header().Get("Cache-Control"))
		}
		// Legacy /api/v1 alias must keep serving identically during transition.
		alias := legacyAPIV1Prefix + strings.TrimPrefix(p, apiV1Prefix)
		identityRequest(t, h, http.MethodGet, alias, nil, cookie, http.StatusOK, nil)
	}

	// Unknown /api/ and /agent/ paths must return JSON 404 with no-store.
	for _, unknown := range []string{"/api/v1/does-not-exist", "/agent/v1/does-not-exist", legacyAPIV1Prefix + "/does-not-exist"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, unknown, nil))
		if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET %s: status=%d cache=%q", unknown, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}

	// 3. Register a node via /api/v1 and verify BOTH /agent/v1/... and legacy node aliases work.
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/nodes", map[string]string{
		"name":        "prefix-node-01",
		"environment": "development",
		"address":     "10.10.0.11",
	}, cookie, http.StatusCreated, &created)
	if created.ID == "" || created.Token == "" {
		t.Fatalf("expected created node id and token, got %+v", created)
	}

	callAgent := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Node-ID", created.ID)
		req.Header.Set("Authorization", "Bearer "+created.Token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Every polling endpoint must succeed on both canonical /agent/v1/... and legacy prefix.
	agentPollCases := []struct {
		suffix string
		body   string
	}{
		{"/claim", ""},
		{"/operations/claim", ""},
		{"/provision/claim", ""},
		{"/lifecycle/claim", ""},
		{"/installed-services/claim", ""},
		{"/peer-probes/claim", ""},
	}
	for _, tc := range agentPollCases {
		for _, prefix := range []string{agentAPIPrefix, legacyAgentPrefix} {
			rec := callAgent(http.MethodPost, prefix+tc.suffix, tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("POST %s%s: status=%d body=%s", prefix, tc.suffix, rec.Code, rec.Body.String())
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("POST %s%s: Cache-Control=%q want=no-store", prefix, tc.suffix, rec.Header().Get("Cache-Control"))
			}
		}
	}

	// Verify inventory submission on both canonical and legacy node paths.
	invBody := `{"hostname":"prefix-node-01","os":"linux","arch":"amd64","cpuCount":2}`
	for _, prefix := range []string{agentAPIPrefix, legacyAgentPrefix} {
		rec := callAgent(http.MethodPost, prefix+"/inventory", invBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s/inventory: status=%d body=%s", prefix, rec.Code, rec.Body.String())
		}
	}

	// Verify enrollment and task routes are bound (not generic 404) on both canonical and legacy paths.
	boundChecks := []struct {
		method string
		suffix string
	}{
		{http.MethodPost, "/enrollment/claim"},
		{http.MethodPost, "/enrollment/observe"},
		{http.MethodPost, "/provision/candidate"},
		{http.MethodPost, "/provision/boot"},
		{http.MethodPost, "/provision/result/nonexistent"},
		{http.MethodPost, "/lifecycle/result/nonexistent"},
		{http.MethodPost, "/peer-probes/result/nonexistent"},
		{http.MethodPost, "/operations/nonexistent/result"},
		{http.MethodGet, "/operations/nonexistent/file"},
		{http.MethodGet, "/tasks/nonexistent/artifact"},
		{http.MethodGet, "/tasks/nonexistent/software-package"},
		{http.MethodPost, "/tasks/nonexistent/report"},
	}
	for _, tc := range boundChecks {
		for _, prefix := range []string{agentAPIPrefix, legacyAgentPrefix} {
			rec := callAgent(tc.method, prefix+tc.suffix, `{}`)
			if rec.Code == http.StatusNotFound && strings.Contains(rec.Body.String(), "接口不存在") {
				t.Fatalf("%s %s%s fell through to 404 fallback", tc.method, prefix, tc.suffix)
			}
		}
	}
}
