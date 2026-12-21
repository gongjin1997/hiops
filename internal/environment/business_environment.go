package environment

import (
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam"
)

const businessEnvironmentKey = "viewEnvironment"

// IsLegacyDocumentPath reports whether p matches a retired microfrontend document path (retained until P8-01).
func IsLegacyDocumentPath(p string) bool {
	p = strings.TrimSuffix(p, "index.html")
	switch p {
	case httpx.LegacyPrefix + "/",
		httpx.LegacyPrefix + "/cmdb/",
		httpx.LegacyPrefix + "/appdeploy/",
		httpx.LegacyPrefix + "/config/",
		httpx.LegacyPrefix + "/delivery/",
		httpx.LegacyPrefix + "/deployDelivers/",
		httpx.LegacyPrefix + "/systemcfg/":
		return true
	}
	return false
}

// A document keeps its environment across independent tabs. Browsers send the
// explicit header for API calls. Native links and downloads carry the same
// environment in their URL or in the same-origin referring document.
func RequestedBusinessEnvironment(r *http.Request) (string, bool) {
	query, present := pageEnvironmentInQuery(r.URL.RawQuery)
	if values := r.Header.Values(httpx.CanonicalEnvHeader); len(values) > 0 {
		if len(values) != 1 || !ValidPageEnvironment(values[0]) || present && values[0] != query {
			return "", true
		}
		return values[0], true
	}
	if present {
		return query, true
	}
	if r.Referer() == "" {
		return "", false
	}
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.User != nil || !strings.EqualFold(ref.Host, r.Host) || ref.Scheme != "http" && ref.Scheme != "https" || r.TLS != nil && ref.Scheme != "https" || !IsLegacyDocumentPath(ref.Path) {
		return "", false
	}
	return pageEnvironmentInQuery(ref.RawQuery)
}

func ValidPageEnvironment(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

// URL.Query silently discards malformed values. A broken bookmark still pins
// a scope and must never be interpreted as a request for the session default.
func pageEnvironmentInQuery(raw string) (string, bool) {
	var id string
	var found bool
	for part := range strings.SplitSeq(raw, "&") {
		key, value, _ := strings.Cut(part, "=")
		key, _ = url.QueryUnescape(key)
		if key != businessEnvironmentKey {
			continue
		}
		var err error
		id, err = url.QueryUnescape(value)
		if found || err != nil || !ValidPageEnvironment(id) {
			return "", true
		}
		found = true
	}
	return id, found
}

// Keep the page selection out of the original query contract. In particular,
// preserve the encoding and ordering of all business parameters.
func RemovePageSelector(r *http.Request) {
	if _, present := pageEnvironmentInQuery(r.URL.RawQuery); !present {
		return
	}
	parts := strings.Split(r.URL.RawQuery, "&")
	kept := parts[:0]
	for _, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		decoded, _ := url.QueryUnescape(key)
		if decoded != businessEnvironmentKey {
			kept = append(kept, part)
		}
	}
	r.URL.RawQuery = strings.Join(kept, "&")
	r.RequestURI = r.URL.RequestURI()
}

func (s *Service) BusinessEnvironment(r *http.Request, actor string) (environmentView, error) {
	id, explicit := RequestedBusinessEnvironment(r)
	if !explicit {
		return s.ActiveEnvironment(r, actor)
	}
	if id == "" {
		return environmentView{}, sql.ErrNoRows
	}
	row := s.DB.QueryRowContext(r.Context(), `SELECT `+environmentColumns+`,CASE WHEN u.is_admin THEN 'admin' ELSE m.role END AS role
 FROM env_environments p
 JOIN iam_users u ON u.id=$1 AND `+iam.ActiveLocalAccount+`
 LEFT JOIN iam_memberships m ON m.project_id=p.id AND m.user_id=u.id
 WHERE p.id=$2 AND p.deleted_at IS NULL AND (u.is_admin OR m.user_id IS NOT NULL)`, actor, id)
	return s.scanEnvironment(row)
}

func UnavailableBusinessPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>环境不可访问 · 运维平台</title></head><body><main><h1>此环境已不可访问</h1><p>请选择仍有权限的环境。</p><a href="`+httpx.LegacyPrefix+`/#/platform" rel="noreferrer">返回运维门户</a></main></body></html>`)
	}
}
