package upgrader_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpgraderVersionIsOffline(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "hiops-upgrader")
	flags := "-X hiops/internal/httpx.BuildVersion=0.9.0 -X hiops/internal/httpx.BuildTime=2026-12-22T00:00:00Z"
	if out, err := exec.Command("go", "build", "-ldflags", flags, "-o", bin, "..").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	for _, flag := range []string{"version", "--version"} {
		cmd := exec.Command(bin, flag)
		cmd.Dir = dir
		cmd.Env = []string{"HIOPS_CONFIG_FILE=" + filepath.Join(dir, "missing.yaml")}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "程序版本: 0.9.0\n构建时间: 2026-12-22T00:00:00Z\n") {
			t.Fatalf("%s: %v %s", flag, err, out)
		}
	}
}
