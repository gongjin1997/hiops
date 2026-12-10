package manifestdigest_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/delivery/manifestdigest"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestVerifyMatchesTamperMD5AndSymlinkEscape(t *testing.T) {
	kit := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(kit, "ok.json"), []byte(`{"steps":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kit, "tampered.json"), []byte(`{"steps":["evil"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kit, "md5only.bin"), []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("secret-outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretPath, filepath.Join(kit, "escape.txt")); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(kit)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	res := manifestdigest.Verify(root, []manifestdigest.Artifact{
		{Path: "ok.json", SHA256: strings.ToUpper(sha256Hex(`{"steps":[]}`))},
		{Path: "tampered.json", SHA256: sha256Hex(`{"steps":[]}`)},
		{Path: "md5only.bin", MD5: "d41d8cd98f00b204e9800998ecf8427e"},
		{Path: "escape.txt", SHA256: sha256Hex("secret-outside")},
		{Path: "badhex.json", SHA256: "not-a-sha256"},
	})
	if res.OK() {
		t.Fatalf("expected verification problems, got OK: %+v", res)
	}
	if len(res.Verified) != 1 || res.Verified[0] != "ok.json" {
		t.Fatalf("expected only ok.json verified, got %+v", res.Verified)
	}
	if len(res.Undeclared) != 1 || res.Undeclared[0] != "md5only.bin" {
		t.Fatalf("expected md5only.bin treated as undeclared (not verified), got %+v", res.Undeclared)
	}
	if len(res.Problems) != 3 {
		t.Fatalf("expected 3 problems (tampered, escape symlink, bad hex), got %+v", res.Problems)
	}
	if !strings.Contains(res.Problems[0].String(), "tampered.json") || !strings.Contains(res.Problems[0].String(), "摘要不一致") {
		t.Fatalf("expected mismatch problem naming tampered.json, got %q", res.Problems[0].String())
	}
	if res.Problems[1].Path != "escape.txt" {
		t.Fatalf("expected symlink escape rejected for escape.txt, got %+v", res.Problems[1])
	}
}

func TestVerifyReader(t *testing.T) {
	good := sha256Hex("hello-artifact")
	if err := manifestdigest.VerifyReader(strings.NewReader("hello-artifact"), "pkg/a.tar", good); err != nil {
		t.Fatalf("expected VerifyReader success, got %v", err)
	}
	err := manifestdigest.VerifyReader(strings.NewReader("tampered"), "pkg/a.tar", good)
	if err == nil || !strings.Contains(err.Error(), "pkg/a.tar") || !strings.Contains(err.Error(), "摘要不一致") {
		t.Fatalf("expected VerifyReader mismatch naming pkg/a.tar, got %v", err)
	}
}
