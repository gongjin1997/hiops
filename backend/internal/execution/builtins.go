package execution

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
}

// BuiltinStepTypes are the kinds of step that this service carries out itself.
var BuiltinStepTypes = []ExecutorDescriptor{
	{Type: "startStep", DisplayName: "流程起止控制", Category: "control", Description: "流程同步与起止检查点", TargetsHosts: false},
	{Type: "sleepStep", DisplayName: "延时等待", Category: "control", Description: "按配置秒数延时等待", TargetsHosts: false},
	{Type: "script", DisplayName: "执行脚本", Category: "host", Description: "由 hiops-agent 在目标主机执行已登记脚本", TargetsHosts: true},
	{Type: "sendFile", DisplayName: "分发文件", Category: "host", Description: "由 hiops-agent 把文件写到目标主机", TargetsHosts: true},
	{Type: "updateConfig", DisplayName: "更新配置", Category: "config", Description: "以单个批次更新本环境普通配置项并记录修订", TargetsHosts: false},
	{Type: "sendAPI", DisplayName: "平台接口调用", Category: "external", Description: "按出站与白名单策略调用上游 HTTP 接口", TargetsHosts: false},
	{Type: "sqlTool", DisplayName: "数据库脚本", Category: "database", Description: "在目标 PostgreSQL 单事务幂等执行 SQL 脚本", TargetsHosts: false},
	{Type: "sendArtifact", DisplayName: "下发制品", Category: "delivery", Description: "流式下发产品版本制品至目标主机暂存目录并校验摘要", TargetsHosts: true, InternalOnly: true},
	{Type: "serviceCheck", DisplayName: "服务健康检查", Category: "observe", Description: "执行平台侧或节点侧服务健康检查", TargetsHosts: false, InternalOnly: true},
}

func init() {
	for _, a := range hoststep.Definitions() {
		desc := "在已同步登记脚本的目标节点上执行" + a.Name
		if a.Type == "sedProfile" || a.Type == "uncompress" {
			desc += "（节点受限 PATH=/usr/bin:/bin 需具备 /usr/bin/python3）"
		}
		BuiltinStepTypes = append(BuiltinStepTypes, ExecutorDescriptor{Type: a.Type, DisplayName: a.Name, Category: "host", Description: desc, TargetsHosts: true})
	}
}

// RegisterBuiltins registers the built-in kinds of step. Without an adapter a
// kind that needs one stays unavailable.
func RegisterBuiltins(reg *Registry, adapter TemplateStepAdapter) {
	for _, d := range BuiltinStepTypes {
		switch d.Type {
		case "startStep", "sleepStep":
			d.Implemented = true
		case "updateConfig":
			d.Implemented = adapter.UpdateConfig != nil
		case APICallType:
			// Only the executor of the controlled API calls may take this place.
		default:
			d.Implemented = adapter.Dispatch != nil && (hoststep.Fields(d.Type) == nil || adapter.Query != nil)
		}
		d.Available = d.Implemented
		base := baseBuiltinExecutor{d}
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

// stepTargets reads a list of names from a step input, each name once.
func stepTargets(raw json.RawMessage, field string) []string {
	var input map[string]json.RawMessage
	var names, out []string
	if json.Unmarshal(raw, &input) != nil || json.Unmarshal(input[field], &names) != nil {
		return nil
	}
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

type baseBuiltinExecutor struct{ desc ExecutorDescriptor }

func (b baseBuiltinExecutor) Type() string       { return b.desc.Type }
func (b baseBuiltinExecutor) TargetsHosts() bool { return b.desc.TargetsHosts }
func (b baseBuiltinExecutor) IdempotencyKey(req DispatchRequest) string {
	if req.IdempotencyKey != "" {
		return req.IdempotencyKey
	}
	return DefaultIdempotencyKey(req)
}
func (b baseBuiltinExecutor) Descriptor() ExecutorDescriptor { return b.desc }

const OpsCollectType = "opsFileCollect"

type startStepExecutor struct {
	baseBuiltinExecutor
}

func (e startStepExecutor) Validate(_ context.Context, _ json.RawMessage) error { return nil }
func (e startStepExecutor) ExpandTargets(_ context.Context, req ExpandRequest) ([]TargetSpec, error) {
	return []TargetSpec{{Kind: TargetExternal, Key: "control:" + req.StepKey, ServiceName: req.ServiceName}}, nil
}
func (e startStepExecutor) Dispatch(_ context.Context, _ DispatchRequest) (DispatchResult, error) {
	return DispatchResult{Done: true, Status: StatusSucceeded, Message: "控制步骤已完成"}, nil
}
func (e startStepExecutor) Query(_ context.Context, _ QueryRequest) (QueryResult, error) {
	return QueryResult{Done: true, Status: StatusSucceeded, Message: "控制步骤已完成"}, nil
}
func (e startStepExecutor) Cancel(_ context.Context, _ CancelRequest) error { return nil }

type sleepStepExecutor struct {
	baseBuiltinExecutor
}

func (e sleepStepExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var in struct {
		Seconds int `json:"seconds"`
		Millis  int `json:"millis"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("sleepStep 输入格式无效: %w", err)
	}
	if in.Seconds < 0 || in.Millis < 0 || in.Seconds > 86400 {
		return errors.New("sleepStep 延时范围无效（0..86400 秒）")
	}
	return nil
}
func (e sleepStepExecutor) ExpandTargets(_ context.Context, req ExpandRequest) ([]TargetSpec, error) {
	return []TargetSpec{{Kind: TargetExternal, Key: "sleep:" + req.StepKey, ServiceName: req.ServiceName}}, nil
}
func (e sleepStepExecutor) Dispatch(_ context.Context, req DispatchRequest) (DispatchResult, error) {
	var in struct {
		Seconds int `json:"seconds"`
		Millis  int `json:"millis"`
	}
	_ = json.Unmarshal(req.StepInput, &in)
	dur := time.Duration(in.Seconds)*time.Second + time.Duration(in.Millis)*time.Millisecond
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
func (e sleepStepExecutor) Cancel(_ context.Context, _ CancelRequest) error { return nil }

type delegatedStepExecutor struct {
	baseBuiltinExecutor
	adapter TemplateStepAdapter
}

func (e delegatedStepExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	if hoststep.Fields(e.desc.Type) != nil {
		if !e.desc.Implemented {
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
	var out []TargetSpec
	switch {
	case e.desc.Type == "serviceCheck":
		var in struct {
			ServiceName string `json:"serviceName"`
		}
		_ = json.Unmarshal(req.StepInput, &in)
		service := cmp.Or(strings.TrimSpace(in.ServiceName), req.ServiceName)
		for _, key := range stepTargets(req.StepInput, "targets") {
			kind := TargetHost
			if strings.HasPrefix(key, "container:") {
				kind = TargetContainer
			} else if strings.HasPrefix(key, "database:") || strings.HasPrefix(key, "none:") {
				kind = TargetExternal
			}
			out = append(out, TargetSpec{Kind: kind, Key: key, ServiceName: service})
		}
	case e.desc.TargetsHosts:
		for _, host := range stepTargets(req.StepInput, "hosts") {
			out = append(out, TargetSpec{Kind: TargetHost, Key: host, ServiceName: req.ServiceName})
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	return []TargetSpec{{Kind: TargetExternal, Key: e.desc.Type + ":" + req.StepKey, ServiceName: req.ServiceName}}, nil
}
func (e delegatedStepExecutor) Dispatch(ctx context.Context, req DispatchRequest) (DispatchResult, error) {
	if e.adapter.Dispatch == nil {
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
