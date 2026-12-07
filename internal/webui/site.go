// Package webui serves LiveOps business applications, account pages and system settings.
package webui

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"liveops/internal/businesspage"
)

//go:embed all:dist releases/*.zip entry.js login-required.js navigation.js navigation.css settings-entry.js page-environment.js resource-orders.html resource-orders.js resource-orders.css role-controls.js role-controls.css agent-maintenance.js
var files embed.FS

var navigationAssets = func() map[string][]byte {
	data := make(map[string][]byte)
	for _, name := range []string{"navigation.js", "navigation.css", "settings-entry.js", "page-environment.js", "resource-orders.js", "resource-orders.css", "role-controls.js", "role-controls.css", "agent-maintenance.js"} {
		src, err := files.ReadFile(name)
		if err != nil {
			panic(err)
		}
		if name == "settings-entry.js" || name == "page-environment.js" {
			src = bytes.Replace(src, []byte("/* businesspage/routes.json */ null"), []byte(businesspage.Manifest()), 1)
		}
		data["/liveops/"+name] = src
	}
	return data
}()

type publishedSite struct {
	assets    map[string]*zip.File
	prepared  map[string]*preparedAsset
	pages     map[string]string
	appAssets http.Handler
}

var inlineScripts = regexp.MustCompile(`(?is)<script\s*>(.*?)</script>`)
var publishedViewport = regexp.MustCompile(`(?i)<meta\s+name="viewport"\s+content="[^"]+"\s*/?>`)

const scalableViewport = `<meta name="viewport" content="width=device-width, initial-scale=1">`

func Handler() http.Handler {
	sub, err := fs.Sub(files, "dist")
	if err != nil {
		panic(err)
	}
	site := &publishedSite{assets: map[string]*zip.File{}, prepared: map[string]*preparedAsset{}, pages: map[string]string{}, appAssets: http.StripPrefix("/liveops/ui", http.FileServer(http.FS(sub)))}
	for _, bundle := range []string{"releases/liveops-ui-1.9.13.296.zip", "releases/liveops-shared-header.zip"} {
		raw, err := files.ReadFile(bundle)
		if err != nil {
			panic(err)
		}
		archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			panic(err)
		}
		for _, f := range archive.File {
			if f.FileInfo().IsDir() || !fs.ValidPath(f.Name) || !isBrowserFile(f.Name) {
				continue
			}
			_, suffix, ok := strings.Cut(f.Name, "/")
			if !ok {
				continue
			}
			pathname := "/" + suffix
			if strings.HasPrefix(f.Name, "liveops_ui/") {
				if !strings.HasPrefix(suffix, "liveops/") {
					pathname = "/liveops/" + suffix
				}
			}
			if _, exists := site.assets[pathname]; exists {
				panic("duplicate UI path " + pathname)
			}
			site.assets[pathname] = f
			if prepare := publishedAdapter(pathname); prepare != nil {
				site.prepared[pathname] = &preparedAsset{prepare: prepare}
			}
			if path.Base(pathname) == "index.html" {
				site.pages[strings.TrimSuffix(pathname, "index.html")] = pathname
			}
		}
	}
	return site
}

func isBrowserFile(name string) bool {
	switch path.Ext(name) {
	case ".html", ".js", ".css", ".ico", ".png", ".svg", ".ttf", ".woff", ".woff2":
		return true
	}
	return false
}

