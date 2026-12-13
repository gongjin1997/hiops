package api

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
)

const (
	// ParamTypeString declares a text template parameter.
	ParamTypeString = "string"
	// ParamTypeHost declares a host-list template parameter.
	ParamTypeHost = "host"
	// ParamTypeBool declares a boolean template parameter (D26).
	ParamTypeBool = "bool"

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

// DefaultBoolValue returns the typed boolean default value when this parameter
// is a boolean parameter with an explicit "true" or "false" default.
func (p TemplateParam) DefaultBoolValue() (bool, bool) {
	if p.Type != ParamTypeBool {
		return false, false
	}
	val, provided, ok := contract.ParseStrictBoolValue(p.DefaultValue)
	return val, provided && ok
}

// UnmarshalJSON captures raw JSON values for type, defaultValue, and defaultBool so
// validation can accept JSON booleans (false/true) and return field-located 422 errors
// for malformed field types instead of opaque 400 decode errors.
func (p *TemplateParam) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var out TemplateParam
	if v, ok := raw["key"]; ok && !isJSONNull(v) {
		if err := json.Unmarshal(v, &out.Key); err != nil {
			out.rawKeyInvalid = true
		}
	}
	if v, ok := raw["label"]; ok && !isJSONNull(v) {
		if err := json.Unmarshal(v, &out.Label); err != nil {
			out.rawLabelInvalid = true
		}
	}
	if v, ok := raw["description"]; ok && !isJSONNull(v) {
		if err := json.Unmarshal(v, &out.Description); err != nil {
			out.rawDescInvalid = true
		}
	}
	if v, ok := raw["required"]; ok && !isJSONNull(v) {
		if err := json.Unmarshal(v, &out.Required); err != nil {
			out.rawRequiredInvalid = true
		}
	}
	if v, ok := raw["sensitive"]; ok && !isJSONNull(v) {
		if err := json.Unmarshal(v, &out.Sensitive); err != nil {
			out.rawSensitiveInvalid = true
		}
	}
	if v, ok := raw["type"]; ok {
		out.hasRawType = true
		out.rawType = append(json.RawMessage(nil), v...)
		if !isJSONNull(v) {
			if err := json.Unmarshal(v, &out.Type); err != nil {
				out.rawTypeInvalid = true
			}
		}
	}
	if v, ok := raw["defaultValue"]; ok {
		out.hasRawDefault = true
		out.rawDefault = append(json.RawMessage(nil), v...)
		if !isJSONNull(v) {
			var s string
			if err := json.Unmarshal(v, &s); err == nil {
				out.DefaultValue = s
			} else {
				var b bool
				if err := json.Unmarshal(v, &b); err == nil {
					out.DefaultValue = strconv.FormatBool(b)
					out.rawDefaultIsBool = true
					out.rawDefaultBoolVal = b
				} else {
					out.rawDefaultInvalid = true
				}
			}
		}
	}
	if v, ok := raw["defaultBool"]; ok {
		out.hasRawDefBool = true
		out.rawDefaultBool = append(json.RawMessage(nil), v...)
		if !isJSONNull(v) {
			var b bool
			if err := json.Unmarshal(v, &b); err == nil {
				out.inputDefaultBool = &b
			} else {
				out.rawDefBoolInvalid = true
			}
		}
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
		if p.rawKeyInvalid {
			fields.Add(prefix+".key", "模板参数名须为字符串")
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

		if p.rawRequiredInvalid {
			fields.Add(prefix+".required", "模板参数 required 字段须为布尔值")
		}
		if p.rawSensitiveInvalid {
			fields.Add(prefix+".sensitive", "模板参数 sensitive 字段须为布尔值")
		}

		var canonicalType string
		if p.rawTypeInvalid {
			fields.Add(prefix+".type", "模板参数类型须为字符串，仅支持文本（string）、主机（host）或布尔（bool/boolean）")
		} else {
			norm, ok := contract.NormalizeAPIParamType(p.Type)
			if !ok {
				fields.Add(prefix+".type", fmt.Sprintf("不支持的模板参数类型 %q，仅支持文本（string）、主机（host）或布尔（bool/boolean）", strings.TrimSpace(p.Type)))
			} else {
				canonicalType = norm
			}
		}

		var label string
		if p.rawLabelInvalid {
			fields.Add(prefix+".label", "模板参数显示名称须为字符串")
		} else {
			label = strings.TrimSpace(p.Label)
			if utf8.RuneCountInString(label) > maxTemplateParamKeyLen {
				fields.Add(prefix+".label", fmt.Sprintf("模板参数显示名称长度不能超过 %d 个字符", maxTemplateParamKeyLen))
			}
		}
		var desc string
		if p.rawDescInvalid {
			fields.Add(prefix+".description", "模板参数说明须为字符串")
		} else {
			desc = strings.TrimSpace(p.Description)
			if utf8.RuneCountInString(desc) > maxTemplateParamTextLen {
				fields.Add(prefix+".description", fmt.Sprintf("模板参数说明长度不能超过 %d 个字符", maxTemplateParamTextLen))
			}
		}

		normParam := TemplateParam{
			Key:         key,
			Label:       label,
			Type:        canonicalType,
			Description: desc,
			Required:    p.Required,
			Sensitive:   p.Sensitive,
		}
		if canonicalType != "" {
			validateParamDefault(&fields, prefix, canonicalType, p, &normParam)
		}
		out = append(out, normParam)
	}
	if fields.Any() {
		return nil, fields.List()
	}
	return out, nil
}

func validateParamDefault(fields *httpx.FieldErrors, prefix, canonicalType string, in TemplateParam, out *TemplateParam) {
	if in.rawDefBoolInvalid {
		fields.Add(prefix+".defaultBool", "布尔默认值字段 defaultBool 须为布尔值 true 或 false")
		return
	}
	switch canonicalType {
	case ParamTypeBool:
		var (
			valFromDefault   bool
			hasFromDefault   bool
			explicitEmptyDef bool
			defaultValid     = true
			valFromDefBool   bool
			hasFromDefBool   bool
		)
		if in.hasRawDefault {
			valFromDefault, hasFromDefault, defaultValid = contract.ParseStrictBoolJSON(in.rawDefault)
			if defaultValid && !hasFromDefault && !isJSONNull(in.rawDefault) {
				explicitEmptyDef = true
			}
		} else if in.DefaultValue != "" {
			valFromDefault, hasFromDefault, defaultValid = contract.ParseStrictBoolValue(in.DefaultValue)
		}
		if !defaultValid {
			fields.Add(prefix+".defaultValue", "布尔类型参数的默认值仅支持 true 或 false")
			return
		}
		if in.inputDefaultBool != nil {
			valFromDefBool = *in.inputDefaultBool
			hasFromDefBool = true
		}
		if hasFromDefBool && explicitEmptyDef {
			fields.Add(prefix+".defaultValue", "布尔类型参数的 defaultValue 与 defaultBool 取值不一致")
			return
		}
		if hasFromDefault && hasFromDefBool && valFromDefault != valFromDefBool {
			fields.Add(prefix+".defaultValue", "布尔类型参数的 defaultValue 与 defaultBool 取值不一致")
			return
		}
		if hasFromDefault {
			out.DefaultValue = strconv.FormatBool(valFromDefault)
		} else if hasFromDefBool {
			out.DefaultValue = strconv.FormatBool(valFromDefBool)
		}
	case ParamTypeString:
		if in.inputDefaultBool != nil || (in.hasRawDefBool && !isJSONNull(in.rawDefaultBool)) {
			fields.Add(prefix+".defaultBool", "仅布尔类型参数支持 defaultBool 字段")
			return
		}
		if in.hasRawDefault && !isJSONNull(in.rawDefault) {
			if in.rawDefaultIsBool || in.rawDefaultInvalid {
				fields.Add(prefix+".defaultValue", "文本类型参数的默认值须为字符串")
				return
			}
		}
		if utf8.RuneCountInString(in.DefaultValue) > maxTemplateParamTextLen {
			fields.Add(prefix+".defaultValue", fmt.Sprintf("模板参数默认值长度不能超过 %d 个字符", maxTemplateParamTextLen))
			return
		}
		out.DefaultValue = in.DefaultValue
	case ParamTypeHost:
		if in.inputDefaultBool != nil || (in.hasRawDefBool && !isJSONNull(in.rawDefaultBool)) {
			fields.Add(prefix+".defaultBool", "仅布尔类型参数支持 defaultBool 字段")
			return
		}
		if in.hasRawDefault && !isJSONNull(in.rawDefault) {
			if in.rawDefaultIsBool {
				fields.Add(prefix+".defaultValue", "主机类型参数的默认值须为主机名字符串或主机列表")
				return
			}
			var rawVal any
			if err := json.Unmarshal(in.rawDefault, &rawVal); err != nil {
				fields.Add(prefix+".defaultValue", "主机类型参数的默认值格式无效")
				return
			}
			formatted, provided, ok := contract.FormatHostParamValue(rawVal)
			if !ok {
				fields.Add(prefix+".defaultValue", "主机类型参数的默认值须为主机名字符串或主机列表")
				return
			}
			if provided {
				out.DefaultValue = formatted
			}
			return
		}
		if in.DefaultValue != "" {
			formatted, provided, ok := contract.FormatHostParamValue(in.DefaultValue)
			if !ok {
				fields.Add(prefix+".defaultValue", "主机类型参数的默认值须为主机名字符串或主机列表")
				return
			}
			if provided {
				out.DefaultValue = formatted
			}
		}
	}
}

// ResolveStackParameters validates and normalizes stack/run-group creation parameter
// inputs against declared template parameters. It explicitly distinguishes omitted/null
// values from explicit boolean false, applies declared defaults only when omitted, and
// reports field-located errors under parameters.<key>.
func ResolveStackParameters(fields *httpx.FieldErrors, defs []TemplateParam, rawInputs map[string]json.RawMessage) map[string]string {
	resolved := map[string]string{}
	declared := make(map[string]TemplateParam, len(defs))

	for _, def := range defs {
		key := strings.TrimSpace(def.Key)
		if key == "" {
			continue
		}
		declared[key] = def
		fieldPath := "parameters." + key
		rawVal, keyExists := rawInputs[key]

		switch def.Type {
		case ParamTypeBool:
			var (
				val      bool
				provided bool
				ok       = true
			)
			if keyExists {
				val, provided, ok = contract.ParseStrictBoolJSON(rawVal)
			}
			if !ok {
				fields.Add(fieldPath, fmt.Sprintf("布尔参数 %q 的值无效，仅支持 true 或 false", key))
				continue
			}
			if provided {
				resolved[key] = strconv.FormatBool(val)
				continue
			}
			if defVal, hasDef := def.DefaultBoolValue(); hasDef {
				resolved[key] = strconv.FormatBool(defVal)
				continue
			}
			if def.Required {
				fields.Add(fieldPath, fmt.Sprintf("必填布尔参数 %q 未提供", key))
			}
		case ParamTypeHost:
			var (
				formatted string
				provided  bool
				ok        = true
			)
			if keyExists && !isJSONNull(rawVal) {
				var parsed any
				if err := json.Unmarshal(rawVal, &parsed); err != nil {
					ok = false
				} else {
					formatted, provided, ok = contract.FormatHostParamValue(parsed)
				}
			}
			if !ok {
				fields.Add(fieldPath, fmt.Sprintf("主机参数 %q 的值格式无效", key))
				continue
			}
			if provided {
				resolved[key] = formatted
				continue
			}
			if def.DefaultValue != "" {
				resolved[key] = def.DefaultValue
				continue
			}
			if def.Required {
				fields.Add(fieldPath, fmt.Sprintf("必填主机参数 %q 未提供", key))
			}
		default:
			var (
				text     string
				provided bool
				ok       = true
			)
			if keyExists && !isJSONNull(rawVal) {
				if err := json.Unmarshal(rawVal, &text); err != nil {
					ok = false
				} else if text != "" {
					provided = true
				}
			}
			if !ok {
				fields.Add(fieldPath, fmt.Sprintf("文本参数 %q 的值须为字符串", key))
				continue
			}
			if provided {
				resolved[key] = text
				continue
			}
			if def.DefaultValue != "" {
				resolved[key] = def.DefaultValue
				continue
			}
			if def.Required {
				fields.Add(fieldPath, fmt.Sprintf("必填参数 %q 未提供", key))
			}
		}
	}

	// Preserve extra undeclared string/bool inputs for compatibility with legacy callers.
	for key, rawVal := range rawInputs {
		if _, isDecl := declared[key]; isDecl || isJSONNull(rawVal) {
			continue
		}
		var s string
		if err := json.Unmarshal(rawVal, &s); err == nil {
			if s != "" {
				resolved[key] = s
			}
			continue
		}
		var b bool
		if err := json.Unmarshal(rawVal, &b); err == nil {
			resolved[key] = strconv.FormatBool(b)
			continue
		}
		fields.Add("parameters."+key, fmt.Sprintf("参数 %q 的值格式无效", key))
	}

	if len(resolved) == 0 {
		return nil
	}
	return resolved
}

// normalizeTemplateParamForRead canonicalizes stored TemplateParam fields on read
// without rejecting historical unknown types.
func normalizeTemplateParamForRead(p TemplateParam) TemplateParam {
	p.Key = strings.TrimSpace(p.Key)
	p.Label = strings.TrimSpace(p.Label)
	p.Description = strings.TrimSpace(p.Description)
	if norm, ok := contract.NormalizeAPIParamType(p.Type); ok {
		p.Type = norm
	} else {
		p.Type = strings.TrimSpace(p.Type)
	}
	if p.Type == ParamTypeBool {
		if val, provided, ok := contract.ParseStrictBoolValue(p.DefaultValue); ok && provided {
			p.DefaultValue = strconv.FormatBool(val)
		} else if p.inputDefaultBool != nil {
			p.DefaultValue = strconv.FormatBool(*p.inputDefaultBool)
		} else if strings.TrimSpace(p.DefaultValue) == "" {
			p.DefaultValue = ""
		}
	}
	// Clear raw decode bookkeeping before returning/re-encoding.
	p.rawType = nil
	p.hasRawType = false
	p.rawDefault = nil
	p.hasRawDefault = false
	p.rawDefaultBool = nil
	p.hasRawDefBool = false
	p.inputDefaultBool = nil
	p.rawKeyInvalid = false
	p.rawLabelInvalid = false
	p.rawDescInvalid = false
	p.rawTypeInvalid = false
	p.rawDefaultInvalid = false
	p.rawDefaultIsBool = false
	p.rawDefaultBoolVal = false
	p.rawDefBoolInvalid = false
	p.rawRequiredInvalid = false
	p.rawSensitiveInvalid = false
	return p
}

// validateRawTemplateParams strictly validates parameter declarations directly
// from a raw template JSON document (canonical parameters or legacy
// stepParams/declaredVars) without running the lenient read decoder first.
func validateRawTemplateParams(raw []byte) ([]TemplateParam, []httpx.FieldError) {
	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, []httpx.FieldError{{Field: "parameters", Message: "模板参数结构格式无效"}}
	}
	if rawParams, hasParams := rawMap["parameters"]; hasParams && rawParams != nil {
		var holder struct {
			Parameters []TemplateParam `json:"parameters"`
		}
		if err := json.Unmarshal(raw, &holder); err != nil {
			return nil, []httpx.FieldError{{Field: "parameters", Message: "模板参数列表格式无效"}}
		}
		return ValidateAndNormalizeTemplateParams(holder.Parameters)
	}
	return ValidateAndNormalizeLegacyImportParams(rawMap)
}

