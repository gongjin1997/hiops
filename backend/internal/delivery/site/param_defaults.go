package site

import (
	"maps"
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
func ResolveParamDefaults(saved map[string]string, defs []version.ParamDefinition) map[string]string {
	values := maps.Clone(saved)
	if values == nil {
		values = make(map[string]string)
	}
	for _, d := range defs {
		key := paramLookupKey(d.Scope, d.Service, d.Key)
		if value, used := parameterValue(saved[key], d); used {
			values[key] = value
		}
	}
	return values
}
