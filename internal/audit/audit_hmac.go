package audit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"hiops/internal/keyring"
)

const DefaultAuditKeyID = "k1"

var auditKeyIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

var activeAuditSignerMu struct {
	sync.RWMutex
	signer *AuditSigner
}

// SetActiveAuditSigner registers the process-wide audit HMAC signer used by Record.
func SetActiveAuditSigner(signer *AuditSigner) {
	activeAuditSignerMu.Lock()
	activeAuditSignerMu.signer = signer
	activeAuditSignerMu.Unlock()
}

// RecordAccountEvent inserts a platform account lifecycle event inside tx and writes a signed audit_platform_logs row.
func RecordAccountEvent(ctx context.Context, tx *sql.Tx, actor, subject, action string) error {
	return RecordAccountEventDB(ctx, tx, actor, subject, action)
}

// Record inserts an environment audit event inside tx and writes a signed unified audit row.
func Record(ctx context.Context, tx *sql.Tx, projectID, actorID, action, target string) error {
	return RecordEnvSimple(ctx, tx, projectID, actorID, action, target)
}

// AuditKeyringSpec is the JSON serialization supported in audit HMAC key files
// for multi-key signing rotation (P4-18).
type AuditKeyringSpec struct {
	Active string            `json:"active"`
	Legacy string            `json:"legacy,omitempty"`
	Keys   map[string]string `json:"keys"`
}

type auditSigningKey struct {
	algorithm string
	secret    []byte
}

// AuditSigner signs unified audit logs with the active HMAC key (HmacSHA256 or
// HmacSM3) and verifies both active and retained historical keys by key ID (P4-18).
type AuditSigner struct {
	algorithm string
	activeID  string
	legacyID  string
	keys      map[string]auditSigningKey
}

// EncodeAuditKeyringSpec serializes a multi-key audit HMAC keyring spec to JSON.
func EncodeAuditKeyringSpec(active string, keys map[string]string, legacy string) (string, error) {
	active = strings.TrimSpace(active)
	legacy = strings.TrimSpace(legacy)
	if active == "" || len(keys) == 0 {
		return "", errors.New("审计签名密钥环缺少 active 或 keys 字段")
	}
	norm := make(map[string]string, len(keys))
	for id, raw := range keys {
		if !auditKeyIDPattern.MatchString(id) {
			return "", fmt.Errorf("审计签名密钥编号 %q 只能用小写字母、数字和连字符，最长 32 个字符", id)
		}
		if strings.TrimSpace(raw) == "" {
			return "", fmt.Errorf("审计签名密钥 %s 不能为空", id)
		}
		norm[id] = raw
	}
	if _, ok := norm[active]; !ok {
		return "", fmt.Errorf("当前审计签名密钥 %s 不在密钥列表里", active)
	}
	if legacy != "" {
		if _, ok := norm[legacy]; !ok {
			return "", fmt.Errorf("旧审计签名密钥 %s 不在密钥列表里", legacy)
		}
	}
	out, err := json.Marshal(AuditKeyringSpec{Active: active, Legacy: legacy, Keys: norm})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func parseAuditKeyMaterial(alg, raw string) (*AuditSigner, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var spec AuditKeyringSpec
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			return nil, errors.New("审计签名密钥环 JSON 格式无效（需包含 active 与 keys 字段）")
		}
		active := strings.TrimSpace(spec.Active)
		legacy := strings.TrimSpace(spec.Legacy)
		if active == "" || len(spec.Keys) == 0 {
			return nil, errors.New("审计签名密钥环缺少 active 或 keys 字段")
		}
		keys := make(map[string]auditSigningKey, len(spec.Keys))
		for id, secret := range spec.Keys {
			if !auditKeyIDPattern.MatchString(id) {
				return nil, fmt.Errorf("审计签名密钥编号 %q 只能用小写字母、数字和连字符，最长 32 个字符", id)
			}
			if strings.TrimSpace(secret) == "" {
				return nil, fmt.Errorf("审计签名密钥 %s 不能为空", id)
			}
			keys[id] = auditSigningKey{algorithm: alg, secret: []byte(secret)}
		}
		if _, ok := keys[active]; !ok {
			return nil, fmt.Errorf("当前审计签名密钥 %s 不在密钥列表里", active)
		}
		if legacy != "" {
			if _, ok := keys[legacy]; !ok {
				return nil, fmt.Errorf("旧审计签名密钥 %s 不在密钥列表里", legacy)
			}
		}
		return &AuditSigner{algorithm: alg, activeID: active, legacyID: legacy, keys: keys}, nil
	}
	return &AuditSigner{
		algorithm: alg,
		activeID:  DefaultAuditKeyID,
		legacyID:  DefaultAuditKeyID,
		keys: map[string]auditSigningKey{
			DefaultAuditKeyID: {algorithm: alg, secret: []byte(raw)},
		},
	}, nil
}

