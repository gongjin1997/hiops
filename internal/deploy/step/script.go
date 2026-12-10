package step

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"

	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
)

func ModelScriptBinding(env, app string) string {
	return contract.ModelScriptPrefix + contract.ResourceNetworkID(env, app)
}

func ModelScriptGraphBinding(job contract.Document, steps []contract.Document) string {
	return runconfig.DeploymentGraphBinding("model-script-graph-v1", job, steps)
}

func (s Service) ModelScriptTransportReady() bool {
	t := s.IACAgent.ModelScripts
	return t.Bind != nil && t.Approve != nil && t.Queue != nil && t.Observe != nil && t.Cancel != nil
}

func ModelScriptSpec(point contract.Document) (contract.Document, []contract.ModelScriptExport, error) {
	script, ok := point["script"].(string)
	if !ok || len(strings.TrimSpace(script)) == 0 || len(script) > 64<<10 || strings.ContainsRune(script, '\x00') {
		return nil, nil, contract.ModelError("模型脚本步骤缺少有效 script 内容")
	}
	scriptType := strings.ToLower(strings.TrimSpace(point.String("scriptType")))
	if scriptType == "" {
		scriptType = "sh"
	}
	if scriptType != "sh" && scriptType != "shell" && scriptType != "python" && scriptType != "python3" {
		return nil, nil, contract.ModelError("模型脚本步骤类型无效")
	}
	execUser := strings.TrimSpace(point.String("execUser"))
	if len(execUser) > 256 || strings.ContainsAny(execUser, "\x00\r\n") {
		return nil, nil, contract.ModelError("模型脚本执行账号无效")
	}
	if execUser != "" && !strings.Contains(execUser, "${") && !runconfig.HasDeploymentFunction(execUser) && !contract.IACFileUserRegex.MatchString(execUser) {
		return nil, nil, contract.ModelError("模型脚本执行账号格式无效")
	}
	spec := contract.Document{"script": script, "scriptType": scriptType, "execUser": execUser}
	if rawHosts, exists := point["hosts"]; exists && rawHosts != nil {
		hosts, err := contract.ReadIACHosts(rawHosts)
		if err != nil {
			return nil, nil, err
		}
		list := make([]any, len(hosts))
		for i, h := range hosts {
			list[i] = h
		}
		spec["hosts"] = list
	} else {
		hostInfos := strings.TrimSpace(point.String("hostInfos"))
		if hostInfos == "" || len(hostInfos) > 16384 || strings.ContainsAny(hostInfos, "\x00\r\n") {
			return nil, nil, contract.ModelError("模型脚本步骤须提供主机参数 hostInfos 或 hosts")
		}
		spec["hostInfos"] = hostInfos
	}
	if raw := point.String("timeOut"); raw != "" {
		sec, err := strconv.Atoi(raw)
		if err != nil || sec < 1 || sec > 604800 {
			return nil, nil, contract.ModelError("模型脚本步骤超时时间无效")
		}
	}
	if rawParams := point.Objects("scriptParams"); len(rawParams) > 0 {
		if len(rawParams) > 64 {
			return nil, nil, contract.ModelError("模型脚本参数 scriptParams 数量过多")
		}
		paramList := make([]any, 0, len(rawParams))
		seenParam := map[string]bool{}
		for _, item := range rawParams {
			k := strings.TrimSpace(item.String("key"))
			v := item.String("value")
			if k == "" || len(k) > 64 || seenParam[k] || len(v) > 2048 || strings.ContainsAny(k+v, "\x00\r\n") {
				return nil, nil, contract.ModelError("模型脚本参数 scriptParams 键无效或重复")
			}
			seenParam[k] = true
			paramList = append(paramList, contract.Document{"key": k, "value": v})
		}
		spec["scriptParams"] = paramList
	}
	var exports []contract.ModelScriptExport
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
				d := contract.Document(item)
				key = strings.TrimSpace(d.String("key"))
				val = strings.TrimSpace(d.String("value"))
				if val == "" {
					val = key
				}
			default:
				return nil, nil, contract.ModelError("模型脚本导出参数 exportParams 格式无效")
			}
			if key == "" || len(key) > 128 || seenKey[key] {
				return nil, nil, contract.ModelError("模型脚本导出参数 exportParams 键无效或重复")
			}
			seenKey[key] = true
			exports = append(exports, contract.ModelScriptExport{Key: key, Value: val})
			if !slices.Contains(names, val) {
				names = append(names, val)
			}
		}
	}
	if len(names) > 0 && !agentproto.ValidIACScriptNames(names) {
		return nil, nil, contract.ModelError("模型脚本导出变量名无效")
	}
	return spec, exports, nil
}

