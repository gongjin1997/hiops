package site

import (
	"maps"
	"slices"
	"strings"

	"hiops/internal/delivery/version"
)

// A blank site value has the same meaning as an omitted value for its
// declared scope. Whitespace inside a non-blank value is significant.
func parameterValue(saved string, def version.ParamDefinition) (string, bool) {
	if strings.TrimSpace(saved) == "" && strings.TrimSpace(def.DefaultValue) != "" {
		return def.DefaultValue, true
	}
	return saved, false
}

// ResolveParamDefaults returns the values available to one version before
// service overrides are applied. The result may contain secrets.
func ResolveParamDefaults(saved map[string]string, defs []version.ParamDefinition, kind string) map[string]string {
	values := maps.Clone(saved)
	if values == nil {
		values = make(map[string]string)
	}
	for _, d := range defs {
		key := paramLookupKey(d.Scope, d.Service, d.Key)
		if kind != "" && d.TargetKind != "" && kind != d.TargetKind {
			delete(values, key)
			continue
		}
		if value, used := parameterValue(saved[key], d); used {
			values[key] = value
		}
	}
	return values
}

// 普通参数在两条交付路径间共享。限定目标的参数只用于双模式服务。
// 在服务范围内校验必填项，显式切换方式不会覆盖另一侧已保存的参数。
type planParameters struct {
	definitions []version.ParamDefinition
	inactive    map[string]bool
}

func selectParameters(defs []version.ParamDefinition, bindings []ServiceBinding, services []string) planParameters {
	containers := map[string]bool{}
	for _, b := range bindings {
		if b.TargetKind == "container" {
			containers[b.ServiceName] = true
		}
	}
	out := planParameters{inactive: map[string]bool{}}
	for _, d := range defs {
		if d.TargetKind != "" && (d.TargetKind == "container") != containers[d.Service] {
			out.inactive[paramLookupKey(d.Scope, d.Service, d.Key)] = true
			continue
		}
		if d.Scope == "service" && len(services) != 0 && !slices.Contains(services, d.Service) {
			continue
		}
		out.definitions = append(out.definitions, d)
	}
	return out
}

func (p planParameters) resolve(saved map[string]string) map[string]string {
	values := ResolveParamDefaults(saved, p.definitions, "")
	for key := range p.inactive {
		delete(values, key)
	}
	return values
}
