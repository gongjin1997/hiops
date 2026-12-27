package checker_test

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"hiops/tools/forbiddenterms/checker"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type decodedRuleSample struct {
	id      int
	kind    string
	literal string
}

// loadSamplesFromRuleFile decodes literal sample strings directly from the
// encoded rules file so no forbidden terms appear in test source code.
func loadSamplesFromRuleFile(t *testing.T) ([]checker.Rule, []decodedRuleSample) {
	t.Helper()
	ruleFile := filepath.Join("..", "..", "..", "forbidden-terms.b64")
	raw, err := os.ReadFile(ruleFile)
	if err != nil {
		t.Fatalf("read rules file: %v", err)
	}
	rules, err := checker.ParseRules(raw)
	if err != nil {
		t.Fatalf("parse rules: %v", err)
	}
	var samples []decodedRuleSample
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	id := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		id++
		fields := strings.Fields(line)
		decoded, err := base64.StdEncoding.DecodeString(fields[1])
		if err != nil {
			t.Fatalf("decode rule %d: %v", id, err)
		}
		lit := string(decoded)
		// For alternation patterns like a|b, pick the first branch.
		if idx := strings.IndexByte(lit, '|'); idx >= 0 {
			lit = lit[:idx]
		}
		// Replace optional character class [ _-]? with empty string for a valid concrete sample.
		lit = strings.ReplaceAll(lit, "[ _-]?", "")
		samples = append(samples, decodedRuleSample{id: id, kind: fields[0], literal: lit})
	}
	if len(rules) != 31 || len(samples) != len(rules) {
		t.Fatalf("unexpected rules/samples count: %d vs %d", len(rules), len(samples))
	}
	return rules, samples
}

func titleCaseASCII(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}

func TestSubstringAndCamelCaseWholeWordMatches(t *testing.T) {
	rules, samples := loadSamplesFromRuleFile(t)

	for _, sample := range samples {
		if sample.kind == "s" {
			// Substring rules must match inside longer tokens and case-insensitively.
			line := "prefix" + strings.ToUpper(sample.literal) + "suffix"
			hits := checker.ScanContentForTest("pkg/example.go", []byte(line), rules)
			found := false
			for _, h := range hits {
				if h.RuleID == sample.id && h.Line == 1 {
					found = true
				}
				// Formatted output must never contain the original term.
				formatted := checker.FormatHit(h)
				if strings.Contains(strings.ToLower(formatted), strings.ToLower(sample.literal)) {
					t.Fatalf("formatted hit leaked original term for rule #%d: %s", sample.id, formatted)
				}
			}
			if !found {
				t.Fatalf("expected substring rule #%d to match", sample.id)
			}
			continue
		}

		// Whole-word rules must match standalone and inside camelCase identifiers.
		variants := []string{
			sample.literal,
			strings.ToUpper(sample.literal) + "Target",
			"fetch" + titleCaseASCII(sample.literal) + "Config",
			sample.literal + "Client",
			"v2" + strings.ToUpper(sample.literal) + "Client",
			"node_" + sample.literal + "_url",
		}
		for _, v := range variants {
			hits := checker.ScanContentForTest("pkg/example.go", []byte(v), rules)
			found := false
			for _, h := range hits {
				if h.RuleID == sample.id && h.Line == 1 {
					found = true
				}
				formatted := checker.FormatHit(h)
				if strings.Contains(strings.ToLower(formatted), strings.ToLower(sample.literal)) {
					t.Fatalf("formatted hit leaked original term for rule #%d: %s", sample.id, formatted)
				}
			}
			if !found {
				t.Fatalf("expected whole-word rule #%d to match camelCase/delimited variant", sample.id)
			}
		}
	}
}

func TestNoFalsePositivesOnCommonIdentifiersAndHexConstants(t *testing.T) {
	rules, _ := loadSamplesFromRuleFile(t)

	safeLines := []string{
		"SELECT pg_advisory_xact_lock(42);",
		"type publishedSite struct { jobs []string; apiGroup string; ecsBinding int }",
		"const maskA = 0xac",
		"const maskB = 0xCCE",
		"const maskC = 0X1234CCE",
		"const maskD = 0x0000abcd",
		"const hashPart1 = \"34cce\"",
		"const hashPart2 = \"34CCE\"",
		"const tokenDigest = \"f1234xac9988\"",
		"func splitExamples() { _ = XYZTarget; _ = abcConfig; _ = jobs; _ = apiGroup }",
	}
	content := strings.Join(safeLines, "\n") + "\n"
	hits := checker.ScanContentForTest("internal/sample/clean.go", []byte(content), rules)
	if len(hits) > 0 {
		for _, h := range hits {
			t.Errorf("unexpected false positive: %s (line text: %s)", checker.FormatHit(h), safeLines[h.Line-1])
		}
	}
}