func (s Service) AdmitModelScriptPlans(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*contract.DeploymentJob) (string, error) {
	if s.ParameterApp != app || s.ParameterEnvironment == "" || !s.ModelScriptTransportReady() {
		return "", contract.ModelError("本环境尚未启用模型脚本执行")
	}
	allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, actor, action, false)
	if err != nil {
		return "", err
	}
	if !allowed || s.IACAgent.Authorize == nil {
		return "", contract.ModelError("当前账号缺少本环境模型脚本执行权限")
	}
	allowed, err = s.IACAgent.Authorize(ctx, tx, actor)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", contract.ModelError("当前账号缺少本环境模型脚本执行权限")
	}
	r := modelfile.RequestFromContext(ctx)
	approval, err := s.IACAgent.ModelScripts.Approve(r, tx, s.ParameterEnvironment, app, actor)
	if err != nil {
		return "", modelfile.ModelFileBusinessError(err)
	}
	binding := ModelScriptBinding(s.ParameterEnvironment, app)
	for _, plan := range plans {
		plan.ScriptBinding, plan.ScriptApproval = binding, approval
	}
	return binding, nil
}

func clearModelScriptSchedule(job contract.Document, taskID string) {
	if job.String("modelScriptPending") == taskID {
		delete(job, "modelScriptPending")
		delete(job, "modelScriptCheckAt")
	}
}

