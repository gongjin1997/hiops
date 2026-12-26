package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hiops/internal/execution/hoststep"
)

// TemplateStepAdapter hooks bridge kernel step executors to concrete domain backends
// (node ops / sqlTool / sendAPI / release / checks) without creating import cycles.
type TemplateStepAdapter struct {
	UpdateConfig ConfigUpdateTx
	Dispatch     func(ctx context.Context, stepType string, req DispatchRequest) (DispatchResult, error)
	Query        func(ctx context.Context, stepType string, req QueryRequest) (QueryResult, error)
	Cancel       func(ctx context.Context, stepType string, req CancelRequest) error
	Cleanup      func(ctx context.Context, stepType string, req CancelRequest) error
	// Supports reports whether Dispatch implements a given stepType (W05 / G02).
	// When nil, all non-control delegated types are considered implemented if Dispatch != nil.
	Supports func(stepType string) bool
}

// BuiltinDescriptor describes one built-in template/platform step type.
type BuiltinDescriptor struct {
	Type         string
	DisplayName  string
	Category     string
	Description  string
	TargetsHosts bool
	Deprecated   bool
	InternalOnly bool
}

// BuiltinStepTypes enumerates every standard template and execution step type migrated
// into the unified StepExecutor registry (方案 6.7 / P5-15 / 问题 32).
var BuiltinStepTypes = []BuiltinDescriptor{
	{Type: "startStep", DisplayName: "流程起止控制", Category: "control", Description: "流程同步与起止检查点", TargetsHosts: false},
	{Type: "sleepStep", DisplayName: "延时等待", Category: "control", Description: "按配置秒数延时等待", TargetsHosts: false},
	{Type: "script", DisplayName: "执行脚本", Category: "host", Description: "由 hiops-agent 在目标主机执行已登记脚本", TargetsHosts: true},
	{Type: "sendFile", DisplayName: "分发文件", Category: "host", Description: "由 hiops-agent 把文件写到目标主机", TargetsHosts: true},
	{Type: "updateConfig", DisplayName: "更新配置", Category: "config", Description: "以单个批次更新本环境普通配置项并记录修订", TargetsHosts: false},
	{Type: "sendAPI", DisplayName: "平台接口调用", Category: "external", Description: "按出站与白名单策略调用上游 HTTP 接口", TargetsHosts: false},
	{Type: "sqlTool", DisplayName: "数据库脚本", Category: "database", Description: "在目标 PostgreSQL 单事务幂等执行 SQL 脚本", TargetsHosts: false},
	{Type: "createStack", DisplayName: "服务进程纳管", Category: "host", Description: "登记并纳管目标主机服务进程与堆栈运维项", TargetsHosts: true},
	{Type: "installMinion", DisplayName: "安装 hiops-agent", Category: "host", Description: "在目标主机安装或更新 hiops-agent", TargetsHosts: true},
	{Type: "common", DisplayName: "通用编排步骤", Category: "control", Description: "通用模板子步骤（已停用）", TargetsHosts: false, Deprecated: true},
	{Type: "app", DisplayName: "嵌套子模板", Category: "control", Description: "引用并执行嵌套部署模板", TargetsHosts: false},
	{Type: "releaseInstall", DisplayName: "软件包发布安装", Category: "release", Description: "流式拉取统一制品并安装到目标节点", TargetsHosts: true, InternalOnly: true},
	{Type: "sendArtifact", DisplayName: "下发制品", Category: "delivery", Description: "流式下发产品版本制品至目标主机暂存目录并校验摘要", TargetsHosts: true, InternalOnly: true},
	{Type: "serviceCheck", DisplayName: "服务健康检查", Category: "observe", Description: "执行平台侧或节点侧服务健康检查", TargetsHosts: false, InternalOnly: true},
}

func init() {
	for _, a := range hoststep.Definitions() {
		desc := "在已同步登记脚本的目标节点上执行" + a.Name
		if a.Type == "sedProfile" || a.Type == "uncompress" {
			desc += "（节点受限 PATH=/usr/bin:/bin 需具备 /usr/bin/python3）"
		}
		BuiltinStepTypes = append(BuiltinStepTypes, BuiltinDescriptor{Type: a.Type, DisplayName: a.Name, Category: "host", Description: desc, TargetsHosts: true})
	}
}

