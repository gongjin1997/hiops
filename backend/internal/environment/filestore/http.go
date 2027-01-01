package filestore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/objectstore"
	"hiops/internal/openapi"
	"hiops/internal/outbound"
	"hiops/internal/store"

	"github.com/lib/pq"
)

type API struct {
	DB  *sql.DB
	IAM *iam.Service
	Key string
}

type FileStoreInput struct {
	ForArtifacts bool                  `json:"forArtifacts,omitempty" label:"平台制品桶"`
	Env          string                `json:"envId" label:"所属环境编号" required:"true"`
	Name         string                `json:"name" label:"对象存储名称" required:"true" maxLength:"128"`
	Config       FileStoreConfig       `json:"config" label:"对象存储配置" required:"true"`
	Credentials  *FileStoreCredentials `json:"credentials,omitempty" label:"访问凭据" writeOnly:"true"`
	Revision     int64                 `json:"revision,omitempty" label:"编辑时的当前修订号"`
}
type FileStoreList struct {
	Artifacts ArtifactStorage  `json:"artifacts" required:"true"`
	Items     []FileStoreEntry `json:"items" required:"true"`
}
type FileStoreRevision struct {
	Revision int64 `json:"revision" label:"对象存储修订号" required:"true"`
}
type FileStoreTestResult struct {
	Revision int64  `json:"revision" required:"true"`
	Passed   bool   `json:"passed" required:"true"`
	Message  string `json:"message,omitempty" label:"检查失败的处理建议"`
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
	add("POST", base, "createFileStore", "登记制品或文件收集存储", FileStoreInput{}, FileStoreEntry{}, a.save)
	add("PUT", base+"/{store}", "updateFileStore", "修改对象存储或更新凭据", FileStoreInput{}, FileStoreEntry{}, a.save)
	add("DELETE", base+"/{store}", "deleteFileStore", "删除未引用的对象存储", FileStoreRevision{}, FileStoreDeletion{}, a.remove)
	add("POST", base+"/{store}/test", "testFileStore", "测试指定修订的对象存储", FileStoreRevision{}, FileStoreTestResult{}, a.probe)
	add("PUT", "/system/integrations/artifact-storage", "setArtifactStorage", "选择新制品的存储位置", CollectionBindingInput{}, ArtifactStorage{}, a.selectArtifacts)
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
			if spec.Method != http.MethodGet {
				if err := store.LockActiveEnvironment(ctx, tx, check.EnvID); err != nil {
					respond(w, err)
					return
				}
			}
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
	case errors.Is(err, errConflict):
		httpx.Fail(w, 409, "已经被别人改过，请刷新后重试")
	case errors.As(err, &pg) && pg.Code == "23505":
		httpx.FailField(w, "name", "此范围已存在同名的存储")
	case errors.Is(err, errInvalid):
		httpx.Fail(w, 409, "无法使用已保存的对象存储，请检查集成配置和凭据密钥")
	default:
		httpx.StoreError(w, err)
	}
}

func (a API) list(_ http.ResponseWriter, r *http.Request, tx *sql.Tx, _ httpx.Actor) (any, error) {
	rows, err := store.Rows(r.Context(), tx, scan, selectEntry+" ORDER BY environment_id,name,id")
	out := FileStoreList{Items: make([]FileStoreEntry, len(rows))}
	for i, s := range rows {
		out.Items[i] = s.FileStoreEntry
	}
	if err == nil {
		out.Artifacts, err = artifactStorage(r.Context(), tx)
	}
	return out, err
}

// Endpoints lists the registered addresses. Only platform administrators
// register them: environment managers pick an entry but cannot supply a URL.
func Endpoints(ctx context.Context, q store.Queryer) ([]string, error) {
	return store.Rows(ctx, q, func(r *sql.Rows, to *string) error { return r.Scan(to) }, "SELECT DISTINCT endpoint FROM env_file_stores")
}

func record(ctx context.Context, tx *sql.Tx, actor httpx.Actor, action string, s FileStoreEntry, outcome string) error {
	return audit.RecordPlatform(ctx, tx, audit.Event{ActorType: actor.SubjectType, ActorID: actor.ID, ActorName: actor.Username, Action: "system.integration.store." + action, ResourceType: "integration", ResourceID: s.ID, Outcome: outcome, Detail: map[string]any{"envId": s.Env, "revision": s.Revision}})
}

