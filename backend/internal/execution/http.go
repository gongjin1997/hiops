package execution

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "execution",
		Schemas: map[string]any{
			"ExecutionRun": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":           map[string]any{"type": "string"},
					"envId":        map[string]any{"type": "string"},
					"kind":         map[string]any{"type": "string"},
					"name":         map[string]any{"type": "string"},
					"serviceName":  map[string]any{"type": "string"},
					"sourceRef":    map[string]any{"type": "string"},
					"actor":        map[string]any{"type": "string"},
					"actorType":    map[string]any{"type": "string"},
					"status":       map[string]any{"type": "string", "enum": []string{StatusPending, StatusRunning, StatusSucceeded, StatusSucceededWithWarnings, StatusFailed, StatusUnconfirmed, StatusManualIntervention, StatusSkipped, StatusCancelled}},
					"errorMessage": map[string]any{"type": "string"},
					"manualReason": map[string]any{"type": "string"},
					"createdAt":    map[string]any{"type": "string", "format": "date-time"},
					"startedAt":    map[string]any{"type": "string", "format": "date-time"},
					"finishedAt":   map[string]any{"type": "string", "format": "date-time"},
				},
				"required": []string{"id", "envId", "kind", "status", "createdAt"},
			},
			"ExecutorDescriptor": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":         map[string]any{"type": "string"},
					"displayName":  map[string]any{"type": "string"},
					"category":     map[string]any{"type": "string"},
					"targetsHosts": map[string]any{"type": "boolean"},
					"description":  map[string]any{"type": "string"},
				},
				"required": []string{"type", "displayName", "category", "targetsHosts"},
			},
		},
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{environment}/executions": {
				Summary:        "创建统一执行内核运行实例（异步返回 202）",
				ResponseSchema: "ExecutionRun", SuccessStatus: "202",
			},
			"GET /environments/{environment}/executions/{id}": {
				Summary:        "获取统一执行内核运行详情（含步骤 DAG、目标与尝试记录）",
				ResponseSchema: "ExecutionRun",
			},
			"POST /environments/{environment}/executions/{id}/actions/{action}": {
				Summary:        "执行控制命令（cancel / retry / reconcile / confirm-succeeded / abandon）",
				ResponseSchema: "CommandResult",
			},
		},
	})
}

// RegisterRoutes mounts execution kernel HTTP routes onto mux.
// Note: GET /environments/{environment}/executions and GET /environments/{environment}/executions/{type}/{id}
// (including .../events SSE delegation) are served cooperatively with internal/ops/executions.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{environment}/executions", Request: ExecutionCreateRequest{},
		Permission: perm.PermDeployStackExecute,
		Scope:      httpx.ScopeEnvironment,
		Idempotent: true,
		Summary:    "创建统一执行内核运行实例（异步返回 202）",
	}, s.handleCreateRun)

	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{environment}/executions/{id}",
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		Summary:    "获取统一执行内核运行详情（含步骤 DAG、目标与尝试记录）",
	}, s.handleGetRun)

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
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	req, confirmEnvironment, ok := decodeExecution(w, r)
	if !ok {
		return
	}
	for _, st := range req.Steps {
		if strings.TrimSpace(st.ExecutorType) == OpsCollectType || strings.TrimSpace(req.Kind) == KindOpsJob && strings.TrimSpace(st.Key) == "file-collect" {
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

func (s *Service) handleGetRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("environment")
	id := r.PathValue("id")
	run, err := s.GetRun(r.Context(), project, id)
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

// ReadActionInput decodes both execution and stack commands. Only an
// omitted selector may mean "all". A null, duplicate or misspelled
// selector must never expand the scope of a command. Direct execution
// actions take an environment name only for retry. Stack commands keep
// their existing request shape for older clients.
func ReadActionInput(w http.ResponseWriter, r *http.Request, action string, stack bool) (ResolutionInput, bool) {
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
	case "retry", "resume":
		allowed = append(allowed, "stepId")
		in.StepID = obj.Label("stepId", "步骤编号", obj.Has("stepId"))
	}
	if stack || action == "retry" {
		allowed = append(allowed, "confirmEnvironment")
		in.ConfirmEnvironment = obj.Label("confirmEnvironment", "生产环境确认名称", false)
	}
	in.Rationale = obj.Label("rationale", "处理依据", false)
	obj.Only(allowed...)
	return in, obj.OK(w)
}

func (s *Service) handleRunAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("environment")
	id := r.PathValue("id")
	action := strings.ToLower(strings.TrimSpace(r.PathValue("action")))

	in, ok := ReadActionInput(w, r, action, false)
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

	var (
		updated Run
		err     error
	)
	switch action {
	case "cancel":
		updated, err = s.CancelRun(r.Context(), project, id, in)
	case "retry":
		if err := httpx.RequireProductionConfirm(r.Context(), s.DB, project, in.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		updated, err = s.RetryRun(r.Context(), project, id, in)
	case "reconcile":
		updated, err = s.ReconcileTarget(r.Context(), project, id, in)
	case "confirm-succeeded":
		updated, err = s.ConfirmSucceeded(r.Context(), project, id, in)
	case "abandon":
		updated, err = s.AbandonTarget(r.Context(), project, id, in)
	default:
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "不支持的执行命令: "+action, nil)
		return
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

// ServeEventsSSE streams append-only execution events over text/event-stream,
// supporting Last-Event-ID (or ?afterSeq=) resume after disconnect (P5-01 / P5-15).
func (s *Service) ServeEventsSSE(w http.ResponseWriter, r *http.Request, project, runID string) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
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
	lastSeq, _ := httpx.LastEventSeq(r)
	if raw := strings.TrimSpace(r.URL.Query().Get("afterSeq")); raw != "" && lastSeq == 0 {
		if parsed, perr := strconv.ParseInt(raw, 10, 64); perr == nil && parsed > 0 {
			lastSeq = parsed
		}
	}

	pages := httpx.EventPages[Event]{
		Read: func(ctx context.Context, after int64) ([]Event, error) {
			return s.ListEventsAfter(ctx, project, runID, after, 200)
		},
		Fields: func(ev *Event) (int64, string) { return ev.Seq, ev.EventType },
	}
	follow := r.URL.Query().Get("follow") != "false"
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
