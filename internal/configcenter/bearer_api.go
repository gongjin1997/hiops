package configcenter

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

// BearerFetchScope holds the scoped database, app ID, and credential key needed to serve config file fetches.
type BearerFetchScope struct {
	DB            *sql.DB
	AppID         string
	CredentialKey string
}

// BearerFetchAPI serves direct Bearer token config file downloads guarded by config.file:read (方案 7.4).
type BearerFetchAPI struct {
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ReadPermission    string
	ProjectAuth       func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvScope      func(ctx context.Context, project string) (BearerFetchScope, func(), error)
}

func (a BearerFetchAPI) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/config-files/fetch",
		Permission: a.ReadPermission,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
	}, a.handleFetchConfigFiles)
}

func (a BearerFetchAPI) handleFetchConfigFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	group := strings.TrimSpace(r.URL.Query().Get("group"))
	fileFilter := strings.TrimSpace(r.URL.Query().Get("file"))
	if group == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "缺少配置分组参数 group")
		return
	}
	scoped, cleanup, err := a.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	if scoped.CredentialKey == "" {
		httpx.Fail(w, http.StatusServiceUnavailable, "配置文件解密密钥未配置")
		return
	}
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.InternalError(w, err)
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
ORDER BY f.file_name, f.id`, scoped.AppID, group, fileFilter)
	if err != nil {
		httpx.InternalError(w, err)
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
			httpx.InternalError(w, err)
			return
		}
		plain, err := keyring.OpenCredential(scoped.CredentialKey, "config/"+f.ID, sealed)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		f.Content = plain
		items = append(items, f)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"environment": project,
		"group":       group,
		"items":       items,
	})
}
