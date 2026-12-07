// Package salt holds Salt target checks and managed file verification primitives.
package salt

import (
	"path"
	"strings"
)

// ValidTargetSelector reports whether selector is a safe exact host/IP/ID token.
func ValidTargetSelector(selector string) bool {
	if selector == "" || len(selector) > 253 {
		return false
	}
	for _, r := range selector {
		if r < 0x21 || r == 0x7f {
			return false
		}
		switch r {
		case '*', '?', '[', ']', ',', '/', '\\', ';':
			return false
		}
	}
	return true
}

// ValidHashDigest reports whether digest is a valid hex MD5/SHA-256/SHA-512 hash
// (optionally prefixed with "md5="/"md5:", "sha256="/"sha256:", or "sha512="/"sha512:").
func ValidHashDigest(digest string) bool {
	s := strings.TrimSpace(digest)
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	for _, p := range []string{"md5=", "sha256=", "sha512=", "md5:", "sha256:", "sha512:"} {
		if strings.HasPrefix(lower, p) {
			s = s[len(p):]
			break
		}
	}
	if len(s) != 32 && len(s) != 64 && len(s) != 128 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// ValidManagedPath reports whether targetPath is a clean absolute path inside managedRoot.
func ValidManagedPath(managedRoot, targetPath string) bool {
	root := strings.TrimSpace(managedRoot)
	p := strings.TrimSpace(targetPath)
	if root == "" || p == "" || !strings.HasPrefix(root, "/") || !strings.HasPrefix(p, "/") {
		return false
	}
	if strings.ContainsAny(p, "\x00\r\n\\") {
		return false
	}
	cleanRoot := path.Clean(root)
	if !strings.HasSuffix(cleanRoot, "/") {
		cleanRoot += "/"
	}
	clean := path.Clean(p)
	return strings.HasPrefix(clean, cleanRoot) && clean != strings.TrimSuffix(cleanRoot, "/")
}

// NormalizeCheckStatus normalizes a host check state to one of the fixed status values.
func NormalizeCheckStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "true", "online", "accepted":
		return "ok"
	case "timeout", "offline":
		return "timeout"
	case "registered":
		return "registered"
	case "rejected":
		return "rejected"
	case "denied":
		return "denied"
	case "unaccepted":
		return "unaccepted"
	default:
		return "unregistered"
	}
}
