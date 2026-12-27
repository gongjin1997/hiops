package workflow

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
)

// Each command reads only the fields it applies. Reject unused options before
// starting a state transition, even if a different command accepts them.
func readProjectAction(w http.ResponseWriter, r *http.Request, action string) (ActionRequest, bool) {
	var req ActionRequest
	body, ok := httpx.ReadJSONObject(w, r, 2<<20, true)
	if !ok {
		return req, false
	}
	var fields []string
	read := func(key, message string, dest any) {
		fields = append(fields, key)
		if !body.Has(key) {
			return
		}
		raw, present := body.Value(key)
		if !body.Bad(key) && (!present || json.Unmarshal(raw, dest) != nil) {
			body.Reject(key, message)
		}
	}
	text := func(key, label string) string {
		var value string
		read(key, label+"须为字符串", &value)
		if strings.ContainsRune(value, 0) {
			body.Reject(key, label+"不能包含空字符")
		}
		return strings.TrimSpace(value)
	}
	reason := func() {
		req.Reason = text("reason", "操作理由")
		if !body.Bad("reason") && utf8.RuneCountInString(req.Reason) > 500 {
			body.Reject("reason", "操作理由不能超过 500 个字符")
		}
	}
	switch action {
	case "plan", "replan":
		read("expectedProjectUpdatedAt", "请原样传回工程更新时间", &req.ExpectedProjectUpdatedAt)
		read("forceReinstallServices", "强制重装服务须为字符串数组", &req.ForceReinstall)
		if !body.Bad("forceReinstallServices") {
			for _, name := range req.ForceReinstall {
				if !validReinstallName(name) {
					body.Reject("forceReinstallServices", invalidReinstallName)
					break
				}
			}
		}
	case "start", "retry":
		req.ExpectedExecutionRevision = text("expectedExecutionRevision", "执行范围版本")
		if body.Has("expectedExecutionRevision") && !body.Bad("expectedExecutionRevision") && !validSHA256(req.ExpectedExecutionRevision) {
			body.Reject("expectedExecutionRevision", "请原样传回工程详情中的执行范围版本")
		}
		req.ConfirmEnvironment = text("confirmEnvironment", "生产环境名称")
		read("overallTimeoutSeconds", "整体超时秒数须为整数", &req.OverallTimeoutSeconds)
		read("batchSize", "每批主机数须为整数", &req.BatchSize)
		read("maxConcurrency", "最大并发数须为整数", &req.MaxConcurrency)
		read("failureTolerancePercent", "失败容错百分比须为整数", &req.FailureTolerancePercent)
		if action == "retry" {
			read("useLatestParams", "使用最新现场参数须为布尔值", &req.UseLatestParams)
		}
	case "next":
		req.StepKey = text("stepKey", "步骤键")
	case "stop":
		reason()
	case "abandon":
		reason()
		read("expectedProjectUpdatedAt", "请原样传回工程更新时间", &req.ExpectedProjectUpdatedAt)
	case "skip", "waive", "confirm-removed", "reconcile", "confirm-succeeded", "abandon-item":
		req.PlanItemID = text("planItemId", "计划项编号")
		if !body.Bad("planItemId") && req.PlanItemID == "" {
			body.Reject("planItemId", "必须指定要处理的计划项")
		}
		reason()
		req.StepKey = text("stepKey", "步骤键")
		// An explicit empty ID means that the operator saw no run.
		expectedID := func(key, label string) *string {
			id := text(key, label)
			if !body.Has(key) {
				return nil
			}
			return &id
		}
		req.ExpectedExecutionRunID = expectedID("expectedExecutionRunId", "当前执行编号")
		req.ExpectedVerifyRunID = expectedID("expectedVerifyRunId", "当前调测编号")
		read("expectedAttemptCount", "计划项尝试次数须为非负整数", &req.ExpectedAttemptCount)
		if req.ExpectedAttemptCount != nil && *req.ExpectedAttemptCount < 0 {
			body.Reject("expectedAttemptCount", "计划项尝试次数须为非负整数")
		}
		if action == "reconcile" || action == "confirm-succeeded" || action == "abandon-item" {
			req.ExpectedTransferTargetID = text("expectedTransferTargetId", "分发目标编号")
			read("expectedTransferAttemptCount", "分发尝试次数须为非负整数", &req.ExpectedTransferAttemptCount)
			if body.Has("expectedTransferTargetId") || body.Has("expectedTransferAttemptCount") {
				if !body.Bad("expectedTransferTargetId") && req.ExpectedTransferTargetID == "" {
					body.Reject("expectedTransferTargetId", "须指定分发目标编号")
				}
				if !body.Bad("expectedTransferAttemptCount") && (req.ExpectedTransferAttemptCount == nil || *req.ExpectedTransferAttemptCount < 0) {
					body.Reject("expectedTransferAttemptCount", "须指定非负整数的分发尝试次数")
				}
			}
		}
	case "verify", "accept":
		// No options.
	default:
		httpx.Fail(w, http.StatusNotFound, "接口不存在")
		return req, false
	}
	body.Only(fields...)
	return req, body.OK(w)
}

