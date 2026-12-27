package jobsapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
)

// Validate an already parsed JSON object before decoding into Go. The
// default decoder otherwise folds field names and silently keeps duplicates.
func jobObject(raw []byte, typ reflect.Type) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", false
	}
	fields := map[string]reflect.Type{}
	if typ != nil {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			fields[name] = f.Type
		}
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		k, ok := t.(string)
		if err != nil || !ok || seen[k] || typ != nil && fields[k] == nil {
			return "", false
		}
		seen[k] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return "", false
		}
		if typ == nil {
			if value[0] != '"' || len(seen) > 64 {
				return "", false
			}
			continue
		}
		if k == "params" {
			if _, ok := jobObject(value, nil); !ok {
				return "params", false
			}
		} else if fields[k].Kind() == reflect.Struct {
			if _, ok := jobObject(value, fields[k]); !ok {
				return "", false
			}
		} else if value[0] == 'n' {
			return "", false
		}
	}
	return "", true
}

// Reject invalid UTF-16 escapes instead of replacing them with U+FFFD.
// json.Valid already guarantees that each \u escape has four hex digits.
func exactText(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		code := strings.ToLower(string(raw[i+1 : i+5]))
		i += 4
		if code < "d800" || code > "dfff" {
			continue
		}
		if code > "dbff" || i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		low := strings.ToLower(string(raw[i+3 : i+7]))
		if low < "dc00" || low > "dfff" {
			return false
		}
		i += 6
	}
	return true
}

func decodeSourceJob(w http.ResponseWriter, r *http.Request, dst any) bool {
	// AtomicIdempotency has already bounded the body and hashed its exact bytes.
	if r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		if err == nil && json.Valid(raw) && exactText(raw) {
			field, valid := jobObject(raw, reflect.TypeOf(dst).Elem())
			if field == "params" {
				httpx.FailField(w, "params", "请以不重复的键提交最多 64 个文本参数")
				return false
			}
			if valid && json.Unmarshal(raw, dst) == nil {
				return true
			}
		}
	}
	httpx.Fail(w, 400, "请求格式无效，请核对字段和类型")
	return false
}

func checkJobFields(fe *httpx.FieldErrors, name string, hosts []string, user string, p OpsStepPolicy) {
	validateOpsHosts(fe, hosts)
	for _, h := range hosts {
		if strings.ContainsAny(h, "\x00\r\n") {
			fe.Add("hosts", "目标主机无效")
			break
		}
	}
	if strings.ContainsRune(name, 0) {
		fe.Add("name", "作业名称无效")
	}
	if strings.ContainsRune(user, 0) {
		fe.Add("executeUser", "执行账号无效")
	}
	if p.FailureTolerancePercent < 0 || p.FailureTolerancePercent > 100 || p.RetryCount < 0 || p.RetryIntervalSeconds < 0 || p.StartAfterSeconds < 0 ||
		p.TimeoutSeconds < 0 || p.BatchSize < 0 || p.MaxConcurrency < 0 || p.OnFailure != "" && p.OnFailure != "fail" && p.OnFailure != "continue" {
		fe.Add("policy", "请核对执行策略")
	}
}
