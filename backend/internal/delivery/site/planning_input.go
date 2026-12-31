package site

import (
	"fmt"
	"slices"
	"strings"

	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
)

// submittedPlan 对照本次请求的下标。只拒绝本次提交的无效引用，允许修正其他字段。
type submittedPlan struct{ bindings, parameters map[string]int }

// The saved targets and manifest proposals must use the same identity.
// Normalize copies so callers can reuse their drafts, including after errors.
func normalizePlanInputs(envID string, req *SavePlanRequest, pv *version.SitePlanVersion, fe *httpx.FieldErrors) submittedPlan {
	req.Bindings = slices.Clone(req.Bindings)
	bindings := make(map[string]int, len(req.Bindings))
	for i := range req.Bindings {
		b := &req.Bindings[i]
		b.ServiceName = strings.TrimSpace(b.ServiceName)
		prefix := fmt.Sprintf("bindings[%d].", i)
		if id := strings.TrimSpace(b.EnvID); id != "" && id != envID {
			fe.Add(prefix+"envId", "服务绑定不属于当前环境")
		}
		if product := strings.TrimSpace(b.Product); product != "" && req.Product != "" && product != req.Product {
			fe.Add(prefix+"product", "服务绑定与当前产品不匹配")
		}
		if b.ServiceName == "" {
			fe.Add(prefix+"serviceName", "服务绑定缺少服务名称")
		} else if strings.ContainsAny(b.ServiceName, "|\x00") {
			fe.Add(prefix+"serviceName", "服务名称含有保留字符")
		} else if first, ok := bindings[b.ServiceName]; ok {
			fe.Add(prefix+"serviceName", fmt.Sprintf("与第 %d 项服务绑定重复", first+1))
		} else {
			bindings[b.ServiceName] = i
		}
		version.ValidateResourceSpec(b.Spec, prefix+"spec", fe)
		for j, host := range b.Hosts {
			if strings.TrimSpace(host) == "" || strings.ContainsRune(host, 0) {
				fe.Add(fmt.Sprintf("%shosts[%d]", prefix, j), "主机名不能为空或含有空字符")
			}
		}
		// 分组成员每次按当前条件计算，不能把表单回传的成员保存为静态主机。
		b.GroupHosts, b.GroupMissing = nil, false
		b.Hosts = b.TargetHosts()
		if b.Replicas <= 0 {
			b.Replicas = max(1, len(b.Hosts))
		}
		b.DynamicGroupID = strings.TrimSpace(b.DynamicGroupID)
		if strings.ContainsRune(b.DynamicGroupID, 0) {
			fe.Add(prefix+"dynamicGroupId", "分组编号不能包含空字符")
		}
		b.TargetKind = strings.TrimSpace(b.TargetKind)
		if b.TargetKind != "" && b.TargetKind != "host" && b.TargetKind != "container" {
			fe.Add(prefix+"targetKind", "请选择主机或 Kubernetes")
		}
		kind := b.TargetKind
		if pv != nil && pv.Modes[b.ServiceName] != "" {
			svc := version.ServiceSpec{DeployMode: pv.Modes[b.ServiceName]}
			kind = svc.TargetKind(kind)
			if b.TargetKind != "" && kind != b.TargetKind {
				fe.Add(prefix+"targetKind", "该版本的服务不支持所选部署目标")
			}
			if kind == "host" || kind == "container" {
				b.TargetKind = kind
			}
		}
		if kind != "" && kind != "host" && (len(b.Hosts) > 0 || b.DynamicGroupID != "" || b.Port != 0) {
			fe.Add(prefix+"hosts", "只有主机部署需要分配主机、分组或端口")
		}
		if b.Port < 0 || b.Port > 65535 {
			fe.Add(prefix+"port", "服务端口应为 1 到 65535，不需要端口时可留空")
		}
	}

	req.Parameters = slices.Clone(req.Parameters)
	submitted := make(map[string]int, len(req.Parameters))
	for i := range req.Parameters {
		p := &req.Parameters[i]
		prefix := fmt.Sprintf("parameters[%d].", i)
		p.Key = strings.TrimSpace(p.Key)
		p.Scope = strings.TrimSpace(p.Scope)
		p.Service = strings.TrimSpace(p.Service)
		if p.ConfigSource != nil && (pv == nil || p.Sensitive || p.Value != "") {
			fe.Add(prefix+"configSource", "采用配置时请选择产品版本，不能同时手填或设置敏感值")
		}
		if strings.ContainsRune(p.Value, 0) {
			fe.Add(prefix+"value", "参数值不能包含空字符")
		}
		if p.Key == "" {
			fe.Add(prefix+"key", "参数取值缺少参数键")
			continue
		}
		// paramLookupKey separates scope, service and name with a vertical bar.
		if strings.ContainsAny(p.Key, "|\x00") {
			fe.Add(prefix+"key", "参数名含有保留字符")
			continue
		}
		switch p.Scope {
		case "", "environment":
			p.Scope = "environment"
			if p.Service != "" {
				fe.Add(prefix+"service", "环境参数不应指定所属服务")
				continue
			}
		case "service":
			if p.Service == "" || strings.ContainsAny(p.Service, "|\x00") {
				fe.Add(prefix+"service", "请填写有效的所属服务")
				continue
			}
		default:
			fe.Add(prefix+"scope", "请选择环境参数或服务参数")
			continue
		}
		id := paramLookupKey(p.Scope, p.Service, p.Key)
		if first, ok := submitted[id]; ok {
			fe.Add(prefix+"key", fmt.Sprintf("与第 %d 项参数重复", first+1))
			continue
		}
		submitted[id] = i
	}
	return submittedPlan{bindings: bindings, parameters: submitted}
}
