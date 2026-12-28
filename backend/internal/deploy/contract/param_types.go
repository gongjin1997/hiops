package contract

import (
	"encoding/json"
	"strings"
)

// The three template parameter types.
const (
	ParamTypeString = "string"
	ParamTypeHost   = "host"
	ParamTypeBool   = "bool"
)

// ParseStrictBoolValue parses a boolean template parameter value while strictly
// distinguishing unprovided (nil or empty string) from explicit false.
// Only Go bool values and exact lowercase strings "true"/"false" are accepted;
// numeric or loose values such as "1", "0", "yes", "no", "on", "off" are rejected.
func ParseStrictBoolValue(raw any) (val bool, provided bool, ok bool) {
	switch v := raw.(type) {
	case nil:
		return false, false, true
	case bool:
		return v, true, true
	case string:
		switch strings.TrimSpace(v) {
		case "":
			return false, false, true
		case "true":
			return true, true, true
		case "false":
			return false, true, true
		}
	}
	return false, true, false
}

// ParseStrictBoolJSON parses a raw JSON boolean parameter value (or JSON string)
// strictly distinguishing omitted/null/empty-string from explicit false.
func ParseStrictBoolJSON(raw json.RawMessage) (val bool, provided bool, ok bool) {
	if len(raw) == 0 {
		return false, false, true
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false, true, false
	}
	return ParseStrictBoolValue(v)
}

// FormatHostParamValue turns a host selection, either a list of names or one
// comma-separated text, into comma-separated names.
func FormatHostParamValue(raw any) (text string, provided bool, ok bool) {
	var names []string
	switch v := raw.(type) {
	case nil:
		return "", false, true
	case string:
		if strings.TrimSpace(v) == "" {
			return "", false, true
		}
		names = strings.Split(v, ",")
	case []string:
		names = v
	case []any:
		for _, item := range v {
			name, isText := item.(string)
			if !isText {
				return "", true, false
			}
			names = append(names, name)
		}
	default:
		return "", true, false
	}
	if len(names) == 0 {
		return "", false, true
	}
	out := make([]string, len(names))
	for i, name := range names {
		if out[i] = strings.TrimSpace(name); out[i] == "" {
			return "", true, false
		}
	}
	return strings.Join(out, ","), true, true
}
