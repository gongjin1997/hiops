package checker

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Rule struct {
	ID     int
	Kind   string // "s" (substring) or "w" (whole word)
	Regexp *regexp.Regexp
}

type AllowEntry struct {
	Pattern string
	All     bool
	Rules   map[int]bool
}

type Hit struct {
	File   string
	Line   int
	RuleID int
	Count  int
}

type BaselineKey struct {
	File   string
	RuleID int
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
			return nil, fmt.Errorf("rules line %d: unsupported kind %q", lineNo, kind)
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
			return nil, fmt.Errorf("rules line %d: invalid regexp: %w", lineNo, err)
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

func LoadAllowlist(filePath string) ([]AllowEntry, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read allowlist %s: %w", filePath, err)
	}
	return ParseAllowlist(data)
}

func ParseAllowlist(data []byte) ([]AllowEntry, error) {
	var entries []AllowEntry
	scanner := bufio.NewScanner(bytes.NewReader(data))
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := scanner.Text()
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("allowlist line %d: expected '<glob> <rule-ids-or-*>'", lineNo)
		}
		pattern := filepath.ToSlash(strings.TrimPrefix(fields[0], "./"))
		if strings.HasSuffix(pattern, "/") {
			pattern += "**"
		}
		entry := AllowEntry{Pattern: pattern}
		if fields[1] == "*" {
			entry.All = true
		} else {
			entry.Rules = make(map[int]bool)
			for _, part := range strings.Split(fields[1], ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				id, err := strconv.Atoi(part)
				if err != nil || id <= 0 {
					return nil, fmt.Errorf("allowlist line %d: invalid rule id %q", lineNo, part)
				}
				entry.Rules[id] = true
			}
			if len(entry.Rules) == 0 {
				return nil, fmt.Errorf("allowlist line %d: empty rule selector", lineNo)
			}
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func MatchGlob(pattern, relPath string) bool {
	pattern = filepath.ToSlash(strings.TrimPrefix(pattern, "./"))
	relPath = filepath.ToSlash(strings.TrimPrefix(relPath, "./"))
	pSegs := strings.Split(pattern, "/")
	sSegs := strings.Split(relPath, "/")
	return matchSegments(pSegs, sSegs)
}

func matchSegments(pSegs, sSegs []string) bool {
	for len(pSegs) > 0 {
		if pSegs[0] == "**" {
			// Skip consecutive **
			for len(pSegs) > 1 && pSegs[1] == "**" {
				pSegs = pSegs[1:]
			}
			if len(pSegs) == 1 {
				return true
			}
			for i := 0; i <= len(sSegs); i++ {
				if matchSegments(pSegs[1:], sSegs[i:]) {
					return true
				}
			}
			return false
		}
		if len(sSegs) == 0 {
			return false
		}
		ok, err := path.Match(pSegs[0], sSegs[0])
		if err != nil || !ok {
			return false
		}
		pSegs = pSegs[1:]
		sSegs = sSegs[1:]
	}
	return len(sSegs) == 0
}

func IsExempt(entries []AllowEntry, relPath string, ruleID int) bool {
	for _, e := range entries {
		if !e.All && !e.Rules[ruleID] {
			continue
		}
		if MatchGlob(e.Pattern, relPath) {
			return true
		}
	}
	return false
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

func ScanContent(relPath string, data []byte, rules []Rule, allow []AllowEntry) []Hit {
	if IsBinary(data) {
		return nil
	}
	relPath = filepath.ToSlash(strings.TrimPrefix(relPath, "./"))
	active := make([]Rule, 0, len(rules))
	for _, r := range rules {
		if !IsExempt(allow, relPath, r.ID) {
			active = append(active, r)
		}
	}
	if len(active) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	var hits []Hit
	for idx, line := range lines {
		lineNo := idx + 1
		var words []string
		wordsReady := false
		for _, r := range active {
			count := 0
			if r.Kind == "s" {
				matches := r.Regexp.FindAllStringIndex(line, -1)
				count = len(matches)
			} else {
				if !wordsReady {
					words = SplitWords(line)
					wordsReady = true
				}
				for _, w := range words {
					if r.Regexp.MatchString(w) {
						count++
					}
				}
			}
			if count > 0 {
				hits = append(hits, Hit{
					File:   relPath,
					Line:   lineNo,
					RuleID: r.ID,
					Count:  count,
				})
			}
		}
	}
	return hits
}

func LoadBaseline(filePath string) (map[BaselineKey]int, bool, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read baseline %s: %w", filePath, err)
	}
	m := make(map[BaselineKey]int)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 3 {
			return nil, false, fmt.Errorf("baseline line %d: expected '<file>\\t<ruleID>\\t<count>'", lineNo)
		}
		ruleID, err1 := strconv.Atoi(parts[1])
		count, err2 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil || ruleID <= 0 || count < 0 {
			return nil, false, fmt.Errorf("baseline line %d: invalid ruleID or count", lineNo)
		}
		key := BaselineKey{File: filepath.ToSlash(parts[0]), RuleID: ruleID}
		m[key] = count
	}
	if err := scanner.Err(); err != nil {
		return nil, false, err
	}
	return m, true, nil
}

func AggregateCounts(hits []Hit) map[BaselineKey]int {
	counts := make(map[BaselineKey]int)
	for _, h := range hits {
		key := BaselineKey{File: h.File, RuleID: h.RuleID}
		counts[key] += h.Count
	}
	return counts
}

func WriteBaseline(filePath string, counts map[BaselineKey]int) error {
	keys := make([]BaselineKey, 0, len(counts))
	for k, v := range counts {
		if v > 0 {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].File != keys[j].File {
			return keys[i].File < keys[j].File
		}
		return keys[i].RuleID < keys[j].RuleID
	})
	var buf bytes.Buffer
	buf.WriteString("# forbidden-terms baseline: <file>\\t<rule_id>\\t<count> (no original terms)\n")
	for _, k := range keys {
		fmt.Fprintf(&buf, "%s\t%d\t%d\n", k.File, k.RuleID, counts[k])
	}
	return os.WriteFile(filePath, buf.Bytes(), 0o644)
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
