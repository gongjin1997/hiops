package web_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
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
	for _, asset := range []string{"/assets/hiops-icon.svg", "/favicon.ico"} {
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
		{httpx.LegacyPrefix + "/activate", "/login"},
		{"/activate", "/login"},
		{"/activate/?code=abc", "/login"},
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
		if strings.HasPrefix(tc.from, httpx.LegacyPrefix) || strings.HasPrefix(tc.from, httpx.LegacySSOPrefix) {
			if rec.Code != 404 || rec.Header().Get("Location") != "" {
				t.Fatalf("retired route %s returned %d", tc.from, rec.Code)
			}
			current := strings.Split(tc.wantPrefix, "?")[0]
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", current, nil))
			if w.Code != 200 {
				t.Fatalf("canonical destination %s: %d", current, w.Code)
			}
		} else if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), tc.wantPrefix) {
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

// TestPrecompressedAssets checks the build-time .br/.gz siblings are served for clients that
// accept them, and that the decoded gzip body is byte-identical to the plain asset (DESIGN.md 9.8).
func TestPrecompressedAssets(t *testing.T) {
	h := web.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	m := regexp.MustCompile(`/assets/index-[A-Za-z0-9_-]+\.js`).FindString(rec.Body.String())
	if m == "" {
		t.Fatal("index.html does not reference the main bundle")
	}
	get := func(enc string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, m, nil)
		if enc != "" {
			req.Header.Set("Accept-Encoding", enc)
		}
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		if r.Code != http.StatusOK {
			t.Fatalf("GET %s (%s) = %d", m, enc, r.Code)
		}
		return r
	}
	plain := get("")
	if plain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("plain request got encoding %q", plain.Header().Get("Content-Encoding"))
	}
	br := get("gzip, deflate, br")
	if br.Header().Get("Content-Encoding") != "br" || !strings.Contains(br.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("br request: encoding=%q vary=%q", br.Header().Get("Content-Encoding"), br.Header().Get("Vary"))
	}
	if ct := br.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("br content-type = %q", ct)
	}
	gz := get("gzip")
	if gz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip request: encoding=%q", gz.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decoded, plain.Body.Bytes()) {
		t.Fatal("decoded gzip body differs from the plain asset")
	}
	if got := get("br;q=0, gzip;q=0"); got.Header().Get("Content-Encoding") != "" {
		t.Fatalf("q=0 must disable encodings, got %q", got.Header().Get("Content-Encoding"))
	}
}
