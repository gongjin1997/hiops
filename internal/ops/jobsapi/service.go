// Package jobsapi implements canonical /api/v1 Ops Jobs endpoints (file dispatch,
// file collection, command execution, and execution accounts) routed through the
// P5-15 unified Execution Kernel (P5-09 / 方案 6.7 / 页面设计「执行记录」).
package jobsapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/audit"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/ops/collect"
	"hiops/internal/store"

	"github.com/lib/pq"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "ops_command", Schemas: jobSchemas(OpsCommandRequest{}), Operations: map[string]openapi.OperationOverride{
		"POST /environments/{project}/ops/commands": {RequestSchema: "OpsCommandRequest", SuccessStatus: "202", ResponseSchema: "ExecutionRun"},
	}})
	openapi.RegisterFragment(openapi.Fragment{
		Name: "ops_jobs_v1",
		Schemas: map[string]any{
			"OpsExecutionAccount": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"name":        map[string]any{"type": "string"},
					"username":    map[string]any{"type": "string"},
					"authKind":    map[string]any{"type": "string", "enum": []string{"os_user", "password", "ssh_key"}},
					"secret":      map[string]any{"type": "string", "writeOnly": true},
					"hasSecret":   map[string]any{"type": "boolean"},
					"description": map[string]any{"type": "string"},
				},
			},
		},
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{project}/ops/file-collect/directories":                    {SuccessStatus: "201"},
			"POST /environments/{project}/ops/file-collect":                                {SuccessStatus: "202", ResponseSchema: "ExecutionRun", Description: "按主机受理收集。选目录需同时传 directoryId 与 directoryRevision，path 使用单文件相对路径。tailBytes 省略取整份，指定时按源文件末尾截取。目标的 range 给出 mode、sourceSize、offset、length 和可选 tailBytes，摘要和下载按实际返回字节计算。"},
			"GET /environments/{project}/ops/file-collect/{run}/targets/{target}/download": {SuccessMediaTypes: []string{"application/octet-stream"}, ErrorStatuses: map[string]string{"410": "文件已过期"}, Description: "限本环境原发起人在回执确认后 24 小时内下载。成功返回 application/octet-stream，目标不可用时返回 404，过期返回 410。"},
			"POST /environments/{project}/ops/file-dispatch":                               {SuccessStatus: "202", ResponseSchema: "ExecutionRun"},
			"POST /environments/{project}/ops/accounts":                                    {SuccessStatus: "201"},
			"GET /environments/{project}/ops/accounts": {
				Description: "无分页条件时保留原前 200 条。指定 page、pageSize 或 q 查询管理记录及筛选总数，同用户名按各自编号列出。",
				QueryParameters: []map[string]any{
					{"name": "page", "in": "query", "description": "页码", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 100000, "default": 1}},
					{"name": "pageSize", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
					{"name": "q", "in": "query", "description": "按账号名称或系统用户名匹配字面子串，忽略大小写", "schema": map[string]any{"type": "string"}},
				}},
			"GET /environments/{project}/ops/accounts/candidates": {
				Summary:         "查询本环境执行账号候选列表",
				QueryParameters: accountCandidateQueryParams(),
			},
		},
	})
}

// Schema defines Migration v151: environment-scoped execution accounts table (encrypted secret_enc, writeOnly).
const Schema = `
CREATE TABLE IF NOT EXISTS ops_execution_accounts (
 id text PRIMARY KEY,
 env_id text NOT NULL,
 name text NOT NULL,
 username text NOT NULL,
 auth_kind text NOT NULL DEFAULT 'os_user' CHECK (auth_kind IN ('os_user','password','ssh_key')),
 secret_enc text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (env_id, name)
);
CREATE INDEX IF NOT EXISTS ops_execution_accounts_env_idx ON ops_execution_accounts(env_id, created_at DESC);
`

