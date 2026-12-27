package sampleproduct_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

// A developer may be running tests on two branches. The older agent directory
// contains only a random number, not a PID. Its agent can still be in use.
func TestAgentBuildCleanupKeepsParallelWorktrees(t *testing.T) {
	if os.Getenv("HIOPS_TEST_BUILD_CHILD") == "1" {
		if _, err := os.Stat(sampleproduct.BuildAgentBinary(t)); err != nil {
			t.Fatal(err)
		}
		return
	}
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	build := func(tag string) string {
		dir := filepath.Join(root, "hiops-sample-agent-bin-"+tag)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "hiops-agent")
		if err := os.WriteFile(path, []byte("in use"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// Use a real, reaped PID for the stale build.
	owner := exec.CommandContext(t.Context(), "go", "version")
	if err := owner.Run(); err != nil {
		t.Fatal(err)
	}
	id := strconv.Itoa(owner.Process.Pid)
	stale := build(id + "-123")
	keep := []string{build(id), build(strconv.Itoa(os.Getpid()) + "-456"), build(id + "-notes")}
	// BuildAgentBinary runs once per process, independent of test order.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAgentBuildCleanupKeepsParallelWorktrees$")
	cmd.Env = append(os.Environ(), "HIOPS_TEST_BUILD_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Dir(stale)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale agent build remains: %v", err)
	}
	for _, path := range keep {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("removed another build: %v", err)
		}
	}
}