func (s Service) resolveModelScriptOrder(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, job, task, run contract.Document, step contract.ModelScriptStep, now time.Time) (*contract.ModelScriptOrder, error) {
	spec := maps.Clone(step.Spec)
	var expressions []string
	var tokens [][]string
	if spec["hosts"] == nil {
		hostInfos := spec.String("hostInfos")
		tokens = runconfig.ELBHostToken.FindAllStringSubmatch(hostInfos, -1)
		for _, t := range tokens {
			expressions = append(expressions, "${"+t[1]+"}")
		}
	}
	for _, key := range []string{"script", "execUser"} {
		val := modelfile.ModelFileContextField(spec.String(key), work.Actor, work.AppID)
		spec[key] = val
		expressions = append(expressions, val)
	}
	scriptParams := spec.Objects("scriptParams")
	for _, p := range scriptParams {
		expressions = append(expressions, modelfile.ModelFileContextField(p.String("value"), work.Actor, work.AppID))
	}
	values, err := runconfig.New(s.Service).LoadDeploymentFields(ctx, tx, work.AppID, job, run, work.Inputs, expressions)
	if err != nil {
		return nil, err
	}
	resolvedParams := map[string]string{}
	for _, p := range scriptParams {
		k := strings.TrimSpace(p.String("key"))
		v, perr := values.Text(modelfile.ModelFileContextField(p.String("value"), work.Actor, work.AppID), 2048)
		if perr != nil {
			return nil, perr
		}
		if k == "HIOPS_BUILTIN_SECRET_PASS" && v != "" {
			plain, decErr := contract.DecryptDeploymentSecret(v, s.ConfigWorkKey)
			if decErr != nil {
				return nil, decErr
			}
			v = plain
		}
		if v != "" {
			resolvedParams[k] = v
		}
	}
	scriptText, err := values.Text(spec.String("script"), 64<<10)
	if err != nil || len(strings.TrimSpace(scriptText)) == 0 {
		return nil, contract.ModelError("无法解析模型脚本步骤的脚本内容")
	}
	execUser, err := values.Text(spec.String("execUser"), 256)
	if err != nil {
		return nil, err
	}
	spec["script"], spec["execUser"] = scriptText, execUser

	order := &contract.ModelScriptOrder{
		ProtectedDefaults: work.ProtectedDefaults,
		Action:            work.Action,
		ModelJob:          work.JobID,
		ModelTask:         task.String("taskId"),
		RiskApproval:      work.ScriptApproval,
		Deadline:          now.Add(time.Duration(step.Timeout) * time.Second).UTC(),
	}
	resolver := runconfig.New(s.Service).DeploymentFunctionResolver(tx)
	dictionary, global := resolver.Dictionary, resolver.GlobalParameter
	resolver.Dictionary = func(ctx context.Context, scope runconfig.DeploymentFunctionScope, code string) (*string, error) {
		order.Dictionary = true
		return dictionary(ctx, scope, code)
	}
	resolver.GlobalParameter = func(ctx context.Context, scope runconfig.DeploymentFunctionScope, code string) (*string, error) {
		order.Global = true
		return global(ctx, scope, code)
	}
	scope := runconfig.DeploymentFunctionScope{Environment: s.ParameterEnvironment, App: work.AppID, Actor: work.Actor, StepType: "script"}
	spec, err = runconfig.ResolveDeploymentFunctions(ctx, spec, scope, resolver)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, contract.ModelError("无法解析脚本步骤的部署函数或无读取权限")
	}
	scriptText = spec.String("script")
	execUser = strings.TrimSpace(spec.String("execUser"))
	if execUser == "" {
		execUser = "root"
	}
	if !contract.IACFileUserRegex.MatchString(execUser) {
		return nil, contract.ModelError("解析后的模型脚本执行账号无效")
	}

	var hosts []string
	var expectedIPs map[string]string
	if rawHosts := spec["hosts"]; rawHosts != nil {
		hosts, err = contract.ReadIACHosts(rawHosts)
		if err != nil {
			return nil, err
		}
	} else if len(tokens) > 0 {
		rows, rerr := values.ResourceHosts(tokens)
		if rerr != nil || len(rows) == 0 || len(rows) > 100 {
			return nil, contract.ModelError("无法解析模型脚本步骤的目标主机")
		}
		names := make([]any, len(rows))
		expectedIPs = make(map[string]string, len(rows))
		for i, row := range rows {
			name := row.String("hostName")
			names[i] = name
			if ip := row.String("ip"); ip != "" {
				expectedIPs[name] = ip
			}
		}
		hosts, err = contract.ReadIACHosts(names)
		if err != nil {
			return nil, err
		}
	} else {
		rawList := strings.Split(spec.String("hostInfos"), ",")
		names := make([]any, 0, len(rawList))
		for _, item := range rawList {
			if item = strings.TrimSpace(item); item != "" {
				names = append(names, item)
			}
		}
		hosts, err = contract.ReadIACHosts(names)
		if err != nil {
			return nil, err
		}
	}

	nodes, err := s.IACAgent.ModelScripts.Bind(ctx, tx, s.ParameterEnvironment, work.AppID, work.Actor, work.Action, hosts)
	if err != nil {
		return nil, modelfile.ModelFileBusinessError(err)
	}
	if len(nodes) != len(hosts) {
		return nil, contract.ModelError("脚本目标主机未在当前环境登记或授权已变化")
	}
	for name, addr := range expectedIPs {
		if node, ok := nodes[name]; !ok || node.Binding == "" || (addr != "" && addr != node.Address) {
			return nil, contract.ModelError("脚本目标主机地址与当前环境登记不一致")
		}
	}
	var outputs []string
	for _, exp := range step.Exports {
		if !slices.Contains(outputs, exp.Value) {
			outputs = append(outputs, exp.Value)
		}
	}
	slices.Sort(outputs)
	order.IACAgentBatch = contract.IACAgentBatch{
		ID: contract.ModelScriptTransportPrefix + contract.UUID(), Environment: s.ParameterEnvironment, App: work.AppID,
		Actor: work.Actor, Hosts: hosts, Nodes: nodes, Timeout: step.Timeout,
	}
	order.User = execUser
	order.ScriptType = spec.String("scriptType")
	order.Script = scriptText
	order.Digest = contract.IACScriptDigest(scriptText)
	if len(resolvedParams) > 0 {
		order.Parameters = resolvedParams
	}
	order.Outputs = outputs
	return order, nil
}

