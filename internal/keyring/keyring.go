package keyring

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

const DefaultKeyID = "k1"

var (
	// ErrNoKey names the setting so operators know what to configure.
	ErrNoKey      = errors.New("未配置凭据密钥：在 hiops.yaml 设置 security.credential_key_file（或环境变量 HIOPS_SECURITY_CREDENTIAL_KEY_FILE）指向密钥文件")
	ErrUnknownKey = errors.New("密文使用的密钥不在当前密钥环里")
	ErrOpen       = errors.New("密文无法解开")
)

// envelopeMagic starts every value sealed with a key id: "hk1" (format version 1).
var envelopeMagic = []byte("hk1")

var keyIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Spec is the JSON keyring serialization accepted by ParseSpec and key files.
type Spec struct {
	Active string            `json:"active"`
	Legacy string            `json:"legacy,omitempty"`
	Keys   map[string]string `json:"keys"`
}

// Keyring holds the active encryption key used for sealing and older keys kept
// for opening existing rows during and before key rotation (P4-18).
type Keyring struct {
	active string
	legacy string
	keys   map[string]cipher.AEAD
}

// New builds a keyring from key IDs and 64-hex (32-byte) keys.
// active names the key used to seal new values. legacy, if non-empty, names
// the key that also opens pre-envelope ciphertexts without a key-ID header.
func New(active string, keys map[string]string, legacy string) (*Keyring, error) {
	active = strings.TrimSpace(active)
	legacy = strings.TrimSpace(legacy)
	if active == "" || len(keys) == 0 {
		return nil, ErrNoKey
	}
	kr := &Keyring{
		active: active,
		legacy: legacy,
		keys:   make(map[string]cipher.AEAD, len(keys)),
	}
	for id, hexKey := range keys {
		if !keyIDPattern.MatchString(id) {
			return nil, fmt.Errorf("密钥编号 %q 只能用小写字母、数字和连字符，最长 32 个字符", id)
		}
		aead, err := newAESGCM(strings.TrimSpace(hexKey))
		if err != nil {
			return nil, fmt.Errorf("密钥 %s：%w", id, err)
		}
		kr.keys[id] = aead
	}
	if kr.keys[active] == nil {
		return nil, fmt.Errorf("当前密钥 %s 不在密钥列表里", active)
	}
	if legacy != "" && kr.keys[legacy] == nil {
		return nil, fmt.Errorf("旧格式密钥 %s 不在密钥列表里", legacy)
	}
	return kr, nil
}

func newAESGCM(hexKey string) (cipher.AEAD, error) {
	decoded, err := hex.DecodeString(hexKey)
	if err != nil || len(decoded) != 32 {
		return nil, errors.New("密钥必须是 64 位十六进制（32 字节）") // never echo key material
	}
	block, err := aes.NewCipher(decoded)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

var (
	parsedSpecMu    sync.RWMutex
	parsedSpecCache = map[[32]byte]*Keyring{}
)

// ParseSpec parses either a single 64-hex key (mapped to active="k1", legacy="k1")
// or a JSON Spec keyring (`{"active":"k2","legacy":"k1","keys":{...}}`).
// Parsed keyrings are cached by SHA-256 digest of the normalized spec so hot
// encrypt/decrypt paths do not repeatedly decode hex keys or allocate AES ciphers.
func ParseSpec(raw string) (*Keyring, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, ErrNoKey
	}
	digest := sha256.Sum256([]byte(trimmed))
	parsedSpecMu.RLock()
	if cached, ok := parsedSpecCache[digest]; ok {
		parsedSpecMu.RUnlock()
		return cached, nil
	}
	parsedSpecMu.RUnlock()

	var (
		kr  *Keyring
		err error
	)
	if strings.HasPrefix(trimmed, "{") {
		var s Spec
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if derr := dec.Decode(&s); derr != nil {
			return nil, errors.New("凭据密钥环 JSON 格式无效（需包含 active 与 keys 字段）")
		}
		kr, err = New(s.Active, s.Keys, s.Legacy)
	} else {
		kr, err = New(DefaultKeyID, map[string]string{DefaultKeyID: trimmed}, DefaultKeyID)
	}
	if err != nil {
		return nil, err
	}
	parsedSpecMu.Lock()
	if len(parsedSpecCache) >= 64 {
		parsedSpecCache = map[[32]byte]*Keyring{}
	}
	parsedSpecCache[digest] = kr
	parsedSpecMu.Unlock()
	return kr, nil
}

