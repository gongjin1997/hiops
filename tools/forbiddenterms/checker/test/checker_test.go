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
	if len(rules) == 0 || len(samples) != len(rules) {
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
			hits := checker.ScanContent("pkg/example.go", []byte(line), rules, nil)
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
			hits := checker.ScanContent("pkg/example.go", []byte(v), rules, nil)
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
	hits := checker.ScanContent("internal/sample/clean.go", []byte(content), rules, nil)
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
	if hits := checker.ScanContent("docs/fake.txt", pngLike, rules, nil); len(hits) != 0 {
		t.Fatalf("expected binary content to be skipped, got %d hits", len(hits))
	}

	// 2. Invalid UTF-8 bytes without NUL byte must also be detected as binary and skipped.
	invalidUTF8 := append([]byte{0xff, 0xfe, 0xfd}, sampleBytes...)
	if !checker.IsBinary(invalidUTF8) {
		t.Fatal("expected invalid UTF-8 bytes to be detected as binary")
	}
	if hits := checker.ScanContent("docs/raw.dat", invalidUTF8, rules, nil); len(hits) != 0 {
		t.Fatalf("expected invalid UTF-8 binary content to be skipped, got %d hits", len(hits))
	}

	// 3. Valid UTF-8 text must NOT be treated as binary.
	text := append([]byte("普通中文注释 "), sampleBytes...)
	if checker.IsBinary(text) {
		t.Fatal("expected valid UTF-8 text not to be binary")
	}
	if hits := checker.ScanContent("docs/plain.txt", text, rules, nil); len(hits) == 0 {
		t.Fatal("expected valid UTF-8 text containing decoded sample to trigger hit")
	}
}

func TestAllowlistAndBaselineMode(t *testing.T) {
	rules, samples := loadSamplesFromRuleFile(t)
	allow, err := checker.ParseAllowlist([]byte(`
# comment
docs/refactor/** * # transition docs
pkg/special.go 1,3 # specific rules only
`))
	if err != nil {
		t.Fatalf("parse allowlist: %v", err)
	}
	sample0 := []byte(samples[0].literal)
	if hits := checker.ScanContent("docs/refactor/notes.md", sample0, rules, allow); len(hits) != 0 {
		t.Fatalf("expected docs/refactor/** to be exempted, got %d hits", len(hits))
	}
	if hits := checker.ScanContent("pkg/special.go", sample0, rules, allow); len(hits) != 0 {
		t.Fatalf("expected rule #1 on pkg/special.go to be exempted, got %d hits", len(hits))
	}
	// Another rule not listed in pkg/special.go must still trigger.
	sample1 := []byte(samples[1].literal)
	if hits := checker.ScanContent("pkg/special.go", sample1, rules, allow); len(hits) == 0 {
		t.Fatal("expected non-exempted rule #2 on pkg/special.go to trigger")
	}

	// Verify baseline file write/load round-trip contains no original terms.
	tmp := t.TempDir()
	baseFile := filepath.Join(tmp, "baseline")
	counts := map[checker.BaselineKey]int{
		{File: "a.go", RuleID: 1}: 2,
		{File: "b.go", RuleID: 3}: 1,
	}
	if err := checker.WriteBaseline(baseFile, counts); err != nil {
		t.Fatalf("write baseline: %v", err)
	}
	loaded, ok, err := checker.LoadBaseline(baseFile)
	if err != nil || !ok {
		t.Fatalf("load baseline failed: ok=%v err=%v", ok, err)
	}
	if loaded[checker.BaselineKey{File: "a.go", RuleID: 1}] != 2 || loaded[checker.BaselineKey{File: "b.go", RuleID: 3}] != 1 {
		t.Fatalf("unexpected loaded baseline: %+v", loaded)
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
		if hits := checker.ScanContent("tools/forbiddenterms/"+e.Name(), data, rules, nil); len(hits) > 0 {
			t.Fatalf("checker source %s has forbidden term hit: %s", e.Name(), checker.FormatHit(hits[0]))
		}
	}
}

func TestCLIBaselineRegressionAndStdin(t *testing.T) {
	_, samples := loadSamplesFromRuleFile(t)
	sampleLit := samples[0].literal

	tmp := t.TempDir()
	// Copy rules file into temp repo
	rawRules, err := os.ReadFile(filepath.Join("..", "..", "..", "forbidden-terms.b64"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "tools", "forbidden-terms.b64"), rawRules, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "tools", "forbidden-terms.allow"), []byte("exempt/** * # test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Initialize temp git repo so git ls-files works
	gitInit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", tmp}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	gitInit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(tmp, "a.txt"), []byte("line1 "+sampleLit+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "exempt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "exempt", "b.txt"), []byte(sampleLit+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Binary file with NUL bytes + forbidden bytes must be skipped
	if err := os.WriteFile(filepath.Join(tmp, "image.png"), append([]byte{0x89, 'P', 'N', 'G', 0x00}, []byte(sampleLit)...), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInit("add", "-A")

	var out, errOut bytes.Buffer
	// 1. Without baseline: must fail (zero tolerance) and not leak original term
	if code := checker.Run([]string{"-root", tmp}, strings.NewReader(""), &out, &errOut); code != 1 {
		t.Fatalf("expected exit 1 without baseline, got %d (out=%s err=%s)", code, out.String(), errOut.String())
	}
	if strings.Contains(strings.ToLower(out.String()+errOut.String()), strings.ToLower(sampleLit)) {
		t.Fatalf("CLI output leaked forbidden term")
	}

	// 2. Write baseline: must succeed
	out.Reset()
	errOut.Reset()
	if code := checker.Run([]string{"-root", tmp, "-write-baseline"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("expected exit 0 writing baseline, got %d (%s)", code, errOut.String())
	}

	// 3. Re-run with baseline: must pass
	out.Reset()
	errOut.Reset()
	if code := checker.Run([]string{"-root", tmp}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("expected exit 0 matching baseline, got %d (%s)", code, errOut.String())
	}

	// 4. Add a second occurrence -> regression must fail
	if err := os.WriteFile(filepath.Join(tmp, "a.txt"), []byte("line1 "+sampleLit+"\nline2 "+sampleLit+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := checker.Run([]string{"-root", tmp}, strings.NewReader(""), &out, &errOut); code != 1 {
		t.Fatalf("expected exit 1 on regression, got %d", code)
	}

	// 5. Reduce occurrences to 0 -> must pass
	if err := os.WriteFile(filepath.Join(tmp, "a.txt"), []byte("clean text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := checker.Run([]string{"-root", tmp}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("expected exit 0 after cleanup, got %d (%s)", code, errOut.String())
	}

	// 6. Stdin check: clean passes, dirty fails without leaking original term
	out.Reset()
	errOut.Reset()
	if code := checker.Run([]string{"-root", tmp, "-stdin"}, strings.NewReader("Hand Infra OPS hiops"), &out, &errOut); code != 0 {
		t.Fatalf("expected exit 0 for clean stdin, got %d", code)
	}
	out.Reset()
	errOut.Reset()
	if code := checker.Run([]string{"-root", tmp, "-stdin"}, strings.NewReader("bad "+sampleLit), &out, &errOut); code != 1 {
		t.Fatalf("expected exit 1 for dirty stdin, got %d", code)
	}
	if strings.Contains(strings.ToLower(out.String()+errOut.String()), strings.ToLower(sampleLit)) {
		t.Fatalf("stdin output leaked forbidden term")
	}
}
