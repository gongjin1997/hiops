package environment

import (
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"hiops/internal/artifact"
	"hiops/internal/audit"
	"hiops/internal/envapi"
	"hiops/internal/environment/library"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const (
	deliveryFilesPath    = "/system/environments/{environment}/delivery-files"
	deliveryFilePath     = deliveryFilesPath + "/content"
	deliveryFilePageSize = 100
)

// DeliveryFileEntry is a file or a folder of the built-in library.
type DeliveryFileEntry struct {
	Key      string    `json:"key" label:"完整文件键，文件夹以斜杠结尾" required:"true"`
	Folder   bool      `json:"folder" label:"是否文件夹" required:"true"`
	Modified time.Time `json:"modified" label:"最近更新时间" required:"true"`
	Size     int64     `json:"size" label:"字节数，文件夹为 0" required:"true"`
	SHA256   string    `json:"sha256,omitempty" label:"文件摘要"`
}

// DeliveryFilePage is one page of a folder.
type DeliveryFilePage struct {
	Prefix   string              `json:"prefix" label:"文件夹" required:"true"`
	Page     int                 `json:"page" label:"页码" required:"true"`
	Entries  []DeliveryFileEntry `json:"entries" label:"文件夹在前，文件在后" required:"true"`
	HasMore  bool                `json:"hasMore" label:"后面还有" required:"true"`
	CanWrite bool                `json:"canWrite" label:"当前账号能否上传和删除" required:"true"`
}

func init() {
	key := openapi.StringParameter("query", "key", "完整文件键", true)
	conflicts := map[string]string{"412": "文件版本已变化或创建目标已存在", "428": "缺少文件前置条件"}
	openapi.RegisterFragment(openapi.Fragment{Name: "delivery_files", Operations: map[string]openapi.OperationOverride{
		"GET " + deliveryFilesPath: {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "prefix", "目录前缀", false),
			{"name": "page", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 1000000, "default": 1}},
		}},
		"GET " + deliveryFilePath: {QueryParameters: []map[string]any{key}, SuccessMediaTypes: []string{"application/octet-stream"}, ResponseHeaders: map[string]any{"ETag": map[string]any{"description": "带引号的文件摘要，替换或删除时原样传回", "schema": map[string]any{"type": "string"}}}},
		"POST " + deliveryFilePath: {SuccessStatus: "204", ErrorStatuses: conflicts, Description: "新建与替换的前置条件必须且只能选一个。", QueryParameters: []map[string]any{
			key, openapi.StringParameter("header", "If-None-Match", "新建时传 *", false), openapi.StringParameter("header", "If-Match", "替换时传原 ETag", false),
		}},
		"PUT " + deliveryFilePath: {SuccessStatus: "204", ErrorStatuses: conflicts, Description: "新建与替换的前置条件必须且只能选一个。", QueryParameters: []map[string]any{
			key, openapi.StringParameter("header", "If-None-Match", "新建时传 *", false), openapi.StringParameter("header", "If-Match", "替换时传原 ETag", false),
		}},
		"DELETE " + deliveryFilePath: {SuccessStatus: "204", ErrorStatuses: conflicts, QueryParameters: []map[string]any{
			key, openapi.StringParameter("header", "If-Match", "原 ETag", true),
		}},
	}})
}

func (s *Service) registerDeliveryFiles(mux *http.ServeMux) {
	files := deliveryFiles{api: envapi.API{ProjectAuth: s.IAM.Project, DB: s.DB}, storage: artifact.Store{DB: s.DB, Key: s.CredentialKey}}
	files.storage.RegisterUploads(mux, s.Routes, deliveryFilesPath, perm.PermEnvSettingsWrite, func(w http.ResponseWriter, r *http.Request) (artifact.Owner, bool) {
		scope, ok := files.manage(w, r)
		return artifact.Owner{Env: scope.Env, Actor: scope.Actor.ID, Purpose: library.Purpose}, ok
	})
	reg := func(method, path, permission, summary string, request any, media string, response any, h http.HandlerFunc) {
		httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: method, Pattern: path, Request: request, RequestMediaType: media, Response: response,
			Permission: permission, Scope: httpx.ScopeEnvironment, Summary: summary}, h)
	}
	reg("GET", deliveryFilesPath, perm.PermDeliveryProjectRead, "查询指定环境交付文件目录列表", nil, "", DeliveryFilePage{}, files.list)
	reg("GET", deliveryFilePath, perm.PermDeliveryProjectRead, "下载指定环境交付文件内容", nil, "", nil, files.download)
	reg("POST", deliveryFilePath, perm.PermEnvSettingsWrite, "将已上传的制品登记为交付文件", artifact.UploadReference{}, "", nil, files.write)
	reg("PUT", deliveryFilePath, perm.PermEnvSettingsWrite, "上传或替换指定环境交付文件内容", []byte{}, "application/octet-stream", nil, files.write)
	reg("DELETE", deliveryFilePath, perm.PermEnvSettingsWrite, "删除指定环境交付文件", nil, "", nil, files.write)
}

type deliveryFiles struct {
	api     envapi.API
	storage artifact.Store
}