// RegisterBuiltins registers all standard platform step types into reg.
// Adapter callbacks may be nil (defaulting to deterministic no-op completion for control steps
// and explicit unconfigured errors for external/host steps unless configured).
func RegisterBuiltins(reg *Registry, adapter TemplateStepAdapter) {
	if reg == nil {
		return
	}
	for _, d := range BuiltinStepTypes {
		implemented := false
		switch d.Type {
		case APICallType:
			// Only a dedicated, scoped executor may replace this closed descriptor.
			implemented = false
		case "updateConfig":
			implemented = adapter.UpdateConfig != nil
		case "startStep", "sleepStep":
			implemented = true
		default:
			if adapter.Supports != nil {
				implemented = adapter.Supports(d.Type)
			} else if adapter.Dispatch != nil || d.Category == "control" {
				implemented = true
			}
		}
		if hoststep.Fields(d.Type) != nil {
			implemented = implemented && adapter.Dispatch != nil && adapter.Query != nil
		}
		base := baseBuiltinExecutor{desc: d, implemented: implemented}
		switch d.Type {
		case "updateConfig":
			reg.MustRegister(configUpdateExecutor{delegatedStepExecutor{baseBuiltinExecutor: base, adapter: adapter}})
		case "startStep":
			reg.MustRegister(startStepExecutor{baseBuiltinExecutor: base})
		case "sleepStep":
			reg.MustRegister(sleepStepExecutor{baseBuiltinExecutor: base})
		default:
			reg.MustRegister(delegatedStepExecutor{baseBuiltinExecutor: base, adapter: adapter})
		}
	}
}

func extractHostsFromInput(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil
	}
	var out []string
	appendHost := func(v any) {
		switch t := v.(type) {
		case string:
			for _, part := range strings.Split(t, ",") {
				if s := strings.TrimSpace(part); s != "" {
					out = append(out, s)
				}
			}
		case map[string]any:
			for _, k := range []string{"hostName", "hostname", "name", "nodeId", "ip", "address"} {
				if s, ok := t[k].(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, strings.TrimSpace(s))
					return
				}
			}
		}
	}
	for _, key := range []string{"hosts", "targetHosts", "nodeIds", "targets"} {
		if arr, ok := obj[key].([]any); ok {
			for _, item := range arr {
				appendHost(item)
			}
		}
	}
	if len(out) == 0 {
		for _, key := range []string{"host", "target", "hostName"} {
			if s, ok := obj[key].(string); ok && strings.TrimSpace(s) != "" {
				appendHost(s)
			}
		}
	}
	return out
}

type baseBuiltinExecutor struct {
	desc        BuiltinDescriptor
	implemented bool
}

func (b baseBuiltinExecutor) Type() string       { return b.desc.Type }
func (b baseBuiltinExecutor) TargetsHosts() bool { return b.desc.TargetsHosts }
func (b baseBuiltinExecutor) IdempotencyKey(req DispatchRequest) string {
	if req.IdempotencyKey != "" {
		return req.IdempotencyKey
	}
	return DefaultIdempotencyKey(req)
}
func (b baseBuiltinExecutor) Descriptor() ExecutorDescriptor {
	return ExecutorDescriptor{
		Type:         b.desc.Type,
		DisplayName:  b.desc.DisplayName,
		Category:     b.desc.Category,
		TargetsHosts: b.desc.TargetsHosts,
		Description:  b.desc.Description,
		Available:    b.implemented && !b.desc.Deprecated,
		Deprecated:   b.desc.Deprecated,
		Implemented:  b.implemented,
		InternalOnly: b.desc.InternalOnly,
	}
}

const OpsCollectType = "opsFileCollect"

type startStepExecutor struct {
	baseBuiltinExecutor
}

