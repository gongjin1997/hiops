package wire

import (
	"encoding/base64"
	"encoding/json"
	"hiops/internal/recordformat"
	"regexp"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

const Prefix = httpx.LegacyPrefix + "/model/api/deploy/project"

const (
	RuleFoundationPrefix  = httpx.LegacyPrefix + "/foundation/api/project/"
	RuleModelPrefix       = httpx.LegacyPrefix + "/model/api/project/"
	MaskedStorageKey      = "********"
	ProtectedGlobalPrefix = httpx.LegacySecretPrefix
)

var RuleVariable = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type Object = map[string]any

func Str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}

func AsObject(v any) Object { o, _ := v.(map[string]any); return o }

type RuleArgumentError string

func (e RuleArgumentError) Error() string { return string(e) }

func ParameterValueSensitive(value, tag string) bool {
	return tag == "1" || tag == "true" || recordformat.Protected(value)
}

func VisibleParameterValue(value, tag, scope, credential string, reveal bool) (string, string) {
	if !ParameterValueSensitive(value, tag) {
		return value, ""
	}
	if !reveal {
		return MaskedStorageKey, ""
	}
	payload, ok := recordformat.CutParameter(value)
	if !ok {
		return "", "历史加密参数需先迁入本地密钥"
	}
	raw, err := base64.RawStdEncoding.DecodeString(payload)
	if err != nil {
		return "", "参数密文格式无效"
	}
	plain, err := keyring.OpenCredential(credential, scope, raw)
	if err != nil {
		return "", "无法读取加密参数"
	}
	return plain, ""
}