// EncodeSpec validates and encodes a multi-key Spec as JSON for internal injection.
func EncodeSpec(active string, keys map[string]string, legacy string) (string, error) {
	if _, err := New(active, keys, legacy); err != nil {
		return "", err
	}
	normalized := make(map[string]string, len(keys))
	for id, v := range keys {
		normalized[id] = strings.TrimSpace(v)
	}
	raw, err := json.Marshal(Spec{
		Active: strings.TrimSpace(active),
		Legacy: strings.TrimSpace(legacy),
		Keys:   normalized,
	})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// Active returns the ID of the key currently sealing new values.
func (k *Keyring) Active() string { return k.active }

// Legacy returns the ID of the key allowed to open legacy headerless values.
func (k *Keyring) Legacy() string { return k.legacy }

// KeyIDs returns all configured key IDs in sorted order.
func (k *Keyring) KeyIDs() []string {
	ids := make([]string, 0, len(k.keys))
	for id := range k.keys {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Header returns the prefix placed at the start of every value sealed with key id.
func Header(id string) []byte {
	out := make([]byte, 0, len(envelopeMagic)+1+len(id))
	out = append(out, envelopeMagic...)
	out = append(out, byte(len(id)))
	out = append(out, id...)
	return out
}

// SplitHeader parses a key-ID envelope header if present.
func SplitHeader(sealed []byte) (id string, body []byte, ok bool) {
	if !bytes.HasPrefix(sealed, envelopeMagic) || len(sealed) < len(envelopeMagic)+1 {
		return "", nil, false
	}
	n := int(sealed[len(envelopeMagic)])
	rest := sealed[len(envelopeMagic)+1:]
	if n == 0 || n > len(rest) {
		return "", nil, false
	}
	id = string(rest[:n])
	if !keyIDPattern.MatchString(id) {
		return "", nil, false
	}
	return id, rest[n:], true
}

// HasActiveHeader reports whether sealed is already wrapped with k's active key ID.
func (k *Keyring) HasActiveHeader(sealed []byte) bool {
	return bytes.HasPrefix(sealed, Header(k.active))
}

// Seal encrypts plaintext for owner with the active key and prepends Header(Active()).
func (k *Keyring) Seal(owner string, plaintext []byte) []byte {
	header := Header(k.active)
	aad := make([]byte, 0, len(header)+len(owner))
	aad = append(aad, header...)
	aad = append(aad, owner...)
	return k.keys[k.active].Seal(header, nil, plaintext, aad)
}

// Open decrypts a value sealed for owner with whichever configured key sealed it.
func (k *Keyring) Open(owner string, sealed []byte) ([]byte, error) {
	return k.openInternal(owner, sealed, false)
}

// OpenWithLegacyNoAAD opens values sealed with owner AAD or legacy pre-P4-18
// IAM values sealed with AES-GCM and empty AAD (so rotation can rewrap them
// with proper key-ID envelope and owner AAD).
func (k *Keyring) OpenWithLegacyNoAAD(owner string, sealed []byte) ([]byte, error) {
	return k.openInternal(owner, sealed, true)
}

func (k *Keyring) openInternal(owner string, sealed []byte, allowLegacyNoAAD bool) ([]byte, error) {
	unknown := false
	if id, body, ok := SplitHeader(sealed); ok {
		if aead := k.keys[id]; aead != nil {
			header := Header(id)
			aad := make([]byte, 0, len(header)+len(owner))
			aad = append(aad, header...)
			aad = append(aad, owner...)
			if plaintext, err := aead.Open(nil, nil, body, aad); err == nil {
				return plaintext, nil
			}
		} else {
			unknown = true
		}
	}
	if k.legacy != "" {
		if aead := k.keys[k.legacy]; aead != nil {
			if plaintext, err := aead.Open(nil, nil, sealed, []byte(owner)); err == nil {
				return plaintext, nil
			}
			if allowLegacyNoAAD {
				if plaintext, err := aead.Open(nil, nil, sealed, nil); err == nil {
					return plaintext, nil
				}
			}
		}
	}
	if unknown {
		return nil, ErrUnknownKey
	}
	return nil, ErrOpen
}
