package app

import (
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

func (s *Server) registerConfigFilesFetchRoute(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/config-files/fetch",
		Permission: iam.PermConfigFileRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
	}, s.handleFetchConfigFiles)
}

// handleFetchConfigFiles replaces the legacy config-read client secret + credit handshake
// with direct Service Account / PAT Bearer token access guarded by config.file:read (方案 7.4).
func (s *Server) handleFetchConfigFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	group := strings.TrimSpace(r.URL.Query().Get("group"))
	fileFilter := strings.TrimSpace(r.URL.Query().Get("file"))
	if group == "" {
		fail(w, http.StatusUnprocessableEntity, "缺少配置分组参数 group")
		return
	}
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	if scoped.options.Delivery.CredentialKey == "" {
		fail(w, http.StatusServiceUnavailable, "配置文件解密密钥未配置")
		return
	}
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()

	fileTable := store.LegacyTablePrefix + "config_file"
	revTable := store.LegacyTablePrefix + "config_revision"
	rows, err := tx.QueryContext(r.Context(), `
SELECT f.id, f.file_name, f.current_version, rev.contents
FROM `+fileTable+` f
JOIN `+revTable+` rev ON rev.file_id=f.id AND rev.revision=f.current_version
WHERE f.appid=$1 AND f.group_name=$2 AND ($3='' OR f.file_name=$3)
ORDER BY f.file_name, f.id`, scoped.legacyAppID(), group, fileFilter)
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()

	type fetchedFile struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Version int    `json:"version"`
		Content string `json:"content"`
	}
	items := []fetchedFile{}
	for rows.Next() {
		var f fetchedFile
		var sealed []byte
		if err := rows.Scan(&f.ID, &f.Name, &f.Version, &sealed); err != nil {
			internalError(w, err)
			return
		}
		plain, err := objectstore.OpenCredential(scoped.options.Delivery.CredentialKey, "config/"+f.ID, sealed)
		if err != nil {
			internalError(w, err)
			return
		}
		f.Content = plain
		items = append(items, f)
	}
	if err := rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"environment": project,
		"group":       group,
		"items":       items,
	})
}
