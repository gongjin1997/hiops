package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
)

const (
	modelScriptPlugin          = "local-model-script"
	modelScriptPrefix          = "model-script:"
	ModelScriptTransportPrefix = "modelscript-"
)

// ModelScriptOrder carries a verified AppModel script step to the platform's
// Go Agent / Salt 3008.6 execution transport.
type ModelScriptOrder struct {
	IACAgentBatch
	Action            string
	ModelJob          string
	ModelTask         string
	User              string
	ScriptType        string
	Script            string
	Digest            string
	Parameters        map[string]string `json:"parameters,omitempty"`
	Outputs           []string
	RiskApproval      string
	Deadline          time.Time
	Dictionary        bool
	Global            bool
	ProtectedDefaults bool
}

// ModelScriptObservation reports one host's observed script receipt.
type ModelScriptObservation struct {
	State    string            `json:"state"`
	ExitCode int               `json:"exitCode,omitempty"`
	Message  string            `json:"message,omitempty"`
	Outputs  map[string]string `json:"outputs,omitempty"`
}

// ModelScriptTransport bridges AppModel "script" steps onto the platform's
// native Go Agent and Salt 3008.6 queues.
type ModelScriptTransport struct {
	Bind    func(context.Context, *sql.Tx, string, string, string, string, []string) (map[string]IACNode, error)
	Approve func(*http.Request, *sql.Tx, string, string, string) (string, error)
	Queue   func(context.Context, *sql.Tx, ModelScriptOrder) (map[string]string, error)
	Observe func(context.Context, *sql.Tx, ModelScriptOrder, map[string]string) (map[string]ModelScriptObservation, error)
	Cancel  func(context.Context, *sql.Tx, ModelScriptOrder) error
}

type modelScriptExport struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type modelScriptStep struct {
	ModelID      string                            `json:"modelId"`
	Disabled     bool                              `json:"disabled,omitempty"`
	Spec         document                          `json:"spec,omitempty"`
	Exports      []modelScriptExport               `json:"exports,omitempty"`
	Timeout      int                               `json:"timeout,omitempty"`
	Order        *ModelScriptOrder                 `json:"order,omitempty"`
	Leases       map[string]string                 `json:"leases,omitempty"`
	Observations map[string]ModelScriptObservation `json:"observations,omitempty"`
	Result       string                            `json:"result,omitempty"`
	Message      string                            `json:"message,omitempty"`
}

func modelScriptBinding(env, app string) string {
	return modelScriptPrefix + resourceNetworkID(env, app)
}

func modelScriptGraphBinding(job document, steps []document) string {
	return deploymentGraphBinding("model-script-graph-v1", job, steps)
}

func (s service) modelScriptTransportReady() bool {
	t := s.iacAgent.ModelScripts
	return t.Bind != nil && t.Approve != nil && t.Queue != nil && t.Observe != nil && t.Cancel != nil
}

