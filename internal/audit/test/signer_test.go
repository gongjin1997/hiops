package audit_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	auditpkg "hiops/internal/audit"
)

func TestAuditHMACSignerStandardAndGuomi(t *testing.T) {
	none, err := auditpkg.ParseAuditSigner("", false, "")
	if err != nil || none != nil {
		t.Fatalf("empty audit signer: %v %v", none, err)
	}
	if sig := none.Sign("payload"); sig != "No HMAC_Material" {
		t.Fatalf("unconfigured signature mismatch: %q", sig)
	}

	if _, err := auditpkg.ParseAuditSigner("", true, ""); err == nil {
		t.Fatal("expected fail-fast error when HIOPS_AUDIT_GM_HMAC_ENABLED=true without key")
	}

	shaSigner, err := auditpkg.ParseAuditSigner("hmac-material-secret", false, "")
	if err != nil || shaSigner.Algorithm() != "HmacSHA256" {
		t.Fatalf("sha signer init failed: %v %v", shaSigner, err)
	}
	sig := shaSigner.Sign("test-audit-message")
	if len(sig) != 64 || strings.ToUpper(sig) != sig || !verifies(shaSigner, "test-audit-message", sig) || verifies(shaSigner, "tampered", sig) {
		t.Fatalf("HmacSHA256 sign/verify failed: %q", sig)
	}

	sm3Signer, err := auditpkg.ParseAuditSigner("", true, "gm-hmac-secret-key")
	if err != nil || sm3Signer.Algorithm() != "HmacSM3" {
		t.Fatalf("sm3 signer init failed: %v %v", sm3Signer, err)
	}
	sm3Sig := sm3Signer.Sign("test-audit-message")
	if len(sm3Sig) != 64 || strings.ToUpper(sm3Sig) != sm3Sig || !verifies(sm3Signer, "test-audit-message", sm3Sig) || sm3Sig == sig {
		t.Fatalf("HmacSM3 sign/verify failed: %q", sm3Sig)
	}

	line := sm3Signer.FormatSignedAuditRecord(time.Unix(1700000000, 0), "main", "admin", "environment.create", "prod")
	var parsed map[string]string
	if err := json.Unmarshal([]byte(line), &parsed); err != nil {
		t.Fatalf("signed audit record invalid json: %v", err)
	}
	if parsed["algorithm"] != "HmacSM3" || len(parsed["signature"]) != 64 {
		t.Fatalf("unexpected signed audit record: %+v", parsed)
	}
}

func TestAuditSignerRotationVerifiesOldAndNewRecordsByKeyID(t *testing.T) {
	signerK1, err := auditpkg.ParseAuditSigner("audit-hmac-secret-k1", false, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	mkEntry := func(action string) auditpkg.UnifiedAuditEntry {
		return auditpkg.UnifiedAuditEntry{
			OccurredAt:   now,
			ActorType:    "user",
			ActorID:      "initial-admin",
			Action:       action,
			ResourceType: "keyring",
			ResourceID:   "k1",
			Outcome:      "success",
			Detail:       map[string]any{"step": action},
		}
	}

	// 1. Pre-rotation legacy record (sign_key_id="") signed with k1.
	eLegacy := mkEntry("admin.legacy")
	canonLegacy := auditpkg.CanonicalAuditPayload("platform", "", eLegacy.OccurredAt, eLegacy.ActorType, eLegacy.ActorID,
		eLegacy.Action, eLegacy.ResourceType, eLegacy.ResourceID, eLegacy.Outcome, eLegacy.SourceIP, eLegacy.RequestID, []byte(`{"step":"admin.legacy"}`))
	eLegacy.Signature = signerK1.Sign(canonLegacy)
	eLegacy.SignAlgorithm = "HmacSHA256"
	eLegacy.SignKeyID = ""

	// 2. Record signed with explicit key id k1.
	eK1 := mkEntry("admin.k1")
	canonK1 := auditpkg.CanonicalAuditPayload("platform", "", eK1.OccurredAt, eK1.ActorType, eK1.ActorID,
		eK1.Action, eK1.ResourceType, eK1.ResourceID, eK1.Outcome, eK1.SourceIP, eK1.RequestID, []byte(`{"step":"admin.k1"}`))
	eK1.Signature = signerK1.Sign(canonK1)
	eK1.SignAlgorithm = "HmacSHA256"
	eK1.SignKeyID = signerK1.ActiveKeyID()

	// 3. Rotate to k2 while retaining k1 as legacy verification key.
	spec := `{"active":"k2","legacy":"k1","keys":{"k1":"audit-hmac-secret-k1","k2":"audit-hmac-secret-k2"}}`
	signerRotated, err := auditpkg.ParseAuditSigner(spec, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if signerRotated.ActiveKeyID() != "k2" {
		t.Fatalf("expected active key id k2, got %q", signerRotated.ActiveKeyID())
	}

	// 4. New record signed with k2.
	eK2 := mkEntry("admin.k2")
	canonK2 := auditpkg.CanonicalAuditPayload("platform", "", eK2.OccurredAt, eK2.ActorType, eK2.ActorID,
		eK2.Action, eK2.ResourceType, eK2.ResourceID, eK2.Outcome, eK2.SourceIP, eK2.RequestID, []byte(`{"step":"admin.k2"}`))
	eK2.Signature = signerRotated.Sign(canonK2)
	eK2.SignAlgorithm = "HmacSHA256"
	eK2.SignKeyID = signerRotated.ActiveKeyID()

	// All three verify as "verified" under rotated keyring.
	for name, entry := range map[string]auditpkg.UnifiedAuditEntry{
		"legacy_empty_key_id": eLegacy,
		"explicit_k1":         eK1,
		"new_k2":              eK2,
	} {
		if got := auditpkg.VerifyEntryStatusWithSigner("platform", entry, signerRotated); got != auditpkg.VerifyStatusVerified {
			t.Fatalf("%s: expected verified, got %q", name, got)
		}
	}

	// Tampered record must be invalid.
	tampered := eK2
	tampered.ResourceID = "tampered"
	if got := auditpkg.VerifyEntryStatusWithSigner("platform", tampered, signerRotated); got != auditpkg.VerifyStatusInvalid {
		t.Fatalf("tampered: expected invalid, got %q", got)
	}

	// Unknown key ID must be invalid.
	unknown := eK2
	unknown.SignKeyID = "k99"
	if got := auditpkg.VerifyEntryStatusWithSigner("platform", unknown, signerRotated); got != auditpkg.VerifyStatusInvalid {
		t.Fatalf("unknown key id: expected invalid, got %q", got)
	}

	// Unkeyed SHA256 record remains unsigned.
	unsigned := eK2
	unsigned.SignAlgorithm = "SHA256"
	unsigned.SignKeyID = ""
	if got := auditpkg.VerifyEntryStatusWithSigner("platform", unsigned, signerRotated); got != auditpkg.VerifyStatusUnsigned {
		t.Fatalf("unsigned: expected unsigned, got %q", got)
	}
}

func verifies(s *auditpkg.AuditSigner, payload, signature string) bool {
	return s.VerifyWithKeyID(payload, s.Algorithm(), s.ActiveKeyID(), signature)
}
