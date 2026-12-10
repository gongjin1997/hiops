package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/deploy/apicall"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

const (
	modelSendAPIPlugin = "local-model-sendapi"
	modelSendAPIPrefix = "model-sendapi:"
	maxSendAPIBody     = 256 << 10
)

type sendAPIHeader struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type modelSendAPIStep struct {
	ModelID             string          `json:"modelId"`
	Disabled            bool            `json:"disabled,omitempty"`
	Method              string          `json:"method,omitempty"`
	URL                 string          `json:"url,omitempty"`
	Headers             []sendAPIHeader `json:"headers,omitempty"`
	Receive             []sendAPIHeader `json:"receive,omitempty"`
	Body                string          `json:"body,omitempty"`
	SuccessCode         string          `json:"successCode,omitempty"`
	SuccessTexts        []string        `json:"successTexts,omitempty"`
	OutParam            string          `json:"outParam,omitempty"`
	AuthMigrationStatus string          `json:"authMigrationStatus,omitempty"`
	Timeout             int             `json:"timeout,omitempty"`
	Result              string          `json:"result,omitempty"`
	Message             string          `json:"message,omitempty"`
}

// pendingModelSendAPI persists ONLY the rule reference and request metadata;
// credentials are never written into pending_request or execution logs.
type pendingModelSendAPI struct {
	Method       string          `json:"method"`
	URL          string          `json:"url"`
	Headers      []sendAPIHeader `json:"headers,omitempty"`
	Body         string          `json:"body,omitempty"`
	SuccessCode  string          `json:"successCode,omitempty"`
	SuccessTexts []string        `json:"successTexts,omitempty"`
	OutParam     string          `json:"outParam,omitempty"`
	RuleID       string          `json:"ruleId,omitempty"`
	AuthType     string          `json:"authType,omitempty"`
	Timeout      int             `json:"timeout,omitempty"`
}

func modelSendAPIBinding(env, app string) string {
	return modelSendAPIPrefix + resourceNetworkID(env, app)
}

func modelSendAPIGraphBinding(job document, steps []document) string {
	return deploymentGraphBinding("model-sendapi-graph-v1", job, steps)
}

func modelSendAPISpec(point document) (modelSendAPIStep, error) {
	var spec modelSendAPIStep
	execMachine := strings.TrimSpace(point.string("execMachine"))
	if execMachine != "" && !strings.EqualFold(execMachine, "local") && !strings.EqualFold(execMachine, "remote") {
		return spec, modelError("模型 sendAPI 步骤 execMachine 仅支持 local 或 remote")
	}
	spec.URL = strings.TrimSpace(point.string("apiUrl"))
	if spec.URL == "" || len(spec.URL) > 4096 || strings.ContainsAny(spec.URL, "\x00\r\n") {
		return spec, modelError("模型 sendAPI 步骤缺少有效 apiUrl")
	}
	spec.Method = strings.ToUpper(strings.TrimSpace(point.string("apiType")))
	if spec.Method == "" {
		spec.Method = http.MethodGet
	}
	switch spec.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete:
	default:
		return spec, modelError("模型 sendAPI 步骤仅支持 GET/POST/PUT/DELETE")
	}
	if raw, ok := point["body"].(string); ok {
		if len(raw) > 64<<10 || strings.ContainsRune(raw, '\x00') {
			return spec, modelError("模型 sendAPI 步骤请求体过大或无效")
		}
		spec.Body = raw
	}
	for _, h := range point.objects("header") {
		k, v := strings.TrimSpace(h.string("key")), h.string("value")
		if k == "" || len(k) > 256 || len(v) > 4096 || strings.ContainsAny(k+v, "\x00\r\n") {
			return spec, modelError("模型 sendAPI 步骤请求头无效")
		}
		spec.Headers = append(spec.Headers, sendAPIHeader{Key: k, Value: v})
	}
	for _, p := range point.objects("receiveParams") {
		k, v := strings.TrimSpace(p.string("key")), p.string("value")
		if k == "" || len(k) > 128 || len(v) > 4096 || strings.ContainsAny(k+v, "\x00") {
			return spec, modelError("模型 sendAPI 步骤 receiveParams 无效")
		}
		spec.Receive = append(spec.Receive, sendAPIHeader{Key: k, Value: v})
	}
	spec.SuccessCode = strings.TrimSpace(point.string("successCode"))
	if rawTexts, ok := point["successTexts"].([]any); ok {
		for _, t := range rawTexts {
			if s, ok := t.(string); ok && s != "" {
				spec.SuccessTexts = append(spec.SuccessTexts, s)
			}
		}
	}
	spec.OutParam = strings.TrimSpace(point.string("outParam"))
	if len(spec.OutParam) > 4096 {
		return spec, modelError("模型 sendAPI 步骤 outParam 过长")
	}
	spec.AuthMigrationStatus = strings.TrimSpace(point.string("authMigrationStatus"))
	if raw := point.string("timeOut"); raw != "" {
		sec, err := strconv.Atoi(raw)
		if err != nil || sec < 1 || sec > 300 {
			return spec, modelError("模型 sendAPI 步骤超时时间须在 1 到 300 秒之间")
		}
		spec.Timeout = sec
	}
	return spec, nil
}