func TestSplitWordsRules(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"XYZTarget", []string{"XYZ", "Target"}},
		{"abcConfig", []string{"abc", "Config"}},
		{"pg_advisory_xact_lock", []string{"pg", "advisory", "xact", "lock"}},
		{"publishedSite", []string{"published", "Site"}},
		{"apiGroup", []string{"api", "Group"}},
		{"v2Target", []string{"v2", "Target"}},
		{"0xac", []string{"0xac"}},
		{"0xCCE", []string{"0xCCE"}},
		{"34cce", []string{"34cce"}},
		{"34CCE", []string{"34CCE"}},
	}
	for _, tc := range cases {
		got := checker.SplitWords(tc.in)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("checker.SplitWords(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestBinaryFilesSkippedByContent(t *testing.T) {
	rules, samples := loadSamplesFromRuleFile(t)
	sampleBytes := []byte(samples[0].literal)

	// 1. PNG-like binary payload with NUL bytes, even under a .txt path, must be skipped.
	pngLike := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d}, sampleBytes...)
	if !checker.IsBinary(pngLike) {
		t.Fatal("expected PNG-like bytes to be detected as binary")
	}
	if hits := checker.ScanContentForTest("docs/fake.txt", pngLike, rules); len(hits) != 0 {
		t.Fatalf("expected binary content to be skipped, got %d hits", len(hits))
	}

	// 2. Invalid UTF-8 bytes without NUL byte must also be detected as binary and skipped.
	invalidUTF8 := append([]byte{0xff, 0xfe, 0xfd}, sampleBytes...)
	if !checker.IsBinary(invalidUTF8) {
		t.Fatal("expected invalid UTF-8 bytes to be detected as binary")
	}
	if hits := checker.ScanContentForTest("docs/raw.dat", invalidUTF8, rules); len(hits) != 0 {
		t.Fatalf("expected invalid UTF-8 binary content to be skipped, got %d hits", len(hits))
	}

	// 3. Valid UTF-8 text must NOT be treated as binary.
	text := append([]byte("普通中文注释 "), sampleBytes...)
	if checker.IsBinary(text) {
		t.Fatal("expected valid UTF-8 text not to be binary")
	}
	if hits := checker.ScanContentForTest("docs/plain.txt", text, rules); len(hits) == 0 {
		t.Fatal("expected valid UTF-8 text containing decoded sample to trigger hit")
	}
}

func TestCheckerOwnSourceHasZeroHits(t *testing.T) {
	rules, _ := loadSamplesFromRuleFile(t)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		data, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		if hits := checker.ScanContentForTest("backend/tools/forbiddenterms/"+e.Name(), data, rules); len(hits) > 0 {
			t.Fatalf("checker source %s has forbidden term hit: %s", e.Name(), checker.FormatHit(hits[0]))
		}
	}
}

func TestStrictGate(t *testing.T) {
	_, samples := loadSamplesFromRuleFile(t)
	bad := samples[0].literal
	root := t.TempDir()
	if err := exec.Command("git", "init", "-q", root).Run(); err != nil {
		t.Fatal(err)
	}
	write := func(path, data string) {
		t.Helper()
		name := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	invoke := func(want int, input string, args ...string) string {
		t.Helper()
		var out, log bytes.Buffer
		code := checker.Run(append([]string{"-root", root}, args...), strings.NewReader(input), &out, &log)
		if code != want {
			t.Fatalf("exit %d, want %d: %s", code, want, log.String())
		}
		if strings.Contains(strings.ToLower(out.String()+log.String()), strings.ToLower(bad)) {
			t.Fatal("raw term leaked")
		}
		return out.String()
	}
	const path = "backend/tools/forbidden-terms.b64"
	raw, err := os.ReadFile(filepath.Join("../../..", "forbidden-terms.b64"))
	if err != nil {
		t.Fatal(err)
	}
	write(path, "")
	invoke(2, "")
	write(path, string(raw))
	invoke(0, "")
	for _, arg := range []string{"--allow=all", "--baseline=clean", "--no-baseline", "--write-baseline", "--rules=empty", "extra"} {
		invoke(2, "", arg)
	}
	invoke(2, "", "-stdin", "-file=other")
	write("backend/tools/forbidden-terms.allow", "** *\n# "+bad)
	write("backend/tools/forbidden-terms.baseline", "tracked.go\t1\t999\n# "+bad)
	write("tracked.go", "// head\n// "+bad+" "+bad)
	if err := exec.Command("git", "-C", root, "add", "tracked.go").Run(); err != nil {
		t.Fatal(err)
	}
	write("untracked.sql", bad)
	write(path, string(raw)+"\n# "+bad)
	got := invoke(1, "")
	for _, part := range []string{"tracked.go:2: rule #1 (x2)", "untracked.sql:1: rule #1", path + ":", ".allow:2:", ".baseline:2:"} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q", part)
		}
	}
	invoke(1, "", "-file", filepath.Join(root, "tracked.go"))
	invoke(1, bad, "-stdin")
	invoke(0, "Hand Infra OPS", "-stdin")
}
