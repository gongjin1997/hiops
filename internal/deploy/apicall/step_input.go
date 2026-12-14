package apicall

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const (
	// Execution side values for sendAPI steps. Only platform-side controlled
	// execution ("local") is accepted by the unified contract; host-side
	// ("remote") remains disabled until safe rule-auth/output execution exists.
	ExecMachineLocal  = "local"
	ExecMachineRemote = "remote"

	// Body format values for unified sendAPI step inputs.
	BodyFormatNone = "none"
	BodyFormatJSON = "json"
	BodyFormatForm = "form"
	BodyFormatRaw  = "raw"

	// Body field value types for structured key/value/type rows.
	BodyFieldTypeString  = "string"
	BodyFieldTypeNumber  = "number"
	BodyFieldTypeBoolean = "boolean"
	BodyFieldTypeRef     = "ref"

	// Response success-code interpretation modes.
	SuccessCodeModeHTTP2xx    = "http_2xx"
	SuccessCodeModeHTTPStatus = "http_status"
	SuccessCodeModeLegacyCode = "legacy_business_code"

	// Platform sendAPI limits aligned with internal/deploy/step/sendapi.go.
	MaxStepURLBytes              = 4096
	MaxStepBodyBytes             = 64 << 10
	MaxStepResponseBytes         = 256 << 10
	MaxStepHeaderKeyBytes        = 256
	MaxStepHeaderValueBytes      = 4096
	MaxStepHeaders               = 64
	MaxStepParamKeyBytes         = 128
	MaxStepParamValueBytes       = 4096
	MaxStepReceiveParams         = 64
	MaxStepBodyFields            = 128
	MaxStepBodyFieldKeyBytes     = 128
	MaxStepSuccessCodeBytes      = 64
	MaxStepSuccessTexts          = 16
	MaxStepSuccessTextBytes      = 256
	MaxStepOutParamBytes         = 4096
	MaxStepOutputMappings        = 32
	MaxStepOutputPathDepth       = 16
	DefaultRequestTimeoutSeconds = 30
	MaxRequestTimeoutSeconds     = 30
)

// StepHeader represents one user-configured HTTP request header row.
type StepHeader struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// StepParam represents one receiveParams variable mapping row.
type StepParam struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// StepBodyField represents one structured key/value/type row for JSON or
// URL-encoded form request bodies.
type StepBodyField struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
	Type  string `json:"type"`
}

// StepInput defines the canonical, credential-free template input contract for
// a sendAPI deployment step (D/P6-08, #127/#159). Struct tags match the
// reflection metadata conventions of internal/deploy/api/step_inputs.go so Home
// can register the contract directly when execution capability is enabled.
type StepInput struct {
	ExecMachine         string          `json:"execMachine,omitempty"`
	APIURL              string          `json:"apiUrl" required:"true"`
	Method              string          `json:"apiType" required:"true"`
	RuleID              string          `json:"ruleId,omitempty"`
	AuthType            string          `json:"authType,omitempty"`
	Headers             []StepHeader    `json:"header,omitempty" field:"headers"`
	ReceiveParams       []StepParam     `json:"receiveParams,omitempty" field:"params"`
	BodyFormat          string          `json:"bodyFormat,omitempty"`
	BodyFields          []StepBodyField `json:"bodyFields,omitempty" field:"bodyFields"`
	Body                string          `json:"body,omitempty"`
	TimeoutSeconds      int             `json:"timeoutSeconds,omitempty"`
	SuccessCode         string          `json:"successCode,omitempty"`
	SuccessTexts        []string        `json:"successTexts,omitempty" field:"stringList"`
	OutParam            string          `json:"outParam,omitempty"`
	AuthMigrationStatus string          `json:"authMigrationStatus,omitempty"`

	// explicitTimeout records whether timeoutSeconds was explicitly supplied in
	// raw JSON so an explicit 0 is rejected instead of silently defaulted.
	explicitTimeout bool
}

// OutputMapping describes one validated outParam extraction rule.
type OutputMapping struct {
	Key     string `json:"key"`
	Path    string `json:"path,omitempty"`
	HasPath bool   `json:"hasPath"`
}

