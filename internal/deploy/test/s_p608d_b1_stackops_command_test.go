package deploy_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type b1Map = map[string]any

type b1OpsView struct {
	StackID                   string                     `json:"stackId"`
	BindingState              string                     `json:"bindingState"`
	CheckBinding              string                     `json:"checkBinding"`
	CommandBinding            string                     `json:"commandBinding"`
	CommandExecutionAvailable bool                       `json:"commandExecutionAvailable"`
	CommandUnavailableReason  string                     `json:"commandUnavailableReason"`
	CommandTargets            []stack.CommandTarget      `json:"commandTargets"`
	Members                   []stack.CheckMember        `json:"members"`
	Commands                  []contract.StackOpsCommand `json:"commands"`
}

func b1ExecSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func b1ReadRaw(t *testing.T, resp *http.Response) (int, http.Header, []byte) {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, resp.Header.Clone(), raw
}

func b1CreateMember(t *testing.T, h *sampleproduct.ClusterHarness, username, name, level string) (*sampleproduct.ClusterHarness, string) {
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
	permanent := "B1Pass9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{
		"current": created.TemporaryPassword,
		"new":     permanent,
	}, http.StatusOK, nil)
	login(permanent)
	return &member, created.Account.ID
}

func b1CreatePAT(t *testing.T, member *sampleproduct.ClusterHarness, name string, envs, perms []string) string {
	t.Helper()
	var created struct {
		Token string `json:"token"`
	}
	member.API(http.MethodPost, "/api/v1/me/tokens", b1Map{
		"name":             name,
		"expiresInDays":    7,
		"scopeEnvs":        envs,
		"scopePermissions": perms,
	}, http.StatusCreated, &created)
	if created.Token == "" {
		t.Fatalf("empty PAT returned for %s", name)
	}
	return created.Token
}

func b1DoBearer(t *testing.T, h *sampleproduct.ClusterHarness, token, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, h.HTTP.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	status, _, raw := b1ReadRaw(t, resp)
	return status, raw
}

func b1RegisterScript(t *testing.T, h *sampleproduct.ClusterHarness, name, content, execUser string, paramRules map[string]string, waitSync bool) ops.ScriptRecord {
	t.Helper()
	var rec ops.ScriptRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts", b1Map{
		"scriptName":  name,
		"scriptDesc":  "S-P608D-B1 独立验收脚本 " + name,
		"type":        "shell",
		"content":     content,
		"executeUser": execUser,
		"paramRules":  paramRules,
		"grade":       "ordinary",
	}, http.StatusCreated, &rec)
	if !waitSync {
		return rec
	}
	hosts := h.AgentNames()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var pre ops.ScriptPrecheckResult
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts/precheck", b1Map{
			"scriptId":    rec.ID,
			"targetHosts": hosts,
		}, http.StatusOK, &pre)
		if pre.Ready && len(pre.MissingNodes) == 0 {
			return rec
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for agents to sync script %s", name)
	return rec
}

func b1WaitStackTerminal(t *testing.T, h *sampleproduct.ClusterHarness, stackID string, timeout time.Duration) deployapi.StackRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var st deployapi.StackRecord
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+stackID, nil, http.StatusOK, &st)
		switch st.Status {
		case string(execution.StatusSucceeded), string(execution.StatusFailed), string(execution.StatusCancelled), string(execution.StatusManualIntervention):
			return st
		}
		if st.ExecutionRunID != "" {
			_, _ = h.Server.ExecutionService().AdvanceRun(t.Context(), st.ExecutionRunID)
		}
		time.Sleep(120 * time.Millisecond)
	}
	var last deployapi.StackRecord
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+stackID, nil, http.StatusOK, &last)
	t.Fatalf("stack %s did not reach terminal state (last=%s)", stackID, last.Status)
	return last
}

func b1RegisterSyntheticAgent(t *testing.T, h *sampleproduct.ClusterHarness, host, addr string) string {
	t.Helper()
	tok := "b1-agent-" + host
	b1ExecSQL(t, h.DB, `INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen)
		VALUES($1,$2,$1,$3,'staging',$4,now())`, host, h.EnvID, addr, store.TokenDigest(tok))
	return host
}

func b1AckSignedRegistry(t *testing.T, h *sampleproduct.ClusterHarness, host string, keyByte byte, digests []string) {
	t.Helper()
	envDB := h.EnvDB()
	key := bytes.Repeat([]byte{keyByte}, agentproto.ScriptSigningKeyBytes)
	tx, err := envDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := ops.BuildSignedScriptRegistryTx(t.Context(), tx, h.EnvID, h.EnvID, host, "staging", key, 1, false)
	_ = tx.Rollback()
	if err != nil {
		t.Fatalf("BuildSignedScriptRegistryTx(%s): %v", host, err)
	}
	if err := agentproto.VerifyScriptRegistry(&bundle, host, key, 1); err != nil {
		t.Fatalf("VerifyScriptRegistry(%s): %v", host, err)
	}
	body, _ := json.Marshal(agentproto.ScriptRegistryAck{Revision: bundle.Revision, KeyVersion: 1, Digests: digests})
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.ScriptRegistryAckPath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer b1-agent-"+host)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	status, _, raw := b1ReadRaw(t, resp)
	if status != http.StatusOK {
		t.Fatalf("ack %s got HTTP %d: %s", host, status, string(raw))
	}
}