// SoftDeleteSchema (Migration v194, D61) keeps a deleted execution account's
// row: deleted_at and deleted_by mark it, its sealed secret is cleared, and the
// list, the candidates and the job admission check skip it. The name is only
// unique among live accounts, so it can be used again.
const SoftDeleteSchema = `
ALTER TABLE ops_execution_accounts
 ADD COLUMN IF NOT EXISTS deleted_at timestamptz,
 ADD COLUMN IF NOT EXISTS deleted_by text NOT NULL DEFAULT '';
ALTER TABLE ops_execution_accounts DROP CONSTRAINT IF EXISTS ops_execution_accounts_env_id_name_key;
CREATE UNIQUE INDEX IF NOT EXISTS ops_execution_accounts_env_id_name_key ON ops_execution_accounts(env_id, name) WHERE deleted_at IS NULL;
`

// Options configures the canonical P5-09 Ops Jobs service.
type Options struct {
	OpenEnvDB        func(context.Context, string) (*sql.DB, string, error)
	ControlDB        *sql.DB
	CredentialKey    string
	ExecutionService *execution.Service
	Routes           *httpx.RouteRegistry

	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

// Service exposes kernel-backed file dispatch, command execution, file collect, and execution accounts.
type Service struct {
	Options
}

// NewService constructs a P5-09 Ops Jobs API service.
func NewService(opts Options) *Service {
	return &Service{Options: opts}
}

// ExecutionAccountView is returned by GET /ops/accounts (writeOnly secret redacted!).
type ExecutionAccountView struct {
	ID          string    `json:"id"`
	EnvID       string    `json:"envId"`
	Name        string    `json:"name"`
	Username    string    `json:"username"`
	AuthKind    string    `json:"authKind"`
	HasSecret   bool      `json:"hasSecret"`
	Description string    `json:"description,omitempty"`
	CreatedBy   string    `json:"createdBy,omitempty"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// RegisterRoutes mounts all canonical P5-09 /api/v1 ops job endpoints.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	if s.Routes == nil {
		return
	}
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, s.Routes, spec, h)
	}
	s.directoryRoutes(reg)
	s.commandParamsRoute(reg)
	s.repositoryRoutes(reg)
	base := "/environments/{project}/ops"
	if s.ExecutionService != nil && s.ExecutionService.Registry != nil {
		s.ExecutionService.Registry.MustRegister(collect.Executor{DB: s.ControlDB, Key: s.CredentialKey})
	}
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/file-collect/{run}/targets/{target}/download", Permission: perm.PermOpsCollectExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", OperationID: "downloadOpsCollectedFile", Summary: "下载本人在当前环境收集且仍有效的目标文件"}, s.downloadCollection)

	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/file-dispatch", Permission: perm.PermOpsDispatchExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "ops", OperationID: "dispatchOpsFile", Summary: "经统一执行内核向目标主机分发文件", Request: FileDispatchRequest{}}, s.handleFileDispatch)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/commands", Permission: perm.PermOpsCommandExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "ops", OperationID: "executeOpsCommand", Request: OpsCommandRequest{}, Summary: "经统一执行内核在目标主机执行已登记脚本命令"}, s.handleExecuteCommand)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/file-collect", Permission: perm.PermOpsCollectExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "ops", OperationID: "collectOpsFile", Summary: "发起目标主机文件反向收集作业", Request: FileCollectRequest{}}, s.handleFileCollect)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/jobs", Response: struct {
		Items []JobSummary `json:"items"`
	}{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", OperationID: "listOpsJobs", Summary: "查询统一执行内核的运维作业记录"}, s.handleListOpsJobs)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/accounts", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", OperationID: "listOpsAccounts", Response: ExecutionAccountPage{}, Summary: "查询执行账号列表（凭据脱敏）"}, s.handleListAccounts)
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: base + "/accounts/candidates", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", OperationID: "listOpsAccountCandidates", Summary: "查询本环境执行账号候选列表", Response: AccountCandidateListResponse{}}, s.handleListAccountCandidates)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/accounts", Response: ExecutionAccountView{}, Permission: perm.PermOpsAccountWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "ops", OperationID: "createOpsAccount", Summary: "新建执行账号（凭据加密存储）", Request: CreateOpsAccountRequest{}}, s.handleCreateAccount)
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: base + "/accounts/{id}", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", OperationID: "getOpsAccount", Summary: "按编号查看本环境执行账号（凭据脱敏）", Response: ExecutionAccountView{}}, s.handleGetAccount)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/accounts/{id}", Response: struct {
		Deleted bool `json:"deleted"`
	}{}, Permission: perm.PermOpsAccountWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", OperationID: "deleteOpsAccount", Summary: "删除执行账号"}, s.handleDeleteAccount)
}

func decodeOpsJobRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return false
	}
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		httpx.FailField(w, "body", "请求体不能包含多余内容")
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return false
	}
	if _, collection := dst.(*FileCollectRequest); collection && !checkCollectionFields(w, trimmed) {
		return false
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			if field := httpx.JSONTypeField(dst, typeErr); field != "" {
				httpx.FailField(w, field, "字段类型无效")
				return false
			}
		}
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return false
	}
	return true
}

func validateOpsHosts(fe *httpx.FieldErrors, hosts []string) {
	if len(hosts) == 0 {
		fe.Add("hosts", "请至少选择一台目标主机")
		return
	}
	valid := 0
	hasBlank := false
	for _, h := range hosts {
		if strings.TrimSpace(h) == "" {
			hasBlank = true
		} else {
			valid++
		}
	}
	if valid == 0 {
		fe.Add("hosts", "请至少选择一台目标主机")
		return
	}
	if hasBlank {
		fe.Add("hosts", "目标主机列表不能包含空白主机名")
	}
}

// Legacy command and inline file requests can name a local OS identity
// without an account record. Once managed here, a deleted username cannot
// be used again unless another live record still authorizes that username.
func checkLegacyAccount(w http.ResponseWriter, r *http.Request, tx *sql.Tx, username string) bool {
	if username == "" {
		return true
	}
	if username != strings.TrimSpace(username) || strings.ContainsAny(username, "\r\n\x00") {
		httpx.FailField(w, "executeUser", "请重新选择本环境的执行账号")
		return false
	}
	var deleted bool
	// Hold matching accounts through admission, including a concurrent
	// soft deletion. An unmanaged OS identity remains a valid legacy input.
	err := tx.QueryRowContext(r.Context(), `SELECT coalesce(bool_and(deleted),false) FROM (
 SELECT deleted_at IS NOT NULL AS deleted FROM ops_execution_accounts
 WHERE env_id=$1 AND username=$2 ORDER BY id FOR SHARE
 ) AS accounts`, r.PathValue("project"), username).Scan(&deleted)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if deleted {
		httpx.FailField(w, "executeUser", "执行账号已删除，请重新选择")
		return false
	}
	return true
}

// Inline commands and file dispatch share admission, but unlike a source
// job they can start synchronously once both the run and audit are durable.
type inlineJob struct {
	step               execution.StepSpec
	executeUser        string
	confirmEnvironment string
	action             string
	detail             map[string]any
}

func (s *Service) admitInlineJob(w http.ResponseWriter, r *http.Request, actor httpx.Actor, job inlineJob) {
	ctx, envID := r.Context(), r.PathValue("project")
	tx, err := s.ControlDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err := httpx.RequireProductionConfirm(ctx, tx, envID, job.confirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if !checkLegacyAccount(w, r, tx, job.executeUser) {
		return
	}
	run, err := s.ExecutionService.CreateRunTx(ctx, tx, execution.CreateRunRequest{
		EnvID: envID, Kind: execution.KindOpsJob, Name: job.step.Name,
		Actor: actor.ID, ActorType: actor.SubjectType, Steps: []execution.StepSpec{job.step},
	})
	if err != nil {
		httpx.Fail(w, http.StatusConflict, execution.AdmissionMessage(err))
		return
	}
	if !commitOpsChange(w, ctx, tx, opsAuditEvent(envID, actor, job.action, run.ID, job.detail)) {
		return
	}
	run = s.ExecutionService.AdvanceCommitted(ctx, run)
	httpx.WriteJSON(w, http.StatusAccepted, run)
}

func (s *Service) handleFileDispatch(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req FileDispatchRequest
	if !decodeOpsJobRequest(w, r, &req) {
		return
	}
	var fe httpx.FieldErrors
	validateOpsHosts(&fe, req.Hosts)
	if strings.TrimSpace(req.Path) == "" {
		fe.Add("path", "请填写目标文件路径")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "文件分发:" + req.Path
	}
	inp, _ := json.Marshal(map[string]any{
		"hosts":   req.Hosts,
		"path":    req.Path,
		"content": req.Content,
		"user":    req.ExecuteUser,
		"group":   req.Group,
		"mode":    req.Mode,
		"backup":  req.Backup,
	})
	s.admitInlineJob(w, r, actor, inlineJob{
		step: execution.StepSpec{
			Key:          "file-dispatch",
			Name:         name,
			ExecutorType: "sendFile",
			Input:        inp,
			Policy:       req.Policy.toExecutionPolicy(),
		},
		executeUser: req.ExecuteUser, confirmEnvironment: req.ConfirmEnvironment,
		action: "ops.file_dispatch.create",
		detail: map[string]any{"path": req.Path, "hosts": req.Hosts, "backup": req.Backup},
	})
}

func (s *Service) handleExecuteCommand(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req OpsCommandRequest
	if !decodeOpsJobRequest(w, r, &req) {
		return
	}
	var fe httpx.FieldErrors
	validateOpsHosts(&fe, req.Hosts)
	if strings.TrimSpace(req.ScriptDigest) == "" {
		fe.Add("scriptDigest", "请填写已登记脚本摘要")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "命令执行:" + req.ScriptName
	}
	inp, _ := json.Marshal(map[string]any{
		"hosts":        req.Hosts,
		"scriptName":   req.ScriptName,
		"scriptDigest": req.ScriptDigest,
		"scriptType":   req.ScriptType,
		"executeUser":  req.ExecuteUser,
		"timeout":      req.Timeout,
	})
	s.admitInlineJob(w, r, actor, inlineJob{
		step: execution.StepSpec{
			Key:          "command-exec",
			Name:         name,
			ExecutorType: "script",
			Input:        inp,
			Policy:       req.Policy.toExecutionPolicy(),
		},
		executeUser: req.ExecuteUser, confirmEnvironment: req.ConfirmEnvironment,
		action: "ops.command.execute",
		detail: map[string]any{"scriptName": req.ScriptName, "hosts": req.Hosts},
	})
}

func (s *Service) handleFileCollect(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var req FileCollectRequest
	if !decodeOpsJobRequest(w, r, &req) {
		return
	}
	var fe httpx.FieldErrors
	validateOpsHosts(&fe, req.Hosts)
	if strings.TrimSpace(req.Path) == "" {
		fe.Add("path", "请填写待收集文件路径")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	s.startCollection(w, r, actor, req)
}

func (s *Service) handleListOpsJobs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.ControlDB.QueryContext(r.Context(), `SELECT id, name, status, actor, created_at, finished_at
FROM exec_runs WHERE env_id=$1 AND kind=$2 ORDER BY created_at DESC, id DESC LIMIT $3`,
		r.PathValue("project"), execution.KindOpsJob, limit)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, name, status, actor string
		var createdAt time.Time
		var finishedAt sql.NullTime
		if err := rows.Scan(&id, &name, &status, &actor, &createdAt, &finishedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		item := map[string]any{"id": id, "name": name, "status": status, "actor": actor, "createdAt": createdAt}
		if finishedAt.Valid {
			item["finishedAt"] = finishedAt.Time
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

// ExecutionAccountPage retains the unpaged items-only envelope. A pointer
// distinguishes a real zero after filtering from an absent legacy total.
type JobSummary struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Actor      string     `json:"actor"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

type ExecutionAccountPage struct {
	Items    []ExecutionAccountView `json:"items" required:"true" label:"执行账号记录"`
	Total    *int64                 `json:"total,omitempty" label:"筛选后的记录总数"`
	Page     int                    `json:"page,omitempty" label:"页码"`
	PageSize int                    `json:"pageSize,omitempty" label:"每页条数"`
}

func (s *Service) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	values, err := url.ParseQuery(r.URL.RawQuery)
	bad := func(field string) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "账号查询参数无效", map[string]any{"field": field})
	}
	if err != nil {
		bad("q")
		return
	}
	for _, key := range []string{"q", "page", "pageSize", "limit"} {
		v := values.Get(key)
		if len(values[key]) > 1 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			bad(key)
			return
		}
	}
	paged := values.Has("page") || values.Has("pageSize") || values.Has("q")
	p := httpx.PageParams{Page: 1, PageSize: httpx.MaxPageSize}
	if paged {
		var ok bool
		p, ok = httpx.ReadPageParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
		if !ok {
			return
		}
	}
	page, err := s.readAccounts(r.Context(), r.PathValue("project"), p, paged)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// Never load credential material into the list or detail response.
