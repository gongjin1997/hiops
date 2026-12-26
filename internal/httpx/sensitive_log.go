package httpx

import (
	"io"
	"regexp"
	"strings"
	"sync"
)

// DefaultSensitiveLogWords preserves the 13 default sensitive log words
// keywords loaded by legacy ops-common SensitiveLogConveterInit.init.
var DefaultSensitiveLogWords = []string{
	"seckey", "authkey", "password", "passwd", "pwd", "token", "auth",
	"authorization", "cookie", "accessKeyid", "accessKey", "secretAccessKey", "APIC_JWT",
}

// SensitiveLogRedactor masks values associated with sensitive keywords to
// "******", matching legacy SensitiveLogDataConverter behavior across JSON,
// escaped JSON, header, and key=value log lines.
type SensitiveLogRedactor struct {
	jsonPattern    *regexp.Regexp
	escapedPattern *regexp.Regexp
	kvPattern      *regexp.Regexp
}

func NewSensitiveLogRedactor(words []string) *SensitiveLogRedactor {
	if len(words) == 0 {
		words = DefaultSensitiveLogWords
	}
	escaped := make([]string, 0, len(words))
	for _, w := range words {
		if w = strings.TrimSpace(w); w != "" {
			escaped = append(escaped, regexp.QuoteMeta(w))
		}
	}
	if len(escaped) == 0 {
		return &SensitiveLogRedactor{}
	}
	alt := strings.Join(escaped, "|")
	return &SensitiveLogRedactor{
		// Escaped JSON: \"password\"\s*:\s*\"value\"
		escapedPattern: regexp.MustCompile(`(?i)(\\"(?:` + alt + `)\\"\s*:\s*\\")([^\\"]*)(\\")`),
		// JSON: "password"\s*:\s*"value"
		jsonPattern: regexp.MustCompile(`(?i)("(?:` + alt + `)"\s*:\s*")([^"]*)(")`),
		// Key-value / header: password=value or Authorization: Bearer value
		kvPattern: regexp.MustCompile(`(?i)\b((?:` + alt + `)\s*[:=]\s*)(?:"([^"]*)"|'([^']*)'|([^\s,;'"}\]]+))`),
	}
}

func (r *SensitiveLogRedactor) Redact(text string) string {
	if r == nil || text == "" {
		return text
	}
	if r.escapedPattern != nil {
		text = r.escapedPattern.ReplaceAllString(text, `${1}******${3}`)
	}
	if r.jsonPattern != nil {
		text = r.jsonPattern.ReplaceAllString(text, `${1}******${3}`)
	}
	if r.kvPattern != nil {
		text = r.kvPattern.ReplaceAllString(text, `${1}******`)
	}
	return text
}

// Process-wide live sensitive log redactor updated immediately when
// system_settings["security.sensitive_words"] changes (P4-15).
var (
	sensitiveRedactorMu      sync.RWMutex
	defaultSensitiveWords    = append([]string(nil), DefaultSensitiveLogWords...)
	defaultSensitiveRedactor = NewSensitiveLogRedactor(DefaultSensitiveLogWords)
)

// SetSensitiveLogWords updates the active process-wide sensitive log keyword list
// immediately without restart. Empty lists revert to DefaultSensitiveLogWords.
func SetSensitiveLogWords(words []string) {
	cleaned := make([]string, 0, len(words))
	seen := make(map[string]bool, len(words))
	for _, w := range words {
		w = strings.TrimSpace(w)
		if w == "" {
			continue
		}
		key := strings.ToLower(w)
		if !seen[key] {
			seen[key] = true
			cleaned = append(cleaned, w)
		}
	}
	if len(cleaned) == 0 {
		cleaned = append([]string(nil), DefaultSensitiveLogWords...)
	}
	redactor := NewSensitiveLogRedactor(cleaned)
	sensitiveRedactorMu.Lock()
	defaultSensitiveWords = cleaned
	defaultSensitiveRedactor = redactor
	sensitiveRedactorMu.Unlock()
}

// CurrentSensitiveLogWordsForTest returns a copy of the active sensitive log keywords.
func CurrentSensitiveLogWordsForTest() []string {
	sensitiveRedactorMu.RLock()
	defer sensitiveRedactorMu.RUnlock()
	return append([]string(nil), defaultSensitiveWords...)
}

func activeSensitiveRedactor() *SensitiveLogRedactor {
	sensitiveRedactorMu.RLock()
	defer sensitiveRedactorMu.RUnlock()
	return defaultSensitiveRedactor
}

func RedactSensitiveText(text string) string {
	return activeSensitiveRedactor().Redact(text)
}

type sensitiveLogWriter struct {
	mu       sync.Mutex
	dst      io.Writer
	redactor *SensitiveLogRedactor
	live     bool
}

// NewSensitiveLogWriterForTest wraps dst so every log line written through standard
// Go log.SetOutput has sensitive values replaced by "******".
func NewSensitiveLogWriterForTest(dst io.Writer, words []string) io.Writer {
	return &sensitiveLogWriter{dst: dst, redactor: NewSensitiveLogRedactor(words)}
}

// NewLiveSensitiveLogWriter wraps dst using the process-wide live redactor
// updated by SetSensitiveLogWords (used by cmd/hiops).
func NewLiveSensitiveLogWriter(dst io.Writer) io.Writer {
	return &sensitiveLogWriter{dst: dst, live: true}
}

func (w *sensitiveLogWriter) Write(p []byte) (int, error) {
	redactor := w.redactor
	if w.live {
		redactor = activeSensitiveRedactor()
	}
	redacted := redactor.Redact(string(p))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := io.WriteString(w.dst, redacted); err != nil {
		return 0, err
	}
	return len(p), nil
}
