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
	"hiops/internal/ops"
	"hiops/internal/testkit"
)

const missingAccountTool = "主机操作失败：目标节点缺少所需的系统账号管理工具，请确认 /usr/sbin 或 /sbin 下对应工具可用"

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
		kind      string
		point     contract.Document
		wantTools []string
	}{
		{
			name:      "addGroup-with-gid",
			kind:      "addGroup",
			point:     contract.Document{"execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops", "gid": "2001"},
			wantTools: []string{"groupadd"},
		},
		{
			name:      "addGroup-no-gid",
			kind:      "addGroup",
			point:     contract.Document{"execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops"},
			wantTools: []string{"groupadd"},
		},
		{
			name:      "delGroup",
			kind:      "delGroup",
			point:     contract.Document{"execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops"},
			wantTools: []string{"groupdel"},
		},
		{
			name:      "addUser",
			kind:      "addUser",
			point:     contract.Document{"execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops", "password": "provided"},
			wantTools: []string{"chpasswd", "useradd"},
		},
		{
			name:      "delUser",
			kind:      "delUser",
			point:     contract.Document{"execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser"},
			wantTools: []string{"userdel"},
		},
		{
			name:      "updateUser-both",
			kind:      "updateUser",
			point:     contract.Document{"execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops", "password": "provided"},
			wantTools: []string{"usermod", "chpasswd"},
		},
		{
			name:      "updateUser-group-only",
			kind:      "updateUser",
			point:     contract.Document{"execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops"},
			wantTools: []string{"usermod"},
		},
		{
			name:      "updateUser-pass-only",
			kind:      "updateUser",
			point:     contract.Document{"execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "password": "provided"},
			wantTools: []string{"chpasswd"},
		},
	}

	compiledByCase := map[string]string{}
	for _, tc := range accountCases {
		t.Run(tc.name, func(t *testing.T) {
			script, err := step.CompileRegisteredAction(tc.kind, tc.point)
			if err != nil {
				t.Fatalf("CompileRegisteredAction: %v", err)
			}
			compiledByCase[tc.name] = script

			// 1. The script uses POSIX prologue, locator helper, never widens PATH, never inlines password.
			if !strings.HasPrefix(script, "set -eu\n") {
				t.Fatalf("script must start with POSIX set -eu:\n%s", script)
			}
			if strings.Contains(script, "PATH=") {
				t.Fatalf("script must not mutate/widen PATH:\n%s", script)
			}
			if !strings.Contains(script, "_hiops_find_account_cmd") || !strings.Contains(script, "/usr/sbin /sbin /usr/bin /bin") {
				t.Fatalf("script missing controlled sbin locator:\n%s", script)
			}
			if strings.Contains(script, "provided") {
				t.Fatalf("script leaked password placeholder literal:\n%s", script)
			}
			for _, tool := range tc.wantTools {
				wantCall := "_hiops_find_account_cmd " + tool
				if !strings.Contains(script, wantCall) {
					t.Fatalf("script missing %q:\n%s", wantCall, script)
				}
			}

			// 2. POSIX /bin/sh syntax check under restricted PATH=/usr/bin:/bin.
			shCheck := osexec.Command("/bin/sh", "-n")
			shCheck.Stdin = strings.NewReader(script)
			shCheck.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
			if out, err := shCheck.CombinedOutput(); err != nil {
				t.Fatalf("/bin/sh -n failed: %v (%s)", err, string(out))
			}
		})
	}

	// 3. The five file actions need no account tool.
	for _, a := range actions()[:5] {
		raw, _ := json.Marshal(a["config"])
		var m contract.Document
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		fileScript, err := step.CompileRegisteredAction(a["type"].(string), m)
		if err != nil {
			t.Fatalf("CompileRegisteredAction(%v): %v", a["type"], err)
		}
		if strings.Contains(fileScript, "_hiops_find_account_cmd") {
			t.Fatalf("file step %v should not include account command locator", a["type"])
		}
	}

	// 4. Real /bin/sh -s execution under strict PATH=/usr/bin:/bin:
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

	// 5. Missing-tool explicit failure & pre-mutation stop across all 5 account step shapes (ZERO host OS writes):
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

	// 6. Closed-set, idempotent, secret-free hostaction.Project for all 6 missing account commands.
	for _, tool := range []string{"groupadd", "groupdel", "useradd", "userdel", "usermod", "chpasswd"} {
		raw := "节点运维脚本失败 missing required account command: " + tool + " " + private + secret
		first := hostaction.Project(agentproto.OperationResult{Message: raw})
		if first.Success || first.Canceled || first.Message != missingAccountTool {
			t.Fatalf("Project(%q) = %+v, want %q", tool, first, missingAccountTool)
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

// TestAccountRegistrationPostgres checks what an approved registration of an
// account step must match, that a queued stack keeps the one it was admitted
// with, and what a node without the account tools reports.
func TestAccountRegistrationPostgres(t *testing.T) {
	f := setup(t, true)
	addUser := actions()[6:7]
	f.register(addUser)
	var id string
	if err := f.db.QueryRow(`SELECT file_id FROM ops_scripts`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	content := testkit.ScriptBody(t, f.db, "main", id)
	altered := testkit.ScriptFile(t, f.db, "main", content+"\n# tampered")
	tpl := f.api("", "POST", "templates", doc{"name": "add user", "version": "1.0", "steps": addUser}, 201)
	stack := doc{"templateId": tpl["id"], "templateVersion": "1.0"}

	for _, q := range [][2]string{
		{`UPDATE ops_scripts SET execute_user='other'`, `UPDATE ops_scripts SET execute_user='runner'`},
		{`UPDATE ops_scripts SET param_rules=param_rules||'{"EXTRA":".+"}'`, `UPDATE ops_scripts SET param_rules=param_rules-'EXTRA'`},
		{`UPDATE ops_scripts SET param_rules='{}'`, `UPDATE ops_scripts SET param_rules='{"HIOPS_BUILTIN_SECRET_PASS":".+"}'`},
		{"UPDATE ops_scripts SET file_id='" + altered + "'", "UPDATE ops_scripts SET file_id='" + id + "'"},
		{`INSERT INTO config_dictionaries(environment_id,id,namespace,parent_code,code,name,value,ext_value1,order_num)
 VALUES('main','risk-root','platform',NULL,'script_risk_patterns','风险规则','true','true',1),
       ('main','risk-1','platform','script_risk_patterns','deny_chpasswd','禁止改密','chpasswd','chpasswd',10)`,
			`DELETE FROM config_dictionaries WHERE id IN ('risk-root','risk-1')`},
		{`UPDATE ops_node_script_sync SET synced_digests='[]' WHERE node_name='node-b'`,
			`UPDATE ops_node_script_sync SET synced_digests=(SELECT synced_digests FROM ops_node_script_sync WHERE node_name='node-a')`},
	} {
		f.sql(q[0])
		f.api(q[0], "POST", "stacks", stack, 422)
		f.sql(q[1])
	}
	// Two approved registrations of the same content are ambiguous.
	f.http("POST", "/api/v1/environments/main/ops/scripts", ops.OpsScriptMutationRequest{UploadID: testkit.ScriptUpload(t, f.db, "main", "initial-admin", content), ScriptSettings: ops.ScriptSettings{Name: "twin", Type: "shell",
		ExecuteUser: "runner", ParamRules: map[string]string{"HIOPS_BUILTIN_SECRET_PASS": ".+"}}}, nil, 201)
	f.api("", "POST", "stacks", stack, 422)
	f.sql(`DELETE FROM ops_scripts WHERE script_name='twin'`)
	f.count("SELECT count(*) FROM exec_runs", 0)

	// A node without the tools names them in a fixed message, never with node text.
	run := f.api("", "POST", "stacks", stack, 202)
	f.advance(run["executionRunId"].(string))
	for _, host := range []string{"node-a", "node-b"} {
		w := f.claim(host)
		if w == nil || w.Parameters["HIOPS_BUILTIN_SECRET_PASS"] != secret {
			t.Fatalf("claim on %s: %+v", host, w)
		}
		headers := map[string]string{"X-Node-ID": host, "Authorization": "Bearer fixture-" + host, "X-Lease-Token": w.Lease}
		body := doc{"success": false, "message": "节点运维脚本失败 missing required account command: chpasswd " + private + secret}
		for range 2 {
			raw := f.http("POST", agentproto.OperationPrefix+w.ID+"/result", body, headers, 200).Body.Bytes()
			clean(t, raw)
			if !strings.Contains(string(raw), "系统账号管理工具") {
				t.Fatalf("hint missing: %s", raw)
			}
		}
	}
	f.advance(run["executionRunId"].(string))
	f.advance(run["executionRunId"].(string))
	detail := f.api("", "GET", "stacks/"+run["id"].(string), nil, 200)
	if detail["status"] != string(execution.StatusFailed) {
		t.Fatalf("status = %v", detail["status"])
	}
	for _, item := range detail["run"].(map[string]any)["steps"].([]any)[0].(map[string]any)["targets"].([]any) {
		if got := item.(map[string]any)["errorMessage"]; got != missingAccountTool {
			t.Fatalf("errorMessage = %q", got)
		}
	}

	// A stack admitted with a registration that is revoked later runs nothing.
	queued := f.api("", "POST", "stacks", stack, 202)
	f.sql(`UPDATE ops_scripts SET script_status='revoked'`)
	for _, host := range []string{"node-a", "node-b"} {
		if w := f.claim(host); w != nil {
			t.Fatalf("revoked registration claimed %+v", w)
		}
	}
	f.advance(queued["executionRunId"].(string))
	f.advance(queued["executionRunId"].(string))
	f.api("", "POST", "stacks/"+queued["id"].(string)+"/actions/retry", doc{"rationale": "check"}, 422)

	for _, table := range []string{"deploy_template_versions", "deploy_stacks", "exec_steps", "exec_runs", "exec_targets", "exec_attempts", "ops_jobs", "ops_job_targets"} {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM "+table+" m WHERE strpos(to_jsonb(m)::text,$1)>0 OR strpos(to_jsonb(m)::text,$2)>0", secret, private).Scan(&count); err != nil || count != 0 {
			t.Fatalf("secret in %s: count=%d err=%v", table, count, err)
		}
	}
}