const accountColumns = `SELECT id,env_id,name,username,auth_kind,secret_enc<>'',description,created_by,updated_at`

func scanAccount(row interface{ Scan(...any) error }) (ExecutionAccountView, error) {
	var a ExecutionAccountView
	err := row.Scan(&a.ID, &a.EnvID, &a.Name, &a.Username, &a.AuthKind, &a.HasSecret, &a.Description, &a.CreatedBy, &a.UpdatedAt)
	return a, err
}

func (s *Service) handleGetAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	id := r.PathValue("id")
	if strings.TrimSpace(id) == "" || !utf8.ValidString(id) || strings.ContainsRune(id, 0) {
		httpx.Fail(w, http.StatusNotFound, "执行账号不存在")
		return
	}
	row := s.ControlDB.QueryRowContext(r.Context(), accountColumns+` FROM ops_execution_accounts
 WHERE env_id=$1 AND id=$2 AND deleted_at IS NULL`, r.PathValue("project"), id)
	a, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "执行账号不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, a)
}

// Read the total and rows from one snapshot, even when the requested page
// is past the end. Candidates intentionally have different identity rules.
func (s *Service) readAccounts(ctx context.Context, env string, p httpx.PageParams, paged bool) (ExecutionAccountPage, error) {
	const scope = ` FROM ops_execution_accounts WHERE env_id=$1 AND deleted_at IS NULL AND
 ($2='' OR strpos(lower(name),lower($2))>0 OR strpos(lower(username),lower($2))>0)`
	result := ExecutionAccountPage{Items: make([]ExecutionAccountView, 0, p.PageSize)}
	query := s.ControlDB.QueryContext
	var tx *sql.Tx
	if paged {
		var err error
		tx, err = s.ControlDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return result, err
		}
		defer tx.Rollback()
		query = tx.QueryContext
		var total int64
		if err = tx.QueryRowContext(ctx, "SELECT count(*)"+scope, env, p.Query).Scan(&total); err != nil {
			return result, err
		}
		result.Total, result.Page, result.PageSize = &total, p.Page, p.PageSize
	}
	rows, err := query(ctx, accountColumns+
		scope+` ORDER BY created_at DESC,id DESC LIMIT $3 OFFSET $4`, env, p.Query, p.PageSize, p.Offset())
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return result, err
		}
		result.Items = append(result.Items, a)
	}
	if err = rows.Err(); err != nil {
		return result, err
	}
	if tx != nil {
		err = tx.Commit()
	}
	return result, err
}

