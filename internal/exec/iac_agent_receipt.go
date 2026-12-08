package exec

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
)

// An IaC result is durable. Preserve the wire distinction between no exit
// code and zero, and between a declared empty string and a missing value.
func ReadIACScriptReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
	if err != nil || !utf8.Valid(raw) || !validIACReceiptJSON(raw) || json.Unmarshal(raw, out) != nil {
		httpx.Fail(w, http.StatusBadRequest, "IaC 脚本回执字段重复、缺失或无效")
		return false
	}
	return true
}

func validIACReceiptJSON(raw []byte) bool {
	top, err := iacReceiptFields(raw, "success", "message", "iacScript")
	if err != nil || (string(top["success"]) != "true" && string(top["success"]) != "false") || !iacJSONString(top["message"]) {
		return false
	}
	process, err := iacReceiptFields(top["iacScript"], "digest", "user", "exitCode", "outputs")
	if err != nil || !iacJSONString(process["digest"]) || !iacJSONString(process["user"]) {
		return false
	}
	if outputs, ok := process["outputs"]; ok {
		values, err := iacReceiptFields(outputs)
		if err != nil || len(values) > agentproto.MaxIACScriptOutputNames {
			return false
		}
		for _, value := range values {
			if !iacJSONString(value) {
				return false
			}
		}
	}
	return true
}

func IACJSONString(v json.RawMessage) bool { return iacJSONString(v) }
func IACReceiptFields(raw []byte, allowed ...string) (map[string]json.RawMessage, error) {
	return iacReceiptFields(raw, allowed...)
}

func iacJSONString(v json.RawMessage) bool { return len(v) > 0 && v[0] == '"' }

func iacReceiptFields(raw []byte, allowed ...string) (map[string]json.RawMessage, error) {
	bad := errors.New("无效的 IaC 脚本回执对象")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('{') {
		return nil, bad
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		tok, err := decoder.Token()
		name, ok := tok.(string)
		if err != nil || !ok || fields[name] != nil || (len(allowed) > 0 && !slices.Contains(allowed, name)) {
			return nil, bad
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, bad
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, bad
	}
	return fields, nil
}
