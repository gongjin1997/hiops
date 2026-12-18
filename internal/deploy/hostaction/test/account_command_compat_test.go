package hostaction_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
	"hiops/internal/store"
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
		wantBare  string
	}{
		{
			name:      "addGroup-with-gid",
			point:     contract.Document{"stepType": "addGroup", "execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops", "gid": "2001"},
			wantTools: []string{"groupadd"},
			wantBare:  "getent group 'appops' >/dev/null 2>&1 || groupadd -g '2001' 'appops'",
		},
		{
			name:      "addGroup-no-gid",
			point:     contract.Document{"stepType": "addGroup", "execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops"},
			wantTools: []string{"groupadd"},
			wantBare:  "getent group 'appops' >/dev/null 2>&1 || groupadd 'appops'",
		},
		{
			name:      "delGroup",
			point:     contract.Document{"stepType": "delGroup", "execUser": "runner", "hosts": []any{"node-a"}, "groupName": "appops"},
			wantTools: []string{"groupdel"},
			wantBare:  "if getent group 'appops' >/dev/null 2>&1; then groupdel 'appops'; fi",
		},
		{
			name:      "addUser",
			point:     contract.Document{"stepType": "addUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops", "password": "provided"},
			wantTools: []string{"chpasswd", "useradd"},
			wantBare:  "id -u 'appuser' >/dev/null 2>&1 || useradd -m -g 'appops' 'appuser'",
		},
		{
			name:      "delUser",
			point:     contract.Document{"stepType": "delUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser"},
			wantTools: []string{"userdel"},
			wantBare:  "if id -u 'appuser' >/dev/null 2>&1; then userdel -r 'appuser'; fi",
		},
		{
			name:      "updateUser-both",
			point:     contract.Document{"stepType": "updateUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops", "password": "provided"},
			wantTools: []string{"usermod", "chpasswd"},
			wantBare:  "usermod -g 'appops' 'appuser'",
		},
		{
			name:      "updateUser-group-only",
			point:     contract.Document{"stepType": "updateUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "groupName": "appops"},
			wantTools: []string{"usermod"},
			wantBare:  "usermod -g 'appops' 'appuser'",
		},
		{
			name:      "updateUser-pass-only",
			point:     contract.Document{"stepType": "updateUser", "execUser": "runner", "hosts": []any{"node-a"}, "userName": "appuser", "password": "provided"},
			wantTools: []string{"chpasswd"},
			wantBare:  "printf '%s:%s\\n' 'appuser' \"${HIOPS_BUILTIN_SECRET_PASS}\" | chpasswd",
		},
	}

	compiledByCase := map[string]string{}
	for _, tc := range accountCases {
		t.Run(tc.name, func(t *testing.T) {
			newScript, err := step.CompileRegisteredAction(tc.point)
			if err != nil {
				t.Fatalf("CompileRegisteredAction: %v", err)
			}
			legacyScript, err := step.CompileLegacyRegisteredAction(tc.point)
			if err != nil {
				t.Fatalf("CompileLegacyRegisteredAction: %v", err)
			}
			modelSpec, _, err := step.CompileBuiltinStepToScript(tc.point)
			if err != nil {
				t.Fatalf("CompileBuiltinStepToScript: %v", err)
			}
			compiledByCase[tc.name] = newScript

			// 1. New registered script uses POSIX prologue, locator helper, never widens PATH, never inlines password.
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

			// 2. Deterministic distinct digest vs legacy registered script, while legacy registered script keeps exact pre-fix bytes.
			if agentproto.ScriptContentDigest(newScript) == agentproto.ScriptContentDigest(legacyScript) {
				t.Fatalf("new and legacy digests unexpectedly identical")
			}
			if !strings.HasPrefix(legacyScript, "set -eu\n") || strings.Contains(legacyScript, "_hiops_find_account_cmd") || !strings.Contains(legacyScript, tc.wantBare) {
				t.Fatalf("legacy registered script bytes drifted:\n%s", legacyScript)
			}
			// 3. Legacy model compiler stays untouched (set -euo pipefail + original bare command).
			modelScript := modelSpec.String("script")
			if !strings.HasPrefix(modelScript, "set -euo pipefail\n") || strings.Contains(modelScript, "_hiops_find_account_cmd") || !strings.Contains(modelScript, tc.wantBare) {
				t.Fatalf("CompileBuiltinStepToScript must stay untouched:\n%s", modelScript)
			}

			// 4. POSIX /bin/sh syntax check under restricted PATH=/usr/bin:/bin.
			shCheck := osexec.Command("/bin/sh", "-n")
			shCheck.Stdin = strings.NewReader(newScript)
			shCheck.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
			if out, err := shCheck.CombinedOutput(); err != nil {
				t.Fatalf("/bin/sh -n failed: %v (%s)", err, string(out))
			}
		})
	}

	// 5. All five file host actions stay completely untouched (no account locator, no legacy alternate).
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
		legacyFile, err := step.CompileLegacyRegisteredAction(m)
		if err != nil || legacyFile != "" {
			t.Fatalf("file step %v expected empty legacy alternate, got %q err=%v", a["type"], legacyFile, err)
		}
	}

	// 6. Real /bin/sh -s execution under strict PATH=/usr/bin:/bin:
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

	// 7. Missing-tool explicit failure & pre-mutation stop across all 5 account step shapes (ZERO host OS writes):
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

	// 8. Closed-set, idempotent, secret-free hostaction.Project for all 6 missing account commands.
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

