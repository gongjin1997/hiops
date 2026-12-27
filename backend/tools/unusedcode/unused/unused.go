// Package unused finds functions that no program in cmd or tools can reach,
// packages that no program imports, constants and variables nothing refers to,
// and parameters that always get the same true, false, nil or "". Tests do not count as use: code that only
// tests need carries ForTest in its name or lives under testkit.
package unused

import (
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

// programs are the entry points whose reach is measured.
var programs = []string{"./cmd/...", "./tools/..."}

// Package is one entry of `deadcode -json`.
type Package struct {
	Path  string
	Funcs []Func
}

// Func is an unreachable function.
type Func struct {
	Name      string
	Position  Position
	Generated bool
}

// Position is where the function starts.
type Position struct {
	File string
	Line int
}

// protective are methods that keep a secret or a wrong value out of a log or a
// response when somebody prints the type by mistake. Nothing has to call them.
var protective = []string{"Error", "Format", "GoString", "LogValue", "MarshalJSON", "MarshalText", "String"}

// Allowed reports whether an unreachable function may stay.
func Allowed(name string) bool {
	owner, method, isMethod := strings.Cut(name, ".")
	if !isMethod {
		return strings.HasSuffix(owner, "ForTest")
	}
	return strings.HasSuffix(owner, "ForTest") || strings.HasSuffix(method, "ForTest") || slices.Contains(protective, method)
}

// Functions lists the unreachable functions that may not stay.
func Functions(found []Package) []string {
	var out []string
	for _, pkg := range found {
		for _, fn := range pkg.Funcs {
			if !Allowed(fn.Name) {
				out = append(out, fmt.Sprintf("%s:%d 没有程序用到 %s", fn.Position.File, fn.Position.Line, fn.Name))
			}
		}
	}
	return out
}

// Packages lists the packages outside testkit that no program imports. all has
// one import path per entry, used the paths a program is built from.
func Packages(all, used []string) []string {
	var out []string
	for _, path := range all {
		if !slices.Contains(used, path) && !testkit(path) {
			out = append(out, path+" 没有程序引用这个包")
		}
	}
	return out
}

func testkit(path string) bool { return slices.Contains(strings.Split(path, "/"), "testkit") }

// Run checks the module in the current directory and returns the exit code.
func Run(stdout, stderr io.Writer) int {
	var found []Package
	raw, err := output(append([]string{"tool", "deadcode", "-json"}, programs...)...)
	if err == nil {
		err = json.Unmarshal(raw, &found)
	}
	var all, used []byte
	if err == nil {
		// A directory with only tests has no GoFiles and is not a package to keep or drop.
		all, err = output(append([]string{"list", "-f", "{{if .GoFiles}}{{.ImportPath}}{{end}}", "./internal/..."}, programs...)...)
	}
	if err == nil {
		used, err = output(append([]string{"list", "-deps"}, programs...)...)
	}
	var sources []*packages.Package
	if err == nil {
		sources, err = load()
	}
	if err != nil {
		fmt.Fprintf(stderr, "unusedcode: %v\n", err)
		return 2
	}
	problems := append(Functions(found), Packages(strings.Fields(string(all)), strings.Fields(string(used)))...)
	problems = append(problems, Values(sources)...)
	for _, problem := range problems {
		fmt.Fprintln(stderr, problem)
	}
	if len(problems) > 0 {
		fmt.Fprintf(stderr, "没用的代码 %d 处：删掉，或者在只给测试用时把名字写成 …ForTest（开发指南「不留没用的东西」）\n", len(problems))
		return 1
	}
	fmt.Fprintln(stdout, "没有程序用不到的 Go 代码")
	return 0
}

func output(args ...string) ([]byte, error) {
	raw, err := exec.Command("go", args...).Output()
	if exit, ok := err.(*exec.ExitError); ok {
		return nil, fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, exit.Stderr)
	}
	return raw, err
}
