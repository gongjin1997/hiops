package catalog

import (
	"fmt"
	"reflect"
	"strings"
	"time"
)

const (
	FieldSourceCollected = "collected"
	FieldSourceManual    = "manual"
	FieldSourceImported  = "imported"

	fieldSourcesKey = "_field_sources"
)

// FieldProvenance records how and when a host asset field was populated.
type FieldProvenance struct {
	Source    string `json:"source"`
	UpdatedAt string `json:"updatedAt"`
}

func isSystemHostField(key string) bool {
	if strings.HasPrefix(key, "_") {
		return true
	}
	switch key {
	case "id", "appid", "appId", "host_name", "host_innerip",
		"created_by", "created_date", "last_updated_by", "last_updated_date",
		"status", "agent", "agent_status":
		return true
	}
	return false
}

func isEmptyHostValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// HostFieldSources returns a copy of the field provenance map stored on a host document.
func HostFieldSources(host doc) map[string]FieldProvenance {
	out := map[string]FieldProvenance{}
	if host == nil {
		return out
	}
	raw, ok := host[fieldSourcesKey].(map[string]any)
	if !ok {
		return out
	}
	for k, v := range raw {
		entry, ok := v.(map[string]any)
		if !ok {
			continue
		}
		src, _ := entry["source"].(string)
		ts, _ := entry["updatedAt"].(string)
		if src != "" {
			out[k] = FieldProvenance{Source: src, UpdatedAt: ts}
		}
	}
	return out
}

func ensureFieldSourcesMap(host doc) map[string]any {
	if existing, ok := host[fieldSourcesKey].(map[string]any); ok {
		return existing
	}
	m := map[string]any{}
	host[fieldSourcesKey] = m
	return m
}

// RecordHostFieldSources records the provenance source and timestamp for the given keys on host.
func RecordHostFieldSources(host doc, keys []string, source string, now time.Time) {
	if host == nil || len(keys) == 0 || source == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ts := now.UTC().Format(time.RFC3339)
	sources := ensureFieldSourcesMap(host)
	for _, k := range keys {
		if isSystemHostField(k) {
			continue
		}
		if isEmptyHostValue(host[k]) {
			if source == FieldSourceManual {
				delete(sources, k)
			}
			continue
		}
		sources[k] = map[string]any{
			"source":    source,
			"updatedAt": ts,
		}
	}
}

// ForgetHostFieldSources 忘掉这些字段是怎么来的，之后采集和规则可以改它们。
func ForgetHostFieldSources(host doc, keys []string) {
	sources := ensureFieldSourcesMap(host)
	for _, key := range keys {
		delete(sources, key)
	}
}

// IsManualHostField reports whether key was manually authored on host and currently holds a value.
func IsManualHostField(host doc, key string) bool {
	if host == nil || isEmptyHostValue(host[key]) {
		return false
	}
	sources := HostFieldSources(host)
	return sources[key].Source == FieldSourceManual
}

// MergeCollectedHostFields merges collected attributes into host without ever overwriting manual fields.
func MergeCollectedHostFields(host doc, collected map[string]any, now time.Time) (changed bool, skippedManual []string) {
	if host == nil || len(collected) == 0 {
		return false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ts := now.UTC().Format(time.RFC3339)
	sources := ensureFieldSourcesMap(host)
	for k, v := range collected {
		if v == nil || isEmptyHostValue(v) {
			continue
		}
		if !isSystemHostField(k) && IsManualHostField(host, k) {
			skippedManual = append(skippedManual, k)
			continue
		}
		if !hostValuesEqual(host[k], v) {
			host[k] = v
			changed = true
		}
		if !isSystemHostField(k) {
			prev, _ := sources[k].(map[string]any)
			if prev == nil || prev["source"] != FieldSourceCollected {
				changed = true
			}
			sources[k] = map[string]any{
				"source":    FieldSourceCollected,
				"updatedAt": ts,
			}
		}
	}
	return changed, skippedManual
}

func hostValuesEqual(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	// JSON number decoding can yield float64 or json.Number vs int/int64.
	switch a.(type) {
	case int, int32, int64, uint, uint64, float32, float64:
		switch b.(type) {
		case int, int32, int64, uint, uint64, float32, float64:
			return fmt.Sprint(a) == fmt.Sprint(b)
		}
	}
	return false
}
