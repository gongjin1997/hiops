package operation_test

import (
	"context"
	"os/user"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

func TestOperationResultEqualWithOptionalExitCode(t *testing.T) {
	z1, z2, c42 := 0, 0, 42
	a := agentproto.OperationResult{Success: true, ExitCode: &z1, Message: "ok"}
	b := agentproto.OperationResult{Success: true, ExitCode: &z2, Message: "ok"}
	c := agentproto.OperationResult{Success: true, Message: "ok"}
	d := agentproto.OperationResult{Success: false, ExitCode: &c42, Message: "fail"}
	if !a.Equal(b) {
		t.Fatal("same exitCode value must compare equal")
	}
	if a.Equal(c) || c.Equal(a) {
		t.Fatal("present exitCode must not equal absent exitCode")
	}
	if a.Equal(d) {
		t.Fatal("different exitCode must not compare equal")
	}
}

func TestRegisteredRunscriptOptionalExitCodeSemantics(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{}
	entry := func(name, content string) agentproto.SignedScriptEntry {
		bodies["s-"+name] = content
		return agentproto.SignedScriptEntry{
			ScriptRevision: 1, ScriptID: "s-" + name, ScriptName: name, Environment: "prod",
			ExecuteUser: currentUser.Username, ScriptType: "shell",
		}
	}
	longSrc := "echo first line\ni=0\nwhile [ $i -lt 4000 ]; do echo \"copy file $i\"; i=$((i+1)); done\necho 'port 6379 already in use'\nexit 7\n"
	entries := []agentproto.SignedScriptEntry{
		entry("ok", "echo ok\nexit 0\n"),
		entry("fail42", "echo fail42\nexit 42\n"),
		entry("sleep", "sleep 5\n"),
		entry("long", longSrc),
	}
	a := registeredScripts(t, bodies, entries...)
	run := func(ctx context.Context, script agentproto.SignedScriptEntry, timeout int) agentproto.OperationResult {
		res, _ := a.ApplyBasicOperation(ctx, &agentproto.OperationWork{
			Kind: "runscript", Environment: script.Environment, User: script.ExecuteUser, Timeout: timeout,
			ScriptBinding: agentproto.BindScript(script.ScriptID, script.ScriptRevision, script.ScriptType, script.Digest),
		})
		return res
	}

	// 1. Normal exit 0 -> Success=true, ExitCode=0.
	resOK := run(context.Background(), entries[0], 10)
	if !resOK.Success || resOK.Canceled || resOK.ExitCode == nil || *resOK.ExitCode != 0 {
		t.Fatalf("exit 0 result = %+v, want Success=true ExitCode=0", resOK)
	}

	// 2. Normal exit 42 -> Success=false, ExitCode=42.
	res42 := run(context.Background(), entries[1], 10)
	if res42.Success || res42.Canceled || res42.ExitCode == nil || *res42.ExitCode != 42 {
		t.Fatalf("exit 42 result = %+v, want Success=false ExitCode=42", res42)
	}

	// 3. Timeout -> Success=false, ExitCode MUST be nil (never guess 1).
	tctx, cancelTimeout := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancelTimeout()
	resTimeout := run(tctx, entries[2], 1)
	if resTimeout.Success || resTimeout.Canceled || resTimeout.ExitCode != nil {
		t.Fatalf("timeout result = %+v, want Success=false ExitCode=nil", resTimeout)
	}

	// 4. Canceled -> Canceled=true, ExitCode MUST be nil.
	cctx, cancelNow := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancelNow()
	}()
	resCancel := run(cctx, entries[2], 5)
	if resCancel.Success || !resCancel.Canceled || resCancel.ExitCode != nil {
		t.Fatalf("cancel result = %+v, want Canceled=true ExitCode=nil", resCancel)
	}

	// 5. Unregistered / never started -> Success=false, ExitCode MUST be nil.
	resUnreg := run(context.Background(), entry("unknown", "not-registered"), 5)
	if resUnreg.Success || resUnreg.Canceled || resUnreg.ExitCode != nil {
		t.Fatalf("unregistered result = %+v, want Success=false ExitCode=nil", resUnreg)
	}

	// 6. 输出很长时开头和结尾都在，原因不会被截掉，整段仍在平台收下的长度之内。
	resLong := run(context.Background(), entries[3], 20)
	if resLong.ExitCode == nil || *resLong.ExitCode != 7 || len(resLong.Message) > 8192 ||
		!strings.Contains(resLong.Message, "first line\ncopy file 0\n") ||
		!strings.HasSuffix(resLong.Message, "copy file 3999\nport 6379 already in use") ||
		strings.Count(resLong.Message, "中间省略") != 1 {
		t.Fatalf("long output kept %d bytes, exit %v, message %q", len(resLong.Message), resLong.ExitCode, resLong.Message)
	}
}
