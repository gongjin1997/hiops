package checker

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Rule struct {
	ID     int
	Kind   string // "s" (substring) or "w" (whole word)
	Regexp *regexp.Regexp
}

type Hit struct {
	File   string
	Line   int
	RuleID int
	Count  int
}

var hexLiteralRE = regexp.MustCompile(`^0[xX][0-9a-fA-F]+$`)

func LoadRules(filePath string) ([]Rule, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read rules %s: %w", filePath, err)
	}
	return ParseRules(data)
}

func ParseRules(data []byte) ([]Rule, error) {
	var rules []Rule
	scanner := bufio.NewScanner(bytes.NewReader(data))
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("rules line %d: expected '<kind> <base64>'", lineNo)
		}
		kind, encoded := fields[0], fields[1]
		if kind != "s" && kind != "w" {
			return nil, fmt.Errorf("rules line %d: unsupported kind", lineNo)
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("rules line %d: invalid base64: %w", lineNo, err)
		}
		pat := string(raw)
		if pat == "" {
			return nil, fmt.Errorf("rules line %d: empty pattern", lineNo)
		}
		var expr string
		if kind == "s" {
			expr = "(?i)" + pat
		} else {
			expr = "(?i)^(?:" + pat + ")$"
		}
		rx, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("rules line %d: invalid regexp", lineNo)
		}
		rules = append(rules, Rule{
			ID:     len(rules) + 1,
			Kind:   kind,
			Regexp: rx,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return rules, nil
}

// IsBinary determines whether content is binary by inspecting its bytes (not filename).
func IsBinary(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
}

// SplitWords splits a line on non-alphanumeric delimiters and then splits
// each token on camelCase boundaries, keeping digits attached to preceding letters
// and keeping 0x... hexadecimal literals intact.
func SplitWords(line string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) == 0 {
			return
		}
		words = append(words, splitCamelToken(cur)...)
		cur = cur[:0]
	}
	for _, r := range line {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return words
}

func splitCamelToken(runes []rune) []string {
	token := string(runes)
	if hexLiteralRE.MatchString(token) {
		return []string{token}
	}
	var out []string
	start := 0
	n := len(runes)
	for i := 1; i < n; i++ {
		prev := runes[i-1]
		cur := runes[i]
		var nxt rune
		if i+1 < n {
			nxt = runes[i+1]
		}
		split := false
		if unicode.IsLower(prev) && unicode.IsUpper(cur) {
			split = true
		} else if unicode.IsDigit(prev) && unicode.IsUpper(cur) && (unicode.IsLetter(runes[start]) || unicode.IsLower(nxt)) {
			split = true
		} else if unicode.IsUpper(prev) && unicode.IsUpper(cur) && unicode.IsLower(nxt) {
			split = true
		}
		if split {
			out = append(out, string(runes[start:i]))
			start = i
		}
	}
	out = append(out, string(runes[start:]))
	return out
}

// ScanContentForTest reports every raw match, including those in structured data.
func ScanContentForTest(relPath string, data []byte, rules []Rule) []Hit {
	hits, _ := scan(relPath, data, rules, nil)
	return hits
}

// Inspect classifies raw matches by byte range without changing the input
// to either the substring matcher or the word splitter.
func Inspect(relPath string, data []byte, rules []Rule) ([]Hit, []DataMatch) {
	if IsBinary(data) {
		return nil, nil
	}
	return scan(relPath, data, rules, dataRanges(data))
}

func scan(relPath string, data []byte, rules []Rule, ranges []span) ([]Hit, []DataMatch) {
	if IsBinary(data) {
		return nil, nil
	}
	relPath = filepath.ToSlash(strings.TrimPrefix(relPath, "./"))
	var hits []Hit
	var observations []DataMatch
	offset := 0
	for idx, line := range strings.Split(string(data), "\n") {
		var words []string
		var offsets []int
		ready := false
		for _, r := range rules {
			h := Hit{File: relPath, Line: idx + 1, RuleID: r.ID}
			record := func(start, end int) {
				for _, field := range ranges {
					if field.kind == "math" && (offset+start != field.start || offset+end != field.end) {
						continue
					}
					if offset+start >= field.start && offset+end <= field.end {
						one := h
						one.Count = 1
						observations = append(observations, DataMatch{one, field.kind})
						return
					}
				}
				h.Count++
			}
			if r.Kind == "s" {
				for _, m := range r.Regexp.FindAllStringIndex(line, -1) {
					record(m[0], m[1])
				}
			} else {
				if !ready {
					words = SplitWords(line)
					if len(ranges) > 0 {
						pos := 0
						for _, w := range words {
							pos += strings.Index(line[pos:], w)
							offsets = append(offsets, pos)
							pos += len(w)
						}
					}
					ready = true
				}
				for j, word := range words {
					if r.Regexp.MatchString(word) {
						if len(ranges) == 0 {
							h.Count++
						} else {
							record(offsets[j], offsets[j]+len(word))
						}
					}
				}
			}
			if h.Count > 0 {
				hits = append(hits, h)
			}
		}
		offset += len(line) + 1
	}
	return hits, observations
}

func GitRepoFiles(root string) ([]string, error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files in %s: %w", root, err)
	}
	seen := make(map[string]bool)
	var files []string
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		p := filepath.ToSlash(string(raw))
		if seen[p] {
			continue
		}
		seen[p] = true
		files = append(files, p)
	}
	sort.Strings(files)
	return files, nil
}

func FormatHit(h Hit) string {
	if h.Count > 1 {
		return fmt.Sprintf("%s:%d: rule #%d (x%d)", h.File, h.Line, h.RuleID, h.Count)
	}
	return fmt.Sprintf("%s:%d: rule #%d", h.File, h.Line, h.RuleID)
}
