package legacyconfig

import (
	"encoding/json"
	"liveops/internal/legacymodel"

	"strconv"
	"strings"
)

const invalidConfig = "应用服务配置类型不合规; key重复或者缺少key/value"

func checkConfig(config, configType string) *response {
	if !strings.EqualFold(configType, "JSON") {
		return new(fail(invalidConfig))
	}
	parsed, problem := legacymodel.ParseJSON(config, '[')
	if problem != "" {
		return new(jsonFailure(problem))
	}
	items, ok := parsed.([]any)
	if !ok {
		return new(systemFailure())
	}
	keys := make(map[string]struct{}, len(items))
	for _, item := range items {
		if item == nil {
			return new(fail(invalidConfig))
		}
		object, ok := item.(map[string]any)
		if !ok {
			return new(systemFailure())
		}
		key := value(jsonString(object["key"]))
		if key == "" || value(jsonString(object["value"])) == "" {
			return new(fail(invalidConfig))
		}
		if _, exists := keys[key]; exists {
			return new(fail(invalidConfig))
		}
		keys[key] = struct{}{}
	}
	return nil
}

func jsonString(v any) *string {
	switch v := v.(type) {
	case nil:
		return nil
	case string:
		return &v
	case json.Number:
		return new(v.String())
	case bool:
		return new(strconv.FormatBool(v))
	default:
		var out strings.Builder
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(v)
		return new(strings.TrimSuffix(out.String(), "\n"))
	}
}
