package hostaction_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
)

func extractAccountLocatorHelper(t *testing.T, script string) string {
	t.Helper()
	start := strings.Index(script, "_hiops_find_account_cmd() {")
	if start < 0 {
		t.Fatalf("compiled account script missing _hiops_find_account_cmd helper:\n%s", script)
	}
	end := strings.Index(script[start:], "\n}")
	if end < 0 {
		t.Fatalf("malformed _hiops_find_account_cmd helper:\n%s", script)
	}
	return script[start : start+end+2]
}

// TestW04AccountCommandCompilationAndPosixResolution verifies minimal command
// resolution for the five controlled built-in account actions (six Linux tools)
// under restricted PATH=/usr/bin:/bin without widening Agent PATH, relying on
// symlinks, or mutating any host OS account.
func TestW04AccountCommandCompilationAndPosixResolution(t *testing.T) {
	accountCases := []struct {
		name      string
		point     contract.Document
		wantTools []string
	}{
		{
			name:      "addGroup-with-gid",
			point:     contract.Document{"stepType": "addGroup", "execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops", "gid": "2001"},
			wantTools: []string{"groupadd"},
		},
		{
			name:      "addGroup-no-gid",
			point:     contract.Document{"stepType": "addGroup", "execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops"},
			wantTools: []string{"groupadd"},
		},
		{
			name:      "delGroup",
			point:     contract.Document{"stepType": "delGroup", "execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops"},
			wantTools: []string{"groupdel"},
		},
		{
			name:      "addUser",
			point:     contract.Document{"stepType": "addUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops", "password": "provided"},
			wantTools: []string{"chpasswd", "useradd"},
		},
		{
			name:      "delUser",
			point:     contract.Document{"stepType": "delUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser"},
			wantTools: []string{"userdel"},
		},
		{
			name:      "updateUser-both",
			point:     contract.Document{"stepType": "updateUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops", "password": "provided"},
			wantTools: []string{"usermod", "chpasswd"},
		},
		{
			name:      "updateUser-group-only",
			point:     contract.Document{"stepType": "updateUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops"},
			wantTools: []string{"usermod"},
		},
		{
			name:      "updateUser-pass-only",
			point:     contract.Document{"stepType": "updateUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "password": "provided"},
			wantTools: []string{"chpasswd"},
		},
	}

	compiledByCase := map[string]string{}
	for _, tc := range accountCases {
		t.Run(tc.name, func(t *testing.T) {
			newScript, err := step.CompileRegisteredAction(tc.point)
			if err != nil {
				t.Fatalf("CompileRegisteredAction: %v", err)
			}
			compiledByCase[tc.name] = newScript

			// New registered script uses POSIX prologue, locator helper, never widens PATH, never inlines password.
			if !strings.HasPrefix(newScript, "set -eu\n") {
				t.Fatalf("new script must start with POSIX set -eu:\n%s", newScript)
			}
			if strings.Contains(newScript, "PATH=") {
				t.Fatalf("new script must not mutate/widen PATH:\n%s", newScript)
			}
			if !strings.Contains(newScript, "_hiops_find_account_cmd") || !strings.Contains(newScript, "/usr/sbin /sbin /usr/bin /bin") {
				t.Fatalf("new script missing controlled sbin locator:\n%s", newScript)
			}
			if strings.Contains(newScript, "provided") {
				t.Fatalf("new script leaked password placeholder literal:\n%s", newScript)
			}
			for _, tool := range tc.wantTools {
				wantCall := "_hiops_find_account_cmd " + tool
				if !strings.Contains(newScript, wantCall) {
					t.Fatalf("new script missing %q:\n%s", wantCall, newScript)
				}
			}

			// POSIX /bin/sh syntax check under restricted PATH=/usr/bin:/bin.
			shCheck := osexec.Command("/bin/sh", "-n")
			shCheck.Stdin = strings.NewReader(newScript)
			shCheck.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
			if out, err := shCheck.CombinedOutput(); err != nil {
				t.Fatalf("/bin/sh -n failed: %v (%s)", err, string(out))
			}
		})
	}

	// File steps do not use the account command locator.
	for _, a := range actions()[:5] {
		raw, _ := json.Marshal(a["config"])
		var m contract.Document
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m["stepType"] = a["type"]
		fileScript, err := step.CompileRegisteredAction(m)
		if err != nil {
			t.Fatalf("CompileRegisteredAction(%v): %v", a["type"], err)
		}
		if strings.Contains(fileScript, "_hiops_find_account_cmd") {
			t.Fatalf("file step %v should not include account command locator", a["type"])
		}
	}

	// Real /bin/sh -s execution under strict PATH=/usr/bin:/bin:
	//    Verify _hiops_find_account_cmd locates every one of the 6 tools installed on the host
	//    (typically in /usr/sbin) WITHOUT any symlink in /usr/bin, and fails with exit 127 when missing.
	helper := extractAccountLocatorHelper(t, compiledByCase["addUser"])
	for _, tool := range []string{"groupadd", "groupdel", "useradd", "userdel", "usermod", "chpasswd"} {
		expectedDir := ""
		for _, dir := range []string{"/usr/sbin", "/sbin", "/usr/bin", "/bin"} {
			if fi, err := os.Stat(filepath.Join(dir, tool)); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
				expectedDir = dir
				break
			}
		}
		if expectedDir == "" {
			t.Fatalf("host missing expected Linux account tool %q in /usr/sbin:/sbin:/usr/bin:/bin", tool)
		}
		cmd := osexec.Command("/bin/sh", "-s")
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
		cmd.Stdin = strings.NewReader("set -eu\n" + helper + "\n_hiops_find_account_cmd " + tool + "\n")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("locator failed for %q under PATH=/usr/bin:/bin: %v (%s)", tool, err, string(out))
		}
		wantPath := filepath.Join(expectedDir, tool)
		if strings.TrimSpace(string(out)) != wantPath {
			t.Fatalf("locator for %q = %q, want %q", tool, strings.TrimSpace(string(out)), wantPath)
		}
	}

	// Missing-tool explicit failure & pre-mutation stop across all 5 account step shapes (ZERO host OS writes):
	//    Use isolated fake getent/id in t.TempDir() + substituted guaranteed-missing tool names so no OS tool ever executes.
	fakeBin := t.TempDir()
	writeStub := func(name, body string) {
		t.Helper()
		p := filepath.Join(fakeBin, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// getent/id exit 1 ("absent") for addGroup/addUser, and separate fakeBinPresent where they exit 0 ("present") for delGroup/delUser.
	writeStub("getent", "exit 1")
	writeStub("id", "exit 1")
	fakeBinPresent := t.TempDir()
	for _, n := range []string{"getent", "id"} {
		if err := os.WriteFile(filepath.Join(fakeBinPresent, n), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	missingCases := []struct {
		caseKey     string
		replaceTool string
		missingName string
		pathEnv     string
		extraEnv    []string
	}{
		{"addGroup-with-gid", "groupadd", "hiops_missing_groupadd", fakeBin + ":/usr/bin:/bin", nil},
		{"delGroup", "groupdel", "hiops_missing_groupdel", fakeBinPresent + ":/usr/bin:/bin", nil},
		{"addUser", "chpasswd", "hiops_missing_chpasswd", fakeBin + ":/usr/bin:/bin", []string{"HIOPS_BUILTIN_SECRET_PASS=never-used"}},
		{"addUser", "useradd", "hiops_missing_useradd", fakeBin + ":/usr/bin:/bin", []string{"HIOPS_BUILTIN_SECRET_PASS=never-used"}},
		{"delUser", "userdel", "hiops_missing_userdel", fakeBinPresent + ":/usr/bin:/bin", nil},
		{"updateUser-both", "usermod", "hiops_missing_usermod", "/usr/bin:/bin", []string{"HIOPS_BUILTIN_SECRET_PASS=never-used"}},
		{"updateUser-both", "chpasswd", "hiops_missing_chpasswd", "/usr/bin:/bin", []string{"HIOPS_BUILTIN_SECRET_PASS=never-used"}},
	}
	for _, mc := range missingCases {
		mutated := strings.Replace(compiledByCase[mc.caseKey], "_hiops_find_account_cmd "+mc.replaceTool, "_hiops_find_account_cmd "+mc.missingName, 1)
		if mutated == compiledByCase[mc.caseKey] {
			t.Fatalf("failed to substitute %s in %s", mc.replaceTool, mc.caseKey)
		}
		cmd := osexec.Command("/bin/sh", "-s")
		cmd.Env = append([]string{"PATH=" + mc.pathEnv, "LC_ALL=C"}, mc.extraEnv...)
		cmd.Stdin = strings.NewReader(mutated)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()
		var exitErr *osexec.ExitError
		if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 127 {
			t.Fatalf("%s missing %s: err=%v stdout=%q stderr=%q, want exit 127", mc.caseKey, mc.replaceTool, runErr, stdout.String(), stderr.String())
		}
		wantErr := "missing required account command: " + mc.missingName
		if !strings.Contains(stderr.String(), wantErr) || stdout.Len() != 0 {
			t.Fatalf("%s missing %s: stderr=%q stdout=%q, want %q and empty stdout", mc.caseKey, mc.replaceTool, stderr.String(), stdout.String(), wantErr)
		}
		if strings.Contains(stderr.String(), "never-used") {
			t.Fatalf("%s leaked password into stderr", mc.caseKey)
		}
	}

	// Closed-set, idempotent, secret-free hostaction.Project for all 6 missing account commands.
	const wantMissingAcct = "主机操作失败：目标节点缺少所需的系统账号管理工具，请确认 /usr/sbin 或 /sbin 下对应工具可用"
	for _, tool := range []string{"groupadd", "groupdel", "useradd", "userdel", "usermod", "chpasswd"} {
		raw := "节点运维脚本失败 missing required account command: " + tool + " " + private + secret
		first := hostaction.Project(agentproto.OperationResult{Message: raw})
		if first.Success || first.Canceled || first.Message != wantMissingAcct {
			t.Fatalf("Project(%q) = %+v, want %q", tool, first, wantMissingAcct)
		}
		clean(t, []byte(first.Message))
		if second := hostaction.Project(first); !first.Equal(second) {
			t.Fatalf("Project not idempotent for %q: first=%+v second=%+v", tool, first, second)
		}
	}
	if nonMissing := hostaction.Project(agentproto.OperationResult{Message: "missing required account command: arbitrary " + secret}); nonMissing.Message != "主机操作失败" {
		t.Fatalf("unknown command name must stay generic failure, got %+v", nonMissing)
	}
}

func TestW04AccountRegistrationAndRevocationPostgres(t *testing.T) {
	f := setup(t, true)
	accountActs := actions()[5:7]
	registered := f.register(accountActs)
	record := registered[1]
	digests := []string{registered[0].Digest, record.Digest}

	addUserAct := accountActs[1]
	addUserTpl := f.api("tpl-adduser", "POST", "templates", doc{"name": "adduser", "version": "1.0", "steps": []doc{addUserAct}}, 201)
	addUserBody := doc{"templateId": addUserTpl["id"], "templateVersion": "1.0"}

	// Wrong execute_user -> 422.
	f.sql(`UPDATE ops_scripts SET execute_user='other' WHERE id=$1`, record.ID)
	f.api("account-wrong-user", "POST", "stacks", addUserBody, 422)
	f.sql(`UPDATE ops_scripts SET execute_user='runner' WHERE id=$1`, record.ID)

	// Extra param_rules -> 422.
	f.sql(`UPDATE ops_scripts SET param_rules='{"HIOPS_BUILTIN_SECRET_PASS":".+","EXTRA":".+"}'::jsonb WHERE id=$1`, record.ID)
	f.api("account-extra-rule", "POST", "stacks", addUserBody, 422)
	f.sql(`UPDATE ops_scripts SET param_rules='{"HIOPS_BUILTIN_SECRET_PASS":".+"}'::jsonb WHERE id=$1`, record.ID)

	// Duplicate approved registration -> 422.
	duplicate := f.registerScript("account-adduser-dup", record.Content, true)
	f.api("account-dup", "POST", "stacks", addUserBody, 422)
	f.sql(`DELETE FROM ops_scripts WHERE id=$1`, duplicate.ID)

	// Tampered content (digest mismatch) -> 422.
	f.sql(`UPDATE ops_scripts SET content=content || E'\n# tampered' WHERE id=$1`, record.ID)
	f.api("account-tampered", "POST", "stacks", addUserBody, 422)
	f.sql(`UPDATE ops_scripts SET content=$2 WHERE id=$1`, record.ID, record.Content)

	// Script risk pattern blocks registration -> 422.
	f.sql(`INSERT INTO config_dictionaries(id,namespace,parent_code,code,name,value,ext_value1,order_num)
 VALUES('w04-account-risk-root','platform','0','script_risk_patterns','风险规则','true','true',1),
       ('w04-account-risk-1','platform','script_risk_patterns','deny_chpasswd','禁止改密','chpasswd','chpasswd',10)`)
	f.api("account-risk-blocked", "POST", "stacks", addUserBody, 422)
	f.sql(`DELETE FROM config_dictionaries WHERE id IN ('w04-account-risk-root','w04-account-risk-1')`)

	f.syncRegistry([]string{"node-b"}, digests[:1])
	f.api("partial-sync", "POST", "stacks", addUserBody, 422)
	f.syncRegistry([]string{"node-b"}, digests)

	// A different approved script cannot substitute for the pinned registration.
	f.sql(`UPDATE ops_scripts SET script_status='revoked' WHERE id=$1`, record.ID)
	badVariant := f.registerScript("bad-pipefail-adduser", strings.Replace(record.Content, "set -eu\n", "set -euo pipefail\n", 1), true)
	f.syncRegistry([]string{"node-a", "node-b"}, []string{digests[0], badVariant.Digest})
	f.api("account-revoked-and-bad-variant", "POST", "stacks", addUserBody, 422)
	f.sql(`DELETE FROM ops_scripts WHERE id=$1`, badVariant.ID)
	f.sql(`UPDATE ops_scripts SET script_status='approved' WHERE id=$1`, record.ID)
	f.syncRegistry([]string{"node-a", "node-b"}, digests)

	stNew := f.api("stack-new", "POST", "stacks", addUserBody, 202)
	runNew := stNew["executionRunId"].(string)
	f.advance(runNew)
	for _, host := range []string{"node-a", "node-b"} {
		w := f.claim(host)
		if w == nil || w.ScriptDigest != record.Digest || w.Parameters["HIOPS_BUILTIN_SECRET_PASS"] != secret {
			t.Fatalf("new stack on %s claimed %+v, want current digest %s", host, w, record.Digest)
		}
		// Report missing-account-command diagnostic on both nodes (replayed twice) to verify closed-set PG16 projection!
		headers := map[string]string{"X-Node-ID": host, "Authorization": "Bearer fixture-" + host, "X-Lease-Token": w.Lease}
		body := doc{"success": false, "message": "节点运维脚本失败 missing required account command: chpasswd " + private + secret}
		for range 2 {
			raw := f.http("POST", agentproto.OperationPrefix+w.ID+"/result", body, headers, 200).Body.Bytes()
			clean(t, raw)
			if !strings.Contains(string(raw), "系统账号管理工具") {
				t.Fatalf("missing account command projection missing hint: %s", string(raw))
			}
		}
	}
	f.advance(runNew)
	f.advance(runNew)
	newDetail := f.api("new-missing-cmd-detail", "GET", "stacks/"+stNew["id"].(string), nil, 200)
	if newDetail["status"] != string(execution.StatusFailed) {
		t.Fatalf("expected failed status for missing account command run, got %v", newDetail["status"])
	}
	const wantMissingAcct = "主机操作失败：目标节点缺少所需的系统账号管理工具，请确认 /usr/sbin 或 /sbin 下对应工具可用"
	for _, item := range newDetail["run"].(map[string]any)["steps"].([]any)[0].(map[string]any)["targets"].([]any) {
		tg := item.(map[string]any)
		if tg["errorMessage"] != wantMissingAcct {
			t.Fatalf("target %v errorMessage=%q, want %q", tg["targetKey"], tg["errorMessage"], wantMissingAcct)
		}
	}

	// Revoke after admission. Neither dispatch nor retry may run a different script.
	stFreezeNew := f.api("freeze-new", "POST", "stacks", addUserBody, 202)
	runFreezeNew := stFreezeNew["executionRunId"].(string)
	f.sql(`UPDATE ops_scripts SET script_status='revoked' WHERE id=$1`, record.ID)
	for _, host := range []string{"node-a", "node-b"} {
		if w := f.claim(host); w != nil {
			t.Fatalf("revoked frozen step must never claim work: %+v", w)
		}
	}
	f.advance(runFreezeNew)
	f.advance(runFreezeNew)
	f.api("retry-revoked-new-denied", "POST", "stacks/"+stFreezeNew["id"].(string)+"/actions/retry", doc{"rationale": "check"}, 422)

	// Global zero-secret audit across all 9 DB tables.
	for _, table := range []string{"deploy_templates", "exec_steps", "exec_runs", "exec_targets", "exec_attempts", "ops_jobs", "ops_basic_jobs", "ops_basic_targets"} {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM "+table+" m WHERE strpos(to_jsonb(m)::text,$1)>0 OR strpos(to_jsonb(m)::text,$2)>0", secret, private).Scan(&count); err != nil || count != 0 {
			t.Fatalf("secret/private leaked into %s: count=%d err=%v", table, count, err)
		}
	}
	t.Log("exact registration, node sync, projected errors, frozen-plan revocation and retry verified")
}
