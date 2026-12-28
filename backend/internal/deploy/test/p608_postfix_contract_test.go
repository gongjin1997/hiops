package deploy_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type p608PFMap = map[string]any

type p608PFErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func p608PFExecSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func p608PFReadFieldErrors(t *testing.T, resp *http.Response) (int, p608PFErrorEnvelope) {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	var env p608PFErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error envelope (HTTP %d, body=%s): %v", resp.StatusCode, string(raw), err)
	}
	return resp.StatusCode, env
}

func p608PFAssert422FieldMsg(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, headers map[string]string, wantField, wantSubstr string) {
	t.Helper()
	status, env := p608PFReadFieldErrors(t, h.DoRaw(method, path, body, headers))
	if status != http.StatusUnprocessableEntity || env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("%s %s returned HTTP %d (%s), want 422 VALIDATION_FAILED (fields=%+v)", method, path, status, env.Error.Code, env.Error.Details.Fields)
	}
	for _, f := range env.Error.Details.Fields {
		if f.Field == wantField {
			if wantSubstr != "" && !strings.Contains(f.Message, wantSubstr) {
				t.Fatalf("%s %s field %s message=%q, want substring %q", method, path, wantField, f.Message, wantSubstr)
			}
			return
		}
	}
	t.Fatalf("%s %s expected field %s (substr %q), got %+v", method, path, wantField, wantSubstr, env.Error.Details.Fields)
}

func p608PFDeploymentState(t *testing.T, db *sql.DB) string {
	t.Helper()
	var state string
	err := db.QueryRow(`SELECT jsonb_build_array(
		(SELECT count(*) FROM deploy_stacks),
		(SELECT count(*) FROM exec_runs),
		(SELECT count(*) FROM exec_steps),
		(SELECT count(*) FROM exec_targets),
		(SELECT count(*) FROM exec_attempts))::text`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func p608PFCreateMemberClient(t *testing.T, h *sampleproduct.ClusterHarness, username, name, level string) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var created struct {
		Account           struct{ ID string } `json:"account"`
		TemporaryPassword string              `json:"temporaryPassword"`
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{
		"username": username,
		"name":     name,
	}, http.StatusCreated, &created)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+created.Account.ID, map[string]string{
		"level": level,
	}, http.StatusOK, nil)

	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil
	login := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{
			"username": username,
			"password": pass,
		}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = c
			case httpx.CSRFCookieName:
				member.CSRFCookie = c
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("member login failed: HTTP %d", res.StatusCode)
		}
	}
	login(created.TemporaryPassword)
	permanent := "P608PfPass9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{
		"current": created.TemporaryPassword,
		"new":     permanent,
	}, http.StatusOK, nil)
	login(permanent)
	return &member, created.Account.ID
}

func p608PFRegisterScript(t *testing.T, h *sampleproduct.ClusterHarness, name, content, execUser string, paramRules map[string]string, waitSync bool) ops.ScriptRecord {
	t.Helper()
	var rec ops.ScriptRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts", map[string]any{
		"scriptName":  name,
		"scriptDesc":  "P6-08 修后门禁脚本 " + name,
		"type":        "shell",
		"content":     content,
		"executeUser": execUser,
		"paramRules":  paramRules,
		"grade":       "ordinary",
	}, http.StatusCreated, &rec)
	if rec.Status != ops.ScriptStatusApproved {
		t.Fatalf("expected approved script, got %+v", rec)
	}
	if !waitSync {
		return rec
	}
	hosts := h.AgentNames()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var pre ops.ScriptPrecheckResult
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts/precheck", map[string]any{
			"scriptId":    rec.ID,
			"targetHosts": hosts,
		}, http.StatusOK, &pre)
		if pre.Ready && len(pre.MissingNodes) == 0 {
			return rec
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for real agents to sync script %s (%s)", name, rec.ID)
	return rec
}

func p608PFDrainAdvance(t *testing.T, h *sampleproduct.ClusterHarness, runID string) {
	t.Helper()
	for range 8 {
		changed, err := h.Server.ExecutionService().AdvanceRun(t.Context(), runID)
		if err != nil {
			t.Fatalf("AdvanceRun(%s): %v", runID, err)
		}
		if !changed {
			return
		}
	}
}

