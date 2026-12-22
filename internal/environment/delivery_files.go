package environment

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"

	auditpkg "hiops/internal/audit"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/objectstore"
	"hiops/internal/software"
	histore "hiops/internal/store"
)

const deliveryFileRoot = "/" + objectstore.NativeBucket + "/"
const deliveryFilePageSize = 100

type deliveryFileLocation struct {
	env, app, mode, source string
	db                     *sql.DB
	store                  objectstore.ObjectStore
}

type deliveryFileEntry struct {
	Key      string    `json:"key"`
	Folder   bool      `json:"folder"`
	Modified time.Time `json:"modified,omitempty"`
	Size     int64     `json:"size"`
	SHA256   string    `json:"sha256,omitempty"`
}

type deliveryFilePage struct {
	Mode     string              `json:"mode"`
	Source   string              `json:"source"`
	CanWrite bool                `json:"canWrite"`
	Prefix   string              `json:"prefix,omitempty"`
	Entries  []deliveryFileEntry `json:"entries,omitempty"`
	Page     int                 `json:"page,omitempty"`
	HasMore  bool                `json:"hasMore,omitempty"`
	MaxBytes int64               `json:"maxBytes,omitempty"`
}

const deliveryFilesPath = "/system/environments/{env}/delivery-files"

func init() {
	const content = deliveryFilesPath + "/content"
	key := openapi.StringParameter("query", "key", "完整文件键", true)
	conflicts := map[string]string{"412": "文件版本已变化或创建目标已存在", "428": "缺少文件前置条件"}
	openapi.RegisterFragment(openapi.Fragment{Name: "delivery_files", Operations: map[string]openapi.OperationOverride{
		"GET " + deliveryFilesPath: {QueryParameters: []map[string]any{
			openapi.StringParameter("query", "prefix", "目录前缀", false),
			{"name": "page", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 1000000, "default": 1}},
		}},
		"GET " + content: {QueryParameters: []map[string]any{key}, SuccessMediaTypes: []string{"application/octet-stream"}, ResponseHeaders: map[string]any{"ETag": map[string]any{"description": "带引号的文件摘要，替换或删除时原样传回", "schema": map[string]any{"type": "string"}}}},
		"PUT " + content: {SuccessStatus: "204", ErrorStatuses: conflicts, Description: "新建与替换的前置条件必须且只能选一个。", QueryParameters: []map[string]any{
			key, openapi.StringParameter("header", "If-None-Match", "新建时传 *", false), openapi.StringParameter("header", "If-Match", "替换时传原 ETag", false),
		}},
		"DELETE " + content: {SuccessStatus: "204", ErrorStatuses: conflicts, QueryParameters: []map[string]any{
			key, openapi.StringParameter("header", "If-Match", "原 ETag", true),
		}},
	}})
}

func (s *Service) registerDeliveryFiles(mux *http.ServeMux) {

	s.registerDeclared(mux, httpx.RouteSpec{Method: "GET", Pattern: deliveryFilesPath, Response: deliveryFilePage{}, Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "env", Summary: "查询指定环境内置交付文件目录列表"}, s.listDeliveryFiles)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "GET", Pattern: deliveryFilesPath + "/content", Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "env", Summary: "下载指定环境内置交付文件内容"}, s.downloadDeliveryFile)
	s.registerDeclared(mux, httpx.RouteSpec{Request: []byte{}, RequestMediaType: "application/octet-stream", Method: "PUT", Pattern: deliveryFilesPath + "/content", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, EnvParam: "env", Summary: "上传或替换指定环境内置交付文件内容"}, s.writeDeliveryFile)
	s.registerDeclared(mux, httpx.RouteSpec{Method: "DELETE", Pattern: deliveryFilesPath + "/content", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, EnvParam: "env", Summary: "删除指定环境内置交付文件"}, s.writeDeliveryFile)
}

func deliveryMemberRole(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, env, user, lock string) (string, error) {
	var role string
	err := db.QueryRowContext(ctx, `SELECT CASE WHEN u.is_admin THEN 'admin' ELSE m.role END
 FROM iam_users u
 LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active' AND (u.is_admin OR m.user_id IS NOT NULL)`+lock, env, user).Scan(&role)
	return role, err
}

