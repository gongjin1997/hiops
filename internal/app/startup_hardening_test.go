package app

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
)

func TestSensitiveLogRedactorAndGlobalWriter(t *testing.T) {
	var buf bytes.Buffer
	w := httpx.NewSensitiveLogWriter(&buf, httpx.ParseSensitiveLogWords(""))
	logger := log.New(w, "", 0)
	logger.Printf(`auth failed password=super-secret-1 token="tok-2" {"accessKey":"AK-3","secretAccessKey":"SK-4","APIC_JWT":"jwt-5"} \"seckey\":\"sec-6\" Authorization: Bearer-7 cookie=sid-8 normal=visible-ok`)

	got := buf.String()
	for _, secret := range []string{"super-secret-1", "tok-2", "AK-3", "SK-4", "jwt-5", "sec-6", "Bearer-7", "sid-8"} {
		if strings.Contains(got, secret) {
			t.Fatalf("sensitive value %q leaked into log output: %s", secret, got)
		}
	}
	if !strings.Contains(got, "normal=visible-ok") || !strings.Contains(got, "******") {
		t.Fatalf("redacted output unexpected: %s", got)
	}

	custom := httpx.NewSensitiveLogRedactor(httpx.ParseSensitiveLogWords("myCustomKey, anotherSecret"))
	out := custom.Redact(`{"myCustomKey":"hidden-val","password":"not-in-custom-list"}`)
	if strings.Contains(out, "hidden-val") || !strings.Contains(out, "not-in-custom-list") {
		t.Fatalf("custom sensitive words mismatch: %s", out)
	}
}

func TestAuditHMACSignerStandardAndGuomi(t *testing.T) {
	// Unconfigured returns "No HMAC_Material" matching legacy HMAC.java
	none, err := auditpkg.ParseAuditSigner("", false, "")
	if err != nil || none != nil {
		t.Fatalf("empty audit signer: %v %v", none, err)
	}
	if sig := none.Sign("payload"); sig != "No HMAC_Material" {
		t.Fatalf("unconfigured signature mismatch: %q", sig)
	}

	// Guomi enabled without key MUST fail fast (matching GMHMACAutoConfiguration.java)
	if _, err := auditpkg.ParseAuditSigner("", true, ""); err == nil {
		t.Fatal("expected fail-fast error when HIOPS_AUDIT_GM_HMAC_ENABLED=true without key")
	}

	// Standard HmacSHA256
	shaSigner, err := auditpkg.ParseAuditSigner("hmac-material-secret", false, "")
	if err != nil || shaSigner.Algorithm() != "HmacSHA256" {
		t.Fatalf("sha signer init failed: %v %v", shaSigner, err)
	}
	sig := shaSigner.Sign("test-audit-message")
	if len(sig) != 64 || strings.ToUpper(sig) != sig || !shaSigner.Verify("test-audit-message", sig) || shaSigner.Verify("tampered", sig) {
		t.Fatalf("HmacSHA256 sign/verify failed: %q", sig)
	}

	// Guomi HmacSM3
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
