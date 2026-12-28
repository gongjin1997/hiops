package jobsapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// New source-based jobs require a key. Use AtomicIdempotency after checking
// membership, not the optional route cache that runs before the handler.
func jobKeyHeader() []map[string]any {
	return []map[string]any{{"name": httpx.IdempotencyKeyHeader, "in": "header", "required": true,
		"description": "同键同体复用受理结果，修改内容需更换幂等键",
		"schema":      map[string]any{"type": "string", "minLength": 1, "maxLength": 128}}}
}

type jobSource struct {
	actor           httpx.Actor
	env, permission string
	db              *sql.DB
}

func (src jobSource) allowed(w http.ResponseWriter, r *http.Request, q iam.AuthzQueryer) bool {
	ctx := r.Context()
	_, member, err := iam.UserEnvLevel(ctx, q, src.env, src.actor.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !member {
		httpx.Fail(w, 404, "环境不存在")
		return false
	}
	for _, grant := range []string{perm.PermOpsRecordRead, src.permission} {
		d, err := iam.Evaluate(ctx, q, iam.AuthzRequest{SubjectID: src.actor.ID, EnvID: src.env, ScopeType: perm.ScopeEnvironment, Permission: grant})
		if err != nil {
			httpx.InternalError(w, err)
			return false
		}
		if !d.Allowed {
			httpx.Fail(w, 403, "当前作业权限不足")
			return false
		}
	}
	return true
}

func (s *Service) openJobSource(w http.ResponseWriter, r *http.Request, permission string) (jobSource, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	src := jobSource{actor: actor, env: r.PathValue("environment"), permission: permission}
	if !ok || !src.allowed(w, r, s.ControlDB) {
		return src, false
	}
	// The node handoff can only recheck the operator's own session.
	if permission == perm.PermOpsCollectExecute && (actor.SubjectType == store.SubjectTypePersonalToken || store.SubjectTypeFromContext(r.Context()) == store.SubjectTypePersonalToken) {
		httpx.Fail(w, http.StatusForbidden, "文件收集需要本人登录会话")
		return src, false
	}
	if s.OpenEnvDB == nil {
		httpx.Fail(w, 500, "环境库不可用")
		return src, false
	}
	var err error
	src.db, err = s.OpenEnvDB(r.Context(), src.env)
	if err != nil || src.db == nil || src.db == s.ControlDB {
		httpx.InternalError(w, err)
		return src, false
	}
	return src, true
}

// bound reports whether the transaction runs on the tables of this environment.
func (src jobSource) bound(w http.ResponseWriter, ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, src.env).Scan(&ok)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !ok {
		httpx.Fail(w, 404, "当前环境来源不可用")
		return false
	}
	return true
}

// Recheck the session, environment and grants after the idempotency lock.
// The locks live through the run, audit and replay-cache commit.
func (src jobSource) authorizeWrite(w http.ResponseWriter, r *http.Request, tx *sql.Tx, confirm string) bool {
	ctx := r.Context()
	var name, class string
	err := tx.QueryRowContext(ctx, `SELECT e.name,e.environment_class FROM env_environments e
        JOIN env_storages s ON s.environment_id=e.id AND s.namespace=current_schema()
        JOIN iam_memberships m ON m.environment_id=e.id JOIN iam_users u ON u.id=m.user_id
        WHERE e.id=$1 AND u.id=$2 AND u.account_status='active'
        FOR SHARE OF e,s,m,u`, src.env, src.actor.ID).Scan(&name, &class)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 403, "当前环境或成员不可用")
		return false
	}
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if raw, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		var id string
		if err = tx.QueryRowContext(ctx, `SELECT id FROM iam_tokens WHERE token_hash=$1 AND owner_id=$2 AND owner_type='user'
            AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, store.TokenDigest(raw), src.actor.ID).Scan(&id); err != nil {
			httpx.Fail(w, 401, "认证已失效")
			return false
		}
	} else if src.actor.SubjectType == store.SubjectTypePersonalToken || store.SubjectTypeFromContext(ctx) == store.SubjectTypePersonalToken {
		httpx.Fail(w, 401, "认证已失效")
		return false
	} else if _, err := r.Cookie(httpx.SessionCookieName); err == nil {
		if _, _, err = iam.LockLocalSession(r, tx, src.actor.ID, false); err != nil {
			httpx.Fail(w, 401, "会话已失效")
			return false
		}
	}
	if !src.allowed(w, r, tx) {
		return false
	}
	if err = httpx.CheckProductionConfirm(class, name, confirm); err != nil {
		httpx.RespondReleaseError(w, err)
		return false
	}
	return true
}

func (src jobSource) checkAccount(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, user string) bool {
	if user == "" {
		return true
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM ops_execution_accounts
        WHERE environment_id=$1 AND username=$2 AND deleted_at IS NULL ORDER BY id LIMIT 1 FOR SHARE`, src.env, user).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(user) != user {
		httpx.FailField(w, "executeUser", "请重新选择本环境的执行账号")
		return false
	}
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	return true
}

type jobAdmission func(http.ResponseWriter, *http.Request, *sql.Tx, jobSource)

func (s *Service) sourceJob(permission string, admit jobAdmission) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		src, ok := s.openJobSource(w, r, permission)
		if !ok {
			return
		}
		httpx.AtomicIdempotency(src.db, func(*http.Request) string { return src.actor.ID }, func(out http.ResponseWriter, r *http.Request, tx *sql.Tx) {
			admit(out, r, tx, src)
		})(w, r)
	}
}

// A 202 is an admission receipt only. The normal execution.advance poller
// picks up committed pending work. Never dispatch from the replay transaction.
func (s *Service) acceptJob(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, src jobSource, step execution.StepSpec, action string, targets int) {
	actor := src.actor
	run, err := s.ExecutionService.CreateRunTx(ctx, tx, execution.CreateRunRequest{
		EnvID: src.env, Kind: execution.KindOpsJob, Name: step.Name, Actor: actor.ID, ActorType: actor.SubjectType, Steps: []execution.StepSpec{step},
	})
	src.receipt(w, ctx, tx, run, err, action, map[string]any{"targets": targets})
}

func (src jobSource) receipt(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, run execution.Run, err error, action string, detail map[string]any) {
	actor := src.actor
	if errors.Is(err, execution.ErrTargetLocked) {
		httpx.Fail(w, 409, "作业目标已被占用")
		return
	}
	if err == nil {
		err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: src.env, ActorType: actor.SubjectType, ActorID: actor.ID, ActorName: actor.Username,
			Action: action, ResourceType: "ops_job", ResourceID: run.ID, Outcome: "success", Detail: detail})
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, run)
}
