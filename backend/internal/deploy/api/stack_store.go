package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/iam/perm"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/deploy/stack"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// 归属不匹配时仍保留堆栈，隐藏执行编号、状态和执行相关操作。
const (
	stackUnavailable = "unavailable"
	stackSource      = ` FROM deploy_stacks d LEFT JOIN exec_runs r ON ` + stack.RunJoin + ` AND r.environment_id=$1
 LEFT JOIN deploy_run_groups g ON g.id=d.run_group_id `
	stackColumns = `d.id,d.name,d.service_name,d.template_id,d.template_version,d.template_revision,d.template_name,
 d.run_group_id,d.run_group_version,COALESCE(g.name,''),d.created_by,d.created_at,coalesce(r.id,''),coalesce(r.status,'unavailable'),r.started_at`
)

func (st *StackInfo) scan(row rowScanner, extra ...any) error {
	var created time.Time
	var started sql.NullTime
	if err := row.Scan(append([]any{&st.ID, &st.Name, &st.ServiceName, &st.TemplateID, &st.TemplateVersion, &st.TemplateRevision, &st.TemplateName,
		&st.RunGroupID, &st.RunGroupVersion, &st.RunGroupName, &st.CreatedBy, &created, &st.ExecutionRunID, &st.Status, &started}, extra...)...); err != nil {
		return err
	}
	st.CreatedAt = wireTime(created)
	if started.Valid {
		st.StartedAt = wireTime(started.Time)
	}
	return nil
}

func insertStack(ctx context.Context, tx *sql.Tx, st *StackRecord, versionSQL map[string]boundVersionSQL) error {
	if st.Members == nil {
		st.Members = []StackMember{}
	}
	if st.Parameters == nil {
		st.Parameters = map[string]string{}
	}
	members, err := json.Marshal(st.Members)
	if err != nil {
		return err
	}
	params, err := json.Marshal(st.Parameters)
	if err != nil {
		return err
	}
	bound, err := json.Marshal(versionSQL)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	st.CreatedAt = wireTime(now)
	_, err = exactWriter{tx}.ExecContext(ctx, `INSERT INTO deploy_stacks
 (id,name,service_name,template_id,template_version,template_revision,template_name,source_version_id,run_group_id,run_group_version,
  members,execution_run_id,parameters,version_sql,created_by,created_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
		st.ID, st.Name, st.ServiceName, st.TemplateID, st.TemplateVersion, st.TemplateRevision, st.TemplateName, st.SourceVersionID, st.RunGroupID, st.RunGroupVersion,
		string(members), st.ExecutionRunID, string(params), string(bound), st.CreatedBy, now)
	return err
}

// StackPage is one page of deploy stacks, newest first.
type StackPage struct {
	Items      []StackListItem `json:"items" label:"部署堆栈" required:"true"`
	NextCursor string          `json:"nextCursor,omitempty" label:"下一页游标" desc:"作为 before 传入取更早的堆栈，没有更多时省略"`
}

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

// handleListStacks pages by creation order (P-16). The search and the filters
// apply to the whole list, not just to one page.
func (s *Service) handleListStacks(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	f, ok := readStackFilter(w, r)
	if !ok {
		return
	}
	const retryable = `('failed','cancelled','manual_intervention','succeeded_with_warnings')`
	rows, err := scope.db.QueryContext(r.Context(), `SELECT `+stackColumns+`,d.seq,jsonb_array_length(d.members),
 CASE WHEN r.status IN `+retryable+`
 THEN EXISTS(SELECT FROM exec_steps x WHERE x.run_id=r.id AND x.status IN `+retryable+`)
 AND NOT EXISTS(SELECT FROM exec_targets x WHERE x.run_id=r.id AND x.status IN ('unconfirmed','manual_intervention'))
 ELSE false END`+stackSource+`
 WHERE ($2::bigint=0 OR d.seq<$2)
 AND ($3='' OR strpos(lower(d.name),$3)>0 OR strpos(lower(d.service_name),$3)>0)
 AND ($4='' OR ($4='run-group')=(d.run_group_id<>''))
 AND ($5='' OR coalesce(r.status,'unavailable')=$5)
 ORDER BY d.seq DESC LIMIT $6`, scope.env, f.before, f.needle, f.kind, f.status, f.limit+1)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer rows.Close()
	page := StackPage{Items: make([]StackListItem, 0, f.limit)}
	var last int64
	for rows.Next() {
		if len(page.Items) == f.limit {
			page.NextCursor = strconv.FormatInt(last, 10)
			break
		}
		var st StackListItem
		if err := st.scan(rows, &last, &st.MemberCount, &st.CanRetry); err != nil {
			httpx.ReadError(w, r, err)
			return
		}
		page.Items = append(page.Items, st)
	}
	if err := rows.Err(); err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// stack reads the stack named in the path.
func (s *Service) stack(w http.ResponseWriter, r *http.Request, level perm.Level) (envScope, StackRecord, bool) {
	scope, ok := s.open(w, r, level)
	if !ok {
		return scope, StackRecord{}, false
	}
	var st StackRecord
	var members, params []byte
	err := st.scan(scope.db.QueryRowContext(r.Context(), `SELECT `+stackColumns+`,d.source_version_id,d.members,d.parameters`+stackSource+` WHERE d.id=$2`, scope.env, r.PathValue("id")), &st.SourceVersionID, &members, &params)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		return scope, st, false
	}
	if err != nil {
		httpx.ReadError(w, r, err)
		return scope, st, false
	}
	if st.ExecutionRunID == "" {
		httpx.Fail(w, http.StatusConflict, "无法核对堆栈关联的执行记录")
		return scope, st, false
	}
	if err := errors.Join(json.Unmarshal(members, &st.Members), json.Unmarshal(params, &st.Parameters)); err != nil {
		httpx.ReadError(w, r, err)
		return scope, StackRecord{}, false
	}
	return scope, st, true
}

func (s *Service) attachRun(st *StackRecord, run execution.Run) {
	st.ResolutionOptions = s.ExecutionService.AvailableResolutions(run)
	st.Run, st.Status, st.CanRetry = &run, run.Status, run.CanRetry()
}

func (s *Service) handleGetStack(w http.ResponseWriter, r *http.Request) {
	scope, st, ok := s.stack(w, r, perm.LevelRead)
	if !ok {
		return
	}
	run, err := s.ExecutionService.GetRun(r.Context(), scope.env, st.ExecutionRunID)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	s.attachRun(&st, run)
	httpx.WriteJSON(w, http.StatusOK, st)
}

func (s *Service) handleGetStackLogs(w http.ResponseWriter, r *http.Request) {
	scope, st, ok := s.stack(w, r, perm.LevelRead)
	if !ok {
		return
	}
	events, err := s.ExecutionService.ListRecentEvents(r.Context(), scope.env, st.ExecutionRunID, 200)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	if events == nil {
		events = []execution.Event{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"stackId": st.ID, "executionRunId": st.ExecutionRunID, "events": events})
}
