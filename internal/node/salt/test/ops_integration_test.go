//go:build saltintegration

package salt_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"hiops/internal/node/salt"
)

//go:embed testdata/salt_ops_integration.py
var saltOpsIntegrationRunner []byte

const (
	opsScriptSource = "salt://script/ops-proof/hello.sh"
	opsScriptBody   = "#!/bin/sh\necho \"SALT_SCRIPT:$1:$HIOPS_PARAM\"\n"
	opsCollectPath  = "/opt/hiops/files/salt-ops/collected.bin"
	opsCollectBody  = "salt-push-payload\x00\x01\x02\n"
)

func runSaltOpsIntegration(t *testing.T) {
	t.Helper()
	archive := os.Getenv("HIOPS_TEST_SALT_3008_6_ARCHIVE")
	if archive == "" {
		t.Fatal("saltintegration requires HIOPS_TEST_SALT_3008_6_ARCHIVE")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-", "--archive", archive, "--test-binary", executable}
	if image := os.Getenv("HIOPS_TEST_SALT_3008_6_IMAGE"); image != "" {
		args = append(args, "--image", image)
	}
	child := exec.CommandContext(t.Context(), "python3", args...)
	child.Cancel = func() error { return child.Process.Signal(syscall.SIGTERM) }
	child.WaitDelay = 10 * time.Second
	child.Stdin = bytes.NewReader(saltOpsIntegrationRunner)
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated Salt ops integration failed: %v\n%s", err, output)
	}
	t.Logf("isolated Salt ops integration\n%s", output)
}