func b1ClaimAgentWork(t *testing.T, h *sampleproduct.ClusterHarness, host string) *agentproto.OperationWork {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.OperationPrefix+"claim", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer b1-agent-"+host)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	status, _, raw := b1ReadRaw(t, resp)
	if status != http.StatusOK {
		t.Fatalf("claim %s got HTTP %d: %s", host, status, string(raw))
	}
	var out struct {
		Work *agentproto.OperationWork `json:"work"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out.Work
}

func b1ReportAgentResult(t *testing.T, h *sampleproduct.ClusterHarness, host string, work *agentproto.OperationWork, payload b1Map, wantStatus int) []byte {
	t.Helper()
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.OperationPrefix+work.ID+"/result", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer b1-agent-"+host)
	req.Header.Set("X-Lease-Token", work.Lease)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	status, _, raw := b1ReadRaw(t, resp)
	if status != wantStatus {
		t.Fatalf("report %s got HTTP %d, want %d: %s", host, status, wantStatus, string(raw))
	}
	return raw
}

func b1OpsJobCounts(t *testing.T, envDB *sql.DB) string {
	t.Helper()
	var s string
	err := envDB.QueryRow(`SELECT jsonb_build_array(
		(SELECT count(*) FROM ops_jobs),
		(SELECT count(*) FROM ops_basic_jobs),
		(SELECT count(*) FROM ops_basic_targets))::text`).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func b1DrainAdvance(t *testing.T, h *sampleproduct.ClusterHarness, runID string) {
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

// TestSP608DB1ModernWholeStackCommandDualRealAgentsPostgres independently verifies S-P608D-B1
// end-to-end on isolated PG16 with TWO real hiops-agent OS processes:
//   - GET ops returns independent commandBinding & commandTargets[{memberId,hostName,channel}] unaffected by checkBinding updates
//   - POST run enforces strict payload (expectedBinding + optional confirmEnvironment only), rejects missing/drifted binding (409),
//     rejects client target/param overrides (400), rejects sensitive/per-host placeholders (422), and enforces production confirmEnvironment (422)
//   - Dual real agents return different verifiable exitCodes (node-1: success exitCode=0, node-2: fail exitCode=42) accurately
//     attributed per memberId/targetId/hostName with closed-set diagnostics and zero stdout/stderr/secret leakage.
func TestSP608DB1ModernWholeStackCommandDualRealAgentsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	stopSched := h.StartScheduler("b1-real-sched")
	defer stopSched()

	hosts := h.AgentNames()
	if len(hosts) != 2 {
		t.Fatalf("expected 2 real agents, got %v", hosts)
	}
	execUser := sampleproduct.CurrentOSUser(t)
	envBase := "/api/v1/environments/" + h.EnvID + "/deploy"
	proofDir := t.TempDir()
	if err := os.Chmod(proofDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Deploy a real 2-node modern stack via approved script.
	deployRec := b1RegisterScript(t, h, "b1-deploy-init", "#!/bin/sh\nset -eu\necho deployed\n", execUser, map[string]string{}, true)

	// D62 starts both shells in the same account's home directory. Match each
	// direct child to the real agent that launched it, independently of cwd.
	pid1, pid2 := h.Agents[0].PID(), h.Agents[1].PID()
	if pid1 <= 0 || pid2 <= 0 || pid1 == pid2 {
		t.Fatalf("expected distinct agent processes, got %d and %d", pid1, pid2)
	}
	cmdScript := fmt.Sprintf(`#!/bin/sh
set -eu
proof='%s'
case "$PPID" in
  %d)
    printf 'TAG=%%s\nSTACK=%%s\n' "$OPS_TAG" "$STACK_REF" > "$proof/node1.proof"
    printf 'STDOUT_CANARY_NODE1_NEVER_LEAK\n'
    exit 0
    ;;
  %d)
    printf 'TAG=%%s\nSTACK=%%s\n' "$OPS_TAG" "$STACK_REF" > "$proof/node2.proof"
    printf 'STDERR_CANARY_NODE2_NEVER_LEAK\n' >&2
    exit 42
    ;;
  *)
    exit 99
    ;;
