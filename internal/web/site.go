// Package web serves the embedded Hand Infra OPS React SPA and clean legacy-URL redirects (DESIGN.md 2.8 & P6-16).
package web

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hiops/internal/httpx"
)

//go:embed all:dist
var files embed.FS

const spaCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"

type spaSite struct {
	indexHTML []byte
	assets    http.Handler
}

// Handler returns the HTTP handler serving the embedded new SPA and legacy URL redirects.
func Handler() http.Handler {
	sub, err := fs.Sub(files, "dist")
	if err != nil {
		panic(err)
	}
	indexHTML, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		panic("dist/index.html not built: " + err.Error())
	}
	return &spaSite{
		indexHTML: indexHTML,
		assets:    http.FileServer(http.FS(sub)),
	}
}

func (s *spaSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	p := r.URL.Path

	switch {
	case p == "/":
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/console", http.StatusSeeOther)
		return
	case p == "/favicon.ico":
		clone := r.Clone(r.Context())
		clone.URL.Path = "/assets/hiops-icon.svg"
		w.Header().Set("Cache-Control", "public, max-age=86400")
		s.assets.ServeHTTP(w, clone)
		return
	case strings.HasPrefix(p, "/assets/"):
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		s.assets.ServeHTTP(w, r)
		return
	case p == "/login" || p == "/activate" || p == "/account" || strings.HasPrefix(p, "/account/") ||
		p == "/console" || strings.HasPrefix(p, "/console/"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", spaCSP)
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(s.indexHTML))
		return
	case p == "/login/" || p == "/activate/":
		target := strings.TrimSuffix(p, "/")
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	if target, ok := legacyRedirectTarget(p, r.URL.RawQuery); ok {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	http.NotFound(w, r)
}

// legacyRedirectTarget maps retired portal URLs (迁移对照第 7 节) to canonical SPA routes
// using centralized compatibility constants from internal/httpx.
func legacyRedirectTarget(p, rawQuery string) (string, bool) {
	prefix := httpx.LegacyPrefix
	if p == httpx.LegacySSOPrefix+"-iam" || p == httpx.LegacySSOPrefix+"-iam/" || p == httpx.LegacySSOPrefix+"-iam/index.html" {
		return withQuery("/login", rawQuery), true
	}
	if p != prefix && !strings.HasPrefix(p, prefix+"/") {
		return "", false
	}
	rest := strings.TrimPrefix(p, prefix)
	rest = strings.TrimSuffix(rest, "/index.html")
	trimmed := strings.TrimSuffix(rest, "/")

	switch trimmed {
	case "", "/workspace":
		return "/console", true
	case "/login":
		return withQuery("/login", rawQuery), true
	case "/activate":
		return withQuery("/activate", rawQuery), true
	case "/account":
		return withQuery("/account", rawQuery), true
	}

	switch {
	case strings.HasPrefix(rest, "/delivery"), strings.HasPrefix(rest, "/deployDelivers"):
		return "/console/env/main/delivery/projects", true
	case strings.HasPrefix(rest, "/appdeploy"):
		return "/console/env/main/apps/templates", true
	case strings.HasPrefix(rest, "/cmdb"):
		return "/console/env/main/assets/hosts", true
	case strings.HasPrefix(rest, "/config"):
		return "/console/env/main/config/items", true
	case strings.HasPrefix(rest, "/systemcfg"):
		return "/console/admin/environments", true
	case strings.HasPrefix(rest, "/nodemanage"):
		return "/console/env/main/assets/nodes?notice=" + url.QueryEscape("原节点平台已下线，执行节点在这里"), true
	case strings.HasPrefix(rest, "/"+httpx.LegacyPathSegment+"Iac"):
		return "/console/env/main/home?notice=" + url.QueryEscape("该功能已下线"), true
	}
	return "", false
}

func withQuery(target, rawQuery string) string {
	if rawQuery == "" {
		return target
	}
	return target + "?" + rawQuery
}
