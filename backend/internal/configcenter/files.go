package configcenter

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"hiops/internal/artifact"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const configFiles = "/environments/{environment}/config-center/files"
const configContent = configFiles + "/{config}/content"

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "config_center", Operations: map[string]openapi.OperationOverride{
		"GET /environments/{environment}/config-center/files": {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "application", "只返回绑定指定应用的配置文件", false),
			openapi.StringParameter("query", "revisions", "留空只列当前修订，all 列全部修订，均不含正文", false),
			openapi.StringParameter("query", "versionId", "按发布或安装回执记录的编号精确定位一个修订，不与 revisions 同用", false),
		}},
		"GET /environments/{environment}/config-center/files/{config}/versions": {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "application", "只查看绑定指定应用的文件", false),
		}},
		"GET " + configContent: {SuccessMediaTypes: []string{"application/octet-stream"}, QueryParameters: []map[string]any{
			openapi.StringParameter("query", "versionId", "配置修订编号", true),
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
	SizeBytes       int64  `json:"sizeBytes" label:"文件字节数"`
	SHA256          string `json:"sha256" label:"文件摘要"`
}

type ConfigFileList struct {
	Items []ConfigFileRevision `json:"items" present:"true"`
}

// ConfigFileCreateRequest is the request payload for POST /environments/{environment}/config-center/files (G01).
type ConfigFileCreateRequest struct {
	Name        string `json:"name" label:"配置名称" required:"true" minLength:"1" maxLength:"128"`
	Application string `json:"application,omitempty" label:"绑定应用标识" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	UploadID    string `json:"uploadId" label:"已上传的 UTF-8 配置文件编号" required:"true"`
}

// ConfigFileUpdateRequest is the request payload for PUT /environments/{environment}/config-center/files/{config} (G01).
type ConfigFileUpdateRequest struct {
	ExpectedVersion  int    `json:"expectedVersion" label:"当前期望修订号" required:"true" minimum:"1"`
	UploadID         string `json:"uploadId,omitempty" label:"已上传的 UTF-8 配置文件编号，与恢复修订二选一"`
	RestoreVersionID string `json:"restoreVersionId,omitempty" label:"本文件的历史修订编号，与上传二选一"`
}

func (s API) registerFiles(mux *http.ServeMux) {
	files := artifact.Store{DB: s.DB, Key: s.CredentialKey}
	files.RegisterUploads(mux, s.Routes, configFiles, perm.PermConfigFileWrite, func(w http.ResponseWriter, r *http.Request) (artifact.Owner, bool) {
		scope, ok := s.Edit(w, r)
		return fileOwner(scope), ok
	})
	const root = "/config-center/files"
	s.Handle(mux, "GET", root, perm.PermConfigFileRead, "查询配置文件修订，列表不含正文", s.listFiles, nil, ConfigFileList{})
	s.Handle(mux, "POST", root, perm.PermConfigFileWrite, "新建配置文件", s.createFile, ConfigFileCreateRequest{}, ConfigFileRevision{})
	s.Handle(mux, "PUT", root+"/{config}", perm.PermConfigFileWrite, "更新配置文件并生成新修订", s.updateFile, ConfigFileUpdateRequest{}, ConfigFileRevision{})
	s.Handle(mux, "GET", root+"/{config}/versions", perm.PermConfigFileRead, "查询配置文件修订历史", s.listFiles, nil, ConfigFileList{})
	s.Handle(mux, "GET", root+"/fetch", perm.PermConfigFileRead, "按应用拉取当前配置文件", s.fetchConfigFiles, nil, groupFiles{})
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: configContent, Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, Tag: "config", Summary: "下载选定的配置文件修订"}, s.fileContent)
}

func fileOwner(scope envapi.Scope) artifact.Owner {
	return artifact.Owner{Env: scope.Env, Actor: scope.Actor.ID, Purpose: artifact.Configuration}
}

const configRevisions = ` FROM config_files f
 JOIN config_file_revisions r ON r.environment_id=f.environment_id AND r.file_id=f.id
 JOIN artifact_files b ON b.scope=r.environment_id AND b.id=r.artifact_id
 AND b.purpose='configuration' AND b.published_at IS NOT NULL AND b.retired_at IS NULL `

// 配置目录和发布候选只读修订标识。仅在查看具体文件或按应用拉取时读取正文。
func (s API) listFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	ctx, id := r.Context(), r.PathValue("config")
	filters := []string{"application", "revisions", "versionId"}
	if id != "" {
		filters = []string{"application"}
	}
	q, ok := httpx.ReadSingleQuery(w, r, filters...)
	if !ok {
		return
	}
	app := strings.TrimSpace(q.Get("application"))
	revisions, versionID := q.Get("revisions"), q.Get("versionId")
	if app != "" && !httpx.ValidSlug(app) || revisions != "" && revisions != "all" ||
		q.Has("versionId") && (q.Has("revisions") || versionID == "" || !httpx.ValidText(versionID, 128) || versionID != strings.TrimSpace(versionID)) {
		httpx.Fail(w, http.StatusBadRequest, "配置筛选无效")
		return
	}
	env := r.PathValue("environment")
	w.Header().Set("Cache-Control", "no-store")
	// 三种入口共用元数据投影。精确定位找不到时不退回最新版本。
	where, arg := `($3 OR r.revision=f.current_version) ORDER BY f.file_name,r.revision DESC`, any(revisions == "all")
	if versionID != "" {
		where, arg = `r.version_id=$3`, versionID
	}
	if id != "" {
		where, arg = `f.id=$3 ORDER BY r.revision DESC`, id
	}
	items, err := store.Rows(ctx, s.DB, func(row *sql.Rows, v *ConfigFileRevision) error {
		return row.Scan(&v.ID, &v.Name, &v.Application, &v.Version, &v.VersionID, &v.ApplicationName, &v.SizeBytes, &v.SHA256)
	}, `SELECT f.id,f.file_name,f.application,r.revision,r.version_id,COALESCE(a.name,''),b.size_bytes,b.sha256`+configRevisions+
		`LEFT JOIN env_apps a ON a.environment_id=f.environment_id AND a.slug=f.application
 WHERE f.environment_id=$1 AND ($2='' OR f.application=$2) AND `+where, env, app, arg)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if id != "" && len(items) == 0 {
		httpx.Fail(w, http.StatusNotFound, "配置不存在")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ConfigFileList{Items: items})
}

func (s API) fileContent(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Read(w, r)
	if !ok {
		return
	}
	q, ok := httpx.ReadSingleQuery(w, r, "versionId")
	if !ok {
		return
	}
	version := q.Get("versionId")
	if version == "" || !httpx.ValidText(version, 128) || version != strings.TrimSpace(version) {
		httpx.FailField(w, "versionId", "请选择配置文件修订")
		return
	}
	var name, artifactID string
	err := s.DB.QueryRowContext(r.Context(), `SELECT f.file_name,r.artifact_id`+configRevisions+`WHERE f.environment_id=$1 AND f.id=$2 AND r.version_id=$3`, scope.Env, r.PathValue("config"), version).Scan(&name, &artifactID)
	if err != nil {
		envapi.Fail(w, err, "配置文件修订不存在")
		return
	}
	file, err := artifact.Open(r.Context(), s.DB, s.CredentialKey, scope.Env, artifactID)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	file.Serve(w, r, name)
}

func (s API) createFile(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Edit(w, r)
	if !ok {
		return
	}
	var input ConfigFileCreateRequest
	if !httpx.DecodeLimit(w, r, &input, envapi.MaxBodyBytes) {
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
	if input.UploadID == "" {
		fe.Add("uploadId", "请先上传配置文件")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}

	file := ConfigFileRevision{ID: store.UID(), Name: input.Name, Application: input.Application, Version: 1}
	s.writeFile(w, r, scope, file, ConfigFileUpdateRequest{UploadID: input.UploadID})
}

func (s API) updateFile(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Edit(w, r)
	if !ok {
		return
	}
	var input ConfigFileUpdateRequest
	if !httpx.DecodeLimit(w, r, &input, envapi.MaxBodyBytes) {
		return
	}
	var fe httpx.FieldErrors
	if input.ExpectedVersion < 1 {
		fe.Add("expectedVersion", "请提供当前修订号")
	}
	if (input.UploadID == "") == (input.RestoreVersionID == "") {
		fe.Add("uploadId", "请选择上传配置文件或恢复历史修订中的一项")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}

	s.writeFile(w, r, scope, ConfigFileRevision{ID: r.PathValue("config")}, input)
}

// 文件和修订在环境事务内一起写入。等待并发更新后再核对写权限和修订。
func (s API) writeFile(w http.ResponseWriter, r *http.Request, scope envapi.Scope, file ConfigFileRevision, input ConfigFileUpdateRequest) {
	ctx, expected := r.Context(), input.ExpectedVersion
	status, action := http.StatusOK, "config.update"
	if expected == 0 {
		status, action = http.StatusCreated, "config.create"
	}
	if scope.Write(w, r, "配置不存在", func(tx *sql.Tx) error {
		actor := scope.Actor.ID
		if err := store.AuthorizeChange(ctx, tx, scope.Env, actor, perm.LevelOperate, httpx.Reject(http.StatusForbidden, "无权执行当前变更操作")); err != nil {
			return err
		}
		src, err := s.revisionSource(ctx, tx, scope, file.ID, input)
		if err != nil {
			return err
		}
		file.VersionID, file.SizeBytes, file.SHA256 = store.UID(), src.Size, src.SHA256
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
			// 先锁文件再读不可变修订。等待其他保存完成后，仍能准确返回修订冲突。
			if err := tx.QueryRowContext(ctx, `SELECT file_name,application,current_version FROM config_files WHERE environment_id=$1 AND id=$2 FOR UPDATE`, scope.Env, file.ID).Scan(&file.Name, &file.Application, &file.Version); err != nil {
				return err
			}
			if file.Version != expected {
				return httpx.Reject(http.StatusConflict, "配置已被其他人更新，请查看最新修订")
			}
			var current, digest string
			var size int64
			if err := tx.QueryRowContext(ctx, `SELECT r.version_id,b.size_bytes,b.sha256`+configRevisions+`WHERE f.environment_id=$1 AND f.id=$2 AND r.revision=$3`, scope.Env, file.ID, file.Version).Scan(&current, &size, &digest); err != nil {
				return err
			}
			if size == src.Size && digest == src.SHA256 {
				file.VersionID = current
				if input.RestoreVersionID != "" {
					return nil
				}
				return store.RequireOne(tx.ExecContext(ctx, `DELETE FROM artifact_files WHERE id=$1`, src.ID))
			}
			file.Version++
			if err = store.RequireOne(tx.ExecContext(ctx, `UPDATE config_files SET current_version=$3,updated_by=$4,updated_at=now() WHERE environment_id=$1 AND id=$2 AND current_version=$5`, scope.Env, file.ID, file.Version, actor, expected)); err != nil {
				return err
			}
		}
		if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO config_file_revisions(environment_id,file_id,revision,version_id,created_by,artifact_id)
 VALUES($1,$2,$3,$4,$5,$6)`, scope.Env, file.ID, file.Version, file.VersionID, actor, src.ID)); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, action, file.ID, map[string]any{"revision": file.Version, "application": file.Application})
	}) {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, status, file)
	}
}