func (f deliveryFiles) list(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	scope, ok := f.api.Read(w, r)
	if !ok {
		return
	}
	prefix, page := r.URL.Query().Get("prefix"), 1
	var err error
	if raw := r.URL.Query().Get("page"); raw != "" {
		page, err = strconv.Atoi(raw)
	}
	if err != nil || page < 1 || page > 1000000 || !library.ValidFolder(prefix) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "目录或页码无效")
		return
	}
	found, err := library.List(r.Context(), scope.DB, scope.Env, prefix, (page-1)*deliveryFilePageSize, deliveryFilePageSize+1)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	// Changing files needs a signed-in administrator, never an access token.
	canWrite, err := deliveryFileCanWrite(r, scope.DB, scope.Env, scope.Actor.ID)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	view := DeliveryFilePage{Prefix: prefix, Page: page, Entries: []DeliveryFileEntry{}, HasMore: len(found) > deliveryFilePageSize,
		CanWrite: canWrite}
	for _, e := range found[:min(len(found), deliveryFilePageSize)] {
		view.Entries = append(view.Entries, DeliveryFileEntry{Key: e.Key, Folder: e.Folder, Modified: e.Modified, Size: e.Size, SHA256: e.SHA256})
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (f deliveryFiles) download(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	scope, ok := f.api.Read(w, r)
	if !ok {
		return
	}
	key, ok := deliveryFileKey(w, r)
	if !ok {
		return
	}
	file, err := library.Find(r.Context(), scope.DB, scope.Env, key)
	if err != nil {
		httpx.ReadOneError(w, r, err, "文件不存在")
		return
	}
	reader, err := artifact.Open(r.Context(), scope.DB, f.storage.Key, scope.Env, file.FileID)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	reader.Serve(w, r, path.Base(key))
}

func deliveryFileKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := r.URL.Query().Get("key")
	if !library.ValidKey(key) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "文件路径无效")
		return "", false
	}
	return key, true
}

func (f deliveryFiles) manage(w http.ResponseWriter, r *http.Request) (envapi.Scope, bool) {
	scope, ok := f.api.Manage(w, r)
	if !ok {
		return scope, false
	}
	if kind := store.SubjectTypeFromContext(r.Context()); kind != "" && kind != store.SubjectTypeUser {
		httpx.Fail(w, http.StatusForbidden, "请登录后修改交付文件")
		return scope, false
	}
	return scope, true
}

func (f deliveryFiles) write(w http.ResponseWriter, r *http.Request) {
	scope, ok := f.manage(w, r)
	if !ok {
		return
	}
	key, ok := deliveryFileKey(w, r)
	if !ok {
		return
	}
	remove := r.Method == http.MethodDelete
	expected, ok := deliveryFilePrecondition(w, r, remove)
	if !ok {
		return
	}
	var ref artifact.UploadReference
	switch r.Method {
	case http.MethodPost:
		if !httpx.DecodeLimit(w, r, &ref, 1024) {
			return
		}
	case http.MethodPut:
		owner := artifact.Owner{Env: scope.Env, Actor: scope.Actor.ID, Purpose: library.Purpose}
		artifact.StreamBody(w, r)
		file, err := f.storage.Stage(r.Context(), owner, r.Body)
		if err != nil {
			artifact.RespondError(w, err)
			return
		}
		ref.UploadID = file.ID
		defer f.storage.Discard(r.Context(), owner, file.ID)
		if r.ContentLength >= 0 && r.ContentLength != file.Size {
			httpx.Fail(w, 400, "文件长度与声明不一致")
			return
		}
	}
	ctx := r.Context()
	if !scope.Write(w, r, "环境不存在", func(tx *sql.Tx) error {
		// The body may have taken minutes to arrive. All writers of one
		// environment wait here, then the session and membership count again.
		if err := store.LockReleaseProject(ctx, tx, scope.Env); err != nil {
			return err
		}
		if err := iam.LockProjectSession(r, tx, scope.Actor.ID, scope.Env, perm.LevelManage); err != nil {
			return err
		}
		current, err := library.Find(ctx, tx, scope.Env, key)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if current.SHA256 != expected {
			return httpx.Reject(http.StatusPreconditionFailed, "文件版本已变化，请刷新后重新选择")
		}
		action := "delivery.file.replace"
		switch {
		case remove:
			action, err = "delivery.file.delete", library.Delete(ctx, tx, scope.Env, key)
		default:
			if expected == "" {
				action = "delivery.file.create"
			}
			err = library.Save(ctx, tx, scope.Env, scope.Actor.ID, key, ref.UploadID)
			if errors.Is(err, artifact.ErrIncomplete) {
				return httpx.Reject(409, artifact.ErrIncomplete.Error())
			}
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, scope.Env, scope.Actor.ID, action, library.Scheme+key)
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deliveryFilePrecondition returns the digest the file must have now, empty
// when it must not exist yet.
func deliveryFilePrecondition(w http.ResponseWriter, r *http.Request, remove bool) (string, bool) {
	match, none := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
	if match == "" && none == "" {
		httpx.Fail(w, http.StatusPreconditionRequired, "请明确选择新建或指定文件版本")
		return "", false
	}
	if match == "" && none == "*" && !remove {
		return "", true
	}
	if none == "" && len(match) == 66 && strings.HasPrefix(match, `"`) && strings.HasSuffix(match, `"`) {
		sha := match[1:65]
		if _, err := hex.DecodeString(sha); err == nil && sha == strings.ToLower(sha) {
			return sha, true
		}
	}
	httpx.Fail(w, http.StatusUnprocessableEntity, "文件版本条件无效")
	return "", false
}

func deliveryFileCanWrite(r *http.Request, q iam.AuthzQueryer, env, actor string) (bool, error) {
	if _, err := r.Cookie(httpx.SessionCookieName); err != nil {
		return false, nil
	}
	if kind := store.SubjectTypeFromContext(r.Context()); kind != "" && kind != store.SubjectTypeUser {
		return false, nil
	}
	d, err := iam.Evaluate(r.Context(), q, iam.AuthzRequest{SubjectID: actor, Permission: perm.PermEnvSettingsWrite, ScopeType: perm.ScopeEnvironment, EnvID: env})
	return d.Allowed, err
}
