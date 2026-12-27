// Package audit implements platform operation logs and environment audit trails.
package audit

import (
	"strings"
)

func isSensitiveLogKey(k string) bool {
	lower := strings.ToLower(strings.TrimSpace(k))
	for _, needle := range []string{"password", "passwd", "pwd", "secret", "accesskey", "token", "privatekey", "authorization", "adminpass", "dbpass", "signkey", "workkey", "apikey", "cookie"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func redactSensitiveJSONValue(v any) any {
	switch cur := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(cur))
		for k, val := range cur {
			if isSensitiveLogKey(k) {
				out[k] = "******"
			} else {
				out[k] = redactSensitiveJSONValue(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(cur))
		for i, item := range cur {
			out[i] = redactSensitiveJSONValue(item)
		}
		return out
	default:
		return v
	}
}
