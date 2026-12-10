package salt

import (
	"strings"
	"sync"
)

// DefaultSaltErrorKeywords preserves the 9 shipped basicom.api.salt.errors
// error phrases loaded by legacy ops-foundation SaltErrorsSetting.init.
var DefaultSaltErrorKeywords = []string{
	"command not found",
	"salt api status is error",
	"error:",
	"no such file or directory",
	"not a directory",
	"error is not recoverable",
	"unexpected end of file",
	"cannot",
	"permission denied",
}

var saltErrorMu struct {
	sync.RWMutex
	keywords []string
}

func init() {
	saltErrorMu.keywords = append([]string(nil), DefaultSaltErrorKeywords...)
}

// ConfigureSaltErrorKeywords overrides the active Salt error keywords when raw
// is non-empty (comma-separated, trimmed, lowercased), or resets to defaults
// when raw is empty.
func ConfigureSaltErrorKeywords(raw string) {
	parts := strings.Split(raw, ",")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		v := strings.ToLower(strings.TrimSpace(p))
		if v != "" {
			cleaned = append(cleaned, v)
		}
	}
	saltErrorMu.Lock()
	defer saltErrorMu.Unlock()
	if len(cleaned) == 0 {
		saltErrorMu.keywords = append([]string(nil), DefaultSaltErrorKeywords...)
		return
	}
	saltErrorMu.keywords = cleaned
}

// CurrentSaltErrorKeywords returns a copy of the active Salt error keywords.
func CurrentSaltErrorKeywords() []string {
	saltErrorMu.RLock()
	defer saltErrorMu.RUnlock()
	return append([]string(nil), saltErrorMu.keywords...)
}

// HasSaltErrorKeyword reports whether text contains any configured Salt error
// phrase (case-insensitive), matching legacy SaltErrorsSetting.hasErrorKeyword.
func HasSaltErrorKeyword(text string) bool {
	lower := strings.ToLower(text)
	saltErrorMu.RLock()
	defer saltErrorMu.RUnlock()
	for _, kw := range saltErrorMu.keywords {
		if kw != "" && strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}