func modelScriptSpec(point document) (document, []modelScriptExport, error) {
	script, ok := point["script"].(string)
	if !ok || len(strings.TrimSpace(script)) == 0 || len(script) > 64<<10 || strings.ContainsRune(script, '\x00') {
		return nil, nil, modelError("模型脚本步骤缺少有效 script 内容")
	}
	scriptType := strings.ToLower(strings.TrimSpace(point.string("scriptType")))
	if scriptType == "" {
		scriptType = "sh"
	}
	if scriptType != "sh" && scriptType != "shell" && scriptType != "python" && scriptType != "python3" {
		return nil, nil, modelError("模型脚本步骤类型无效")
	}
	execUser := strings.TrimSpace(point.string("execUser"))
	if len(execUser) > 256 || strings.ContainsAny(execUser, "\x00\r\n") {
		return nil, nil, modelError("模型脚本执行账号无效")
	}
	if execUser != "" && !strings.Contains(execUser, "${") && !hasDeploymentFunction(execUser) && !iacFileUser.MatchString(execUser) {
		return nil, nil, modelError("模型脚本执行账号格式无效")
	}
	spec := document{"script": script, "scriptType": scriptType, "execUser": execUser}
	if rawHosts, exists := point["hosts"]; exists && rawHosts != nil {
		hosts, err := readIACHosts(rawHosts)
		if err != nil {
			return nil, nil, err
		}
		list := make([]any, len(hosts))
		for i, h := range hosts {
			list[i] = h
		}
		spec["hosts"] = list
	} else {
		hostInfos := strings.TrimSpace(point.string("hostInfos"))
		if hostInfos == "" || len(hostInfos) > 16384 || strings.ContainsAny(hostInfos, "\x00\r\n") {
			return nil, nil, modelError("模型脚本步骤须提供主机参数 hostInfos 或 hosts")
		}
		spec["hostInfos"] = hostInfos
	}
	if raw := point.string("timeOut"); raw != "" {
		sec, err := strconv.Atoi(raw)
		if err != nil || sec < 1 || sec > 604800 {
			return nil, nil, modelError("模型脚本步骤超时时间无效")
		}
	}
	if rawParams := point.objects("scriptParams"); len(rawParams) > 0 {
		if len(rawParams) > 64 {
			return nil, nil, modelError("模型脚本参数 scriptParams 数量过多")
		}
		paramList := make([]any, 0, len(rawParams))
		seenParam := map[string]bool{}
		for _, item := range rawParams {
			k := strings.TrimSpace(item.string("key"))
			v := item.string("value")
			if k == "" || len(k) > 64 || seenParam[k] || len(v) > 2048 || strings.ContainsAny(k+v, "\x00\r\n") {
				return nil, nil, modelError("模型脚本参数 scriptParams 键无效或重复")
			}
			seenParam[k] = true
			paramList = append(paramList, document{"key": k, "value": v})
		}
		spec["scriptParams"] = paramList
	}
	var exports []modelScriptExport
	var names []string
	seenKey := map[string]bool{}
	if rawExports, ok := point["exportParams"].([]any); ok {
		for _, entry := range rawExports {
			var key, val string
			switch item := entry.(type) {
			case string:
				// Java ScriptStepModel wire format: ["VAR1", "VAR2"]
				key = strings.TrimSpace(item)
				val = key
			case map[string]any:
				d := document(item)
				key = strings.TrimSpace(d.string("key"))
				val = strings.TrimSpace(d.string("value"))
				if val == "" {
					val = key
				}
			default:
				return nil, nil, modelError("模型脚本导出参数 exportParams 格式无效")
			}
			if key == "" || len(key) > 128 || seenKey[key] {
				return nil, nil, modelError("模型脚本导出参数 exportParams 键无效或重复")
			}
			seenKey[key] = true
			exports = append(exports, modelScriptExport{Key: key, Value: val})
			if !slices.Contains(names, val) {
				names = append(names, val)
			}
		}
	}
	if len(names) > 0 && !agentproto.ValidIACScriptNames(names) {
		return nil, nil, modelError("模型脚本导出变量名无效")
	}
	return spec, exports, nil
}

func (s service) admitModelScriptPlans(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*deploymentJob) (string, error) {
	if s.parameterApp != app || s.parameterEnvironment == "" || !s.modelScriptTransportReady() {
		return "", modelError("本环境尚未启用模型脚本执行")
	}
	allowed, err := s.canDeployStack(ctx, tx, actor, action, false)
	if err != nil {
		return "", err
	}
	if !allowed || s.iacAgent.Authorize == nil {
		return "", modelError("当前账号缺少本环境模型脚本执行权限")
	}
	allowed, err = s.iacAgent.Authorize(ctx, tx, actor)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", modelError("当前账号缺少本环境模型脚本执行权限")
	}
	r, _ := ctx.Value(modelFileRequestKey{}).(*http.Request)
	approval, err := s.iacAgent.ModelScripts.Approve(r, tx, s.parameterEnvironment, app, actor)
	if err != nil {
		return "", modelFileBusinessError(err)
	}
	binding := modelScriptBinding(s.parameterEnvironment, app)
	for _, plan := range plans {
		plan.scriptBinding, plan.scriptApproval = binding, approval
	}
	return binding, nil
}

