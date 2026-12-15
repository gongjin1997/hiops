package robot

import (
	"bytes"
	"encoding/json"
	"io"

	"hiops/internal/notification/channelinput"
)

// Receipt accepts exactly one integer code at the top level. Do not infer
// success from a missing/null field, duplicate keys, or a partial document.
func Receipt(kind string, body []byte) (code int64, limited, ok bool) {
	field := "errcode"
	if kind == channelinput.KindFeishu {
		field = "code"
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return 0, false, false
	}
	seen := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return 0, false, false
		}
		if key != field {
			var value json.RawMessage
			if dec.Decode(&value) != nil {
				return 0, false, false
			}
			continue
		}
		value, err := dec.Token()
		number, isNumber := value.(json.Number)
		if seen || err != nil || !isNumber {
			return 0, false, false
		}
		code, err = number.Int64()
		if err != nil {
			return 0, false, false
		}
		seen = true
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') || !seen {
		return 0, false, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return 0, false, false
	}
	switch kind {
	case channelinput.KindWeCom:
		limited = code == 45009 || code == 45033
	case channelinput.KindDingTalk:
		limited = code == 130101 || code == 88
	case channelinput.KindFeishu:
		limited = code == 11232 || code == 99991400 || code == 230020
	default:
		return 0, false, false
	}
	return code, limited, true
}
