package modelfile

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/httpx"
)

type modelFileRequestKey struct{}

// ModelDeploymentContext keeps the initiating request alive only for approval
// within model admission. A worker or an imported template cannot supply a
// request through job data.
func ModelDeploymentContext(r *http.Request) context.Context {
	return context.WithValue(r.Context(), modelFileRequestKey{}, r)
}

// RequestFromContext extracts the initiating HTTP request stored by ModelDeploymentContext.
func RequestFromContext(ctx context.Context) *http.Request {
	r, _ := ctx.Value(modelFileRequestKey{}).(*http.Request)
	return r
}

func ModelFileSpec(point contract.Document) (contract.Document, error) {
	spec := contract.Document{}
	for _, key := range []string{"filePath", "targetPath", "execUser", "kittingFile"} {
		value, ok := point[key].(string)
		if !ok && point[key] != nil || len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
			return nil, contract.ModelError("模型文件字段无效")
		}
		spec[key] = value
	}
	hosts := point.String("hostInfos")
	if strings.TrimSpace(spec.String("filePath")) == "" || strings.TrimSpace(spec.String("targetPath")) == "" ||
		len(hosts) > 16384 || !contract.HostParameterRegex.MatchString(hosts) {
		return nil, contract.ModelError("模型文件须提供来源、目标路径及主机参数")
	}
	spec["hostInfos"] = hosts
	if raw := point.String("timeOut"); raw != "" {
		sec, err := strconv.Atoi(raw)
		if err != nil || sec < 1 || sec > 604800 {
			return nil, contract.ModelError("模型文件步骤超时时间无效")
		}
	}
	return spec, nil
}

func (s Service) ModelFileTransportReady() bool {
	f := s.IACAgent.ModelFiles
	return f.Bind != nil && f.Queue != nil && f.Observe != nil && f.Cancel != nil && f.Approve != nil
}

func ModelFileBusinessError(err error) error {
	var rejected contract.IACScriptRejection
	if errors.As(err, &rejected) {
		return contract.ModelError(rejected.Error())
	}
	return err
}

func ModelFileContextField(text, actor, app string) string {
	return strings.NewReplacer("[userid]", actor, "[appid]", app).Replace(text)
}

