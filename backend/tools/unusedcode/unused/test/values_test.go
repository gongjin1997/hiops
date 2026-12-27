package unused_test

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"golang.org/x/tools/go/packages"

	"hiops/tools/unusedcode/unused"
)

// check type-checks one source file the way the tool loads a package.
func check(t *testing.T, source string) []*packages.Package {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "a.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	pkg, err := (&types.Config{Importer: importer.Default()}).Check("hiops/internal/a", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	return []*packages.Package{{PkgPath: pkg.Path(), Types: pkg, Fset: fset, Syntax: []*ast.File{file}, TypesInfo: info}}
}

func TestValuesNobodyUses(t *testing.T) {
	got := unused.Values(check(t, `package a

const (
	kept = 1
	old  = 2
)

var spare, count = 0, kept

var _ = count
`))
	want := []string{"a.go:5 没有程序用到 a.old", "a.go:8 没有程序用到 a.spare"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestParametersThatNeverChange(t *testing.T) {
	got := unused.Values(check(t, `package a

type box[T any] struct{}

func (*box[T]) put(value T, strict bool) {}

type writer interface{ write(name string, force bool) }
type file struct{}

func (file) write(name string, force bool) {}

func load(path string, cache []int, lower bool, limit int) {}
func both(on bool)                                       {}
func passed(on bool)                                     {}
func seam(on bool)                                       {}
func openForTest(on bool)                                {}
func names(first string, more ...string)                 {}

func use(on bool, w writer) {
	load("a", nil, false, 10)
	load("b", nil, false, 10)
	both(true)
	both(false)
	passed(true)
	seam(true)
	_ = seam
	openForTest(true)
	names("x")
	names("y", "")
	(&box[int]{}).put(1, true)
	(&box[string]{}).put("", true)
	file{}.write("a", true)
	w.write("", false)
	use(on, w)
}
`))
	want := []string{
		"a.go:12 a.load(cache) 每次调用都传 nil：去掉参数和走不到的分支",
		"a.go:12 a.load(lower) 每次调用都传 false：去掉参数和走不到的分支",
		"a.go:14 a.passed(on) 每次调用都传 true：去掉参数和走不到的分支",
		"a.go:5 a.box[T].put(strict) 每次调用都传 true：去掉参数和走不到的分支",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
