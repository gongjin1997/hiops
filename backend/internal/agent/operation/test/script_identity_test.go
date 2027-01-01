package operation_test

import (
	"os"
	"os/user"
	"strings"
	"testing"

	"hiops/internal/agentproto"
)

func TestRegisteredScriptAccountEnvironment(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	src := `printf '%s\n' "$USER" "$LOGNAME" "$HOME" "$PWD"`
	run := func(name string) (string, error) {
		t.Helper()
		a := registeredScripts(t, map[string]string{"identity": src}, agentproto.SignedScriptEntry{ScriptRevision: 1, ScriptID: "identity", ScriptName: "identity", Environment: "stage", ExecuteUser: name, ScriptType: "shell"})
		return a.RunRegisteredOperationForTest(t.Context(), &agentproto.OperationWork{Kind: "runscript", Environment: "stage", User: name, ScriptBinding: agentproto.BindScript("identity", 1, "shell", agentproto.ScriptContentDigest(src)), Timeout: 10})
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
