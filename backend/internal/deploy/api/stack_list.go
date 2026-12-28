package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/deploy/stack"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

type stackFilter struct {
	before               int64
	limit                int
	needle, kind, status string
}

func readStackFilter(w http.ResponseWriter, r *http.Request) (stackFilter, bool) {
	fail := func(field string) (stackFilter, bool) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "堆栈查询参数无效", map[string]any{"field": field})
		return stackFilter{}, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return fail("query")
	}
	for k, v := range q {
		switch k {
		case "kind", "status", "q", "before", "limit":
		default:
			return fail("query")
		}
		if len(v) != 1 {
			return fail(k)
		}
	}
	pg, ok := httpx.ReadCursorParams(w, r, 100, httpx.MaxPageSize)
	if !ok {
		return stackFilter{}, false
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		return fail("q")
	}
	f := stackFilter{needle: strings.ToLower(pg.Query), limit: pg.Limit, kind: q.Get("kind"), status: q.Get("status")}
	if pg.Before != "" {
		f.before, err = strconv.ParseInt(pg.Before, 10, 64)
		if err != nil || f.before < 1 {
			return fail("before")
		}
	}
	if f.kind != "" && f.kind != "run-group" && f.kind != "template" {
		return fail("kind")
	}
	if f.status != "" && f.status != stackUnavailable && !execution.ValidStatus(f.status) {
		return fail("status")
	}
	return f, true
}

func (s *Service) handleListStacks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	f, ok := readStackFilter(w, r)
	if !ok {
		return
	}
	readStackSnapshot(s, w, r, func(ctx context.Context, tx *sql.Tx, scope templateScope) (StackPage, error) {
		return stackPage(ctx, tx, scope, f)
	})
}

// 分批读取时，同一响应内的堆栈绑定和执行状态必须属于同一快照。
func readStackSnapshot[T any](s *Service, w http.ResponseWriter, r *http.Request, read func(context.Context, *sql.Tx, templateScope) (T, error)) {
	env := r.PathValue("environment")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	page, err := read(r.Context(), tx, templateScope{env, app})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// 列表只读展示字段与重试条件。重试前仍由执行内核重新核对当前步骤、目标和权限。
func stackPage(ctx context.Context, tx *sql.Tx, scope templateScope, f stackFilter) (StackPage, error) {
	const retryable = `('failed','cancelled','manual_intervention','succeeded_with_warnings')`
	rows, err := tx.QueryContext(ctx, stackSelect+`,d.seq,coalesce(r.status,'unavailable'),
 CASE WHEN r.status IN `+retryable+`
 THEN EXISTS(SELECT FROM exec_steps x WHERE x.run_id=r.id AND x.status IN `+retryable+`)
 AND NOT EXISTS(SELECT FROM exec_targets x WHERE x.run_id=r.id AND x.status IN ('unconfirmed','manual_intervention'))
 ELSE false END
 FROM deploy_stacks d LEFT JOIN exec_runs r ON `+stack.RunJoin+` AND r.environment_id=$6
 WHERE d.app_id=$1
 AND ($2::bigint<=0 OR d.seq<$2)
 AND ($3='' OR strpos(lower(d.name),$3)>0 OR strpos(lower(d.service_name),$3)>0)
 AND ($4='' OR ($4='run-group')=(d.binding ? 'runGroupId'))
 AND ($5='' OR coalesce(r.status,'unavailable')=$5)
 ORDER BY d.seq DESC LIMIT $7`, scope.app, f.before, f.needle, f.kind, f.status, scope.env, f.limit+1)
	if err != nil {
		return StackPage{}, err
	}
	defer rows.Close()
	page := StackPage{Items: make([]StackListItem, 0, f.limit)}
	var seq int64
	for rows.Next() {
		if len(page.Items) == f.limit {
			page.NextCursor = strconv.FormatInt(seq, 10)
			break
		}
		var item StackListItem
		if err := item.scan(rows, &seq, &item.Status, &item.CanRetry); err != nil {
			return StackPage{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}