// MatchedRuleInfo carries the sanitized rule match metadata without secrets.
type MatchedRuleInfo struct {
	ID             string `json:"id"`
	AppID          string `json:"appId"`
	Name           string `json:"name"`
	HTTPSPrefix    string `json:"httpsPrefix"`
	AuthType       string `json:"authType"`
	HasCredentials bool   `json:"hasCredentials"`
	PreMatch       bool   `json:"preMatch"`
}

// NormalizedStepInput is the validated, normalized, credential-free output
// produced by ValidateStepInput / ParseAndValidateStepInput.
type NormalizedStepInput struct {
	ExecMachine        string          `json:"execMachine"`
	APIURL             string          `json:"apiUrl"`
	IsTemplateURL      bool            `json:"isTemplateUrl"`
	Method             string          `json:"apiType"`
	Rule               MatchedRuleInfo `json:"rule"`
	Headers            []StepHeader    `json:"header,omitempty"`
	ReceiveParams      []StepParam     `json:"receiveParams,omitempty"`
	BodyFormat         string          `json:"bodyFormat"`
	BodyFields         []StepBodyField `json:"bodyFields,omitempty"`
	Body               string          `json:"body,omitempty"`
	EncodedBody        string          `json:"encodedBody,omitempty"`
	HasDynamicBodyRefs bool            `json:"hasDynamicBodyRefs,omitempty"`
	ContentType        string          `json:"contentType,omitempty"`
	TimeoutSeconds     int             `json:"timeoutSeconds"`
	SuccessCode        string          `json:"successCode,omitempty"`
	SuccessCodeMode    string          `json:"successCodeMode"`
	ExpectedHTTPStatus int             `json:"expectedHttpStatus,omitempty"`
	SuccessTexts       []string        `json:"successTexts,omitempty"`
	OutParam           string          `json:"outParam,omitempty"`
	Outputs            []OutputMapping `json:"outputs,omitempty"`
}

func joinFieldPath(prefix, field string) string {
	prefix = strings.TrimSpace(prefix)
	field = strings.TrimSpace(field)
	if prefix == "" {
		if field == "" {
			return "config"
		}
		return field
	}
	if field == "" {
		return prefix
	}
	return prefix + "." + field
}

func formatFieldMsg(label, msg string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return msg
	}
	return label + " " + msg
}

func addStepField(fields *httpx.FieldErrors, prefix, label, field, msg string) {
	if fields == nil {
		return
	}
	fields.Add(joinFieldPath(prefix, field), formatFieldMsg(label, msg))
}

