package contract

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
)

// TemplateParam represents one template input parameter (D26: string, host, bool).
// DefaultValue is the single lossless wire representation: omitted when unset,
// and "true" or "false" when explicitly set on a boolean parameter.
type TemplateParam struct {
	Key          string `json:"key" label:"参数名" required:"true" minLength:"1" maxLength:"128"`
	Label        string `json:"label,omitempty" label:"显示名称" maxLength:"128"`
	Type         string `json:"type,omitempty" label:"参数类型" required:"true" enum:"string,host,bool"`
	DefaultValue string `json:"defaultValue,omitempty" label:"默认值" desc:"未设置默认值时省略；布尔参数显式默认值以 \"true\" 或 \"false\" 表示"`
	Description  string `json:"description,omitempty" label:"说明" maxLength:"2000"`
	Required     bool   `json:"required,omitempty" label:"是否必填"`
	Sensitive    bool   `json:"sensitive,omitempty" label:"是否敏感"`

	inputDefault any
	invalid      []string
}

const (
	maxTemplateParamKeyLen  = 128
	maxTemplateParamTextLen = 2000
)

// HasDefault reports whether this parameter declares an explicit default value.
// For boolean parameters, explicit "false" returns true while omitted/empty returns false.
func (p TemplateParam) HasDefault() bool {
	if p.Type == ParamTypeBool {
		return strings.TrimSpace(p.DefaultValue) != ""
	}
	return p.DefaultValue != ""
}

// 参数错误统一定位到 parameters[i].字段，保留显式 false 和未提供的区别。
func (p *TemplateParam) UnmarshalJSON(data []byte) error {
	var out TemplateParam
	fields, dup, ok := httpx.JSONMembers(data)
	if !ok {
		out.invalid = []string{""}
	}
	for name, raw := range fields {
		var dst any
		switch name {
		case "key":
			dst = &out.Key
		case "label":
			dst = &out.Label
		case "description":
			dst = &out.Description
		case "required":
			dst = &out.Required
		case "sensitive":
			dst = &out.Sensitive
		case "type":
			dst = &out.Type
		case "defaultValue":
			dst = &out.inputDefault
		}
		if dst == nil || dup[name] || (name != "defaultValue" && httpx.JSONNull(raw)) || json.Unmarshal(raw, dst) != nil {
			out.invalid = append(out.invalid, "."+name)
		}
	}
	// 存储的声明若有缺损，禁止向预览或执行记录公开默认值。
	if len(out.invalid) > 0 {
		slices.Sort(out.invalid)
		out.Sensitive = true
		out.inputDefault = nil
	} else if value, ok := out.inputDefault.(string); ok {
		out.DefaultValue = value
		out.inputDefault = nil
	}
	*p = out
	return nil
}

