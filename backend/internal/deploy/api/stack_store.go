package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// A stack takes its status from the run that carries it out, and the name of
// its run group from the group, which stays readable after it is deleted.
const (
	stackSource  = ` FROM deploy_stacks s JOIN exec_runs x ON x.id=s.execution_run_id LEFT JOIN deploy_run_groups g ON g.id=s.run_group_id `
	stackColumns = `s.seq,s.id,s.name,s.service_name,s.template_id,s.template_version,s.template_revision,s.template_name,s.source_version_id,
 s.run_group_id,s.run_group_version,COALESCE(g.name,''),s.members,s.execution_run_id,s.parameters,s.created_by,s.created_at,x.status,x.started_at`
)

func scanStack(row rowScanner) (st StackRecord, seq int64, err error) {
	var members, params []byte
	var created time.Time
	var started sql.NullTime
	if err = row.Scan(&seq, &st.ID, &st.Name, &st.ServiceName, &st.TemplateID, &st.TemplateVersion, &st.TemplateRevision, &st.TemplateName, &st.SourceVersionID,
		&st.RunGroupID, &st.RunGroupVersion, &st.RunGroupName, &members, &st.ExecutionRunID, &params, &st.CreatedBy, &created, &st.Status, &started); err != nil {
		return st, 0, err
	}
	st.CreatedAt = wireTime(created)
	if started.Valid {
		st.StartedAt = wireTime(started.Time)
	}
	if err = errors.Join(json.Unmarshal(members, &st.Members), json.Unmarshal(params, &st.Parameters)); err != nil {
		return st, 0, fmt.Errorf("读取部署堆栈 %s: %w", st.ID, err)
	}
	return st, seq, nil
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
	Items      []StackRecord `json:"items" label:"部署堆栈" required:"true"`
	NextCursor string        `json:"nextCursor,omitempty" label:"下一页游标" desc:"作为 before 传入取更早的堆栈，没有更多时省略"`
}

// handleListStacks pages by creation order (P-16). The search and the filters
// apply to the whole list, not just to one page.
func (s *Service) handleListStacks(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, "viewer")
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, before := 100, int64(0)
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > httpx.MaxPageSize {
			httpx.FailField(w, "limit", "每页条数须在 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 之间")
			return
		}
		limit = n
	}
	if raw := q.Get("before"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			httpx.FailField(w, "before", "分页游标无效")
			return
		}
		before = n
	}
	kind, status := q.Get("kind"), q.Get("status")
	if kind != "" && kind != "run-group" && kind != "template" {
		httpx.FailField(w, "kind", "来源只能是 run-group 或 template")
		return
	}
	rows, err := scope.db.QueryContext(r.Context(), `SELECT `+stackColumns+stackSource+`
 WHERE ($1::bigint=0 OR s.seq<$1)
 AND ($2='' OR strpos(lower(s.name),lower($2))>0 OR strpos(lower(s.service_name),lower($2))>0)
 AND ($3='' OR ($3='run-group')=(s.run_group_id<>''))
 AND ($4='' OR x.status=$4)
 ORDER BY s.seq DESC LIMIT $5`, before, strings.TrimSpace(q.Get("q")), kind, status, limit+1)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	page := StackPage{Items: make([]StackRecord, 0, limit)}
	var last int64
	for rows.Next() {
		st, seq, err := scanStack(rows)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		if len(page.Items) == limit {
			page.NextCursor = strconv.FormatInt(last, 10)
			break
		}
		last = seq
		page.Items = append(page.Items, st)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// stack reads the stack named in the path.
func (s *Service) stack(w http.ResponseWriter, r *http.Request, level string) (envScope, StackRecord, bool) {
	scope, ok := s.open(w, r, level)
	if !ok {
		return scope, StackRecord{}, false
	}
	st, _, err := scanStack(scope.db.QueryRowContext(r.Context(), `SELECT `+stackColumns+stackSource+` WHERE s.id=$1`, r.PathValue("id")))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		return scope, st, false
	}
	if err != nil {
		httpx.InternalError(w, err)
		return scope, st, false
	}
	return scope, st, true
}

func (s *Service) handleGetStack(w http.ResponseWriter, r *http.Request) {
	scope, st, ok := s.stack(w, r, "viewer")
	if !ok {
		return
	}
	run, err := s.ExecutionService.GetRun(r.Context(), scope.env, st.ExecutionRunID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	st.Status, st.Run = run.Status, &run
	httpx.WriteJSON(w, http.StatusOK, st)
}

func (s *Service) handleGetStackLogs(w http.ResponseWriter, r *http.Request) {
	scope, st, ok := s.stack(w, r, "viewer")
	if !ok {
		return
	}
	events, err := s.ExecutionService.ListEventsAfter(r.Context(), scope.env, st.ExecutionRunID, 0, 200)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if events == nil {
		events = []execution.Event{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"stackId": st.ID, "executionRunId": st.ExecutionRunID, "events": events})
}
