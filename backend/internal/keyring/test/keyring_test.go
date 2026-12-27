package keyring_test

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"hiops/internal/keyring"
)

func TestKeyringSealOpenDualKeyAndLegacyCompatibility(t *testing.T) {
	k1 := strings.Repeat("11", 32)
	k2 := strings.Repeat("22", 32)
	owner := "ops_obsconfig_t/row-1/secretAccesskey"

	// 1. Single-key spec seals with hk1 header (k1) and opens cleanly.
	sealedK1, err := keyring.SealCredential(k1, owner, "top-secret-v1")
	if err != nil {
		t.Fatalf("SealCredential k1: %v", err)
	}
	if id, _, ok := keyring.SplitHeader(sealedK1); !ok || id != keyring.DefaultKeyID {
		t.Fatalf("expected hk1 header with id %q, got ok=%v id=%q", keyring.DefaultKeyID, ok, id)
	}
	if got, err := keyring.OpenCredential(k1, owner, sealedK1); err != nil || got != "top-secret-v1" {
		t.Fatalf("OpenCredential k1 = %q, %v", got, err)
	}

	// 2. Legacy headerless ciphertext (with owner AAD, pre-P4-18 format) opens cleanly.
	rawK1, _ := hex.DecodeString(k1)
	block, _ := aes.NewCipher(rawK1)
	gcmRand, _ := cipher.NewGCMWithRandomNonce(block)
	legacyWithAAD := gcmRand.Seal(nil, nil, []byte("legacy-aad-secret"), []byte(owner))
	if _, _, ok := keyring.SplitHeader(legacyWithAAD); ok {
		t.Fatal("legacy ciphertext should not carry hk1 header")
	}

	// 3. Legacy IAM headerless ciphertext (manual 12-byte nonce, nil AAD, pre-P4-18 IAM format).
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		t.Fatal(err)
	}
	legacyNoAAD := gcm.Seal(nonce, nonce, []byte("legacy-iam-totp-secret"), nil)

	// 4. Dual-key keyring (active=k2, legacy=k1) opens k1-envelope, legacy-AAD, legacy-NoAAD, and seals new values with k2.
	dualSpec, err := keyring.EncodeSpec("k2", map[string]string{"k1": k1, "k2": k2}, "k1")
	if err != nil {
		t.Fatalf("EncodeSpec: %v", err)
	}
	if got, err := keyring.OpenCredential(dualSpec, owner, sealedK1); err != nil || got != "top-secret-v1" {
		t.Fatalf("dual open k1 envelope: %q, %v", got, err)
	}
	if got, err := keyring.OpenCredential(dualSpec, owner, legacyWithAAD); err != nil || got != "legacy-aad-secret" {
		t.Fatalf("dual open legacy AAD: %q, %v", got, err)
	}
	if got, err := keyring.OpenBytesWithLegacyNoAAD(dualSpec, "iam-mfa-totp:u1", legacyNoAAD); err != nil || string(got) != "legacy-iam-totp-secret" {
		t.Fatalf("dual open legacy no-AAD: %q, %v", got, err)
	}
	// Strict OpenBytes must reject legacy no-AAD values.
	if _, err := keyring.OpenBytes(dualSpec, "iam-mfa-totp:u1", legacyNoAAD); err == nil {
		t.Fatal("strict OpenBytes should reject no-AAD ciphertext")
	}

	sealedK2, err := keyring.SealCredential(dualSpec, owner, "top-secret-v2")
	if err != nil {
		t.Fatalf("SealCredential k2: %v", err)
	}
	if !bytes.HasPrefix(sealedK2, keyring.Header("k2")) {
		t.Fatalf("expected k2 header prefix")
	}
	if got, err := keyring.OpenCredential(dualSpec, owner, sealedK2); err != nil || got != "top-secret-v2" {
		t.Fatalf("dual open k2: %q, %v", got, err)
	}

	// 5. Moving ciphertext to another owner MUST fail.
	if _, err := keyring.OpenCredential(dualSpec, "ops_obsconfig_t/other-row/secretAccesskey", sealedK2); err == nil {
		t.Fatal("expected wrong owner AAD to fail")
	}

	// 6. After dropping k1 from keyring, k2 opens while k1 fails with ErrUnknownKey.
	krOnlyK2, err := keyring.New("k2", map[string]string{"k2": k2}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := krOnlyK2.Open(owner, sealedK2); err != nil || string(got) != "top-secret-v2" {
		t.Fatalf("k2-only open k2 failed: %q, %v", got, err)
	}
	if _, err := krOnlyK2.Open(owner, sealedK1); !errors.Is(err, keyring.ErrUnknownKey) {
		t.Fatalf("expected ErrUnknownKey for dropped k1, got %v", err)
	}
}

func TestKeyringValidationNeverEchoesSecretMaterial(t *testing.T) {
	if _, err := keyring.ParseSpec(""); !errors.Is(err, keyring.ErrNoKey) {
		t.Fatalf("expected ErrNoKey, got %v", err)
	}
	badSecret := "super-secret-invalid-material-xyz"
	_, err := keyring.ParseSpec(badSecret)
	if err == nil {
		t.Fatal("expected error for invalid key")
	}
	if strings.Contains(err.Error(), badSecret) {
		t.Fatalf("error leaked secret material: %v", err)
	}
	if err := keyring.ValidateRequiredCredentialKey(""); !errors.Is(err, keyring.ErrNoKey) {
		t.Fatalf("ValidateRequiredCredentialKey empty: %v", err)
	}
}

func TestRejectedCredentialKeyIsNotEchoed(t *testing.T) {
	for _, key := range []string{"", " ", strings.Repeat("ab", 32)} {
		if err := keyring.ValidateCredentialKey(key); err != nil {
			t.Errorf("%q: %v", key, err)
		}
	}
	for _, key := range []string{"SECRET-CANARY", strings.Repeat("ab", 31), `{"keys":"SECRET-CANARY"}`} {
		err := keyring.ValidateCredentialKey(key)
		if err == nil || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "CANARY") {
			t.Errorf("%q: %v", key, err)
		}
	}
}