// ValidateAndNormalizeTemplateParams validates and normalizes template parameters
// for create/update/import endpoints, reporting field-located errors under parameters[i].*.
func ValidateAndNormalizeTemplateParams(params []TemplateParam) ([]TemplateParam, []httpx.FieldError) {
	if len(params) == 0 {
		return []TemplateParam{}, nil
	}
	var fields httpx.FieldErrors
	out := make([]TemplateParam, 0, len(params))
	seen := make(map[string]bool, len(params))

	for i, p := range params {
		prefix := fmt.Sprintf("parameters[%d]", i)
		if len(p.invalid) > 0 {
			for _, suffix := range p.invalid {
				fields.Add(prefix+suffix, "不支持此字段、重复填写或字段类型不正确")
			}
			continue
		}
		key := strings.TrimSpace(p.Key)
		if key == "" {
			fields.Add(prefix+".key", "模板参数名不能为空")
		} else if utf8.RuneCountInString(key) > maxTemplateParamKeyLen {
			fields.Add(prefix+".key", fmt.Sprintf("模板参数名长度不能超过 %d 个字符", maxTemplateParamKeyLen))
		} else if hasInvalidParamKeyRune(key) {
			fields.Add(prefix+".key", "模板参数名不能包含空白或控制字符")
		} else if seen[key] {
			fields.Add(prefix+".key", fmt.Sprintf("模板参数名 %q 重复", key))
		} else {
			seen[key] = true
		}

		label, desc := strings.TrimSpace(p.Label), strings.TrimSpace(p.Description)
		if utf8.RuneCountInString(label) > maxTemplateParamKeyLen {
			fields.Add(prefix+".label", fmt.Sprintf("模板参数显示名称长度不能超过 %d 个字符", maxTemplateParamKeyLen))
		}
		if utf8.RuneCountInString(desc) > maxTemplateParamTextLen {
			fields.Add(prefix+".description", fmt.Sprintf("模板参数说明长度不能超过 %d 个字符", maxTemplateParamTextLen))
		}
		normParam := TemplateParam{Key: key, Label: label, Type: p.Type, Description: desc, Required: p.Required, Sensitive: p.Sensitive}
		value := p.inputDefault
		if value == nil {
			value = p.DefaultValue
		}
		formatted, problem := parameterValue(p.Type, value)
		switch p.Type {
		case ParamTypeBool, ParamTypeString, ParamTypeHost:
			if problem != "" {
				fields.Add(prefix+".defaultValue", problem)
			} else if p.Type == ParamTypeString && utf8.RuneCountInString(formatted) > maxTemplateParamTextLen {
				fields.Add(prefix+".defaultValue", fmt.Sprintf("模板参数默认值长度不能超过 %d 个字符", maxTemplateParamTextLen))
			} else {
				normParam.DefaultValue = formatted
			}
		default:
			fields.Add(prefix+".type", problem)
		}
		out = append(out, normParam)
	}
	if fields.Any() {
		return nil, fields.List()
	}
	return out, nil
}

// 默认值、手填值和自动补全的值使用同一个类型规则。空字符串表示未提供。
func parameterValue(kind string, value any) (string, string) {
	switch kind {
	case ParamTypeBool:
		b, present, ok := ParseStrictBoolValue(value)
		if !ok {
			return "", "开关值仅支持 true 或 false"
		}
		if present {
			return strconv.FormatBool(b), ""
		}
	case ParamTypeHost:
		names, _, ok := FormatHostParamValue(value)
		if !ok {
			return "", "主机须为主机名字符串或主机名列表"
		}
		return names, ""
	case ParamTypeString:
		if value != nil {
			s, ok := value.(string)
			if !ok {
				return "", "文本参数须为字符串"
			}
			return s, ""
		}
	default:
		return "", "模板参数类型仅支持 string、host 或 bool"
	}
	return "", ""
}

func hasInvalidParamKeyRune(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ResolveStackParameters resolves only the parameters declared by this template or group.
func ResolveStackParameters(fields *httpx.FieldErrors, defs []TemplateParam, rawInputs map[string]json.RawMessage) map[string]string {
	resolved := make(map[string]string, len(defs))
	declared := make(map[string]bool, len(defs))
	for _, def := range defs {
		key := strings.TrimSpace(def.Key)
		path := "parameters." + key
		if key == "" || declared[key] || len(def.invalid) > 0 {
			fields.Add(path, "模板参数声明无效，请核对模板版本")
			continue
		}
		declared[key] = true
		var input any
		if raw, ok := rawInputs[key]; ok && json.Unmarshal(raw, &input) != nil {
			fields.Add(path, "参数值格式无效")
			continue
		}
		value, issue := parameterValue(def.Type, input)
		if issue == "" && value == "" && def.DefaultValue != "" {
			value, issue = parameterValue(def.Type, def.DefaultValue)
		}
		switch {
		case issue != "":
			fields.Add(path, issue)
		case value != "":
			resolved[key] = value
		case def.Required:
			fields.Add(path, fmt.Sprintf("必填参数 %q 未提供", key))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(rawInputs)) {
		if !declared[key] {
			fields.Add("parameters."+key, "未声明此参数，请核对名称或刷新模板版本")
		}
	}
	if len(resolved) == 0 {
		return nil
	}
	return resolved
}

func (p TemplateParam) StackShared() bool {
	return p.Key != "" && p.Key != "hostName" && p.Key != "hostIp" && p.Key != "stackId" &&
		!strings.ContainsAny(p.Key, "{}") && !p.Sensitive && (p.Type == ParamTypeString || p.Type == ParamTypeBool)
}
