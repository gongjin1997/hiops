// Package scriptread 提供脚本候选、节点登记状态和模板引用的只读查询。
package scriptread

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type scriptQuery struct {
	env, script, search, binding string
	limit                        int
	after                        detailCursor
	candidate                    scriptCandidateCursor
}

type detailCursor struct {
	ID           string `json:"id"`
	Version      string `json:"v,omitempty"`
	Registration string `json:"r"`
	Check        string `json:"c"`
}

func (q scriptQuery) cursor(id, version, stamp string) string {
	parts := []string{q.binding, id}
	if version != "" {
		parts = append(parts, version)
	}
	check := store.TokenDigest(strings.Join(append(parts, stamp), "\x00"))
	return httpx.EncodeCursor(detailCursor{ID: id, Version: version, Registration: stamp, Check: check})
}

func readQuery(w http.ResponseWriter, r *http.Request, actor httpx.Actor, path string) (scriptQuery, bool) {
	q := scriptQuery{env: r.PathValue("environment"), script: r.PathValue("scriptId")}
	bad := func(key, msg string) (scriptQuery, bool) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, msg, map[string]any{"field": key})
		return scriptQuery{}, false
	}
	if path != scriptCandidatesPath && (q.script == "" || q.script == "." || q.script == ".." || !utf8.ValidString(q.script) || strings.TrimSpace(q.script) != q.script ||
		strings.ContainsAny(q.script, "/\\") || strings.IndexFunc(q.script, unicode.IsControl) >= 0 || utf8.RuneCountInString(q.script) > 128) {
		return bad("scriptId", "脚本编号无效")
	}
	const invalidQuery = "脚本查询参数无效"
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return bad("q", invalidQuery)
	}
	for k, v := range values {
		if k != "q" && k != "limit" && k != "cursor" {
			if path == scriptCandidatesPath {
				return bad("q", invalidQuery)
			}
			return bad("query", invalidQuery)
		}
		if len(v) != 1 || !utf8.ValidString(v[0]) || strings.ContainsRune(v[0], 0) {
			return bad(k, invalidQuery)
		}
	}
	pg, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return q, false
	}
	q.search, q.limit = pg.Query, pg.Limit
	raw := values.Get("cursor")
	if path == scriptCandidatesPath {
		if utf8.RuneCountInString(q.search) > maxScriptQueryRunes {
			return bad("q", "搜索关键词过长")
		}
		if raw != "" && !q.readCandidateCursor(raw, actor) {
			return bad("cursor", "翻页游标无效")
		}
		return q, true
	}
	q.binding = store.TokenDigest(strings.Join([]string{path, actor.SubjectType, actor.ID, q.env, q.script, q.search}, "\x00"))
	if raw != "" {
		c := &q.after
		if len(raw) > 32768 || httpx.DecodeCursor(raw, c) != nil || strings.TrimSpace(c.ID) == "" || strings.ContainsRune(c.ID+c.Version, 0) ||
			(c.Version != "") != (path == referencesPath) || len(c.Registration) != 64 || q.cursor(c.ID, c.Version, c.Registration) != raw {
			return bad("cursor", "翻页游标无效")
		}
	}
	return q, true
}

// 每页在同一只读事务内核对成员、环境、读取权限和登记信息。
func (q scriptQuery) authorize(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, a httpx.Actor, path string) bool {
	_, member, err := iam.UserEnvLevel(ctx, tx, q.env, a.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !member {
		httpx.Fail(w, 404, "环境不存在或尚未授权")
		return false
	}
	grants := []string{perm.PermOpsRecordRead}
	denied := "无权读取本环境检查脚本候选"
	switch path {
	case nodeStatusPath:
		grants = append(grants, perm.PermNodeAgentRead)
		denied = "无权读取节点登记状态"
	case referencesPath:
		grants = append(grants, perm.PermDeployTemplateRead)
		denied = "无权查询模板引用"
	}
	for _, grant := range grants {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: a.ID, EnvID: q.env, ScopeType: perm.ScopeEnvironment, Permission: grant})
		if err != nil {
			httpx.InternalError(w, err)
			return false
		}
		if !d.Allowed {
			httpx.Fail(w, 403, denied)
			return false
		}
	}
	return scriptScope(w, ctx, tx, q.env)
}

// Register 挂载脚本仓库的三个分页接口。模板引用也可以查询已经停用的登记。
func Register(reg func(httpx.RouteSpec, http.HandlerFunc), auth httpx.ProjectAuth, open func(context.Context, string) (*sql.DB, error)) {
	add := func(path, operation, summary string, response any) {
		spec := httpx.RouteSpec{Method: http.MethodGet, Pattern: path, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Tag: "ops", OperationID: operation, Summary: summary, Response: response}
		reg(spec, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			actor, ok := auth(w, r, perm.LevelRead)
			if !ok {
				return
			}
			ctx := r.Context()
			env := r.PathValue("environment")
			db, err := open(ctx, env)
			if err != nil {
				httpx.RespondReleaseError(w, err)
				return
			}
			if db == nil || strings.TrimSpace(env) == "" {
				httpx.InternalError(w, errors.New("当前环境脚本仓库作用域缺失"))
				return
			}
			q, ok := readQuery(w, r, actor, path)
			if !ok {
				return
			}
			tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
			if err != nil {
				httpx.InternalError(w, err)
				return
			}
			defer tx.Rollback()
			if !q.authorize(w, ctx, tx, actor, path) {
				return
			}
			var page any
			switch path {
			case scriptCandidatesPath:
				page, err = q.candidates(ctx, tx, actor)
			case nodeStatusPath:
				page, err = q.nodes(ctx, tx)
			case referencesPath:
				page, err = q.references(ctx, tx)
			}
			switch {
			case errors.Is(err, sql.ErrNoRows):
				httpx.Fail(w, 404, "脚本不存在或尚未授权")
			case errors.Is(err, errChanged):
				httpx.Fail(w, 409, "脚本登记已变化或不可用，请重新读取")
			case err != nil:
				httpx.InternalError(w, err)
			default:
				httpx.WriteJSON(w, 200, page)
			}
		})
	}
	add(scriptCandidatesPath, "listOpsScriptCandidates", "查询本环境检查脚本候选列表", ScriptCandidateListResponse{})
	add(nodeStatusPath, "listOpsScriptNodeStatus", "查看脚本在有效节点上的最后登记确认", ScriptNodeStatusPage{})
	add(referencesPath, "listOpsScriptTemplateReferences", "查询直接引用脚本的普通模板版本", ScriptTemplateReferences{})
}

// Only read registrations from the environment authorized for this request.
func scriptScope(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, envID string) bool {
	var bound bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, envID).Scan(&bound)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !bound {
		httpx.Fail(w, http.StatusNotFound, "当前环境脚本仓库不可用")
		return false
	}
	return true
}
