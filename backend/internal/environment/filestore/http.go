package filestore

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/objectstore"
	"hiops/internal/openapi"
	"hiops/internal/store"

	"github.com/lib/pq"
)

type API struct {
	DB  *sql.DB
	IAM *iam.Service
	Key func() string
	// Use the existing platform object store form validator and credential writer.
	Seal func(context.Context, string, FileStoreConfig, FileStoreCredentials, string) ([]byte, []byte, error)
}

type FileStoreInput struct {
	Env         string                `json:"envId" label:"所属环境编号" required:"true"`
	Name        string                `json:"name" label:"对象存储名称" required:"true" maxLength:"128"`
	Config      FileStoreConfig       `json:"config" label:"对象存储配置" required:"true"`
	Credentials *FileStoreCredentials `json:"credentials,omitempty" label:"访问凭据" writeOnly:"true"`
	Revision    int64                 `json:"revision,omitempty" label:"编辑时的当前修订号"`
}
type FileStoreList struct {
	Items []FileStoreEntry `json:"items" required:"true"`
}
type FileStoreRevision struct {
	Revision int64 `json:"revision" label:"对象存储修订号" required:"true"`
}
type FileStoreTestResult struct {
	Revision int64 `json:"revision" required:"true"`
	Passed   bool  `json:"passed" required:"true"`
}
type FileStoreDeletion struct {
	ID string `json:"id" required:"true"`
}

const base = "/system/integrations/object-stores"

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "environment_file_stores", Operations: map[string]openapi.OperationOverride{
		"POST " + base: {SuccessStatus: "201"},
	}})
}

func (a API) Register(register func(httpx.RouteSpec, http.HandlerFunc)) {
	const binding = "/environments/{environment}/integrations/storage-bindings/file_collect"
	add := func(method, path, id, summary string, in, out any, h operation) {
		spec := httpx.RouteSpec{Method: method, Pattern: path, Tag: "environment", OperationID: id, Summary: summary, Request: in, Response: out, Scope: httpx.ScopePlatform, Permission: perm.PermSystemIntegrationWrite}
		if path == binding {
			spec.Scope = httpx.ScopeEnvironment
			spec.Permission = perm.PermEnvSettingsWrite
			if method == "GET" {
				spec.Permission = perm.PermEnvSettingsRead
			}
		} else if method == "GET" {
			spec.Permission = perm.PermSystemIntegrationRead
		}
		spec.Idempotent = method != "GET" && id != "testFileStore"
		register(spec, a.handler(spec, h))
	}
	add("GET", base, "listFileStores", "查看已登记的对象存储", nil, FileStoreList{}, a.list)
	add("POST", base, "createFileStore", "为指定环境登记对象存储", FileStoreInput{}, FileStoreEntry{}, a.save)
	add("PUT", base+"/{store}", "updateFileStore", "修改未引用的对象存储", FileStoreInput{}, FileStoreEntry{}, a.save)
	add("DELETE", base+"/{store}", "deleteFileStore", "删除未引用的对象存储", FileStoreRevision{}, FileStoreDeletion{}, a.remove)
	add("POST", base+"/{store}/test", "testFileStore", "测试指定修订的对象存储", FileStoreRevision{}, FileStoreTestResult{}, a.probe)
	add("GET", binding, "getFileCollectionBinding", "查询本环境文件收集存储和候选项", nil, CollectionBinding{}, a.selection)
	add("PUT", binding, "setFileCollectionBinding", "选择或解绑本环境文件收集存储", CollectionBindingInput{}, CollectionBinding{}, a.selectStore)
}

type operation func(http.ResponseWriter, *http.Request, *sql.Tx, httpx.Actor) (any, error)