func (e startStepExecutor) Validate(_ context.Context, _ json.RawMessage) error { return nil }
func (e startStepExecutor) ExpandTargets(_ context.Context, req ExpandRequest) ([]TargetSpec, error) {
	return []TargetSpec{{Kind: TargetExternal, Key: "control:" + req.StepKey, ServiceName: req.ServiceName}}, nil
}
func (e startStepExecutor) Dispatch(_ context.Context, req DispatchRequest) (DispatchResult, error) {
	if legacyCollection(req.StepKey, req.StepInput) {
		return DispatchResult{Done: true, Status: StatusFailed, Message: "旧收集请求没有可核对的主机文件，请重新提交"}, nil
	}
	return DispatchResult{Done: true, Status: StatusSucceeded, Message: "控制步骤已完成"}, nil
}
func (e startStepExecutor) Query(_ context.Context, req QueryRequest) (QueryResult, error) {
	if legacyCollection(req.StepKey, req.StepInput) {
		return QueryResult{Done: true, Status: StatusFailed, Message: "旧收集请求没有可核对的主机文件，请重新提交"}, nil
	}
	return QueryResult{Done: true, Status: StatusSucceeded, Message: "控制步骤已完成"}, nil
}
func (e startStepExecutor) Cancel(_ context.Context, _ CancelRequest) error        { return nil }
func (e startStepExecutor) RevokeCleanup(_ context.Context, _ CancelRequest) error { return nil }

type sleepStepExecutor struct {
	baseBuiltinExecutor
}