func (s *Service) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var req CreateOpsAccountRequest
	if !decodeOpsJobRequest(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	username := strings.TrimSpace(req.Username)
	authKind := strings.TrimSpace(req.AuthKind)
	if authKind == "" {
		authKind = "os_user"
	}
	desc := strings.TrimSpace(req.Description)
	var fe httpx.FieldErrors
	if name == "" {
		fe.Add("name", "请填写账号名称")
	} else if !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
		fe.Add("name", "账号名称包含无效字符")
	}
	if username == "" {
		fe.Add("username", "请填写系统用户名")
	} else if !utf8.ValidString(username) || strings.ContainsRune(username, 0) {
		fe.Add("username", "系统用户名包含无效字符")
	}
	switch authKind {
	case "os_user", "password", "ssh_key":
	default:
		fe.Add("authKind", "凭据类型仅支持 os_user、password 或 ssh_key")
	}
	if !utf8.ValidString(desc) || strings.ContainsRune(desc, 0) {
		fe.Add("description", "说明包含无效字符")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	envID := r.PathValue("project")
	id := store.UID()
	var secretEnc string
	if strings.TrimSpace(req.Secret) != "" {
		if strings.TrimSpace(s.CredentialKey) == "" {
			httpx.Fail(w, http.StatusInternalServerError, "平台未配置凭据加密密钥")
			return
		}
		sealed, err := keyring.SealCredential(s.CredentialKey, "ops_account:"+envID+":"+id, req.Secret)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		secretEnc = "sealed:" + base64.StdEncoding.EncodeToString(sealed)
	}
	ctx := r.Context()
	tx, err := s.ControlDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	var createdID string
	if err := tx.QueryRowContext(ctx, `INSERT INTO ops_execution_accounts(
 id, env_id, name, username, auth_kind, secret_enc, description, created_by, created_at, updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$9) RETURNING id`,
		id, envID, name, username, authKind, secretEnc, desc, actor.ID, now).Scan(&createdID); err != nil {
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			httpx.Fail(w, http.StatusConflict, "执行账号名称已存在")
			return
		}
		httpx.InternalError(w, err)
		return
	}
	if createdID != id {
		httpx.InternalError(w, errors.New("未能确认新增执行账号"))
		return
	}
	event := opsAuditEvent(envID, actor, "ops.account.create", id, map[string]any{"name": name, "username": username, "authKind": authKind})
	if !commitOpsChange(w, ctx, tx, event) {
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, ExecutionAccountView{
		ID:          id,
		EnvID:       envID,
		Name:        name,
		Username:    username,
		AuthKind:    authKind,
		HasSecret:   secretEnc != "",
		Description: desc,
		CreatedBy:   actor.ID,
		UpdatedAt:   now,
	})
}