func modelScriptOutcome(order contract.ModelScriptOrder, results map[string]contract.ModelScriptObservation) string {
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

func (s Service) AdvanceModelScript(ctx context.Context, tx *sql.Tx, job, task, run contract.Document, now time.Time) (string, error) {
	app, id := job.String("appId"), task.String("taskId")
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found {
		return "", err
	}
	step, ok := work.ScriptSteps[id]
	taskKind := task.String("taskType")
	allowedTaskKind := taskKind == "script" || contract.IsBuiltinScriptStep(taskKind) || taskKind == "sendAPI"
	if !ok || work.Actor != job.String("createBy") || step.ModelID != job.String("amId") || !allowedTaskKind || !runconfig.ModelTaskMember(job, id, taskKind) {
		return "", nil
	}
	finish := func(state, message string) (string, error) {
		clearModelScriptSchedule(job, id)
		err := s.finishModelScript(ctx, tx, work, task, step, state, message, now)
		return state, err
	}
	if step.Disabled {
		if step.Result == "success" && task.String("status") == "success" {
			return "success", nil
		}
		return finish("success", "步骤已禁用，跳过")
	}
	if work.ScriptBinding == "" || work.ScriptGraph != ModelScriptGraphBinding(job, job.Objects("taskList")) {
		return "", nil
	}
	if step.Result != "" {
		clearModelScriptSchedule(job, id)
		if task.String("status") != step.Result {
			if err := s.projectModelScript(ctx, tx, work, task, step, now); err != nil {
				return "", err
			}
		}
		return step.Result, nil
	}
	if !s.ModelScriptTransportReady() || work.ScriptBinding != ModelScriptBinding(s.ParameterEnvironment, app) {
		return finish("fail", "模型脚本执行环境或登记已变更")
	}
	allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, work.Actor, work.Action, true)
	if err != nil {
		return "", err
	}
	if !allowed {
		return finish("fail", "脚本步骤的原部署权限已撤销")
	}
	if step.Order == nil {
		order, err := s.resolveModelScriptOrder(ctx, tx, work, job, task, run, step, now)
		var business contract.ModelError
		if errors.As(err, &business) {
			return finish("fail", business.Error())
		}
		if err != nil {
			return "", err
		}
		leases, err := s.IACAgent.ModelScripts.Queue(ctx, tx, *order)
		err = modelfile.ModelFileBusinessError(err)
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
		work.ScriptSteps[id] = step
		job["modelScriptPending"], job["modelScriptCheckAt"] = id, contract.WorkerTimestamp(order.Deadline)
		if err = runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
			return "", err
		}
		if err = s.projectModelScript(ctx, tx, work, task, step, now); err != nil {
			return "", err
		}
		return "running", nil
	}
	order := step.Order
	job["modelScriptPending"], job["modelScriptCheckAt"] = id, contract.WorkerTimestamp(order.Deadline)
	observations, err := s.IACAgent.ModelScripts.Observe(ctx, tx, *order, step.Leases)
	err = modelfile.ModelFileBusinessError(err)
	var business contract.ModelError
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
						work.Inputs[exp.Key] = contract.Document{"key": exp.Key, "value": val, "type": "string"}
					}
				}
				// Mirror Java CheckJobIdService.outputScriptParams: write exported
				// variables onto matching per-host objects inside type=="hosts" inputs.
				if len(observation.Outputs) > 0 {
					for inputKey, entry := range work.Inputs {
						if !strings.EqualFold(entry.String("type"), "hosts") {
							continue
						}
						hostsList, ok := entry["value"].([]any)
						if !ok {
							continue
						}
						updated := false
						for idx, rawHost := range hostsList {
							hm, ok := rawHost.(map[string]any)
							if !ok || contract.Document(hm).String("hostName") != host {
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
							work.Inputs[inputKey] = entryCopy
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
	if !reflect.DeepEqual(previous, observations) || task.String("status") != "running" {
		work.ScriptSteps[id] = step
		if err := runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
			return "", err
		}
		err = s.projectModelScript(ctx, tx, work, task, step, now)
	}
	return "running", err
}

func (s Service) finishModelScript(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, task contract.Document, step contract.ModelScriptStep, state, message string, now time.Time) error {
	id := task.String("taskId")
	if state != "success" && step.Order != nil && len(step.Leases) > 0 && s.IACAgent.ModelScripts.Cancel != nil {
		if err := s.IACAgent.ModelScripts.Cancel(ctx, tx, *step.Order); err != nil {
			return modelfile.ModelFileBusinessError(err)
		}
	}
	step.Result, step.Message = state, message
	work.ScriptSteps[id] = step
	if err := runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
		return err
	}
	return s.projectModelScript(ctx, tx, work, task, step, now)
}

func (s Service) projectModelScript(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, task contract.Document, step contract.ModelScriptStep, now time.Time) error {
	id := task.String("taskId")
	if step.Order == nil {
		_, err := runconfig.FinishControlStep(ctx, tx, work.AppID, id, task, step.Result, step.Message, "endLog", now)
		return err
	}
	order := step.Order
	stamp := now.Format(contract.TimeFormat)
	if task.String("startDate") == "" || task.String("startDate") == "-" {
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
	if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, id, task); err != nil {
		return err
	}
	for _, host := range order.Hosts {
		logID := contract.ResourceNetworkID("model-script-host-log-v1", id, host)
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
		logDoc := contract.Document{
			"logId": logID, "taskId": id, "taskType": "script", "appId": work.AppID,
			"hostName": host, "hostIp": order.Nodes[host].Address, "status": hostState,
			"startDate": task["startDate"], "endDate": stamp,
			"execResult": []contract.Document{{"time": stamp, "message": msg, "msg": msg, "status": hostState, "logType": "script"}},
		}
		if err := contract.SaveDocument(ctx, tx, contract.TaskLogFamily, logID, logDoc); err != nil {
			return err
		}
	}
	return nil
}

func (s Service) ExpireStoppedModelScript(ctx context.Context, tx *sql.Tx, app string, job contract.Document, now time.Time) error {
	id := job.String("modelScriptPending")
	if id == "" {
		return nil
	}
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found {
		return err
	}
	step, ok := work.ScriptSteps[id]
	if !ok || step.Order == nil || step.Result != "" {
		clearModelScriptSchedule(job, id)
		return nil
	}
	if now.Before(step.Order.Deadline) {
		return nil
	}
	task, err := runconfig.ReadResourceJobTask(ctx, tx, app, job.String("jobId"), id)
	if err != nil {
		return err
	}
	clearModelScriptSchedule(job, id)
	return s.finishModelScript(ctx, tx, work, task, step, "timeout", "暂停期间模型脚本执行超时", now)
}

func (s Service) RetireRevokedModelScripts(ctx context.Context, tx *sql.Tx, app string, job contract.Document, now time.Time) error {
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found || len(work.ScriptSteps) == 0 {
		return err
	}
	for id, step := range work.ScriptSteps {
		if step.Result != "" || step.Order == nil {
			continue
		}
		task, err := runconfig.ReadResourceJobTask(ctx, tx, app, job.String("jobId"), id)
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

func modelScriptStepLabel(step contract.ModelScriptStep) string {
	return fmt.Sprintf("script(%s)", step.Spec.String("scriptType"))
}
