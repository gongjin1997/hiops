package keyring

import (
	"errors"
	"strconv"
	"strings"
)

// SaltMasterOwner selects the registration's original credential scope. Salt is
// retired; its stored passwords stay rotatable until the table is dropped.
// Changing the source must never cause a decryption retry under another owner.
func SaltMasterOwner(environment string, id int64, address string, canonical bool) string {
	if canonical {
		return "salt-master/" + environment + "/" + address
	}
	return "master/" + environment + "/" + strconv.FormatInt(id, 10)
}

var ErrCredentialKey = errors.New("对象存储凭据密钥未配置或不能读取该记录")

// ValidateCredentialKey validates an optional startup credential key or keyring spec
// without echoing key material in errors.
func ValidateCredentialKey(key string) error {
	if strings.TrimSpace(key) == "" {
		return nil
	}
	if _, err := ParseSpec(key); err != nil {
		return errors.New("HIOPS_SECURITY_CREDENTIAL_KEY_FILE 必须为空、64 位十六进制（32 字节）密钥或有效的密钥环 JSON")
	}
	return nil
}

// ValidateRequiredCredentialKey validates that a credential key or keyring spec is
// explicitly configured and valid.
func ValidateRequiredCredentialKey(key string) error {
	if strings.TrimSpace(key) == "" {
		return ErrNoKey
	}
	_, err := ParseSpec(key)
	return err
}

// SealCredential encrypts a UTF-8 credential string using the active key in keySpec
// with the hk1 key-ID envelope and owner AAD.
func SealCredential(keySpec, owner, value string) ([]byte, error) {
	return SealBytes(keySpec, owner, []byte(value))
}

// OpenCredential decrypts a credential string using any matching key in keySpec,
// including pre-envelope legacy ciphertexts sealed with the legacy key.
func OpenCredential(keySpec, owner string, raw []byte) (string, error) {
	buf, err := OpenBytes(keySpec, owner, raw)
	if err != nil {
		return "", err
	}
	return string(buf), nil
}

// SealBytes encrypts arbitrary bytes using the active key in keySpec.
func SealBytes(keySpec, owner string, plaintext []byte) ([]byte, error) {
	kr, err := ParseSpec(keySpec)
	if err != nil {
		return nil, ErrCredentialKey
	}
	return kr.Seal(owner, plaintext), nil
}

// OpenBytes decrypts arbitrary bytes using keySpec with strict owner AAD.
func OpenBytes(keySpec, owner string, raw []byte) ([]byte, error) {
	kr, err := ParseSpec(keySpec)
	if err != nil {
		return nil, ErrCredentialKey
	}
	buf, err := kr.Open(owner, raw)
	if err != nil {
		return nil, ErrCredentialKey
	}
	return buf, nil
}

// OpenBytesWithLegacyNoAAD opens bytes sealed with owner AAD or legacy headerless
// IAM ciphertexts sealed without AAD prior to P4-18.
func OpenBytesWithLegacyNoAAD(keySpec, owner string, raw []byte) ([]byte, error) {
	kr, err := ParseSpec(keySpec)
	if err != nil {
		return nil, ErrCredentialKey
	}
	buf, err := kr.OpenWithLegacyNoAAD(owner, raw)
	if err != nil {
		return nil, ErrCredentialKey
	}
	return buf, nil
}