func (s service) admitModelSendAPIPlans(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*deploymentJob) (string, error) {
	if s.parameterApp != app || s.parameterEnvironment == "" {
		return "", modelError("当前环境和应用未绑定接口调用上下文")
	}
	rules, err := apicall.ListAPICallRulesTx(ctx, tx, app)
	if err != nil {
		return "", err
	}
	if len(rules) == 0 {
		return "", modelError("当前环境和应用尚未配置接口调用规则，请前往「环境管理 › 接口调用」添加规则")
	}
	allowed, err := s.canDeployStack(ctx, tx, actor, action, false)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", modelError("当前账号无权提交本环境的 sendAPI 部署步骤")
	}
	binding := modelSendAPIBinding(s.parameterEnvironment, app)
	for _, plan := range plans {
		plan.apiBinding = binding
	}
	return binding, nil
}

func (s service) advanceModelSendAPI(ctx context.Context, tx *sql.Tx, job, task, run document, now time.Time) (string, *deploymentStepCall, error) {
	app, id := job.string("appId"), task.string("taskId")
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found {
		return "", nil, err
	}
	step, ok := work.apiSteps[id]
	if !ok || work.actor != job.string("createBy") || step.ModelID != job.string("amId") || !modelTaskMember(job, id, "sendAPI") {
		return "", nil, nil
	}
	finish := func(state, message string) (string, *deploymentStepCall, error) {
		step.Result, step.Message = state, message
		work.apiSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", nil, err
		}
		next, err := finishControlStep(ctx, tx, app, id, task, state, message, "sendAPI", now)
		return next, nil, err
	}
	if step.Disabled {
		if step.Result == "success" && task.string("status") == "success" {
			return "success", nil, nil
		}
		return finish("success", "步骤已禁用，跳过")
	}
	if work.apiBinding == "" || work.apiGraph != modelSendAPIGraphBinding(job, job.objects("taskList")) {
		return "", nil, nil
	}
	if step.Result != "" {
		if task.string("status") != step.Result {
			next, err := finishControlStep(ctx, tx, app, id, task, step.Result, step.Message, "sendAPI", now)
			return next, nil, err
		}
		return step.Result, nil, nil
	}
	if work.apiBinding != modelSendAPIBinding(s.parameterEnvironment, app) {
		return finish("fail", "sendAPI 步骤所属环境已变更")
	}
	allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, true)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return finish("fail", "sendAPI 步骤的原部署权限已撤销")
	}
	// If a prior attempt was already sent and interrupted before completion,
	// fail closed without replaying a potentially mutating HTTP call.
	if work.pendingTask.Valid {
		if work.pendingTask.String != id {
			return "", nil, nil
		}
		if task.string("configPhase") == "sending" {
			if checkAfter := task.string("configCheckAfter"); checkAfter != "" && workerTimestamp(now) < checkAfter {
				return "running", nil, nil
			}
			if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`appmodel_runtime_work
 SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND pending_task=$4`, work.jobID, app, work.actor, id); err != nil {
				return "", nil, err
			}
			task["configPhase"] = "unconfirmed"
			return finish("fail", "接口调用已发送但结果未确认，请核对后重新发起")
		}
		return "running", nil, nil
	}

	// Resolve receiveParams and model inputs into URL, headers, and body.
	localInputs := maps.Clone(work.inputs)
	if localInputs == nil {
		localInputs = map[string]document{}
	}
	expressions := []string{step.URL, step.Body}
	for _, r := range step.Receive {
		expressions = append(expressions, r.Value)
	}
	for _, h := range step.Headers {
		expressions = append(expressions, h.Value)
	}
	values, err := s.loadDeploymentFields(ctx, tx, app, job, run, localInputs, expressions)
	if err != nil {
		var business modelError
		if errors.As(err, &business) {
			return finish("fail", business.Error())
		}
		return "", nil, err
	}
	for _, r := range step.Receive {
		resolved, err := values.text(r.Value, 4096)
		if err != nil {
			return finish("fail", err.Error())
		}
		localInputs[r.Key] = document{"key": r.Key, "value": resolved, "type": "string"}
	}
	// Reload values with receiveParams overlay so ${receiveParam} resolves inside url/headers/body.
	values, err = s.loadDeploymentFields(ctx, tx, app, job, run, localInputs, []string{step.URL, step.Body})
	if err != nil {
		return finish("fail", err.Error())
	}
	targetURL, err := values.text(modelFileContextField(step.URL, work.actor, app), 4096)
	if err != nil {
		return finish("fail", err.Error())
	}
	bodyText, err := values.text(modelFileContextField(step.Body, work.actor, app), 64<<10)
	if err != nil {
		return finish("fail", err.Error())
	}
	headers := make([]sendAPIHeader, 0, len(step.Headers))
	for _, h := range step.Headers {
		hv, err := values.text(modelFileContextField(h.Value, work.actor, app), 4096)
		if err != nil {
			return finish("fail", err.Error())
		}
		headers = append(headers, sendAPIHeader{Key: h.Key, Value: hv})
	}
	fnDoc := document{"apiUrl": targetURL, "body": bodyText}
	for i, h := range headers {
		fnDoc[fmt.Sprintf("header_%d", i)] = h.Value
	}
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: app, Actor: work.actor, StepType: "sendAPI"}
	fnResolved, err := resolveDeploymentFunctions(ctx, fnDoc, scope, s.deploymentFunctionResolver(tx))
	if err != nil {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		return finish("fail", "无法解析 sendAPI 步骤的部署函数或无读取权限")
	}
	targetURL = fnResolved.string("apiUrl")
	bodyText = fnResolved.string("body")
	for i := range headers {
		headers[i].Value = fnResolved.string(fmt.Sprintf("header_%d", i))
	}
	if step.AuthMigrationStatus == apicall.SendAPIAuthMigrationRequired {
		return finish("fail", "该接口调用步骤需重新配置认证，请前往「环境管理 › 接口调用」配置接口调用规则并更新模板")
	}
	rule, matched, err := apicall.MatchAPICallRuleTx(ctx, tx, app, targetURL)
	if err != nil {
		return "", nil, err
	}
	if !matched {
		return finish("fail", "目标接口 URL 未匹配当前环境的接口调用规则")
	}
	timeout := step.Timeout
	if timeout <= 0 || timeout > 30 {
		timeout = 30
	}
	req := &pendingModelSendAPI{
		Method: step.Method, URL: targetURL, Headers: headers, Body: bodyText,
		SuccessCode: step.SuccessCode, SuccessTexts: step.SuccessTexts, OutParam: step.OutParam,
		RuleID: rule.ID, AuthType: rule.AuthType, Timeout: timeout,
	}
	call := &deploymentStepCall{
		app: app, job: work.jobID, task: id, actor: work.actor, binding: work.binding,
		modelSendAPI: req,
	}
	if err := s.prepareDeploymentAttempt(ctx, tx, work, call, req, task, now); err != nil {
		return "", nil, err
	}
	task["status"] = "running"
	if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
		return "", nil, err
	}
	return "running", call, nil
}