// ValidateAndNormalizeLegacyImportParams strictly validates legacy stepParams
// and declaredVars entries during POST /deploy/templates/import when canonical
// parameters are absent. Every invalid type or default value is rejected and
// reported against its original field path (e.g. stepParams[0].type,
// stepParams[0].value, declaredVars[0].varType, declaredVars[0].defaultVal).
func ValidateAndNormalizeLegacyImportParams(doc map[string]any) ([]TemplateParam, []httpx.FieldError) {
	var fields httpx.FieldErrors
	var out []TemplateParam
	type paramOrigin struct {
		idx         int
		defField    string
		rawDef      any
		hasDef      bool
		hasExplicit bool
	}
	origins := map[string]paramOrigin{}

	parseDefault := func(defField, paramType string, rawDef any) (string, bool) {
		switch paramType {
		case ParamTypeBool:
			bv, provided, validBool := contract.ParseStrictBoolValue(rawDef)
			if !validBool {
				fields.Add(defField, "布尔类型参数的默认值仅支持 true 或 false")
				return "", false
			}
			if provided {
				return strconv.FormatBool(bv), true
			}
			return "", true
		case ParamTypeHost:
			formatted, provided, validHost := contract.FormatHostParamValue(rawDef)
			if !validHost {
				fields.Add(defField, "主机类型参数的默认值须为主机名字符串或主机列表")
				return "", false
			}
			if provided {
				return formatted, true
			}
			return "", true
		case ParamTypeString:
			strVal, isStr := rawDef.(string)
			if !isStr {
				fields.Add(defField, "文本类型参数的默认值须为字符串")
				return "", false
			}
			if utf8.RuneCountInString(strVal) > maxTemplateParamTextLen {
				fields.Add(defField, fmt.Sprintf("模板参数默认值长度不能超过 %d 个字符", maxTemplateParamTextLen))
				return "", false
			}
			return strVal, true
		default:
			return "", false
		}
	}

	validateList := func(listKey string, keyFields, typeFields, descFields, defFields []string, allowMergeFromSteps bool) {
		rawList, exists := doc[listKey]
		if !exists || rawList == nil {
			return
		}
		items, ok := rawList.([]any)
		if !ok {
			fields.Add(listKey, fmt.Sprintf("%s 须为数组", listKey))
			return
		}
		seenInList := make(map[string]bool, len(items))
		for i, item := range items {
			prefix := fmt.Sprintf("%s[%d]", listKey, i)
			m, ok := item.(map[string]any)
			if !ok {
				fields.Add(prefix, fmt.Sprintf("%s 元素须为对象", listKey))
				continue
			}

			keyRaw, keyField, _, keyOK := extractStrictStringField(m, prefix, keyFields...)
			var key string
			if !keyOK {
				fields.Add(keyField, "模板参数名须为字符串")
			} else {
				key = strings.TrimSpace(keyRaw)
				if key == "" {
					fields.Add(keyField, "模板参数名不能为空")
				} else if utf8.RuneCountInString(key) > maxTemplateParamKeyLen {
					fields.Add(keyField, fmt.Sprintf("模板参数名长度不能超过 %d 个字符", maxTemplateParamKeyLen))
				} else if hasInvalidParamKeyRune(key) {
					fields.Add(keyField, "模板参数名不能包含空白或控制字符")
				} else if seenInList[key] {
					fields.Add(keyField, fmt.Sprintf("模板参数名 %q 重复", key))
				} else {
					seenInList[key] = true
				}
			}

			typeRaw, typeField, typePresent, typeOK := extractStrictStringField(m, prefix, typeFields...)
			var canonicalType string
			if !typeOK {
				fields.Add(typeField, "模板参数类型须为字符串，仅支持文本（string）、主机（host/hosts）或布尔（bool/boolean）")
			} else {
				norm, valid := contract.NormalizeAPIParamType(typeRaw)
				if !valid {
					fields.Add(typeField, fmt.Sprintf("不支持的模板参数类型 %q，仅支持文本（string）、主机（host/hosts）或布尔（bool/boolean）", strings.TrimSpace(typeRaw)))
				} else {
					canonicalType = norm
				}
			}

			descRaw, descField, _, descOK := extractStrictStringField(m, prefix, descFields...)
			var desc string
			if !descOK {
				fields.Add(descField, "模板参数说明须为字符串")
			} else {
				desc = strings.TrimSpace(descRaw)
				if utf8.RuneCountInString(desc) > maxTemplateParamTextLen {
					fields.Add(descField, fmt.Sprintf("模板参数说明长度不能超过 %d 个字符", maxTemplateParamTextLen))
				}
			}

			var (
				rawDef   any
				defField string
				hasDef   bool
			)
			for _, cand := range defFields {
				if v, present := m[cand]; present && v != nil {
					rawDef = v
					defField = prefix + "." + cand
					hasDef = true
					break
				}
			}

			if allowMergeFromSteps && key != "" && canonicalType != "" {
				if orig, exists := origins[key]; exists {
					cur := out[orig.idx]
					effectiveType := cur.Type
					if cur.Type != canonicalType {
						if !typePresent {
							// Inherit declared type from stepParams when declaredVars omits varType/type.
							effectiveType = cur.Type
						} else if cur.Type == ParamTypeString && (canonicalType == ParamTypeBool || canonicalType == ParamTypeHost) {
							effectiveType = canonicalType
							cur.Type = effectiveType
							if orig.hasDef {
								reval, ok := parseDefault(orig.defField, effectiveType, orig.rawDef)
								if !ok {
									continue
								}
								cur.DefaultValue = reval
							}
						} else {
							fields.Add(typeField, fmt.Sprintf("参数 %q 的类型 %q 与 stepParams 中声明的 %q 冲突", key, canonicalType, cur.Type))
							continue
						}
					}

					var defVal string
					if hasDef {
						parsed, ok := parseDefault(defField, effectiveType, rawDef)
						if !ok {
							continue
						}
						defVal = parsed
					}
					if cur.Description == "" && desc != "" {
						cur.Description = desc
					}
					if defVal != "" {
						if cur.HasDefault() && cur.DefaultValue != defVal {
							fields.Add(defField, fmt.Sprintf("参数 %q 的默认值与 stepParams 中的默认值不一致", key))
							continue
						}
						cur.DefaultValue = defVal
					}
					out[orig.idx] = normalizeTemplateParamForRead(cur)
					continue
				}
			}

			var defVal string
			if canonicalType != "" && hasDef {
				parsed, ok := parseDefault(defField, canonicalType, rawDef)
				if ok {
					defVal = parsed
				}
			}

			if key == "" || canonicalType == "" {
				continue
			}

			origins[key] = paramOrigin{
				idx:         len(out),
				defField:    defField,
				rawDef:      rawDef,
				hasDef:      hasDef,
				hasExplicit: typePresent,
			}
			out = append(out, normalizeTemplateParamForRead(TemplateParam{
				Key:          key,
				Type:         canonicalType,
				DefaultValue: defVal,
				Description:  desc,
			}))
		}
	}

	validateList("stepParams",
		[]string{"name", "key"},
		[]string{"type", "varType"},
		[]string{"desc", "description"},
		[]string{"defaultValue", "defaultVal", "value"},
		false,
	)
	validateList("declaredVars",
		[]string{"varName", "key", "name"},
		[]string{"varType", "type"},
		[]string{"desc", "description"},
		[]string{"defaultVal", "defaultValue"},
		true,
	)

	if fields.Any() {
		return nil, fields.List()
	}
	if out == nil {
		return []TemplateParam{}, nil
	}
	return out, nil
}

