package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// envScope is one request on one environment: its database and who is asking.
type envScope struct {
	env   string
	db    *sql.DB
	actor httpx.Actor
}

// reader is a connection or a transaction.
type reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

var (
	errRevision = errors.New("版本已变更")
	errReadOnly = errors.New("产品模板")
)

func (s *Service) open(w http.ResponseWriter, r *http.Request, level perm.Level) (envScope, bool) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, level)
	if !ok {
		return envScope{}, false
	}
	env := r.PathValue("environment")
	db, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.ReadError(w, r, err)
		return envScope{}, false
	}
	return envScope{env: env, db: db, actor: actor}, true
}

// snapshot opens a read transaction in which every query sees the same data.
func (s envScope) snapshot(ctx context.Context) (*sql.Tx, error) {
	return s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
}

// begin takes the lock shared by all deployment writes, then checks the grant
// again. The user, membership, environment and login stay locked until commit.
func (s envScope) begin(w http.ResponseWriter, r *http.Request, permission string, confirm *string) *sql.Tx {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err == nil {
		err = contract.LockModelWrites(r.Context(), tx)
	}
	if err != nil {
		if tx != nil {
			_ = tx.Rollback()
		}
		writeFailure(w, r, err)
		return nil
	}
	if !s.authorized(r, tx, permission, confirm) {
		_ = tx.Rollback()
		httpx.Fail(w, 403, "当前环境不可写或操作权限已失效")
		return nil
	}
	return tx
}

