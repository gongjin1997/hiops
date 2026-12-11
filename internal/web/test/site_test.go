package web_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/web"
)

func TestNewSPAServesCanonicalRoutesAssetsAndLegacyRedirects(t *testing.T) {
	h := web.Handler()

	// 1. Root redirects to /console
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/console" {
		t.Fatalf("GET / = %d loc=%q, want 303 /console", rec.Code, rec.Header().Get("Location"))
	}

	// 2. Canonical SPA routes return index.html with strict script-src CSP
	for _, p := range []string{
		"/login",
		"/activate",
		"/account",
		"/account/security",
		"/console",
		"/console/env/main/home",
		"/console/env/main/delivery/projects",
		"/console/admin/environments",
		"/console/components",
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", p, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("GET %s content-type = %q", p, ct)
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
			t.Fatalf("GET %s CSP unsafe or missing: %q", p, csp)
		}
		if !strings.Contains(rec.Body.String(), `<div id="root"></div>`) {
			t.Fatalf("GET %s missing SPA root", p)
		}
	}

	// 3. Static asset & favicon
	for _, asset := range []string{"/assets/hiops-icon.svg", "/assets/login-illustration.png", "/favicon.ico"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, asset, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", asset, rec.Code)
		}
	}

	// 4. Legacy portal URL redirects (迁移对照第 7 节)
	cases := []struct {
		from       string
		wantPrefix string
	}{
		{httpx.LegacyPrefix + "/login", "/login"},
		{httpx.LegacyPrefix + "/activate", "/activate"},
		{httpx.LegacyPrefix + "/account", "/account"},
		{httpx.LegacyPrefix + "/delivery/", "/console/env/main/delivery/projects"},
		{httpx.LegacyPrefix + "/appdeploy/", "/console/env/main/apps/templates"},
		{httpx.LegacyPrefix + "/cmdb/", "/console/env/main/assets/hosts"},
		{httpx.LegacyPrefix + "/config/", "/console/env/main/config/items"},
		{httpx.LegacyPrefix + "/systemcfg/", "/console/admin/environments"},
		{httpx.LegacyPrefix + "/nodemanage/", "/console/env/main/assets/nodes?notice="},
		{httpx.LegacySSOPrefix + "-iam/", "/login"},
	}
	for _, tc := range cases {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.from, nil))
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), tc.wantPrefix) {
			t.Fatalf("GET %s = %d loc=%q, want 303 prefix %q", tc.from, rec.Code, rec.Header().Get("Location"), tc.wantPrefix)
		}
	}

	// 5. Non-GET/HEAD rejected with 405
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/console", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /console = %d, want 405", rec.Code)
	}

	// 6. Unknown static path returns 404
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/unknown/path/not-found", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /unknown/path/not-found = %d, want 404", rec.Code)
	}
}
