package configcenter

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const MaxConfigurationBytes = 1 << 20

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "config_center", Operations: map[string]openapi.OperationOverride{
		"GET /environments/{environment}/config-center/files": {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "application", "只返回绑定指定应用的配置文件", false),
			openapi.StringParameter("query", "revisions", "留空只列当前修订，all 列全部修订，均不含正文", false),
			openapi.StringParameter("query", "versionId", "按发布或安装回执记录的编号精确定位一个修订，不与 revisions 同用", false),
		}},
		"GET /environments/{environment}/config-center/files/{config}/versions": {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "application", "只查看绑定指定应用的文件", false),
			openapi.StringParameter("query", "rev", "指定额外读取的旧修订，默认只读取当前修订正文", false),
		}},
		"POST /environments/{environment}/config-center/files":      {SuccessStatus: "201"},
		"GET /environments/{environment}/config-center/files/fetch": {QueryParameters: []map[string]any{openapi.StringParameter("query", "group", "绑定配置的应用标识", true), openapi.StringParameter("query", "file", "文件名", false)}},

		"POST /environments/{environment}/config-center/certificates": {SuccessStatus: "201"},
		"GET /environments/{environment}/config-center/items": {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "scope", "环境 environment、服务 service 或标签 label", false),
			openapi.StringParameter("query", "serviceName", "精确匹配所属服务", false),
			openapi.StringParameter("query", "labelId", "匹配标签编号", false),
			openapi.StringParameter("query", "sensitive", "敏感状态 true 或 false", false),
			openapi.StringParameter("query", "q", "查找键、普通值、服务名称和说明", false),
			openapi.StringParameter("query", "sort", "排序字段 key 或 updatedAt，前面加 - 从大到小，不传按原来的顺序", false),
			openapi.StringParameter("query", "page", "页码，默认 1", false),
			openapi.StringParameter("query", "pageSize", "每页条数，默认 20，最多 200", false),
		}},
		"POST /environments/{environment}/config-center/items":  {SuccessStatus: "201"},
		"POST /environments/{environment}/config-center/labels": {SuccessStatus: "201"},
	}})
}

type ConfigFileRevision struct {
	ApplicationName string `json:"applicationName,omitempty" label:"文件目录中的应用名称"`
	Application     string `json:"application,omitempty"`
	ID              string `json:"id"`
	Name            string `json:"name"`
	Version         int    `json:"version"`
	VersionID       string `json:"versionId"`
}

type ConfigFile struct {
	ConfigFileRevision
	Content string `json:"content"`
}

type ConfigFileList struct {
	Items []ConfigFileRevision `json:"items" present:"true"`
}

type ConfigFileEntry struct {
	ConfigFileRevision
	Content *string `json:"content,omitempty" label:"当前或选中修订的正文"`
}

type ConfigFileHistory struct {
	Items []ConfigFileEntry `json:"items" present:"true"`
}

