package audit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"log"
	"strings"
	"sync"
	"time"

	"hiops/internal/objectstore"
)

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

// RecordAccountEvent inserts a platform account lifecycle event inside tx.
func RecordAccountEvent(ctx context.Context, tx *sql.Tx, actor, subject, action string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO account_events(actor,subject,action) VALUES($1,$2,$3)", actor, subject, action)
	return err
}

// Record inserts an environment audit event inside tx and emits a signed security audit log when enabled.
func Record(ctx context.Context, tx *sql.Tx, projectID, actorID, action, target string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES ($1,$2,$3,$4)", projectID, actorID, action, target)
	if err == nil {
		activeAuditSignerMu.RLock()
		signer := activeAuditSignerMu.signer
		activeAuditSignerMu.RUnlock()
		if signer != nil {
			log.Printf("security_audit %s", signer.FormatSignedAuditRecord(time.Now(), projectID, actorID, action, target))
		}
	}
	return err
}

// AuditSigner reproduces legacy ops-common HMAC.setHmacKey (HmacSHA256) and
// GMHMACAutoConfiguration.initialize (HmacSM3, fail-fast when guomi HMAC is
// enabled without a key).
type AuditSigner struct {
	algorithm string
	key       []byte
}

// ParseAuditSigner validates and constructs the optional security audit HMAC
// signer at startup. Error messages never echo secret key material.
func ParseAuditSigner(hmacKey string, gmEnabled bool, gmKey string) (*AuditSigner, error) {
	if gmEnabled {
		if strings.TrimSpace(gmKey) == "" {
			return nil, errors.New("启用 HIOPS_AUDIT_GM_HMAC_ENABLED 时必须配置 HIOPS_AUDIT_GM_HMAC_KEY_FILE")
		}
		return &AuditSigner{algorithm: "HmacSM3", key: []byte(gmKey)}, nil
	}
	if strings.TrimSpace(hmacKey) == "" {
		return nil, nil
	}
	return &AuditSigner{algorithm: "HmacSHA256", key: []byte(hmacKey)}, nil
}

func (s *AuditSigner) Algorithm() string {
	if s == nil {
		return ""
	}
	return s.algorithm
}

func (s *AuditSigner) newHash() func() hash.Hash {
	if s.algorithm == "HmacSM3" {
		return objectstore.NewSM3
	}
	return sha256.New
}

// Sign returns the uppercase hexadecimal HMAC digest of payload, or
// "No HMAC_Material" when no signer is configured (matching legacy HMAC.java).
func (s *AuditSigner) Sign(payload string) string {
	if s == nil || len(s.key) == 0 {
		return "No HMAC_Material"
	}
	mac := hmac.New(s.newHash(), s.key)
	_, _ = mac.Write([]byte(payload))
	return strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
}

// Verify checks whether signature matches payload in constant time.
func (s *AuditSigner) Verify(payload, signature string) bool {
	if s == nil || len(s.key) == 0 {
		return false
	}
	expected := s.Sign(payload)
	return hmac.Equal([]byte(expected), []byte(strings.ToUpper(strings.TrimSpace(signature))))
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
		Signature string `json:"signature"`
	}
	out, _ := json.Marshal(signed{
		Timestamp: at.UTC().Format(time.RFC3339Nano),
		ProjectID: projectID,
		Actor:     actorID,
		Action:    action,
		Target:    target,
		Algorithm: s.Algorithm(),
		Signature: s.Sign(string(core)),
	})
	return string(out)
}
