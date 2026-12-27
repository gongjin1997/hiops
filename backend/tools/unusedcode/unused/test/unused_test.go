package unused_test

import (
	"slices"
	"testing"

	"hiops/tools/unusedcode/unused"
)

func TestOnlyTestSeamsAndProtectiveMethodsMayBeUnreachable(t *testing.T) {
	names := []string{"Open", "OpenForTest", "Store.Open", "Store.OpenForTest", "FakeForTest.Open", "Secret.String", "String"}
	var funcs []unused.Func
	for _, name := range names {
		funcs = append(funcs, unused.Func{Name: name, Position: unused.Position{File: "a.go", Line: 3}})
	}
	got := unused.Functions([]unused.Package{{Path: "hiops/a", Funcs: funcs}})
	want := []string{"a.go:3 没有程序用到 Open", "a.go:3 没有程序用到 Store.Open", "a.go:3 没有程序用到 String"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPackagesNobodyImports(t *testing.T) {
	got := unused.Packages(
		[]string{"hiops/cmd/hiops", "hiops/internal/a", "hiops/internal/old", "hiops/internal/testkit/db"},
		[]string{"fmt", "hiops/cmd/hiops", "hiops/internal/a"},
	)
	if !slices.Equal(got, []string{"hiops/internal/old 没有程序引用这个包"}) {
		t.Fatalf("got %q", got)
	}
}