func extractStrictStringField(m map[string]any, prefix string, candidates ...string) (val, field string, present, ok bool) {
	defaultField := prefix + "." + candidates[0]
	for _, cand := range candidates {
		raw, exists := m[cand]
		if !exists || raw == nil {
			continue
		}
		fieldPath := prefix + "." + cand
		s, isStr := raw.(string)
		if !isStr {
			return "", fieldPath, true, false
		}
		if strings.TrimSpace(s) != "" {
			return s, fieldPath, true, true
		}
		if !present {
			val, field, present = s, fieldPath, true
		}
	}
	if present {
		return val, field, true, true
	}
	return "", defaultField, false, true
}

// decodeLegacyTemplateParams converts legacy deploy_templates stepParams and
// declaredVars entries into canonical TemplateParam entries for round-trip reads.
func decodeLegacyTemplateParams(doc map[string]any) []TemplateParam {
	var out []TemplateParam
	indexByKey := map[string]int{}

	addOrMerge := func(key, rawType, desc string, rawDefault any, hasDefault bool) {
		key = strings.TrimSpace(key)
		if key == "" {
			return
		}
		normType, known := contract.NormalizeAPIParamType(rawType)
		if !known {
			normType = strings.TrimSpace(rawType)
		}
		var defVal string
		if hasDefault && rawDefault != nil {
			switch normType {
			case ParamTypeBool:
				if bv, provided, ok := contract.ParseStrictBoolValue(rawDefault); ok && provided {
					defVal = strconv.FormatBool(bv)
				}
			case ParamTypeHost:
				if formatted, provided, ok := contract.FormatHostParamValue(rawDefault); ok && provided {
					defVal = formatted
				}
			default:
				if s, ok := rawDefault.(string); ok {
					defVal = s
				} else {
					defVal = contract.Document{"v": rawDefault}.String("v")
				}
			}
		}

		if idx, exists := indexByKey[key]; exists {
			cur := out[idx]
			// Upgrade generic inferred "string" to explicit "bool" or "host" from declaredVars.
			if cur.Type == ParamTypeString && (normType == ParamTypeBool || normType == ParamTypeHost) {
				cur.Type = normType
			}
			if cur.Description == "" && strings.TrimSpace(desc) != "" {
				cur.Description = strings.TrimSpace(desc)
			}
			_, curValidBool := cur.DefaultBoolValue()
			if (!cur.HasDefault() && defVal != "") || (cur.Type == ParamTypeBool && !curValidBool && defVal != "") {
				cur.DefaultValue = defVal
			}
			out[idx] = normalizeTemplateParamForRead(cur)
			return
		}

		indexByKey[key] = len(out)
		out = append(out, normalizeTemplateParamForRead(TemplateParam{
			Key:          key,
			Type:         normType,
			DefaultValue: defVal,
			Description:  strings.TrimSpace(desc),
		}))
	}

	if rawSteps, ok := doc["stepParams"].([]any); ok {
		for _, item := range rawSteps {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			d := contract.Document(m)
			key := contract.FirstNonEmpty(d.String("name"), d.String("key"))
			rawType := contract.FirstNonEmpty(d.String("type"), d.String("varType"))
			desc := contract.FirstNonEmpty(d.String("desc"), d.String("description"))
			var (
				rawDef any
				hasDef bool
			)
			for _, field := range []string{"defaultValue", "defaultVal", "value"} {
				if v, exists := m[field]; exists && v != nil {
					rawDef = v
					hasDef = true
					break
				}
			}
			addOrMerge(key, rawType, desc, rawDef, hasDef)
		}
	}

	if rawVars, ok := doc["declaredVars"].([]any); ok {
		for _, item := range rawVars {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			d := contract.Document(m)
			key := contract.FirstNonEmpty(d.String("varName"), d.String("key"), d.String("name"))
			rawType := contract.FirstNonEmpty(d.String("varType"), d.String("type"))
			desc := contract.FirstNonEmpty(d.String("desc"), d.String("description"))
			var (
				rawDef any
				hasDef bool
			)
			for _, field := range []string{"defaultVal", "defaultValue"} {
				if v, exists := m[field]; exists && v != nil {
					rawDef = v
					hasDef = true
					break
				}
			}
			addOrMerge(key, rawType, desc, rawDef, hasDef)
		}
	}

	if out == nil {
		return []TemplateParam{}
	}
	return out
}

// mergeRunGroupMemberParams merges parameter declarations across run-group member
// templates by key, reporting an error if two members declare incompatible types
// for the same key.
func mergeRunGroupMemberParams(fields *httpx.FieldErrors, templates []TemplateRecord) []TemplateParam {
	var merged []TemplateParam
	indexByKey := map[string]int{}
	for _, tpl := range templates {
		for _, p := range tpl.Parameters {
			key := strings.TrimSpace(p.Key)
			if key == "" {
				continue
			}
			if idx, exists := indexByKey[key]; exists {
				cur := merged[idx]
				if cur.Type != p.Type {
					fields.Add("parameters."+key, fmt.Sprintf("运行组成员模板对参数 %q 声明了冲突的类型（%s 与 %s）", key, cur.Type, p.Type))
					continue
				}
				cur.Required = cur.Required || p.Required
				cur.Sensitive = cur.Sensitive || p.Sensitive
				if !cur.HasDefault() && p.HasDefault() {
					cur.DefaultValue = p.DefaultValue
				}
				merged[idx] = cur
				continue
			}
			indexByKey[key] = len(merged)
			merged = append(merged, p)
		}
	}
	return merged
}

func isJSONNull(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

func hasInvalidParamKeyRune(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}
	return false
}