func (s Service) AdmitModelFilePlans(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*contract.DeploymentJob) (string, error) {
	if s.ParameterApp != app || s.ParameterEnvironment == "" || !s.ModelFileTransportReady() {
		return "", contract.ModelError("本环境尚未启用模型文件分发")
	}
	allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, actor, action, false)
	if err != nil {
		return "", err
	}
	if !allowed || s.IACAgent.Authorize == nil {
		return "", contract.ModelError("当前账号缺少本环境模型文件分发权限")
	}
	allowed, err = s.IACAgent.Authorize(ctx, tx, actor)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", contract.ModelError("当前账号缺少本环境模型文件分发权限")
	}
	rules := make(map[string]string)
	for key, r := range s.IACAgent.Files {
		if r.Source != contract.StackConfigSource && r.Environment == s.ParameterEnvironment && r.App == app && agentproto.ValidOperationPath(r.ModelTarget()) {
			rules[key] = r.Fingerprint()
		}
	}
	if len(rules) == 0 {
		return "", contract.ModelError("当前环境和应用尚未登记可分发文件")
	}
	var check func(*contract.DeploymentJob) error
	check = func(plan *contract.DeploymentJob) error {
		for _, st := range plan.Steps {
			if st.Child != nil {
				if err := check(st.Child); err != nil {
					return err
				}
				continue
			}
			if st.Point.String("stepType") != "sendFile" || st.Point["disable"] == true {
				continue
			}
			spec, err := ModelFileSpec(st.Point)
			if err != nil {
				return err
			}
			source := ModelFileContextField(spec.String("filePath"), actor, app)
			target := ModelFileContextField(spec.String("targetPath"), actor, app)
			user := ModelFileContextField(spec.String("execUser"), actor, app)
			if !strings.Contains(source+target+user, "${") && !runconfig.HasDeploymentFunction(source+target+user) {
				if _, _, err = s.MatchModelFile(rules, source, target, user); err != nil {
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
	approval := s.ModelFileApproval
	if approval == "" {
		r := RequestFromContext(ctx)
		approval, err = s.IACAgent.ModelFiles.Approve(r, tx, s.ParameterEnvironment, app, actor)
		if err != nil {
			return "", ModelFileBusinessError(err)
		}
	}
	binding := ModelFileBinding(s.ParameterEnvironment, app)
	for _, plan := range plans {
		plan.FileBinding, plan.FileRules, plan.FileApproval = binding, rules, approval
	}
	return binding, nil
}

func (s Service) MatchModelFile(candidates map[string]string, source, destination, user string) (string, contract.IACFileRule, error) {
	var selected string
	var found contract.IACFileRule
	for key, original := range candidates {
		r, ok := s.IACAgent.Files[key]
		if !ok || r.Source == contract.StackConfigSource || r.Fingerprint() != original || r.App != s.ParameterApp || r.Environment != s.ParameterEnvironment || r.Destination != destination || user != "" && r.User != user || !agentproto.ValidOperationPath(r.ModelTarget()) {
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
			return "", found, contract.ModelError("模型文件匹配多条登记，请明确文件和执行账号")
		}
		selected, found = key, r
	}
	if selected == "" {
		return "", found, contract.ModelError("模型文件的来源、目标路径或执行账号未在本环境和应用登记")
	}
	return selected, found, nil
}

func (s Service) ResolveModelFileOrder(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, job, task, run contract.Document, step contract.ModelFileStep, now time.Time) (*contract.ModelFileOrder, error) {
	spec := maps.Clone(step.Spec)
	tokens := runconfig.ELBHostToken.FindAllStringSubmatch(spec.String("hostInfos"), -1)
	if len(tokens) == 0 || len(tokens) > 256 {
		return nil, contract.ModelError("模型文件主机参数无效")
	}
	fields := []string{"filePath", "targetPath", "kittingFile", "execUser"}
	var expressions []string
	for _, t := range tokens {
		expressions = append(expressions, "${"+t[1]+"}")
	}
	for _, key := range fields {
		value := ModelFileContextField(spec.String(key), work.Actor, work.AppID)
		spec[key] = value
		expressions = append(expressions, value)
	}
	rc := runconfig.New(s.Service)
	values, err := rc.LoadDeploymentFields(ctx, tx, work.AppID, job, run, work.Inputs, expressions)
	if err != nil {
		return nil, err
	}
	for _, key := range fields {
		spec[key], err = values.Text(spec.String(key), 4096)
		if err != nil {
			return nil, err
		}
	}
	rows, err := values.ResourceHosts(tokens)
	if err != nil || len(rows) == 0 || len(rows) > 100 {
		return nil, contract.ModelError("无法解析当前部署作业的文件分发主机")
	}
	spec["hostInfos"] = rows
	order := &contract.ModelFileOrder{ProtectedDefaults: work.ProtectedDefaults, Action: work.Action, ModelJob: work.JobID, ModelTask: task.String("taskId"), RiskApproval: work.FileApproval, Deadline: now.Add(time.Duration(step.Timeout) * time.Second).UTC()}
	resolver := rc.DeploymentFunctionResolver(tx)
	dictionary, global := resolver.Dictionary, resolver.GlobalParameter
	resolver.Dictionary = func(ctx context.Context, scope runconfig.DeploymentFunctionScope, code string) (*string, error) {
		order.Dictionary = true
		return dictionary(ctx, scope, code)
	}
	resolver.GlobalParameter = func(ctx context.Context, scope runconfig.DeploymentFunctionScope, code string) (*string, error) {
		order.Global = true
		return global(ctx, scope, code)
	}
	scope := runconfig.DeploymentFunctionScope{Environment: s.ParameterEnvironment, App: work.AppID, Actor: work.Actor, StepType: "sendFile"}
	spec, err = runconfig.ResolveDeploymentFunctions(ctx, spec, scope, resolver)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, contract.ModelError("无法解析文件步骤的部署函数或无读取权限")
	}
	for _, key := range fields {
		if len(spec.String(key)) > 4096 {
			return nil, contract.ModelError("模型文件字段过长")
		}
	}
	key, rule, err := s.MatchModelFile(work.FileRules, spec.String("filePath"), spec.String("targetPath"), spec.String("execUser"))
	if err != nil {
		return nil, err
	}
	rows = spec.Objects("hostInfos")
	names := make([]any, len(rows))
	for i, row := range rows {
		names[i] = row.String("hostName")
	}
	hosts, err := contract.ReadIACHosts(names)
	if err != nil {
		return nil, err
	}
	nodes, err := s.IACAgent.ModelFiles.Bind(ctx, tx, s.ParameterEnvironment, work.AppID, work.Actor, work.Action, hosts)
	if err != nil {
		return nil, ModelFileBusinessError(err)
	}
	if len(nodes) != len(hosts) {
		return nil, contract.ModelError("文件目标主机未在当前环境登记或授权已变化")
	}
	for _, row := range rows {
		name, address := row.String("hostName"), row.String("ip")
		node, ok := nodes[name]
		if !ok || node.Binding == "" || address != "" && address != node.Address {
			return nil, contract.ModelError("文件目标主机地址与当前环境登记不一致")
		}
	}
	mode, err := strconv.ParseUint(rule.Mode, 8, 16)
	if err != nil {
		return nil, contract.ModelError("文件登记权限无效")
	}
	order.IACFileHandoff = contract.IACFileHandoff{IACAgentBatch: contract.IACAgentBatch{ID: contract.ModelFileTransportPrefix + contract.UUID(), Environment: s.ParameterEnvironment, App: work.AppID, Actor: work.Actor, Hosts: hosts, Nodes: nodes, Timeout: step.Timeout}, Target: rule.ModelTarget(), User: rule.User, SHA256: rule.SHA256, Mode: uint32(mode)}
	order.Registration, order.Binding = key, rule.Fingerprint()
	return order, nil
}
