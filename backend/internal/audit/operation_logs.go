// Package audit implements platform operation logs and environment audit trails.
package audit

import (
	"encoding/json"
	"errors"
	"strings"

	"hiops/internal/store"
)

var keySeparators = strings.NewReplacer("_", "", "-", "", ".", "", " ", "")

func isSensitiveLogKey(k string) bool {
	lower := keySeparators.Replace(strings.ToLower(strings.TrimSpace(k)))
	for _, needle := range []string{"password", "passwd", "pwd", "secret", "accesskey", "token", "privatekey", "authorization", "adminpass", "dbpass", "signkey", "workkey", "apikey", "cookie"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// Normalize typed values into a private JSON tree so redaction and subject
// attribution never mutate a caller's detail. Never log an empty replacement
// for an event that cannot be encoded.
func auditDetail(detail map[string]any, subjectType string) ([]byte, error) {
	if len(detail) == 0 && subjectType != store.SubjectTypePersonalToken {
		return []byte("{}"), nil
	}
	normalized := map[string]any{}
	if len(detail) > 0 {
		raw, err := json.Marshal(detail)
		if err != nil || json.Unmarshal(raw, &normalized) != nil {
			return nil, errors.New("审计详情无法编码为 JSON")
		}
		redactDetail(normalized)
	}
	if subjectType == store.SubjectTypePersonalToken {
		normalized["authSubjectType"] = subjectType
	}
	return json.Marshal(normalized)
}

func redactDetail(v any) {
	switch cur := v.(type) {
	case map[string]any:
		for k, val := range cur {
			if isSensitiveLogKey(k) {
				cur[k] = "******"
			} else {
				redactDetail(val)
			}
		}
	case []any:
		for _, item := range cur {
			redactDetail(item)
		}
	}
}