esac
`, strings.ReplaceAll(proofDir, "'", "'\\''"), pid1, pid2)
	cmdRec := b1RegisterScript(t, h, "b1-dual-exit-cmd", cmdScript, execUser, map[string]string{
		"OPS_TAG":   "^[A-Za-z0-9._-]{1,64}$",
		"STACK_REF": "^[A-Za-z0-9._-]{1,64}$",
	}, true)

	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", b1Map{
		"name":    "b1-modern-dual-tpl",
		"version": "1",
		"parameters": []b1Map{
			{"key": "TARGET_HOSTS", "type": "host"},
			{"key": "OPS_TAG", "type": "string"},
			{"key": "DB_SECRET", "type": "string", "sensitive": true},
		},
		"steps": []b1Map{{
			"key": "install", "name": "安装节点", "type": "script",
			"config": b1Map{
				"scriptId": deployRec.ID,
				"execUser": execUser,
				"hosts":    "${TARGET_HOSTS}",
			},
		}},
	}, http.StatusCreated, &tpl)

	var st deployapi.StackRecord
	h.API(http.MethodPost, envBase+"/stacks", b1Map{
		"name":            "b1-modern-stack",
		"templateId":      tpl.ID,
		"templateVersion": tpl.Version,
		"parameters": map[string]any{
			"TARGET_HOSTS": strings.Join(hosts, ","),
			"OPS_TAG":      "rel-2026-ok",
			"DB_SECRET":    "b1-secret-must-never-expand",
		},
	}, http.StatusAccepted, &st)
	done := b1WaitStackTerminal(t, h, st.ID, 25*time.Second)
	if done.Status != string(execution.StatusSucceeded) {
		t.Fatalf("deploy stack status=%s, want succeeded", done.Status)
	}

	// 3. Configure template stack-ops with valid command, sensitive-ref command, per-host placeholder command, and 1 status check.
	saveOps := func(checks []b1Map) {
		h.API(http.MethodPut, envBase+"/templates/"+tpl.ID+"/stack-ops?version="+tpl.Version, b1Map{
			"templateVersion": tpl.Version,
			"commands": []b1Map{
				{
					"commandName":    "dual-diff",
					"scriptId":       cmdRec.ID,
					"execUser":       execUser,
					"timeoutSeconds": 60,
					"paramMappings": map[string]string{
						"OPS_TAG":   "${OPS_TAG}",
						"STACK_REF": "${stackId}",
					},
				},
				{
					"commandName":    "bad-secret",
					"scriptId":       cmdRec.ID,
					"execUser":       execUser,
					"timeoutSeconds": 60,
					"paramMappings": map[string]string{
						"OPS_TAG":   "${DB_SECRET}",
						"STACK_REF": "${stackId}",
					},
				},
				{
					"commandName":    "bad-perhost",
					"scriptId":       cmdRec.ID,
					"execUser":       execUser,
					"timeoutSeconds": 60,
					"paramMappings": map[string]string{
						"OPS_TAG":   "${hostName}",
						"STACK_REF": "${stackId}",
					},
				},
			},
			"statusChecks": checks,
		}, http.StatusOK, nil)
	}
	saveOps([]b1Map{{
		"name": "proc-1", "checkType": "process", "timeoutSeconds": 10,
		"config": b1Map{"processName": "hiops-agent"},
	}})

	// 4. GET ops: independent commandBinding & commandTargets, decoupled from statusChecks/checkBinding.
	var ops1 b1OpsView
	h.API(http.MethodGet, envBase+"/stacks/"+st.ID+"/ops", nil, http.StatusOK, &ops1)
	if ops1.BindingState != "verified" || !ops1.CommandExecutionAvailable || len(ops1.CommandBinding) != 64 || len(ops1.CheckBinding) != 64 {
		t.Fatalf("unexpected ops view: %+v", ops1)
	}
	if ops1.CommandBinding == ops1.CheckBinding {
		t.Fatal("commandBinding must be cryptographically independent from checkBinding")
	}
	if len(ops1.CommandTargets) != 2 || ops1.CommandTargets[0].HostName != hosts[0] || ops1.CommandTargets[1].HostName != hosts[1] ||
		ops1.CommandTargets[0].Channel != "agent" || ops1.CommandTargets[1].Channel != "agent" ||
		ops1.CommandTargets[0].MemberID == "" || ops1.CommandTargets[1].MemberID == "" ||
		ops1.CommandTargets[0].MemberID == ops1.CommandTargets[1].MemberID {
		t.Fatalf("unexpected commandTargets: %+v", ops1.CommandTargets)
	}

	// Adding a second status check MUST change checkBinding while keeping commandBinding identical.
	saveOps([]b1Map{
		{"name": "proc-1", "checkType": "process", "timeoutSeconds": 10, "config": b1Map{"processName": "hiops-agent"}},
		{"name": "proc-2", "checkType": "process", "timeoutSeconds": 10, "config": b1Map{"processName": "sh"}},
	})
	var ops2 b1OpsView
	h.API(http.MethodGet, envBase+"/stacks/"+st.ID+"/ops", nil, http.StatusOK, &ops2)
	if ops2.CheckBinding == ops1.CheckBinding {
		t.Fatal("expected checkBinding to change when statusChecks changed")
	}
	if ops2.CommandBinding != ops1.CommandBinding {
		t.Fatalf("commandBinding must stay independent of statusChecks: before=%s after=%s", ops1.CommandBinding, ops2.CommandBinding)
	}

	runPath := envBase + "/stacks/" + st.ID + "/ops/commands/dual-diff/run"

	// 5. Strict request guards: client override fields -> 400; missing/drifted binding -> 409; sensitive/per-host param -> 422.
	for _, badBody := range []b1Map{
		{"expectedBinding": ops2.CommandBinding, "hostName": hosts[0]},
		{"expectedBinding": ops2.CommandBinding, "memberId": ops2.CommandTargets[0].MemberID},
		{"expectedBinding": ops2.CommandBinding, "parameters": map[string]string{"OPS_TAG": "override"}},
		{"expectedBinding": "not-64-hex"},
	} {
		code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, runPath, badBody, nil))
		if code != http.StatusBadRequest {
			t.Fatalf("bad override payload %+v got HTTP %d, want 400", badBody, code)
		}
	}
	for _, badBindingBody := range []any{
		b1Map{},
		b1Map{"expectedBinding": strings.Repeat("a", 64)},
		b1Map{"expectedBinding": ops2.CheckBinding}, // checkBinding cannot substitute for commandBinding!
	} {
		code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, runPath, badBindingBody, nil))
		if code != http.StatusConflict {
			t.Fatalf("missing/wrong binding %+v got HTTP %d, want 409", badBindingBody, code)
		}
	}
	for _, badCmd := range []string{"bad-secret", "bad-perhost"} {
		code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, envBase+"/stacks/"+st.ID+"/ops/commands/"+badCmd+"/run", b1Map{
			"expectedBinding": ops2.CommandBinding,
		}, nil))
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("command %s got HTTP %d, want 422", badCmd, code)
		}
	}

	// 6. Execute whole-stack command once with valid expectedBinding -> 200 unified jobId + commandBinding + 2 receipts.
	var runResp stackops.DeployStackOpsCommandRunResponse
	h.API(http.MethodPost, runPath, b1Map{"expectedBinding": ops2.CommandBinding}, http.StatusOK, &runResp)
	if len(runResp.JobID) != 32 || runResp.StackID != st.ID || runResp.CommandName != "dual-diff" ||
		runResp.CommandBinding != ops2.CommandBinding || runResp.Receipt != nil || len(runResp.Receipts) != 2 {
		t.Fatalf("unexpected run response: %+v", runResp)
	}
	receiptByHost := map[string]stackops.StackCommandReceipt{}
	for i, rc := range runResp.Receipts {
		if rc.JobID != runResp.JobID || rc.MemberID != ops2.CommandTargets[i].MemberID ||
			rc.HostName != ops2.CommandTargets[i].HostName || rc.Channel != "agent" || rc.Status != "queued" || rc.TargetID == "" {
			t.Fatalf("unexpected receipt[%d]: %+v", i, rc)
		}
		receiptByHost[rc.HostName] = rc
	}

	// 7. Poll GET /jobs/{jobId} until both real agents complete; verify attribution, real exitCodes (0 vs 42), closed-set diagnostic & zero leak.
	jobURL := envBase + "/stacks/" + st.ID + "/ops/commands/dual-diff/jobs/" + runResp.JobID
	var finalJob stackops.StackCommandJob
	var finalRaw []byte
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		code, hdr, raw := b1ReadRaw(t, h.DoRaw(http.MethodGet, jobURL, nil, nil))
		if code != http.StatusOK {
			t.Fatalf("GET job returned HTTP %d: %s", code, string(raw))
		}
		if hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("GET job missing Cache-Control: no-store, got %q", hdr.Get("Cache-Control"))
		}
		var view stackops.StackCommandJob
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		if view.Status != "queued" && view.Status != "running" {
			finalJob = view
			finalRaw = raw
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if finalJob.Status != "fail" || finalJob.FinishedAt == "" || len(finalJob.Targets) != 2 {
		t.Fatalf("expected terminal fail job with 2 targets, got %+v", finalJob)
	}
	byHost := map[string]stackops.StackCommandJobTarget{}
	for _, tg := range finalJob.Targets {
		rc := receiptByHost[tg.HostName]
		if tg.MemberID != rc.MemberID || tg.TargetID != rc.TargetID || tg.Channel != "agent" {
			t.Fatalf("target attribution mismatch: target=%+v receipt=%+v", tg, rc)
		}
		byHost[tg.HostName] = tg
	}
	n1, n2 := byHost[hosts[0]], byHost[hosts[1]]
	if n1.Status != "success" || n1.ExitCode == nil || *n1.ExitCode != 0 || n1.FinishedAt == "" || n1.Diagnostic != "" {
		t.Fatalf("node-1 target mismatch: %+v", n1)
	}
	if n2.Status != "fail" || n2.ExitCode == nil || *n2.ExitCode != 42 || n2.FinishedAt == "" || n2.Diagnostic != "已登记脚本非零退出" {
		t.Fatalf("node-2 target mismatch: %+v", n2)
	}
	for _, secret := range []string{"STDOUT_CANARY_NODE1_NEVER_LEAK", "STDERR_CANARY_NODE2_NEVER_LEAK", "b1-secret-must-never-expand", "node1.proof"} {
		if bytes.Contains(finalRaw, []byte(secret)) {
			t.Fatalf("GET job leaked forbidden raw content %q in %s", secret, string(finalRaw))
		}
	}
	for _, proofName := range []string{"node1.proof", "node2.proof"} {
		raw, err := os.ReadFile(filepath.Join(proofDir, proofName))
		if err != nil {
			t.Fatalf("missing physical proof %s: %v", proofName, err)
		}
		want := fmt.Sprintf("TAG=rel-2026-ok\nSTACK=%s\n", st.ID)
		if string(raw) != want {
			t.Fatalf("%s got %q, want %q", proofName, string(raw), want)
		}
	}

	// 8. Production environment confirmEnvironment enforcement on POST run.
	var envName string
	if err := h.DB.QueryRow(`SELECT name FROM env_environments WHERE id=$1`, h.EnvID).Scan(&envName); err != nil {
		t.Fatal(err)
	}
	b1ExecSQL(t, h.DB, `UPDATE env_environments SET environment_class='production' WHERE id=$1`, h.EnvID)
	codeNoConfirm, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, runPath, b1Map{
		"expectedBinding": ops2.CommandBinding,
	}, nil))
	if codeNoConfirm != http.StatusUnprocessableEntity {
		t.Fatalf("production run without confirmEnvironment got HTTP %d, want 422", codeNoConfirm)
	}
	codeWrongConfirm, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, runPath, b1Map{
		"expectedBinding":    ops2.CommandBinding,
		"confirmEnvironment": "错误的环境名",
	}, nil))
	if codeWrongConfirm != http.StatusUnprocessableEntity {
		t.Fatalf("production run with wrong confirmEnvironment got HTTP %d, want 422", codeWrongConfirm)
	}
	var prodRun stackops.DeployStackOpsCommandRunResponse
	h.API(http.MethodPost, runPath, b1Map{
		"expectedBinding":    ops2.CommandBinding,
		"confirmEnvironment": envName,
	}, http.StatusOK, &prodRun)
	if prodRun.JobID == "" || prodRun.JobID == runResp.JobID {
		t.Fatalf("expected new production jobId, got %+v", prodRun)
	}
	t.Log("S-P608D-B1 dual real hiops-agent nodes whole-stack command & per-host exitCode readback verified")
}

// TestSP608DB1AdversarialGuardsUnknownExitAndPartialAtomicityPostgres independently verifies
// all S-P608D-B1 security, atomicity, projection, cross-scope, authz, old members, and legacy invariants on PG16.
func TestSP608DB1AdversarialGuardsUnknownExitAndPartialAtomicityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envBase := "/api/v1/environments/" + h.EnvID + "/deploy"
	envDB := h.EnvDB()

	b1RegisterSyntheticAgent(t, h, "node-a", "192.0.2.41")
	b1RegisterSyntheticAgent(t, h, "node-b", "192.0.2.42")

	deployRec := b1RegisterScript(t, h, "b1-syn-deploy", "#!/bin/sh\necho ok\n", "runner", map[string]string{}, false)
	cmdMainRec := b1RegisterScript(t, h, "b1-syn-cmd-main", "#!/bin/sh\necho run-main\n", "runner", map[string]string{}, false)
	cmdOtherRec := b1RegisterScript(t, h, "b1-syn-cmd-other", "#!/bin/sh\necho run-other\n", "runner", map[string]string{}, false)

	// Initially sync deploy script to both nodes, and cmdMain ONLY to node-a (node-b missing!).
	b1AckSignedRegistry(t, h, "node-a", 1, []string{deployRec.Digest, cmdMainRec.Digest, cmdOtherRec.Digest})
	b1AckSignedRegistry(t, h, "node-b", 2, []string{deployRec.Digest})

	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", b1Map{
		"name":       "b1-syn-tpl",
		"version":    "1",
		"parameters": []b1Map{{"key": "TARGET_HOSTS", "type": "host"}},
		"steps": []b1Map{{
			"key": "install", "name": "安装", "type": "script",
			"config": b1Map{"scriptId": deployRec.ID, "execUser": "runner", "hosts": "${TARGET_HOSTS}"},
		}},
	}, http.StatusCreated, &tpl)

	deployModernStack := func(name string) deployapi.StackRecord {
		t.Helper()
		var st deployapi.StackRecord
		h.API(http.MethodPost, envBase+"/stacks", b1Map{
			"name": name, "templateId": tpl.ID, "templateVersion": tpl.Version,
			"parameters": map[string]any{"TARGET_HOSTS": "node-a,node-b"},
		}, http.StatusAccepted, &st)
		b1DrainAdvance(t, h, st.ExecutionRunID)
		for _, host := range []string{"node-a", "node-b"} {
			w := b1ClaimAgentWork(t, h, host)
			if w == nil || w.ScriptDigest != deployRec.Digest {
				t.Fatalf("%s %s unexpected deploy work: %+v", name, host, w)
			}
			b1ReportAgentResult(t, h, host, w, b1Map{"success": true, "exitCode": 0, "message": "ok"}, http.StatusOK)
		}
		b1DrainAdvance(t, h, st.ExecutionRunID)
		var done deployapi.StackRecord
		h.API(http.MethodGet, envBase+"/stacks/"+st.ID, nil, http.StatusOK, &done)
		if done.Status != string(execution.StatusSucceeded) {
			t.Fatalf("%s stack status=%s, want succeeded", name, done.Status)
		}
		return done
	}

	stack1 := deployModernStack("b1-syn-stack-1")
	stack2 := deployModernStack("b1-syn-stack-2")

	var cmdMainID, cmdOtherID, cmdShortID string
	saveSynOps := func(mainTimeout int, checks []b1Map) {
		cmds := []b1Map{
			{"id": cmdMainID, "commandName": "cmd-main", "scriptId": cmdMainRec.ID, "execUser": "runner", "timeoutSeconds": mainTimeout},
			{"id": cmdOtherID, "commandName": "cmd-other", "scriptId": cmdOtherRec.ID, "execUser": "runner", "timeoutSeconds": 60},
			{"id": cmdShortID, "commandName": "cmd-short", "scriptId": cmdMainRec.ID, "execUser": "runner", "timeoutSeconds": 1},
		}
		var saved contract.StackOpsConfig
		h.API(http.MethodPut, envBase+"/templates/"+tpl.ID+"/stack-ops?version="+tpl.Version, b1Map{
			"templateVersion": tpl.Version,
			"commands":        cmds,
			"statusChecks":    checks,
		}, http.StatusOK, &saved)
		for _, c := range saved.Commands {
			switch c.CommandName {
			case "cmd-main":
				cmdMainID = c.ID
			case "cmd-other":
				cmdOtherID = c.ID
			case "cmd-short":
				cmdShortID = c.ID
			}
		}
	}
	saveSynOps(60, []b1Map{})

	var opsView b1OpsView
	h.API(http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops", nil, http.StatusOK, &opsView)
	if !opsView.CommandExecutionAvailable || len(opsView.CommandBinding) != 64 || len(opsView.CommandTargets) != 2 {
		t.Fatalf("unexpected stack1 ops view: %+v", opsView)
	}

	// 1. Missing 1 member (node-b lacks cmdMainRec digest) -> MUST reject whole group (422) with ZERO partial acceptance!
	beforeCounts := b1OpsJobCounts(t, envDB)
	run1Path := envBase + "/stacks/" + stack1.ID + "/ops/commands/cmd-main/run"
	codePartial, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, nil))
	if codePartial != http.StatusUnprocessableEntity {
		t.Fatalf("missing 1 member sync got HTTP %d, want 422", codePartial)
	}
	if afterCounts := b1OpsJobCounts(t, envDB); afterCounts != beforeCounts {
		t.Fatalf("missing 1 member leaked partial job rows: before=%s after=%s", beforeCounts, afterCounts)
	}

	// Now sync cmdMainRec & cmdOtherRec to node-b as well.
	b1AckSignedRegistry(t, h, "node-b", 2, []string{deployRec.Digest, cmdMainRec.Digest, cmdOtherRec.Digest})

	// 2. Admit job1 -> verify in-flight duplicate POST run returns 409 (queued AND running) with zero extra rows.
	var run1 stackops.DeployStackOpsCommandRunResponse
	h.API(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, http.StatusOK, &run1)
	countsAfterRun1 := b1OpsJobCounts(t, envDB)
	if codeDup, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, nil)); codeDup != http.StatusConflict {
		t.Fatalf("in-flight queued duplicate got HTTP %d, want 409", codeDup)
	}
	if b1OpsJobCounts(t, envDB) != countsAfterRun1 {
		t.Fatal("duplicate 409 must not insert extra job rows")
	}

	// Claim both nodes; verify still 409 while running, AND verify agent /result rejects forged exitCode combinations (422).
	wA := b1ClaimAgentWork(t, h, "node-a")
	wB := b1ClaimAgentWork(t, h, "node-b")
	if wA == nil || wB == nil {
		t.Fatalf("expected both nodes to claim job1: wA=%+v wB=%+v", wA, wB)
	}
	if codeDupRun, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, nil)); codeDupRun != http.StatusConflict {
		t.Fatalf("in-flight running duplicate got HTTP %d, want 409", codeDupRun)
	}

	// Forged/invalid exitCode payloads MUST be rejected by Agent report endpoint with 422.
	for _, forged := range []b1Map{
		{"success": true, "exitCode": 1, "message": "forged"},
		{"success": false, "exitCode": 0, "message": "forged"},
		{"success": false, "exitCode": 256, "message": "forged"},
		{"success": false, "exitCode": -1, "message": "forged"},
		{"success": false, "canceled": true, "exitCode": 1, "message": "forged"},
	} {
		b1ReportAgentResult(t, h, "node-a", wA, forged, http.StatusUnprocessableEntity)
	}

	// 3. Missing credible exitCode: node-a succeeds WITHOUT exitCode, node-b fails WITHOUT exitCode + sensitive canary stderr.
	b1ReportAgentResult(t, h, "node-a", wA, b1Map{"success": true, "message": "raw-ok-canary"}, http.StatusOK)
	b1ReportAgentResult(t, h, "node-b", wB, b1Map{"success": false, "message": "permission denied: /etc/b1-secret-canary"}, http.StatusOK)

	job1URL := envBase + "/stacks/" + stack1.ID + "/ops/commands/cmd-main/jobs/" + run1.JobID
	codeJ1, hdrJ1, rawJ1 := b1ReadRaw(t, h.DoRaw(http.MethodGet, job1URL, nil, nil))
	if codeJ1 != http.StatusOK || hdrJ1.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET job1 HTTP %d cc=%q body=%s", codeJ1, hdrJ1.Get("Cache-Control"), string(rawJ1))
	}
	if bytes.Contains(rawJ1, []byte("b1-secret-canary")) || bytes.Contains(rawJ1, []byte("raw-ok-canary")) {
		t.Fatalf("GET job1 leaked raw agent message: %s", string(rawJ1))
	}
	var j1 stackops.StackCommandJob
	if err := json.Unmarshal(rawJ1, &j1); err != nil {
		t.Fatal(err)
	}
	if j1.Status != "fail" || len(j1.Targets) != 2 {
		t.Fatalf("job1 unexpected view: %+v", j1)
	}
	if j1.Targets[0].HostName != "node-a" || j1.Targets[0].Status != "success" || j1.Targets[0].ExitCode != nil || j1.Targets[0].Diagnostic != "" {
		t.Fatalf("job1 node-a missing exitCode must remain nil (no fabricated 0): %+v", j1.Targets[0])
	}
	if j1.Targets[1].HostName != "node-b" || j1.Targets[1].Status != "fail" || j1.Targets[1].ExitCode != nil || j1.Targets[1].Diagnostic != "目标节点执行失败（未回报进程退出码）" {
		t.Fatalf("job1 node-b missing exitCode must use closed-set diagnostic: %+v", j1.Targets[1])
	}

	// 3b. Run job2: node-a missing python3 closed-set diagnostic; node-b canceled; then test inconsistent persisted receipts -> unknown.
	var run2 stackops.DeployStackOpsCommandRunResponse
	h.API(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, http.StatusOK, &run2)
	wA2 := b1ClaimAgentWork(t, h, "node-a")
	wB2 := b1ClaimAgentWork(t, h, "node-b")
	b1ReportAgentResult(t, h, "node-a", wA2, b1Map{"success": false, "message": "节点运维脚本失败 /bin/sh: 2: python3: not found"}, http.StatusOK)
	b1ReportAgentResult(t, h, "node-b", wB2, b1Map{"success": false, "canceled": true, "message": "节点作业已取消"}, http.StatusOK)

	job2URL := envBase + "/stacks/" + stack1.ID + "/ops/commands/cmd-main/jobs/" + run2.JobID
	var j2 stackops.StackCommandJob
	h.API(http.MethodGet, job2URL, nil, http.StatusOK, &j2)
	if j2.Status != "fail" || j2.Targets[0].Diagnostic != "目标节点受限环境缺少 /usr/bin/python3" || j2.Targets[0].ExitCode != nil ||
		j2.Targets[1].Status != "canceled" || j2.Targets[1].Diagnostic != "目标节点作业已取消" || j2.Targets[1].ExitCode != nil {
		t.Fatalf("job2 projection mismatch: %+v", j2)
	}

	// Tamper persisted receipt on job2's node-a with inconsistent exitCodes OR missing/NULL/non-boolean success (5706ae51)
	// -> EVERY case MUST project to status="unknown", exitCode=nil, finishedAt=""!
	for _, badCase := range []struct {
		rawStatus string
		receipt   string
		setNull   bool
	}{
		{"success", `{"success":true,"exitCode":7}`, false},
		{"fail", `{"success":false,"exitCode":0}`, false},
		{"fail", `{"success":false,"exitCode":300}`, false},
		{"fail", `{"success":true,"exitCode":0}`, false},
		{"fail", "", true},
		{"fail", `{}`, false},
		{"fail", `{"message":"no-success-field"}`, false},
		{"fail", `{"success":false,"exitCode":null}`, false},
		{"fail", `{"success":false,"exitCode":"42"}`, false},
		{"fail", `{"success":false,"exitCode":1.5}`, false},
	} {
		if badCase.setNull {
			b1ExecSQL(t, envDB, `UPDATE ops_basic_targets SET status=$1, receipt=NULL WHERE job=$2 AND node_name='node-a'`,
				badCase.rawStatus, run2.JobID)
		} else {
			b1ExecSQL(t, envDB, `UPDATE ops_basic_targets SET status=$1, receipt=$2::jsonb WHERE job=$3 AND node_name='node-a'`,
				badCase.rawStatus, badCase.receipt, run2.JobID)
		}
		var jBad stackops.StackCommandJob
		h.API(http.MethodGet, job2URL, nil, http.StatusOK, &jBad)
		if jBad.Status != "unknown" || jBad.FinishedAt != "" ||
			jBad.Targets[0].Status != "unknown" || jBad.Targets[0].ExitCode != nil || jBad.Targets[0].Diagnostic != "未收到可核验的节点执行回执" {
			t.Fatalf("inconsistent/missing receipt (%s null=%v %s) must project to unknown: %+v", badCase.rawStatus, badCase.setNull, badCase.receipt, jBad)
		}
	}

	// 3c. Natural deadline expiry (timeoutSeconds=1) -> status="timeout", exitCode=nil, safe timeout diagnostic;
	// tampering with ops_basic_jobs.deadline breaks fingerprint proof -> 404 fail-closed.
	var run3 stackops.DeployStackOpsCommandRunResponse
	shortRunPath := envBase + "/stacks/" + stack1.ID + "/ops/commands/cmd-short/run"
	h.API(http.MethodPost, shortRunPath, b1Map{"expectedBinding": opsView.CommandBinding}, http.StatusOK, &run3)
	time.Sleep(1250 * time.Millisecond)
	job3URL := envBase + "/stacks/" + stack1.ID + "/ops/commands/cmd-short/jobs/" + run3.JobID
	var j3 stackops.StackCommandJob
	h.API(http.MethodGet, job3URL, nil, http.StatusOK, &j3)
	if j3.Status != "timeout" || j3.FinishedAt != "" || len(j3.Targets) != 2 ||
		j3.Targets[0].Status != "timeout" || j3.Targets[0].ExitCode != nil || j3.Targets[0].Diagnostic != "目标节点执行超时，未获得可靠退出码" {
		t.Fatalf("expired job3 timeout projection mismatch: %+v", j3)
	}
	// Tampering deadline in DB must invalidate fingerprint proof -> 404.
	b1ExecSQL(t, envDB, `UPDATE ops_basic_jobs SET deadline=deadline - interval '10 seconds' WHERE job=$1`, run3.JobID)
	if codeTamper, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodGet, job3URL, nil, nil)); codeTamper != http.StatusNotFound {
		t.Fatalf("tampered deadline job read got HTTP %d, want 404", codeTamper)
	}

	// 4. Cross-command, cross-stack, cross-environment, check-binding independence & binding-drift rejections.
	// 4a. Wrong commandName -> 404.
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops/commands/cmd-other/jobs/"+run1.JobID, nil, nil)); code != http.StatusNotFound {
		t.Fatalf("cross-command job read got HTTP %d, want 404", code)
	}
	// 4b. Cross-stack (stack2) -> 404.
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodGet, envBase+"/stacks/"+stack2.ID+"/ops/commands/cmd-main/jobs/"+run1.JobID, nil, nil)); code != http.StatusNotFound {
		t.Fatalf("cross-stack job read got HTTP %d, want 404", code)
	}
	// 4c. Cross-environment -> 404.
	var env2 struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", b1Map{"name": "b1-other-env-" + store.UID()[:6], "class": "staging"}, http.StatusCreated, &env2)
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodGet, "/api/v1/environments/"+env2.ID+"/deploy/stacks/"+stack1.ID+"/ops/commands/cmd-main/jobs/"+run1.JobID, nil, nil)); code != http.StatusNotFound {
		t.Fatalf("cross-env job read got HTTP %d, want 404", code)
	}
	// 4d. Changing statusChecks ONLY keeps commandBinding unchanged & job1 readback STILL 200!
	saveSynOps(60, []b1Map{{"name": "chk-only", "checkType": "process", "timeoutSeconds": 10, "config": b1Map{"processName": "sh"}}})
	var opsAfterChk b1OpsView
	h.API(http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops", nil, http.StatusOK, &opsAfterChk)
	if opsAfterChk.CommandBinding != opsView.CommandBinding {
		t.Fatalf("statusCheck change must not alter commandBinding")
	}
	h.API(http.MethodGet, job1URL, nil, http.StatusOK, nil)
	// 4e. Changing cmd-main timeout drifts command fingerprint -> job1 readback 404; restoring returns 200.
	saveSynOps(90, []b1Map{{"name": "chk-only", "checkType": "process", "timeoutSeconds": 10, "config": b1Map{"processName": "sh"}}})
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodGet, job1URL, nil, nil)); code != http.StatusNotFound {
		t.Fatalf("drifted command config job read got HTTP %d, want 404", code)
	}
	saveSynOps(60, []b1Map{{"name": "chk-only", "checkType": "process", "timeoutSeconds": 10, "config": b1Map{"processName": "sh"}}})
	h.API(http.MethodGet, job1URL, nil, http.StatusOK, nil)
	// 4f. Retiring node-b -> ops marks unavailable, stale binding POST run -> 409, GET job1 -> 404!
	b1ExecSQL(t, h.DB, `UPDATE node_agents SET retired_at=now() WHERE project_id=$1 AND id='node-b'`, h.EnvID)
	var opsRetired b1OpsView
	h.API(http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops", nil, http.StatusOK, &opsRetired)
	if opsRetired.CommandExecutionAvailable || opsRetired.CommandBinding != "" || len(opsRetired.CommandTargets) != 0 || opsRetired.CommandUnavailableReason == "" {
		t.Fatalf("retired member must disable command execution: %+v", opsRetired)
	}
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, nil)); code != http.StatusConflict {
		t.Fatalf("run after node retirement got HTTP %d, want 409", code)
	}
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodGet, job1URL, nil, nil)); code != http.StatusNotFound {
		t.Fatalf("GET job1 after node retirement got HTTP %d, want 404", code)
	}
	b1ExecSQL(t, h.DB, `UPDATE node_agents SET retired_at=NULL WHERE project_id=$1 AND id='node-b'`, h.EnvID)
	h.API(http.MethodGet, job1URL, nil, http.StatusOK, nil)

	// 5. Dual read permissions (Z3 read/operate/env-boundary) & Post-revocation zero result.
	viewer, _ := b1CreateMember(t, h, "b1-viewer", "B1 只读", "read")
	viewer.API(http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops", nil, http.StatusOK, nil)
	viewer.API(http.MethodGet, job1URL, nil, http.StatusOK, nil)
	if code, _, _ := b1ReadRaw(t, viewer.DoRaw(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, nil)); code != http.StatusForbidden {
		t.Fatalf("viewer POST run got HTTP %d, want 403", code)
	}
	viewerPAT := b1CreatePAT(t, viewer, "b1-viewer-pat", []string{}, []string{})
	if code, _ := b1DoBearer(t, h, viewerPAT, http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops", nil); code != http.StatusOK {
		t.Fatalf("viewer PAT GET ops got HTTP %d, want 200", code)
	}
	if code, _ := b1DoBearer(t, h, viewerPAT, http.MethodGet, job1URL, nil); code != http.StatusOK {
		t.Fatalf("viewer PAT GET job1 got HTTP %d, want 200", code)
	}
	if code, _ := b1DoBearer(t, h, viewerPAT, http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}); code != http.StatusForbidden {
		t.Fatalf("viewer PAT POST run got HTTP %d, want 403", code)
	}

	// Outsider (operator in env2 only, NOT a member of h.EnvID) -> 404 (hides env existence) across ops, job readback, and run with zero leak.
	outsider, outsiderID := b1CreateMember(t, h, "b1-outsider", "B1 跨环境成员", "read")
	h.API(http.MethodDelete, "/api/v1/system/environments/"+h.EnvID+"/members/"+outsiderID, nil, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+env2.ID+"/members/"+outsiderID, map[string]string{"level": "operate"}, http.StatusOK, nil)
	if code, raw := b1ReadRawNoHdr(t, outsider.DoRaw(http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops", nil, nil)); code != http.StatusNotFound || bytes.Contains(raw, []byte("node-a")) {
		t.Fatalf("outsider GET ops got HTTP %d body=%s", code, string(raw))
	}
	if code, raw := b1ReadRawNoHdr(t, outsider.DoRaw(http.MethodGet, job1URL, nil, nil)); code != http.StatusNotFound || bytes.Contains(raw, []byte(run1.JobID)) {
		t.Fatalf("outsider GET job1 got HTTP %d body=%s", code, string(raw))
	}
	if code, _ := b1ReadRawNoHdr(t, outsider.DoRaw(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, nil)); code != http.StatusNotFound {
		t.Fatalf("outsider POST run got HTTP %d, want 404", code)
	}

	// Operator executes job4 -> downgrade to read blocks POST run (403) while keeping readback (200) ->
	// full removal from environment revokes BOTH cookie & PAT readback (404) with ZERO job/host leakage!
	operator, opID := b1CreateMember(t, h, "b1-operator", "B1 操作员", "operate")
	opPAT := b1CreatePAT(t, operator, "b1-op-pat", []string{}, []string{})
	var run4 stackops.DeployStackOpsCommandRunResponse
	operator.API(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, http.StatusOK, &run4)
	job4URL := envBase + "/stacks/" + stack1.ID + "/ops/commands/cmd-main/jobs/" + run4.JobID
	// Claim and finish job4 targets so job4 has real results before revocation.
	for _, host := range []string{"node-a", "node-b"} {
		if w := b1ClaimAgentWork(t, h, host); w != nil {
			b1ReportAgentResult(t, h, host, w, b1Map{"success": true, "exitCode": 0, "message": "ok"}, http.StatusOK)
		}
	}
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+opID, map[string]string{"level": "read"}, http.StatusOK, nil)
	if code, _ := b1ReadRawNoHdr(t, operator.DoRaw(http.MethodPost, run1Path, b1Map{"expectedBinding": opsView.CommandBinding}, nil)); code != http.StatusForbidden {
		t.Fatalf("downgraded operator POST run got HTTP %d, want 403", code)
	}
	operator.API(http.MethodGet, job4URL, nil, http.StatusOK, nil)

	h.API(http.MethodDelete, "/api/v1/system/environments/"+h.EnvID+"/members/"+opID, nil, http.StatusOK, nil)
	if code, raw := b1ReadRawNoHdr(t, operator.DoRaw(http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops", nil, nil)); code != http.StatusNotFound || bytes.Contains(raw, []byte("node-a")) {
		t.Fatalf("revoked operator GET ops got HTTP %d body=%s", code, string(raw))
	}
	if code, raw := b1ReadRawNoHdr(t, operator.DoRaw(http.MethodGet, job4URL, nil, nil)); code != http.StatusNotFound || bytes.Contains(raw, []byte(run4.JobID)) || bytes.Contains(raw, []byte("node-a")) {
		t.Fatalf("revoked operator GET job4 got HTTP %d body=%s", code, string(raw))
	}
	if code, raw := b1DoBearer(t, h, opPAT, http.MethodGet, job4URL, nil); code != http.StatusNotFound || bytes.Contains(raw, []byte(run4.JobID)) || bytes.Contains(raw, []byte("node-a")) {
		t.Fatalf("revoked operator PAT GET job4 got HTTP %d body=%s", code, string(raw))
	}

	// 6. One member was last deployed over the retired Salt channel: the whole group is refused.
	b1ExecSQL(t, envDB, `UPDATE ops_basic_targets b SET transport='salt', node_id=NULL, credential_hash=NULL, lease_hash=NULL
		FROM exec_targets t WHERE t.run_id=$1 AND t.target_key='node-b' AND t.external_ref='basic:'||$2||':'||b.id`,
		stack2.ExecutionRunID, h.EnvID)
	var opsMixed b1OpsView
	h.API(http.MethodGet, envBase+"/stacks/"+stack2.ID+"/ops", nil, http.StatusOK, &opsMixed)
	if opsMixed.CommandExecutionAvailable || opsMixed.CommandBinding != "" || len(opsMixed.CommandTargets) != 0 ||
		!strings.Contains(opsMixed.CommandUnavailableReason, "hiops-agent") {
		t.Fatalf("a member without a verified agent must disable the whole-group command: %+v", opsMixed)
	}
	beforeMixed := b1OpsJobCounts(t, envDB)
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, envBase+"/stacks/"+stack2.ID+"/ops/commands/cmd-main/run", b1Map{
		"expectedBinding": opsView.CommandBinding,
	}, nil)); code != http.StatusConflict {
		t.Fatalf("run with an unverified member got HTTP %d, want 409", code)
	}
	if b1OpsJobCounts(t, envDB) != beforeMixed {
		t.Fatal("a refused group must not create jobs")
	}

	// 7. Legacy single-host stack backward compatibility (flat receipt + flat GET job, rejects expectedBinding with 409).
	legacyID := "b1legacy" + store.UID()[:20]
	legacyDoc, _ := json.Marshal(b1Map{
		"stackId":    legacyID,
		"appId":      h.EnvID,
		"envId":      h.EnvID,
		"appModelId": tpl.ID,
		"amVersion":  tpl.Version,
		"hostName":   "node-a",
		"hostIp":     "192.0.2.41",
		"status":     "running",
	})
	b1ExecSQL(t, envDB, `INSERT INTO deploy_stack_entries(id, payload) VALUES($1, $2::jsonb)`, legacyID, string(legacyDoc))

	var legacyOps b1OpsView
	h.API(http.MethodGet, envBase+"/stacks/"+legacyID+"/ops", nil, http.StatusOK, &legacyOps)
	if !legacyOps.CommandExecutionAvailable || legacyOps.CommandBinding != "" || len(legacyOps.CommandTargets) != 0 {
		t.Fatalf("legacy single-host ops view mismatch: %+v", legacyOps)
	}
	legacyRunPath := envBase + "/stacks/" + legacyID + "/ops/commands/cmd-main/run"
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodPost, legacyRunPath, b1Map{"expectedBinding": opsView.CommandBinding}, nil)); code != http.StatusConflict {
		t.Fatalf("legacy POST run with expectedBinding got HTTP %d, want 409", code)
	}
	var legacyRun stackops.DeployStackOpsCommandRunResponse
	h.API(http.MethodPost, legacyRunPath, b1Map{}, http.StatusOK, &legacyRun)
	if len(legacyRun.JobID) != 32 || legacyRun.Receipt == nil || len(legacyRun.Receipts) != 0 || legacyRun.CommandBinding != "" ||
		legacyRun.Receipt.HostName != "node-a" || legacyRun.Receipt.Channel != "agent" || legacyRun.Receipt.Status != "queued" {
		t.Fatalf("legacy POST run response mismatch: %+v", legacyRun)
	}
	wLeg := b1ClaimAgentWork(t, h, "node-a")
	if wLeg == nil {
		t.Fatal("expected node-a to claim legacy job")
	}
	b1ReportAgentResult(t, h, "node-a", wLeg, b1Map{"success": true, "exitCode": 0, "message": "legacy-ok"}, http.StatusOK)

	var legacyJob stackops.StackCommandJob
	h.API(http.MethodGet, envBase+"/stacks/"+legacyID+"/ops/commands/cmd-main/jobs/"+legacyRun.JobID, nil, http.StatusOK, &legacyJob)
	if legacyJob.Status != "success" || legacyJob.HostName != "node-a" || legacyJob.Channel != "agent" ||
		legacyJob.TargetID != legacyRun.Receipt.TargetID || legacyJob.FinishedAt == "" ||
		legacyJob.ExitCode == nil || *legacyJob.ExitCode != 0 || len(legacyJob.Targets) != 0 {
		t.Fatalf("legacy GET job readback mismatch: %+v", legacyJob)
	}
	// Cross-type isolation: querying legacy jobId on modern stack1 -> 404, and modern job1 on legacy stack -> 404!
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodGet, envBase+"/stacks/"+stack1.ID+"/ops/commands/cmd-main/jobs/"+legacyRun.JobID, nil, nil)); code != http.StatusNotFound {
		t.Fatalf("legacy job read on modern stack got HTTP %d, want 404", code)
	}
	if code, _, _ := b1ReadRaw(t, h.DoRaw(http.MethodGet, envBase+"/stacks/"+legacyID+"/ops/commands/cmd-main/jobs/"+run1.JobID, nil, nil)); code != http.StatusNotFound {
		t.Fatalf("modern job read on legacy stack got HTTP %d, want 404", code)
	}
	t.Log("S-P608D-B1 adversarial guards, unknown exitCode, partial atomicity, old member rejection, dual authz, revocation & legacy compat verified")
}

func b1ReadRawNoHdr(t *testing.T, resp *http.Response) (int, []byte) {
	t.Helper()
	code, _, raw := b1ReadRaw(t, resp)
	return code, raw
}