func (s *publishedSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(405)
		return
	}
	urlPath := r.URL.Path
	switch {
	case urlPath == "/":
		// The fragment is only available to the browser. Preserve links issued by the earlier console.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, "index.html", time.Time{}, strings.NewReader(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>LiveOps</title><script src="/entry.js" defer></script></head><body><noscript><a href="/liveops/#/platform">LiveOps</a></noscript></body></html>`))
		return
	case navigationAssets[urlPath] != nil:
		name := path.Base(urlPath)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(navigationAssets[urlPath]))
		return
	case urlPath == "/entry.js" || urlPath == "/login-required.js":
		b, _ := files.ReadFile(strings.TrimPrefix(urlPath, "/"))
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, path.Base(urlPath), time.Time{}, bytes.NewReader(b))
		return
	case urlPath == "/liveops/workspace" || urlPath == "/liveops/workspace/" || urlPath == "/liveops/workspace/index.html":
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/liveops/#/platform", http.StatusSeeOther)
		return
	case urlPath == "/liveops/resource-orders":
		target := urlPath + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	case urlPath == "/liveops/resource-orders/" || urlPath == "/liveops/resource-orders/index.html":
		page, err := files.ReadFile("resource-orders.html")
		if err != nil {
			http.Error(w, "页面未安装", http.StatusInternalServerError)
			return
		}
		if id := r.PathValue("viewEnvironment"); id != "" {
			tag := `<head><script src="/liveops/page-environment.js" data-environment="` + html.EscapeString(id) + `"></script>`
			page = bytes.Replace(page, []byte("<head>"), []byte(tag), 1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", pagePolicy(page))
		http.ServeContent(w, r, "resource-orders.html", time.Time{}, bytes.NewReader(page))
		return
	case urlPath == "/liveops/login" || urlPath == "/liveops/activate" || urlPath == "/liveops/account":
		page, err := files.ReadFile("dist/index.html")
		if err != nil {
			http.Error(w, "页面未安装", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(page))
		return
	case urlPath == "/liveops/account/" || urlPath == "/liveops/login/" || urlPath == "/liveops/activate/" ||
		urlPath == "/login" || urlPath == "/activate" || urlPath == "/account" || urlPath == "/account/" ||
		urlPath == "/roma-web-iam" || urlPath == "/roma-web-iam/" || urlPath == "/roma-web-iam/index.html":
		target := strings.TrimSuffix(urlPath, "/")
		switch target {
		case "/login", "/account", "/activate":
			target = "/liveops" + target
		case "/roma-web-iam", "/roma-web-iam/index.html":
			target = "/liveops/login"
		}
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	case strings.HasPrefix(urlPath, "/liveops/ui/assets/") || urlPath == "/liveops/ui/login-illustration.png":
		s.appAssets.ServeHTTP(w, r)
		return
	case urlPath == "/favicon.ico":
		urlPath = "/roma-web-common/header/images/hic-logo.v.0828.2001.ico"
	}
	if _, exists := s.pages[urlPath+"/"]; exists {
		target := r.URL.EscapedPath() + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	if index, ok := s.pages[urlPath]; ok {
		urlPath = index
	}
	if strings.HasPrefix(urlPath, "/liveops/roma/common/header/js/") {
		urlPath = "/roma-web-common/header/js/" + strings.TrimPrefix(urlPath, "/liveops/roma/common/header/js/")
	}
	if strings.HasPrefix(urlPath, "/roma/common/header/") {
		urlPath = "/roma-web-common/header/" + strings.TrimPrefix(urlPath, "/roma/common/header/")
	}
	// Both HTML releases refer to this shared icon under module-relative images/.
	if (urlPath == "/roma-web-iam/images/hic-logo.v.0828.2001.ico" || urlPath == "/liveops/appdeploy/images/hic-logo.v.0828.2001.ico" || urlPath == "/liveops/cmdb/images/hic-logo.v.0828.2001.ico") && s.assets[urlPath] == nil {
		urlPath = "/roma-web-common/header/images/hic-logo.v.0828.2001.ico"
	}
	f, ok := s.assets[urlPath]
	if !ok {
		http.NotFound(w, r)
		return
	}
	ext := path.Ext(urlPath)
	ct := mime.TypeByExtension(ext)
	if ext == ".js" {
		ct = "text/javascript; charset=utf-8"
	}
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if prepared := s.prepared[urlPath]; prepared != nil {
		prepared.serve(w, r, urlPath, f)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	w.Header().Set("ETag", fmt.Sprintf(`"%x-%x"`, f.CRC32, f.UncompressedSize64))
	w.Header().Set("Content-Length", strconv.FormatUint(f.UncompressedSize64, 10))
	content := &archiveContent{file: f}
	defer content.Close()
	http.ServeContent(w, r, path.Base(urlPath), time.Time{}, content)
}

// The original entry pages contain a few inline publicPath/routerBase assignments.
// Allow the exact released scripts while keeping unrelated inline code blocked.
func pagePolicy(html []byte) string {
	var hashes []string
	for _, m := range inlineScripts.FindAllSubmatch(html, -1) {
		h := sha256.Sum256(m[1])
		hashes = append(hashes, "'sha256-"+base64.StdEncoding.EncodeToString(h[:])+"'")
	}
	return "default-src 'self'; script-src 'self' " + strings.Join(hashes, " ") + "; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"
}