// File management has its own permission. Neither a project write grant
// nor a role in the session's previously selected environment is sufficient.
func deliveryFileCanWrite(r *http.Request, q iam.AuthzQueryer, env, actor string) (bool, error) {
	if _, err := r.Cookie(httpx.SessionCookieName); err != nil {
		return false, nil
	}
	if kind := histore.SubjectTypeFromContext(r.Context()); kind != "" && kind != histore.SubjectTypeUser {
		return false, nil
	}
	d, err := iam.Evaluate(r.Context(), q, iam.AuthzRequest{SubjectType: perm.SubjectUser, SubjectID: actor, Permission: perm.PermEnvSettingsWrite, ScopeType: perm.ScopeEnvironment, EnvID: env})
	return d.Allowed, err
}

// The body may have taken minutes to arrive. Recheck the original session
// and lock the current membership after acquiring the environment lock.
func lockDeliveryFileWriter(r *http.Request, tx *sql.Tx, env, actor string) error {
	ctx := r.Context()
	if err := histore.LockReleaseProject(ctx, tx, env); err != nil {
		return err
	}
	_, admin, err := iam.LockLocalSession(r, tx, actor, false)
	if err != nil {
		return err
	}
	if !admin {
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE`, env, actor).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: 404, Message: "环境不存在或尚未授权"}
		}
		if err != nil {
			return err
		}
	}
	allowed, err := deliveryFileCanWrite(r, tx, env, actor)
	if err != nil {
		return err
	}
	if !allowed {
		return &httpx.ReleaseError{Status: 403, Message: "当前环境角色无权修改交付文件"}
	}
	return nil
}

func (s *Service) deliveryFileLocation(w http.ResponseWriter, r *http.Request, actor httpx.Actor, change bool) (deliveryFileLocation, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	ctx, env := r.Context(), r.PathValue("env")
	scope := deliveryFileLocation{env: env, mode: "unavailable"}
	_, err := deliveryMemberRole(ctx, s.DB, env, actor.ID, "")
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "环境不存在或尚未授权")
		return scope, false
	}
	if err != nil {
		httpx.InternalError(w, err)
		return scope, false
	}
	if change {
		allowed, err := deliveryFileCanWrite(r, s.DB, env, actor.ID)
		if err != nil {
			httpx.InternalError(w, err)
			return scope, false
		}
		if !allowed {
			httpx.Fail(w, http.StatusForbidden, "当前环境角色无权修改交付文件")
			return scope, false
		}
	}
	options := s.Delivery
	scope.db, scope.app = s.DB, s.LegacyAppID()
	if s.EnvironmentDSN == "" {
		if env != s.LegacyProject() {
			return scope, true
		}
	} else {
		scopedDB, scopedApp, scopedOpts, err := s.OpenScopedDelivery(ctx, env)
		if err != nil {
			httpx.InternalError(w, err)
			return scope, false
		}
		scope.db, scope.app, options = scopedDB, scopedApp, scopedOpts
	}
	scope.store = options.Storage
	if scope.store.IsNative() {
		scope.mode, scope.source = "native", objectstore.NativeBucket
		return scope, true
	}
	sources := []string{}
	if scope.store.Endpoint != "" || scope.store.DefaultBucket != "" || scope.store.AccessKey != "" ||
		scope.store.SecretKey != "" || options.VersionSourceBucket != "" || options.TemplateTargetBucket != "" {
		sources = append(sources, httpx.LegacyStoreTypeUpper)
	}
	if options.VersionSourceDir != "" || options.TemplateTargetDir != "" {
		sources = append(sources, httpx.LegacyStorageTypeMountUpper)
	}
	if len(sources) != 0 {
		scope.mode, scope.source = "external", strings.Join(sources, " / ")
	}
	return scope, true
}

func recheckDeliveryReader(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, env, actor string) bool {
	_, err := deliveryMemberRole(ctx, tx, env, actor, "")
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "环境不存在或尚未授权")
		return false
	}
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	return true
}

func validDeliveryFileKey(key string, directory bool) bool {
	if directory {
		if key == "" {
			return true
		}
		if !strings.HasSuffix(key, "/") {
			return false
		}
		key = strings.TrimSuffix(key, "/")
	}
	if key == "" || len(deliveryFileRoot)+len(key) > 4096 || !utf8.ValidString(key) ||
		strings.ContainsRune(key, '\\') || strings.IndexFunc(key, unicode.IsControl) != -1 {
		return false
	}
	for segment := range strings.SplitSeq(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func (s *Service) listDeliveryFiles(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	library, ok := s.deliveryFileLocation(w, r, actor, false)
	if !ok {
		return
	}
	if library.mode != "native" {
		httpx.WriteJSON(w, http.StatusOK, httpx.PortalInput{"mode": library.mode, "source": library.source, "canWrite": false})
		return
	}
	prefix, page := r.URL.Query().Get("prefix"), 1
	var err error
	if raw := r.URL.Query().Get("page"); raw != "" {
		page, err = strconv.Atoi(raw)
	}
	if err != nil || page < 1 || page > 1000000 || !validDeliveryFileKey(prefix, true) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "目录或页码无效")
		return
	}
	ctx := r.Context()
	tx, err := library.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if !recheckDeliveryReader(w, ctx, tx, library.env, actor.ID) {
		return
	}
	canWrite, err := deliveryFileCanWrite(r, tx, library.env, actor.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	items, err := library.store.WithTx(tx).ListDirectory(ctx, "", prefix)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	start := min((page-1)*deliveryFilePageSize, len(items))
	end := min(start+deliveryFilePageSize, len(items))
	result, err := deliveryFileDetails(ctx, tx, library.app, items[start:end])
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.PortalInput{"mode": "native", "source": library.source, "canWrite": canWrite,
		"prefix": prefix, "entries": result, "page": page, "hasMore": end < len(items), "maxBytes": objectstore.NativeMaxSize})
}

func deliveryFileDetails(ctx context.Context, tx *sql.Tx, app string, items []objectstore.DirectoryEntry) ([]deliveryFileEntry, error) {
	out := make([]deliveryFileEntry, 0, len(items))
	indices := map[string]int{}
	keys := []string{}
	for _, item := range items {
		out = append(out, deliveryFileEntry{Key: item.Key, Folder: item.Folder, Modified: item.Modified})
		if !item.Folder {
			key := deliveryFileRoot + item.Key
			indices[key] = len(out) - 1
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT pathname,octet_length(contents),encode(sha256,'hex')
 FROM software_transfer_files WHERE appid=$1 AND pathname=ANY($2)`, app, pq.Array(keys))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, digest string
		var size int64
		if err := rows.Scan(&name, &size, &digest); err != nil {
			return nil, err
		}
		index := indices[name]
		out[index].Size, out[index].SHA256 = size, digest
	}
	return out, rows.Err()
}