func isValidStepPGText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func splitKeyWords(k string) []string {
	var words []string
	var cur []rune
	runes := []rune(k)
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	for i, r := range runes {
		isLower := r >= 'a' && r <= 'z'
		isUpper := r >= 'A' && r <= 'Z'
		isDigit := r >= '0' && r <= '9'
		if !isLower && !isUpper && !isDigit {
			flush()
			continue
		}
		if isUpper && len(cur) > 0 {
			prev := runes[i-1]
			prevLowerOrDigit := (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9')
			nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			if prevLowerOrDigit || nextLower {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

func isCredentialFieldName(k string) bool {
	words := splitKeyWords(k)
	for _, w := range words {
		switch w {
		case "password", "passwd", "pwd", "passphrase",
			"secret", "token", "authorization", "cookie",
			"credential", "credentials", "creds", "dsn", "kubeconfig":
			return true
		}
	}
	norm := strings.Join(words, "")
	switch norm {
	case "auth", "apikey", "accesskey", "secretkey", "privatekey", "signingsecret", "basicauth", "bearer", "username":
		return true
	}
	for _, sub := range []string{
		"password", "passwd", "passphrase", "privatekey", "accesskey",
		"secretkey", "apikey", "signingsecret", "connectionurl", "databaseurl", "jdbcurl",
	} {
		if strings.Contains(norm, sub) {
			return true
		}
	}
	return false
}

func isHostOnlyFieldName(k string) bool {
	switch k {
	case "headerList", "hosts", "hostInfos", "execUser", "executeUser":
		return true
	}
	return false
}

func isReservedOuterStepKey(k string) bool {
	switch k {
	case "timeOut", "type", "stepType", "name", "stepName", "key", "disable", "disabled", "policy", "dependsOn", "config", "sourceComponent":
		return true
	}
	return false
}

func isKnownStepInputKey(k string) bool {
	switch k {
	case "execMachine", "apiUrl", "apiType", "ruleId", "authType",
		"header", "receiveParams", "bodyFormat", "bodyFields", "body",
		"timeoutSeconds", "successCode", "successTexts", "outParam",
		"authMigrationStatus":
		return true
	}
	return false
}

type strictJSONObject struct {
	keys []string
	vals map[string]json.RawMessage
	dups []string
}

func decodeStrictJSONObject(raw []byte) (strictJSONObject, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return strictJSONObject{}, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return strictJSONObject{}, fmt.Errorf("expected JSON object")
	}
	out := strictJSONObject{vals: map[string]json.RawMessage{}}
	seen := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return strictJSONObject{}, err
		}
		key, ok := kt.(string)
		if !ok {
			return strictJSONObject{}, fmt.Errorf("expected string key")
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return strictJSONObject{}, err
		}
		if seen[key] {
			out.dups = append(out.dups, key)
			continue
		}
		seen[key] = true
		out.keys = append(out.keys, key)
		out.vals[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return strictJSONObject{}, err
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
		return strictJSONObject{}, fmt.Errorf("expected closing brace")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return strictJSONObject{}, fmt.Errorf("unexpected trailing JSON token")
	}
	return out, nil
}

func decodeStrictJSONArray(raw []byte) ([]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return nil, fmt.Errorf("expected JSON array")
	}
	var items []json.RawMessage
	for dec.More() {
		var elem json.RawMessage
		if err := dec.Decode(&elem); err != nil {
			return nil, err
		}
		items = append(items, elem)
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != ']' {
		return nil, fmt.Errorf("expected closing bracket")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing JSON token")
	}
	return items, nil
}

func decodeStrictString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false
	}
	return s, true
}

func decodeStrictInt(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var n json.Number
	if err := dec.Decode(&n); err != nil {
		return 0, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return 0, false
	}
	s := n.String()
	if strings.ContainsAny(s, ".eE") {
		return 0, false
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return v, true
}

func decodeStrictNumberOrPrimitive(raw json.RawMessage) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false
	}
	if num, ok := v.(json.Number); ok {
		f, err := strconv.ParseFloat(num.String(), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
	}
	return v, true
}

// ParseStepInput strictly decodes raw JSON into a StepInput, recording G05
// field-level errors into fields without echoing any sensitive user values.
// Unknown fields, duplicate JSON keys, credential/secret keys, host-side legacy
// fields, and type mismatches are all rejected with exact field paths.
func ParseStepInput(raw json.RawMessage, path, label string, fields *httpx.FieldErrors) (StepInput, bool) {
	var fe httpx.FieldErrors
	target := fields
	if target == nil {
		target = &fe
	}
	before := len(target.List())
	add := func(field, msg string) {
		addStepField(target, path, label, field, msg)
	}

	if !utf8.Valid(raw) {
		add("apiUrl", "API 调用步骤配置包含无效字符编码")
		return StepInput{}, false
	}
	obj, err := decodeStrictJSONObject(raw)
	if err != nil {
		add("apiUrl", "API 调用步骤配置须为有效的 JSON 对象")
		return StepInput{}, false
	}
	reportedUnknownDup := false
	for _, dup := range obj.dups {
		if isKnownStepInputKey(dup) {
			add(dup, "JSON 字段重复")
		} else if !reportedUnknownDup {
			add("", "JSON 对象包含重复字段")
			reportedUnknownDup = true
		}
	}

	var out StepInput
	sortedKeys := append([]string(nil), obj.keys...)
	slices.Sort(sortedKeys)

	for _, k := range sortedKeys {
		rawVal := obj.vals[k]
		switch k {
		case "execMachine":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("execMachine", "请检查字段类型，预期为 string")
				continue
			}
			out.ExecMachine = s
		case "apiUrl":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("apiUrl", "请检查字段类型，预期为 string")
				continue
			}
			out.APIURL = s
		case "apiType":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("apiType", "请检查字段类型，预期为 string")
				continue
			}
			out.Method = s
		case "ruleId":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("ruleId", "请检查字段类型，预期为 string")
				continue
			}
			out.RuleID = s
		case "authType":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("authType", "请检查字段类型，预期为 string")
				continue
			}
			out.AuthType = s
		case "bodyFormat":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("bodyFormat", "请检查字段类型，预期为 string")
				continue
			}
			out.BodyFormat = s
		case "body":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("body", "请检查字段类型，预期为 string")
				continue
			}
			out.Body = s
		case "timeoutSeconds":
			v, ok := decodeStrictInt(rawVal)
			if !ok {
				add("timeoutSeconds", "请检查字段类型，预期为 integer")
				continue
			}
			out.TimeoutSeconds = v
			out.explicitTimeout = true
		case "successCode":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("successCode", "请检查字段类型，预期为 string")
				continue
			}
			out.SuccessCode = s
		case "outParam":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("outParam", "请检查字段类型，预期为 string")
				continue
			}
			out.OutParam = s
		case "authMigrationStatus":
			s, ok := decodeStrictString(rawVal)
			if !ok {
				add("authMigrationStatus", "请检查字段类型，预期为 string")
				continue
			}
			out.AuthMigrationStatus = s
		case "header":
			out.Headers = parseStepHeaderArray(rawVal, "header", add)
		case "receiveParams":
			out.ReceiveParams = parseStepParamArray(rawVal, "receiveParams", add)
		case "bodyFields":
			out.BodyFields = parseStepBodyFieldArray(rawVal, "bodyFields", add)
		case "successTexts":
			out.SuccessTexts = parseStepStringArray(rawVal, "successTexts", add)
		default:
			switch {
			case k == "timeOut":
				add("timeOut", "请使用 timeoutSeconds 配置请求超时，步骤策略超时请在 policy.timeoutSeconds 中配置")
			case isHostOnlyFieldName(k):
				add(k, "平台侧 API 调用不支持主机侧字段")
			case isReservedOuterStepKey(k):
				add(k, "公共步骤字段不能写在 API 调用步骤属性中")
			case isCredentialFieldName(k):
				add("", "步骤输入不允许包含认证凭据或敏感密钥，请在「环境管理 › 接口调用」规则中配置")
			default:
				add("", "包含不支持的 API 调用步骤字段")
			}
		}
	}

	if len(target.List()) != before {
		return StepInput{}, false
	}
	return out, true
}