func (s *Service) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	envID, id := r.PathValue("project"), r.PathValue("id")
	if strings.TrimSpace(id) == "" || !utf8.ValidString(id) || strings.ContainsRune(id, 0) {
		httpx.Fail(w, http.StatusNotFound, "执行账号不存在")
		return
	}
	ctx := r.Context()
	tx, err := s.ControlDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	// D61: keep the row for history and audit; clear the secret, free the name.
	var deletedID string
	err = tx.QueryRowContext(ctx, `UPDATE ops_execution_accounts SET deleted_at=now(),updated_at=now(),deleted_by=$3,secret_enc=''
 WHERE env_id=$1 AND id=$2 AND deleted_at IS NULL RETURNING id`, envID, id, actor.ID).Scan(&deletedID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "执行账号不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if deletedID != id {
		httpx.InternalError(w, errors.New("未能确认移除执行账号"))
		return
	}
	if !commitOpsChange(w, ctx, tx, opsAuditEvent(envID, actor, "ops.account.delete", id, nil)) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func commitOpsChange(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, event audit.Event) bool {
	if err := audit.RecordEnv(ctx, tx, event); err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return false
	}
	return true
}

func opsAuditEvent(envID string, actor httpx.Actor, action, resID string, detail map[string]any) audit.Event {
	actorType := actor.SubjectType
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		actorType = "user"
	}
	return audit.Event{
		ProjectID:    envID,
		ActorType:    actorType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       action,
		ResourceType: "ops_job",
		ResourceID:   resID,
		Outcome:      "success",
		Detail:       detail,
	}
}
