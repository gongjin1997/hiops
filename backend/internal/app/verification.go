package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/deploy/step"
	execpkg "hiops/internal/exec"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops/scriptread"
)

func (s *Server) dispatchKernelServiceCheck(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in workflow.VerificationInput
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("serviceCheck 输入解析失败: %w", err)
	}
	if req.EnvID == "" || in.EnvID != req.EnvID {
		return execution.DispatchResult{}, errors.New("服务检查与执行记录的环境不一致")
	}
	targetKind := in.TargetKind
	if targetKind == "" || targetKind != req.TargetKind {
		return execution.DispatchResult{}, errors.New("服务检查与计划中的目标类型不一致")
	}
	if in.ProjectID == "" {
		return execution.DispatchResult{}, errors.New("服务检查缺少交付工程")
	}
	params, err := s.Sites.StepParameters(ctx, req, site.ParameterSource{
		Product: in.Product, VersionID: in.VersionID, Version: in.Version, ServiceName: in.ServiceName, SnapshotID: in.ParamSnapshotID, VerifyProjectID: in.ProjectID,
	})
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if targetKind == execution.TargetHost {
		scriptEnvironment{action: "check", product: in.Product, service: in.ServiceName, version: in.Version, host: req.TargetKey, source: workflow.HostSource{Port: in.Port}}.apply(params)
	}
	target, missing := version.ExpandParams(in.Check.Target, params)
	kind, execSide := in.Check.Kind, in.Check.Execution

	complete := func(out workflow.CheckOutcome) (execution.DispatchResult, error) {
		raw, _ := json.Marshal(out)
		status := execution.StatusFailed
		if out.Passed {
			status = execution.StatusSucceeded
		}
		return execution.DispatchResult{Done: true, Status: status, Output: raw, Message: out.Message}, nil
	}
	failOutcome := func(msg string) (execution.DispatchResult, error) {
		out := workflow.CheckOutcome{
			Name:      in.Check.Name,
			Kind:      in.Check.Kind,
			Execution: in.Check.Execution,
			Target:    target,
			Passed:    false,
			Message:   msg,
		}
		return complete(out)
	}

	if !in.Check.AppliesTo(targetKind) {
		return failOutcome("检查与当前部署方式不匹配")
	}
	if in.Check.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(in.Check.TimeoutSeconds)*time.Second)
		defer cancel()
	}
	if len(missing) > 0 {
		return failOutcome("检查目标引用了未定义或为空的参数：" + strings.Join(missing, "、"))
	}

	platform := func() (execution.DispatchResult, error) {
		def, err := networkCheck(in.Check, target)
		if err != nil {
			return failOutcome(err.Error())
		}
		res := observe.DefaultPlatformRunner().ExecuteAttempt(ctx, def, req.AttemptNo)
		return complete(workflow.CheckOutcome{Name: def.Name, Kind: kind, Execution: def.Executor, Target: target,
			Passed: res.Verdict == observe.VerdictPassed, LatencyMS: res.DurationMS, Message: res.Message})
	}

	if targetKind != execution.TargetHost && execSide == observe.ExecutorNode {
		switch targetKind {
		case execution.TargetContainer:
			return failOutcome("容器服务不支持该检查种类，请使用工作负载或平台 HTTP、TCP 检查")
		case execution.TargetDatabase:
			return failOutcome("数据库服务不支持该检查种类，请使用连接或平台 TCP 检查")
		default:
			return failOutcome("外部依赖只支持平台 HTTP、TCP 检查")
		}
	}
	if targetKind == execution.TargetContainer {
		switch kind {
		case "workload":
			if req.TargetKey != step.ContainerTargetKey(in.Product, in.ServiceName) || in.VersionID == "" || in.RenderDigest == "" {
				return failOutcome("无法确认容器服务的部署记录")
			}
			source := k8s.WorkloadSource{
				EnvID: req.EnvID, Product: in.Product, Service: in.ServiceName, VersionID: in.VersionID,
				ExecutionID: in.DeploymentRunID, RenderDigest: in.RenderDigest, Replicas: in.ExpectedReplicas,
			}
			start := time.Now()
			result, err := source.Read(ctx, s.DB, s.options.Delivery.CredentialKey, target)
			if err != nil {
				if rejection, ok := errors.AsType[httpx.Rejection](err); ok {
					return failOutcome(rejection.Error())
				}
				return failOutcome("无法读取集群工作负载，请检查集群连接和读取权限")
			}
			for _, item := range result.Items {
				workload := item.Applied
				name := workload.Kind + "/" + workload.Namespace + "/" + workload.Name
				if item.Current == nil {
					return failOutcome("集群中未找到工作负载 " + name)
				}
				if item.Failed {
					return failOutcome("容器任务已失败 " + name)
				}
				if !item.Ready {
					return failOutcome(fmt.Sprintf("工作负载 %s 未就绪，当前 %d/%d", name, item.Current.ReadyReplicas, item.Current.DesiredReplicas))
				}
				if len(result.Items) == 1 {
					target = name
				}
			}
			return complete(workflow.CheckOutcome{Name: in.Check.Name, Kind: kind, Execution: "platform", Target: target, Passed: true,
				Message: fmt.Sprintf("已核对本次部署的 %d 个工作负载，全部就绪", len(result.Items)), LatencyMS: time.Since(start).Milliseconds()})
		case "http", "tcp":
			return platform()
		default:
			return failOutcome(fmt.Sprintf("容器服务不支持该检查种类：%s", in.Check.Kind))
		}
	}

	if targetKind == execution.TargetDatabase {
		switch kind {
		case "tcp":
			return platform()
		case "connection":
			target, err = site.DatabaseName(in.Product, req.TargetKey)
			if err != nil || in.Connection.Name == "" {
				return failOutcome("数据库目标与工程声明不符")
			}
			c, err := s.registeredDatabase(ctx, req, target)
			if err != nil || c.Ping(ctx) != nil {
				return failOutcome("本环境登记的数据库连接检查失败")
			}
			return complete(workflow.CheckOutcome{Name: in.Check.Name, Kind: kind, Execution: "platform", Target: target, Passed: true, Message: "已登记的数据库连接检查通过"})
		default:
			return failOutcome(fmt.Sprintf("数据库服务不支持该检查种类：%s", in.Check.Kind))
		}
	}

	if targetKind == execution.TargetHost && execSide == observe.ExecutorNode {
		return s.dispatchKernelNodeServiceCheck(ctx, req, in, target, params)
	}
	if kind == "http" || kind == "tcp" {
		return platform()
	}
	return failOutcome(fmt.Sprintf("当前服务不支持该检查类型，%s", kind))
}