func (req ActionRequest) checkProjectSnapshot(proj Project) error {
	if req.StepKey != "" && req.StepKey != proj.CurrentStep {
		return &GateError{Status: http.StatusConflict, Message: "工程步骤已更新，请核对最新步骤后再操作"}
	}
	if (req.ExpectedExecutionRunID != nil && *req.ExpectedExecutionRunID != proj.ExecutionRunID) ||
		(req.ExpectedVerifyRunID != nil && *req.ExpectedVerifyRunID != proj.VerifyRunID) {
		return &GateError{Status: http.StatusConflict, Message: "执行或调测已更新，请核对最新结果后再操作"}
	}
	return nil
}

// RetryRun may reuse an execution ID but always increments the item's attempt count.
func (req ActionRequest) checkItemAttempt(attempt int) error {
	if req.ExpectedAttemptCount != nil && *req.ExpectedAttemptCount != attempt {
		return &GateError{Status: http.StatusConflict, Message: "该计划项已重试，请核对最新结果后再操作"}
	}
	return nil
}

func (req ActionRequest) overrides() ExecutionOverrides {
	return ExecutionOverrides{
		ExpectedExecutionRevision: req.ExpectedExecutionRevision,
		OverallTimeoutSeconds:     req.OverallTimeoutSeconds,
		BatchSize:                 req.BatchSize,
		MaxConcurrency:            req.MaxConcurrency,
		FailureTolerancePercent:   req.FailureTolerancePercent,
	}
}

// Start and retry both resolve overrides before accessing the project. Zero
// uses the default timeout. An explicit zero tolerance must remain distinct
// from an omitted override.
func executionOverrides(opts []ExecutionOverrides) (ExecutionOverrides, error) {
	if len(opts) == 0 {
		return ExecutionOverrides{}, nil
	}
	ov := opts[0]
	var fe httpx.FieldErrors
	if ov.OverallTimeoutSeconds != 0 && (ov.OverallTimeoutSeconds < 60 || ov.OverallTimeoutSeconds > MaxOverallTimeoutSeconds) {
		fe.Add("overallTimeoutSeconds", "整体超时秒数必须在 60 到 86400 之间")
	}
	if ov.BatchSize != nil && *ov.BatchSize < 0 {
		fe.Add("batchSize", "每批主机数不能小于 0")
	}
	if ov.MaxConcurrency != nil && *ov.MaxConcurrency < 0 {
		fe.Add("maxConcurrency", "最大并发数不能小于 0")
	}
	if ov.FailureTolerancePercent != nil && (*ov.FailureTolerancePercent < 0 || *ov.FailureTolerancePercent > 100) {
		fe.Add("failureTolerancePercent", "失败容错百分比必须在 0 到 100 之间")
	}
	return ov, fe.Err()
}
