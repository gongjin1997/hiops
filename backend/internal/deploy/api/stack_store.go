package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/iam/perm"
	"net/http"
	"time"

	"hiops/internal/deploy/binding"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// 归属不匹配时仍保留堆栈，隐藏执行编号、状态和执行相关操作。
const (
	stackUnavailable = "unavailable"
	stackRunSource   = ` FROM deploy_stacks d LEFT JOIN exec_runs r ON ` + binding.RunJoin
	stackSource      = stackRunSource + ` LEFT JOIN deploy_run_groups g ON g.environment_id=d.environment_id AND g.id=d.run_group_id `
)

// 记录保留原始修订，只有实例当前绑定的执行可以重试。
const foundationState = `CASE WHEN EXISTS(SELECT FROM deploy_foundations f WHERE f.environment_id=d.environment_id AND f.template_id=d.template_id)
 THEN CASE WHEN EXISTS(SELECT FROM deploy_foundation_instances a WHERE a.environment_id=d.environment_id AND a.stack_id=d.id AND a.archived_at IS NULL)
 THEN 'current' ELSE 'history' END ELSE '' END`

var stackColumns = `d.id,d.name,d.service_name,d.template_id,d.template_version,d.template_revision,d.template_name,
 d.run_group_id,d.run_group_version,COALESCE(g.name,''),` + store.PersonName("d.created_by") + `,d.created_at,coalesce(r.id,''),coalesce(r.status,'unavailable'),r.started_at,` + foundationState

func (st *StackInfo) scan(row rowScanner, extra ...any) error {
	var created time.Time
	var started sql.NullTime
	if err := row.Scan(append([]any{&st.ID, &st.Name, &st.ServiceName, &st.TemplateID, &st.TemplateVersion, &st.TemplateRevision, &st.TemplateName,
		&st.RunGroupID, &st.RunGroupVersion, &st.RunGroupName, &st.CreatedBy, &created, &st.ExecutionRunID, &st.Status, &started, &st.FoundationState}, extra...)...); err != nil {
		return err
	}
	st.CreatedAt = wireTime(created)
	if started.Valid {
		st.StartedAt = wireTime(started.Time)
	}
	return nil
}

func insertStack(ctx context.Context, tx *sql.Tx, env string, st *StackRecord) error {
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
	now := time.Now().UTC()
	st.CreatedAt = wireTime(now)
	_, err = exactWriter{tx}.ExecContext(ctx, `INSERT INTO deploy_stacks
 (environment_id,id,name,service_name,template_id,template_version,template_revision,template_name,run_group_id,run_group_version,
  members,execution_run_id,parameters,created_by,created_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`, env,
		st.ID, st.Name, st.ServiceName, st.TemplateID, st.TemplateVersion, st.TemplateRevision, st.TemplateName, st.RunGroupID, st.RunGroupVersion,
		string(members), st.ExecutionRunID, string(params), st.CreatedBy, now)
	return err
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
	err := st.scan(scope.db.QueryRowContext(r.Context(), `SELECT `+stackColumns+`,d.members,d.parameters`+stackSource+` WHERE d.environment_id=$1 AND d.id=$2`, scope.env, r.PathValue("id")), &members, &params)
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
	st.ConfigChanges = run.ConfigChanges()
	st.Run, st.Status, st.CanRetry = &run, run.Status, st.FoundationState != "history" && run.CanRetry()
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
	err := scope.db.QueryRowContext(ctx, `SELECT coalesce(r.id,'')`+stackRunSource+` WHERE d.environment_id=$1 AND d.id=$2`, scope.env, page.StackID).Scan(&page.ExecutionRunID)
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