func p608PFRegisterSyntheticAgent(t *testing.T, h *sampleproduct.ClusterHarness, host string, idx int) {
	t.Helper()
	tok := "p608pf-agent-" + host
	p608PFExecSQL(t, h.DB, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen)
		VALUES($1,$2,$1,$3,$4,now())`, host, h.EnvID, fmt.Sprintf("192.0.2.%d", 40+idx), store.TokenDigest(tok))
}

func p608PFAckSignedRegistry(t *testing.T, h *sampleproduct.ClusterHarness, host string, keyByte byte, digests []string) {
	t.Helper()
	envDB := h.EnvDB()
	key := bytes.Repeat([]byte{keyByte}, agentproto.ScriptSigningKeyBytes)
	tx, err := envDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := ops.BuildSignedScriptRegistryTx(t.Context(), tx, h.EnvID, host, key, 1)
	_ = tx.Rollback()
	if err != nil {
		t.Fatalf("BuildSignedScriptRegistryTx(%s): %v", host, err)
	}
	if err := agentproto.VerifyScriptRegistry(&bundle, host, key, 1); err != nil {
		t.Fatalf("VerifyScriptRegistry(%s): %v", host, err)
	}
	signed := map[string]bool{}
	for _, entry := range bundle.Scripts {
		signed[entry.Digest] = true
	}
	for _, d := range digests {
		if !signed[d] {
			t.Fatalf("digest %s missing in signed bundle for %s", d, host)
		}
	}
	body, _ := json.Marshal(agentproto.ScriptRegistryAck{Revision: bundle.Revision, KeyVersion: 1, Digests: digests})
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.ScriptRegistryAckPath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer p608pf-agent-"+host)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("ack %s got HTTP %d: %s", host, resp.StatusCode, string(raw))
	}
}

func p608PFClaimAgentWork(t *testing.T, h *sampleproduct.ClusterHarness, host string) *agentproto.OperationWork {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.OperationPrefix+"claim", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer p608pf-agent-"+host)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("claim %s got HTTP %d: %s", host, resp.StatusCode, string(raw))
	}
	var out struct {
		Work *agentproto.OperationWork `json:"work"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Work
}

func p608PFReportAgentResult(t *testing.T, h *sampleproduct.ClusterHarness, host string, work *agentproto.OperationWork, success bool, msg string) {
	t.Helper()
	result := agentproto.OperationResult{Success: success, Message: msg}
	if success {
		result.ExitCode = new(int)
	}
	body, _ := json.Marshal(result)
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.OperationPrefix+work.ID+"/result", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer p608pf-agent-"+host)
	req.Header.Set("X-Lease-Token", work.Lease)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("report %s got HTTP %d: %s", host, resp.StatusCode, string(raw))
	}
}