func (s *Service) downloadDeliveryFile(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	library, ok := s.deliveryFileLocation(w, r, actor, false)
	if !ok || !requireNativeDeliveryFiles(w, library) {
		return
	}
	key := r.URL.Query().Get("key")
	if !validDeliveryFileKey(key, false) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "文件路径无效")
		return
	}
	ctx := r.Context()
	tx, err := library.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if !recheckDeliveryReader(w, ctx, tx, library.env, actor.ID) {
		return
	}
	var digest string
	var length int64
	err = tx.QueryRowContext(ctx, `SELECT encode(sha256,'hex'),octet_length(contents)
 FROM software_transfer_files WHERE appid=$1 AND pathname=$2`, library.app, deliveryFileRoot+key).Scan(&digest, &length)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "文件不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if length > objectstore.NativeMaxSize {
		httpx.Fail(w, http.StatusRequestEntityTooLarge, "文件超过内置交付文件的大小上限")
		return
	}
	if r.Method == http.MethodHead {
		deliveryDownloadHeaders(w, key, digest, length)
		return
	}
	reader, length, err := library.store.WithTx(tx).OpenObject(ctx, "", key)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer reader.Close()
	deliveryDownloadHeaders(w, key, digest, length)
	httpx.AllowLongTransfer(w)
	if _, err := io.Copy(w, reader); err != nil && ctx.Err() == nil {
		log.Print("环境交付文件下载中断")
	}
}

