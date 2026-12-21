// Package web serves the embedded Hand Infra OPS React SPA.
package web

import (
	"bytes"
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var files embed.FS

const spaCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"

type spaSite struct {
	indexHTML []byte
	assets    http.Handler
	files     fs.FS
}

// Handler returns the HTTP handler serving the embedded new SPA.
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
		files:     sub,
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
		if s.servePrecompressed(w, r) {
			return
		}
		s.assets.ServeHTTP(w, r)
		return
	case p == "/login" || p == "/account" || strings.HasPrefix(p, "/account/") ||
		p == "/console" || strings.HasPrefix(p, "/console/"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", spaCSP)
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(s.indexHTML))
		return
	case p == "/login/":
		target := strings.TrimSuffix(p, "/")
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	case p == "/activate" || p == "/activate/":
		// 激活页已删除（docs/design/页面设计.md 7.9）：旧链接打开登录页；不带原查询串，旧的激活码不再往下传
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	http.NotFound(w, r)
}

func (s *spaSite) servePrecompressed(w http.ResponseWriter, r *http.Request) bool {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if !strings.HasPrefix(name, "assets/") {
		return false
	}
	accept := r.Header.Get("Accept-Encoding")
	for _, enc := range []struct{ token, ext string }{{"br", ".br"}, {"gzip", ".gz"}} {
		if !acceptsEncoding(accept, enc.token) {
			continue
		}
		data, err := fs.ReadFile(s.files, name+enc.ext)
		if err != nil {
			continue
		}
		h := w.Header()
		h.Set("Content-Encoding", enc.token)
		h.Add("Vary", "Accept-Encoding")
		if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
			h.Set("Content-Type", ct)
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
		return true
	}
	w.Header().Add("Vary", "Accept-Encoding")
	return false
}

func acceptsEncoding(header, token string) bool {
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(fields[0]), token) {
			continue
		}
		for _, f := range fields[1:] {
			if q := strings.TrimSpace(f); q == "q=0" || q == "q=0.0" || q == "q=0.00" || q == "q=0.000" {
				return false
			}
		}
		return true
	}
	return false
}
