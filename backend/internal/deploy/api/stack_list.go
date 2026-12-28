package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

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
	if f.status != "" && !execution.ValidStatus(f.status) {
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
		return s.stackPage(ctx, tx, scope, f)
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

// Filter by the live execution before paging. Documents and run bindings
// still have to pass the same ownership checks as the detail view.
func (s *Service) stackPage(ctx context.Context, tx *sql.Tx, scope templateScope, f stackFilter) (StackPage, error) {
	page := StackPage{Items: make([]StackRecord, 0)}
	histories := make(map[templateKey]TemplateRecord)
	var last int64
	for {
		take := f.limit + 1 - len(page.Items)
		batch, next, more, err := stackCandidates(ctx, tx, scope, f, take)
		if err != nil {
			return StackPage{}, err
		}
		ids := make([]string, 0, len(batch))
		for i := range batch {
			if !batch[i].shared && batch[i].ExecutionRunID != "" {
				ids = append(ids, batch[i].ExecutionRunID)
			}
		}
		var runs map[string]*execution.Run
		if s.ExecutionService != nil && len(ids) > 0 {
			runs, err = s.ExecutionService.GetRunsTx(ctx, tx, scope.env, ids)
			if err != nil {
				return StackPage{}, err
			}
		}
		for i := range batch {
			c := &batch[i]
			st := &c.StackRecord
			if !c.shared {
				st.attachRun(scope.env, runs[st.ExecutionRunID])
			}
			if f.status != "" && (st.Status != f.status || st.ExecutionRunID != "" && st.Run == nil) {
				continue
			}
			if len(page.Items) == f.limit {
				page.NextCursor = strconv.FormatInt(last, 10)
				return page, nil
			}
			scope.filterStackParameters(ctx, tx, st, histories)
			page.Items = append(page.Items, *st)
			last = c.seq
		}
		if !more {
			return page, nil
		}
		// Advance past rejected documents, but publish only the last returned
		// sequence so the first valid record of the next page stays reachable.
		f.before = next
	}
}

type stackCandidate struct {
	StackRecord
	seq    int64
	shared bool
}

func stackCandidates(ctx context.Context, tx *sql.Tx, scope templateScope, f stackFilter, take int) ([]stackCandidate, int64, bool, error) {
	// Scan past runs of invalid documents even for a one-row page. Read
	// execution details only for the candidates that might fill the page.
	window := max(32, take)
	rows, err := tx.QueryContext(ctx, `SELECT d.id,d.seq,d.payload,
 EXISTS (SELECT 1 FROM deploy_stacks other WHERE other.family=d.family AND other.id<>d.id
  AND other.payload->>'executionRunId'=d.payload->>'executionRunId')
FROM deploy_stacks d
WHERE d.family='dp_stack_v1'
 AND ($1::bigint<=0 OR d.seq<$1)
 AND ($2='' OR strpos(lower(coalesce(d.payload->>'name','')),$2)>0 OR strpos(lower(coalesce(d.payload->>'serviceName','')),$2)>0)
 AND ($3='' OR ($3='run-group')=(coalesce(d.payload->>'runGroupId','')<>''))
 AND ($5='' OR CASE WHEN coalesce(d.payload->>'executionRunId','')=''
   THEN d.payload->>'status'=$5
   ELSE EXISTS (SELECT 1 FROM exec_runs r WHERE r.environment_id=$6
     AND r.id=d.payload->>'executionRunId' AND r.status=$5) END)
 ORDER BY d.seq DESC LIMIT $4`, f.before, f.needle, f.kind, window, f.status, scope.env)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	var batch []stackCandidate
	var last int64
	n := 0
	for rows.Next() {
		var id string
		var raw []byte
		var c stackCandidate
		if err := rows.Scan(&id, &c.seq, &raw, &c.shared); err != nil {
			return nil, 0, false, err
		}
		n++
		last = c.seq
		if !scope.boundRecord(id, raw, &c.StackRecord) {
			continue
		}
		c.ID = id
		c.Run = nil
		batch = append(batch, c)
		if len(batch) == take {
			break
		}
	}
	return batch, last, len(batch) == take || n == window, rows.Err()
}
