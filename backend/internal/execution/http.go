package execution

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/deploy/binding"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "execution",
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{environment}/executions": {
				Summary:       "创建统一执行内核运行实例（异步返回 202）",
				SuccessStatus: "202",
			},
			"GET /environments/{environment}/executions/{id}/events": {
				QueryParameters: []map[string]any{
					openapi.StringParameter("header", "Last-Event-ID", "事件流续读编号", false),
					openapi.StringParameter("query", "after", "上次收到的事件编号，Last-Event-ID 优先", false),
					openapi.StringParameter("query", "follow", "为 false 时读取现有事件后关闭连接", false),
				},
			},
			"POST /environments/{environment}/executions/{id}/actions/{action}": {
				Summary:        "执行控制命令（cancel / retry / reconcile / confirm-succeeded / abandon）",
				ResponseSchema: "CommandResult",
			},
		},
	})
}

// RegisterRoutes mounts execution kernel HTTP routes onto mux.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{environment}/executions", Request: ExecutionCreateRequest{}, Response: Run{},
		Permission: perm.PermDeployStackExecute,
		Scope:      httpx.ScopeEnvironment,
		Idempotent: true,
		Summary:    "创建统一执行内核运行实例（异步返回 202）",
	}, s.handleCreateRun)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodGet,
		Pattern: "/environments/{environment}/executions/{id}", Response: Run{},
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		Summary:    "获取统一执行内核运行详情（含步骤 DAG、目标与尝试记录）",
	}, s.handleGetRun)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: "/environments/{environment}/executions/{id}/events", StreamSSE: true,
		Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Summary: "订阅执行事件",
	}, s.streamEvents)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{environment}/executions/{id}/actions/{action}", Request: ResolutionInput{}, RequestOptional: true,
		DuringMaintenance: []string{"cancel", "reconcile", "confirm-succeeded", "abandon"},
		Permission:        perm.PermDeployStackExecute,
		Scope:             httpx.ScopeEnvironment,
		Idempotent:        true,
		Summary:           "执行控制命令（cancel / retry / reconcile / confirm-succeeded / abandon）",
	}, s.handleRunAction)
}

// Only input checks and a typed target conflict may supply public text.
// Do not format a driver error or an outer wrapper at the HTTP boundary.
type runRejection struct{ error }

func (r runRejection) Unwrap() error { return r.error }

// AdmissionMessage keeps the existing HTTP status chosen by each caller.
// The same kernel admission serves deployments and operations.
func AdmissionMessage(err error) string {
	if conflict, ok := errors.AsType[TargetLockConflict](err); ok {
		return conflict.Error()
	}
	if errors.Is(err, ErrTargetLocked) {
		return ErrTargetLocked.Error()
	}
	if reason, ok := errors.AsType[runRejection](err); ok {
		return reason.Error()
	}
	return "执行请求未能确认，请先核对执行记录"
}

func (s *Service) handleCreateRun(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	req, confirmEnvironment, ok := decodeExecution(w, r)
	if !ok {
		return
	}
	if owner := runOwner(strings.TrimSpace(req.Kind), req.SourceRef); owner != nil {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeValidationFailed, owner.message(), nil)
		return
	}
	for _, st := range req.Steps {
		switch strings.TrimSpace(st.ExecutorType) {
		case "sqlTool":
			httpx.FailField(w, "steps", "数据库脚本请从部署模板或交付工程提交")
			return
		case OpsCollectType:
			httpx.FailField(w, "steps", "文件收集必须从运维收集入口提交")
			return
		}
	}
	project := r.PathValue("environment")
	if err := httpx.RequireProductionConfirm(r.Context(), s.DB, project, confirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	req.EnvID = project
	req.Actor = actor.ID
	if st := store.SubjectTypeFromContext(r.Context()); st != "" {
		req.ActorType = st
	} else {
		req.ActorType = "user"
	}
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = strings.TrimSpace(r.Header.Get(httpx.IdempotencyKeyHeader))
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	run, err := s.CreateRunTx(ctx, tx, req)
	if err != nil {
		if errors.Is(err, ErrTargetLocked) {
			httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, AdmissionMessage(err), nil)
			return
		}
		if reason, ok := errors.AsType[runRejection](err); ok {
			if fields, ok := reason.error.(*httpx.FieldErrors); ok && fields.Any() {
				httpx.FailFields(w, fields.List())
				return
			}
		}
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeValidationFailed, AdmissionMessage(err), nil)
		return
	}
	in := ResolutionInput{ActorID: actor.ID, ActorName: actor.Name, ActorType: req.ActorType}
	if err := in.commitAction(ctx, tx, run, "execution.create", map[string]any{
		"kind": run.Kind, "name": run.Name, "serviceName": run.ServiceName,
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, run)
}