func clearModelScriptSchedule(job document, taskID string) {
	if job.string("modelScriptPending") == taskID {
		delete(job, "modelScriptPending")
		delete(job, "modelScriptCheckAt")
	}
}

func (s service) resolveModelScriptOrder(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step modelScriptStep, now time.Time) (*ModelScriptOrder, error) {
	spec := maps.Clone(step.Spec)
	var expressions []string
	var tokens [][]string
	if spec["hosts"] == nil {
		hostInfos := spec.string("hostInfos")
		tokens = elbHostToken.FindAllStringSubmatch(hostInfos, -1)
		for _, t := range tokens {
			expressions = append(expressions, "${"+t[1]+"}")
		}
	}
	for _, key := range []string{"script", "execUser"} {
		val := modelFileContextField(spec.string(key), work.actor, work.appID)
		spec[key] = val
		expressions = append(expressions, val)
	}
	scriptParams := spec.objects("scriptParams")
	for _, p := range scriptParams {
		expressions = append(expressions, modelFileContextField(p.string("value"), work.actor, work.appID))
	}
	values, err := s.loadDeploymentFields(ctx, tx, work.appID, job, run, work.inputs, expressions)
	if err != nil {
		return nil, err
	}
	resolvedParams := map[string]string{}
	for _, p := range scriptParams {
		k := strings.TrimSpace(p.string("key"))
		v, perr := values.text(modelFileContextField(p.string("value"), work.actor, work.appID), 2048)
		if perr != nil {
			return nil, perr
		}
		if k == "HIOPS_BUILTIN_SECRET_PASS" && v != "" {
			plain, decErr := decryptDeploymentSecret(v, s.configWorkKey)
			if decErr != nil {
				return nil, decErr
			}
			v = plain
		}
		if v != "" {
			resolvedParams[k] = v
		}
	}
	scriptText, err := values.text(spec.string("script"), 64<<10)
	if err != nil || len(strings.TrimSpace(scriptText)) == 0 {
		return nil, modelError("无法解析模型脚本步骤的脚本内容")
	}
	execUser, err := values.text(spec.string("execUser"), 256)
	if err != nil {
		return nil, err
	}
	spec["script"], spec["execUser"] = scriptText, execUser

	order := &ModelScriptOrder{
		ProtectedDefaults: work.protectedDefaults,
		Action:            work.action,
		ModelJob:          work.jobID,
		ModelTask:         task.string("taskId"),
		RiskApproval:      work.scriptApproval,
		Deadline:          now.Add(time.Duration(step.Timeout) * time.Second).UTC(),
	}
	resolver := s.deploymentFunctionResolver(tx)
	dictionary, global := resolver.Dictionary, resolver.GlobalParameter
	resolver.Dictionary = func(ctx context.Context, scope DeploymentFunctionScope, code string) (*string, error) {
		order.Dictionary = true
		return dictionary(ctx, scope, code)
	}
	resolver.GlobalParameter = func(ctx context.Context, scope DeploymentFunctionScope, code string) (*string, error) {
		order.Global = true
		return global(ctx, scope, code)
	}
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: work.appID, Actor: work.actor, StepType: "script"}
	spec, err = resolveDeploymentFunctions(ctx, spec, scope, resolver)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, modelError("无法解析脚本步骤的部署函数或无读取权限")
	}
	scriptText = spec.string("script")
	execUser = strings.TrimSpace(spec.string("execUser"))
	if execUser == "" {
		execUser = "root"
	}
	if !iacFileUser.MatchString(execUser) {
		return nil, modelError("解析后的模型脚本执行账号无效")
	}

	var hosts []string
	var expectedIPs map[string]string
	if rawHosts := spec["hosts"]; rawHosts != nil {
		hosts, err = readIACHosts(rawHosts)
		if err != nil {
			return nil, err
		}
	} else if len(tokens) > 0 {
		rows, rerr := values.resourceHosts(tokens)
		if rerr != nil || len(rows) == 0 || len(rows) > 100 {
			return nil, modelError("无法解析模型脚本步骤的目标主机")
		}
		names := make([]any, len(rows))
		expectedIPs = make(map[string]string, len(rows))
		for i, row := range rows {
			name := row.string("hostName")
			names[i] = name
			if ip := row.string("ip"); ip != "" {
				expectedIPs[name] = ip
			}
		}
		hosts, err = readIACHosts(names)
		if err != nil {
			return nil, err
		}
	} else {
		rawList := strings.Split(spec.string("hostInfos"), ",")
		names := make([]any, 0, len(rawList))
		for _, item := range rawList {
			if item = strings.TrimSpace(item); item != "" {
				names = append(names, item)
			}
		}
		hosts, err = readIACHosts(names)
		if err != nil {
			return nil, err
		}
	}

	nodes, err := s.iacAgent.ModelScripts.Bind(ctx, tx, s.parameterEnvironment, work.appID, work.actor, work.action, hosts)
	if err != nil {
		return nil, modelFileBusinessError(err)
	}
	if len(nodes) != len(hosts) {
		return nil, modelError("脚本目标主机未在当前环境登记或授权已变化")
	}
	for name, addr := range expectedIPs {
		if node, ok := nodes[name]; !ok || node.Binding == "" || (addr != "" && addr != node.Address) {
			return nil, modelError("脚本目标主机地址与当前环境登记不一致")
		}
	}
	var outputs []string
	for _, exp := range step.Exports {
		if !slices.Contains(outputs, exp.Value) {
			outputs = append(outputs, exp.Value)
		}
	}
	slices.Sort(outputs)
	order.IACAgentBatch = IACAgentBatch{
		ID: ModelScriptTransportPrefix + uuid(), Environment: s.parameterEnvironment, App: work.appID,
		Actor: work.actor, Hosts: hosts, Nodes: nodes, Timeout: step.Timeout,
	}
	order.User = execUser
	order.ScriptType = spec.string("scriptType")
	order.Script = scriptText
	order.Digest = iacScriptDigest(scriptText)
	if len(resolvedParams) > 0 {
		order.Parameters = resolvedParams
	}
	order.Outputs = outputs
	return order, nil
}