func parseStepHeaderArray(raw json.RawMessage, fieldName string, add func(string, string)) []StepHeader {
	elems, err := decodeStrictJSONArray(raw)
	if err != nil {
		add(fieldName, "请求头须为键值对象数组")
		return nil
	}
	out := make([]StepHeader, 0, len(elems))
	for i, elem := range elems {
		rowPath := fmt.Sprintf("%s[%d]", fieldName, i)
		obj, err := decodeStrictJSONObject(elem)
		if err != nil {
			add(rowPath, "请求头项须为 JSON 对象")
			continue
		}
		reportedUnknownDup := false
		for _, dup := range obj.dups {
			if dup == "key" || dup == "value" {
				add(rowPath+"."+dup, "JSON 字段重复")
			} else if !reportedUnknownDup {
				add(rowPath, "JSON 对象包含重复字段")
				reportedUnknownDup = true
			}
		}
		var item StepHeader
		keys := append([]string(nil), obj.keys...)
		slices.Sort(keys)
		for _, k := range keys {
			switch k {
			case "key":
				s, ok := decodeStrictString(obj.vals[k])
				if !ok {
					add(rowPath+".key", "请求头名称须为文本")
					continue
				}
				item.Key = s
			case "value":
				s, ok := decodeStrictString(obj.vals[k])
				if !ok {
					add(rowPath+".value", "请求头值须为文本")
					continue
				}
				item.Value = s
			default:
				if isCredentialFieldName(k) {
					add(rowPath, "请求头项不允许包含认证凭据或敏感字段")
				} else {
					add(rowPath, "请求头项仅支持 key 和 value")
				}
			}
		}
		out = append(out, item)
	}
	return out
}