// 归属在受理时确定。历史执行即使已经被新尝试替代，也不能改由通用接口操作。
func runOwner(kind, ref string) *RunOwner {
	switch kind {
	case KindTemplate:
		if ref != "" {
			return &RunOwner{Kind: "stack"}
		}
	case KindDeliveryPlan, KindDeliveryVerify:
		return &RunOwner{Kind: "project", ID: ref}
	}
	return nil
}

func (o RunOwner) message() string {
	if o.Kind == "stack" {
		return "请从部署堆栈操作，系统会核对模板和配置"
	}
	return "请从交付工程操作，系统会核对当前计划和执行回执"
}

func (s *Service) handleGetRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	project := r.PathValue("environment")
	id := r.PathValue("id")
	ctx := r.Context()
	var run Run
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		run, err = s.GetRunTx(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if err = tx.QueryRowContext(ctx, `SELECT `+store.PersonName("$1::text"), run.Actor).Scan(&run.ActorName); err != nil {
			return err
		}
		run.Owner = runOwner(run.Kind, run.SourceRef)
		if run.Owner == nil || run.Owner.Kind != "stack" {
			return nil
		}
		ids, err := binding.StackIDs(ctx, tx, project, []string{id})
		run.Owner.ID = ids[id]
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "执行记录不存在", nil)
		return
	}
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}

// ReadActionInput 为执行和堆栈读取同一份命令。只有省略选择条件才表示全部。
// 只有重试才接受生产环境名称，避免把错误参数当作已确认的操作。
func (s *Service) ReadActionInput(w http.ResponseWriter, r *http.Request, action string) (ResolutionInput, bool) {
	obj, ok := httpx.ReadJSONObject(w, r, 64<<10, true)
	if !ok {
		return ResolutionInput{}, false
	}
	allowed := []string{"rationale"}
	var in ResolutionInput
	switch action {
	case "reconcile", "confirm-succeeded", "abandon":
		allowed = append(allowed, "targetId")
		in.TargetID = obj.Label("targetId", "目标编号", obj.Has("targetId"))
		fallthrough
	case "retry":
		allowed = append(allowed, "stepId")
		in.StepID = obj.Label("stepId", "步骤编号", obj.Has("stepId"))
	case "cancel":
	default:
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "不支持的执行命令", nil)
		return in, false
	}
	if action == "retry" {
		allowed = append(allowed, "confirmEnvironment")
		in.ConfirmEnvironment = obj.Label("confirmEnvironment", "生产环境确认名称", false)
	}
	in.Rationale = obj.Label("rationale", "处理依据", false)
	obj.Only(allowed...)
	if !obj.OK(w) {
		return in, false
	}
	if action == "retry" {
		if err := httpx.RequireProductionConfirm(r.Context(), s.DB, r.PathValue("environment"), in.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return in, false
		}
	}
	return in, true
}

// ResolveRun 共用终止和回执处理。重试需由原任务复查目标、步骤或配置后调用 RetryObservedRun。
func (s *Service) ResolveRun(ctx context.Context, env, id, action string, in ResolutionInput) (Run, error) {
	switch action {
	case "cancel":
		return s.CancelRun(ctx, env, id, in)
	case "reconcile":
		return s.ReconcileTarget(ctx, env, id, in)
	case "confirm-succeeded":
		return s.ConfirmSucceeded(ctx, env, id, in)
	case "abandon":
		return s.AbandonTarget(ctx, env, id, in)
	}
	return Run{}, errors.New("不支持的执行命令")
}