func (s envScope) authorized(r *http.Request, tx *sql.Tx, permission string, confirm *string) bool {
	ctx := r.Context()
	var admin bool
	if tx.QueryRowContext(ctx, `SELECT is_admin FROM iam_users WHERE id=$1 AND account_status='active' FOR SHARE`, s.actor.ID).Scan(&admin) != nil {
		return false
	}
	if !admin {
		var level string
		if tx.QueryRowContext(ctx, `SELECT level FROM iam_memberships WHERE environment_id=$1 AND user_id=$2 FOR SHARE`, s.env, s.actor.ID).Scan(&level) != nil {
			return false
		}
	}
	var name, class string
	if tx.QueryRowContext(ctx, `SELECT name,environment_class FROM env_environments WHERE id=$1 FOR SHARE`, s.env).Scan(&name, &class) != nil {
		return false
	}
	if confirm != nil && httpx.CheckProductionConfirm(class, name, *confirm) != nil {
		return false
	}
	if raw, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		var tokenID string
		if tx.QueryRowContext(ctx, `SELECT id FROM iam_tokens WHERE token_hash=$1 AND owner_id=$2 AND owner_type='user' AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, store.TokenDigest(raw), s.actor.ID).Scan(&tokenID) != nil {
			return false
		}
	} else if s.actor.SubjectType == store.SubjectTypePersonalToken || store.SubjectTypeFromContext(ctx) == store.SubjectTypePersonalToken {
		return false
	} else if _, err := r.Cookie(httpx.SessionCookieName); err == nil {
		if _, _, err := iam.LockLocalSession(r, tx, s.actor.ID, false); err != nil {
			return false
		}
	}
	decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: s.actor.ID, EnvID: s.env, Permission: permission, ScopeType: perm.ScopeEnvironment})
	return err == nil && decision.Allowed
}

// commit writes the audit record and commits both together.
func (s envScope) commit(w http.ResponseWriter, r *http.Request, tx *sql.Tx, action, id string, detail map[string]any) bool {
	err := audit.RecordEnv(r.Context(), exactWriter{tx}, s.event(action, id, detail))
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		writeFailure(w, r, err)
		return false
	}
	return true
}

func (s envScope) event(action, id string, detail map[string]any) audit.Event {
	kind := s.actor.SubjectType
	if kind == "" || kind == store.SubjectTypePersonalToken {
		kind = "user"
	}
	return audit.Event{ProjectID: s.env, ActorID: s.actor.ID, ActorName: s.actor.Username, ActorType: kind,
		Action: action, ResourceType: "deploy", ResourceID: id, Outcome: "success", Detail: detail}
}

// exactWriter treats a write that did not touch exactly one row as failed.
type exactWriter struct{ *sql.Tx }

func (w exactWriter) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	result, err := w.Tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		err = fmt.Errorf("部署写入影响了 %d 条记录，应为 1 条", n)
	}
	return result, err
}

func writeFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 404, "当前环境中找不到指定的部署模板或版本")
	case errors.Is(err, errRevision):
		httpx.Fail(w, 409, "模板或运行组已更改，请刷新后重试")
	case errors.Is(err, errReadOnly):
		httpx.FailGate(w, 409, "来自产品版本的模板只读，请另存为独立环境模板", []httpx.GateViolation{{Code: "version_template_readonly", Message: "不能修改产品来源模板"}})
	default:
		httpx.ReadError(w, r, err)
	}
}

// Absence selects the current version or omits the revision check. Do not
// turn a malformed, empty or repeated selection into an omitted one.
func versionQuery(w http.ResponseWriter, r *http.Request, keys ...string) (url.Values, bool) {
	q, ok := httpx.ReadSingleQuery(w, r, keys...)
	if !ok {
		return nil, false
	}
	for _, key := range keys {
		value := q.Get(key)
		if q.Has(key) && (value == "" || strings.TrimSpace(value) != value) {
			httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "版本或修订号不能为空或带首尾空格", map[string]any{"field": key})
			return nil, false
		}
	}
	return q, true
}

// readBody decodes a request. An omitted version selects the current one, so
// a null, blank or repeated version must not silently become an omitted one.
func readBody(w http.ResponseWriter, r *http.Request, dst any, optional bool) bool {
	if r.Body == nil || r.Body == http.NoBody {
		if optional {
			return true
		}
		httpx.Fail(w, 400, "请求体 JSON 格式无效")
		return false
	}
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	err := dec.Decode(&raw)
	if optional && errors.Is(err, io.EOF) {
		return true
	}
	if err != nil || dec.Decode(new(any)) != io.EOF || len(raw) == 0 || raw[0] != '{' {
		httpx.Fail(w, 400, "请求体 JSON 格式无效")
		return false
	}
	_, executingGroup := dst.(*DeployRunGroupExecuteRequest)
	if field := invalidSelector(raw, "", r.Method == http.MethodPut || executingGroup); field != "" {
		httpx.FailField(w, field, "字段重复或版本、修订格式无效")
		return false
	}
	// 导出文件还含有修订和产品来源，导入时只取可编辑字段。
	if _, importing := dst.(*DeployTemplateImportRequest); importing {
		err = json.Unmarshal(raw, dst)
	} else {
		err = httpx.StrictJSON(bytes.NewReader(raw), dst)
	}
	if err != nil {
		httpx.Fail(w, 400, "请求体字段格式无效")
		return false
	}
	return true
}

func invalidSelector(raw []byte, path string, strictVersion bool) string {
	fields, dup, ok := httpx.JSONMembers(raw)
	if !ok {
		return path + "body"
	}
	seen := map[string]bool{}
	for _, key := range sortedConfigKeys(fields) {
		value, lower := fields[key], strings.ToLower(key)
		if !httpx.SafeFieldName.MatchString(key) {
			return path + "body"
		}
		if dup[key] || seen[lower] {
			return path + key
		}
		seen[lower] = true
		switch {
		case path == "" && (lower == "template" || lower == "component"):
			if field := invalidSelector(value, key+".", false); field != "" {
				return field
			}
		case path == "" && lower == "members":
			var members []json.RawMessage
			if json.Unmarshal(value, &members) != nil {
				return key
			}
			for i, m := range members {
				if field := invalidSelector(m, fmt.Sprintf("members[%d].", i), false); field != "" {
					return field
				}
			}
		case lower == "templateversion" || lower == "baseversion" || lower == "baserevision" || lower == "expectedrevision" || strictVersion && lower == "version":
			var v string
			if json.Unmarshal(value, &v) != nil || strings.TrimSpace(v) == "" {
				return path + key
			}
		}
	}
	return ""
}
