package saltapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/store"
)

type NodeSaltManagedFileDispatchRequest struct {
	Targets            []saltjob.ManagedFileSelection `json:"targets" label:"已登记规则的目标主机" desc:"同一来源、目标路径和摘要的 1 至 32 条规则" required:"true"`
	Backup             *bool                          `json:"backup" label:"分发前备份原文件" required:"true"`
	ConfirmEnvironment string                         `json:"confirmEnvironment,omitempty" label:"生产环境名称确认"`
}

var (
	jobIDPattern   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	keyPattern     = regexp.MustCompile(`^[!-~]{1,128}$`)
	versionPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func (s *Service) registerManaged(m *http.ServeMux) {
	reg := func(method, path, id, summary string, request, response any, async bool, h http.HandlerFunc) {
		httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
			Method: method, Pattern: "/environments/{project}/salt" + path, Scope: httpx.ScopeEnvironment, EnvParam: "project",
			Permission: perm.PermNodeSaltWrite, Tag: "node", OperationID: id, Summary: summary, Request: request, Response: response, AsyncAccepted: async,
		}, h)
	}
	// Request keys are checked inside the environment transaction. A generic
	// response cache would bypass today's master, actor and binding checks.
	reg("PUT", "/masters/{id}", "updateSaltMaster", "按修订修改已登记的 Salt 主控", NodeSaltMasterUpdateRequest{}, NodeSaltMasterDetail{}, false, s.handleUpdateMaster)
	reg("POST", "/masters/{id}/scan", "scanSaltMaster", "检查当前登记的 Salt 主控连接", NodeSaltMasterScanRequest{}, NodeSaltMasterScanResult{}, false, s.handleScanMaster)
	reg("POST", "/managed-files/dispatch", "dispatchSaltManagedFiles", "按已保存的规则分发受管文件", NodeSaltManagedFileDispatchRequest{}, saltjob.ManagedFileJob{}, true, s.handleDispatch)
	reg("GET", "/managed-files/jobs/{jobId}", "getSaltManagedFileJob", "按作业编号查看受管文件分发和备份结果", nil, saltjob.ManagedFileJob{}, false, s.handleFileJob)
}

type management struct {
	actor    httpx.Actor
	env, app string
	db       *sql.DB
}

func (s *Service) manager(w http.ResponseWriter, r *http.Request) (management, bool) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return management{}, false
	}
	if actor.SubjectType == store.SubjectTypeServiceAccount || store.SubjectTypeFromContext(r.Context()) == store.SubjectTypeServiceAccount {
		httpx.Fail(w, 403, "需要本环境的 Salt 管理权限")
		return management{}, false
	}
	env := r.PathValue("project")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil || db == nil || db == s.ControlDB || app == "" {
		httpx.InternalError(w, errors.New("Salt 环境存储不可用"))
		return management{}, false
	}
	return management{actor, env, app, db}, true
}