func modelScriptOutcome(order ModelScriptOrder, results map[string]ModelScriptObservation) string {
	if len(results) != len(order.Hosts) || len(order.Hosts) == 0 {
		return "fail"
	}
	aggregate := "success"
	for _, host := range order.Hosts {
		cur := results[host]
		switch cur.State {
		case "success":
			if cur.ExitCode != 0 {
				return "fail"
			}
		case "queued", "running":
			if aggregate == "success" {
				aggregate = "running"
			}
		case "timeout":
			aggregate = "timeout"
		default:
			return "fail"
		}
	}
	return aggregate
}

func (s service) advanceModelScript(ctx context.Context, tx *sql.Tx, job, task, run document, now time.Time) (string, error) {
	app, id := job.string("appId"), task.string("taskId")
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found {
		return "", err
	}
	step, ok := work.scriptSteps[id]
	taskKind := task.string("taskType")
	allowedTaskKind := taskKind == "script" || isBuiltinScriptStep(taskKind) || taskKind == "sendAPI"
	if !ok || work.actor != job.string("createBy") || step.ModelID != job.string("amId") || !allowedTaskKind || !modelTaskMember(job, id, taskKind) {
		return "", nil
	}
	finish := func(state, message string) (string, error) {
		clearModelScriptSchedule(job, id)
		err := s.finishModelScript(ctx, tx, work, task, step, state, message, now)
		return state, err
	}
	if step.Disabled {
		if step.Result == "success" && task.string("status") == "success" {
			return "success", nil
		}
		return finish("success", "步骤已禁用，跳过")
	}
	if work.scriptBinding == "" || work.scriptGraph != modelScriptGraphBinding(job, job.objects("taskList")) {
		return "", nil
	}
	if step.Result != "" {
		clearModelScriptSchedule(job, id)
		if task.string("status") != step.Result {
			if err := s.projectModelScript(ctx, tx, work, task, step, now); err != nil {
				return "", err
			}
		}
		return step.Result, nil
	}
	if !s.modelScriptTransportReady() || work.scriptBinding != modelScriptBinding(s.parameterEnvironment, app) {
		return finish("fail", "模型脚本执行环境或登记已变更")
	}
	allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, true)
	if err != nil {
		return "", err
	}
	if !allowed {
		return finish("fail", "脚本步骤的原部署权限已撤销")
	}
	if step.Order == nil {
		order, err := s.resolveModelScriptOrder(ctx, tx, work, job, task, run, step, now)
		var business modelError
		if errors.As(err, &business) {
			return finish("fail", business.Error())
		}
		if err != nil {
			return "", err
		}
		leases, err := s.iacAgent.ModelScripts.Queue(ctx, tx, *order)
		err = modelFileBusinessError(err)
		if errors.As(err, &business) {
			return finish("fail", business.Error())
		}
		if err != nil {
			return "", err
		}
		if len(leases) != len(order.Hosts) {
			return finish("fail", "模型脚本未能分配全部目标主机")
		}
		step.Order = order
		step.Leases = leases
		work.scriptSteps[id] = step
		job["modelScriptPending"], job["modelScriptCheckAt"] = id, workerTimestamp(order.Deadline)
		if err = s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", err
		}
		if err = s.projectModelScript(ctx, tx, work, task, step, now); err != nil {
			return "", err
		}
		return "running", nil
	}
	order := step.Order
	job["modelScriptPending"], job["modelScriptCheckAt"] = id, workerTimestamp(order.Deadline)
	observations, err := s.iacAgent.ModelScripts.Observe(ctx, tx, *order, step.Leases)
	err = modelFileBusinessError(err)
	var business modelError
	if errors.As(err, &business) {
		return finish("fail", business.Error())
	}
	if err != nil {
		return "", err
	}
	state := modelScriptOutcome(*order, observations)
	previous := step.Observations
	step.Observations = observations
	switch state {
	case "success":
		if len(step.Exports) > 0 {
			for _, host := range order.Hosts {
				observation := observations[host]
				for _, exp := range step.Exports {
					if val, ok := observation.Outputs[exp.Value]; ok {
						work.inputs[exp.Key] = document{"key": exp.Key, "value": val, "type": "string"}
					}
				}
				// Mirror Java CheckJobIdService.outputScriptParams: write exported
				// variables onto matching per-host objects inside type=="hosts" inputs.
				if len(observation.Outputs) > 0 {
					for inputKey, entry := range work.inputs {
						if !strings.EqualFold(entry.string("type"), "hosts") {
							continue
						}
						hostsList, ok := entry["value"].([]any)
						if !ok {
							continue
						}
						updated := false
						for idx, rawHost := range hostsList {
							hm, ok := rawHost.(map[string]any)
							if !ok || document(hm).string("hostName") != host {
								continue
							}
							cloned := maps.Clone(hm)
							for _, exp := range step.Exports {
								if val, ok := observation.Outputs[exp.Value]; ok {
									cloned[exp.Key] = val
									updated = true
								}
							}
							hostsList[idx] = cloned
						}
						if updated {
							entryCopy := maps.Clone(entry)
							entryCopy["value"] = hostsList
							work.inputs[inputKey] = entryCopy
						}
					}
				}
			}
		}
		return finish("success", "所有目标节点脚本执行成功")
	case "fail":
		return finish("fail", "存在脚本执行失败或退出码非零的节点")
	case "timeout":
		return finish("timeout", "模型脚本执行超时")
	}
	if !now.Before(order.Deadline) {
		return finish("timeout", "模型脚本执行超时")
	}
	if !reflect.DeepEqual(previous, observations) || task.string("status") != "running" {
		work.scriptSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", err
		}
		err = s.projectModelScript(ctx, tx, work, task, step, now)
	}
	return "running", err
}