func (s *Server) dispatchKernelNodeServiceCheck(
	ctx context.Context,
	req execution.DispatchRequest,
	in workflow.VerificationInput,
	target string,
	params map[string]string,
) (execution.DispatchResult, error) {
	spec, kind := in.Check, in.Check.Kind
	host := strings.TrimSpace(req.TargetKey)
	if host == "" {
		return execution.DispatchResult{}, errors.New("节点侧检查缺少目标主机")
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	failed := func(err error) (execution.DispatchResult, error) {
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: err.Error()}, nil
	}
	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return failed(err)
	}

	def := observe.CheckDefinition{ID: req.TargetID, Name: spec.Name, Executor: observe.ExecutorNode, CheckType: kind, TimeoutSeconds: spec.TimeoutSeconds}
	if def.TimeoutSeconds == 0 {
		def.TimeoutSeconds = 15
	}
	var script scriptread.Registration
	switch kind {
	case "http", "tcp":
		network, err := networkCheck(spec, target)
		if err != nil {
			return failed(err)
		}
		def.Config = network.Config
	case "process":
		if pattern, ok := strings.CutPrefix(target, "regex:"); ok {
			def.Config.ProcessPattern = strings.TrimSpace(pattern)
		} else {
			def.Config.ProcessName = strings.TrimSpace(target)
		}
		def.Config.MinInstances = 1
	case "script":
		service := version.ServiceKey{VersionID: in.VersionID, Name: in.ServiceName}
		script, err = service.ResolveScript(ctx, tx, req.EnvID, in.Product, target, true)
		if err != nil {
			if rejection, ok := errors.AsType[httpx.Rejection](err); ok {
				return failed(rejection)
			}
			return execution.DispatchResult{}, err
		}
		def.Config.ScriptID = script.ScriptID
		def.Config.ScriptArgs, err = scriptParameters(script.Rules, params)
		if err != nil {
			return failed(err)
		}
	}
	workSpec, err := def.NodeWork(script)
	if err != nil {
		return failed(err)
	}

	targets, err := execpkg.QueueNodeChecksTx(ctx, tx, req.EnvID, execpkg.NodeCheck{
		Name: "kernel:serviceCheck:" + spec.Name, Actor: "execution-kernel", Parent: req.RunID,
		Origin: req.RunID + "/" + req.StepID + "/" + req.TargetID + "/" + strconv.Itoa(req.AttemptNo),
		Spec:   workSpec, Deadline: time.Duration(def.TimeoutSeconds+30) * time.Second,
	}, []execpkg.Target{agentTarget})
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	return execution.DispatchResult{
		Done:        false,
		Status:      execution.StatusRunning,
		ExternalRef: "basic:" + req.EnvID + ":" + targets[0].ID,
		Message:     fmt.Sprintf("已下发节点服务检查至 %s", host),
	}, nil
}

// 交付只决定目标和期望值。平台交给监控的单次检查，节点交给 Agent。
func networkCheck(spec version.CheckSpec, target string) (observe.CheckDefinition, error) {
	def := observe.CheckDefinition{Name: spec.Name, CheckType: spec.Kind, Executor: spec.Execution, TimeoutSeconds: spec.TimeoutSeconds}
	if spec.Kind == observe.CheckTypeHTTP {
		code := spec.ExpectedCode
		if code == 0 {
			code = http.StatusOK
		}
		def.Config = observe.CheckConfig{URL: target, Method: http.MethodGet, ExpectStatusMin: code, ExpectStatusMax: code, ExpectBodyContains: spec.ExpectedContent}
		return def, nil
	}
	host, rawPort, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil || host == "" {
		if spec.Execution != observe.ExecutorNode {
			return def, errors.New("TCP 检查需要主机和端口")
		}
		host = "127.0.0.1"
		rawPort = strings.TrimPrefix(strings.TrimSpace(target), ":")
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return def, errors.New("TCP 检查端口无效")
	}
	def.Config = observe.CheckConfig{Host: host, Port: port}
	return def, nil
}
