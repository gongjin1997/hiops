package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
)

const (
	maxTemplateParamKeyLen  = 128
	maxTemplateParamTextLen = 2000
)

// UnmarshalJSON keeps the names of fields with a wrong type, so that validation
// can answer 422 with their position instead of refusing the whole body.
func (p *TemplateParam) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*p = TemplateParam{}
	for name, dst := range map[string]any{
		"key": &p.Key, "label": &p.Label, "type": &p.Type, "defaultValue": &p.DefaultValue,
		"description": &p.Description, "required": &p.Required, "sensitive": &p.Sensitive,
	} {
		if v, ok := raw[name]; ok && json.Unmarshal(v, dst) != nil {
			p.wrongType = append(p.wrongType, name)
		}
	}
	return nil
}

// ValidateAndNormalizeTemplateParams validates and normalizes template parameters
// for every template write, reporting field-located errors under parameters[i].*.
func ValidateAndNormalizeTemplateParams(params []TemplateParam) ([]TemplateParam, []httpx.FieldError) {
	var fields httpx.FieldErrors
	out := make([]TemplateParam, 0, len(params))
	seen := make(map[string]bool, len(params))
	for i, p := range params {
		prefix := fmt.Sprintf("parameters[%d].", i)
		text := func(field, value, name string, limit int) (string, bool) {
			value = strings.TrimSpace(value)
			if slices.Contains(p.wrongType, field) {
				fields.Add(prefix+field, name+"须为字符串")
				return "", false
			}
			if utf8.RuneCountInString(value) > limit {
				fields.Add(prefix+field, fmt.Sprintf("%s长度不能超过 %d 个字符", name, limit))
				return "", false
			}
			return value, true
		}
		norm := TemplateParam{Required: p.Required, Sensitive: p.Sensitive}
		if key, ok := text("key", p.Key, "模板参数名", maxTemplateParamKeyLen); ok {
			switch {
			case key == "":
				fields.Add(prefix+"key", "模板参数名不能为空")
			case hasInvalidParamKeyRune(key):
				fields.Add(prefix+"key", "模板参数名不能包含空白或控制字符")
			case seen[key]:
				fields.Add(prefix+"key", fmt.Sprintf("模板参数名 %q 重复", key))
			}
			norm.Key, seen[key] = key, true
		}
		for _, flag := range []string{"required", "sensitive"} {
			if slices.Contains(p.wrongType, flag) {
				fields.Add(prefix+flag, "模板参数 "+flag+" 字段须为布尔值")
			}
		}
		norm.Label, _ = text("label", p.Label, "模板参数显示名称", maxTemplateParamKeyLen)
		norm.Description, _ = text("description", p.Description, "模板参数说明", maxTemplateParamTextLen)
		switch p.Type {
		case contract.ParamTypeString, contract.ParamTypeHost, contract.ParamTypeBool:
			norm.Type = p.Type
			value, problem := paramDefault(p)
			if problem != "" {
				fields.Add(prefix+"defaultValue", problem)
			}
			norm.DefaultValue = value
		default:
			fields.Add(prefix+"type", "请选择模板参数类型：文本（string）、主机（host）或布尔（bool）")
		}
		out = append(out, norm)
	}
	if fields.Any() {
		return nil, fields.List()
	}
	return out, nil
}

// paramDefault returns the canonical default: text as typed, comma-separated
// host names, or "true" and "false". An empty string means no default.
func paramDefault(p TemplateParam) (value, problem string) {
	wrong := slices.Contains(p.wrongType, "defaultValue")
	switch p.Type {
	case contract.ParamTypeBool:
		v, provided, ok := contract.ParseStrictBoolValue(p.DefaultValue)
		if wrong || !ok {
			return "", "布尔类型参数的默认值仅支持 true 或 false"
		}
		if provided {
			return strconv.FormatBool(v), ""
		}
	case contract.ParamTypeHost:
		names, provided, ok := contract.FormatHostParamValue(p.DefaultValue)
		if wrong || !ok {
			return "", "主机类型参数的默认值须为逗号分隔的主机名"
		}
		if provided {
			return names, ""
		}
	default:
		if wrong {
			return "", "文本类型参数的默认值须为字符串"
		}
		if utf8.RuneCountInString(p.DefaultValue) > maxTemplateParamTextLen {
			return "", fmt.Sprintf("模板参数默认值长度不能超过 %d 个字符", maxTemplateParamTextLen)
		}
		return p.DefaultValue, ""
	}
	return "", ""
}

// ResolveStackParameters checks the values submitted for a new stack against the
// declarations of its templates. An omitted value takes the default, an explicit
// false does not. Errors are located under parameters.<key>.
func ResolveStackParameters(fields *httpx.FieldErrors, defs []TemplateParam, inputs map[string]json.RawMessage) map[string]string {
	resolved := map[string]string{}
	declared := make(map[string]bool, len(defs))
	for _, def := range defs {
		declared[def.Key] = true
		value, provided, problem := paramValue(def, inputs[def.Key])
		switch {
		case problem != "":
			fields.Add("parameters."+def.Key, problem)
		case provided:
			resolved[def.Key] = value
		case def.DefaultValue != "":
			resolved[def.Key] = def.DefaultValue
		case def.Required:
			fields.Add("parameters."+def.Key, fmt.Sprintf("必填参数 %q 未提供", def.Key))
		}
	}
	for key := range inputs {
		if !declared[key] {
			fields.Add("parameters."+key, fmt.Sprintf("模板没有声明参数 %q", key))
		}
	}
	return resolved
}

func paramValue(def TemplateParam, raw json.RawMessage) (value string, provided bool, problem string) {
	if isJSONNull(raw) {
		return "", false, ""
	}
	switch def.Type {
	case contract.ParamTypeBool:
		v, provided, ok := contract.ParseStrictBoolJSON(raw)
		if !ok {
			return "", false, fmt.Sprintf("布尔参数 %q 的值无效，仅支持 true 或 false", def.Key)
		}
		return strconv.FormatBool(v), provided, ""
	case contract.ParamTypeHost:
		var v any
		if json.Unmarshal(raw, &v) == nil {
			if names, provided, ok := contract.FormatHostParamValue(v); ok {
				return names, provided, ""
			}
		}
		return "", false, fmt.Sprintf("主机参数 %q 的值格式无效", def.Key)
	}
	if json.Unmarshal(raw, &value) != nil {
		return "", false, fmt.Sprintf("文本参数 %q 的值须为字符串", def.Key)
	}
	return value, value != "", ""
}

// mergeRunGroupMemberParams merges the declarations of all member templates by
// key. Two members cannot declare different types for the same key.
func mergeRunGroupMemberParams(fields *httpx.FieldErrors, templates []TemplateRecord) []TemplateParam {
	var merged []TemplateParam
	for _, tpl := range templates {
		for _, p := range tpl.Parameters {
			i := slices.IndexFunc(merged, func(m TemplateParam) bool { return m.Key == p.Key })
			if i < 0 {
				merged = append(merged, p)
				continue
			}
			cur := &merged[i]
			if cur.Type != p.Type {
				fields.Add("parameters."+p.Key, fmt.Sprintf("运行组成员模板对参数 %q 声明了冲突的类型（%s 与 %s）", p.Key, cur.Type, p.Type))
				continue
			}
			cur.Required = cur.Required || p.Required
			cur.Sensitive = cur.Sensitive || p.Sensitive
			if cur.DefaultValue == "" {
				cur.DefaultValue = p.DefaultValue
			}
		}
	}
	return merged
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

func hasInvalidParamKeyRune(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0
}