// A nil response with no error means the bounded decoder or field validator
// has already sent a rejection. All mutation paths commit the audit together.
func (a API) handler(spec httpx.RouteSpec, op operation) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		actor, ok := a.IAM.Actor(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		tx, err := a.DB.BeginTx(ctx, nil)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer tx.Rollback()
		check := iam.AuthzRequest{SubjectID: actor.ID, ScopeType: perm.ScopePlatform, Permission: spec.Permission}
		if spec.Scope == httpx.ScopeEnvironment {
			check.ScopeType = perm.ScopeEnvironment
			check.EnvID = r.PathValue("environment")
		}
		decision, err := iam.Evaluate(ctx, tx, check)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !decision.Allowed {
			httpx.Fail(w, 403, "没有此对象存储的操作权限")
			return
		}
		out, err := op(w, r, tx, actor)
		if err == nil && out == nil {
			return
		}
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			respond(w, err)
			return
		}
		status := http.StatusOK
		if spec.OperationID == "createFileStore" {
			status = http.StatusCreated
		}
		httpx.WriteJSON(w, status, out)
	}
}

func respond(w http.ResponseWriter, err error) {
	var pg *pq.Error
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 404, "环境或对象存储不存在")
	case errors.Is(err, errConflict), errors.As(err, &pg) && (pg.Code == "23505" || pg.Code == "23503"):
		httpx.Fail(w, 409, "名称已占用、修订已变更或存储仍被引用，请刷新后重试")
	case errors.Is(err, errInvalid):
		httpx.Fail(w, 409, "无法使用已保存的对象存储，请检查集成配置和凭据密钥")
	default:
		httpx.InternalError(w, err)
	}
}

func (a API) list(_ http.ResponseWriter, r *http.Request, tx *sql.Tx, _ httpx.Actor) (any, error) {
	out := FileStoreList{Items: []FileStoreEntry{}}
	rows, err := tx.QueryContext(r.Context(), selectEntry+" ORDER BY s.environment_id,s.name,s.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		s, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, s.FileStoreEntry)
	}
	return out, rows.Err()
}

func record(ctx context.Context, tx *sql.Tx, actor httpx.Actor, action string, s FileStoreEntry, outcome string) error {
	return audit.RecordPlatform(ctx, tx, audit.Event{ActorType: actor.SubjectType, ActorID: actor.ID, ActorName: actor.Username, Action: "system.integration.store." + action, ResourceType: "integration", ResourceID: s.ID, Outcome: outcome, Detail: map[string]any{"envId": s.Env, "revision": s.Revision}})
}

