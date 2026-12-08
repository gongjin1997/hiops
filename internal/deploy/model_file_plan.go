package deploy

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/httpx"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
)

type modelFileRequestKey struct{}

// Keep the initiating request alive only for approval within model admission.
// A worker or an imported template cannot supply a request through job data.
func modelDeploymentContext(r *http.Request) context.Context {
	return context.WithValue(r.Context(), modelFileRequestKey{}, r)
}

func modelFileSpec(point document) (document, error) {
	spec := document{}
	for _, key := range []string{"filePath", "targetPath", "execUser", "kittingFile"} {
		value, ok := point[key].(string)
		if !ok && point[key] != nil || len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
			return nil, modelError("模型文件字段无效")
		}
		spec[key] = value
	}
	hosts := point.string("hostInfos")
	if strings.TrimSpace(spec.string("filePath")) == "" || strings.TrimSpace(spec.string("targetPath")) == "" ||
		len(hosts) > 16384 || !hostParameter.MatchString(hosts) {
		return nil, modelError("模型文件须提供来源、目标路径及主机参数")
	}
	spec["hostInfos"] = hosts
	if raw := point.string("timeOut"); raw != "" {
		sec, err := strconv.Atoi(raw)
		if err != nil || sec < 1 || sec > 604800 {
			return nil, modelError("模型文件步骤超时时间无效")
		}
	}
	return spec, nil
}

func (s service) modelFileTransportReady() bool {
	f := s.iacAgent.ModelFiles
	return f.Bind != nil && f.Queue != nil && f.Observe != nil && f.Cancel != nil && f.Approve != nil
}

func modelFileBusinessError(err error) error {
	var rejected IACScriptRejection
	if errors.As(err, &rejected) {
		return modelError(rejected.Error())
	}
	return err
}

func modelFileContextField(text, actor, app string) string {
	return strings.NewReplacer("[userid]", actor, "[appid]", app).Replace(text)
}

