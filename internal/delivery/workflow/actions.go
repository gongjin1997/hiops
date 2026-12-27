package workflow

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
)

// Commands historically accept an empty request body. Once a body is
// supplied it must decode completely before the command can change state.
func readProjectAction(w http.ResponseWriter, r *http.Request, action string) (ActionRequest, bool) {
	var req ActionRequest
	body, ok := httpx.ReadJSONObject(w, r, 2<<20, true)
	if !ok {
		return req, false
	}
	fields := []string{"planItemId", "stepKey", "reason", "confirmEnvironment", "useLatestParams", "forceReinstallServices",
		"overallTimeoutSeconds", "batchSize", "maxConcurrency", "failureTolerancePercent"}
	read := func(key, message string, dest any) {
		raw, present := body.Value(key)
		if !body.Has(key) || body.Bad(key) {
			return
		}
		if !present || json.Unmarshal(raw, dest) != nil {
			body.Reject(key, message)
		}
	}
	// B18 clients may still send forceStop when abandoning a project.
	// It never changes the command or bypasses the running-project guard.
	if action == "cancel" || action == "abandon" {
		fields = append(fields, "forceStop")
		read("forceStop", "旧版停止选项须为布尔值", new(bool))
	}
	if action == "skip" || action == "waive" {
		fields = append(fields, "expectedExecutionRunId", "expectedVerifyRunId", "expectedAttemptCount")
	}
	body.Only(fields...)
	text := func(key, label string) string {
		var value string
		read(key, label+"须为字符串", &value)
		if strings.ContainsRune(value, 0) {
			body.Reject(key, label+"不能包含空字符")
		}
		return strings.TrimSpace(value)
	}
	// An omitted ID retains the original API. An empty ID means the operator
	// saw a project with no run yet and must not approve a later attempt.
	if body.Has("expectedExecutionRunId") {
		id := text("expectedExecutionRunId", "当前执行编号")
		req.ExpectedExecutionRunID = &id
	}
	if body.Has("expectedVerifyRunId") {
		id := text("expectedVerifyRunId", "当前调测编号")
		req.ExpectedVerifyRunID = &id
	}
	read("expectedAttemptCount", "计划项尝试次数须为非负整数", &req.ExpectedAttemptCount)
	if req.ExpectedAttemptCount != nil && *req.ExpectedAttemptCount < 0 {
		body.Reject("expectedAttemptCount", "计划项尝试次数须为非负整数")
	}
	req.PlanItemID = text("planItemId", "计划项编号")
	req.StepKey = text("stepKey", "步骤键")
	req.Reason = text("reason", "操作理由")
	req.ConfirmEnvironment = text("confirmEnvironment", "生产环境名称")
	read("useLatestParams", "使用最新现场参数须为布尔值", &req.UseLatestParams)
	read("forceReinstallServices", "强制重装服务须为字符串数组", &req.ForceReinstall)
	read("overallTimeoutSeconds", "整体超时秒数须为整数", &req.OverallTimeoutSeconds)
	read("batchSize", "每批主机数须为整数", &req.BatchSize)
	read("maxConcurrency", "最大并发数须为整数", &req.MaxConcurrency)
	read("failureTolerancePercent", "失败容错百分比须为整数", &req.FailureTolerancePercent)
	if !body.Bad("forceReinstallServices") {
		for i, name := range req.ForceReinstall {
			clean := strings.TrimSpace(name)
			if clean == "" || hasInvalidSelectionChars(name) || utf8.RuneCountInString(clean) > maxSelectedServiceRunes {
				body.Reject("forceReinstallServices", "强制重装服务名称须为 1 到 256 个字符，且不能包含控制字符")
				break
			}
			req.ForceReinstall[i] = clean
		}
	}
	if !body.Bad("reason") && utf8.RuneCountInString(req.Reason) > 500 {
		body.Reject("reason", "操作理由不能超过 500 个字符")
	}
	switch action {
	case "skip", "waive", "confirm-removed", "reconcile", "confirm-succeeded", "abandon-item":
		if !body.Bad("planItemId") && req.PlanItemID == "" {
			body.Reject("planItemId", "必须指定要处理的计划项")
		}
	}
	return req, body.OK(w)
}

func (req ActionRequest) overrides() ExecutionOverrides {
	return ExecutionOverrides{
		OverallTimeoutSeconds:   req.OverallTimeoutSeconds,
		BatchSize:               req.BatchSize,
		MaxConcurrency:          req.MaxConcurrency,
		FailureTolerancePercent: req.FailureTolerancePercent,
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
