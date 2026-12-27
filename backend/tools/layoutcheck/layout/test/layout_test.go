package layout_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hiops/tools/layoutcheck/layout"
)

const testMax = 3

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, root, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
		t.Fatal(err)
	}
}

func scan(t *testing.T, root string) layout.Report {
	t.Helper()
	r, err := layout.Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func paths(findings []layout.Finding) []string {
	out := []string{}
	for _, f := range findings {
		out = append(out, f.Path)
	}
	return out
}

func TestIsTestFile(t *testing.T) {
	for name, want := range map[string]bool{
		"a_test.go": true, "a.go": false, "test.go": false,
		"app.test.jsx": true, "app.spec.ts": true, "app.jsx": false, "testing.js": false,
		"notes_test.md": false,
	} {
		if got := layout.IsTestFile(name); got != want {
			t.Errorf("IsTestFile(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestScanCountsPlacementAndStrictRules(t *testing.T) {
	root := t.TempDir()
	write(t, root, "backend/go.mod", "module example.com/m\n\ngo 1.26\n")
	for _, f := range []string{"a.go", "b.go", "c.go"} {
		write(t, root, "backend/pkg/a/"+f, "package a\n")
	}
	write(t, root, "backend/pkg/a/white_test.go", "package a\n")
	write(t, root, "backend/pkg/a/test/a_test.go", "package a_test\n\nimport _ \"example.com/m/internal/testkit\"\n")
	write(t, root, "backend/pkg/a/test/testdata/fixture.sql", "select 1;\n")
	write(t, root, "backend/pkg/a/test/helper.go", "package a_test\n")
	write(t, root, "backend/pkg/b/test/b_test.go", "package b\n")
	write(t, root, "backend/pkg/c/testdata/fixture.sql", "select 1;\n")
	write(t, root, "backend/pkg/d/d.go", "package d\n\nimport \"example.com/m/internal/testkit/db\"\n\nvar _ = db.X\n")
	write(t, root, "backend/internal/testkit/kit.go", "package testkit\n\nimport _ \"example.com/m/internal/testkit/db\"\n")
	write(t, root, "backend/internal/testkit/db/db.go", "package db\n\nconst X = 1\n")
	write(t, root, "frontend/src/app.jsx", "export default 1\n")
	write(t, root, "frontend/src/app.css", "body{}\n")
	write(t, root, "frontend/src/app.test.jsx", "test()\n")
	write(t, root, "frontend/src/README.md", "not code\n")
	// Not code, or not hand-written: never walked.
	write(t, root, "frontend/node_modules/x/index.js", "x\n")
	write(t, root, "backend/internal/web/dist/assets/index.js", "x\n")
	write(t, root, "docs/design/mockup.js", "x\n")
	write(t, root, ".cache/x.go", "package x\n")

	r := scan(t, root)
	wantCounts := map[string]int{
		"backend/pkg/a": 3, "backend/pkg/a/test": 1, "backend/pkg/b/test": 1, "backend/pkg/d": 1,
		"backend/internal/testkit": 1, "backend/internal/testkit/db": 1, "frontend/src": 2,
	}
	if !reflect.DeepEqual(r.Counts, wantCounts) {
		t.Errorf("Counts = %v, want %v", r.Counts, wantCounts)
	}
	if want := []string{"backend/pkg/a/white_test.go", "frontend/src/app.test.jsx"}; !reflect.DeepEqual(r.Tests, want) {
		t.Errorf("Tests = %v, want %v", r.Tests, want)
	}
	if want := []string{"backend/pkg/c/testdata"}; !reflect.DeepEqual(r.Testdata, want) {
		t.Errorf("Testdata = %v, want %v", r.Testdata, want)
	}
	if want := []string{"backend/pkg/a/test/helper.go", "backend/pkg/b/test/b_test.go", "backend/pkg/d/d.go"}; !reflect.DeepEqual(paths(r.Strict), want) {
		t.Errorf("Strict = %v, want paths %v", r.Strict, want)
	}
}

func TestScanWithoutModuleSkipsTestKitRule(t *testing.T) {
	root := t.TempDir()
	write(t, root, "backend/pkg/d/d.go", "package d\n\nimport _ \"example.com/m/internal/testkit\"\n")
	if r := scan(t, root); len(r.Strict) != 0 {
		t.Fatalf("Strict = %v, want none without go.mod", r.Strict)
	}
}

// bigTree builds a directory two files over testMax and a misplaced test.
func bigTree(t *testing.T) string {
	root := t.TempDir()
	write(t, root, "backend/go.mod", "module example.com/m\n")
	for _, f := range []string{"a.go", "b.go", "c.go", "d.go", "e.go"} {
		write(t, root, "big/"+f, "package big\n")
	}
	write(t, root, "big/big_test.go", "package big\n")
	return root
}

func TestBaselineOnlyShrinks(t *testing.T) {
	root := bigTree(t)
	base, blocking := layout.Initial(scan(t, root), testMax)
	if len(blocking) != 0 {
		t.Fatalf("Initial findings = %v", blocking)
	}
	want := layout.NewBaseline()
	want.Dirs["big"] = 5
	want.Tests["big/big_test.go"] = true
	if !reflect.DeepEqual(base, want) {
		t.Fatalf("Initial = %+v, want %+v", base, want)
	}
	if findings := layout.Check(scan(t, root), base, testMax); len(findings) != 0 {
		t.Fatalf("Check on the baseline tree = %v", findings)
	}

	// Growing a baselined directory is refused, and the baseline cannot
	// absorb it.
	write(t, root, "big/f.go", "package big\n")
	if findings := layout.Check(scan(t, root), base, testMax); !reflect.DeepEqual(paths(findings), []string{"big"}) || !strings.Contains(findings[0].Message, "增加到 6") {
		t.Fatalf("Check after growth = %v", findings)
	}
	tight, blocking := layout.Shrink(scan(t, root), base, testMax)
	if len(blocking) != 1 || tight.Dirs["big"] != 5 {
		t.Fatalf("Shrink after growth = %+v, %v; want limit kept at 5 and one blocking finding", tight, blocking)
	}
	remove(t, root, "big/f.go")

	// Shrinking must be recorded, so that the directory cannot grow back:
	// first while it is still over the limit, then below it.
	remove(t, root, "big/e.go")
	if findings := layout.Check(scan(t, root), base, testMax); !reflect.DeepEqual(paths(findings), []string{"big"}) || !strings.Contains(findings[0].Message, "降到 4") {
		t.Fatalf("Check after a partial shrink = %v", findings)
	}
	tight, blocking = layout.Shrink(scan(t, root), base, testMax)
	if len(blocking) != 0 || tight.Dirs["big"] != 4 {
		t.Fatalf("Shrink after a partial shrink = %+v, %v; want the limit lowered to 4", tight, blocking)
	}
	remove(t, root, "big/d.go")
	if findings := layout.Check(scan(t, root), base, testMax); !reflect.DeepEqual(paths(findings), []string{"big"}) || !strings.Contains(findings[0].Message, "已不超过上限") {
		t.Fatalf("Check after shrinking below the limit = %v", findings)
	}
	tight, blocking = layout.Shrink(scan(t, root), base, testMax)
	if len(blocking) != 0 || len(tight.Dirs) != 0 {
		t.Fatalf("Shrink after shrinking below the limit = %+v, %v; want the entry dropped", tight, blocking)
	}

	// Moving the test into test/ as a black-box test retires its entry.
	remove(t, root, "big/big_test.go")
	write(t, root, "big/test/big_test.go", "package big_test\n")
	if findings := layout.Check(scan(t, root), base, testMax); !reflect.DeepEqual(paths(findings), []string{"big", "big/big_test.go"}) {
		t.Fatalf("Check after the move = %v", findings)
	}
	tight, blocking = layout.Shrink(scan(t, root), base, testMax)
	if len(blocking) != 0 || len(tight.Dirs)+len(tight.Tests)+len(tight.Testdata) != 0 {
		t.Fatalf("Shrink after the move = %+v, %v; want an empty baseline", tight, blocking)
	}

	// A new misplaced test is never absorbed.
	write(t, root, "big/new_test.go", "package big\n")
	if _, blocking := layout.Shrink(scan(t, root), tight, testMax); !reflect.DeepEqual(paths(blocking), []string{"big/new_test.go"}) {
		t.Fatalf("Shrink with a new misplaced test = %v", blocking)
	}
}

func TestInitialRefusesStrictFindings(t *testing.T) {
	root := t.TempDir()
	write(t, root, "pkg/test/helper.go", "package helper\n")
	if _, findings := layout.Initial(scan(t, root), testMax); !reflect.DeepEqual(paths(findings), []string{"pkg/test/helper.go"}) {
		t.Fatalf("Initial findings = %v", findings)
	}
}

func TestBaselineFormatRoundTrip(t *testing.T) {
	b := layout.NewBaseline()
	b.Dirs["internal/app"] = 37
	b.Dirs["internal/agent"] = 24
	b.Tests["internal/app/z_test.go"] = true
	b.Tests["internal/app/a_test.go"] = true
	b.Testdata["internal/delivery/testdata"] = true
	b.Aliases["internal/iam"] = 2
	b.AliasReasons["internal/iam"] = "兼容期过渡别名"
	b.Forwarders["internal/app"] = 3
	b.ForwarderReasons["internal/app"] = "实现接口方法"
	data := b.Format()
	body := string(data[bytes.Index(data, []byte("\ndir "))+1:])
	want := "dir internal/agent 24\ndir internal/app 37\ntest internal/app/a_test.go\ntest internal/app/z_test.go\ntestdata internal/delivery/testdata\nalias internal/iam 2 # 兼容期过渡别名\nforwarder internal/app 3 # 实现接口方法\n"
	if body != want {
		t.Fatalf("Format body =\n%s\nwant\n%s", body, want)
	}
	back, err := layout.ParseBaseline(data)
	if err != nil || !reflect.DeepEqual(back, b) {
		t.Fatalf("ParseBaseline(Format()) = %+v, %v; want %+v", back, err, b)
	}
}

func TestScanShimsAndMonotonicBaseline(t *testing.T) {
	root := t.TempDir()
	write(t, root, "backend/go.mod", "module example.com/m\n\ngo 1.26\n")
	write(t, root, "pkg/sub/sub.go", "package sub\n\ntype Foo struct{}\nconst Bar = 1\nvar Baz = 2\nfunc Do(x int) int { return x + 1 }\n")
	write(t, root, "pkg/wrap/wrap.go", `package wrap

import "example.com/m/pkg/sub"

type Foo = sub.Foo
const Bar = sub.Bar
var Baz = sub.Baz

func Do(x int) int { return sub.Do(x) }
func Real(x int) int {
	y := sub.Do(x)
	return y * 2
}
`)
	r := scan(t, root)
	if r.Aliases["pkg/wrap"] != 3 {
		t.Fatalf("expected 3 aliases in pkg/wrap, got %v", r.Aliases)
	}
	if r.Forwarders["pkg/wrap"] != 1 {
		t.Fatalf("expected 1 forwarder in pkg/wrap, got %v", r.Forwarders)
	}

	base, blocking := layout.Initial(r, testMax)
	if len(blocking) != 0 {
		t.Fatalf("Initial findings = %v", blocking)
	}
	base.AliasReasons["pkg/wrap"] = "待删兼容"
	if findings := layout.Check(r, base, testMax); len(findings) != 0 {
		t.Fatalf("Check on baseline = %v", findings)
	}

	// Adding a new forwarder must fail Check and be refused by Shrink.
	write(t, root, "pkg/wrap/wrap.go", `package wrap

import "example.com/m/pkg/sub"

type Foo = sub.Foo
const Bar = sub.Bar
var Baz = sub.Baz

func Do(x int) int { return sub.Do(x) }
func Do2(x int) int { return sub.Do(x) }
`)
	if findings := layout.Check(scan(t, root), base, testMax); len(findings) == 0 || !strings.Contains(findings[0].Message, "增加到 2") {
		t.Fatalf("expected growth rejection, got %v", findings)
	}

	// Removing aliases must require tightening and preserve reason when non-zero.
	write(t, root, "pkg/wrap/wrap.go", `package wrap

import "example.com/m/pkg/sub"

type Foo = sub.Foo

func Do(x int) int { return sub.Do(x) }
`)
	tight, blocking := layout.Shrink(scan(t, root), base, testMax)
	if len(blocking) != 0 || tight.Aliases["pkg/wrap"] != 1 || tight.AliasReasons["pkg/wrap"] != "待删兼容" {
		t.Fatalf("unexpected tightened baseline: %+v blocking=%v", tight, blocking)
	}
}

func TestParseBaselineRejectsMalformedEntries(t *testing.T) {
	for _, text := range []string{
		"dir internal/app",
		"dir internal/app 0",
		"dir internal/app many",
		"test",
		"test a_test.go extra",
		"unknown internal/app",
		"dir internal/app 3\ndir internal/app 2",
		"test a_test.go\ntest a_test.go",
		"testdata x/testdata\ntestdata x/testdata",
	} {
		if _, err := layout.ParseBaseline([]byte(text)); err == nil {
			t.Errorf("ParseBaseline(%q) succeeded", text)
		}
	}
}

func run(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := layout.Run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestRunCommand(t *testing.T) {
	root := bigTree(t)
	base := filepath.Join(root, "backend", "tools", "layout.baseline")
	if err := os.MkdirAll(filepath.Dir(base), 0o755); err != nil {
		t.Fatal(err)
	}
	max := "-max=3"

	if code, _, _ := run("-root", root, max); code != 2 {
		t.Fatalf("check without a baseline exited %d, want 2", code)
	}
	if code, _, _ := run("-root", root, max, "-init", "-write-baseline"); code != 2 {
		t.Fatalf("-init with -write-baseline exited %d, want 2", code)
	}
	if code, out, errOut := run("-root", root, max, "-init"); code != 0 || !strings.Contains(out, "已写入") {
		t.Fatalf("-init exited %d: %s%s", code, out, errOut)
	}
	if code, _, errOut := run("-root", root, max, "-init"); code != 2 || !strings.Contains(errOut, "已存在") {
		t.Fatalf("second -init exited %d: %s", code, errOut)
	}
	if code, out, errOut := run("-root", root, max); code != 0 || !strings.Contains(out, "通过") {
		t.Fatalf("check exited %d: %s%s", code, out, errOut)
	}

	write(t, root, "big/f.go", "package big\n")
	before, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run("-root", root, max); code != 1 || !strings.Contains(errOut, "big: ") {
		t.Fatalf("check after growth exited %d: %s", code, errOut)
	}
	if code, _, _ := run("-root", root, max, "-write-baseline"); code != 1 {
		t.Fatalf("-write-baseline after growth exited %d, want 1", code)
	}
	if after, _ := os.ReadFile(base); !bytes.Equal(after, before) {
		t.Fatal("-write-baseline changed the baseline although the tree grew")
	}

	remove(t, root, "big/f.go")
	remove(t, root, "big/e.go")
	remove(t, root, "big/d.go")
	if code, _, _ := run("-root", root, max); code != 1 {
		t.Fatalf("check after shrink exited %d, want 1 until the baseline is tightened", code)
	}
	if code, out, errOut := run("-root", root, max, "-write-baseline"); code != 0 || !strings.Contains(out, "目录 0 条") {
		t.Fatalf("-write-baseline exited %d: %s%s", code, out, errOut)
	}
	if code, out, errOut := run("-root", root, max); code != 0 {
		t.Fatalf("check after tightening exited %d: %s%s", code, out, errOut)
	}
}