func (s service) admitModelFilePlans(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*deploymentJob) (string, error) {
	if s.parameterApp != app || s.parameterEnvironment == "" || !s.modelFileTransportReady() {
		return "", modelError("本环境尚未启用模型文件分发")
	}
	allowed, err := s.canDeployStack(ctx, tx, actor, action, false)
	if err != nil {
		return "", err
	}
	if !allowed || s.iacAgent.Authorize == nil {
		return "", modelError("当前账号缺少本环境模型文件分发权限")
	}
	allowed, err = s.iacAgent.Authorize(ctx, tx, actor)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", modelError("当前账号缺少本环境模型文件分发权限")
	}
	rules := make(map[string]string)
	for key, r := range s.iacAgent.Files {
		if r.Source != stackConfigSource && r.Environment == s.parameterEnvironment && r.App == app && agentproto.ValidOperationPath(r.modelTarget()) {
			rules[key] = r.fingerprint()
		}
	}
	if len(rules) == 0 {
		return "", modelError("当前环境和应用尚未登记可分发文件")
	}
	var check func(*deploymentJob) error
	check = func(plan *deploymentJob) error {
		for _, st := range plan.steps {
			if st.child != nil {
				if err := check(st.child); err != nil {
					return err
				}
				continue
			}
			if st.point.string("stepType") != "sendFile" || st.point["disable"] == true {
				continue
			}
			spec, err := modelFileSpec(st.point)
			if err != nil {
				return err
			}
			source := modelFileContextField(spec.string("filePath"), actor, app)
			target := modelFileContextField(spec.string("targetPath"), actor, app)
			user := modelFileContextField(spec.string("execUser"), actor, app)
			if !strings.Contains(source+target+user, "${") && !hasDeploymentFunction(source+target+user) {
				if _, _, err = s.matchModelFile(rules, source, target, user); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, plan := range plans {
		if err := check(plan); err != nil {
			return "", err
		}
	}
	approval := s.modelFileApproval
	if approval == "" {
		r, _ := ctx.Value(modelFileRequestKey{}).(*http.Request)
		approval, err = s.iacAgent.ModelFiles.Approve(r, tx, s.parameterEnvironment, app, actor)
		if err != nil {
			return "", modelFileBusinessError(err)
		}
	}
	binding := modelFileBinding(s.parameterEnvironment, app)
	for _, plan := range plans {
		plan.fileBinding, plan.fileRules, plan.fileApproval = binding, rules, approval
	}
	return binding, nil
}

func (s service) matchModelFile(candidates map[string]string, source, destination, user string) (string, IACFileRule, error) {
	var selected string
	var found IACFileRule
	for key, original := range candidates {
		r, ok := s.iacAgent.Files[key]
		if !ok || r.Source == stackConfigSource || r.fingerprint() != original || r.App != s.parameterApp || r.Environment != s.parameterEnvironment || r.Destination != destination || user != "" && r.User != user || !agentproto.ValidOperationPath(r.modelTarget()) {
			continue
		}
		if strings.HasPrefix(source, httpx.LegacyFileScheme) && r.Source != "attachment" {
			continue
		}
		match := source == r.Reference
		if r.Source == "s3" && !strings.HasPrefix(source, httpx.LegacyFileScheme) && !strings.Contains(source, "://") {
			match = source[strings.LastIndexByte(source, ':')+1:] == r.Reference
		} else if r.Source == "local" {
			match = match || source == r.LocalFile
		}
		if !match {
			continue
		}
		if selected != "" {
			return "", found, modelError("模型文件匹配多条登记，请明确文件和执行账号")
		}
		selected, found = key, r
	}
	if selected == "" {
		return "", found, modelError("模型文件的来源、目标路径或执行账号未在本环境和应用登记")
	}
	return selected, found, nil
}

func (s service) resolveModelFileOrder(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step modelFileStep, now time.Time) (*ModelFileOrder, error) {
	spec := maps.Clone(step.Spec)
	tokens := elbHostToken.FindAllStringSubmatch(spec.string("hostInfos"), -1)
	if len(tokens) == 0 || len(tokens) > 256 {
		return nil, modelError("模型文件主机参数无效")
	}
	fields := []string{"filePath", "targetPath", "kittingFile", "execUser"}
	var expressions []string
	for _, t := range tokens {
		expressions = append(expressions, "${"+t[1]+"}")
	}
	for _, key := range fields {
		value := modelFileContextField(spec.string(key), work.actor, work.appID)
		spec[key] = value
		expressions = append(expressions, value)
	}
	values, err := s.loadDeploymentFields(ctx, tx, work.appID, job, run, work.inputs, expressions)
	if err != nil {
		return nil, err
	}
	for _, key := range fields {
		spec[key], err = values.text(spec.string(key), 4096)
		if err != nil {
			return nil, err
		}
	}
	rows, err := values.resourceHosts(tokens)
	if err != nil || len(rows) == 0 || len(rows) > 100 {
		return nil, modelError("无法解析当前部署作业的文件分发主机")
	}
	spec["hostInfos"] = rows
	order := &ModelFileOrder{ProtectedDefaults: work.protectedDefaults, Action: work.action, ModelJob: work.jobID, ModelTask: task.string("taskId"), RiskApproval: work.fileApproval, Deadline: now.Add(time.Duration(step.Timeout) * time.Second).UTC()}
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
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: work.appID, Actor: work.actor, StepType: "sendFile"}
	spec, err = resolveDeploymentFunctions(ctx, spec, scope, resolver)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, modelError("无法解析文件步骤的部署函数或无读取权限")
	}
	for _, key := range fields {
		if len(spec.string(key)) > 4096 {
			return nil, modelError("模型文件字段过长")
		}
	}
	key, rule, err := s.matchModelFile(work.fileRules, spec.string("filePath"), spec.string("targetPath"), spec.string("execUser"))
	if err != nil {
		return nil, err
	}
	rows = spec.objects("hostInfos")
	names := make([]any, len(rows))
	for i, row := range rows {
		names[i] = row.string("hostName")
	}
	hosts, err := readIACHosts(names)
	if err != nil {
		return nil, err
	}
	nodes, err := s.iacAgent.ModelFiles.Bind(ctx, tx, s.parameterEnvironment, work.appID, work.actor, work.action, hosts)
	if err != nil {
		return nil, modelFileBusinessError(err)
	}
	if len(nodes) != len(hosts) {
		return nil, modelError("文件目标主机未在当前环境登记或授权已变化")
	}
	for _, row := range rows {
		name, address := row.string("hostName"), row.string("ip")
		node, ok := nodes[name]
		if !ok || node.Binding == "" || address != "" && address != node.Address {
			return nil, modelError("文件目标主机地址与当前环境登记不一致")
		}
	}
	mode, err := strconv.ParseUint(rule.Mode, 8, 16)
	if err != nil {
		return nil, modelError("文件登记权限无效")
	}
	order.IACFileHandoff = IACFileHandoff{IACAgentBatch: IACAgentBatch{ID: ModelFileTransportPrefix + uuid(), Environment: s.parameterEnvironment, App: work.appID, Actor: work.actor, Hosts: hosts, Nodes: nodes, Timeout: step.Timeout}, Target: rule.modelTarget(), User: rule.User, SHA256: rule.SHA256, Mode: uint32(mode)}
	order.Registration, order.Binding = key, rule.fingerprint()
	return order, nil
}