func (s service) finishModelScript(ctx context.Context, tx *sql.Tx, work runtimeWork, task document, step modelScriptStep, state, message string, now time.Time) error {
	id := task.string("taskId")
	if state != "success" && step.Order != nil && len(step.Leases) > 0 && s.iacAgent.ModelScripts.Cancel != nil {
		if err := s.iacAgent.ModelScripts.Cancel(ctx, tx, *step.Order); err != nil {
			return modelFileBusinessError(err)
		}
	}
	step.Result, step.Message = state, message
	work.scriptSteps[id] = step
	if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
		return err
	}
	return s.projectModelScript(ctx, tx, work, task, step, now)
}

func (s service) projectModelScript(ctx context.Context, tx *sql.Tx, work runtimeWork, task document, step modelScriptStep, now time.Time) error {
	id := task.string("taskId")
	if step.Order == nil {
		_, err := finishControlStep(ctx, tx, work.appID, id, task, step.Result, step.Message, "endLog", now)
		return err
	}
	order := step.Order
	stamp := now.Format(timeFormat)
	if task.string("startDate") == "" || task.string("startDate") == "-" {
		task["startDate"] = stamp
	}
	state := "running"
	if step.Result != "" {
		state = step.Result
		task["endDate"] = stamp
	} else {
		delete(task, "endDate")
	}
	task["status"], task["scriptPhase"], task["scriptJobId"] = state, state, order.ID
	if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
		return err
	}
	for _, host := range order.Hosts {
		logID := resourceNetworkID("model-script-host-log-v1", id, host)
		observation := step.Observations[host]
		hostState := observation.State
		if hostState == "" {
			hostState = "queued"
		}
		if step.Result != "" && hostState != "success" && hostState != "fail" && hostState != "timeout" {
			hostState = step.Result
		}
		if hostState == "canceled" || hostState == "failed" {
			hostState = "fail"
		}
		msg := observation.Message
		if msg == "" {
			msg = step.Message
		}
		logDoc := document{
			"logId": logID, "taskId": id, "taskType": "script", "appId": work.appID,
			"hostName": host, "hostIp": order.Nodes[host].Address, "status": hostState,
			"startDate": task["startDate"], "endDate": stamp,
			"execResult": []document{{"time": stamp, "message": msg, "msg": msg, "status": hostState, "logType": "script"}},
		}
		if err := saveDocument(ctx, tx, taskLogFamily, logID, logDoc); err != nil {
			return err
		}
	}
	return nil
}

