// Package manifestdigest verifies the digests a delivery manifest declares
// for its artifacts (audit 2026-12-09, problem 15). Today the sha256 and
// md5 values are stored and never compared, so a file replaced in the kit
// directory is imported and pushed as if it were the one described.
//
// Verify runs when a manifest is imported and again when a kit is checked
// or transferred. Files are opened through os.Root, so a symbolic link
// cannot point the check at a file outside the kit.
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

// Artifact is one manifest entry.
type Artifact struct {
	Path   string // relative to the kit root
	SHA256 string // optional, lowercase or uppercase hex
	MD5    string // accepted for compatibility, never the basis of a decision
}

// Result sorts the entries of one check.
type Result struct {
	Verified   []string // sha256 declared and equal
	Undeclared []string // no sha256: report it; md5 alone does not count
	Problems   []Problem
}

// Problem is an entry that must stop the import or the transfer.
type Problem struct {
	Path   string
	Reason string
}

func (p Problem) String() string { return p.Path + "：" + p.Reason }

// OK reports whether the kit may be imported or pushed.
func (r Result) OK() bool { return len(r.Problems) == 0 }

var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Verify checks every artifact under root.
func Verify(root *os.Root, artifacts []Artifact) Result {
	var r Result
	for _, a := range artifacts {
		declared := strings.ToLower(strings.TrimSpace(a.SHA256))
		if declared == "" {
			r.Undeclared = append(r.Undeclared, a.Path)
			continue
		}
		if !hexSHA256.MatchString(declared) {
			r.Problems = append(r.Problems, Problem{a.Path, "清单里的 sha256 不是 64 位十六进制"})
			continue
		}
		actual, err := FileSHA256(root, a.Path)
		if err != nil {
			r.Problems = append(r.Problems, Problem{a.Path, err.Error()})
			continue
		}
		if actual != declared {
			r.Problems = append(r.Problems, Problem{a.Path, fmt.Sprintf("摘要不一致：清单 %s，实际 %s", declared, actual)})
			continue
		}
		r.Verified = append(r.Verified, a.Path)
	}
	return r
}

// FileSHA256 streams a file inside root through SHA-256; it never loads the
// whole file into memory.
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
