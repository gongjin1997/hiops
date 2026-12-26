package operation_test

import (
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/agentproto"
)

func TestRegisteredScriptAccountEnvironment(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "identity.sh")
	src := `printf '%s\n' "$USER" "$LOGNAME" "$HOME" "$PWD"`
	if err := os.WriteFile(file, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(name string) (string, error) {
		t.Helper()
		record := registeredOperation{Application: "demo", Environment: "stage", User: name, Type: "shell", Digest: agentproto.ScriptContentDigest(src), File: file}
		b, err := json.Marshal([]registeredOperation{record})
		if err != nil {
			t.Fatal(err)
		}
		config := filepath.Join(dir, "registration.json")
		if err = os.WriteFile(config, b, 0600); err != nil {
			t.Fatal(err)
		}
		a := newTestAgent(Options{Root: dir, OperationsFile: config}, "", nil)
		return a.RunRegisteredOperationForTest(t.Context(), &agentproto.OperationWork{Kind: "runscript", Application: "demo", Environment: "stage", User: name, ScriptType: "shell", ScriptDigest: record.Digest, Timeout: 10})
	}
	cwd := current.HomeDir
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		cwd = "/"
	}
	got, err := run(current.Username)
	if err != nil || got != strings.Join([]string{current.Username, current.Username, current.HomeDir, cwd}, "\n") {
		t.Fatal("incorrect child identity, environment or working directory", err)
	}
	if _, err = run("p611-absent-system-account"); err == nil || !strings.Contains(err.Error(), "节点上没有执行账号") {
		t.Fatal("missing account was not rejected")
	}
	if os.Geteuid() != 0 {
		if _, err = run("root"); err == nil || !strings.Contains(err.Error(), "节点程序以") {
			t.Fatal("unprivileged agent accepted another user")
		}
	}
}