func (s *Service) handleRunAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	project := r.PathValue("environment")
	id := r.PathValue("id")
	action := strings.ToLower(strings.TrimSpace(r.PathValue("action")))

	in, ok := s.ReadActionInput(w, r, action)
	if !ok {
		return
	}
	in.ActorID = actor.ID
	in.ActorName = actor.Name
	if st := store.SubjectTypeFromContext(r.Context()); st != "" {
		in.ActorType = st
	} else {
		in.ActorType = "user"
	}

	ctx := r.Context()
	read := s.GetRunHeader
	if action == "retry" {
		read = s.GetRunProgress
	}
	current, err := read(ctx, project, id)
	var updated Run
	if err == nil {
		if owner := runOwner(current.Kind, current.SourceRef); owner != nil {
			httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeGateUnsatisfied, owner.message(), nil)
			return
		}
		if action == "retry" {
			updated, err = s.RetryObservedRun(ctx, current, in)
		} else {
			updated, err = s.ResolveRun(ctx, project, id, action, in)
		}
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "执行记录不存在", nil)
			return
		}
		if errors.Is(err, ErrTargetLocked) {
			httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeConflict, AdmissionMessage(err), nil)
			return
		}
		if action == "cancel" {
			msg := "取消执行未能确认，请核对执行记录"
			if errors.Is(err, ErrTerminalCancel) {
				msg = ErrTerminalCancel.Error()
			}
			httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeGateUnsatisfied, msg, nil)
			return
		}
		httpx.FailCode(w, http.StatusConflict, httpx.ErrCodeGateUnsatisfied, httpx.PublicMessage(w, err, "执行操作未完成，请先核对当前状态"), nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.CommandResult{
		Action:     action,
		ResourceID: updated.ID,
		Status:     updated.Status,
		Message:    "命令已生效",
		Details: map[string]any{
			"run": updated,
		},
	})
}

// The status and last visible event must come from the same statement.
// Idle streams inspect one indexed position, never the full attempt history.
func (s *Service) runEventPosition(ctx context.Context, envID, runID string) (string, int64, error) {
	var status string
	var last int64
	err := s.DB.QueryRowContext(ctx, `SELECT r.status, coalesce((
 SELECT seq FROM exec_events WHERE run_id=r.id AND environment_id=r.environment_id ORDER BY seq DESC LIMIT 1
 ),0) FROM exec_runs r WHERE r.environment_id=$1 AND r.id=$2`, envID, runID).Scan(&status, &last)
	return status, last, err
}

// streamEvents streams append-only execution events over text/event-stream,
// supporting Last-Event-ID (or ?after=) resume after disconnect (P5-01 / P5-15).
func (s *Service) streamEvents(w http.ResponseWriter, r *http.Request) {
	project, runID := r.PathValue("environment"), r.PathValue("id")
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	lastSeq, follow, ok := httpx.ReadEventQuery(w, r, "follow")
	if !ok {
		return
	}
	ctx := r.Context()
	status, through, err := s.runEventPosition(ctx, project, runID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "执行记录不存在", nil)
		return
	}
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}

	sse, err := httpx.NewSSEWriter(w)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	pages := httpx.EventPages[Event]{
		Read: func(ctx context.Context, after int64) ([]Event, error) {
			return s.ListEventsAfter(ctx, project, runID, after, 200)
		},
		Fields: func(ev *Event) (int64, string) { return ev.Seq, ev.EventType },
	}
	pollTicker := time.NewTicker(250 * time.Millisecond)
	defer pollTicker.Stop()
	hbTicker := time.NewTicker(15 * time.Second)
	defer hbTicker.Stop()
	for {
		lastSeq, err = pages.SendThrough(ctx, sse, lastSeq, through)
		if err != nil {
			return
		}
		if IsTerminalStatus(status) || !follow {
			_ = sse.SendEvent(strconv.FormatInt(lastSeq, 10), "stream.end", map[string]any{"runId": runID, "status": status})
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-hbTicker.C:
			if err := sse.Heartbeat(); err != nil {
				return
			}
		case <-pollTicker.C:
			status, through, err = s.runEventPosition(ctx, project, runID)
			if err != nil {
				return
			}
		}
	}
}