func (s service) expireStoppedModelScript(ctx context.Context, tx *sql.Tx, app string, job document, now time.Time) error {
	id := job.string("modelScriptPending")
	if id == "" {
		return nil
	}
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found {
		return err
	}
	step, ok := work.scriptSteps[id]
	if !ok || step.Order == nil || step.Result != "" {
		clearModelScriptSchedule(job, id)
		return nil
	}
	if now.Before(step.Order.Deadline) {
		return nil
	}
	task, err := readResourceJobTask(ctx, tx, app, job.string("jobId"), id)
	if err != nil {
		return err
	}
	clearModelScriptSchedule(job, id)
	return s.finishModelScript(ctx, tx, work, task, step, "timeout", "暂停期间模型脚本执行超时", now)
}

func (s service) retireRevokedModelScripts(ctx context.Context, tx *sql.Tx, app string, job document, now time.Time) error {
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found || len(work.scriptSteps) == 0 {
		return err
	}
	for id, step := range work.scriptSteps {
		if step.Result != "" || step.Order == nil {
			continue
		}
		task, err := readResourceJobTask(ctx, tx, app, job.string("jobId"), id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		clearModelScriptSchedule(job, id)
		if err := s.finishModelScript(ctx, tx, work, task, step, "fail", "脚本步骤的原部署权限已撤销", now); err != nil {
			return err
		}
	}
	return nil
}

func modelScriptStepLabel(step modelScriptStep) string {
	return fmt.Sprintf("script(%s)", step.Spec.string("scriptType"))
}