// TestP608PostFixF2BuiltinRegistrationAndAuthzPostgres verifies built-in host step exact registration,
// mismatch guards, expanded-variable digest coupling, viewer 403, and mid-flight revocation fail-closed.
func TestP608PostFixF2BuiltinRegistrationAndAuthzPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envBase := "/api/v1/environments/" + h.EnvID + "/deploy"
	envDB := h.EnvDB()

	p608PFRegisterSyntheticAgent(t, h, "node-a", 1)
	p608PFRegisterSyntheticAgent(t, h, "node-b", 2)

	readStepTypes := func() map[string]execution.ExecutorDescriptor {
		var resp struct {
			Items []execution.ExecutorDescriptor `json:"items"`
		}
		h.API(http.MethodGet, envBase+"/step-types", nil, http.StatusOK, &resp)
		m := make(map[string]execution.ExecutorDescriptor, len(resp.Items))
		for _, it := range resp.Items {
			m[it.Type] = it
		}
		return m
	}

	before := readStepTypes()
	for _, def := range hoststep.Definitions() {
		d, ok := before[def.Type]
		if !ok || d.Available || !strings.Contains(d.UnavailableReason, "Shell 脚本") || d.FixPath != "/console/env/"+h.EnvID+"/ops/scripts" {
			t.Fatalf("before sync step-types[%s] = %+v", def.Type, d)
		}
	}

	unrelated := p608PFRegisterScript(t, h, "p608-pf-unrelated-shell", "echo unrelated", "runner", map[string]string{}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest})
	afterUnrelated := readStepTypes()
	for _, def := range hoststep.Definitions() {
		if d := afterUnrelated[def.Type]; !d.Available || d.UnavailableReason != "" {
			t.Fatalf("after unrelated shell script step-types[%s] = %+v, expected available=true", def.Type, d)
		}
	}

	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name":    "p608-pf-f2-copyfile",
		"version": "1",
		"parameters": []p608PFMap{
			{"key": "TARGET_HOSTS", "type": "host"},
			{"key": "BASE_DIR", "type": "string"},
		},
		"steps": []p608PFMap{{
			"key": "copy", "name": "复制配置", "type": "copyFile",
			"config": p608PFMap{
				"hosts":    "${TARGET_HOSTS}",
				"execUser": "runner",
				"fileParams": []p608PFMap{{
					"srcPath":  "${BASE_DIR}/src.conf",
					"destPath": "${BASE_DIR}/dst.conf",
				}},
			},
		}},
	}, http.StatusCreated, &tpl)

	stackBody := func(baseDir string) p608PFMap {
		return p608PFMap{
			"name":            "p608-pf-f2-stack-" + store.UID()[:6],
			"templateId":      tpl.ID,
			"templateVersion": tpl.Version,
			"parameters": map[string]any{
				"TARGET_HOSTS": "node-a,node-b",
				"BASE_DIR":     baseDir,
			},
		}
	}

	assertStack422 := func(label string, body p608PFMap, wantSubstr string) {
		t.Helper()
		beforeState := p608PFDeploymentState(t, envDB)
		p608PFAssert422FieldMsg(t, h, http.MethodPost, envBase+"/stacks", body, map[string]string{
			httpx.IdempotencyKeyHeader: store.UID(),
		}, "steps[0].config.hosts", wantSubstr)
		if p608PFDeploymentState(t, envDB) != beforeState {
			t.Fatalf("%s rejected stack mutated deployment state", label)
		}
	}

	assertStack422("unregistered", stackBody("/srv/p608-a"), "唯一签名脚本登记")

	compiled, err := step.CompileRegisteredAction("copyFile", contract.Document{
		"execUser": "runner",
		"hosts":    []any{"node-a", "node-b"},
		"fileParams": []any{
			map[string]any{"srcPath": "/srv/p608-a/src.conf", "destPath": "/srv/p608-a/dst.conf"},
		},
	})
	if err != nil {
		t.Fatalf("CompileRegisteredAction: %v", err)
	}
	wantDigest := agentproto.ScriptContentDigest(compiled)

	// Different prologue/version, wrong executeUser, non-empty paramRules, partial node sync, duplicate digest -> all 422.
	diffRec := p608PFRegisterScript(t, h, "p608-pf-f2-diff-prologue", strings.Replace(compiled, "set -eu\n", "set -euo pipefail\n", 1), "runner", map[string]string{}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest})
	assertStack422("different-prologue", stackBody("/srv/p608-a"), "唯一签名脚本登记")

	wrongUserRec := p608PFRegisterScript(t, h, "p608-pf-f2-wrong-user", compiled, "otheruser", map[string]string{}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest, wrongUserRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest, wrongUserRec.Digest})
	assertStack422("wrong-execUser", stackBody("/srv/p608-a"), "唯一签名脚本登记")
	p608PFExecSQL(t, envDB, `DELETE FROM ops_scripts WHERE id=$1`, wrongUserRec.ID)

	extraRuleRec := p608PFRegisterScript(t, h, "p608-pf-f2-extra-rules", compiled, "runner", map[string]string{"EXTRA": ".+"}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest, extraRuleRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest, extraRuleRec.Digest})
	assertStack422("extra-paramRules", stackBody("/srv/p608-a"), "唯一签名脚本登记")
	p608PFExecSQL(t, envDB, `DELETE FROM ops_scripts WHERE id=$1`, extraRuleRec.ID)

	exactRec := p608PFRegisterScript(t, h, "p608-pf-f2-exact-a", compiled, "runner", map[string]string{}, false)
	if exactRec.Digest != wantDigest {
		t.Fatalf("registered digest=%s want %s", exactRec.Digest, wantDigest)
	}
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest, exactRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest})
	assertStack422("partial-node-sync", stackBody("/srv/p608-a"), "已同步该登记的 hiops-agent")

	dupRec := p608PFRegisterScript(t, h, "p608-pf-f2-exact-a-dup", compiled, "runner", map[string]string{}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest, exactRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest, exactRec.Digest})
	assertStack422("duplicate-approved-digest", stackBody("/srv/p608-a"), "唯一签名脚本登记")
	p608PFExecSQL(t, envDB, `DELETE FROM ops_scripts WHERE id=$1`, dupRec.ID)

	// Exact registration synced on both nodes -> 202 and succeeds; changing ${BASE_DIR} changes digest -> 422.
	var stackOK deployapi.StackRecord
	h.API(http.MethodPost, envBase+"/stacks", stackBody("/srv/p608-a"), http.StatusAccepted, &stackOK)
	p608PFDrainAdvance(t, h, stackOK.ExecutionRunID)
	for _, host := range []string{"node-a", "node-b"} {
		w := p608PFClaimAgentWork(t, h, host)
		if w == nil || w.ScriptDigest != wantDigest || w.User != "runner" || len(w.Parameters) != 0 {
			t.Fatalf("node %s claimed unexpected work: %+v", host, w)
		}
		p608PFReportAgentResult(t, h, host, w, true, "copied")
	}
	p608PFDrainAdvance(t, h, stackOK.ExecutionRunID)
	var readOK deployapi.StackRecord
	h.API(http.MethodGet, envBase+"/stacks/"+stackOK.ID, nil, http.StatusOK, &readOK)
	if readOK.Status != string(execution.StatusSucceeded) {
		t.Fatalf("exact registration stack status=%s, want succeeded", readOK.Status)
	}
	assertStack422("expanded-var-changes-digest", stackBody("/srv/p608-b"), "唯一签名脚本登记")

	// Viewer 403 & mid-flight operator downgrade fail-closed on Claim.
	member, memberID := p608PFCreateMemberClient(t, h, "p608-pf-f2-user", "P608 修后失权", "read")
	member.API(http.MethodGet, envBase+"/step-types", nil, http.StatusOK, nil)
	member.API(http.MethodPost, envBase+"/templates", p608PFMap{"name": "denied", "steps": []p608PFMap{{"type": "startStep", "name": "s"}}}, http.StatusForbidden, nil)
	member.API(http.MethodPost, envBase+"/stacks", stackBody("/srv/p608-a"), http.StatusForbidden, nil)

	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+memberID, map[string]string{"level": "operate"}, http.StatusOK, nil)
	var stackRevoked deployapi.StackRecord
	member.API(http.MethodPost, envBase+"/stacks", stackBody("/srv/p608-a"), http.StatusAccepted, &stackRevoked)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+memberID, map[string]string{"level": "read"}, http.StatusOK, nil)
	for _, host := range []string{"node-a", "node-b"} {
		if w := p608PFClaimAgentWork(t, h, host); w != nil {
			t.Fatalf("revoked operator stack must never issue work for %s, got %+v", host, w)
		}
	}
	p608PFDrainAdvance(t, h, stackRevoked.ExecutionRunID)
	var readRevoked deployapi.StackRecord
	h.API(http.MethodGet, envBase+"/stacks/"+stackRevoked.ID, nil, http.StatusOK, &readRevoked)
	if readRevoked.Status != string(execution.StatusFailed) {
		t.Fatalf("revoked operator stack status=%s, want failed", readRevoked.Status)
	}
	t.Log("P6-08/F2 post-fix registration & authz contract verified")
}