// 恢复只新增修订，引用本环境同一文件的不可变内容。客户端无需下载再上传。
func (s API) revisionSource(ctx context.Context, tx *sql.Tx, scope envapi.Scope, id string, input ConfigFileUpdateRequest) (artifact.File, error) {
	if input.RestoreVersionID != "" {
		var f artifact.File
		err := tx.QueryRowContext(ctx, `SELECT b.id,b.sha256,b.size_bytes`+configRevisions+`WHERE f.environment_id=$1 AND f.id=$2 AND r.version_id=$3`, scope.Env, id, input.RestoreVersionID).Scan(&f.ID, &f.SHA256, &f.Size)
		if errors.Is(err, sql.ErrNoRows) {
			return f, httpx.OneField("restoreVersionId", "这个配置文件中没有此修订")
		}
		return f, err
	}
	src, err := artifact.Publish(ctx, tx, fileOwner(scope), input.UploadID)
	if errors.Is(err, artifact.ErrIncomplete) {
		return src, httpx.Reject(http.StatusConflict, "配置文件未上传完成或已提交")
	}
	if err == nil && !src.UTF8Text {
		return src, httpx.OneField("uploadId", "请选择不含空字节的 UTF-8 配置文件")
	}
	return src, err
}

// ReadFileRevision locates one immutable private file in the current application
// or the environment-wide group. Opening its manifest never loads the body.
func ReadFileRevision(ctx context.Context, tx *sql.Tx, env, application, versionID, key string) (*artifact.Reader, error) {
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT r.artifact_id`+configRevisions+`WHERE f.environment_id=$1 AND r.version_id=$2 AND (f.application='' OR f.application=$3)`, env, versionID, application).Scan(&id); err != nil {
		return nil, err
	}
	file, err := artifact.Open(ctx, tx, key, env, id)
	if err != nil {
		return nil, httpx.OneField("configVersionId", "无法读取配置文件修订")
	}
	return file, nil
}