func TestSaltOpsReal30086(t *testing.T) {
	filename := os.Getenv("HIOPS_TEST_SALT_OPS_CONFIG")
	if filename == "" {
		runSaltOpsIntegration(t)
		return
	}
	requireSaltFileTestContainer(t, filename)
	var cfg struct{ BaseURL, Username, Password, MinionID, ScriptDigest, CollectDigest string }
	data, err := os.ReadFile(filename)
	if err != nil || json.Unmarshal(data, &cfg) != nil || cfg.BaseURL != "https://127.0.0.1:8443" || cfg.MinionID != fileTestMinion {
		t.Fatal("invalid isolated Salt ops fixture")
	}
	backend, target := fileTestTarget(t, cfg.BaseURL, cfg.Username, cfg.Password)
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Second)
	defer stop()

	waitScript := func(job salt.SaltFileJob, scopeKey string) salt.SaltScriptResult {
		t.Helper()
		for range 30 {
			res, err := backend.LookupRegisteredScript(ctx, target, job, scopeKey)
			if err != nil {
				t.Fatalf("lookup script: %v", err)
			}
			if res.State != salt.SaltFilePending {
				return res
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("script job timed out")
		return salt.SaltScriptResult{}
	}

	// 1. Built-in read-only check
	job, err := backend.SubmitRegisteredScript(ctx, target, salt.SaltScriptRequest{BuiltinCheck: "uname -s", Timeout: 30})
	if err != nil {
		t.Fatalf("builtin check submit: %v", err)
	}
	res := waitScript(job, "check:uname -s")
	if res.State != salt.SaltFileSucceeded || res.RetCode != 0 || strings.TrimSpace(res.Stdout) != "Linux" {
		t.Fatalf("builtin check result: %+v", res)
	}

	// 2. Registered shell script via stdin + named env parameters + stderr
	shellScript := "echo \"SHELL:$MY_KEY\"; echo \"WARN\" >&2\n"
	shellSum := sha256.Sum256([]byte(shellScript))
	shellDigest := hex.EncodeToString(shellSum[:])
	job, err = backend.SubmitRegisteredScript(ctx, target, salt.SaltScriptRequest{
		ScriptType: "shell", Script: shellScript, Digest: shellDigest,
		Timeout: 30, Env: map[string]string{"MY_KEY": "v96-ok"},
	})
	if err != nil {
		t.Fatalf("shell script submit: %v", err)
	}
	res = waitScript(job, "digest:"+shellDigest)
	if res.State != salt.SaltFileSucceeded || res.RetCode != 0 || strings.TrimSpace(res.Stdout) != "SHELL:v96-ok" || strings.TrimSpace(res.Stderr) != "WARN" {
		t.Fatalf("shell script result: %+v", res)
	}

	// 3. Registered python3 script returning non-zero exit code
	pyScript := "import os, sys\nprint('PY:' + os.environ['PY_ARG'])\nsys.exit(7)\n"
	pySum := sha256.Sum256([]byte(pyScript))
	pyDigest := hex.EncodeToString(pySum[:])
	job, err = backend.SubmitRegisteredScript(ctx, target, salt.SaltScriptRequest{
		ScriptType: "python3", Script: pyScript, Digest: pyDigest,
		Timeout: 30, Env: map[string]string{"PY_ARG": "fail-check"},
	})
	if err != nil {
		t.Fatalf("python script submit: %v", err)
	}
	res = waitScript(job, "digest:"+pyDigest)
	if res.State != salt.SaltFileFailed || res.RetCode != 7 || strings.TrimSpace(res.Stdout) != "PY:fail-check" {
		t.Fatalf("python script result: %+v", res)
	}

	// 4. cmd.script with salt://script/... + cp.hash_file digest verification (both async and sync)
	gotDigest, err := backend.SourceScriptDigest(ctx, target, opsScriptSource)
	if err != nil || gotDigest != cfg.ScriptDigest {
		t.Fatalf("source script digest: %q want %q (%v)", gotDigest, cfg.ScriptDigest, err)
	}
	if _, err := backend.SubmitRegisteredScript(ctx, target, salt.SaltScriptRequest{
		Source: opsScriptSource, Digest: strings.Repeat("0", 64), Timeout: 30,
	}); !errors.Is(err, salt.ErrSaltFileSourceMismatch) {
		t.Fatalf("tampered digest not rejected: %v", err)
	}
	job, err = backend.SubmitRegisteredScript(ctx, target, salt.SaltScriptRequest{
		Source: opsScriptSource, Digest: cfg.ScriptDigest, Args: "argA", Env: map[string]string{"HIOPS_PARAM": "async96"}, Timeout: 30,
	})
	if err != nil {
		t.Fatalf("cmd.script async submit: %v", err)
	}
	res = waitScript(job, "source:"+opsScriptSource+":"+cfg.ScriptDigest)
	if res.State != salt.SaltFileSucceeded || res.RetCode != 0 || strings.TrimSpace(res.Stdout) != "SALT_SCRIPT:argA:async96" {
		t.Fatalf("cmd.script async result: %+v", res)
	}
	syncRes, err := backend.RunRegisteredScriptSync(ctx, target, salt.SaltScriptRequest{
		Source: opsScriptSource, Digest: cfg.ScriptDigest, Args: "argB", Env: map[string]string{"HIOPS_PARAM": "sync96"}, Timeout: 30,
	})
	if err != nil || syncRes.State != salt.SaltFileSucceeded || strings.TrimSpace(syncRes.Stdout) != "SALT_SCRIPT:argB:sync96" {
		t.Fatalf("cmd.script sync result: %+v %v", syncRes, err)
	}

	// 5. Reverse file collection (CollectRegisteredFile + SHA-256 verification + symlink/FIFO rejection)
	collected, collectSum, err := backend.CollectRegisteredFile(ctx, target, opsCollectPath)
	if err != nil || string(collected) != opsCollectBody || collectSum != cfg.CollectDigest {
		t.Fatalf("collect file: len=%d sum=%s err=%v", len(collected), collectSum, err)
	}
	if _, _, err := backend.CollectRegisteredFile(ctx, target, "/opt/hiops/files/salt-ops/linked.bin"); !errors.Is(err, salt.ErrSaltFileInvalid) {
		t.Fatalf("symlink collect not rejected: %v", err)
	}
	if _, _, err := backend.CollectRegisteredFile(ctx, target, "/opt/hiops/files/salt-ops/pipe.bin"); !errors.Is(err, salt.ErrSaltFileInvalid) {
		t.Fatalf("fifo collect not rejected: %v", err)
	}

	// 6. cp.push (local_async) + jobs.lookup_jid -> Master cachedir file verified
	pushJob, err := backend.SubmitRegisteredPush(ctx, target, opsCollectPath)
	if err != nil {
		t.Fatalf("cp.push submit: %v", err)
	}
	var pushResult salt.SaltFileResult
	for range 30 {
		pushResult, err = backend.LookupRegisteredPush(ctx, target, pushJob, opsCollectPath)
		if err != nil {
			t.Fatalf("cp.push lookup: %v", err)
		}
		if pushResult != salt.SaltFilePending {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if pushResult != salt.SaltFileSucceeded {
		t.Fatalf("cp.push result: %s", pushResult)
	}
	pushedFile, err := os.ReadFile("/run/salt-proof/master/cache/minions/" + fileTestMinion + "/files" + opsCollectPath)
	if err != nil || string(pushedFile) != opsCollectBody {
		t.Fatalf("master received pushed file mismatch: err=%v len=%d", err, len(pushedFile))
	}

	// 7. Read-only inventory scan (grains.item + status.diskusage)
	inv, err := backend.ScanHostInventory(ctx, target)
	if err != nil || inv.OSInfo == "" || inv.CPU < 1 || inv.MemoryMB < 1 || inv.DiskGB < 1 || inv.Uname == "" {
		t.Fatalf("host inventory scan: %+v err=%v", inv, err)
	}
}
