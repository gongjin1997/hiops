package keyring

import (
	"encoding/hex"
	"errors"
	"strings"
)

// SM4ValuePrefix marks ciphertexts produced by the legacy GuomiSm4Encryptor
// (16-byte random IV + SM4-GCM tag, uppercase hex).
const SM4ValuePrefix = "SM4GCM:"

// ParseSM4WorkKey accepts empty (unconfigured), 32-char hex (16 bytes), or
// 16-byte raw key material. Error messages never echo key material.
func ParseSM4WorkKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if len(raw) == 32 {
		if decoded, err := hex.DecodeString(raw); err == nil && len(decoded) == 16 {
			return decoded, nil
		}
	}
	if len(raw) == 16 {
		return []byte(raw), nil
	}
	return nil, errors.New("HIOPS_SECURITY_SM4_WORK_KEY_FILE 必须为空、32 位十六进制字符串或 16 字节密钥")
}
