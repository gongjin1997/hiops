// Package keyring shows the credential key handling the audit asks for
// (2026-12-09, problem 11, and P4-18).
//
//   - The key is mandatory. serve, api and worker call New at start-up and
//     stop when it fails; nothing falls back to a key generated in memory,
//     which would leave data that no restart can open.
//   - Every value carries the id of the key that sealed it, so old and new
//     keys coexist while a rotation runs.
//   - The owner of a value (table, row, field) is authenticated data, as in
//     objectstore.SealCredential today: a value copied to another row does
//     not open there.
//   - Values sealed before key ids existed still open with the legacy key,
//     and Rotate rewraps them like any other.
package keyring

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
)

var (
	// ErrNoKey names the setting, so the operator knows what to configure.
	ErrNoKey      = errors.New("未配置凭据密钥：在 hiops.yaml 设置 security.credential_key_file（或环境变量 HIOPS_SECURITY_CREDENTIAL_KEY_FILE）指向密钥文件")
	ErrUnknownKey = errors.New("密文使用的密钥不在当前密钥环里")
	ErrOpen       = errors.New("密文无法解开")
)

// magic starts every value sealed with a key id: "hk1", a format version.
var magic = []byte("hk1")

var keyIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Keyring holds the active key, which seals, and the older keys, which
// still open until a rotation has rewrapped everything.
type Keyring struct {
	active string
	keys   map[string]cipher.AEAD
	legacy cipher.AEAD
}

// New builds a keyring from key ids and hex keys (64 hex digits, the format
// of the key file today). active names the key that seals. legacy, if not
// empty, names the key that opens values sealed before key ids existed.
func New(active string, keys map[string]string, legacy string) (*Keyring, error) {
	if active == "" || len(keys) == 0 {
		return nil, ErrNoKey
	}
	k := &Keyring{active: active, keys: map[string]cipher.AEAD{}}
	for id, hexKey := range keys {
		if !keyIDPattern.MatchString(id) {
			return nil, fmt.Errorf("密钥编号 %q 只能用小写字母、数字和连字符，最长 32 个字符", id)
		}
		aead, err := newAEAD(hexKey)
		if err != nil {
			return nil, fmt.Errorf("密钥 %s：%w", id, err)
		}
		k.keys[id] = aead
	}
	if k.keys[active] == nil {
		return nil, fmt.Errorf("当前密钥 %s 不在密钥列表里", active)
	}
	if legacy != "" {
		if k.legacy = k.keys[legacy]; k.legacy == nil {
			return nil, fmt.Errorf("旧格式密钥 %s 不在密钥列表里", legacy)
		}
	}
	return k, nil
}

func newAEAD(hexKey string) (cipher.AEAD, error) {
	key, err := hex.DecodeString(hexKey)
	if err != nil || len(key) != 32 {
		return nil, errors.New("密钥必须是 64 位十六进制（32 字节）") // never echo key material
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// Active returns the id of the key that seals.
func (k *Keyring) Active() string { return k.active }

// Header returns the bytes that start every value sealed with key id; a
// rotation selects the rows that do not start with Header(Active()).
func Header(id string) []byte {
	return append(append(append([]byte(nil), magic...), byte(len(id))), id...)
}

// Seal encrypts plaintext for owner with the active key.
func (k *Keyring) Seal(owner string, plaintext []byte) []byte {
	header := Header(k.active)
	aad := append(append([]byte(nil), header...), owner...)
	return k.keys[k.active].Seal(header, nil, plaintext, aad)
}

// Open decrypts a value sealed for owner, with whichever key sealed it.
func (k *Keyring) Open(owner string, sealed []byte) ([]byte, error) {
	unknown := false
	if id, body, ok := splitHeader(sealed); ok {
		if aead := k.keys[id]; aead != nil {
			aad := append(Header(id), owner...)
			if plaintext, err := aead.Open(nil, nil, body, aad); err == nil {
				return plaintext, nil
			}
		} else {
			unknown = true
		}
	}
	// A legacy value has no header; one that happens to start with the
	// magic fails authentication above and is tried here.
	if k.legacy != nil {
		if plaintext, err := k.legacy.Open(nil, nil, sealed, []byte(owner)); err == nil {
			return plaintext, nil
		}
	}
	if unknown {
		return nil, ErrUnknownKey
	}
	return nil, ErrOpen
}

func splitHeader(sealed []byte) (id string, body []byte, ok bool) {
	if !bytes.HasPrefix(sealed, magic) || len(sealed) < len(magic)+1 {
		return "", nil, false
	}
	n := int(sealed[len(magic)])
	rest := sealed[len(magic)+1:]
	if n == 0 || n > len(rest) {
		return "", nil, false
	}
	return string(rest[:n]), rest[n:], true
}
