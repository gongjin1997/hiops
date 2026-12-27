// Package layout checks the repository's directory rules: how many code files
// one directory may hold, where tests and their fixtures live, and which files
// may import the shared test kit. Violations that existed when the rules were
// adopted are recorded in a baseline that may only shrink.
package layout

import (
	"bufio"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// DefaultMaxFiles is how many code files one directory may hold directly.
const DefaultMaxFiles = 30

// TestDir is the name of the directory that holds a package's tests.
const TestDir = "test"

// Module is the directory of the Go module, relative to the repository root.
const Module = "backend"

// TestKit is the directory, relative to the module root, of the shared test
// helpers. Only test files may import it.
const TestKit = "internal/testkit"

// skipped names directories that hold no hand-written code: version-control
// data, dependencies and build output.
var skipped = map[string]bool{".git": true, "node_modules": true, "dist": true, "vendor": true}

// codeExt lists the extensions counted as code: Go and front-end sources.
var codeExt = map[string]bool{
	".go": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true,
	".mjs": true, ".cjs": true, ".css": true,
}

// Report is what one scan found.
type Report struct {
	// Counts holds, for every directory with code files, how many it holds
	// directly: source files in an ordinary directory, test files in a test
	// directory. Test files outside a test directory are listed in Tests
	// instead of being counted.
	Counts map[string]int
	// Tests lists test files outside a test directory.
	Tests []string
	// Testdata lists testdata directories outside a test directory.
	Testdata []string
	// Aliases holds per-directory counts of cross-package aliases (`type/const/var X = pkg.Y`).
	Aliases map[string]int
	// Forwarders holds per-directory counts of one-line forwarding functions.
	Forwarders map[string]int
	// Shims lists every detected cross-package alias and one-line forwarder.
	Shims []ShimItem
	// Strict lists violations that no baseline excuses.
	Strict []Finding
}

// Finding is one violation, located by a slash-separated path relative to
// the scanned root.
type Finding struct {
	Path    string
	Message string
}

func (f Finding) String() string { return f.Path + ": " + f.Message }

// IsTestFile reports whether a file name names a test: a Go _test.go file or
// a front-end *.test.* or *.spec.* file.
func IsTestFile(name string) bool {
	ext := path.Ext(name)
	if !codeExt[ext] {
		return false
	}
	if ext == ".go" {
		return strings.HasSuffix(name, "_test.go")
	}
	stem := strings.TrimSuffix(name, ext)
	return strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec")
}

// Scan walks the tree under root. The root's docs directory and the
// directories named in skipped are not code and are not walked; neither are
// hidden directories.
func Scan(root string) (Report, error) {
	module, err := modulePath(root)
	if err != nil {
		return Report{}, err
	}
	kit := ""
	if module != "" {
		kit = module + "/" + TestKit
	}
	r := Report{
		Counts:     map[string]int{},
		Aliases:    map[string]int{},
		Forwarders: map[string]int{},
	}
	walk := func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		name := d.Name()
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			if skipped[name] || strings.HasPrefix(name, ".") || rel == "docs" {
				return filepath.SkipDir
			}
			if name == "testdata" {
				if path.Base(path.Dir(rel)) != TestDir {
					r.Testdata = append(r.Testdata, rel)
				}
				return filepath.SkipDir
			}
			return nil
		}
		ext := path.Ext(name)
		if !d.Type().IsRegular() || !codeExt[ext] {
			return nil
		}
		dir := path.Dir(rel)
		inTestDir := path.Base(dir) == TestDir
		test := IsTestFile(name)
		switch {
		case inTestDir && test:
			r.Counts[dir]++
			if ext == ".go" {
				if f, ok := checkTestPackage(p, rel); !ok {
					r.Strict = append(r.Strict, f)
				}
			}
		case inTestDir:
			r.Strict = append(r.Strict, Finding{rel, "test 目录只放测试文件；多个包共用的测试辅助代码放进 " + TestKit})
		case test:
			r.Tests = append(r.Tests, rel)
		default:
			r.Counts[dir]++
			if ext == ".go" {
				if kit != "" && rel != Module+"/"+TestKit && !strings.HasPrefix(rel, Module+"/"+TestKit+"/") {
					f, ok, err := checkKitImport(p, rel, kit)
					if err != nil {
						return err
					}
					if !ok {
						r.Strict = append(r.Strict, f)
					}
				}
				shims, err := scanGoShims(p, rel)
				if err != nil {
					return err
				}
				for _, item := range shims {
					r.Shims = append(r.Shims, item)
					if item.Kind == "alias" {
						r.Aliases[dir]++
					} else {
						r.Forwarders[dir]++
					}
				}
			}
		}
		return nil
	}
	if err := filepath.WalkDir(root, walk); err != nil {
		return Report{}, err
	}
	sort.Strings(r.Tests)
	sort.Strings(r.Testdata)
	sortFindings(r.Strict)
	return r, nil
}

// checkTestPackage requires a test file in a test directory to belong to an
// external test package, so that it sees only the exported API.
func checkTestPackage(p, rel string) (Finding, bool) {
	f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.PackageClauseOnly)
	if err != nil {
		return Finding{rel, "无法读取包声明：" + err.Error()}, false
	}
	if !strings.HasSuffix(f.Name.Name, "_test") {
		return Finding{rel, fmt.Sprintf("test 目录里的测试必须是黑盒测试，包名以 _test 结尾（现为 %s）", f.Name.Name)}, false
	}
	return Finding{}, true
}

// checkKitImport forbids a non-test Go file from importing the test kit.
func checkKitImport(p, rel, kit string) (Finding, bool, error) {
	f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
	if err != nil {
		// go build reports a file that does not parse; this check has
		// nothing to add.
		return Finding{}, true, nil
	}
	for _, spec := range f.Imports {
		imp, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return Finding{}, false, fmt.Errorf("%s: import %s: %w", rel, spec.Path.Value, err)
		}
		if imp == kit || strings.HasPrefix(imp, kit+"/") {
			return Finding{rel, "只有测试文件可以导入 " + TestKit}, false, nil
		}
	}
	return Finding{}, true, nil
}

// modulePath reads the module path from backend/go.mod. A tree without it
// has no module and the test-kit rule is not checked.
func modulePath(root string) (string, error) {
	file, err := os.Open(filepath.Join(root, Module, "go.mod"))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "module "); ok {
			return strings.Trim(strings.TrimSpace(rest), `"`), nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("go.mod: no module line")
}

func sortFindings(findings []Finding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Message < findings[j].Message
	})
}
