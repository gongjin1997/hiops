package wire

import (
	"encoding/base64"
	"hiops/internal/recordformat"
	"regexp"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

const (
	ProtectedGlobalPrefix = httpx.LegacySecretPrefix
)

var RuleVariable = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type Object = map[string]any

func ParameterValueSensitive(value string, sensitive bool) bool {
	return sensitive || recordformat.Protected(value)
}

func VisibleParameterValue(value string, sensitive bool, scope, credential string) (string, string) {
	if !ParameterValueSensitive(value, sensitive) {
		return value, ""
	}
	payload, ok := recordformat.CutParameter(value)
	if !ok {
		return "", "参数密文格式无效"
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