// ConfigFileCreateRequest is the request payload for POST /environments/{environment}/config-center/files (G01).
type ConfigFileCreateRequest struct {
	Name        string  `json:"name" label:"配置名称" required:"true" minLength:"1" maxLength:"128"`
	Application string  `json:"application,omitempty" label:"绑定应用标识" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Content     *string `json:"content" label:"配置内容" required:"true" maxLength:"1048576"`
}

// ConfigFileUpdateRequest is the request payload for PUT /environments/{environment}/config-center/files/{config} (G01).
type ConfigFileUpdateRequest struct {
	ExpectedVersion int     `json:"expectedVersion" label:"当前期望修订号" required:"true" minimum:"1"`
	Content         *string `json:"content" label:"配置内容" required:"true" maxLength:"1048576"`
}

func (s API) registerFiles(mux *http.ServeMux) {
	const base = "/environments/{environment}"
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: base + "/config-center/files/fetch", Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, Tag: "config",
		Summary: "按应用获取当前配置文件内容",
		Response: struct {
			Environment string        `json:"environment"`
			Group       string        `json:"group"`
			Items       []fetchedFile `json:"items"`
		}{},
	}, s.fetchConfigFiles)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/config-center/files", Response: ConfigFileList{}, Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, Summary: "查询配置文件修订，列表不含正文"}, s.listFiles)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: base + "/config-center/files", Response: ConfigFile{}, Permission: perm.PermConfigFileWrite, Scope: httpx.ScopeEnvironment, Summary: "新建配置文件", Request: ConfigFileCreateRequest{}}, s.createFile)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: base + "/config-center/files/{config}", Response: ConfigFile{}, Permission: perm.PermConfigFileWrite, Scope: httpx.ScopeEnvironment, Summary: "更新配置文件并生成新修订", Request: ConfigFileUpdateRequest{}}, s.updateFile)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/config-center/files/{config}/versions", Response: ConfigFileHistory{}, Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, Summary: "查询配置文件修订历史"}, s.listFiles)
}

type fetchedFile struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Version int     `json:"version"`
	Content *string `json:"content" required:"true"`
}

const configRevisions = ` FROM config_files f JOIN config_file_revisions r ON r.environment_id=f.environment_id AND r.file_id=f.id `

// 配置目录和发布候选只读修订标识。仅在查看具体文件或按应用拉取时读取正文。
func (s API) listFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	ctx, id := r.Context(), r.PathValue("config")
	filters := []string{"application", "revisions", "versionId"}
	if id != "" {
		filters = []string{"application", "rev"}
	}
	q, ok := httpx.ReadSingleQuery(w, r, filters...)
	if !ok {
		return
	}
	app := strings.TrimSpace(q.Get("application"))
	revisions, versionID := q.Get("revisions"), q.Get("versionId")
	rev := int64(0)
	if q.Has("rev") {
		raw := q.Get("rev")
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || n <= 0 || raw != strconv.FormatInt(n, 10) {
			httpx.Fail(w, http.StatusBadRequest, "请选择有效的配置修订")
			return
		}
		rev = n
	}
	if app != "" && !httpx.ValidSlug(app) || revisions != "" && revisions != "all" ||
		q.Has("versionId") && (q.Has("revisions") || versionID == "" || !httpx.ValidText(versionID, 128) || versionID != strings.TrimSpace(versionID)) {
		httpx.Fail(w, http.StatusBadRequest, "配置筛选无效")
		return
	}
	env := r.PathValue("environment")
	w.Header().Set("Cache-Control", "no-store")
	const fields = `SELECT f.id,f.file_name,f.application,r.revision,r.version_id`
	if id == "" {
		// 按发布回执定位时走不可变编号的唯一索引，找不到也不退回最新修订。
		where, arg := `($3 OR r.revision=f.current_version) ORDER BY f.file_name,r.revision DESC`, any(revisions == "all")
		if versionID != "" {
			where, arg = `r.version_id=$3`, versionID
		}
		items, err := store.Rows(ctx, s.DB, func(row *sql.Rows, v *ConfigFileRevision) error {
			return row.Scan(&v.ID, &v.Name, &v.Application, &v.Version, &v.VersionID, &v.ApplicationName)
		}, fields+`,COALESCE(a.name,'')`+configRevisions+`LEFT JOIN env_apps a ON a.environment_id=f.environment_id AND a.slug=f.application
 WHERE f.environment_id=$1 AND ($2='' OR f.application=$2) AND `+where, env, app, arg)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, ConfigFileList{Items: items})
		return
	}
	items, err := store.Rows(ctx, s.DB, func(row *sql.Rows, v *ConfigFileEntry) error {
		return s.scanConfig(env, row, &v.Content, &v.ID, &v.Name, &v.Application, &v.Version, &v.VersionID)
	}, fields+`,
 CASE WHEN r.revision IN (f.current_version,$4) THEN r.contents END,
 CASE WHEN r.revision IN (f.current_version,$4) THEN r.content_encoding END`+configRevisions+`WHERE f.environment_id=$1 AND f.id=$2 AND ($3='' OR f.application=$3) ORDER BY r.revision DESC`, env, id, app, rev)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if len(items) == 0 {
		httpx.Fail(w, http.StatusNotFound, "配置不存在")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ConfigFileHistory{Items: items})
}

func (s API) scanConfig(env string, row *sql.Rows, content **string, id *string, columns ...any) error {
	var data []byte
	var encoding sql.NullString
	if err := row.Scan(append(append([]any{id}, columns...), &data, &encoding)...); err != nil {
		return err
	}
	if !encoding.Valid {
		return nil
	}
	text, err := decodeRevision(env, *id, encoding.String, data, s.CredentialKey)
	*content = &text
	return err
}

func (s API) fetchConfigFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	env := r.PathValue("environment")
	q, ok := httpx.ReadSingleQuery(w, r, "group", "file")
	if !ok {
		return
	}
	group := strings.TrimSpace(q.Get("group"))
	if !httpx.ValidSlug(group) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "请提供一个有效的应用标识作为配置分组")
		return
	}
	items, err := store.Rows(r.Context(), s.DB, func(row *sql.Rows, v *fetchedFile) error {
		return s.scanConfig(env, row, &v.Content, &v.ID, &v.Name, &v.Version)
	}, `SELECT f.id,f.file_name,r.revision,r.contents,r.content_encoding`+configRevisions+`WHERE f.environment_id=$1 AND r.revision=f.current_version AND f.application=$2 AND ($3='' OR f.file_name=$3) ORDER BY f.file_name`, env, group, strings.TrimSpace(q.Get("file")))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"environment": env, "group": group, "items": items})
}

func catalogContentValid(content *string) bool {
	return content != nil && len(*content) <= MaxConfigurationBytes && utf8.ValidString(*content) &&
		!strings.ContainsRune(*content, '\x00')
}

func (s API) createFile(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Edit(w, r)
	if !ok {
		return
	}
	var input ConfigFileCreateRequest
	if !httpx.DecodeLimit(w, r, &input, 6*MaxConfigurationBytes+4096) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Application = strings.TrimSpace(input.Application)
	var fe httpx.FieldErrors
	if input.Name == "" || len(input.Name) > 128 || !utf8.ValidString(input.Name) || strings.ContainsAny(input.Name, "\x00\r\n") {
		fe.Add("name", "请填写有效的配置名称（不超过 128 字节）")
	}
	if input.Application != "" && !httpx.ValidSlug(input.Application) {
		fe.Add("application", "请选择本环境已登记且未归档的应用")
	}
	if !catalogContentValid(input.Content) {
		fe.Add("content", "请填写有效的配置内容（最多 1 MiB）")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}

	file := ConfigFile{ConfigFileRevision: ConfigFileRevision{ID: store.UID(), Name: input.Name, Application: input.Application, Version: 1}, Content: *input.Content}
	s.writeFile(w, r, scope, file, 0)
}

func (s API) updateFile(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Edit(w, r)
	if !ok {
		return
	}
	var input ConfigFileUpdateRequest
	if !httpx.DecodeLimit(w, r, &input, 6*MaxConfigurationBytes+4096) {
		return
	}
	var fe httpx.FieldErrors
	if input.ExpectedVersion < 1 {
		fe.Add("expectedVersion", "请提供当前修订号")
	}
	if !catalogContentValid(input.Content) {
		fe.Add("content", "请填写有效的配置内容（最多 1 MiB）")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}

	file := ConfigFile{ConfigFileRevision: ConfigFileRevision{ID: r.PathValue("config")}, Content: *input.Content}
	s.writeFile(w, r, scope, file, input.ExpectedVersion)
}

// 文件和修订在环境事务内一起写入。等待并发更新后再核对写权限和修订。
func (s API) writeFile(w http.ResponseWriter, r *http.Request, scope envapi.Scope, file ConfigFile, expected int) {
	ctx := r.Context()
	status, action := http.StatusOK, "config.update"
	if expected == 0 {
		status, action = http.StatusCreated, "config.create"
	}
	if scope.Write(w, r, "配置不存在", func(tx *sql.Tx) error {
		actor := scope.Actor.ID
		if err := store.AuthorizeChange(ctx, tx, scope.Env, actor, perm.LevelOperate, httpx.Reject(http.StatusForbidden, "无权执行当前变更操作")); err != nil {
			return err
		}
		if expected == 0 {
			if file.Application != "" {
				var active bool
				err := tx.QueryRowContext(ctx, "SELECT NOT archived FROM env_apps WHERE environment_id=$1 AND slug=$2 FOR SHARE", scope.Env, file.Application).Scan(&active)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if !active {
					return httpx.OneField("application", "请选择本环境已登记且未归档的应用")
				}
			}
			err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO config_files(environment_id,id,file_name,current_version,created_by,updated_by,application)
 VALUES($1,$2,$3,1,$4,$4,$5)`, scope.Env, file.ID, file.Name, actor, file.Application))
			if violates(err, "config_files_file_name_key") {
				return httpx.Reject(http.StatusConflict, "此环境已有同名配置")
			}
			if err != nil {
				return err
			}
		} else {
			var raw []byte
			var enc string
			// 先锁文件再读不可变修订。等待其他保存完成后，仍能准确返回修订冲突。
			if err := tx.QueryRowContext(ctx, `SELECT file_name,application,current_version FROM config_files WHERE environment_id=$1 AND id=$2 FOR UPDATE`, scope.Env, file.ID).Scan(&file.Name, &file.Application, &file.Version); err != nil {
				return err
			}
			if file.Version != expected {
				return httpx.Reject(http.StatusConflict, "配置已被其他人更新，请查看最新修订")
			}
			if err := tx.QueryRowContext(ctx, `SELECT version_id,contents,content_encoding FROM config_file_revisions WHERE environment_id=$1 AND file_id=$2 AND revision=$3`, scope.Env, file.ID, file.Version).Scan(&file.VersionID, &raw, &enc); err != nil {
				return err
			}
			current, err := decodeRevision(scope.Env, file.ID, enc, raw, s.CredentialKey)
			if err != nil {
				return err
			}
			if current == file.Content {
				return nil
			}
			file.Version++
			if err = store.RequireOne(tx.ExecContext(ctx, `UPDATE config_files SET current_version=$3,updated_by=$4,updated_at=now() WHERE environment_id=$1 AND id=$2 AND current_version=$5`, scope.Env, file.ID, file.Version, actor, expected)); err != nil {
				return err
			}
		}
		file.VersionID = store.UID()
		data, encoding := []byte(file.Content), "utf8"
		if s.CredentialKey != "" {
			var err error
			data, err = keyring.SealCredential(s.CredentialKey, FileSecretOwner(scope.Env, file.ID), file.Content)
			if err != nil {
				return err
			}
			encoding = "sealed"
		}
		if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO config_file_revisions(environment_id,file_id,revision,version_id,contents,content_encoding,created_by)
 VALUES ($1,$2,$3,$4,$5,$6,$7)`, scope.Env, file.ID, file.Version, file.VersionID, data, encoding, actor)); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, action, file.ID, map[string]any{"revision": file.Version, "application": file.Application})
	}) {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, status, file)
	}
}

// ReadFileRevision 只返回当前环境中属于指定应用或全环境共享的不可变修订。
func ReadFileRevision(ctx context.Context, tx *sql.Tx, env, application, versionID, key string) (string, error) {
	var fileID, encoding string
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT f.id,r.contents,r.content_encoding`+configRevisions+`WHERE f.environment_id=$1 AND r.version_id=$2 AND (f.application='' OR f.application=$3)`, env, versionID, application).Scan(&fileID, &raw, &encoding)
	if err != nil {
		return "", err
	}
	value, err := decodeRevision(env, fileID, encoding, raw, key)
	if err != nil {
		return "", httpx.OneField("configVersionId", "无法读取配置文件修订")
	}
	if len(value) > MaxConfigurationBytes {
		return "", httpx.OneField("configVersionId", "配置版本超过 1 MiB")
	}
	return value, nil
}