func unreferenced(ctx context.Context, tx *sql.Tx, id string, revision int64) (row, error) {
	// Lock the stable ID before joining the credential row. A concurrent
	// edit replaces its credential scope, but still conflicts on revision.
	var current int64
	if err := tx.QueryRowContext(ctx, "SELECT revision FROM env_file_stores WHERE id=$1 FOR UPDATE", id).Scan(&current); err != nil {
		return row{}, err
	}
	if current != revision {
		return row{}, errConflict
	}
	s, err := load(ctx, tx, id, true)
	if err != nil {
		return row{}, err
	}
	var used bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_storage_bindings WHERE environment_id=$1 AND store_id=$2)
 OR EXISTS(SELECT 1 FROM ops_collection_objects WHERE environment_id=$1 AND store_id=$2)`, s.Env, id).Scan(&used)
	if err != nil {
		return row{}, err
	}
	if used {
		return row{}, errConflict
	}
	return s, nil
}

func (a API) save(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor) (any, error) {
	var in FileStoreInput
	if !httpx.DecodeLimit(w, r, &in, 16<<10) {
		return nil, nil
	}
	create := r.Method == "POST"
	if create && in.Revision != 0 || !create && in.Revision < 1 {
		httpx.FailField(w, "revision", "新建不填修订，编辑需提供当前修订")
		return nil, nil
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 128 || strings.IndexFunc(in.Name, unicode.IsControl) >= 0 {
		httpx.FailField(w, "name", "请输入不超过 128 个字符的存储名称")
		return nil, nil
	}
	cfg := in.Config
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	cfg.Bucket = strings.TrimSpace(cfg.Bucket)
	cfg.Region = strings.TrimSpace(cfg.Region)
	if cfg.SignatureVersion == "" {
		cfg.SignatureVersion = objectstore.SignatureV4
	}
	if cfg.SignatureVersion != objectstore.SignatureV4 {
		httpx.FailField(w, "config.signatureVersion", "文件收集只支持 v4 签名")
		return nil, nil
	}
	ctx := r.Context()
	if err := tx.QueryRowContext(ctx, `SELECT id FROM env_environments WHERE id=$1 FOR KEY SHARE`, in.Env).Scan(&in.Env); err != nil {
		return nil, err
	}
	s := FileStoreEntry{FileStoreSummary: FileStoreSummary{ID: r.PathValue("store"), Name: in.Name, Revision: in.Revision + 1}, Config: cfg, Env: in.Env, HasCredentials: true}
	key := a.Key()
	var old row
	var err error
	if create {
		s.ID = store.UID()
	} else {
		old, err = unreferenced(ctx, tx, s.ID, in.Revision)
		if err != nil {
			return nil, err
		}
		if old.Env != s.Env {
			return nil, sql.ErrNoRows
		}
		if in.Credentials == nil && cfg.Endpoint == old.Config.Endpoint {
			c, err := old.credentials(key)
			if err != nil {
				return nil, err
			}
			in.Credentials = &c
		}
	}
	if in.Credentials == nil {
		httpx.FailField(w, "credentials", "首次登记或修改端点时请填写完整访问凭据")
		return nil, nil
	}
	scope := s.ownerScope()
	raw, sealed, err := a.Seal(ctx, scope, cfg, *in.Credentials, key)
	if err != nil {
		httpx.FailField(w, "config", "请检查对象存储端点、桶、区域、访问凭据及平台凭据密钥")
		return nil, nil
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO env_integrations(scope,kind,config,secret_enc,updated_by) VALUES($1,$2,$3,$4,$5)`, scope, Kind, raw, sealed, actor.ID); err != nil {
		return nil, err
	}
	action := "create"
	if create {
		_, err = tx.ExecContext(ctx, `INSERT INTO env_file_stores(id,environment_id,name,revision,scope) VALUES($1,$2,$3,1,$4)`, s.ID, s.Env, s.Name, scope)
	} else {
		action = "update"
		_, err = tx.ExecContext(ctx, `UPDATE env_file_stores SET name=$2,revision=$3,scope=$4 WHERE id=$1`, s.ID, s.Name, s.Revision, scope)
		if err == nil {
			err = old.dropCredential(ctx, tx)
		}
	}
	if err != nil {
		return nil, err
	}
	return s, record(ctx, tx, actor, action, s, "success")
}

func (s row) dropCredential(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM env_integrations WHERE scope=$1 AND kind=$2`, s.scope, Kind)
	return err
}

func (a API) remove(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor) (any, error) {
	var in FileStoreRevision
	if !httpx.DecodeLimit(w, r, &in, 1024) {
		return nil, nil
	}
	if in.Revision < 1 {
		httpx.FailField(w, "revision", "请提供当前修订")
		return nil, nil
	}
	ctx := r.Context()
	s, err := unreferenced(ctx, tx, r.PathValue("store"), in.Revision)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM env_file_stores WHERE id=$1", s.ID); err != nil {
		return nil, err
	}
	if err = s.dropCredential(ctx, tx); err != nil {
		return nil, err
	}
	return FileStoreDeletion{s.ID}, record(ctx, tx, actor, "delete", s.FileStoreEntry, "success")
}

func (a API) probe(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor) (any, error) {
	var in FileStoreRevision
	if !httpx.DecodeLimit(w, r, &in, 1024) {
		return nil, nil
	}
	if in.Revision < 1 {
		httpx.FailField(w, "revision", "请提供当前修订")
		return nil, nil
	}
	s, err := load(r.Context(), tx, r.PathValue("store"), false)
	if err != nil {
		return nil, err
	}
	if s.Revision != in.Revision {
		return nil, errConflict
	}
	client, err := s.remote(a.Key())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	ok := client.Probe(ctx) == nil
	outcome := "success"
	if !ok {
		outcome = "failure"
	}
	return FileStoreTestResult{s.Revision, ok}, record(r.Context(), tx, actor, "test", s.FileStoreEntry, outcome)
}
