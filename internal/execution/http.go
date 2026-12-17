package execution

import (
	"context"
	"database/sql"
	"encoding/json"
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
			"POST /environments/{project}/executions": {
				Summary:        "创建统一执行内核运行实例（异步返回 202）",
				ResponseSchema: "ExecutionRun", SuccessStatus: "202",
			},
			"GET /environments/{project}/executions/{id}": {
				Summary:        "获取统一执行内核运行详情（含步骤 DAG、目标与尝试记录）",
				ResponseSchema: "ExecutionRun",
			},
			"POST /environments/{project}/executions/{id}/actions/{action}": {
				Summary:        "执行控制命令（cancel / retry / reconcile / confirm-succeeded / abandon）",
				ResponseSchema: "CommandResult",
			},
		},
	})
}

// RegisterRoutes mounts execution kernel HTTP routes onto mux.
// Note: GET /environments/{project}/executions and GET /environments/{project}/executions/{type}/{id}
// (including .../events SSE delegation) are served cooperatively with internal/ops/executions.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{project}/executions", Request: ExecutionCreateRequest{},
		Permission: perm.PermDeployStackExecute,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "创建统一执行内核运行实例（异步返回 202）",
	}, s.handleCreateRun)

	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/executions/step-types",
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Summary:    "列出执行内核已注册的步骤执行器能力清单",
	}, s.handleListStepTypes)

	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     http.MethodGet,
		Pattern:    "/environments/{project}/executions/{id}",
		Permission: perm.PermOpsRecordRead,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Summary:    "获取统一执行内核运行详情（含步骤 DAG、目标与尝试记录）",
	}, s.handleGetRun)

	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:  http.MethodPost,
		Pattern: "/environments/{project}/executions/{id}/actions/{action}", Request: ResolutionInput{}, RequestOptional: true,
		Permission: perm.PermDeployStackExecute,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Idempotent: true,
		Summary:    "执行控制命令（cancel / retry / reconcile / confirm-succeeded / abandon）",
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
	req, ok := decodeExecution(w, r)
	if !ok {
		return
	}
	for _, st := range req.Steps {
		if strings.TrimSpace(st.ExecutorType) == OpsCollectType || strings.TrimSpace(req.Kind) == KindOpsJob && strings.TrimSpace(st.Key) == "file-collect" {
			httpx.FailField(w, "steps", "文件收集必须从运维收集入口提交")
			return
		}
	}
	project := r.PathValue("project")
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
	run, err := s.CreateRun(r.Context(), req)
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
	s.recordAudit(r.Context(), project, actor.ID, actor.Name, req.ActorType, "execution.create", run.ID, map[string]any{
		"kind":        run.Kind,
		"name":        run.Name,
		"serviceName": run.ServiceName,
	})
	httpx.WriteJSON(w, http.StatusAccepted, run)
}

func (s *Service) handleListStepTypes(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	items := s.Registry.List()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"total": len(items),
	})
}

func (s *Service) handleGetRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	id := r.PathValue("id")
	run, err := s.GetRun(r.Context(), project, id)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "执行记录不存在", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}

func (s *Service) handleRunAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := r.PathValue("id")
	action := strings.ToLower(strings.TrimSpace(r.PathValue("action")))

	var in ResolutionInput
	if r.Body != nil && r.ContentLength != 0 {
		if !httpx.DecodeLimit(w, r, &in, 64<<10) {
			return
		}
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
			if errors.Is(err, errTerminalCancel) {
				msg = errTerminalCancel.Error()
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

// ServeEventsSSE streams append-only execution events over text/event-stream,
// supporting Last-Event-ID (or ?afterSeq=) resume after disconnect (P5-01 / P5-15).
func (s *Service) ServeEventsSSE(w http.ResponseWriter, r *http.Request, project, runID string) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	run, err := s.GetRun(r.Context(), project, runID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailCode(w, http.StatusNotFound, httpx.ErrCodeNotFound, "执行记录不存在", nil)
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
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

	sendBatch := func() (int, error) {
		events, lerr := s.ListEventsAfter(r.Context(), project, runID, lastSeq, 200)
		if lerr != nil {
			return 0, lerr
		}
		for _, ev := range events {
			if err := sse.SendEvent(strconv.FormatInt(ev.Seq, 10), ev.EventType, ev); err != nil {
				return 0, err
			}
			lastSeq = ev.Seq
		}
		return len(events), nil
	}
	if _, err := sendBatch(); err != nil {
		return
	}
	if IsTerminalStatus(run.Status) || r.URL.Query().Get("follow") == "false" {
		_ = sse.SendEvent(strconv.FormatInt(lastSeq, 10), "stream.end", map[string]any{"runId": runID, "status": run.Status})
		return
	}

	pollTicker := time.NewTicker(250 * time.Millisecond)
	defer pollTicker.Stop()
	hbTicker := time.NewTicker(15 * time.Second)
	defer hbTicker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-hbTicker.C:
			if err := sse.Heartbeat(); err != nil {
				return
			}
		case <-pollTicker.C:
			if _, err := sendBatch(); err != nil {
				return
			}
			cur, gerr := s.GetRun(r.Context(), project, runID)
			if gerr != nil {
				return
			}
			if IsTerminalStatus(cur.Status) {
				_, _ = sendBatch()
				_ = sse.SendEvent(strconv.FormatInt(lastSeq, 10), "stream.end", map[string]any{"runId": runID, "status": cur.Status})
				return
			}
		}
	}
}

// KernelListRow is a compact summary row returned for unified execution listing (internal/ops/executions).
type KernelListRow struct {
	ID          string
	EnvID       string
	Kind        string
	Name        string
	ServiceName string
	SourceRef   string
	Status      string
	Actor       string
	Summary     string
	CreatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
}

// ListKernelRows queries exec_runs for the unified execution records view (P4-09 -> P5-15).
func ListKernelRows(ctx context.Context, db *sql.DB, envID string, limit int) ([]KernelListRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('exec_runs') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, env_id, kind, name, service_name, source_ref, status, actor,
 coalesce(nullif(manual_reason,''), nullif(error_message,''), summary_json::text), created_at, started_at, finished_at
FROM exec_runs WHERE env_id=$1 ORDER BY created_at DESC, id DESC LIMIT $2`, envID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KernelListRow
	for rows.Next() {
		var r KernelListRow
		var sAt, fAt sql.NullTime
		if err := rows.Scan(&r.ID, &r.EnvID, &r.Kind, &r.Name, &r.ServiceName, &r.SourceRef, &r.Status, &r.Actor, &r.Summary, &r.CreatedAt, &sAt, &fAt); err != nil {
			return nil, err
		}
		if sAt.Valid {
			t := sAt.Time
			r.StartedAt = &t
		}
		if fAt.Valid {
			t := fAt.Time
			r.FinishedAt = &t
		}
		if r.Summary == "{}" {
			r.Summary = ""
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarshalEventJSON helper for tests or downstream emitters.
func MarshalEventJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
