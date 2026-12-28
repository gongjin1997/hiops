package api

import (
	"database/sql"
	"errors"
	"hiops/internal/iam/perm"
	"log"
	"net/http"
	"strings"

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
func stackActionPublicMessage(err error) (string, bool) {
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
	reason, ok := err.(httpx.Rejection)
	if !ok {
		return "", false
	}
	msg := string(reason)
	if strings.HasPrefix(msg, "目标 ") && strings.HasSuffix(msg, " 处于待核对状态，先对待核对项做核对、确认成功或放弃") {
		return "存在处于待核对状态的目标，请先核对、确认成功或放弃", true
	}
	if strings.HasPrefix(msg, "目标 ") && strings.HasSuffix(msg, "仍在运行中，拒绝重复重试") {
		return "目标上一次关联作业仍在运行中，拒绝重复重试", true
	}
	return msg, true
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
	if msg, ok := stackActionPublicMessage(err); ok {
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

// handleStackAction controls the run of a stack. Besides cancel and retry,
// results that are unconfirmed or wait for a person can be settled from the
// stack itself, as on the execution page (P-08).
func (s *Service) handleStackAction(w http.ResponseWriter, r *http.Request) {
	scope, st, ok := s.stack(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	action := r.PathValue("action")
	switch action {
	case "cancel", "retry", "reconcile", "confirm-succeeded", "abandon":
	default:
		httpx.Fail(w, http.StatusBadRequest, "不支持的堆栈操作: "+action)
		return
	}
	in, ok := execution.ReadActionInput(w, r, action, true)
	if !ok {
		return
	}
	ctx, runID := r.Context(), st.ExecutionRunID
	in.ActorID, in.ActorName, in.ActorType = scope.actor.ID, scope.actor.Username, scope.actor.SubjectType
	in.Origin = &execution.ActionOrigin{Action: "deploy.stack." + action, ResourceType: "deploy", ResourceID: st.ID}
	var run execution.Run
	var err error
	switch action {
	case "cancel":
		run, err = s.ExecutionService.CancelRun(ctx, scope.env, runID, in)
	case "retry":
		if err := httpx.RequireProductionConfirm(ctx, s.ControlDB, scope.env, in.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		current, readErr := s.ExecutionService.GetRunProgress(ctx, scope.env, runID)
		if readErr != nil {
			httpx.InternalError(w, readErr)
			return
		}
		availability, checkErr := s.loadStepAvailability(ctx, scope.env, scope.db)
		if checkErr != nil {
			httpx.InternalError(w, checkErr)
			return
		}
		selected := execution.RetryStepIDs(current, in.StepID)
		if fields := append(availability.retryFields(current, selected), s.validateConfigRetry(r, scope.db, current, selected)...); len(fields) > 0 {
			httpx.FailFields(w, fields)
			return
		}
		run, err = s.ExecutionService.RetryObservedRun(ctx, current, in)
	case "reconcile":
		run, err = s.ExecutionService.ReconcileTarget(ctx, scope.env, runID, in)
	case "confirm-succeeded":
		run, err = s.ExecutionService.ConfirmSucceeded(ctx, scope.env, runID, in)
	case "abandon":
		run, err = s.ExecutionService.AbandonTarget(ctx, scope.env, runID, in)
	}
	if err != nil {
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
	s.attachRun(&st, run)
	httpx.WriteJSON(w, http.StatusOK, st)
}
