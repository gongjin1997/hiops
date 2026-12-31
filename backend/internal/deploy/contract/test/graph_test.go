package contract_test

import (
	"slices"
	"testing"

	"hiops/internal/deploy/contract"
)

func TestStepGraphBranchesDisabledAndMemberBoundaries(t *testing.T) {
	g := contract.NewStepGraph([]string{"os", "db"})
	check := func(k string, d []string, disabled bool, want ...string) {
		t.Helper()
		if got := g.Add(k, "jar:"+k, d, disabled); !slices.Equal(got, want) {
			t.Fatalf("%s waits for %v, want %v", k, got, want)
		}
	}
	check("draft", nil, true)
	check("prepare", []string{"draft"}, false, "os", "db")
	check("a", nil, false, "jar:prepare")
	check("b", []string{"prepare"}, false, "jar:prepare")
	if g.EndsAt("jar:b") {
		t.Fatal("branch a still needs a join")
	}
	detached := g.Ends()
	detached[0] = "mutated"
	check("skip", nil, true)
	check("install", []string{"a", "skip", "b"}, false, "jar:a", "jar:b")
	check("verify", nil, false, "jar:install")
	if got := g.Ends(); !slices.Equal(got, []string{"jar:verify"}) || !g.EndsAt("jar:verify") || g.EndsAt("jar:install") {
		t.Fatal(got)
	}
}
