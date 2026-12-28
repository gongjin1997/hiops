package httpx

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// SafeFieldName 是能原样写进字段错误里的字段名；别的名称一律归到 body，避免把请求内容抄进响应。
var SafeFieldName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

const duplicateFieldMessage = "请求包含重复字段"

// JSONObject 是严格读出来的一个请求体对象。取值时发现的问题都记在 Errors 里，
// 一次把所有字段的错误报全；取错的字段用 Bad 查，后面的校验跳过它。
type JSONObject struct {
	Errors FieldErrors

	raw map[string]json.RawMessage
	dup map[string]bool
	bad map[string]bool
}

// ReadJSONObject 读一个不超过 limit 字节的 JSON 对象。多余内容、非对象直接拒绝；
// optional 时空请求体当作空对象。返回 false 时响应已经写好。
func ReadJSONObject(w http.ResponseWriter, r *http.Request, limit int64, optional bool) (*JSONObject, bool) {
	empty := &JSONObject{raw: map[string]json.RawMessage{}, dup: map[string]bool{}, bad: map[string]bool{}}
	if r.Body == nil {
		if optional {
			return empty, true
		}
		Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		if optional && err == io.EOF {
			return empty, true
		}
		Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, false
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		Fail(w, http.StatusBadRequest, ErrTrailingJSON.Error())
		return nil, false
	}
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || raw[0] != '{' {
		FailField(w, "body", "请求体须为有效的 JSON 对象")
		return nil, false
	}
	members, dup, ok := JSONMembers(raw)
	if !ok {
		Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, false
	}
	return &JSONObject{raw: members, dup: dup, bad: map[string]bool{}}, true
}

// JSONObjectOf 把现成的值当成请求体来读，让表格导入和接口用同一套校验。
func JSONObjectOf(values map[string]any) (*JSONObject, error) {
	object := &JSONObject{raw: map[string]json.RawMessage{}, dup: map[string]bool{}, bad: map[string]bool{}}
	for key, value := range values {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		object.raw[key] = raw
	}
	return object, nil
}

// JSONMembers 拆开一个 JSON 对象，并指出写了不止一次的键。标准解码会悄悄用最后一个值。
func JSONMembers(raw []byte) (members map[string]json.RawMessage, duplicate map[string]bool, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, nil, false
	}
	members, duplicate = map[string]json.RawMessage{}, map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, nil, false
		}
		key, isText := token.(string)
		var value json.RawMessage
		if !isText || dec.Decode(&value) != nil {
			return nil, nil, false
		}
		if _, seen := members[key]; seen {
			duplicate[key] = true
			continue
		}
		members[key] = bytes.TrimSpace(value)
	}
	if _, err := dec.Token(); err != nil {
		return nil, nil, false
	}
	return members, duplicate, true
}

// JSONNull 判断一个值是没写还是 null。
func JSONNull(raw json.RawMessage) bool { return len(raw) == 0 || bytes.Equal(raw, []byte("null")) }

// Reject 记一个字段错误，并把字段标成取错了。
func (o *JSONObject) Reject(field, message string) {
	o.Errors.Add(field, message)
	o.bad[field] = true
}

// RejectAt 用在数组和键值里：错误写在具体的那一项上，比如 cidrs[1]，整个字段标成取错了。
func (o *JSONObject) RejectAt(field, path, message string) {
	o.Errors.Add(path, message)
	o.bad[field] = true
}

// Bad 表示这个字段取值时已经报过错。
func (o *JSONObject) Bad(field string) bool { return o.bad[field] }

// Has 表示请求里写了这个字段，写成 null 也算。
func (o *JSONObject) Has(field string) bool { _, ok := o.raw[field]; return ok }

// Value 取字段原文。没写、是 null 或者重复时返回 false，重复会记错。
func (o *JSONObject) Value(field string) (json.RawMessage, bool) {
	if o.dup[field] {
		o.Reject(field, duplicateFieldMessage)
		return nil, false
	}
	value := o.raw[field]
	return value, !JSONNull(value)
}

// Text 取一个字符串，类型不对时记 typeMessage。值原样返回，不去空白。
func (o *JSONObject) Text(field, typeMessage string) (string, bool) {
	value, ok := o.Value(field)
	if !ok {
		return "", false
	}
	var text string
	if json.Unmarshal(value, &text) != nil {
		o.Reject(field, typeMessage)
		return "", false
	}
	return text, true
}

// Label 取一个显示用的字符串：去掉首尾空白，不接受空字符，required 时不能为空。
func (o *JSONObject) Label(field, label string, required bool) string {
	text, _ := o.Text(field, label+"须为字符串")
	if o.Bad(field) {
		return ""
	}
	if strings.ContainsRune(text, 0) {
		o.Reject(field, label+"不能包含空字符")
		return ""
	}
	if text = strings.TrimSpace(text); required && text == "" {
		o.Reject(field, label+"必填")
	}
	return text
}

// Only 拒绝 fields 以外的字段。
func (o *JSONObject) Only(fields ...string) {
	var unknown []string
	for key := range o.raw {
		if !slices.Contains(fields, key) {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	unsafe := false
	for _, key := range unknown {
		if i := slices.IndexFunc(fields, func(field string) bool { return strings.EqualFold(key, field) }); i >= 0 {
			o.Reject(fields[i], "字段名大小写不正确")
		} else if SafeFieldName.MatchString(key) {
			o.Errors.Add(key, "不支持该字段")
		} else if !unsafe {
			o.Errors.Add("body", "请求包含不支持的字段")
			unsafe = true
		}
	}
}

// OK 在没有字段错误时返回 true；有错时写好 422 响应。
func (o *JSONObject) OK(w http.ResponseWriter) bool {
	if !o.Errors.Any() {
		return true
	}
	FailFields(w, o.Errors.List())
	return false
}
