package agentproto

import (
	"testing"
	"time"
)

func TestSignAndVerifyScriptRegistry(t *testing.T) {
	tokenHash := TokenHashHex("node-secret-token")
	reg := &SignedScriptRegistry{
		Version:   ScriptRegistryVersion,
		NodeID:    "node-1",
		ProjectID: "main",
		Revision:  3,
		IssuedAt:  time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		Scripts: []SignedScriptEntry{
			{
				ScriptID:    "s1",
				ScriptName:  "health-check",
				Application: "main",
				ScriptType:  "shell",
				Content:     "echo ok\n",
				Parameters:  map[string]string{"TARGET": `^[a-z0-9-]+$`},
			},
		},
	}
	if err := SignScriptRegistry(reg, tokenHash); err != nil {
		t.Fatalf("sign failed: %v", err)
	}
	if reg.Signature == "" {
		t.Fatal("expected non-empty signature")
	}
	if err := VerifyScriptRegistry(reg, "node-1", tokenHash); err != nil {
		t.Fatalf("verify valid registry failed: %v", err)
	}

	// Reject wrong node ID.
	if err := VerifyScriptRegistry(reg, "node-2", tokenHash); err == nil {
		t.Fatal("expected node ID mismatch to fail")
	}
	// Reject wrong token hash.
	if err := VerifyScriptRegistry(reg, "node-1", TokenHashHex("wrong-token")); err == nil {
		t.Fatal("expected wrong token hash to fail")
	}
	// Reject missing signature.
	unsigned := *reg
	unsigned.Signature = ""
	if err := VerifyScriptRegistry(&unsigned, "node-1", tokenHash); err == nil {
		t.Fatal("expected unsigned registry to fail")
	}
	// Reject tampered script content even if digest unchanged.
	tampered := *reg
	tampered.Scripts = append([]SignedScriptEntry(nil), reg.Scripts...)
	tampered.Scripts[0].Content = "rm -rf /\n"
	if err := VerifyScriptRegistry(&tampered, "node-1", tokenHash); err == nil {
		t.Fatal("expected tampered script content to fail")
	}
	// Reject tampered parameter regex.
	tamperedParam := *reg
	tamperedParam.Scripts = append([]SignedScriptEntry(nil), reg.Scripts...)
	tamperedParam.Scripts[0].Parameters = map[string]string{"TARGET": ".*"}
	if err := VerifyScriptRegistry(&tamperedParam, "node-1", tokenHash); err == nil {
		t.Fatal("expected tampered param rule to fail")
	}
}
