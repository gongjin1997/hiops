package site

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"hiops/internal/delivery/version"
	"hiops/internal/deploy/foundation"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

type FoundationChoice struct {
	StackID string `json:"stackId" required:"true" label:"核对过的最近堆栈"`
	Service string `json:"service,omitempty" label:"所属服务，留空表示环境参数"`
}

type FoundationSuggestion struct {
	FoundationChoice
	Name      string            `json:"name"`
	Software  string            `json:"software"`
	Version   string            `json:"version"`
	Host      string            `json:"host"`
	LocalOnly bool              `json:"localOnly"`
	Source    string            `json:"source" enum:"install,existing"`
	CheckedAt string            `json:"checkedAt"`
	Values    map[string]string `json:"values" required:"true"`
}

// 建议只影响编辑页。来源不可用时仍可手填，不影响读取或保存产品规划。
func (s *Service) fillSuggestions(ctx context.Context, view *SitePlanView) {
	if s.DB == nil || len(view.Definitions) == 0 || view.Snapshot != nil {
		return
	}
	view.Suggestions = s.environmentParamSuggestions(ctx, view.EnvID, view.Definitions, view.Parameters)
	_ = store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		instances, err := foundation.Instances(ctx, tx, view.EnvID, "")
		if err == nil {
			view.Foundations = foundationSuggestions(view, instances)
		}
		return err
	})
}

// 不跨范围拼接端点。一个实例的全部输出必须同时适用于同一服务或环境，而且尚未保存。
func foundationSuggestions(view *SitePlanView, instances []foundation.FoundationInstance) []FoundationSuggestion {
	if len(instances) == 0 {
		return nil
	}
	declared := map[string]map[string]version.ParamDefinition{}
	saved := map[string]bool{}
	for _, p := range view.Parameters {
		saved[paramLookupKey(p.Scope, p.Service, p.Key)] = true
	}
	for _, d := range view.Definitions {
		if d.IsSensitive() || d.Type == "jdbc" || saved[paramLookupKey(d.Scope, d.Service, d.Key)] {
			continue
		}
		if declared[d.Service] == nil {
			declared[d.Service] = map[string]version.ParamDefinition{}
		}
		declared[d.Service][d.Key] = d
	}
	hosts := map[string]string{}
	for _, b := range view.Bindings {
		if len(b.Hosts) == 1 && b.DynamicGroupID == "" {
			hosts[b.ServiceName] = b.Hosts[0]
		}
	}
	var scopes []string
	if declared[""] != nil {
		scopes = append(scopes, "")
	}
	for _, svc := range view.Services {
		if svc.TargetKind != "host" || svc.TargetIssue != "" {
			delete(hosts, svc.Name)
		}
		if declared[svc.Name] != nil {
			scopes = append(scopes, svc.Name)
		}
	}
	var out []FoundationSuggestion
	for _, row := range instances {
		if row.Reason != "" || row.CheckedAt == "" || len(row.Values) == 0 {
			continue
		}
		for _, svc := range scopes {
			if row.LocalOnly && (svc == "" || hosts[svc] != row.Host) {
				continue
			}
			if !acceptsInstance(declared[svc], row.Values) {
				continue
			}
			out = append(out, FoundationSuggestion{FoundationChoice: FoundationChoice{StackID: row.StackID, Service: svc},
				Name: row.Name, Software: row.Software, Version: row.Version, Host: row.Host, LocalOnly: row.LocalOnly, Source: row.Source, CheckedAt: row.CheckedAt, Values: row.Values})
		}
	}
	return out
}

func acceptsInstance(defs map[string]version.ParamDefinition, values map[string]string) bool {
	for key, value := range values {
		if d, ok := defs[key]; !ok || d.ValueIssue(value) != "" {
			return false
		}
	}
	return true
}

// 只接收用户选中的来源和范围。事务内按现行产品、服务绑定和最近一次真实检查重新取值。
func (s *Service) adoptFoundation(ctx context.Context, tx *sql.Tx, env string, sel PlanSelection, pv *version.SitePlanVersion, req *SavePlanRequest) error {
	source := req.Foundation
	if pv == nil || source.StackID == "" || strings.ContainsRune(source.StackID, 0) || len(req.Parameters)+len(req.Bindings)+len(req.Databases) > 0 {
		var fields httpx.FieldErrors
		fields.Add("foundation", "请选定版本、单独采用一个已检查的基础软件实例")
		return fields.Err()
	}
	if err := LockPlanning(ctx, tx, env, req.Product); err != nil {
		return err
	}
	view, err := s.readSitePlanTx(ctx, tx, env, sel, pv, submittedPlan{})
	if err != nil {
		return err
	}
	current, err := foundation.Instances(ctx, tx, env, source.StackID)
	if err != nil {
		return err
	}
	for _, option := range foundationSuggestions(&view, current) {
		if option.FoundationChoice != *source {
			continue
		}
		scope := "environment"
		if source.Service != "" {
			scope = "service"
		}
		for _, key := range slices.Sorted(maps.Keys(option.Values)) {
			req.Parameters = append(req.Parameters, ParamValueInput{Scope: scope, Service: source.Service, Key: key, Value: option.Values[key]})
		}
		return nil
	}
	return errSuggestionChanged
}

// 手工修改参数可替换来源。改换节点、动态分组或部署方式不能把本机结果静默带到新目标。
func localIssues(defs []version.ParamDefinition, params []ParamValueView, bindings []ServiceBinding, targets map[string]DeploymentTarget) []string {
	var out []string
	for _, p := range params {
		if p.FoundationHost == "" || !slices.ContainsFunc(defs, func(d version.ParamDefinition) bool { return d.Service == p.Service && d.Key == p.Key }) {
			continue
		}
		if p.foundationNodeChanged {
			out = append(out, "服务 "+p.Service+" 的 "+p.Key+" 仅适用于原节点 "+p.FoundationHost+"，节点已变更或停用，请重新核对")
			continue
		}
		t := targets[p.Service]
		if t.Kind != "host" || len(t.Hosts) != 1 || t.Hosts[0] != p.FoundationHost ||
			slices.ContainsFunc(bindings, func(b ServiceBinding) bool { return b.ServiceName == p.Service && b.DynamicGroupID != "" }) {
			out = append(out, "服务 "+p.Service+" 的 "+p.Key+" 仅适用于主机 "+p.FoundationHost+"，请核对部署目标或重新填写参数")
		}
	}
	return out
}