func (s service) sendModelAPI(ctx context.Context, call deploymentStepCall) error {
	reqSpec := call.modelSendAPI
	if reqSpec == nil {
		return nil
	}
	permitted, err := s.permitModelSendAPIWrite(ctx, call)
	if err != nil || !permitted {
		return err
	}
	timeout := time.Duration(reqSpec.Timeout) * time.Second
	if timeout <= 0 || timeout > 30*time.Second {
		timeout = 30 * time.Second
	}
	netCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := outbound.CheckOutboundURLPolicy(netCtx, reqSpec.URL); err != nil {
		return s.finishModelSendAPI(context.WithoutCancel(ctx), call, "fail", "目标接口地址未通过出站安全校验: "+err.Error(), nil)
	}
	var bodyReader io.Reader
	if reqSpec.Body != "" {
		bodyReader = strings.NewReader(reqSpec.Body)
	}
	httpReq, err := http.NewRequestWithContext(netCtx, reqSpec.Method, reqSpec.URL, bodyReader)
	if err != nil {
		return s.finishModelSendAPI(context.WithoutCancel(ctx), call, "fail", "构造目标接口请求失败", nil)
	}
	for _, h := range reqSpec.Headers {
		httpReq.Header.Set(h.Key, h.Value)
	}
	if reqSpec.Body != "" && httpReq.Header.Get("Content-Type") == "" {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if reqSpec.RuleID != "" && reqSpec.AuthType != "" && reqSpec.AuthType != apicall.AuthTypeNone {
		rtx, rerr := s.db.BeginTx(netCtx, &sql.TxOptions{ReadOnly: true})
		if rerr != nil {
			return s.finishModelSendAPI(context.WithoutCancel(ctx), call, "fail", "读取接口调用认证规则失败", nil)
		}
		authType, creds, lerr := apicall.LoadAPICallRuleAuthTx(netCtx, rtx, call.app, reqSpec.RuleID, s.credentialKey)
		_ = rtx.Rollback()
		if lerr != nil {
			return s.finishModelSendAPI(context.WithoutCancel(ctx), call, "fail", lerr.Error(), nil)
		}
		if aerr := apicall.ApplyAPICallAuth(httpReq, []byte(reqSpec.Body), authType, creds, time.Now().UTC()); aerr != nil {
			return s.finishModelSendAPI(context.WithoutCancel(ctx), call, "fail", "应用接口调用认证失败", nil)
		}
	}
	// Issue 9b: enforce dial-time IP re-verification (prevents DNS rebinding) and block redirects.
	client := outbound.NewSafeOutboundClient(timeout, false, false)
	resp, err := client.Do(httpReq)
	if err != nil {
		msg := "接口调用失败或网络超时"
		errText := err.Error()
		if strings.Contains(errText, "不允许访问") || strings.Contains(errText, "出站安全策略") || strings.Contains(errText, "重定向") {
			msg = "目标接口地址未通过出站安全校验: " + errText
		}
		return s.finishModelSendAPI(context.WithoutCancel(ctx), call, "fail", msg, nil)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxSendAPIBody+1))
	if err != nil || len(respBody) > maxSendAPIBody {
		return s.finishModelSendAPI(context.WithoutCancel(ctx), call, "fail", "接口返回体读取失败或超过长度限制", nil)
	}
	state, message, outputs := evaluateSendAPIResponse(resp.StatusCode, respBody, *reqSpec)
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishModelSendAPI(saveCtx, call, state, message, outputs)
}

