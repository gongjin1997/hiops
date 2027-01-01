package environment

import (
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/envapi"
	"hiops/internal/environment/library"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/software"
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
	MaxBytes int64               `json:"maxBytes" label:"单个文件的字节数上限" required:"true"`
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
		"PUT " + deliveryFilePath: {SuccessStatus: "204", ErrorStatuses: conflicts, Description: "新建与替换的前置条件必须且只能选一个。", QueryParameters: []map[string]any{
			key, openapi.StringParameter("header", "If-None-Match", "新建时传 *", false), openapi.StringParameter("header", "If-Match", "替换时传原 ETag", false),
		}},
		"DELETE " + deliveryFilePath: {SuccessStatus: "204", ErrorStatuses: conflicts, QueryParameters: []map[string]any{
			key, openapi.StringParameter("header", "If-Match", "原 ETag", true),
		}},
	}})
}

func (s *Service) registerDeliveryFiles(mux *http.ServeMux) {
	files := deliveryFiles{envapi.API{ProjectAuth: s.IAM.Project, DB: s.DB}}
	reg := func(method, path, permission, summary string, request any, media string, response any, h http.HandlerFunc) {
		httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: method, Pattern: path, Request: request, RequestMediaType: media, Response: response,
			Permission: permission, Scope: httpx.ScopeEnvironment, Summary: summary}, h)
	}
	reg("GET", deliveryFilesPath, perm.PermDeliveryProjectRead, "查询指定环境内置交付文件目录列表", nil, "", DeliveryFilePage{}, files.list)
	reg("GET", deliveryFilePath, perm.PermDeliveryProjectRead, "下载指定环境内置交付文件内容", nil, "", nil, files.download)
	reg("PUT", deliveryFilePath, perm.PermEnvSettingsWrite, "上传或替换指定环境内置交付文件内容", []byte{}, "application/octet-stream", nil, files.write)
	reg("DELETE", deliveryFilePath, perm.PermEnvSettingsWrite, "删除指定环境内置交付文件", nil, "", nil, files.write)
}

type deliveryFiles struct{ api envapi.API }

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
	view := DeliveryFilePage{Prefix: prefix, Page: page, Entries: []DeliveryFileEntry{}, HasMore: len(found) > deliveryFilePageSize, MaxBytes: library.MaxBytes,
		CanWrite: canWrite}
	for _, e := range found[:min(len(found), deliveryFilePageSize)] {
		view.Entries = append(view.Entries, DeliveryFileEntry(e))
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
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(key)}))
	w.Header().Set("ETag", `"`+file.SHA256+`"`)
	if r.Method == http.MethodHead {
		return
	}
	httpx.AllowLongTransfer(w)
	if _, err := io.Copy(w, library.Open(r.Context(), scope.DB, scope.Env, file)); err != nil && r.Context().Err() == nil {
		log.Print("环境交付文件下载中断")
	}
}

func deliveryFileKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := r.URL.Query().Get("key")
	if !library.ValidKey(key) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "文件路径无效")
		return "", false
	}
	return key, true
}

func (f deliveryFiles) write(w http.ResponseWriter, r *http.Request) {
	scope, ok := f.api.Manage(w, r)
	if !ok {
		return
	}
	if kind := store.SubjectTypeFromContext(r.Context()); kind != "" && kind != store.SubjectTypeUser {
		httpx.Fail(w, http.StatusForbidden, "请登录后修改交付文件")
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
	var body *os.File
	var size int64
	if !remove {
		dir, release, err := software.NewDownloadStage()
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer release()
		body, size, ok = stageDeliveryFile(w, r, dir)
		if !ok {
			return
		}
		defer body.Close()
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
		case expected == "":
			action, err = "delivery.file.create", library.Save(ctx, tx, scope.Env, scope.Actor.ID, key, body, size)
		default:
			err = library.Save(ctx, tx, scope.Env, scope.Actor.ID, key, body, size)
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

func stageDeliveryFile(w http.ResponseWriter, r *http.Request, dir string) (*os.File, int64, bool) {
	expected := r.ContentLength
	if raw := r.Header.Get("X-File-Size"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 || expected >= 0 && expected != value {
			httpx.Fail(w, http.StatusBadRequest, "文件声明大小不一致")
			return nil, 0, false
		}
		expected = value
	}
	if expected < 0 {
		httpx.Fail(w, http.StatusLengthRequired, "请提供完整文件的大小")
		return nil, 0, false
	}
	if expected > library.MaxBytes {
		httpx.Fail(w, http.StatusRequestEntityTooLarge, "文件超过内置交付文件库的单文件上限")
		return nil, 0, false
	}
	file, err := os.CreateTemp(dir, "file-")
	if err != nil {
		httpx.InternalError(w, err)
		return nil, 0, false
	}
	keep := false
	defer func() {
		if !keep {
			file.Close()
			os.Remove(file.Name())
		}
	}()
	httpx.AllowLongTransfer(w)
	length, err := io.Copy(file, http.MaxBytesReader(w, r.Body, expected))
	if err != nil || r.Context().Err() != nil || length != expected {
		httpx.Fail(w, http.StatusBadRequest, "上传中断或文件大小不符")
		return nil, 0, false
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		httpx.InternalError(w, err)
		return nil, 0, false
	}
	keep = true
	return file, length, true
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
