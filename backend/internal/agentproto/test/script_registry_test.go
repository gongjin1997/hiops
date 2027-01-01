package agentproto_test

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hiops/internal/agentproto"
	"strings"
	"testing"
	"time"
)

func randomTestSigningKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, agentproto.ScriptSigningKeyBytes)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestSignAndVerifyScriptRegistry(t *testing.T) {
	keyV1 := randomTestSigningKey(t)
	keyV2 := randomTestSigningKey(t)
	revokedDigest := agentproto.ScriptContentDigest("echo revoked\n")
	reg := &agentproto.SignedScriptRegistry{
		Version:        agentproto.ScriptRegistryVersion,
		NodeID:         "node-1",
		ProjectID:      "main",
		KeyVersion:     1,
		Revision:       3,
		IssuedAt:       time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		RevokedDigests: []string{revokedDigest},
		Scripts: []agentproto.SignedScriptEntry{
			{
				ScriptRevision: 1, ScriptID: "s1",
				ScriptName: "health-check",
				ScriptType: "shell",
				Digest:     agentproto.ScriptContentDigest("echo ok\n"), SizeBytes: int64(len("echo ok\n")),
				Parameters: map[string]string{"TARGET": `^[a-z0-9-]+$`},
			},
		},
	}
	if err := agentproto.SignScriptRegistry(reg, keyV1); err != nil {
		t.Fatalf("sign failed: %v", err)
	}
	if reg.Signature == "" {
		t.Fatal("expected non-empty signature")
	}
	if err := agentproto.VerifyScriptRegistry(reg, "node-1", keyV1, 1); err != nil {
		t.Fatalf("verify valid registry failed: %v", err)
	}

	for _, invalid := range []agentproto.SignedScriptEntry{reg.Scripts[0], {ScriptID: "other", ScriptRevision: 0, ScriptType: "shell", SizeBytes: reg.Scripts[0].SizeBytes, Digest: reg.Scripts[0].Digest}} {
		duplicate := *reg
		duplicate.Scripts = []agentproto.SignedScriptEntry{reg.Scripts[0], invalid}
		if err := agentproto.SignScriptRegistry(&duplicate, keyV1); err == nil && agentproto.VerifyScriptRegistry(&duplicate, "node-1", keyV1, 1) == nil {
			t.Fatal("accepted duplicate registration or invalid revision")
		}
	}

	// Reject wrong node ID.
	if err := agentproto.VerifyScriptRegistry(reg, "node-2", keyV1, 1); err == nil {
		t.Fatal("expected node ID mismatch to fail")
	}
	// Reject wrong signing key.
	if err := agentproto.VerifyScriptRegistry(reg, "node-1", keyV2, 1); err == nil {
		t.Fatal("expected wrong signing key to fail")
	}
	// Reject bundle whose KeyVersion is older than node's rotated key version.
	if err := agentproto.VerifyScriptRegistry(reg, "node-1", keyV1, 2); err == nil {
		t.Fatal("expected stale key version to fail")
	}
	// Reject legacy v1 bundle format.
	v1Bundle := *reg
	v1Bundle.Version = "1"
	if err := agentproto.VerifyScriptRegistry(&v1Bundle, "node-1", keyV1, 1); err == nil {
		t.Fatal("expected legacy v1 bundle to be rejected")
	}
	// Reject bundle forged from database nodes.token_hash (legacy derivation or raw token_hash bytes).
	tokenHash := fmt.Sprintf("%x", sha256.Sum256([]byte("node-secret-token")))
	legacyMac := hmac.New(sha256.New, []byte("hiops-script-registry-v1"))
	_, _ = legacyMac.Write([]byte(tokenHash))
	legacyDerivedKey := legacyMac.Sum(nil)
	forgedFromTokenHash := *reg
	if err := agentproto.SignScriptRegistry(&forgedFromTokenHash, legacyDerivedKey); err != nil {
		t.Fatal(err)
	}
	if err := agentproto.VerifyScriptRegistry(&forgedFromTokenHash, "node-1", keyV1, 1); err == nil {
		t.Fatal("expected bundle forged from node_agents.token_hash derivation to fail")
	}
	rawTokenHashBytes, _ := hex.DecodeString(tokenHash)
	forgedFromRawHash := *reg
	if err := agentproto.SignScriptRegistry(&forgedFromRawHash, rawTokenHashBytes); err != nil {
		t.Fatal(err)
	}
	if err := agentproto.VerifyScriptRegistry(&forgedFromRawHash, "node-1", keyV1, 1); err == nil {
		t.Fatal("expected bundle forged from raw token_hash bytes to fail")
	}

	// Reject missing signature.
	unsigned := *reg
	unsigned.Signature = ""
	if err := agentproto.VerifyScriptRegistry(&unsigned, "node-1", keyV1, 1); err == nil {
		t.Fatal("expected unsigned registry to fail")
	}
	// Reject a modified length even with an unchanged digest.
	tampered := *reg
	tampered.Scripts = append([]agentproto.SignedScriptEntry(nil), reg.Scripts...)
	tampered.Scripts[0].SizeBytes++
	if err := agentproto.VerifyScriptRegistry(&tampered, "node-1", keyV1, 1); err == nil {
		t.Fatal("expected tampered script content to fail")
	}
	// Reject tampered parameter regex.
	tamperedParam := *reg
	tamperedParam.Scripts = append([]agentproto.SignedScriptEntry(nil), reg.Scripts...)
	tamperedParam.Scripts[0].Parameters = map[string]string{"TARGET": ".*"}
	if err := agentproto.VerifyScriptRegistry(&tamperedParam, "node-1", keyV1, 1); err == nil {
		t.Fatal("expected tampered param rule to fail")
	}
	// Reject stripped RevokedDigests.
	tamperedRevoked := *reg
	tamperedRevoked.RevokedDigests = nil
	if err := agentproto.VerifyScriptRegistry(&tamperedRevoked, "node-1", keyV1, 1); err == nil {
		t.Fatal("expected stripped revokedDigests to fail")
	}
}