func editable(ctx context.Context, tx *sql.Tx, id string, revision int64, next *FileStoreConfig) (row, error) {
	s, err := load(ctx, tx, id, "FOR UPDATE")
	if err != nil {
		return row{}, err
	}
	if s.Revision != revision {
		return row{}, errConflict
	}
	if s.Env == "" {
		return s, checkChange(ctx, tx, id, next, s.Config)
	}
	var selected bool
	var files int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_storage_bindings WHERE environment_id=$1 AND store_id=$2),
 (SELECT count(*) FROM ops_collection_objects WHERE environment_id=$1 AND store_id=$2)`, s.Env, id).Scan(&selected, &files); err != nil {
		return row{}, err
	}
	switch {
	case selected:
		err = httpx.Reject(409, "环境正在用这个存储收集文件，请先在环境里换一个或解除绑定")
	case files > 0:
		err = httpx.Reject(409, fmt.Sprintf("这个存储里还有 %d 个收集来的文件没有清理，暂时不能修改或删除", files))
	}
	return s, err
}

// clean trims the input and collects what the administrator has to correct.
func (in *FileStoreInput) clean(ctx context.Context) (wrong httpx.FieldErrors) {
	in.Name = wrong.Name("name", "存储名称", in.Name, 128)
	cfg := &in.Config
	cfg.Endpoint, cfg.Bucket, cfg.Region = strings.TrimSpace(cfg.Endpoint), strings.TrimSpace(cfg.Bucket), strings.TrimSpace(cfg.Region)
	if field, message := cfg.store(FileStoreCredentials{}).Problem(); field != "" {
		wrong.Add("config."+field, message)
	} else {
		// Registration itself makes the address a trusted one. Addresses that are
		// always denied, such as cloud metadata, are still refused.
		purpose := objectstore.Purpose
		purpose.Registered = []string{cfg.Endpoint}
		if outbound.CheckPurposeURLForSave(ctx, purpose, cfg.Endpoint) != nil {
			wrong.Add("config.endpoint", "这个地址不允许平台访问，请换一个")
		}
	}
	if c := in.Credentials; c != nil {
		c.AccessKey, c.SecretKey = strings.TrimSpace(c.AccessKey), strings.TrimSpace(c.SecretKey)
		for _, part := range []struct{ field, label, value string }{
			{"credentials.accessKey", "访问密钥标识", c.AccessKey},
			{"credentials.secretKey", "访问密钥值", c.SecretKey},
		} {
			wrong.Name(part.field, part.label, part.value, 512)
		}
	}
	return wrong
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
	ctx := r.Context()
	if wrong := in.clean(ctx); wrong.Any() {
		httpx.FailFields(w, wrong.List())
		return nil, nil
	}
	if in.ForArtifacts != (in.Env == "") {
		httpx.FailField(w, "envId", "制品桶属于平台，收集文件的存储请指定所属环境")
		return nil, nil
	}
	if !in.ForArtifacts {
		if err := store.LockActiveEnvironment(ctx, tx, in.Env); err != nil {
			return nil, err
		}
	}
	s := FileStoreEntry{FileStoreSummary: FileStoreSummary{ID: r.PathValue("store"), Name: in.Name, Revision: in.Revision + 1}, Config: in.Config, Env: in.Env}
	action := "update"
	if create {
		s.ID, action = store.UID(), "create"
	} else {
		old, err := editable(ctx, tx, s.ID, in.Revision, &s.Config)
		if err != nil {
			return nil, err
		}
		if old.Env != s.Env {
			return nil, sql.ErrNoRows
		}
		if in.Credentials == nil && s.Config.Endpoint == old.Config.Endpoint {
			c, err := old.credentials(a.Key)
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
	plain, err := json.Marshal(in.Credentials)
	if err != nil {
		return nil, err
	}
	sealed, err := keyring.SealCredential(a.Key, s.owner(), string(plain))
	if err != nil {
		return nil, errInvalid
	}
	if err = store.RequireOne(tx.ExecContext(ctx, `INSERT INTO env_file_stores(id,environment_id,name,revision,endpoint,bucket,region,sealed) VALUES($1,nullif($2,''),$3,$4,$5,$6,$7,$8)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,revision=excluded.revision,endpoint=excluded.endpoint,bucket=excluded.bucket,region=excluded.region,sealed=excluded.sealed`,
		s.ID, s.Env, s.Name, s.Revision, s.Config.Endpoint, s.Config.Bucket, s.Config.Region, sealed)); err != nil {
		return nil, err
	}
	return s, record(ctx, tx, actor, action, s, "success")
}

func (a API) remove(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor) (any, error) {
	revision, ok := expected(w, r)
	if !ok {
		return nil, nil
	}
	ctx := r.Context()
	s, err := editable(ctx, tx, r.PathValue("store"), revision, nil)
	if err != nil {
		return nil, err
	}
	if err = store.RequireOne(tx.ExecContext(ctx, "DELETE FROM env_file_stores WHERE id=$1", s.ID)); err != nil {
		return nil, err
	}
	return FileStoreDeletion{s.ID}, record(ctx, tx, actor, "delete", s.FileStoreEntry, "success")
}

func (a API) probe(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor) (any, error) {
	revision, ok := expected(w, r)
	if !ok {
		return nil, nil
	}
	s, err := load(r.Context(), tx, r.PathValue("store"), "FOR SHARE")
	if err != nil {
		return nil, err
	}
	if s.Revision != revision {
		return nil, errConflict
	}
	client, err := s.remote(a.Key)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	outcome := "success"
	if s.Env == "" {
		err = checkBucket(ctx, client)
	} else {
		err = client.Probe(ctx)
	}
	result := FileStoreTestResult{Revision: s.Revision, Passed: err == nil}
	if err != nil {
		outcome = "failure"
		_, result.Message = probeFailure(err)
	}
	return result, record(r.Context(), tx, actor, "test", s.FileStoreEntry, outcome)
}

// expected reads the revision that the caller saw.
func expected(w http.ResponseWriter, r *http.Request) (int64, bool) {
	var in FileStoreRevision
	if !httpx.DecodeLimit(w, r, &in, 1024) {
		return 0, false
	}
	if in.Revision < 1 {
		httpx.FailField(w, "revision", "请提供当前修订")
		return 0, false
	}
	return in.Revision, true
}
