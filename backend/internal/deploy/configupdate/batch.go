// Package configupdate implements the environment-bound updateConfig step.
// It does not invoke the legacy model writer or read current configuration values.
package configupdate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

const Type = "updateConfig"

// Row binds the candidate identity. Only the server sets the database stamps.
type Row struct {
	PID          string
	ConfID       string
	Key          string
	Name         string
	Type         string
	Value        string
	Revision     int64
	Version      string
	LabelVersion string
}

type Binding struct {
	Env, App, Actor, Step string
}

func (b Binding) owner() string {
	raw, _ := json.Marshal(b)
	return "deploy/updateConfig/" + string(raw)
}

// Only an exact reference to a declared, ordinary scalar can be substituted.
// No legacy model expressions, credentials or implicit lookups are evaluated.
type Resolve func(key string) (value string, known bool)

func Parse(input map[string]any, path string, fields *httpx.FieldErrors, resolve Resolve) []Row {
	rows, ok := input["configs"].([]any)
	if !ok || len(rows) == 0 || len(rows) > 200 {
		fields.Add(path, "请提供 1 至 200 行配置更新")
		return nil
	}
	if len(input) != 1 {
		fields.Add(path, "仅允许提交配置更新行")
	}
	result := make([]Row, len(rows))
	for i, raw := range rows {
		p := fmt.Sprintf("%s[%d]", path, i)
		m, ok := raw.(map[string]any)
		if !ok {
			fields.Add(p, "请提供配置更新行")
			continue
		}
		for k := range m {
			switch k {
			case "pid", "confId", "key", "name", "type", "value", "revision":
				continue
			}
			fields.Add(p, "配置行含未声明的字段")
			break
		}
		row := &result[i]
		for _, f := range []struct {
			k   string
			ptr *string
		}{
			{"pid", &row.PID}, {"confId", &row.ConfID}, {"key", &row.Key}, {"name", &row.Name}, {"type", &row.Type},
		} {
			s, valid := m[f.k].(string)
			if !valid || s == "" || s != strings.TrimSpace(s) || strings.ContainsAny(s, "\x00\r\n") || len(s) > 1024 {
				fields.Add(p+"."+f.k, "请选择当前环境的有效配置项")
				continue
			}
			*f.ptr = s
		}
		if row.Type != "string" && row.Type != "json" && row.Type != "hosts" {
			fields.Add(p+".type", "只支持明确的普通配置类型")
		}
		row.Revision = -1
		if rev, exists := m["revision"]; exists {
			raw, _ := json.Marshal(rev)
			if rev == nil || json.Unmarshal(raw, &row.Revision) != nil || row.Revision < 0 {
				fields.Add(p+".revision", "修订号须为非负整数")
			}
		}
		switch v := m["value"].(type) {
		case string:
			row.Value = v
		case json.Number, bool:
			row.Value = fmt.Sprint(v)
		default:
			fields.Add(p+".value", "新值须为文本、数字或布尔值")
			continue
		}
		if strings.HasPrefix(row.Value, "${") && strings.HasSuffix(row.Value, "}") {
			if resolve == nil {
				fields.Add(p+".value", "不支持此参数引用")
				continue
			}
			val, known := resolve(row.Value[2 : len(row.Value)-1])
			if !known {
				fields.Add(p+".value", "只允许引用已声明的非敏感字符串或布尔参数")
				continue
			}
			// Only the pre-save resolver permits a reference without a value.
			if val == "" {
				continue
			}
			row.Value = val
		}
		if !row.validValue() {
			fields.Add(p+".value", "新值为空、格式不符或含不支持的引用")
		}
	}
	if fields.Any() {
		return nil
	}
	return result
}

func (r Row) validValue() bool {
	v := r.Value
	if len(v) > 65536 || !utf8.ValidString(v) || strings.TrimSpace(v) == "" || strings.ContainsRune(v, 0) || strings.Contains(v, "${") || strings.Contains(v, "{{") || strings.Contains(v, "{%") || strings.Contains(v, "{#") {
		return false
	}
	switch r.Type {
	case "string":
		return true
	case "json":
		return strings.HasPrefix(strings.TrimSpace(v), "{") && json.Valid([]byte(v))
	case "hosts":
		var nodes []struct {
			HostName string `json:"hostName"`
			IP       string `json:"ip"`
		}
		if json.Unmarshal([]byte(v), &nodes) != nil || len(nodes) == 0 {
			return false
		}
		for _, node := range nodes {
			if strings.TrimSpace(node.HostName) == "" || strings.TrimSpace(node.IP) == "" {
				return false
			}
		}
		return true
	}
	return false
}

type snapshot struct {
	Sealed []byte `json:"sealed"`
}

type frozenBatch struct {
	Rows    []Row
	TokenID string
}

func Freeze(key string, b Binding, rows []Row, tokenID string) (json.RawMessage, error) {
	raw, err := json.Marshal(frozenBatch{Rows: rows, TokenID: tokenID})
	if err != nil {
		return nil, err
	}
	sealed, err := keyring.SealBytes(key, b.owner(), raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(snapshot{Sealed: sealed})
}

func open(key string, b Binding, input json.RawMessage) (*frozenBatch, error) {
	var envelope snapshot
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if dec.Decode(&envelope) != nil || len(envelope.Sealed) == 0 {
		return nil, ErrUnavailable
	}
	data, err := keyring.OpenBytes(key, b.owner(), envelope.Sealed)
	if err != nil {
		return nil, ErrUnavailable
	}
	var batch frozenBatch
	if json.Unmarshal(data, &batch) != nil || len(batch.Rows) == 0 || len(batch.Rows) > 200 {
		return nil, ErrUnavailable
	}
	for _, row := range batch.Rows {
		if row.Version == "" || row.LabelVersion == "" || row.Revision < 0 || !row.validValue() {
			return nil, ErrUnavailable
		}
	}
	return &batch, nil
}