func TestVerifyScriptKeyProvisionAndRotationChain(t *testing.T) {
	keyV1 := randomTestSigningKey(t)
	keyV2 := randomTestSigningKey(t)
	rogueKey := randomTestSigningKey(t)

	// Initial provision (currentVersion == 0) does not require PrevKeySignature.
	p1 := &agentproto.ScriptSigningKeyProvision{
		NodeID:     "node-1",
		KeyVersion: 1,
		KeyHex:     hex.EncodeToString(keyV1),
		IssuedAt:   time.Now().UTC(),
	}
	got1, err := agentproto.VerifyScriptKeyProvision(p1, "node-1", nil, 0)
	if err != nil || hex.EncodeToString(got1) != p1.KeyHex {
		t.Fatalf("initial provision failed: %v", err)
	}

	// Valid rotation from v1 -> v2 signed by v1.
	sig, err := agentproto.SignScriptKeyRotation("node-1", 2, keyV2, keyV1)
	if err != nil {
		t.Fatal(err)
	}
	p2 := &agentproto.ScriptSigningKeyProvision{
		NodeID:           "node-1",
		KeyVersion:       2,
		KeyHex:           hex.EncodeToString(keyV2),
		IssuedAt:         time.Now().UTC(),
		PrevKeySignature: sig,
	}
	got2, err := agentproto.VerifyScriptKeyProvision(p2, "node-1", keyV1, 1)
	if err != nil || hex.EncodeToString(got2) != p2.KeyHex {
		t.Fatalf("valid key rotation failed: %v", err)
	}

	// Rotation signed with wrong previous key (e.g. attacker without v1) must be rejected.
	badSig, _ := agentproto.SignScriptKeyRotation("node-1", 2, rogueKey, rogueKey)
	rogue := &agentproto.ScriptSigningKeyProvision{
		NodeID:           "node-1",
		KeyVersion:       2,
		KeyHex:           hex.EncodeToString(rogueKey),
		IssuedAt:         time.Now().UTC(),
		PrevKeySignature: badSig,
	}
	if _, err := agentproto.VerifyScriptKeyProvision(rogue, "node-1", keyV1, 1); err == nil {
		t.Fatal("expected unauthenticated key rotation to be rejected")
	}

	// Downgrade or replay of version 1 must be rejected once node is at version 2.
	if _, err := agentproto.VerifyScriptKeyProvision(p1, "node-1", keyV2, 2); err == nil {
		t.Fatal("expected key version downgrade to be rejected")
	}
}

