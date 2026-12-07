package legacyobject

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
)

var ErrCredentialKey = errors.New("对象存储凭据密钥未配置或不能读取该记录")

// ValidateCredentialKey validates an optional startup credential key
// without echoing key material in errors.
func ValidateCredentialKey(key string) error {
	if key == "" {
		return nil
	}
	decoded, err := hex.DecodeString(key)
	if err != nil || len(decoded) != 32 {
		return errors.New("HIOPS_SECURITY_CREDENTIAL_KEY_FILE 必须为空或 64 位十六进制（32 字节）密钥")
	}
	return nil
}

func credentialCipher(key string) (cipher.AEAD, error) {
	decoded, err := hex.DecodeString(key)
	if err != nil || len(decoded) != 32 {
		return nil, ErrCredentialKey
	}
	block, err := aes.NewCipher(decoded)
	if err != nil {
		return nil, ErrCredentialKey
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func SealCredential(key, owner, value string) ([]byte, error) {
	g, err := credentialCipher(key)
	if err != nil {
		return nil, err
	}
	return g.Seal(nil, nil, []byte(value), []byte(owner)), nil
}
func OpenCredential(key, owner string, raw []byte) (string, error) {
	g, err := credentialCipher(key)
	if err != nil {
		return "", err
	}
	buf, err := g.Open(nil, nil, raw, []byte(owner))
	if err != nil {
		return "", ErrCredentialKey
	}
	return string(buf), nil
}
