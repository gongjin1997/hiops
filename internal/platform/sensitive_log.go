package platform

import (
	"io"
	"regexp"
	"strings"
	"sync"
)

// DefaultSensitiveLogWords preserves the 13 shipped roma.ops.sensitivewords
// keywords loaded by legacy ops-common SensitiveLogConveterInit.init.
var DefaultSensitiveLogWords = []string{
	"seckey", "authkey", "password", "passwd", "pwd", "token", "auth",
	"authorization", "cookie", "accessKeyid", "accessKey", "secretAccessKey", "APIC_JWT",
}

// ParseSensitiveLogWords parses a comma-separated sensitive keyword list,
// falling back to DefaultSensitiveLogWords when empty.
func ParseSensitiveLogWords(raw string) []string {
	parts := strings.Split(raw, ",")
	words := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			words = append(words, v)
		}
	}
	if len(words) == 0 {
		return append([]string(nil), DefaultSensitiveLogWords...)
	}
	return words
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

// RedactSensitiveText redacts using the default 13 shipped keywords.
var defaultSensitiveRedactor = NewSensitiveLogRedactor(DefaultSensitiveLogWords)

func RedactSensitiveText(text string) string {
	return defaultSensitiveRedactor.Redact(text)
}

type sensitiveLogWriter struct {
	mu       sync.Mutex
	dst      io.Writer
	redactor *SensitiveLogRedactor
}

// NewSensitiveLogWriter wraps dst so every log line written through standard
// Go log.SetOutput has sensitive values replaced by "******".
func NewSensitiveLogWriter(dst io.Writer, words []string) io.Writer {
	return &sensitiveLogWriter{dst: dst, redactor: NewSensitiveLogRedactor(words)}
}

func (w *sensitiveLogWriter) Write(p []byte) (int, error) {
	redacted := w.redactor.Redact(string(p))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := io.WriteString(w.dst, redacted); err != nil {
		return 0, err
	}
	return len(p), nil
}