func (s service) permitModelSendAPIWrite(ctx context.Context, call deploymentStepCall) (bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var action string
	err = tx.QueryRowContext(ctx, "SELECT action FROM "+store.LegacyTablePrefix+"appmodel_runtime_work"+runtimeAttemptOwner, call.ownerArgs()...).Scan(&action)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	job, err := findDocument(ctx, tx, modelJobFamily, call.job, "jobId", call.app, false)
	if err != nil {
		return false, err
	}
	if job["runtimeGlobalWork"] != true || job.string("createBy") != call.actor || job.string("status") != "running" {
		return false, nil
	}
	allowed, err := s.canDeployStack(ctx, tx, call.actor, action, true)
	if err != nil || !allowed {
		return false, err
	}
	task, err := readResourceJobTask(ctx, tx, call.app, call.job, call.task)
	if err != nil {
		return false, err
	}
	if task.string("configPhase") != "preparing" {
		return false, nil
	}
	task["configPhase"] = "sending"
	if err := saveDocument(ctx, tx, taskFamily, call.task, task); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s service) finishModelSendAPI(ctx context.Context, call deploymentStepCall, state, message string, outputs map[string]string) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"appmodel_runtime_work SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL"+runtimeAttemptOwner, call.ownerArgs()...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return err
	}
	work, found, err := s.readRuntimeWork(ctx, tx, call.job, call.app)
	if err != nil || !found {
		return err
	}
	step, ok := work.apiSteps[call.task]
	if !ok {
		return nil
	}
	step.Result, step.Message = state, message
	work.apiSteps[call.task] = step
	for k, v := range outputs {
		work.inputs[k] = document{"key": k, "value": v, "type": "string"}
	}
	if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
		return err
	}
	task, err := readResourceJobTask(ctx, tx, call.app, call.job, call.task)
	if err != nil {
		return err
	}
	now := time.Now()
	task["configPhase"] = state
	if _, err := finishControlStep(ctx, tx, call.app, call.task, task, state, message, "sendAPI", now); err != nil {
		return err
	}
	job, err := findDocument(ctx, tx, modelJobFamily, call.job, "jobId", call.app, false)
	if err != nil {
		return err
	}
	delete(job, "controlCheckedAt")
	if err := saveDocument(ctx, tx, modelJobFamily, call.job, job); err != nil {
		return err
	}
	return tx.Commit()
}

