package api

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

func requestID(w http.ResponseWriter, r *http.Request) string {
	src := w.Header()
	if src.Get(httpx.RequestIDHeader) == "" && r != nil {
		src = r.Header
	}
	return httpx.SetRequestID(w.Header(), src)
}

// stackActionPublicMessage extracts only typed, sentinel, or known unwrapped
// business rejections from CancelRun/RetryRun. Database, driver, or wrapped
// internal errors are never forwarded.
func stackActionPublicMessage(action string, err error) (string, bool) {
	var conflict execution.TargetLockConflict
	if errors.As(err, &conflict) {
		return conflict.Error(), true
	}
	if errors.Is(err, execution.ErrTargetLocked) {
		return execution.ErrTargetLocked.Error(), true
	}
	if errors.Is(err, execution.ErrAPICallUnknown) {
		return execution.ErrAPICallUnknown.Error(), true
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "当前环境的堆栈执行记录不存在", true
	}
	if errors.Unwrap(err) != nil {
		return "", false
	}
	msg := err.Error()
	if action == "cancel" {
		if msg == "执行已处于终态，不能取消" {
			return msg, true
		}
		return "", false
	}
	switch msg {
	case "文件收集请重新选择目标并确认授权后新建作业",
		"执行尚在运行中，不能重复重试",
		"接口请求已有发送记录，不能重发，请先核对上游结果",
		"请核对主机操作原回执，不能重复执行",
		"接口调用的原授权、规则或能力已变化，请重新核对",
		"没有可重试的失败步骤":
		return msg, true
	}
	if strings.HasPrefix(msg, "目标 ") && strings.HasSuffix(msg, " 处于待核对状态，先对待核对项做核对、确认成功或放弃") {
		return "存在处于待核对状态的目标，请先核对、确认成功或放弃", true
	}
	if strings.HasPrefix(msg, "目标 ") && strings.HasSuffix(msg, "仍在运行中，拒绝重复重试") {
		return "目标上一次关联作业仍在运行中，拒绝重复重试", true
	}
	return "", false
}

func writeStackActionError(w http.ResponseWriter, r *http.Request, action string, err error) {
	if fe, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fe.List())
		return
	}
	var re *httpx.ReleaseError
	if errors.As(err, &re) {
		httpx.RespondReleaseError(w, re)
		return
	}
	if msg, ok := stackActionPublicMessage(action, err); ok {
		httpx.Fail(w, http.StatusConflict, msg)
		return
	}
	reqID := requestID(w, r)
	log.Printf("request failed id=%s: deploy stack action=%s (type=%T)", reqID, action, err)
	if action == "cancel" {
		httpx.Fail(w, http.StatusConflict, "取消部署堆栈执行未能确认，请核对执行记录")
		return
	}
	httpx.Fail(w, http.StatusConflict, "重试部署堆栈执行未能确认，请核对执行记录")
}

// retryAllowed checks a retry like a new deployment: the environment is
// confirmed, the step types are still available and the targets still exist.
func (s *Service) retryAllowed(w http.ResponseWriter, r *http.Request, scope envScope, runID string, body DeployStackActionRequest) bool {
	ctx := r.Context()
	if err := httpx.RequireProductionConfirm(ctx, s.ControlDB, scope.env, body.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return false
	}
	current, err := s.ExecutionService.GetRun(ctx, scope.env, runID)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	availability, err := s.loadStepAvailability(ctx, scope.env, scope.db, scope.app)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if fields := append(availability.retryFields(current, body.StepID), s.validateConfigRetry(r, scope.db, scope.app, current, body.StepID)...); len(fields) > 0 {
		httpx.FailFields(w, fields)
		return false
	}
	return true
}

// handleStackAction controls the run of a stack. Besides cancel and retry,
// results that are unconfirmed or wait for a person can be settled from the
// stack itself, as on the execution page (P-08).
func (s *Service) handleStackAction(w http.ResponseWriter, r *http.Request) {
	scope, st, ok := s.stack(w, r, "operator")
	if !ok {
		return
	}
	action := r.PathValue("action")
	settle := false
	switch action {
	case "cancel", "retry":
	case "reconcile", "confirm-succeeded", "abandon":
		settle = true
	default:
		httpx.Fail(w, http.StatusBadRequest, "不支持的堆栈操作: "+action)
		return
	}
	var body DeployStackActionRequest
	if !readBody(w, r, &body, true) {
		return
	}
	ctx, runID := r.Context(), st.ExecutionRunID
	in := execution.ResolutionInput{
		StepID: body.StepID, TargetID: body.TargetID, Rationale: body.Rationale,
		ActorID: scope.actor.ID, ActorName: scope.actor.Username, ActorType: scope.actor.SubjectType,
	}
	var run execution.Run
	var err error
	switch action {
	case "cancel":
		run, err = s.ExecutionService.CancelRun(ctx, scope.env, runID, in)
	case "retry":
		if !s.retryAllowed(w, r, scope, runID, body) {
			return
		}
		run, err = s.ExecutionService.RetryRun(ctx, scope.env, runID, in)
	case "reconcile":
		run, err = s.ExecutionService.ReconcileTarget(ctx, scope.env, runID, in)
	case "confirm-succeeded":
		run, err = s.ExecutionService.ConfirmSucceeded(ctx, scope.env, runID, in)
	case "abandon":
		run, err = s.ExecutionService.AbandonTarget(ctx, scope.env, runID, in)
	}
	if err != nil {
		var reason httpx.Rejection
		if settle && errors.As(err, &reason) {
			httpx.Fail(w, http.StatusConflict, string(reason))
			return
		}
		writeStackActionError(w, r, action, err)
		return
	}
	if action != "cancel" {
		if _, err := s.ExecutionService.AdvanceRun(ctx, run.ID); err != nil {
			log.Printf("request failed id=%s: deploy stack advance run (type=%T)", requestID(w, r), err)
		}
		if fresh, err := s.ExecutionService.GetRun(ctx, scope.env, run.ID); err == nil {
			run = fresh
		}
	}
	if err := audit.RecordEnv(ctx, s.ControlDB, scope.event("deploy.stack."+action, st.ID, map[string]any{"executionRunId": run.ID})); err != nil {
		log.Printf("request failed id=%s: deploy stack action=%s audit (type=%T)", requestID(w, r), action, err)
	}
	st.Status, st.Run = run.Status, &run
	httpx.WriteJSON(w, http.StatusOK, st)
}
