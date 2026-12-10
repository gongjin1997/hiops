// Package manifestdigest verifies the SHA-256 digests declared in a platform
// delivery manifest against the actual artifact files (方案 5.8).
//
// Files under a local kit directory are always opened through os.Root so
// symbolic links cannot escape the mounted kit root. MD5 values are accepted
// only for metadata compatibility and never count as digest verification.
package manifestdigest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// Artifact describes one manifest entry to verify.
type Artifact struct {
	Path   string // relative path inside the kit root or object store
	SHA256 string // optional; 64-char hex (case-insensitive)
	MD5    string // compatibility metadata only, never treated as verified
}

// Result partitions manifest entries into verified, undeclared, and failed items.
type Result struct {
	Verified   []string
	Undeclared []string
	Problems   []Problem
}

// Problem describes one artifact whose digest check failed.
type Problem struct {
	Path   string
	Reason string
}

func (p Problem) String() string { return p.Path + "：" + p.Reason }

// OK reports whether all artifacts declaring sha256 passed verification.
func (r Result) OK() bool { return len(r.Problems) == 0 }

var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidateDeclaredSHA256 normalizes and validates an optional manifest sha256.
// An empty input returns "", nil.
func ValidateDeclaredSHA256(raw string) (string, error) {
	declared := strings.ToLower(strings.TrimSpace(raw))
	if declared == "" {
		return "", nil
	}
	if !hexSHA256.MatchString(declared) {
		return "", errors.New("清单里的 sha256 不是 64 位十六进制")
	}
	return declared, nil
}

// Verify checks every artifact declaring sha256 inside root using os.Root.
func Verify(root *os.Root, artifacts []Artifact) Result {
	var r Result
	for _, a := range artifacts {
		declared, err := ValidateDeclaredSHA256(a.SHA256)
		if err != nil {
			r.Problems = append(r.Problems, Problem{Path: a.Path, Reason: err.Error()})
			continue
		}
		if declared == "" {
			r.Undeclared = append(r.Undeclared, a.Path)
			continue
		}
		actual, err := FileSHA256(root, a.Path)
		if err != nil {
			r.Problems = append(r.Problems, Problem{Path: a.Path, Reason: err.Error()})
			continue
		}
		if actual != declared {
			r.Problems = append(r.Problems, Problem{
				Path:   a.Path,
				Reason: fmt.Sprintf("摘要不一致：清单 %s，实际 %s", declared, actual),
			})
			continue
		}
		r.Verified = append(r.Verified, a.Path)
	}
	return r
}

// VerifyReader streams r through SHA-256 and compares it against declaredSHA256.
// Used for object-store artifact sources where os.Root does not apply.
func VerifyReader(r io.Reader, artifactPath, declaredSHA256 string) error {
	declared, err := ValidateDeclaredSHA256(declaredSHA256)
	if err != nil {
		return fmt.Errorf("%s：%w", artifactPath, err)
	}
	if declared == "" {
		return nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return fmt.Errorf("%s：读取制品内容失败：%w", artifactPath, err)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != declared {
		return fmt.Errorf("%s：摘要不一致：清单 %s，实际 %s", artifactPath, declared, actual)
	}
	return nil
}

// FileSHA256 streams a regular file inside root through SHA-256 without loading
// it into memory.
func FileSHA256(root *os.Root, name string) (string, error) {
	f, err := root.Open(name)
	if err != nil {
		return "", fmt.Errorf("无法打开制品：%w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("制品不是普通文件")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