// TestW04AccountLegacyRegistrationCompatibilityAndBoundariesPostgres verifies
// existing legacy registrations, frozen plans, new registrations, coexistence
// precedence, and zero relaxation of digest/identity/risk/sync/authz boundaries
// on isolated PG16 (synthetic nodes only, zero host OS execution).
func TestW04AccountLegacyRegistrationCompatibilityAndBoundariesPostgres(t *testing.T) {
	f := setup(t, true)
	allActions := actions()
	copyAct := allActions[0]
	accountActs := allActions[5:10] // addGroup, addUser, updateUser, delUser, delGroup

	registerScript := func(name, content, execUser string, hasPass bool) ops.ScriptRecord {
		t.Helper()
		rules := map[string]string{}
		if hasPass {
			rules["HIOPS_BUILTIN_SECRET_PASS"] = ".+"
		}
		w := f.http("POST", "/api/v1/environments/main/ops/scripts", ops.ScriptMutationInput{
			Name: name, Type: "shell", Content: content, ExecuteUser: execUser, ParamRules: rules,
		}, nil, 201)
		var rec ops.ScriptRecord
		if err := json.Unmarshal(w.Body.Bytes(), &rec); err != nil || rec.ID == "" || rec.Status != "approved" {
			t.Fatalf("register %s failed: %s", name, w.Body.String())
		}
		return rec
	}
	seedNodesAndSync := func(hosts []string, digests []string) {
		t.Helper()
		for i, h := range hosts {
			f.sql(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen)
 VALUES($1,'main',$1,$2,'staging',$3,now())
 ON CONFLICT (id) DO UPDATE SET last_seen=now(), disabled_at=NULL, retired_at=NULL`,
				h, fmt.Sprintf("192.0.2.%d", i+1), store.TokenDigest("fixture-"+h))
			key := bytes.Repeat([]byte{byte(i + 1)}, agentproto.ScriptSigningKeyBytes)
			tx, err := f.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			bundle, err := ops.BuildSignedScriptRegistryTx(t.Context(), tx, "main", "main", h, "staging", key, 1, false)
			tx.Rollback()
			if err != nil || agentproto.VerifyScriptRegistry(&bundle, h, key, 1) != nil {
				t.Fatalf("build/verify signed bundle for %s: %v", h, err)
			}
			headers := map[string]string{"X-Node-ID": h, "Authorization": "Bearer fixture-" + h}
			f.http("POST", agentproto.ScriptRegistryAckPath, agentproto.ScriptRegistryAck{
				Revision: bundle.Revision, KeyVersion: 1, Digests: digests,
			}, headers, 200)
		}
	}
	compilePair := func(st doc) (newScript, legacyScript string, hasPass bool) {
		t.Helper()
		raw, _ := json.Marshal(st["config"])
		var m contract.Document
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m["stepType"] = st["type"]
		hasPass = m["password"] != nil
		var err error
		newScript, err = step.CompileRegisteredAction(m)
		if err != nil {
			t.Fatalf("CompileRegisteredAction(%v): %v", st["type"], err)
		}
		legacyScript, err = step.CompileLegacyRegisteredAction(m)
		if err != nil {
			t.Fatalf("CompileLegacyRegisteredAction(%v): %v", st["type"], err)
		}
		return newScript, legacyScript, hasPass
	}

	// =========================================================================
	// Part 1: Legacy-only registrations for all 5 account actions succeed
	//         read-only without mutating ops_scripts or relaxing verification.
	// =========================================================================
	legacyRecs := make([]ops.ScriptRecord, 0, len(accountActs))
	legacyDigests := make([]string, 0, len(accountActs))
	newScripts := make([]string, 0, len(accountActs))
	for i, st := range accountActs {
		newSc, legSc, hasPass := compilePair(st)
		if legSc == "" || agentproto.ScriptContentDigest(newSc) == agentproto.ScriptContentDigest(legSc) {
			t.Fatalf("account step %v expected distinct legacy script", st["type"])
		}
		rec := registerScript(fmt.Sprintf("legacy-acct-%d", i), legSc, "runner", hasPass)
		legacyRecs = append(legacyRecs, rec)
		legacyDigests = append(legacyDigests, rec.Digest)
		newScripts = append(newScripts, newSc)
	}
	seedNodesAndSync([]string{"node-a", "node-b"}, legacyDigests)

	tplLegacyAll := f.api("tpl-legacy-all", "POST", "templates", doc{"name": "legacy-acct-all", "version": "1.0", "steps": accountActs}, 201)
	stLegacyAll := f.api("stack-legacy-all", "POST", "stacks", doc{"templateId": tplLegacyAll["id"], "templateVersion": "1.0"}, 202)
	runLegacyAll := stLegacyAll["executionRunId"].(string)
	for i, st := range accountActs {
		f.advance(runLegacyAll)
		for _, host := range []string{"node-a", "node-b"} {
			work := f.claim(host)
			if work == nil || work.ScriptDigest != legacyDigests[i] {
				t.Fatalf("legacy step %v on %s claimed %+v, want digest %s", st["type"], host, work, legacyDigests[i])
			}
			if st["type"] == "addUser" || st["type"] == "updateUser" {
				if work.Parameters["HIOPS_BUILTIN_SECRET_PASS"] != secret {
					t.Fatalf("legacy %v missing secret parameter on claim", st["type"])
				}
			} else if len(work.Parameters) != 0 {
				t.Fatalf("legacy %v unexpected parameters %+v", st["type"], work.Parameters)
			}
			f.receipt(host, work, true)
		}
		f.advance(runLegacyAll)
	}
	f.advance(runLegacyAll)
	if res := f.api("legacy-done", "GET", "stacks/"+stLegacyAll["id"].(string), nil, 200); res["status"] != string(execution.StatusSucceeded) {
		t.Fatalf("legacy-only 5 account ops stack status=%v, want succeeded", res["status"])
	}
	// Verify ops_scripts rows were NOT silently modified or replaced.
	for i, rec := range legacyRecs {
		var content, sha string
		if err := f.db.QueryRow(`SELECT content, lower(sha256) FROM ops_scripts WHERE id=$1`, rec.ID).Scan(&content, &sha); err != nil {
			t.Fatal(err)
		}
		if content != rec.Content || sha != rec.Digest || strings.Contains(content, "_hiops_find_account_cmd") {
			t.Fatalf("legacy ops_scripts row %d silently mutated", i)
		}
	}

	// =========================================================================
	// Part 2: Zero relaxation on legacy registrations & non-account steps.
	// =========================================================================
	addUserAct := accountActs[1]
	addUserTpl := f.api("tpl-adduser", "POST", "templates", doc{"name": "compat-adduser", "version": "1.0", "steps": []doc{addUserAct}}, 201)
	addUserBody := doc{"templateId": addUserTpl["id"], "templateVersion": "1.0"}
	legAddUserRec := legacyRecs[1]
	newAddUserScript := newScripts[1]

	// 2a. Wrong execute_user on legacy row -> 422.
	f.sql(`UPDATE ops_scripts SET execute_user='other' WHERE id=$1`, legAddUserRec.ID)
	f.api("legacy-wrong-user", "POST", "stacks", addUserBody, 422)
	f.sql(`UPDATE ops_scripts SET execute_user='runner' WHERE id=$1`, legAddUserRec.ID)

	// 2b. Extra param_rules on legacy row -> 422.
	f.sql(`UPDATE ops_scripts SET param_rules='{"HIOPS_BUILTIN_SECRET_PASS":".+","EXTRA":".+"}'::jsonb WHERE id=$1`, legAddUserRec.ID)
	f.api("legacy-extra-rule", "POST", "stacks", addUserBody, 422)
	f.sql(`UPDATE ops_scripts SET param_rules='{"HIOPS_BUILTIN_SECRET_PASS":".+"}'::jsonb WHERE id=$1`, legAddUserRec.ID)

	// 2c. Duplicate approved legacy registration -> 422.
	dupLeg := registerScript("legacy-adduser-dup", legAddUserRec.Content, "runner", true)
	f.api("legacy-dup", "POST", "stacks", addUserBody, 422)
	f.sql(`DELETE FROM ops_scripts WHERE id=$1`, dupLeg.ID)

	// 2d. Tampered content (digest mismatch) on legacy row -> 422.
	f.sql(`UPDATE ops_scripts SET content=content || E'\n# tampered' WHERE id=$1`, legAddUserRec.ID)
	f.api("legacy-tampered", "POST", "stacks", addUserBody, 422)
	f.sql(`UPDATE ops_scripts SET content=$2 WHERE id=$1`, legAddUserRec.ID, legAddUserRec.Content)

	// 2e. Script risk pattern blocks legacy registration -> 422.
	f.sql(`INSERT INTO config_dictionaries(id,namespace,parent_code,code,name,value,ext_value1,order_num)
 VALUES('w04-leg-risk-root','platform','0','script_risk_patterns','风险规则','true','true',1),
       ('w04-leg-risk-1','platform','script_risk_patterns','deny_chpasswd','禁止改密','chpasswd','chpasswd',10)`)
	f.api("legacy-risk-blocked", "POST", "stacks", addUserBody, 422)
	f.sql(`DELETE FROM config_dictionaries WHERE id IN ('w04-leg-risk-root','w04-leg-risk-1')`)

	// 2f. Partial sync on legacy registration -> 422.
	seedNodesAndSync([]string{"node-b"}, []string{legacyDigests[0]})
	f.api("legacy-partial-sync", "POST", "stacks", addUserBody, 422)
	seedNodesAndSync([]string{"node-b"}, legacyDigests)

	// 2g. Third arbitrary variant (set -euo pipefail) NEVER matches -> 422.
	f.sql(`UPDATE ops_scripts SET script_status='revoked' WHERE id=$1`, legAddUserRec.ID)
	badVariant := registerScript("bad-pipefail-adduser", strings.Replace(legAddUserRec.Content, "set -eu\n", "set -euo pipefail\n", 1), "runner", true)
	seedNodesAndSync([]string{"node-a", "node-b"}, append(append([]string{}, legacyDigests...), badVariant.Digest))
	f.api("legacy-revoked-and-bad-variant", "POST", "stacks", addUserBody, 422)
	f.sql(`DELETE FROM ops_scripts WHERE id=$1`, badVariant.ID)
	f.sql(`UPDATE ops_scripts SET script_status='approved' WHERE id=$1`, legAddUserRec.ID)

	// 2h. File action has NO legacy compat fallback.
	copyNew, _, _ := compilePair(copyAct)
	copyAlt := registerScript("copy-bad-variant", strings.Replace(copyNew, "set -eu\n", "set -euo pipefail\n", 1), "runner", false)
	seedNodesAndSync([]string{"node-a", "node-b"}, append(append([]string{}, legacyDigests...), copyAlt.Digest))
	tplCopy := f.api("tpl-copy", "POST", "templates", doc{"name": "copy-strict", "version": "1.0", "steps": []doc{copyAct}}, 201)
	f.api("copy-reject-alt", "POST", "stacks", doc{"templateId": tplCopy["id"], "templateVersion": "1.0"}, 422)
	f.sql(`DELETE FROM ops_scripts WHERE id=$1`, copyAlt.ID)

	// =========================================================================
	// Part 3: Coexistence & deterministic precedence (D_new takes precedence,
	//         NEVER silently downgrades to D_legacy on partial sync or errors).
	// =========================================================================
	// First admit & freeze an in-flight stack S_legacy on D_legacy BEFORE registering D_new.
	stFrozenLegacy := f.api("stack-frozen-legacy", "POST", "stacks", addUserBody, 202)
	runFrozenLegacy := stFrozenLegacy["executionRunId"].(string)

	// Register D_new with WRONG execute_user -> MUST fail 422, MUST NOT fall back to D_legacy!
	newWrongUser := registerScript("new-adduser-wrong-user", newAddUserScript, "other", true)
	f.api("new-wrong-user-no-fallback", "POST", "stacks", addUserBody, 422)
	f.sql(`DELETE FROM ops_scripts WHERE id=$1`, newWrongUser.ID)

	// Register valid D_new, sync ONLY to node-a (node-b still has D_legacy) -> MUST fail 422, MUST NOT fall back to D_legacy!
	newAddUserRec := registerScript("new-adduser-exact", newAddUserScript, "runner", true)
	allWithNew := append(append([]string{}, legacyDigests...), newAddUserRec.Digest)
	seedNodesAndSync([]string{"node-a"}, allWithNew)
	seedNodesAndSync([]string{"node-b"}, legacyDigests)
	f.api("new-partial-sync-no-fallback", "POST", "stacks", addUserBody, 422)

	// Register duplicate D_new -> MUST fail 422, MUST NOT fall back to D_legacy!
	seedNodesAndSync([]string{"node-b"}, allWithNew)
	dupNew := registerScript("new-adduser-dup", newAddUserScript, "runner", true)
	f.api("new-dup-no-fallback", "POST", "stacks", addUserBody, 422)
	f.sql(`DELETE FROM ops_scripts WHERE id=$1`, dupNew.ID)

	// Now both D_legacy and D_new are approved and synced on both nodes:
	// 3a. Already-frozen S_legacy MUST continue to claim & complete against its frozen D_legacy!
	f.advance(runFrozenLegacy)
	for _, host := range []string{"node-a", "node-b"} {
		w := f.claim(host)
		if w == nil || w.ScriptDigest != legAddUserRec.Digest {
			t.Fatalf("frozen legacy stack on %s claimed %+v, want frozen legacy digest %s", host, w, legAddUserRec.Digest)
		}
		f.receipt(host, w, true)
	}
	f.advance(runFrozenLegacy)
	f.advance(runFrozenLegacy)
	if res := f.api("frozen-legacy-done", "GET", "stacks/"+stFrozenLegacy["id"].(string), nil, 200); res["status"] != string(execution.StatusSucceeded) {
		t.Fatalf("frozen legacy stack status=%v, want succeeded", res["status"])
	}

	// 3b. New stack S_new deterministically selects & freezes D_new (NOT D_legacy)!
	stNew := f.api("stack-new", "POST", "stacks", addUserBody, 202)
	runNew := stNew["executionRunId"].(string)
	f.advance(runNew)
	for _, host := range []string{"node-a", "node-b"} {
		w := f.claim(host)
		if w == nil || w.ScriptDigest != newAddUserRec.Digest || w.Parameters["HIOPS_BUILTIN_SECRET_PASS"] != secret {
			t.Fatalf("new stack on %s claimed %+v, want new digest %s", host, w, newAddUserRec.Digest)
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

	// =========================================================================
	// Part 4: Frozen plans NEVER swap digests on Claim or Retry Recheck!
	// =========================================================================
	// 4a. Freeze D_new, then revoke D_new while D_legacy is STILL approved & synced -> Claim & Retry MUST fail!
	stFreezeNew := f.api("freeze-new", "POST", "stacks", addUserBody, 202)
	runFreezeNew := stFreezeNew["executionRunId"].(string)
	f.sql(`UPDATE ops_scripts SET script_status='revoked' WHERE id=$1`, newAddUserRec.ID)
	for _, host := range []string{"node-a", "node-b"} {
		if w := f.claim(host); w != nil {
			t.Fatalf("revoked frozen D_new must never claim work (or fall back to D_legacy): %+v", w)
		}
	}
	f.advance(runFreezeNew)
	f.advance(runFreezeNew)
	f.api("retry-revoked-new-denied", "POST", "stacks/"+stFreezeNew["id"].(string)+"/actions/retry", doc{"rationale": "check"}, 422)

	// 4b. Freeze D_legacy (while D_new is revoked), then re-approve D_new and revoke D_legacy -> Claim & Retry MUST fail!
	stFreezeLeg := f.api("freeze-leg", "POST", "stacks", addUserBody, 202)
	runFreezeLeg := stFreezeLeg["executionRunId"].(string)
	f.sql(`UPDATE ops_scripts SET script_status='approved' WHERE id=$1`, newAddUserRec.ID)
	f.sql(`UPDATE ops_scripts SET script_status='revoked' WHERE id=$1`, legAddUserRec.ID)
	for _, host := range []string{"node-a", "node-b"} {
		if w := f.claim(host); w != nil {
			t.Fatalf("revoked frozen D_legacy must never claim work (or swap to D_new): %+v", w)
		}
	}
	f.advance(runFreezeLeg)
	f.advance(runFreezeLeg)
	f.api("retry-revoked-leg-denied", "POST", "stacks/"+stFreezeLeg["id"].(string)+"/actions/retry", doc{"rationale": "check"}, 422)

	// Global zero-secret audit across all 9 DB tables.
	for _, table := range []string{"deploy_templates", "exec_steps", "exec_runs", "exec_targets", "exec_attempts", "ops_jobs", "ops_basic_jobs", "ops_basic_targets", "ops_task_logs"} {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM "+table+" m WHERE strpos(to_jsonb(m)::text,$1)>0 OR strpos(to_jsonb(m)::text,$2)>0", secret, private).Scan(&count); err != nil || count != 0 {
			t.Fatalf("secret/private leaked into %s: count=%d err=%v", table, count, err)
		}
	}
	t.Log("W04 account command compatibility & boundaries verified: legacy-only 5 account actions admitted read-only, zero relaxation on user/rules/dup/tamper/risk/sync, D_new deterministic precedence without silent downgrade, frozen plans strictly bound without digest swap, missing account command projected safely with zero secret leakage")
}