// Check the environment pool's actual namespace, including missing-table
// fallback protection. An environment transaction can also reach the control
// tables, so grants, queue, session check and audit commit atomically.
func (m management) transaction(r *http.Request, write bool, fn func(*sql.Tx, string) error) error {
	ctx := r.Context()
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var control string
	err = tx.QueryRowContext(ctx, `SELECT n.nspname FROM env_storages s
 JOIN pg_catalog.pg_class c ON c.oid='node_agents'::regclass JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE s.environment_id=$1 AND s.namespace=current_schema()
 AND NOT EXISTS (SELECT FROM unnest(ARRAY['node_salt_file_rules','node_salt_file_jobs','node_salt_file_targets',
 'node_salt_file_backups','node_salt_masters','node_salt_minion_bindings','cmdb_instances']) t(name)
 WHERE to_regclass(t.name) IS DISTINCT FROM to_regclass(quote_ident(s.namespace)||'.'||t.name)
 OR to_regclass(t.name) IS NULL) FOR SHARE OF s`, m.env).Scan(&control)
	if err != nil {
		return err
	}
	if err = fn(tx, control); err != nil {
		return err
	}
	// Recheck after waits for job and asset locks. No new work is visible
	// until these locked checks and the audit both pass.
	if err = saltjob.LockManagedActor(ctx, tx, m.env, m.actor.ID, write); err != nil {
		return err
	}
	if err = m.session(r, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (m management) session(r *http.Request, tx *sql.Tx) error {
	var ok bool
	var err error
	if raw, isToken := token.IsIAMBearerToken(r.Header.Get("Authorization")); isToken {
		err = tx.QueryRowContext(r.Context(), `SELECT true FROM iam_tokens WHERE owner_id=$1 AND owner_type='user' AND
 token_hash=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, m.actor.ID, store.TokenDigest(raw)).Scan(&ok)
	} else if c, e := r.Cookie(httpx.SessionCookieName); e == nil && m.actor.SubjectType != store.SubjectTypePersonalToken {
		err = tx.QueryRowContext(r.Context(), `SELECT true FROM iam_sessions WHERE user_id=$1 AND token_hash=$2
 AND expires_at>clock_timestamp() AND last_seen_at>clock_timestamp()-
 (coalesce((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute') FOR SHARE`, m.actor.ID, store.TokenDigest(c.Value)).Scan(&ok)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !ok {
		return &httpx.ReleaseError{Status: 401, Message: "认证已失效，请重新登录"}
	}
	return nil
}

func (m management) audit(ctx context.Context, tx *sql.Tx, action, id string, details map[string]any) error {
	return audit.RecordEnv(ctx, tx, audit.Event{ProjectID: m.env, ActorType: m.actor.SubjectType, ActorID: m.actor.ID, ActorName: m.actor.Username,
		Action: action, ResourceType: "salt", ResourceID: id, Outcome: "success", Detail: details})
}

func (s *Service) handleDispatch(w http.ResponseWriter, r *http.Request) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var in NodeSaltManagedFileDispatchRequest
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	key := r.Header.Get(httpx.IdempotencyKeyHeader)
	var fe httpx.FieldErrors
	if len(r.Header.Values(httpx.IdempotencyKeyHeader)) != 1 || !keyPattern.MatchString(key) {
		fe.Add("idempotencyKey", "请提供有效的幂等标识")
	}
	if in.Backup == nil {
		fe.Add("backup", "请确认分发前是否备份")
	}
	if len(in.Targets) < 1 || len(in.Targets) > salt.MaxSaltTargets {
		fe.Add("targets", "请选择 1 至 32 台已登记的主机")
	}
	seen := map[string]bool{}
	for _, v := range in.Targets {
		if v.AssetID == "" || strings.TrimSpace(v.AssetID) != v.AssetID || strings.ContainsRune(v.AssetID, 0) || seen[v.AssetID] || v.MasterRevision < 1 || !versionPattern.MatchString(v.RuleVersion) || !versionPattern.MatchString(v.BindingVersion) {
			fe.Add("targets", "请重新选择不同的主机并核对规则、归属和主控修订")
			break
		}
		seen[v.AssetID] = true
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx := r.Context()
	var job saltjob.ManagedFileJob
	var created bool
	err := m.transaction(r, true, func(tx *sql.Tx, control string) error {
		id, fresh, err := saltjob.EnqueueManagedFiles(ctx, tx, control, m.env, m.app, m.actor.ID, key, *in.Backup, in.Targets)
		if err != nil {
			return err
		}
		created = fresh
		if fresh {
			if err = saltjob.LockManagedActor(ctx, tx, m.env, m.actor.ID, true); err != nil {
				return err
			}
			if err = httpx.RequireProductionConfirm(ctx, tx, m.env, in.ConfirmEnvironment); err != nil {
				return err
			}
			if err = m.audit(ctx, tx, "node.salt.managed_file.submit", id, map[string]any{"backup": *in.Backup, "targetCount": len(in.Targets)}); err != nil {
				return err
			}
		}
		job, err = saltjob.ReadManagedJob(ctx, tx, control, m.env, m.app, id)
		return err
	})
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if !created {
		w.Header().Set(httpx.IdempotencyReplayedHeader, "true")
	}
	httpx.WriteJSON(w, http.StatusAccepted, job)
}

func (s *Service) handleFileJob(w http.ResponseWriter, r *http.Request) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	id := r.PathValue("jobId")
	if !jobIDPattern.MatchString(id) {
		httpx.Fail(w, 404, "找不到本环境的受管文件分发作业")
		return
	}
	var job saltjob.ManagedFileJob
	err := m.transaction(r, false, func(tx *sql.Tx, control string) error {
		var err error
		job, err = saltjob.ReadManagedJob(r.Context(), tx, control, m.env, m.app, id)
		return err
	})
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}