func TestScriptRegistryVerifyWordingUsesRegistration(t *testing.T) {
	key := randomTestSigningKey(t)
	body := "echo registered-ok\n"
	digest := agentproto.ScriptContentDigest(body)

	// 1. Entry conflicting with RevokedDigests must still be rejected with registration wording (no "批准").
	conflict := &agentproto.SignedScriptRegistry{
		Version:        agentproto.ScriptRegistryVersion,
		NodeID:         "node-wording-1",
		ProjectID:      "main",
		KeyVersion:     1,
		Revision:       4,
		IssuedAt:       time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC),
		RevokedDigests: []string{digest},
		Scripts: []agentproto.SignedScriptEntry{{
			ScriptRevision: 1, ScriptID: "s-conflict",
			ScriptName: "conflict-demo",
			ScriptType: "shell",
			Digest:     digest,
			SizeBytes:  int64(len(body)),
		}},
	}
	if err := agentproto.SignScriptRegistry(conflict, key); err != nil {
		t.Fatalf("sign conflict bundle: %v", err)
	}
	err := agentproto.VerifyScriptRegistry(conflict, "node-wording-1", key, 1)
	if err == nil || !strings.Contains(err.Error(), "已登记条目与已撤销摘要冲突") || strings.Contains(err.Error(), "批准") {
		t.Fatalf("expected registration conflict wording without 批准, got err=%v", err)
	}

	// 2. Even a correctly signed directory must not point at an invalid file.
	mismatch := &agentproto.SignedScriptRegistry{
		Version:    agentproto.ScriptRegistryVersion,
		NodeID:     "node-wording-1",
		ProjectID:  "main",
		KeyVersion: 1,
		Revision:   5,
		IssuedAt:   time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC),
		Scripts: []agentproto.SignedScriptEntry{{
			ScriptRevision: 1, ScriptID: "s-mismatch",
			ScriptName: "mismatch-demo",
			ScriptType: "shell",
			Digest:     strings.Repeat("a", 63),
			SizeBytes:  int64(len(body)),
		}},
	}
	payload, err := json.Marshal(mismatch)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("hiops-script-registry-v3\n"))
	_, _ = mac.Write(payload)
	mismatch.Signature = hex.EncodeToString(mac.Sum(nil))
	err = agentproto.VerifyScriptRegistry(mismatch, "node-wording-1", key, 1)
	if err == nil || !strings.Contains(err.Error(), "文件摘要或字节数无效") || strings.Contains(err.Error(), "批准") {
		t.Fatalf("expected registration digest mismatch wording without 批准, got err=%v", err)
	}
}

func TestScriptParamContract(t *testing.T) {
	for _, key := range []string{"LANG", "LD_LIBRARY_PATH", "PYTHONPATH", "1name", "two words", strings.Repeat("k", 65)} {
		if _, err := agentproto.CompileScriptParamRule(key, ".*"); err == nil {
			t.Errorf("invalid key %q", key)
		}
	}
	for _, expr := range []string{"", "(", strings.Repeat("x", 257)} {
		if _, err := agentproto.CompileScriptParamRule("ARG", expr); err == nil {
			t.Error("invalid expression")
		}
	}
	rule, err := agentproto.CompileScriptParamRule(strings.Repeat("n", 64), "on|off")
	if err != nil || !rule.MatchString("off") || rule.MatchString("onward") || rule.MatchString("noff") {
		t.Fatal("script rule must match the complete value")
	}
	full := strings.Repeat("中", 682) + "ab"
	if !agentproto.ValidScriptParamValue(full) || agentproto.ValidScriptParamValue(full+"c") || agentproto.ValidScriptParamValue("a\x00b") {
		t.Fatal("expected 2048 bytes without NUL")
	}
}

func TestCanonicalFileDigest(t *testing.T) {
	v := agentproto.ScriptContentDigest("sample")
	if !agentproto.ValidSHA256(v) {
		t.Fatal("rejected generated digest")
	}
	for _, invalid := range []string{"", v[:63], v + "0", strings.ToUpper(v), v[:63] + "g", v[:63] + "/", v[:61] + "中"} {
		if agentproto.ValidSHA256(invalid) {
			t.Errorf("accepted %q", invalid)
		}
	}
}
