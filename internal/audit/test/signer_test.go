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
	if len(sig) != 64 || strings.ToUpper(sig) != sig || !shaSigner.Verify("test-audit-message", sig) || shaSigner.Verify("tampered", sig) {
		t.Fatalf("HmacSHA256 sign/verify failed: %q", sig)
	}

	sm3Signer, err := auditpkg.ParseAuditSigner("", true, "gm-hmac-secret-key")
	if err != nil || sm3Signer.Algorithm() != "HmacSM3" {
		t.Fatalf("sm3 signer init failed: %v %v", sm3Signer, err)
	}
	sm3Sig := sm3Signer.Sign("test-audit-message")
	if len(sm3Sig) != 64 || strings.ToUpper(sm3Sig) != sm3Sig || !sm3Signer.Verify("test-audit-message", sm3Sig) || sm3Sig == sig {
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
