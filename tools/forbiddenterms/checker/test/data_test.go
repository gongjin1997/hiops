package checker_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"hiops/tools/forbiddenterms/checker"
)

// Use actual immutable package and distribution bytes, then independently
// introduce a real occurrence on the same line, in a different field.
func TestDataIsLocalToTheMatchedBytes(t *testing.T) {
	rules, samples := loadSamplesFromRuleFile(t)
	root := filepath.Join("..", "..", "..", "..")
	for _, tc := range []struct{ pattern, kind, anchor string }{
		{"web/package-lock.json", "SRI", `"integrity":`},
		{"licenses/*/*COPYRIGHT*", "attribution", "Portions Copyright"},
		{"internal/web/dist/assets/*.js", "LR", "stateData:"},
		{"internal/web/dist/assets/*.js", "math", "uniform "},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			files, err := filepath.Glob(filepath.Join(root, tc.pattern))
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				src, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Contains(src, []byte(tc.anchor)) {
					continue
				}
				hits, notes := checker.Inspect("renamed.txt", src, rules)
				if len(hits) > 0 {
					t.Fatal("unexpected identifier in original data")
				}
				for _, note := range notes {
					if note.Kind != tc.kind {
						continue
					}
					term := samples[note.RuleID-1].literal
					lines := strings.Split(string(src), "\n")
					i := note.Line - 1
					switch tc.kind {
					case "SRI":
						lines[i] = `"extra":"` + term + `",` + lines[i]
					case "attribution":
						lines[i] += " / " + term
					case "LR":
						lines[i] += "; /* " + term + " */"
					case "math":
						lines[i] = " /* " + term + " */ " + lines[i]
					}
					modified := []byte(strings.Join(lines, "\n"))
					blocked, other := checker.Inspect("renamed.txt", modified, rules)
					if len(blocked) == 0 || blocked[0].Line != note.Line || blocked[0].RuleID != note.RuleID {
						t.Fatal("neighbour suppressed")
					}
					rawCount := 0
					for _, h := range checker.ScanContentForTest("renamed.txt", modified, rules) {
						rawCount += h.Count
					}
					accounted := len(other)
					for _, h := range blocked {
						accounted += h.Count
					}
					if rawCount != accounted {
						t.Fatal("unreported match")
					}
					return
				}
			}
			// The dependencies can change without producing any collision.
			t.Log("no collision for installed dependencies")
		})
	}
}

func TestFieldSyntaxAloneDoesNotConferDataStatus(t *testing.T) {
	rules, samples := loadSamplesFromRuleFile(t)
	for _, sample := range samples {
		for _, text := range []string{
			`{"integrity":"sha512-` + sample.literal + `"}`,
			`{version:14,states:"a",stateData:"` + sample.literal + `",goto:"b",nodeNames:""}`,
			"// Copyright © 2025 " + sample.literal + " Ltd.",
			"// shader math " + sample.literal,
			"var field = \"" + sample.literal + "\"",
		} {
			hits, classified := checker.Inspect("unknown", []byte(text), rules)
			if len(hits) == 0 || len(classified) > 0 {
				t.Fatalf("missed rule %d", sample.id)
			}
		}
	}
}

func TestShaderMathRequiresMatchingMetadataAndComment(t *testing.T) {
	rules := []checker.Rule{{ID: 1, Kind: "s", Regexp: regexp.MustCompile("(?i)newton")}}
	src := "render(`NewtonianField`,{},`\nuniform float radius;\nvoid main(){\n// Newtonian force\n}`)"
	for _, tc := range []struct {
		src                 string
		blocked, classified int
	}{
		{src, 0, 2},
		{strings.Replace(src, "// Newtonian", "// uniform", 1), 1, 0},
		{strings.Replace(src, "uniform", "untyped", 1), 2, 0},
		{strings.Replace(src, "radius", "newton", 1), 1, 2},
		{strings.Replace(src, "force", "force newton", 1), 1, 2},
		{strings.Replace(src, "ianField", "ianNewtonField", 1), 1, 2},
	} {
		hits, notes := checker.Inspect("arbitrary", []byte(tc.src), rules)
		total := 0
		for _, h := range hits {
			total += h.Count
		}
		if total != tc.blocked || len(notes) != tc.classified {
			t.Fatalf("got %d / %d, want %d / %d", total, len(notes), tc.blocked, tc.classified)
		}
	}
}

func TestPublishedFormatRejectsExtraFieldsAndCode(t *testing.T) {
	rules, samples := loadSamplesFromRuleFile(t)
	raw, err := os.ReadFile("../../../../internal/recordformat/v1.json")
	if err != nil {
		t.Fatal(err)
	}
	id, notes := checker.Inspect("copy", raw, rules)
	if len(id) != 0 || len(notes) == 0 {
		t.Fatalf("format: %d unexpected identifiers, %d observations", len(id), len(notes))
	}
	bad := samples[0].literal
	for _, data := range []string{
		string(raw) + "// " + bad,
		strings.Replace(string(raw), "\n}", ",\n    \"note\": \""+bad+"\"\n}", 1),
		strings.Replace(string(raw), "\"Registry\": \"", "\"Registry\": \""+bad, 1),
		"package foo\nconst sample = " + string(rune(96)) + string(raw) + string(rune(96)),
		`{"format":"hiops-records","version":1,"name":"` + bad + `"}`,
	} {
		hits, classified := checker.Inspect("internal/recordformat/v1.json", []byte(data), rules)
		if len(hits) == 0 || len(classified) != 0 {
			t.Fatal("accepted altered document or source")
		}
	}
}
