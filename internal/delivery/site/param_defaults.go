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

// ResolveParamSnapshot prepares a single version's execution and display
// copies. Never apply new defaults to a snapshot that was already frozen.
func ResolveParamSnapshot(saved map[string]string, entries []ParamSnapshotEntry, defs []version.ParamDefinition) (map[string]string, []ParamSnapshotEntry) {
	values := ResolveParamDefaults(saved, defs)
	display := slices.Clone(entries)
	byKey := make(map[string]int, len(entries))
	for i, e := range display {
		byKey[paramLookupKey(e.Scope, e.ServiceName, e.Key)] = i
		if e.Sensitive {
			display[i].Value = "已设置"
		}
	}
	for _, d := range defs {
		key := paramLookupKey(d.Scope, d.Service, d.Key)
		i, found := byKey[key]
		if value := values[key]; value != saved[key] {
			if !found {
				i = len(display)
				byKey[key] = i
				display = append(display, ParamSnapshotEntry{Scope: d.Scope, ServiceName: d.Service, Key: d.Key})
			}
			display[i].Value = value
		} else if !found {
			continue
		}
		if display[i].Sensitive || d.IsSensitive() {
			display[i].Sensitive = true
			display[i].Value = "已设置"
		}
	}
	return values, display
}
