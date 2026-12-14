package workflow

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const maxSelectedServiceRunes = 256

func hasInvalidSelectionChars(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ValidateSelectedServices validates and normalizes an explicit selectedServices list.
//
// Contract semantics (#160 e1471):
//   - nil slice means "omitted / unspecified": returns (nil, nil) so create preserves
//     default full-selection semantics and patch leaves existing selection untouched.
//   - non-nil empty slice ([]string{}) or whitespace-only entries means "explicitly
//     cleared": rejected with G05 422 VALIDATION_FAILED on field "selectedServices"
//     to prevent silently expanding back to all services during planning.
//   - non-empty slice: trims, rejects blank/control/invalid-UTF-8/oversized entries,
//     and deduplicates while preserving order.
func ValidateSelectedServices(raw []string, isUpdate bool) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var fe httpx.FieldErrors
	emptyMsg := "请至少选择一个服务；如需默认选择全部服务，请省略 selectedServices 字段"
	if isUpdate {
		emptyMsg = "请至少选择一个服务，不能清空已选服务"
	}
	if len(raw) == 0 {
		fe.Add("selectedServices", emptyMsg)
		return nil, fe.Err()
	}

	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	hasBlank := false
	for _, item := range raw {
		if hasInvalidSelectionChars(item) {
			fe.Add("selectedServices", "所选服务名称包含无效字符")
			return nil, fe.Err()
		}
		name := strings.TrimSpace(item)
		if name == "" {
			hasBlank = true
			continue
		}
		if len([]rune(name)) > maxSelectedServiceRunes {
			fe.Add("selectedServices", "所选服务名称长度不能超过 256 个字符")
			return nil, fe.Err()
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		fe.Add("selectedServices", emptyMsg)
		return nil, fe.Err()
	}
	if hasBlank {
		fe.Add("selectedServices", "所选服务列表不能包含空白服务名称")
		return nil, fe.Err()
	}
	return out, nil
}

// extractRawSelectedServices inspects the optional "selectedServices" JSON entry
// from a decoded raw object so HTTP handlers distinguish omitted (absent),
// explicit null, wrong JSON type, and explicit array ([] or non-empty).
func extractRawSelectedServices(raw map[string]json.RawMessage) (sel []string, present bool, badType bool) {
	rawSel, exists := raw["selectedServices"]
	if !exists {
		return nil, false, false
	}
	trimmed := bytes.TrimSpace(rawSel)
	if bytes.Equal(trimmed, []byte("null")) {
		return []string{}, true, false
	}
	var parsed []string
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, true, true
	}
	if parsed == nil {
		parsed = []string{}
	}
	return parsed, true, false
}

// readProjectFields keeps omitted and explicit null selections distinct.
// Match the casing rules of encoding/json, but never let a second selection
// silently replace the first one before validation.
func readProjectFields(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, bool) {
	invalid := func() (map[string]json.RawMessage, bool) {
		httpx.Fail(w, http.StatusBadRequest, "请求体 JSON 格式无效")
		return nil, false
	}
	dec := json.NewDecoder(r.Body)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return invalid()
	}
	raw := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return invalid()
		}
		if strings.EqualFold(key, "selectedServices") {
			key = "selectedServices"
			if _, exists := raw[key]; exists {
				httpx.FailField(w, key, "选择的服务不能重复提交")
				return nil, false
			}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return invalid()
		}
		raw[key] = value
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return invalid()
	}
	if _, err := dec.Token(); err != io.EOF {
		return invalid()
	}
	return raw, true
}