// TestP608PostFixF3RestrictedPythonHintAndSanitizationPostgres enforces the post-fix P6-08/F3 contract:
//  1. GET /deploy/step-types documents PATH=/usr/bin:/bin + /usr/bin/python3 for sedProfile & uncompress (not POSIX steps).
//  2. Missing python3 failures project to the exact closed-set hint while downstream steps cascade to cancelled.
//  3. Non-python3 host-action failures remain sanitized to exact "主机操作失败" without leaking raw stderr/canary paths.
func TestP608PostFixF3RestrictedPythonHintAndSanitizationPostgres(t *testing.T) {
	const wantMissingPythonHint = "主机操作失败：目标节点受限环境（PATH=/usr/bin:/bin）缺少 python3，请确认 /usr/bin/python3 可用"

	// Part 1: Compile & isolated /bin/sh PATH check in t.TempDir().
	tmp := t.TempDir()
	profilePath := filepath.Join(tmp, "app.conf")
	if err := os.WriteFile(profilePath, []byte("KEY=__OLD__\nENV=test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(tmp, "bundle.tar.gz")
	extractDir := filepath.Join(tmp, "out")
	{
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		payload := []byte("hello-p608-pf\n")
		if err := tw.WriteHeader(&tar.Header{Name: "hello.txt", Mode: 0o644, Size: int64(len(payload))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archivePath, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	copyScript, err := step.CompileRegisteredAction("copyFile", contract.Document{
		"execUser": "runner", "hosts": []any{"node-a", "node-b"},
		"fileParams": []any{map[string]any{"srcPath": profilePath, "destPath": filepath.Join(tmp, "copy.conf")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sedScript, err := step.CompileRegisteredAction("sedProfile", contract.Document{
		"execUser": "runner", "hosts": []any{"node-a", "node-b"},
		"fileParams": []any{map[string]any{"filePath": profilePath, "oldStr": "__OLD__", "newStr": "NEW_VAL"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	uncompressScript, err := step.CompileRegisteredAction("uncompress", contract.Document{
		"execUser": "runner", "hosts": []any{"node-a", "node-b"},
		"fileParams": []any{map[string]any{"filePath": archivePath, "destPath": extractDir}},
	})
	if err != nil {
		t.Fatal(err)
	}
	delScript, err := step.CompileRegisteredAction("deleteFile", contract.Document{
		"execUser": "runner", "hosts": []any{"node-a", "node-b"},
		"fileParams": []any{map[string]any{"filePath": filepath.Join(tmp, "cleanup.tmp")}},
	})
	if err != nil {
		t.Fatal(err)
	}

	emptyBin := filepath.Join(tmp, "no-python-bin")
	if err := os.MkdirAll(emptyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if mkdirPath, lerr := exec.LookPath("mkdir"); lerr == nil {
		_ = os.Symlink(mkdirPath, filepath.Join(emptyBin, "mkdir"))
	}
	for _, sc := range []struct{ name, script string }{{"sedProfile", sedScript}, {"uncompress", uncompressScript}} {
		cmd := exec.Command("/bin/sh", "-s")
		cmd.Stdin = strings.NewReader(sc.script)
		cmd.Env = []string{"PATH=" + emptyBin, "LC_ALL=C"}
		out, runErr := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 127 || !strings.Contains(string(out), "python3") {
			t.Fatalf("%s without python3 in PATH: err=%v out=%q, want exit 127 mentioning python3", sc.name, runErr, string(out))
		}
	}
	if pyPath, lerr := exec.LookPath("python3"); lerr == nil {
		pyPathEnv := "PATH=" + filepath.Dir(pyPath) + ":/usr/bin:/bin"
		for _, sc := range []struct{ name, script string }{{"sedProfile", sedScript}, {"uncompress", uncompressScript}} {
			cmd := exec.Command("/bin/sh", "-s")
			cmd.Stdin = strings.NewReader(sc.script)
			cmd.Env = []string{pyPathEnv, "LC_ALL=C"}
			if out, runErr := cmd.CombinedOutput(); runErr != nil {
				t.Fatalf("%s with python3 failed: %v (%s)", sc.name, runErr, string(out))
			}
		}
		gotConf, _ := os.ReadFile(profilePath)
		gotHello, _ := os.ReadFile(filepath.Join(extractDir, "hello.txt"))
		if !strings.Contains(string(gotConf), "KEY=NEW_VAL\n") || strings.TrimSpace(string(gotHello)) != "hello-p608-pf" {
			t.Fatalf("python3 positive check mismatch: conf=%q hello=%q", string(gotConf), string(gotHello))
		}
	}

	// Part 2: PG16 step-types description hint & failure-staging projection (missing python3 vs generic sanitized error).
	h := sampleproduct.NewClusterHarness(t, 0)
	envBase := "/api/v1/environments/" + h.EnvID + "/deploy"
	p608PFRegisterSyntheticAgent(t, h, "node-a", 1)
	p608PFRegisterSyntheticAgent(t, h, "node-b", 2)

	var stResp struct {
		Items []execution.ExecutorDescriptor `json:"items"`
	}
	h.API(http.MethodGet, envBase+"/step-types", nil, http.StatusOK, &stResp)
	byType := map[string]execution.ExecutorDescriptor{}
	for _, it := range stResp.Items {
		byType[it.Type] = it
	}
	for _, pyType := range []string{"sedProfile", "uncompress"} {
		desc := byType[pyType].Description
		if !strings.Contains(desc, "PATH=/usr/bin:/bin") || !strings.Contains(desc, "/usr/bin/python3") {
			t.Fatalf("step-types[%s].description=%q must mention PATH=/usr/bin:/bin and /usr/bin/python3", pyType, desc)
		}
	}
	for _, posixType := range []string{"copyFile", "deleteFile"} {
		if strings.Contains(byType[posixType].Description, "python3") {
			t.Fatalf("POSIX step-types[%s].description=%q should not mention python3", posixType, byType[posixType].Description)
		}
	}

	rCopy := p608PFRegisterScript(t, h, "p608-pf-f3-copy", copyScript, "runner", map[string]string{}, false)
	rSed := p608PFRegisterScript(t, h, "p608-pf-f3-sed", sedScript, "runner", map[string]string{}, false)
	rDel := p608PFRegisterScript(t, h, "p608-pf-f3-del", delScript, "runner", map[string]string{}, false)
	digests := []string{rCopy.Digest, rSed.Digest, rDel.Digest}
	p608PFAckSignedRegistry(t, h, "node-a", 1, digests)
	p608PFAckSignedRegistry(t, h, "node-b", 2, digests)

	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name": "p608-pf-f3-staging", "version": "1",
		"steps": []p608PFMap{
			{"key": "s1-copy", "name": "步骤1复制", "type": "copyFile", "config": p608PFMap{
				"hosts": []string{"node-a", "node-b"}, "execUser": "runner",
				"fileParams": []p608PFMap{{"srcPath": profilePath, "destPath": filepath.Join(tmp, "copy.conf")}},
			}},
			{"key": "s2-sed", "name": "步骤2替换", "type": "sedProfile", "config": p608PFMap{
				"hosts": []string{"node-a", "node-b"}, "execUser": "runner",
				"fileParams": []p608PFMap{{"filePath": profilePath, "oldStr": "__OLD__", "newStr": "NEW_VAL"}},
			}},
			{"key": "s3-del", "name": "步骤3删除", "type": "deleteFile", "config": p608PFMap{
				"hosts": []string{"node-a", "node-b"}, "execUser": "runner",
				"fileParams": []p608PFMap{{"filePath": filepath.Join(tmp, "cleanup.tmp")}},
			}},
		},
	}, http.StatusCreated, &tpl)

	runStaging := func(stackName, nodeAMsg, nodeBMsg, wantTargetErr string, forbiddenSubstrs ...string) {
		t.Helper()
		var st deployapi.StackRecord
		h.API(http.MethodPost, envBase+"/stacks", p608PFMap{
			"name": stackName, "templateId": tpl.ID, "templateVersion": tpl.Version,
		}, http.StatusAccepted, &st)

		// Step 1 succeeds on both nodes.
		p608PFDrainAdvance(t, h, st.ExecutionRunID)
		for _, host := range []string{"node-a", "node-b"} {
			w := p608PFClaimAgentWork(t, h, host)
			if w == nil || w.ScriptDigest != rCopy.Digest {
				t.Fatalf("%s step 1 %s unexpected work %+v", stackName, host, w)
			}
			p608PFReportAgentResult(t, h, host, w, true, "ok")
		}

		// Step 2 fails with the test-specific raw agent messages.
		p608PFDrainAdvance(t, h, st.ExecutionRunID)
		for host, msg := range map[string]string{"node-a": nodeAMsg, "node-b": nodeBMsg} {
			w := p608PFClaimAgentWork(t, h, host)
			if w == nil || w.ScriptDigest != rSed.Digest {
				t.Fatalf("%s step 2 %s unexpected work %+v", stackName, host, w)
			}
			p608PFReportAgentResult(t, h, host, w, false, msg)
		}
		p608PFDrainAdvance(t, h, st.ExecutionRunID)

		// Step 3 must never be queued.
		for _, host := range []string{"node-a", "node-b"} {
			if w := p608PFClaimAgentWork(t, h, host); w != nil {
				t.Fatalf("%s step 3 deleteFile must stay cancelled, never queued to %s: %+v", stackName, host, w)
			}
		}

		var done deployapi.StackRecord
		h.API(http.MethodGet, envBase+"/stacks/"+st.ID, nil, http.StatusOK, &done)
		if done.Status != string(execution.StatusFailed) || done.Run == nil || len(done.Run.Steps) != 3 {
			t.Fatalf("%s unexpected terminal stack: %+v", stackName, done)
		}
		if done.Run.Steps[0].Status != execution.StatusSucceeded || done.Run.Steps[1].Status != execution.StatusFailed || done.Run.Steps[2].Status != execution.StatusCancelled {
			t.Fatalf("%s step statuses=[%s,%s,%s], want [succeeded,failed,cancelled]", stackName, done.Run.Steps[0].Status, done.Run.Steps[1].Status, done.Run.Steps[2].Status)
		}
		for _, tgt := range done.Run.Steps[1].Targets {
			if tgt.ErrorMessage != wantTargetErr {
				t.Fatalf("%s step 2 target %s err=%q, want exact %q", stackName, tgt.TargetKey, tgt.ErrorMessage, wantTargetErr)
			}
			for _, bad := range forbiddenSubstrs {
				if strings.Contains(tgt.ErrorMessage, bad) {
					t.Fatalf("%s step 2 target %s leaked %q in %q", stackName, tgt.TargetKey, bad, tgt.ErrorMessage)
				}
			}
		}
		for _, tgt := range done.Run.Steps[2].Targets {
			if tgt.Status != execution.StatusCancelled || !strings.Contains(tgt.ErrorMessage, "前置步骤") {
				t.Fatalf("%s step 3 target %s status=%s err=%q, want cancelled by upstream", stackName, tgt.TargetKey, tgt.Status, tgt.ErrorMessage)
			}
		}
	}

	// Run A: missing python3 -> closed-set diagnostic hint, no raw /bin/sh leak.
	runStaging(
		"p608-pf-f3-missing-py",
		"节点运维脚本失败 /bin/sh: 2: python3: not found",
		"节点受限环境缺少 /usr/bin/python3 解释器",
		wantMissingPythonHint,
		"/bin/sh: 2:",
	)

	// Run B: other host-action failures -> sanitized to exact "主机操作失败", zero raw stderr/canary leak.
	runStaging(
		"p608-pf-f3-other-fail",
		"节点运维脚本失败 permission denied: /etc/p608-canary-secret-9911",
		"节点运维脚本失败 ValueError: internal-stack-trace-canary-8822",
		"主机操作失败",
		"p608-canary-secret-9911", "internal-stack-trace-canary-8822", "permission denied", "ValueError",
	)
	t.Log("P6-08/F3 post-fix closed-set missing-python3 hint & sanitization contract verified")
}

// TestP608PostFixF4APICallRulesCreateUpdateOfflineOutboundPostgres enforces the post-fix P6-08/F4 contract
// 100% offline (zero external network I/O):
//  1. POST /api-call-rules rejects metadata/private/loopback/localhost prefixes offline with 422 (httpsPrefix) and persists 0 rules.
//  2. Valid public HTTPS rule succeeds (201, zero bearer leak in GET), and PUT /api-call-rules/{id} rejects every restricted prefix with 422 leaving the stored rule unchanged.
//  3. System outboundAllowlist admits explicitly allowlisted CIDR on create/update while keeping metadata & unlisted private blocked even if global outboundStrict=false.
//  4. Template save (sendAPI) enforces matching offline rejection for restricted & unmatched prefixes while admitting valid prefix (201).
func TestP608PostFixF4APICallRulesCreateUpdateOfflineOutboundPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envPrefix := "/api/v1/environments/" + h.EnvID
	rulesURL := envPrefix + "/api-call-rules"
	deployBase := envPrefix + "/deploy"

	viewer, _ := p608PFCreateMemberClient(t, h, "p608-pf-f4-viewer", "P608 规则只读", "read")
	viewer.API(http.MethodGet, rulesURL, nil, http.StatusOK, nil)
	viewer.API(http.MethodPost, rulesURL, map[string]any{
		"name":        "viewer-denied",
		"httpsPrefix": "https://api.example.invalid/v1",
		"authType":    "none",
	}, http.StatusForbidden, nil)

	blockedCases := []struct {
		name      string
		prefix    string
		sampleURL string
		wantMsg   string
	}{
		{"meta-aws", "https://169.254.169.254/latest", "https://169.254.169.254/latest/meta-data/", "出站安全策略"},
		{"rfc1918", "https://10.0.0.1/internal", "https://10.0.0.1/internal/ping", "出站安全策略"},
		{"loopback", "https://127.0.0.1/local", "https://127.0.0.1/local/ping", "出站安全策略"},
		{"localhost", "https://localhost/api", "https://localhost/api/ping", "出站安全策略"},
		{"meta-gcp", "https://metadata.google.internal/v1", "https://metadata.google.internal/v1/instance", "受保护元数据主机"},
	}

	// 1. POST /api-call-rules must reject ALL 5 restricted prefixes offline with 422 on httpsPrefix.
	for _, tc := range blockedCases {
		p608PFAssert422FieldMsg(t, h, http.MethodPost, rulesURL, map[string]any{
			"name":        "p608-pf-" + tc.name,
			"httpsPrefix": tc.prefix,
			"authType":    "none",
		}, nil, "httpsPrefix", tc.wantMsg)
	}

	var emptyList struct {
		Items []apicall.APICallRule `json:"items"`
	}
	h.API(http.MethodGet, rulesURL, nil, http.StatusOK, &emptyList)
	if len(emptyList.Items) != 0 {
		t.Fatalf("expected 0 persisted rules after rejected POSTs, got %d", len(emptyList.Items))
	}

	hasSendAPI := func() bool {
		var resp struct {
			Items []execution.ExecutorDescriptor `json:"items"`
		}
		h.API(http.MethodGet, deployBase+"/step-types", nil, http.StatusOK, &resp)
		for _, it := range resp.Items {
			if it.Type == execution.APICallType {
				return it.Available
			}
		}
		return false
	}
	if hasSendAPI() {
		t.Fatal("sendAPI must stay unavailable when 0 valid rules exist")
	}

	// 2. Valid public rule creates cleanly (201), never leaks bearer secret, and enables sendAPI.
	const syntheticToken = "p608-pf-offline-bearer-secret-never-leaked"
	var validRule apicall.APICallRule
	h.API(http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-valid-public",
		"httpsPrefix": "https://api.example.invalid/v1",
		"authType":    "bearer",
		"credentials": map[string]string{"token": syntheticToken},
	}, http.StatusCreated, &validRule)
	if validRule.ID == "" || !validRule.HasCredentials {
		t.Fatalf("unexpected valid rule: %+v", validRule)
	}
	listResp := h.DoRaw(http.MethodGet, rulesURL, nil, nil)
	listRaw, _ := io.ReadAll(listResp.Body)
	_ = listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK || bytes.Contains(listRaw, []byte(syntheticToken)) {
		t.Fatalf("GET api-call-rules failed (%d) or leaked bearer token", listResp.StatusCode)
	}
	if !hasSendAPI() {
		t.Fatal("sendAPI should become available after adding valid public rule")
	}

	// Viewer PUT on existing rule must be 403.
	viewer.API(http.MethodPut, rulesURL+"/"+validRule.ID, map[string]any{
		"name":        "viewer-put-denied",
		"httpsPrefix": "https://api.example.invalid/v2",
		"authType":    "none",
	}, http.StatusForbidden, nil)

	// 3. PUT /api-call-rules/{id} must reject ALL 5 restricted prefixes offline with 422 and keep stored prefix unchanged.
	for _, tc := range blockedCases {
		p608PFAssert422FieldMsg(t, h, http.MethodPut, rulesURL+"/"+validRule.ID, map[string]any{
			"name":        "p608-pf-put-" + tc.name,
			"httpsPrefix": tc.prefix,
			"authType":    "none",
		}, nil, "httpsPrefix", tc.wantMsg)
	}
	var afterBlockedPut struct {
		Items []apicall.APICallRule `json:"items"`
	}
	h.API(http.MethodGet, rulesURL, nil, http.StatusOK, &afterBlockedPut)
	if len(afterBlockedPut.Items) != 1 || afterBlockedPut.Items[0].HTTPSPrefix != "https://api.example.invalid/v1" {
		t.Fatalf("blocked PUT altered stored rule: %+v", afterBlockedPut.Items)
	}

	// Valid public PUT update succeeds (200).
	var updatedRule apicall.APICallRule
	h.API(http.MethodPut, rulesURL+"/"+validRule.ID, map[string]any{
		"name":        "p608-pf-valid-public-v2",
		"httpsPrefix": "https://api.example.invalid/v2",
		"authType":    "none",
	}, http.StatusOK, &updatedRule)
	if updatedRule.HTTPSPrefix != "https://api.example.invalid/v2" {
		t.Fatalf("updated prefix=%q want https://api.example.invalid/v2", updatedRule.HTTPSPrefix)
	}

	// 4. Outbound allowlist & always-strict parity.
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"10.20.30.40/32"},
	}, http.StatusOK, nil)
	var allowRule apicall.APICallRule
	h.API(http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-allowlisted-cidr",
		"httpsPrefix": "https://10.20.30.40:8443/hooks",
		"authType":    "none",
	}, http.StatusCreated, &allowRule)
	// Unlisted private & metadata remain 422 even with allowlist present.
	p608PFAssert422FieldMsg(t, h, http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-unlisted-private",
		"httpsPrefix": "https://10.0.0.1/internal",
		"authType":    "none",
	}, nil, "httpsPrefix", "出站安全策略")
	p608PFAssert422FieldMsg(t, h, http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-meta-still-blocked",
		"httpsPrefix": "https://169.254.169.254/latest",
		"authType":    "none",
	}, nil, "httpsPrefix", "出站安全策略")

	// Even when global outboundStrict=false, api-call-rules admission stays fail-closed strict (422).
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    false,
		"outboundAllowlist": []string{},
	}, http.StatusOK, nil)
	p608PFAssert422FieldMsg(t, h, http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-strict-even-when-global-off",
		"httpsPrefix": "https://10.0.0.1/internal",
		"authType":    "none",
	}, nil, "httpsPrefix", "出站安全策略")
	p608PFAssert422FieldMsg(t, h, http.MethodPut, rulesURL+"/"+validRule.ID, map[string]any{
		"name":        "p608-pf-put-strict-when-global-off",
		"httpsPrefix": "https://127.0.0.1/local",
		"authType":    "none",
	}, nil, "httpsPrefix", "出站安全策略")
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{},
	}, http.StatusOK, nil)

	// 5. Offline template save (sendAPI) rejects restricted & unmatched URLs (422) and accepts matched valid prefix (201).
	saveSendAPI := func(name, targetURL string) *http.Response {
		return h.DoRaw(http.MethodPost, deployBase+"/templates", p608PFMap{
			"name":    name,
			"version": "1",
			"steps": []p608PFMap{{
				"key": "call", "name": name, "type": execution.APICallType,
				"config": p608PFMap{"apiUrl": targetURL, "apiType": "POST"},
			}},
		}, nil)
	}
	for _, tc := range blockedCases {
		status, envErr := p608PFReadFieldErrors(t, saveSendAPI("tpl-"+tc.name, tc.sampleURL))
		if status != http.StatusUnprocessableEntity || len(envErr.Error.Details.Fields) == 0 ||
			envErr.Error.Details.Fields[0].Field != "steps[0].config.apiUrl" ||
			!strings.Contains(envErr.Error.Details.Fields[0].Message, tc.wantMsg) {
			t.Fatalf("template %s got HTTP %d fields=%+v, want 422 steps[0].config.apiUrl (%s)", tc.name, status, envErr.Error.Details.Fields, tc.wantMsg)
		}
	}
	statusOut, errOut := p608PFReadFieldErrors(t, saveSendAPI("tpl-outside", "https://api.example.invalid/outside/ping"))
	if statusOut != http.StatusUnprocessableEntity || len(errOut.Error.Details.Fields) == 0 ||
		errOut.Error.Details.Fields[0].Field != "steps[0].config.apiUrl" ||
		!strings.Contains(errOut.Error.Details.Fields[0].Message, "没有登记接口调用规则") {
		t.Fatalf("outside prefix got HTTP %d fields=%+v", statusOut, errOut.Error.Details.Fields)
	}
	okResp := saveSendAPI("tpl-allowed", "https://api.example.invalid/v2/ping")
	defer okResp.Body.Close()
	if okResp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(okResp.Body)
		t.Fatalf("allowed sendAPI template save got HTTP %d: %s", okResp.StatusCode, string(raw))
	}
	t.Log("P6-08/F4 post-fix offline create/update/allowlist/template outbound admission verified")
}