func deliveryDownloadHeaders(w http.ResponseWriter, key, digest string, length int64) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(key)}))
	w.Header().Set("ETag", `"`+digest+`"`)
}

func requireNativeDeliveryFiles(w http.ResponseWriter, library deliveryFileLocation) bool {
	if library.mode == "native" {
		return true
	}
	if library.mode == "external" {
		httpx.Fail(w, http.StatusConflict, "此环境已配置外部交付文件来源")
	} else {
		httpx.Fail(w, http.StatusServiceUnavailable, "此环境的内置交付文件库不可用")
	}
	return false
}

func (s *Service) writeDeliveryFile(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	library, ok := s.deliveryFileLocation(w, r, actor, true)
	if !ok || !requireNativeDeliveryFiles(w, library) {
		return
	}
	key := r.URL.Query().Get("key")
	if !validDeliveryFileKey(key, false) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "文件路径无效")
		return
	}
	remove := r.Method == http.MethodDelete
	create, sha, ok := deliveryFilePrecondition(w, r, remove)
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
	tx, err := library.db.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = lockDeliveryFileWriter(r, tx, library.env, actor.ID); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	filename := deliveryFileRoot + key
	unchanged, err := lockDeliveryFileVersion(ctx, tx, library.app, actor.ID, filename, sha, create)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !unchanged {
		httpx.Fail(w, http.StatusPreconditionFailed, "文件版本已变化，请刷新后重新选择")
		return
	}
	store := library.store.WithTx(tx).WithOwner(actor.ID)
	if remove {
		_, err = store.DeleteObject(ctx, "", key)
	} else {
		err = store.PutStream(ctx, "", key, body, size)
	}
	action := "delivery.file.replace"
	switch {
	case create:
		action = "delivery.file.create"
	case remove:
		action = "delivery.file.delete"
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, library.env, actor.ID, action, filename)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func deliveryFilePrecondition(w http.ResponseWriter, r *http.Request, remove bool) (create bool, sha string, ok bool) {
	match, none := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
	if match == "" && none == "" {
		httpx.Fail(w, http.StatusPreconditionRequired, "请明确选择新建或指定文件版本")
		return
	}
	if match == "" && none == "*" && !remove {
		return true, "", true
	}
	if none == "" && len(match) == 66 && strings.HasPrefix(match, `"`) && strings.HasSuffix(match, `"`) {
		sha = match[1:65]
		if _, err := hex.DecodeString(sha); err == nil && sha == strings.ToLower(sha) {
			return false, sha, true
		}
	}
	httpx.Fail(w, http.StatusUnprocessableEntity, "文件版本条件无效")
	return false, "", false
}

func lockDeliveryFileVersion(ctx context.Context, tx *sql.Tx, app, actor, name, digest string, create bool) (bool, error) {
	if create {
		// A placeholder and its replacement are committed together. Conflict on
		// the actual object row also serializes legacy uploads for the same key.
		result, err := tx.ExecContext(ctx, `INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
 VALUES($1,$2,''::bytea,sha256(''::bytea),$3) ON CONFLICT DO NOTHING`, app, name, actor)
		if err != nil {
			return false, err
		}
		rows, err := result.RowsAffected()
		return rows == 1, err
	}
	var actual string
	err := tx.QueryRowContext(ctx, `SELECT encode(sha256,'hex') FROM software_transfer_files
 WHERE appid=$1 AND pathname=$2 FOR UPDATE`, app, name).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && digest == actual, err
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
	if expected > objectstore.NativeMaxSize {
		httpx.Fail(w, http.StatusRequestEntityTooLarge, "文件超过当前环境文件库容量上限")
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
