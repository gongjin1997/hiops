package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/iam/perm"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/deploy/stack"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// 归属不匹配时仍保留堆栈，隐藏执行编号、状态和执行相关操作。
const (
	stackUnavailable = "unavailable"
	stackRunSource   = ` FROM deploy_stacks d LEFT JOIN exec_runs r ON ` + stack.RunJoin + ` AND r.environment_id=$1`
	stackSource      = stackRunSource + ` LEFT JOIN deploy_run_groups g ON g.id=d.run_group_id `
	stackColumns     = `d.id,d.name,d.service_name,d.template_id,d.template_version,d.template_revision,d.template_name,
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
	pg, ok := httpx.ReadCursorParams(w, r, "before", 100, httpx.MaxPageSize, "q", "kind", "status")
	if !ok {
		return stackFilter{}, false
	}
	f := stackFilter{needle: strings.ToLower(pg.Query), limit: pg.Limit, kind: pg.Values.Get("kind"), status: pg.Values.Get("status")}
	if pg.Cursor != "" {
		var err error
		f.before, err = strconv.ParseInt(pg.Cursor, 10, 64)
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

// Details, commands and logs require the same execution binding.
func stackRunOK(w http.ResponseWriter, r *http.Request, runID string, err error) bool {
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		return false
	}
	if err != nil {
		httpx.ReadError(w, r, err)
		return false
	}
	if runID == "" {
		httpx.Fail(w, http.StatusConflict, "无法核对堆栈关联的执行记录")
		return false
	}
	return true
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
	if !stackRunOK(w, r, st.ExecutionRunID, err) {
		return scope, StackRecord{}, false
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
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	page := StackLogs{StackID: r.PathValue("id")}
	ctx := r.Context()
	err := scope.db.QueryRowContext(ctx, `SELECT coalesce(r.id,'')`+stackRunSource+` WHERE d.id=$2`, scope.env, page.StackID).Scan(&page.ExecutionRunID)
	if !stackRunOK(w, r, page.ExecutionRunID, err) {
		return
	}
	page.Events, err = s.ExecutionService.ListRecentEvents(ctx, scope.env, page.ExecutionRunID, 200)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}
