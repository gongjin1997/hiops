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
	InternalOnly bool
}

// BuiltinStepTypes contains only supported steps. Platform-only executors stay out of the template library.
var BuiltinStepTypes = []BuiltinDescriptor{
	{Type: "startStep", DisplayName: "流程起止控制", Category: "control", Description: "流程同步与起止检查点", TargetsHosts: false},
	{Type: "sleepStep", DisplayName: "延时等待", Category: "control", Description: "按秒数和毫秒数延时等待，合计不超过 24 小时", TargetsHosts: false},
	{Type: "script", DisplayName: "执行脚本", Category: "host", Description: "由 hiops-agent 在目标主机执行已登记脚本", TargetsHosts: true},
	{Type: "sendFile", DisplayName: "分发文件", Category: "host", Description: "由 hiops-agent 把文件写到目标主机", TargetsHosts: true},
	{Type: "updateConfig", DisplayName: "更新配置", Category: "config", Description: "批量登记环境参数或修改已有普通配置项，整批一起提交", TargetsHosts: false},
	{Type: "sendAPI", DisplayName: "平台接口调用", Category: "external", Description: "按出站与白名单策略调用上游 HTTP 接口", TargetsHosts: false},
	{Type: "sqlTool", DisplayName: "数据库脚本", Category: "database", Description: "在目标 PostgreSQL 单事务幂等执行 SQL 脚本", TargetsHosts: false},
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
			} else if adapter.Dispatch != nil {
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
		case "startStep", "sleepStep":
			reg.MustRegister(controlStepExecutor{baseBuiltinExecutor: base})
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
		Available:    b.implemented,
		Implemented:  b.implemented,
		InternalOnly: b.desc.InternalOnly,
	}
}

const OpsCollectType = "opsFileCollect"

type controlStepExecutor struct{ baseBuiltinExecutor }

// Delay is used both by the template editor and by the local timer.
// Validate before converting to time.Duration to avoid overflowing on large input.
type Delay struct {
	Seconds int `json:"seconds,omitempty"`
	Millis  int `json:"millis,omitempty"`
}

func (d Delay) Check(report func(string, string)) {
	if d.Seconds < 0 || d.Seconds > 86400 {
		report("seconds", "延时秒数须为 0 至 86400 的整数")
	}
	if d.Millis < 0 || d.Millis > 86400000 {
		report("millis", "延时毫秒数须为 0 至 86400000 的整数")
	} else if d.Seconds >= 0 && d.Seconds <= 86400 && d.Seconds*1000+d.Millis > 86400000 {
		report("millis", "总延时不能超过 86400 秒")
	}
}

// ControlDuration checks control inputs before import, admission and execution.
func ControlDuration(typ string, raw json.RawMessage) (time.Duration, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	var fields map[string]*int
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return 0, errors.New("控制步骤需要有效的配置对象")
	}
	if typ == "startStep" && len(fields) > 0 {
		return 0, errors.New("流程起止控制不接受配置字段")
	}
	in := Delay{}
	for key, n := range fields {
		if n == nil {
			return 0, errors.New("延时不能为空")
		}
		switch key {
		case "seconds":
			in.Seconds = *n
		case "millis":
			in.Millis = *n
		default:
			return 0, errors.New("延时只接受秒数和毫秒数")
		}
	}
	var err error
	in.Check(func(_, message string) { err = errors.New(message) })
	if err != nil {
		return 0, err
	}
	return time.Duration(in.Seconds)*time.Second + time.Duration(in.Millis)*time.Millisecond, nil
}
func (e controlStepExecutor) Validate(_ context.Context, raw json.RawMessage) error {
	_, err := ControlDuration(e.Type(), raw)
	return err
}
func (e controlStepExecutor) ExpandTargets(_ context.Context, req ExpandRequest) ([]TargetSpec, error) {
	prefix := "control:"
	if e.Type() == "sleepStep" {
		prefix = "sleep:"
	}
	return []TargetSpec{{Kind: TargetExternal, Key: prefix + req.StepKey, ServiceName: req.ServiceName}}, nil
}

type delayReceipt struct {
	WakeAt time.Time `json:"wakeAt"`
}

func (e controlStepExecutor) start(req DispatchRequest, now time.Time) DispatchResult {
	dur, err := ControlDuration(e.Type(), req.StepInput)
	if err != nil {
		return DispatchResult{Done: true, Status: StatusFailed, Message: err.Error()}
	}
	if e.Type() == "startStep" {
		return DispatchResult{Done: true, Status: StatusSucceeded, Message: "控制步骤已完成"}
	}
	if dur == 0 {
		return DispatchResult{Done: true, Status: StatusSucceeded, Message: "无需等待，立即完成"}
	}
	rec, _ := json.Marshal(delayReceipt{WakeAt: now.UTC().Add(dur)})
	return DispatchResult{Status: StatusRunning, ExternalRef: "sleep:" + req.TargetID, Message: "延时等待中", Receipt: rec}
}
func (e controlStepExecutor) Dispatch(_ context.Context, req DispatchRequest) (DispatchResult, error) {
	return e.start(req, time.Now()), nil
}
func (e controlStepExecutor) Query(_ context.Context, req QueryRequest) (QueryResult, error) {
	if e.Type() == "startStep" {
		if _, err := ControlDuration(e.Type(), req.StepInput); err != nil {
			return QueryResult{Done: true, Status: StatusFailed, Message: err.Error()}, nil
		}
		return QueryResult{Done: true, Status: StatusSucceeded, Message: "控制步骤已完成"}, nil
	}
	var rec delayReceipt
	if json.Unmarshal(req.Receipt, &rec) != nil || rec.WakeAt.IsZero() {
		return QueryResult{Done: true, Status: StatusFailed, Message: "延时回执无效，无法确认等待结束"}, nil
	}
	if time.Now().Before(rec.WakeAt) {
		return QueryResult{Status: StatusRunning, Message: "延时等待中"}, nil
	}
	return QueryResult{Done: true, Status: StatusSucceeded, Message: "延时已完成"}, nil
}
func (e controlStepExecutor) Cancel(_ context.Context, _ CancelRequest) error { return nil }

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
	if e.desc.Type == "sqlTool" && req.RunKind == KindDeliveryPlan {
		var in struct {
			ServiceName string `json:"serviceName"`
			TargetKey   string `json:"targetKey"`
		}
		if json.Unmarshal(req.StepInput, &in) != nil || in.ServiceName == "" || !strings.HasPrefix(in.TargetKey, "database:") {
			return nil, errors.New("产品 SQL 缺少服务或数据库目标")
		}
		return []TargetSpec{{Kind: TargetDatabase, Key: in.TargetKey, ServiceName: in.ServiceName}}, nil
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
				} else if strings.HasPrefix(t, "database:") {
					kind = TargetDatabase
				} else if strings.HasPrefix(t, "none:") {
					kind = TargetExternal
				}
				out = append(out, TargetSpec{Kind: kind, Key: t, ServiceName: svcName})
			}
			return out, nil
		}
	}
	hosts := extractHostsFromInput(req.StepInput)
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
