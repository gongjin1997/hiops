package apicall

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
)

// Reject duplicates before a map or PostgreSQL jsonb can collapse them.
// The contract's lexer checks sensitive keys, not duplicate ordinary keys.
func UnambiguousJSON(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 32 {
			return false
		}
		token, err := d.Token()
		if err != nil {
			return false
		}
		delim, group := token.(json.Delim)
		if !group {
			return true
		}
		if delim != '{' && delim != '[' {
			return false
		}
		seen := map[string]bool{}
		for d.More() {
			if delim == '{' {
				t, err := d.Token()
				k, ok := t.(string)
				if err != nil || !ok || seen[k] || strings.Contains(k, "${") {
					return false
				}
				seen[k] = true
			}
			if !value(depth + 1) {
				return false
			}
		}
		_, err = d.Token()
		return err == nil
	}
	if !value(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

// A resolver can only see declared, non-sensitive scalar template parameters.
type ResolveScalar func(string) (any, bool)

var scalarRef = regexp.MustCompile(`\$\{[a-zA-Z_][a-zA-Z0-9_.-]{0,127}\}`)
var urlScalar = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// resolveInput first validates the submitted contract, then validates the
// final, fully encoded request again. Do not interpolate raw JSON or form
// text. Typed references are encoded as data, never as syntax.
func resolveInput(raw []byte, v ValidationContext, path string, fields *httpx.FieldErrors, resolve ResolveScalar, final bool) (StepInput, NormalizedStepInput, bool) {
	var empty StepInput
	var zero NormalizedStepInput
	if !UnambiguousJSON(raw) {
		fields.Add(path, "步骤属性包含重复或无法确认的字段")
		return empty, zero, false
	}
	input, ok := ParseStepInput(raw, path, "", fields)
	if !ok {
		return empty, zero, false
	}
	norm, ok := ValidateStepInput(input, v, path, "", fields)
	if !ok {
		return empty, zero, false
	}
	before := len(fields.List())
	add := func(k, msg string) { fields.Add(path+"."+k, msg) }
	if norm.OutParam != "" {
		add("outParam", "当前执行器不保存接口响应原文或输出变量")
	}
	if norm.BodyFormat == BodyFormatRaw {
		add("bodyFormat", "请使用可核验的 JSON 或表单")
	}
	if norm.Body != "" && (strings.Contains(norm.Body, "${") || (norm.BodyFormat == BodyFormatJSON && !UnambiguousJSON([]byte(norm.Body)))) {
		add("body", "请移除重复键并使用结构化引用行传递参数")
	}
	if norm.BodyFormat == BodyFormatForm && norm.Body != "" && !safePairs(norm.Body) {
		add("body", "表单包含无法确认的参数")
	}
	if u, err := url.Parse(norm.APIURL); err != nil || u.Fragment != "" || strings.Contains(u.Path, "%") || strings.Contains(u.Path, "//") || !safePairs(u.RawQuery) {
		add("apiUrl", "接口地址包含无法确认的路径或参数")
	}
	for _, text := range norm.SuccessTexts {
		if strings.Contains(text, "${") || inlineSecretValRegex.MatchString(text) {
			add("successTexts", "响应匹配仅支持普通固定文本")
			break
		}
	}
	aliases := make(map[string]string)
	expand := func(s, field string, forURL bool) string {
		if !strings.Contains(s, "${") {
			return s
		}
		invalid := false
		out := scalarRef.ReplaceAllStringFunc(s, func(ref string) string {
			key := ref[2 : len(ref)-1]
			val, ok := aliases[key]
			if !ok && resolve != nil {
				var x any
				x, ok = resolve(key)
				if ok {
					val = fmt.Sprint(x)
				}
			}
			if !ok || val == "" || len(val) > MaxStepParamValueBytes || strings.Contains(val, "${") || forURL && !urlScalar.MatchString(val) {
				invalid = true
				return ""
			}
			return val
		})
		if invalid || strings.Contains(out, "${") {
			add(field, "只能引用已声明且可用的非敏感普通参数")
		}
		return out
	}
	for i, p := range norm.ReceiveParams {
		resolved := expand(p.Value, fmt.Sprintf("receiveParams[%d].value", i), false)
		if len(resolved) > MaxStepParamValueBytes || inlineSecretValRegex.MatchString(resolved) {
			add(fmt.Sprintf("receiveParams[%d].value", i), "接收参数无效")
		}
		aliases[p.Key] = resolved
	}
	input.ReceiveParams = nil
	input.APIURL = expand(norm.APIURL, "apiUrl", true)
	input.Headers = norm.Headers
	for i, h := range input.Headers {
		switch strings.ToLower(h.Key) {
		case "idempotency-key", "x-idempotency-key", "trailer", "expect", "accept-encoding", "forwarded", "x-forwarded-host", "x-original-url", "x-rewrite-url", "x-http-method-override", "x-method-override":
			add(fmt.Sprintf("header[%d].key", i), "不能覆盖接口调用的受控请求头")
		}
		value := expand(h.Value, fmt.Sprintf("header[%d].value", i), false)
		if strings.IndexFunc(value, unicode.IsControl) >= 0 {
			add(fmt.Sprintf("header[%d].value", i), "请求头包含无效控制字符")
		}
		input.Headers[i].Value = value
	}
	input.BodyFields = norm.BodyFields
	for i, row := range input.BodyFields {
		field := fmt.Sprintf("bodyFields[%d].value", i)
		if row.Type == BodyFieldTypeRef {
			ref := row.Value.(string)
			key := ref[2 : len(ref)-1]
			var scalar any
			if a, exists := aliases[key]; exists {
				scalar = a
			} else if resolve != nil {
				if value, ok := resolve(key); ok {
					scalar = value
				}
			}
			switch x := scalar.(type) {
			case string:
				if x == "" || strings.Contains(x, "${") {
					add(field, "引用值无效")
				}
				input.BodyFields[i].Type = BodyFieldTypeString
			case bool:
				input.BodyFields[i].Type = BodyFieldTypeBoolean
			default:
				add(field, "引用须为非敏感的文本或布尔参数")
			}
			input.BodyFields[i].Value = scalar
		} else if x, ok := row.Value.(string); ok && strings.Contains(x, "${") {
			add(field, "动态值请使用引用类型")
		}
	}
	if before != len(fields.List()) {
		return empty, zero, false
	}
	if !final {
		return input, norm, true
	}
	input.RuleID = norm.Rule.ID
	input.AuthType = norm.Rule.AuthType
	input.TimeoutSeconds = norm.TimeoutSeconds
	v.AllowTemplateURL = false
	result, ok := ValidateStepInput(input, v, path, "", fields)
	if !ok || result.IsTemplateURL || result.HasDynamicBodyRefs || result.Rule.ID != norm.Rule.ID || result.Rule.HTTPSPrefix != norm.Rule.HTTPSPrefix || result.Rule.AuthType != norm.Rule.AuthType {
		if ok {
			add("ruleId", "实际请求未匹配原接口规则")
		}
		return empty, zero, false
	}
	return input, result, true
}

func safePairs(raw string) bool {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	for k, v := range values {
		if k == "" || len(v) != 1 || strings.Contains(k, "${") || !utf8.ValidString(k+v[0]) || strings.IndexFunc(k+v[0], unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

// Stored templates may predate the current rules. Check their public shape
// without inventing an application rule or publishing legacy credentials.
// A subsequent write or deployment must still pass Prepare with live policy.
func SafeStoredInput(raw []byte) bool {
	var fields httpx.FieldErrors
	in, ok := ParseStepInput(raw, "config", "", &fields)
	if !ok || in.AuthMigrationStatus != "" || in.OutParam != "" || in.APIURL == "" || !UnambiguousJSON(raw) {
		return false
	}
	if _, err := validateURLPlaceholdersAndTail(in.APIURL); err != nil {
		return false
	}
	u, err := url.Parse(in.APIURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || !safePairs(u.RawQuery) {
		return false
	}
	if _, _, ok := inspectQueryOrFormPairs(u.RawQuery, true, ""); !ok {
		return false
	}
	var n NormalizedStepInput
	add := func(k, msg string) { fields.Add(k, msg) }
	validateRequestBody(in, strings.ToUpper(strings.TrimSpace(in.Method)), &n, add)
	validateRequestHeaders(in.Headers, &n, add)
	validateReceiveParams(in.ReceiveParams, &n, add)
	validateResponseExpectations(in, false, &n, add)
	if fields.Any() || n.BodyFormat == BodyFormatRaw || n.BodyFormat == BodyFormatJSON && n.Body != "" && !UnambiguousJSON([]byte(n.Body)) {
		return false
	}
	for _, t := range n.SuccessTexts {
		if inlineSecretValRegex.MatchString(t) {
			return false
		}
	}
	return true
}
