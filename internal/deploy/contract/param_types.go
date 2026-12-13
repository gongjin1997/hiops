package contract

import (
	"encoding/json"
	"strings"
)

const (
	// ParamTypeString is the canonical text parameter type across deploy templates.
	ParamTypeString = "string"
	// ParamTypeHosts is the legacy deploy-engine host-list parameter type.
	ParamTypeHosts = "hosts"
	// ParamTypeBoolean is the legacy deploy-engine boolean parameter type.
	ParamTypeBoolean = "boolean"
	// ParamTypeAPIHost is the canonical /api/v1 template host parameter type.
	ParamTypeAPIHost = "host"
	// ParamTypeAPIBool is the canonical /api/v1 template boolean parameter type.
	ParamTypeAPIBool = "bool"
)

// NormalizeLegacyParamType normalizes a template parameter type into the legacy
// deploy-engine vocabulary ("string", "hosts", "boolean"). An empty string
// defaults to "string" for compatibility with historical templates.
func NormalizeLegacyParamType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ParamTypeString:
		return ParamTypeString, true
	case ParamTypeHosts, ParamTypeAPIHost:
		return ParamTypeHosts, true
	case ParamTypeBoolean, ParamTypeAPIBool:
		return ParamTypeBoolean, true
	default:
		return "", false
	}
}

// NormalizeAPIParamType normalizes a template parameter type into the canonical
// /api/v1 vocabulary ("string", "host", "bool"). An empty string defaults to
// "string" for compatibility with historical templates.
func NormalizeAPIParamType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ParamTypeString:
		return ParamTypeString, true
	case ParamTypeAPIHost, ParamTypeHosts:
		return ParamTypeAPIHost, true
	case ParamTypeAPIBool, ParamTypeBoolean:
		return ParamTypeAPIBool, true
	default:
		return "", false
	}
}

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
		trimmed := strings.TrimSpace(v)
		switch trimmed {
		case "":
			return false, false, true
		case "true":
			return true, true, true
		case "false":
			return false, true, true
		default:
			return false, true, false
		}
	default:
		return false, true, false
	}
}

// ParseStrictBoolJSON parses a raw JSON value for a boolean template parameter,
// strictly distinguishing omitted/null/empty-string from explicit false.
func ParseStrictBoolJSON(raw json.RawMessage) (val bool, provided bool, ok bool) {
	trimmed := strings.TrimSpace(string(raw))
	switch trimmed {
	case "", "null":
		return false, false, true
	case "true":
		return true, true, true
	case "false":
		return false, true, true
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return false, true, false
		}
		return ParseStrictBoolValue(s)
	}
	return false, true, false
}

// FormatHostParamValue formats a host parameter value (comma-separated string or
// legacy host-object slice) into a normalized comma-separated hostName string.
func FormatHostParamValue(raw any) (text string, provided bool, ok bool) {
	switch v := raw.(type) {
	case nil:
		return "", false, true
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return "", false, true
		}
		if strings.HasPrefix(trimmed, "[") {
			var decoded []any
			if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
				return "", true, false
			}
			return formatHostSlice(decoded)
		}
		parts := strings.Split(trimmed, ",")
		names := make([]string, 0, len(parts))
		for _, part := range parts {
			name := strings.TrimSpace(part)
			if name == "" {
				return "", true, false
			}
			names = append(names, name)
		}
		return strings.Join(names, ","), true, true
	case []any:
		return formatHostSlice(v)
	case []Document:
		items := make([]any, len(v))
		for i, doc := range v {
			items[i] = map[string]any(doc)
		}
		return formatHostSlice(items)
	case []string:
		if len(v) == 0 {
			return "", false, true
		}
		names := make([]string, 0, len(v))
		for _, part := range v {
			name := strings.TrimSpace(part)
			if name == "" {
				return "", true, false
			}
			names = append(names, name)
		}
		return strings.Join(names, ","), true, true
	default:
		return "", true, false
	}
}

func formatHostSlice(items []any) (string, bool, bool) {
	if len(items) == 0 {
		return "", false, true
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		switch elem := item.(type) {
		case string:
			name := strings.TrimSpace(elem)
			if name == "" {
				return "", true, false
			}
			names = append(names, name)
		case map[string]any:
			name := strings.TrimSpace(Document(elem).String("hostName"))
			if name == "" {
				return "", true, false
			}
			names = append(names, name)
		case Document:
			name := strings.TrimSpace(elem.String("hostName"))
			if name == "" {
				return "", true, false
			}
			names = append(names, name)
		default:
			return "", true, false
		}
	}
	return strings.Join(names, ","), true, true
}