func (e sleepStepExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var in struct {
		Seconds     int `json:"seconds"`
		Millis      int `json:"millis"`
		SleepSecond int `json:"sleepSecond"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("sleepStep 输入格式无效: %w", err)
	}
	if in.Seconds < 0 || in.Millis < 0 || in.SleepSecond < 0 || in.Seconds > 86400 || in.SleepSecond > 86400 {
		return errors.New("sleepStep 延时范围无效（0..86400 秒）")
	}
	return nil
}
func (e sleepStepExecutor) ExpandTargets(_ context.Context, req ExpandRequest) ([]TargetSpec, error) {
	return []TargetSpec{{Kind: TargetExternal, Key: "sleep:" + req.StepKey, ServiceName: req.ServiceName}}, nil
}
func (e sleepStepExecutor) Dispatch(_ context.Context, req DispatchRequest) (DispatchResult, error) {
	var in struct {
		Seconds     int `json:"seconds"`
		Millis      int `json:"millis"`
		SleepSecond int `json:"sleepSecond"`
	}
	_ = json.Unmarshal(req.StepInput, &in)
	dur := time.Duration(in.Seconds)*time.Second + time.Duration(in.SleepSecond)*time.Second + time.Duration(in.Millis)*time.Millisecond
	if dur <= 0 {
		return DispatchResult{Done: true, Status: StatusSucceeded, Message: "无需等待，立即完成"}, nil
	}
	until := time.Now().UTC().Add(dur)
	rec, _ := json.Marshal(map[string]any{"wakeAt": until.Format(time.RFC3339Nano)})
	return DispatchResult{Done: false, Status: StatusRunning, ExternalRef: "sleep:" + req.TargetID, Message: "延时等待中", Receipt: rec}, nil
}
func (e sleepStepExecutor) Query(_ context.Context, req QueryRequest) (QueryResult, error) {
	var rec struct {
		WakeAt string `json:"wakeAt"`
	}
	if err := json.Unmarshal(req.Receipt, &rec); err != nil || rec.WakeAt == "" {
		return QueryResult{Done: true, Status: StatusSucceeded, Message: "延时已完成"}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, rec.WakeAt)
	if err != nil || !time.Now().UTC().Before(t) {
		return QueryResult{Done: true, Status: StatusSucceeded, Message: "延时等待已到期完成"}, nil
	}
	return QueryResult{Done: false, Status: StatusRunning, Message: "延时等待中"}, nil
}
func (e sleepStepExecutor) Cancel(_ context.Context, _ CancelRequest) error        { return nil }
func (e sleepStepExecutor) RevokeCleanup(_ context.Context, _ CancelRequest) error { return nil }

type delegatedStepExecutor struct {
	baseBuiltinExecutor
	adapter TemplateStepAdapter
}

func (e delegatedStepExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	if hoststep.Fields(e.desc.Type) != nil {
		if !e.implemented || e.adapter.Dispatch == nil || e.adapter.Query == nil {
			return hoststep.ErrPlan
		}
		_, err := hoststep.Read(raw, e.desc.Type)
		return err
	}
	if e.desc.Type == APICallType {
		return errors.New("受控接口执行器未启用")
	}
	if len(raw) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("%s 步骤输入必须为 JSON 对象: %w", e.desc.Type, err)
	}
	return nil
}
func (e delegatedStepExecutor) ExpandTargets(_ context.Context, req ExpandRequest) ([]TargetSpec, error) {
	if hoststep.Fields(e.desc.Type) != nil {
		p, err := hoststep.Read(req.StepInput, e.desc.Type)
		if err != nil || p.Env != req.EnvID || p.Step != req.StepKey {
			return nil, hoststep.ErrPlan
		}
		out := make([]TargetSpec, 0, len(p.Hosts))
		for _, h := range p.Hosts {
			out = append(out, TargetSpec{Kind: TargetHost, Key: h, ServiceName: req.ServiceName})
		}
		return out, nil
	}
	if e.desc.Type == "serviceCheck" {
		targets := extractHostsFromInput(req.StepInput)
		svcName := req.ServiceName
		var obj map[string]any
		if json.Unmarshal(req.StepInput, &obj) == nil {
			if s, ok := obj["serviceName"].(string); ok && strings.TrimSpace(s) != "" {
				svcName = strings.TrimSpace(s)
			}
		}
		if len(targets) > 0 {
			out := make([]TargetSpec, 0, len(targets))
			seen := make(map[string]struct{}, len(targets))
			for _, t := range targets {
				if _, ok := seen[t]; ok {
					continue
				}
				seen[t] = struct{}{}
				kind := TargetHost
				if strings.HasPrefix(t, "container:") {
					kind = TargetContainer
				} else if strings.HasPrefix(t, "database:") || strings.HasPrefix(t, "none:") {
					kind = TargetExternal
				}
				out = append(out, TargetSpec{Kind: kind, Key: t, ServiceName: svcName})
			}
			return out, nil
		}
	}
	hosts := extractHostsFromInput(req.StepInput)
	if len(hosts) == 0 {
		hosts = extractHostsFromInput(req.RunInputs)
	}
	if e.desc.TargetsHosts && len(hosts) > 0 {
		out := make([]TargetSpec, 0, len(hosts))
		seen := make(map[string]struct{}, len(hosts))
		for _, h := range hosts {
			if _, ok := seen[h]; ok {
				continue
			}
			seen[h] = struct{}{}
			out = append(out, TargetSpec{Kind: TargetHost, Key: h, ServiceName: req.ServiceName})
		}
		return out, nil
	}
	return []TargetSpec{{Kind: TargetExternal, Key: e.desc.Type + ":" + req.StepKey, ServiceName: req.ServiceName}}, nil
}
func (e delegatedStepExecutor) Dispatch(ctx context.Context, req DispatchRequest) (DispatchResult, error) {
	if e.adapter.Dispatch == nil {
		if e.desc.Category == "control" {
			return DispatchResult{Done: true, Status: StatusSucceeded, Message: e.desc.DisplayName + "已完成"}, nil
		}
		return DispatchResult{}, fmt.Errorf("步骤执行器 %s 尚未挂载运行后端", e.desc.Type)
	}
	return e.adapter.Dispatch(ctx, e.desc.Type, req)
}
func (e delegatedStepExecutor) Query(ctx context.Context, req QueryRequest) (QueryResult, error) {
	if e.adapter.Query == nil {
		return QueryResult{Done: false, Status: StatusUnconfirmed, Message: "执行器未配置状态查询回调"}, nil
	}
	return e.adapter.Query(ctx, e.desc.Type, req)
}
func (e delegatedStepExecutor) Cancel(ctx context.Context, req CancelRequest) error {
	if e.adapter.Cancel == nil {
		return nil
	}
	return e.adapter.Cancel(ctx, e.desc.Type, req)
}
func (e delegatedStepExecutor) RevokeCleanup(ctx context.Context, req CancelRequest) error {
	if e.adapter.Cleanup == nil {
		return nil
	}
	return e.adapter.Cleanup(ctx, e.desc.Type, req)
}

func legacyCollection(key string, input json.RawMessage) bool {
	if key != "file-collect" {
		return false
	}
	var fields map[string]json.RawMessage
	return json.Unmarshal(input, &fields) == nil && fields["path"] != nil && fields["hosts"] != nil
}