// ParseAuditSigner validates and constructs the optional security audit HMAC
// signer at startup. Accepts either a single secret string or a JSON AuditKeyringSpec.
// Error messages never echo secret key material.
func ParseAuditSigner(hmacKey string, gmEnabled bool, gmKey string) (*AuditSigner, error) {
	if gmEnabled {
		if strings.TrimSpace(gmKey) == "" {
			return nil, errors.New("启用 HIOPS_AUDIT_GM_HMAC_ENABLED 时必须配置 HIOPS_AUDIT_GM_HMAC_KEY_FILE")
		}
		return parseAuditKeyMaterial("HmacSM3", gmKey)
	}
	if strings.TrimSpace(hmacKey) == "" {
		return nil, nil
	}
	return parseAuditKeyMaterial("HmacSHA256", hmacKey)
}

func (s *AuditSigner) Algorithm() string {
	if s == nil {
		return ""
	}
	return s.algorithm
}

// ActiveKeyID returns the key ID used when signing new audit records.
func (s *AuditSigner) ActiveKeyID() string {
	if s == nil {
		return ""
	}
	return s.activeID
}

// KeyIDs returns all configured key IDs in sorted order.
func (s *AuditSigner) KeyIDs() []string {
	if s == nil {
		return nil
	}
	ids := make([]string, 0, len(s.keys))
	for id := range s.keys {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func hashForAlgorithm(alg string) func() hash.Hash {
	if alg == "HmacSM3" {
		return keyring.NewSM3
	}
	return sha256.New
}

func computeAuditMAC(k auditSigningKey, payload string) string {
	mac := hmac.New(hashForAlgorithm(k.algorithm), k.secret)
	_, _ = mac.Write([]byte(payload))
	return strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
}

// Sign returns the uppercase hexadecimal HMAC digest of payload using the active key,
// or "No HMAC_Material" when no signer is configured.
func (s *AuditSigner) Sign(payload string) string {
	if s == nil {
		return "No HMAC_Material"
	}
	k, ok := s.keys[s.activeID]
	if !ok || len(k.secret) == 0 {
		return "No HMAC_Material"
	}
	return computeAuditMAC(k, payload)
}

// Verify checks whether signature matches payload using the active key.
func (s *AuditSigner) Verify(payload, signature string) bool {
	if s == nil {
		return false
	}
	return s.VerifyWithKeyID(payload, s.algorithm, s.activeID, signature)
}

// VerifyWithKeyID verifies signature against payload using the specified key ID
// (or legacy/active keys when keyID is empty for pre-P4-18 audit records).
func (s *AuditSigner) VerifyWithKeyID(payload, algorithm, keyID, signature string) bool {
	if s == nil {
		return false
	}
	sig := strings.ToUpper(strings.TrimSpace(signature))
	if sig == "" {
		return false
	}
	keyID = strings.TrimSpace(keyID)
	if keyID != "" {
		k, ok := s.keys[keyID]
		if !ok || len(k.secret) == 0 || k.algorithm != algorithm {
			return false
		}
		return hmac.Equal([]byte(computeAuditMAC(k, payload)), []byte(sig))
	}
	// Legacy records written before sign_key_id existed: check legacy key first,
	// then active key if different.
	if s.legacyID != "" {
		if k, ok := s.keys[s.legacyID]; ok && len(k.secret) > 0 && k.algorithm == algorithm {
			if hmac.Equal([]byte(computeAuditMAC(k, payload)), []byte(sig)) {
				return true
			}
		}
	}
	if s.activeID != "" && s.activeID != s.legacyID {
		if k, ok := s.keys[s.activeID]; ok && len(k.secret) > 0 && k.algorithm == algorithm {
			if hmac.Equal([]byte(computeAuditMAC(k, payload)), []byte(sig)) {
				return true
			}
		}
	}
	return false
}

// FormatSignedAuditRecord emits a structured security audit JSON entry with a
// deterministic signature over the canonical fields.
func (s *AuditSigner) FormatSignedAuditRecord(at time.Time, projectID, actorID, action, target string) string {
	type body struct {
		Timestamp string `json:"timestamp"`
		ProjectID string `json:"projectId"`
		Actor     string `json:"actor"`
		Action    string `json:"action"`
		Target    string `json:"target"`
	}
	core, _ := json.Marshal(body{
		Timestamp: at.UTC().Format(time.RFC3339Nano),
		ProjectID: projectID,
		Actor:     actorID,
		Action:    action,
		Target:    target,
	})
	type signed struct {
		Timestamp string `json:"timestamp"`
		ProjectID string `json:"projectId"`
		Actor     string `json:"actor"`
		Action    string `json:"action"`
		Target    string `json:"target"`
		Algorithm string `json:"algorithm"`
		KeyID     string `json:"keyId,omitempty"`
		Signature string `json:"signature"`
	}
	out, _ := json.Marshal(signed{
		Timestamp: at.UTC().Format(time.RFC3339Nano),
		ProjectID: projectID,
		Actor:     actorID,
		Action:    action,
		Target:    target,
		Algorithm: s.Algorithm(),
		KeyID:     s.ActiveKeyID(),
		Signature: s.Sign(string(core)),
	})
	return string(out)
}