func parseStepParamArray(raw json.RawMessage, fieldName string, add func(string, string)) []StepParam {
	elems, err := decodeStrictJSONArray(raw)
	if err != nil {
		add(fieldName, "参数映射须为键值对象数组")
		return nil
	}
	out := make([]StepParam, 0, len(elems))
	for i, elem := range elems {
		rowPath := fmt.Sprintf("%s[%d]", fieldName, i)
		obj, err := decodeStrictJSONObject(elem)
		if err != nil {
			add(rowPath, "参数映射项须为 JSON 对象")
			continue
		}
		reportedUnknownDup := false
		for _, dup := range obj.dups {
			if dup == "key" || dup == "value" {
				add(rowPath+"."+dup, "JSON 字段重复")
			} else if !reportedUnknownDup {
				add(rowPath, "JSON 对象包含重复字段")
				reportedUnknownDup = true
			}
		}
		var item StepParam
		keys := append([]string(nil), obj.keys...)
		slices.Sort(keys)
		for _, k := range keys {
			switch k {
			case "key":
				s, ok := decodeStrictString(obj.vals[k])
				if !ok {
					add(rowPath+".key", "参数名称须为文本")
					continue
				}
				item.Key = s
			case "value":
				s, ok := decodeStrictString(obj.vals[k])
				if !ok {
					add(rowPath+".value", "参数值须为文本")
					continue
				}
				item.Value = s
			default:
				if isCredentialFieldName(k) {
					add(rowPath, "参数映射项不允许包含认证凭据或敏感字段")
				} else {
					add(rowPath, "参数映射项仅支持 key 和 value")
				}
			}
		}
		out = append(out, item)
	}
	return out
}

func parseStepBodyFieldArray(raw json.RawMessage, fieldName string, add func(string, string)) []StepBodyField {
	elems, err := decodeStrictJSONArray(raw)
	if err != nil {
		add(fieldName, "键值请求体须为对象数组")
		return nil
	}
	out := make([]StepBodyField, 0, len(elems))
	for i, elem := range elems {
		rowPath := fmt.Sprintf("%s[%d]", fieldName, i)
		obj, err := decodeStrictJSONObject(elem)
		if err != nil {
			add(rowPath, "请求体字段项须为 JSON 对象")
			continue
		}
		reportedUnknownDup := false
		for _, dup := range obj.dups {
			if dup == "key" || dup == "type" || dup == "value" {
				add(rowPath+"."+dup, "JSON 字段重复")
			} else if !reportedUnknownDup {
				add(rowPath, "JSON 对象包含重复字段")
				reportedUnknownDup = true
			}
		}
		var item StepBodyField
		keys := append([]string(nil), obj.keys...)
		slices.Sort(keys)
		for _, k := range keys {
			switch k {
			case "key":
				s, ok := decodeStrictString(obj.vals[k])
				if !ok {
					add(rowPath+".key", "字段键须为文本")
					continue
				}
				item.Key = s
			case "type":
				s, ok := decodeStrictString(obj.vals[k])
				if !ok {
					add(rowPath+".type", "字段类型须为文本")
					continue
				}
				item.Type = s
			case "value":
				v, ok := decodeStrictNumberOrPrimitive(obj.vals[k])
				if !ok {
					add(rowPath+".value", "字段值格式无效")
					continue
				}
				item.Value = v
			default:
				if isCredentialFieldName(k) {
					add(rowPath, "请求体字段项不允许包含认证凭据或敏感字段")
				} else {
					add(rowPath, "请求体字段项仅支持 key、value 和 type")
				}
			}
		}
		out = append(out, item)
	}
	return out
}

func parseStepStringArray(raw json.RawMessage, fieldName string, add func(string, string)) []string {
	elems, err := decodeStrictJSONArray(raw)
	if err != nil {
		add(fieldName, "预期响应文本须为字符串数组")
		return nil
	}
	out := make([]string, 0, len(elems))
	for i, elem := range elems {
		s, ok := decodeStrictString(elem)
		if !ok {
			add(fmt.Sprintf("%s[%d]", fieldName, i), "预期响应文本项须为字符串")
			continue
		}
		out = append(out, s)
	}
	return out
}