func evaluateSendAPIResponse(statusCode int, body []byte, spec pendingModelSendAPI) (string, string, map[string]string) {
	bodyText := string(body)
	var parsed any
	_ = json.Unmarshal(body, &parsed)

	if spec.SuccessCode != "" {
		httpCode := strconv.Itoa(statusCode)
		jsonCode := ""
		if m, ok := parsed.(map[string]any); ok {
			jsonCode = document(m).string("code")
		}
		if httpCode != spec.SuccessCode && (jsonCode == "" || jsonCode != spec.SuccessCode) {
			return "fail", fmt.Sprintf("接口返回状态码 %d 与预期 %s 不符", statusCode, spec.SuccessCode), nil
		}
	} else if statusCode < 200 || statusCode >= 300 {
		return "fail", fmt.Sprintf("接口返回 HTTP %d", statusCode), nil
	}
	for _, want := range spec.SuccessTexts {
		if want != "" && !strings.Contains(bodyText, want) {
			return "fail", "接口响应未包含预期的成功特征文本", nil
		}
	}
	outputs := extractSendAPIOutputs(spec.OutParam, parsed, bodyText)
	return "success", fmt.Sprintf("接口调用成功（HTTP %d）", statusCode), outputs
}

// extractSendAPIOutputs implements Java SendAPIService.outPutParam / analyse:
// supports comma- or newline-separated "targetKey::dot.'quoted'.0.field" mappings
// as well as bare "targetKey" capturing the entire response payload.
func extractSendAPIOutputs(outParam string, parsed any, rawBody string) map[string]string {
	if strings.TrimSpace(outParam) == "" {
		return nil
	}
	out := map[string]string{}
	entries := strings.FieldsFunc(outParam, func(r rune) bool { return r == ',' || r == '\n' || r == ';' })
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		var key, expr string
		hasPath := false
		if k, e, ok := strings.Cut(entry, "::"); ok {
			key, expr, hasPath = strings.TrimSpace(k), strings.TrimSpace(e), true
		} else if k, e, ok := strings.Cut(entry, ":"); ok {
			key, expr, hasPath = strings.TrimSpace(k), strings.TrimSpace(e), true
		} else {
			key = entry
		}
		if key == "" {
			continue
		}
		if !hasPath {
			if parsed != nil {
				if m, ok := parsed.(map[string]any); ok {
					if data, exists := m["data"]; exists && data != nil {
						out[key] = sendAPIValueString(data)
						continue
					}
				}
				out[key] = sendAPIValueString(parsed)
			} else if rawBody != "" {
				out[key] = rawBody
			}
			continue
		}
		if expr == "" || parsed == nil {
			continue
		}
		val, found := analyseSendAPIPath(parsed, expr)
		if !found {
			continue
		}
		out[key] = sendAPIValueString(val)
	}
	return out
}

func sendAPIValueString(val any) string {
	switch v := val.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		if raw, err := json.Marshal(v); err == nil {
			return string(raw)
		}
		return ""
	}
}

func splitSendAPIPath(expr string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if ch == '\'' {
			inQuote = !inQuote
			continue
		}
		if ch == '.' && !inQuote {
			if cur.Len() > 0 {
				parts = append(parts, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func analyseSendAPIPath(cur any, expr string) (any, bool) {
	expr = strings.TrimPrefix(strings.TrimSpace(expr), ".")
	if expr == "" {
		return cur, cur != nil
	}
	parts := splitSendAPIPath(expr)
	for _, part := range parts {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[part]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, cur != nil
}
