package apicall

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const (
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

	// 接口调用步骤的大小和数量限制。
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
	DefaultRequestTimeoutSeconds = 30
)

// StepPair 用于请求头和参数映射。两者的名称、值和数量限制单独校验。
type StepPair struct {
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

// StepInput 定义接口调用步骤的表单字段。认证规则由环境提供。
type StepInput struct {
	APIURL         string          `json:"apiUrl" required:"true"`
	Method         string          `json:"apiType" required:"true"`
	RuleID         string          `json:"ruleId,omitempty"`
	AuthType       string          `json:"authType,omitempty"`
	Headers        []StepPair      `json:"header,omitempty" field:"headers"`
	ReceiveParams  []StepPair      `json:"receiveParams,omitempty" field:"params"`
	BodyFormat     string          `json:"bodyFormat,omitempty"`
	BodyFields     []StepBodyField `json:"bodyFields,omitempty" field:"bodyFields"`
	Body           string          `json:"body,omitempty"`
	TimeoutSeconds int             `json:"timeoutSeconds,omitempty"`
	SuccessCode    string          `json:"successCode,omitempty"`
	SuccessTexts   []string        `json:"successTexts,omitempty" field:"stringList"`

	// explicitTimeout records whether timeoutSeconds was explicitly supplied in
	// raw JSON so an explicit 0 is rejected instead of silently defaulted.
	explicitTimeout bool
}

// NormalizedStepInput 是 ValidateStepInput 校验后的请求与响应约束。
type NormalizedStepInput struct {
	APIURL             string          `json:"apiUrl"`
	IsTemplateURL      bool            `json:"isTemplateUrl"`
	Method             string          `json:"apiType"`
	Rule               APICallRule     `json:"rule"`
	Headers            []StepPair      `json:"header,omitempty"`
	ReceiveParams      []StepPair      `json:"receiveParams,omitempty"`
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

// 每一步只看本次校验发现的问题。共用错误列表或不收集错误时都要返回正确的结果。
type stepCheck struct {
	path   string
	fields *httpx.FieldErrors
	failed bool
}

func (c *stepCheck) add(field, msg string) {
	c.failed = true
	c.fields.Add(joinFieldPath(c.path, field), msg)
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

// stepReport 只接收固定字段名和数组下标。未知键和输入值不能出现在错误路径中。
type stepReport func(field, message string)

func (add stepReport) child(path string) stepReport {
	return func(key, msg string) { add(joinFieldPath(path, key), msg) }
}

// members 保留原始数字。重复字段和未知字段的错误按键排序，便于表单定位。
func (add stepReport) members(raw json.RawMessage, label string, allowed ...string) map[string]json.RawMessage {
	obj, dup, ok := httpx.JSONMembers(raw)
	if !ok {
		return nil
	}
	unknownDup := false
	for _, key := range slices.Sorted(maps.Keys(dup)) {
		if slices.Contains(allowed, key) {
			add(key, "JSON 字段重复")
		} else if !unknownDup {
			add("", "JSON 对象包含重复字段")
			unknownDup = true
		}
	}
	var unknown []string
	for key := range obj {
		if !slices.Contains(allowed, key) {
			unknown = append(unknown, key)
		}
	}
	slices.Sort(unknown)
	for _, key := range unknown {
		sensitive := isCredentialFieldName(key)
		switch {
		case label == "" && sensitive:
			add("", "步骤输入不允许包含认证凭据或敏感密钥，请在「环境管理 › 接口调用」规则中配置")
		case label == "":
			add("", "包含不支持的 API 调用步骤字段")
		case sensitive:
			add("", label+"项不允许包含认证凭据或敏感字段")
		case slices.Contains(allowed, "type"):
			add("", label+"项仅支持 key、value 和 type")
		default:
			add("", label+"项仅支持 key 和 value")
		}
	}
	return obj
}

func (add stepReport) text(obj map[string]json.RawMessage, key, msg string) string {
	var s string
	if raw, ok := obj[key]; ok && (httpx.JSONNull(raw) || json.Unmarshal(raw, &s) != nil) {
		add(key, msg)
	}
	return s
}

func (add stepReport) array(raw json.RawMessage, field, msg string) []json.RawMessage {
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil || rows == nil {
		add(field, msg)
		return nil
	}
	return rows
}

// ParseStepInput 只读取接口调用步骤约定的字段。任一字段解析失败都丢弃整个输入。
func ParseStepInput(raw json.RawMessage, path string, fields *httpx.FieldErrors) (StepInput, bool) {
	check := stepCheck{path: path, fields: fields}
	add := stepReport(check.add)
	if !utf8.Valid(raw) {
		add("apiUrl", "API 调用步骤配置包含无效字符编码")
		return StepInput{}, false
	}
	obj := add.members(raw, "", "apiUrl", "apiType", "ruleId", "authType", "header", "receiveParams",
		"bodyFormat", "bodyFields", "body", "timeoutSeconds", "successCode", "successTexts")
	if obj == nil {
		add("apiUrl", "API 调用步骤配置须为有效的 JSON 对象")
		return StepInput{}, false
	}
	text := func(key string) string { return add.text(obj, key, "请检查字段类型，预期为 string") }
	out := StepInput{
		APIURL: text("apiUrl"), Method: text("apiType"), RuleID: text("ruleId"), AuthType: text("authType"),
		BodyFormat: text("bodyFormat"), Body: text("body"), SuccessCode: text("successCode"),
	}
	if value, ok := obj["timeoutSeconds"]; ok {
		out.explicitTimeout = true
		if httpx.JSONNull(value) || json.Unmarshal(value, &out.TimeoutSeconds) != nil {
			add("timeoutSeconds", "请检查字段类型，预期为 integer")
		}
	}
	if value, ok := obj["header"]; ok {
		out.Headers = add.pairs(value, "header", "请求头", "请求头")
	}
	if value, ok := obj["receiveParams"]; ok {
		out.ReceiveParams = add.pairs(value, "receiveParams", "参数映射", "参数")
	}
	if value, ok := obj["bodyFields"]; ok {
		out.BodyFields = add.bodyFields(value)
	}
	if value, ok := obj["successTexts"]; ok {
		rows := add.array(value, "successTexts", "预期响应文本须为字符串数组")
		out.SuccessTexts = make([]string, len(rows))
		for i, row := range rows {
			if httpx.JSONNull(row) || json.Unmarshal(row, &out.SuccessTexts[i]) != nil {
				add(fmt.Sprintf("successTexts[%d]", i), "预期响应文本项须为字符串")
			}
		}
	}
	if check.failed {
		return StepInput{}, false
	}
	return out, true
}

func (add stepReport) pairs(raw json.RawMessage, field, label, name string) []StepPair {
	rows := add.array(raw, field, label+"须为键值对象数组")
	out := make([]StepPair, len(rows))
	for i, row := range rows {
		report := add.child(fmt.Sprintf("%s[%d]", field, i))
		obj := report.members(row, label, "key", "value")
		if obj == nil {
			report("", label+"项须为 JSON 对象")
			continue
		}
		out[i] = StepPair{Key: report.text(obj, "key", name+"名称须为文本"), Value: report.text(obj, "value", name+"值须为文本")}
	}
	return out
}

func (add stepReport) bodyFields(raw json.RawMessage) []StepBodyField {
	rows := add.array(raw, "bodyFields", "键值请求体须为对象数组")
	out := make([]StepBodyField, len(rows))
	for i, row := range rows {
		report := add.child(fmt.Sprintf("bodyFields[%d]", i))
		obj := report.members(row, "请求体字段", "key", "type", "value")
		if obj == nil {
			report("", "请求体字段项须为 JSON 对象")
			continue
		}
		out[i].Key = report.text(obj, "key", "字段键须为文本")
		out[i].Type = report.text(obj, "type", "字段类型须为文本")
		if raw, ok := obj["value"]; ok {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&out[i].Value); err != nil {
				report("value", "字段值格式无效")
				continue
			}
			if num, ok := out[i].Value.(json.Number); ok {
				if _, err := num.Float64(); err != nil {
					report("value", "字段值格式无效")
				}
			}
		}
	}
	return out
}
