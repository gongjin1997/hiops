package objectstore

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestSM4OfficialVectors(t *testing.T) {
	// GB/T 32907-2016 Appendix A.1 & A.2
	key, _ := hex.DecodeString("0123456789abcdeffedcba9876543210")
	plain, _ := hex.DecodeString("0123456789abcdeffedcba9876543210")
	wantOnce := "681edf34d206965e86b3e94f536e4246"
	wantMillion := "595298c7c6fd271f0402f804c33d3f66"

	block, err := NewSM4Cipher(key)
	if err != nil {
		t.Fatal(err)
	}
	if block.BlockSize() != 16 {
		t.Fatalf("block size %d", block.BlockSize())
	}
	out := make([]byte, 16)
	block.Encrypt(out, plain)
	if got := hex.EncodeToString(out); got != wantOnce {
		t.Fatalf("SM4 1-round mismatch: got %s want %s", got, wantOnce)
	}
	dec := make([]byte, 16)
	block.Decrypt(dec, out)
	if hex.EncodeToString(dec) != hex.EncodeToString(plain) {
		t.Fatalf("SM4 decrypt mismatch: got %x", dec)
	}

	buf := append([]byte(nil), plain...)
	for i := 0; i < 1000000; i++ {
		block.Encrypt(buf, buf)
	}
	if got := hex.EncodeToString(buf); got != wantMillion {
		t.Fatalf("SM4 1,000,000-round mismatch: got %s want %s", got, wantMillion)
	}
}

func TestSM4GCMAndChooseEncryptorAndFailClosed(t *testing.T) {
	aesKey := []byte("0123456789abcdef0123456789abcdef")
	sm4Key, err := ParseSM4WorkKey("0123456789abcdeffedcba9876543210")
	if err != nil || len(sm4Key) != 16 {
		t.Fatalf("ParseSM4WorkKey hex: %v len=%d", err, len(sm4Key))
	}
	rawSM4, err := ParseSM4WorkKey("16-byte-sm4-key!")
	if err != nil || len(rawSM4) != 16 {
		t.Fatalf("ParseSM4WorkKey raw: %v len=%d", err, len(rawSM4))
	}
	if _, err := ParseSM4WorkKey("bad-secret-value-short"); err == nil || strings.Contains(err.Error(), "bad-secret-value-short") {
		t.Fatalf("expected invalid SM4 key error without echoing secret: %v", err)
	}

	cipherSM4, err := ChooseEncryptValue("hiops-secret-42", aesKey, sm4Key, true)
	if err != nil || !strings.HasPrefix(cipherSM4, SM4ValuePrefix) {
		t.Fatalf("SM4GCM encrypt failed: %q %v", cipherSM4, err)
	}
	// Legacy DecryptValue (AES-only) MUST fail closed instead of returning SM4GCM ciphertext as plaintext!
	if plain, err := DecryptValue(cipherSM4, aesKey); !errors.Is(err, ErrSM4KeyUnavailable) || plain != "" {
		t.Fatalf("DecryptValue must reject SM4GCM without SM4 key: plain=%q err=%v", plain, err)
	}
	// ChooseDecryptValue decrypts both SM4GCM and AESGCM cleanly
	gotSM4, err := ChooseDecryptValue(cipherSM4, aesKey, sm4Key)
	if err != nil || gotSM4 != "hiops-secret-42" {
		t.Fatalf("ChooseDecryptValue SM4: %q %v", gotSM4, err)
	}
	if _, err := ChooseDecryptValue(cipherSM4, aesKey, rawSM4); err == nil {
		t.Fatal("expected wrong SM4 key to fail GCM authentication")
	}
	cipherAES, err := ChooseEncryptValue("hiops-secret-aes", aesKey, sm4Key, false)
	if err != nil || !strings.HasPrefix(cipherAES, AESValuePrefix) {
		t.Fatalf("AESGCM encrypt failed: %q %v", cipherAES, err)
	}
	gotAES, err := ChooseDecryptValue(cipherAES, aesKey, sm4Key)
	if err != nil || gotAES != "hiops-secret-aes" {
		t.Fatalf("ChooseDecryptValue AES: %q %v", gotAES, err)
	}
}

func TestValidateCredentialKeyAndOptionalStore(t *testing.T) {
	if err := ValidateCredentialKey(""); err != nil {
		t.Fatalf("empty key should be allowed: %v", err)
	}
	if err := ValidateCredentialKey(strings.Repeat("ab", 32)); err != nil {
		t.Fatalf("valid 64-hex key rejected: %v", err)
	}
	bad := "not-a-valid-hex-secret-key"
	if err := ValidateCredentialKey(bad); err == nil || strings.Contains(err.Error(), bad) {
		t.Fatalf("bad credential key error invalid: %v", err)
	}

	if err := (ObjectStore{}).ValidateOptional("object_storage"); err != nil {
		t.Fatalf("empty object store should be allowed: %v", err)
	}
	partial := ObjectStore{Endpoint: "https://storage.example.test", AccessKey: "ak-secret"}
	if err := partial.ValidateOptional("object_storage"); err == nil || strings.Contains(err.Error(), "ak-secret") {
		t.Fatalf("partial object store must fail without echoing AK: %v", err)
	}
	valid := ObjectStore{Endpoint: "https://storage.example.test", DefaultBucket: "bucket-1", AccessKey: "ak", SecretKey: "sk"}
	if err := valid.ValidateOptional("object_storage"); err != nil {
		t.Fatalf("valid object store rejected: %v", err)
	}
}
