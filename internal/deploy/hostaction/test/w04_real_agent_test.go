package hostaction_test

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	osexec "os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/ops"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type w04AccountExecMode string

const (
	// w04AccountModeUnprivilegedRefusal: host kernel is provably unprivileged BEFORE dispatch
	// (uid/euid != 0, CapEff == 0, /etc/passwd|/etc/shadow|/etc/group non-writable, no SUID account tools),
	// so real dual-agent claim/execution is guaranteed unable to mutate host OS accounts.
	w04AccountModeUnprivilegedRefusal w04AccountExecMode = "unprivileged_real_agent_refusal"
	// w04AccountModeIsolatedNoOSExec: host process may mutate OS accounts and has NOT opted into
	// disposable container testing; NEVER dispatch mutating account steps to live host agents.
	// Dual-host admission, sealed credential storage, and zero-leak checks run on isolated synthetic agents.
	w04AccountModeIsolatedNoOSExec w04AccountExecMode = "privileged_isolated_no_os_exec"
	// w04AccountModeDisposableIsolated: privileged process explicitly marked disposable via
	// HIOPS_TEST_DISPOSABLE_HOST_ACCOUNTS=1; uses random per-run account names with pre-registered cleanup.
	w04AccountModeDisposableIsolated w04AccountExecMode = "disposable_isolated_real_agent"
)

func w04DecideAccountExecMode(canMutate bool, disposableEnv string) w04AccountExecMode {
	if !canMutate {
		return w04AccountModeUnprivilegedRefusal
	}
	if strings.TrimSpace(disposableEnv) == "1" {
		return w04AccountModeDisposableIsolated
	}
	return w04AccountModeIsolatedNoOSExec
}

// w04CanMutateHostAccounts checks BEFORE dispatch whether the current process (and any
// child hiops-agent subprocess it spawns) could possibly modify host OS accounts.
// Fail-closed: if privilege isolation cannot be positively proven, returns (true, reason).
func w04CanMutateHostAccounts() (bool, string) {
	if os.Geteuid() == 0 || os.Getuid() == 0 {
		return true, fmt.Sprintf("uid=%d euid=%d", os.Getuid(), os.Geteuid())
	}
	if runtime.GOOS != "linux" {
		return true, "non-linux host cannot verify /proc/self/status CapEff"
	}
	statusBytes, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return true, "cannot read /proc/self/status"
	}
	capEff := ""
	for _, line := range strings.Split(string(statusBytes), "\n") {
		if strings.HasPrefix(line, "CapEff:") {
			capEff = strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
			break
		}
	}
	if capEff == "" || strings.Trim(capEff, "0") != "" {
		return true, fmt.Sprintf("non-zero CapEff=%q", capEff)
	}
	for _, p := range []string{"/etc/passwd", "/etc/shadow", "/etc/group"} {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
		if err == nil {
			_ = f.Close()
			return true, p + " is writable"
		}
	}
	for _, dir := range []string{"/usr/sbin", "/sbin", "/usr/bin", "/bin"} {
		for _, bin := range []string{"useradd", "usermod", "chpasswd", "groupadd", "groupdel", "userdel"} {
			fi, err := os.Stat(filepath.Join(dir, bin))
			if err == nil && fi.Mode()&os.ModeSetuid != 0 {
				return true, filepath.Join(dir, bin) + " has setuid bit"
			}
		}
	}
	return false, ""
}

func w04ResolveAccountToolPath(name string) string {
	for _, dir := range []string{"/usr/sbin", "/sbin", "/usr/bin", "/bin"} {
		candidate := filepath.Join(dir, name)
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return candidate
		}
	}
	if p, err := osexec.LookPath(name); err == nil {
		return p
	}
	return name
}

func w04CheckHostAccountAbsent(name string) error {
	if _, err := user.Lookup(name); err == nil {
		return fmt.Errorf("host user %q already exists", name)
	}
	if _, err := user.LookupGroup(name); err == nil {
		return fmt.Errorf("host group %q already exists", name)
	}
	return nil
}

func w04AssertHostAccountAbsent(t *testing.T, name string) {
	t.Helper()
	if err := w04CheckHostAccountAbsent(name); err != nil {
		t.Fatalf("host account protection violation: %v", err)
	}
}

// w04NewAbsentHostAccountName generates a fresh per-run random POSIX identifier and
// verifies BEFORE any registration or dispatch that no matching host user or group exists.
func w04NewAbsentHostAccountName(t *testing.T, prefix string) string {
	t.Helper()
	for range 8 {
		candidate := prefix + strings.ToLower(store.UID()[:8])
		if err := w04CheckHostAccountAbsent(candidate); err == nil {
			return candidate
		}
	}
	t.Fatalf("failed to generate an absent random host account name with prefix %q", prefix)
	return ""
}

func w04ExistingNonRootGroup(t *testing.T, primaryGroup string) string {
	t.Helper()
	candidates := []string{primaryGroup, "daemon", "nogroup", "nobody", "users", "staff", "bin", "sys"}
	for _, g := range candidates {
		g = strings.TrimSpace(g)
		if g == "" || strings.EqualFold(g, "root") {
			continue
		}
		if _, err := user.LookupGroup(g); err == nil {
			return g
		}
	}
	t.Fatalf("could not find an existing non-root host group for non-mutating addGroup verification")
	return ""
}

func TestW04HostAccountPreDispatchProtection(t *testing.T) {
	// 1. Pre-dispatch decision matrix MUST block live host OS account execution whenever
	//    the host process could mutate OS accounts and disposable opt-in is not explicitly set.
	if got := w04DecideAccountExecMode(true, ""); got != w04AccountModeIsolatedNoOSExec {
		t.Fatalf("privileged without disposable opt-in: got %s, want %s", got, w04AccountModeIsolatedNoOSExec)
	}
	if got := w04DecideAccountExecMode(true, "0"); got != w04AccountModeIsolatedNoOSExec {
		t.Fatalf("privileged with disposable=0: got %s, want %s", got, w04AccountModeIsolatedNoOSExec)
	}
	if got := w04DecideAccountExecMode(true, "1"); got != w04AccountModeDisposableIsolated {
		t.Fatalf("privileged with disposable=1: got %s, want %s", got, w04AccountModeDisposableIsolated)
	}
	if got := w04DecideAccountExecMode(false, ""); got != w04AccountModeUnprivilegedRefusal {
		t.Fatalf("provably unprivileged host: got %s, want %s", got, w04AccountModeUnprivilegedRefusal)
	}

	// 2. Random per-run names must be distinct and verified absent on host; existing host accounts must be rejected.
	a := w04NewAbsentHostAccountName(t, "w04u")
	b := w04NewAbsentHostAccountName(t, "w04u")
	if a == b {
		t.Fatalf("expected distinct per-run random account names, both=%q", a)
	}
	cur, err := user.Current()
	if err != nil {
		t.Fatalf("user.Current: %v", err)
	}
	if err := w04CheckHostAccountAbsent(cur.Username); err == nil {
		t.Fatalf("expected existing host user %q to be rejected by pre-dispatch guard", cur.Username)
	}
}

func waitForDualAgentSync(t *testing.T, db *sql.DB, envID, node1, node2 string, digests []string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		allSynced := true
		for _, digest := range digests {
			var synced int
			if err := db.QueryRow(
				`SELECT count(*) FROM ops_node_script_sync WHERE project_id=$1 AND node_name IN ($2,$3) AND synced_digests @> jsonb_build_array($4::text)`,
				envID, node1, node2, digest,
			).Scan(&synced); err != nil || synced != 2 {
				allSynced = false
				break
			}
		}
		if allSynced {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for dual real hiops-agents (%s,%s) to sync %d scripts", node1, node2, len(digests))
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func waitStackTerminal(t *testing.T, h *sampleproduct.ClusterHarness, base, stackID string, timeout time.Duration) deployapi.StackRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var detail deployapi.StackRecord
	for {
		h.API(http.MethodGet, base+"/stacks/"+stackID, nil, http.StatusOK, &detail)
		switch detail.Status {
		case execution.StatusSucceeded, execution.StatusFailed, execution.StatusCancelled:
			return detail
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for stack %s (status=%s)", stackID, detail.Status)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func verifySameRunReadback(t *testing.T, h *sampleproduct.ClusterHarness, envBase, stackID, runID, wantStatus string, wantSteps int) (deployapi.StackRecord, []execution.Event) {
	t.Helper()
	var detail deployapi.StackRecord
	h.API(http.MethodGet, envBase+"/deploy/stacks/"+stackID, nil, http.StatusOK, &detail)
	if detail.ID != stackID || detail.ExecutionRunID != runID || detail.Status != wantStatus || detail.Run == nil {
		t.Fatalf("GET /stacks/%s mismatch: id=%s runId=%s status=%s want=%s", stackID, detail.ID, detail.ExecutionRunID, detail.Status, wantStatus)
	}
	if detail.Run.ID != runID || detail.Run.Status != wantStatus || len(detail.Run.Steps) != wantSteps {
		t.Fatalf("GET /stacks/%s embedded run mismatch: id=%s status=%s steps=%d wantSteps=%d", stackID, detail.Run.ID, detail.Run.Status, len(detail.Run.Steps), wantSteps)
	}

	var listResp struct {
		Items []deployapi.StackRecord `json:"items"`
	}
	h.API(http.MethodGet, envBase+"/deploy/stacks", nil, http.StatusOK, &listResp)
	foundList := false
	for _, it := range listResp.Items {
		if it.ID == stackID {
			foundList = true
			if it.ExecutionRunID != runID || it.Status != wantStatus || it.Run == nil || it.Run.ID != runID || len(it.Run.Steps) != wantSteps {
				t.Fatalf("GET /stacks list mismatch for %s: runId=%s status=%s", stackID, it.ExecutionRunID, it.Status)
			}
			break
		}
	}
	if !foundList {
		t.Fatalf("stack %s not found in GET /stacks", stackID)
	}

	var execRun execution.Run
	h.API(http.MethodGet, envBase+"/executions/"+runID, nil, http.StatusOK, &execRun)
	if execRun.ID != runID || execRun.Status != wantStatus || len(execRun.Steps) != wantSteps {
		t.Fatalf("GET /executions/%s mismatch: status=%s steps=%d", runID, execRun.Status, len(execRun.Steps))
	}

	var logsResp struct {
		StackID        string            `json:"stackId"`
		ExecutionRunID string            `json:"executionRunId"`
		Events         []execution.Event `json:"events"`
	}
	h.API(http.MethodGet, envBase+"/deploy/stacks/"+stackID+"/logs", nil, http.StatusOK, &logsResp)
	if logsResp.StackID != stackID || logsResp.ExecutionRunID != runID || len(logsResp.Events) == 0 {
		t.Fatalf("GET /stacks/%s/logs mismatch: stackId=%s runId=%s events=%d", stackID, logsResp.StackID, logsResp.ExecutionRunID, len(logsResp.Events))
	}
	for _, ev := range logsResp.Events {
		if ev.RunID != runID {
			t.Fatalf("log event runId=%s mismatch want %s", ev.RunID, runID)
		}
	}
	return detail, logsResp.Events
}

func writeZipFixture(t *testing.T, zipPath, innerName, body string) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip %s: %v", zipPath, err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create(innerName)
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
}

// TestW04DualHostRealAgentExecutionAndReadbackPostgres runs real dual-host execution
// with two real hiops-agent OS subprocesses on isolated PG16 and cross-checks:
//  1. Saved template attributes (including passwordSet masking on reopen)
//  2. Actual execution inputs & real host-side filesystem / DB / config / HTTPS outcomes
//  3. Execution logs (/stacks/{id}/logs)
//  4. Same-run-ID read-back (/stacks/{id}, /stacks, /executions/{runId})
func TestW04DualHostRealAgentExecutionAndReadbackPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	db := h.EnvDB()
	appID := h.EnvServer().LegacyAppID()
	envBase := "/api/v1/environments/" + h.EnvID
	base := envBase + "/deploy"

	curUser, err := user.Current()
	if err != nil || curUser.Username == "" {
		t.Fatalf("resolve current OS user: %v", err)
	}
	curGrp, err := user.LookupGroupId(curUser.Gid)
	if err != nil || curGrp.Name == "" {
		t.Fatalf("resolve current OS group: %v", err)
	}
	execUser := curUser.Username
	primaryGroup := curGrp.Name
	node1, node2 := h.Agents[0].Name, h.Agents[1].Name

	// Allow loopback + TEST-NET-1 (192.0.2.19 for HTTPS API rule validation) in outbound policy.
	h.API(http.MethodPut, "/api/v1/system/settings/security", doc{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1", "192.0.2.19"},
	}, http.StatusOK, nil)

	// 1. Register real PG16 database connection targeting isolated schema.
	_, dbUser, dbPass, targetSchema := h.PGTargetSchema()
	parsedPG, err := url.Parse(h.DSN)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	pgPort, _ := strconv.Atoi(parsedPG.Port())
	if pgPort == 0 {
		pgPort = 5432
	}
	h.API(http.MethodPost, envBase+"/database-connections", doc{
		"name": "w04-target-pg", "host": parsedPG.Hostname(), "port": pgPort,
		"dbname": strings.TrimPrefix(parsedPG.Path, "/"), "username": dbUser, "password": dbPass,
		"settings": []doc{{"key": "sslmode", "value": "disable"}},
	}, http.StatusCreated, nil)

	// 2. Seed normal config center label & 2 items for updateConfig.
	if _, err := db.Exec(`INSERT INTO config_labels(id,payload) VALUES('w04-lbl',jsonb_build_object('appId',$1::text,'name','W04配置组'))`, appID); err != nil {
		t.Fatalf("seed config_labels: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO config_items(id,payload)
SELECT id,jsonb_build_object('confId','w04-lbl','key',id,'name',id,'type','string','value','before')
FROM unnest(array['w04_k1','w04_k2']) id`); err != nil {
		t.Fatalf("seed config_items: %v", err)
	}

	// 3. Configure local HTTPS server + API call rule for sendAPI.
	const apiTokenSecret = "W04-Bearer-Secret-7741"
	var apiHits atomic.Int32
	var apiGotAuth, apiGotBody, apiGotIdem string
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		bodyBytes, _ := io.ReadAll(r.Body)
		apiGotAuth = r.Header.Get("Authorization")
		apiGotIdem = r.Header.Get("Idempotency-Key")
		apiGotBody = string(bodyBytes)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"result":"w04-api-accepted"}`))
	}))
	defer tlsSrv.Close()

	// Bridge https://192.0.2.19/hooks/deploy (which passes urlrule non-loopback check)
	// to our local httptest.NewTLSServer with full TLS + real HTTP headers & body intact.
	impl, ok := h.Server.ExecutionService().Registry.Get(execution.APICallType)
	if !ok {
		t.Fatal("sendAPI executor not registered")
	}
	apiPlatform := impl.(*apicall.Platform)
	origSend := apiPlatform.Send
	apiPlatform.Send = func(req *http.Request, timeout time.Duration) (*http.Response, error) {
		cloned := req.Clone(req.Context())
		targetURL, _ := url.Parse(tlsSrv.URL + req.URL.RequestURI())
		cloned.URL = targetURL
		cloned.Host = targetURL.Host
		cloned.RequestURI = ""
		client := tlsSrv.Client()
		client.Timeout = timeout
		return client.Do(cloned)
	}
	t.Cleanup(func() { apiPlatform.Send = origSend })

	var createdRule apicall.APICallRule
	h.API(http.MethodPost, envBase+"/api-call-rules", doc{
		"name":        "w04-https-hook",
		"httpsPrefix": "https://192.0.2.19/hooks",
		"authType":    "bearer",
		"credentials": doc{"token": apiTokenSecret},
	}, http.StatusCreated, &createdRule)

	// 4. Seed template attachment & software repository file for sendFile.
	const attachContent = "W04_ATTACH_KEY=alpha-dual-host\n"
	const repoContent = "W04_REPO_KEY=beta-dual-host\n"
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := contract.SaveTemplateAttachment(ctx, tx, appID, "w04-attach.conf", "w04-attach.conf", []byte(attachContent), "w04-test"); err != nil {
		tx.Rollback()
		t.Fatalf("SaveTemplateAttachment: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	const repoFileID = "w04-repo-file"
	if err := software.NewStore(db).SaveFile(ctx, software.File{ID: repoFileID, Name: "w04-repo.conf", AppID: appID, URL: "w04/w04-repo.conf", Source: "local"}); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id) VALUES($1,$2,$3::bytea,sha256($3::bytea),'w04-test')`,
		appID, "/w04/w04-repo.conf", []byte(repoContent)); err != nil {
		t.Fatalf("insert software_transfer_files: %v", err)
	}
	repoSHA := agentproto.ScriptContentDigest(repoContent)

	// 5. Register workflow script and sync to BOTH real hiops-agent subprocesses.
	scriptOutDir := t.TempDir()
	wfScriptBody := fmt.Sprintf(
		"#!/bin/sh\nset -eu\nprintf 'HOST=%%s\\nBUILD_TAG=%%s\\nENABLED=%%s\\n' \"$HIOPS_HOST\" \"$BUILD_TAG\" \"$ENABLED\" > %q/\"$HIOPS_HOST\".out\n",
		scriptOutDir,
	)
	var wfScript ops.ScriptRecord
	h.API(http.MethodPost, envBase+"/ops/scripts", doc{
		"scriptName":  "w04-wf-script",
		"type":        "shell",
		"content":     wfScriptBody,
		"executeUser": execUser,
		"paramRules": map[string]string{
			"HIOPS_HOST": "^[A-Za-z0-9._-]+$",
			"BUILD_TAG":  "^rel-[0-9.]+$",
			"ENABLED":    "^(?:true|false)$",
		},
	}, http.StatusCreated, &wfScript)
	waitForDualAgentSync(t, db, h.EnvID, node1, node2, []string{wfScript.Digest})

	// Start the real execution scheduler to drive all stacks end-to-end.
	stopSched := h.StartScheduler("w04-real-dual-host")
	defer stopSched()

	// =========================================================================
	// SUITE A: Full 8-step core workflow on TWO REAL hiops-agent subprocesses
	//          (startStep, sleepStep, sendFile[attachment], sendFile[repo],
	//           script, sqlTool, updateConfig, sendAPI)
	// =========================================================================
	sqlText := fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS "%s".w04_records (k text PRIMARY KEY, v text NOT NULL); INSERT INTO "%s".w04_records(k, v) VALUES ('release', '{{VER}}') ON CONFLICT (k) DO UPDATE SET v = EXCLUDED.v;`,
		targetSchema, targetSchema,
	)
	var wfTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", doc{
		"name":    "w04-core-workflow",
		"version": "1.0.0",
		"parameters": []doc{
			{"key": "TARGET_HOSTS", "type": "host", "required": true},
			{"key": "RELEASE_VER", "type": "string", "defaultValue": "2.4.0", "required": true},
			{"key": "FEATURE_ON", "type": "bool", "defaultBool": true},
		},
		"steps": []doc{
			{"key": "k-start", "name": "流程起点", "type": "startStep"},
			{"key": "k-sleep", "name": "短延时", "type": "sleepStep", "config": doc{"millis": 50}},
			{
				"key": "k-file-attach", "name": "附件分发", "type": "sendFile",
				"config": doc{
					"filePath": "w04-attach.conf", "targetPath": "/opt/hiops/files/w04/attach.conf",
					"execUser": execUser, "user": execUser, "group": primaryGroup, "mode": 0o640, "hosts": "${TARGET_HOSTS}",
				},
			},
			{
				"key": "k-file-repo", "name": "仓库文件分发", "type": "sendFile",
				"config": doc{
					"repositoryFileId": repoFileID, "repositoryFileSha256": repoSHA,
					"targetPath": "/opt/hiops/files/w04/repo.conf",
					"execUser":   execUser, "mode": 0o600, "hosts": "${TARGET_HOSTS}",
				},
			},
			{
				"key": "k-script", "name": "双机脚本", "type": "script",
				"config": doc{
					"scriptId": wfScript.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}",
					"params": map[string]string{"BUILD_TAG": "rel-${RELEASE_VER}", "ENABLED": "${FEATURE_ON}"},
				},
			},
			{
				"key": "k-sql", "name": "数据库变更", "type": "sqlTool",
				"config": doc{
					"connectionRef": "w04-target-pg",
					"sqlContent":    sqlText,
					"replace":       []doc{{"key": "{{VER}}", "value": "2.4.0"}},
				},
			},
			{
				"key": "k-cfg", "name": "配置批量更新", "type": "updateConfig",
				"config": doc{
					"configs": []doc{
						{"pid": "w04_k1", "confId": "w04-lbl", "key": "w04_k1", "name": "w04_k1", "type": "string", "value": "${RELEASE_VER}"},
						{"pid": "w04_k2", "confId": "w04-lbl", "key": "w04_k2", "name": "w04_k2", "type": "string", "value": "${FEATURE_ON}"},
					},
				},
			},
			{
				"key": "k-api", "name": "HTTPS接口回调", "type": "sendAPI",
				"config": doc{
					"apiUrl":      "https://192.0.2.19/hooks/deploy",
					"apiType":     "POST",
					"ruleId":      createdRule.ID,
					"authType":    "bearer",
					"bodyFormat":  "json",
					"successCode": "200",
					"successTexts": []string{
						"w04-api-accepted",
					},
					"bodyFields": []doc{
						{"key": "version", "type": "ref", "value": "${RELEASE_VER}"},
						{"key": "enabled", "type": "boolean", "value": true},
						{"key": "nodes", "type": "number", "value": 2},
					},
				},
			},
		},
	}, http.StatusCreated, &wfTpl)

	// Re-read saved template and cross-check saved attributes.
	var wfReopen deployapi.TemplateRecord
	h.API(http.MethodGet, base+"/templates/"+wfTpl.ID, nil, http.StatusOK, &wfReopen)
	if len(wfReopen.Steps) != 8 || wfReopen.Steps[2].Config["targetPath"] != "/opt/hiops/files/w04/attach.conf" ||
		wfReopen.Steps[3].Config["repositoryFileId"] != repoFileID || wfReopen.Steps[4].Config["scriptDigest"] != wfScript.Digest ||
		wfReopen.Steps[5].Config["connectionRef"] != "w04-target-pg" || wfReopen.Steps[7].Config["ruleId"] != createdRule.ID {
		t.Fatalf("Suite A reopened template attributes mismatch: %+v", wfReopen.Steps)
	}

	var wfStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", doc{
		"name":       "w04-core-dual-run",
		"templateId": wfTpl.ID,
		"parameters": doc{"TARGET_HOSTS": []string{node1, node2}, "RELEASE_VER": "2.4.0", "FEATURE_ON": true},
	}, http.StatusAccepted, &wfStack)

	wfFinal := waitStackTerminal(t, h, base, wfStack.ID, 40*time.Second)
	if wfFinal.Status != execution.StatusSucceeded {
		t.Fatalf("Suite A dual-host stack failed: status=%s run=%+v", wfFinal.Status, wfFinal.Run)
	}
	wfDetail, wfEvents := verifySameRunReadback(t, h, envBase, wfStack.ID, wfStack.ExecutionRunID, execution.StatusSucceeded, 8)
	// Cross-check dual-host targets on sendFile[attach], sendFile[repo], and script steps.
	for _, stepIdx := range []int{2, 3, 4} {
		st := wfDetail.Run.Steps[stepIdx]
		if len(st.Targets) != 2 {
			t.Fatalf("Suite A step %d (%s) expected 2 targets, got %d", stepIdx, st.ExecutorType, len(st.Targets))
		}
		gotHosts := []string{st.Targets[0].TargetKey, st.Targets[1].TargetKey}
		slices.Sort(gotHosts)
		wantHosts := []string{node1, node2}
		slices.Sort(wantHosts)
		if !slices.Equal(gotHosts, wantHosts) || st.Targets[0].Status != execution.StatusSucceeded || st.Targets[1].Status != execution.StatusSucceeded {
			t.Fatalf("Suite A step %d targets mismatch: %+v", stepIdx, st.Targets)
		}
	}
	// Verify ACTUAL files written on BOTH real hiops-agent ExchangeDirs (bytes + octal permissions!).
	for _, ma := range h.Agents {
		attachPath := filepath.Join(ma.ExchangeDir, appID, ma.Environment, "w04", "attach.conf")
		b, err := os.ReadFile(attachPath)
		if err != nil || string(b) != attachContent {
			t.Fatalf("agent %s attach file mismatch: content=%q err=%v", ma.Name, string(b), err)
		}
		if fi, err := os.Stat(attachPath); err != nil || fi.Mode().Perm() != 0o640 {
			t.Fatalf("agent %s attach mode=%o want 0640 err=%v", ma.Name, fi.Mode().Perm(), err)
		}
		repoPath := filepath.Join(ma.ExchangeDir, appID, ma.Environment, "w04", "repo.conf")
		b, err = os.ReadFile(repoPath)
		if err != nil || string(b) != repoContent {
			t.Fatalf("agent %s repo file mismatch: content=%q err=%v", ma.Name, string(b), err)
		}
		if fi, err := os.Stat(repoPath); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("agent %s repo mode=%o want 0600 err=%v", ma.Name, fi.Mode().Perm(), err)
		}
		// Verify ACTUAL script execution outputs on BOTH hosts.
		scriptOut, err := os.ReadFile(filepath.Join(scriptOutDir, ma.Name+".out"))
		wantOut := fmt.Sprintf("HOST=%s\nBUILD_TAG=rel-2.4.0\nENABLED=true\n", ma.Name)
		if err != nil || string(scriptOut) != wantOut {
			t.Fatalf("agent %s script output=%q want %q err=%v", ma.Name, string(scriptOut), wantOut, err)
		}
	}
	// Verify ACTUAL PG16 sqlTool table write.
	var sqlVal string
	if err := h.DB.QueryRow(fmt.Sprintf(`SELECT v FROM "%s".w04_records WHERE k='release'`, targetSchema)).Scan(&sqlVal); err != nil || sqlVal != "2.4.0" {
		t.Fatalf("sqlTool actual DB value=%q want 2.4.0 err=%v", sqlVal, err)
	}
	// Verify ACTUAL config center batch update + revision history.
	for k, wantVal := range map[string]string{"w04_k1": "2.4.0", "w04_k2": "true"} {
		var gotVal string
		var revCount int
		if err := db.QueryRow(`SELECT payload->>'value', (SELECT count(*) FROM config_item_histories WHERE conf_id=$1) FROM config_items WHERE id=$1`, k).Scan(&gotVal, &revCount); err != nil || gotVal != wantVal || revCount != 1 {
			t.Fatalf("config_items[%s] got=%q rev=%d want=%q/1 err=%v", k, gotVal, revCount, wantVal, err)
		}
	}
	// Verify ACTUAL HTTPS sendAPI received Bearer auth, Idempotency-Key, and JSON payload, with zero token leak in logs.
	if apiHits.Load() != 1 || apiGotAuth != "Bearer "+apiTokenSecret || apiGotIdem == "" || !strings.Contains(apiGotBody, `"version":"2.4.0"`) {
		t.Fatalf("sendAPI actual request mismatch: hits=%d authMatch=%v idem=%q body=%q", apiHits.Load(), apiGotAuth == "Bearer "+apiTokenSecret, apiGotIdem, apiGotBody)
	}
	if rawEvents, _ := json.Marshal(wfEvents); bytes.Contains(rawEvents, []byte(apiTokenSecret)) {
		t.Fatal("Suite A stack logs leaked Bearer token")
	}
	t.Logf("W04 Suite A passed: 8 steps (startStep, sleepStep, sendFile[attach+repo], script, sqlTool, updateConfig, sendAPI) executed on 2 real hiops-agents, runId=%s events=%d", wfStack.ExecutionRunID, len(wfEvents))

	// =========================================================================
	// SUITE B: ALL 5 File-Op Host Actions on TWO REAL hiops-agent subprocesses
	//          (copyFile, sedProfile, uncompress, updatePermissions, deleteFile)
	// =========================================================================
	fsWorkDir := t.TempDir()
	srcFile := filepath.Join(fsWorkDir, "src.txt")
	dstFile := filepath.Join(fsWorkDir, "copied.txt")
	zipFile := filepath.Join(fsWorkDir, "bundle.zip")
	extractDir := filepath.Join(fsWorkDir, "extracted")
	delFile := filepath.Join(fsWorkDir, "obsolete.txt")

	if err := os.WriteFile(srcFile, []byte("prefix OLD_TOKEN suffix\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeZipFixture(t, zipFile, "nested/payload.txt", "real-zip-content-w04")
	if err := os.WriteFile(delFile, []byte("delete-me-w04\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Both real hiops-agent OS subprocesses share the local test host filesystem;
	// use batchSize=1 so node1 and node2 execute all 5 file ops sequentially (10 real
	// leased targets total) without concurrent zipfile.extractall os.makedirs races.
	seqPolicy := doc{"batchSize": 1}
	chmodParam := doc{"filePath": dstFile, "mode": "0640"}
	if !strings.EqualFold(execUser, "root") && !strings.EqualFold(primaryGroup, "root") {
		chmodParam["owner"] = execUser + ":" + primaryGroup
	}
	fileSteps := []doc{
		{"key": "f-copy", "name": "复制文件", "type": "copyFile", "policy": seqPolicy, "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "fileParams": []doc{{"srcPath": srcFile, "destPath": dstFile}}}},
		{"key": "f-sed", "name": "文本替换", "type": "sedProfile", "policy": seqPolicy, "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "fileParams": []doc{{"filePath": dstFile, "oldStr": "OLD_TOKEN", "newStr": "NEW_VALUE"}}}},
		{"key": "f-unzip", "name": "解压制品", "type": "uncompress", "policy": seqPolicy, "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "fileParams": []doc{{"filePath": zipFile, "destPath": extractDir}}}},
		{"key": "f-chmod", "name": "修改权限", "type": "updatePermissions", "policy": seqPolicy, "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "fileParams": []doc{chmodParam}}},
		{"key": "f-del", "name": "删除文件", "type": "deleteFile", "policy": seqPolicy, "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "fileParams": []doc{{"filePath": delFile}}}},
	}
	var fileDigests []string
	for i, st := range fileSteps {
		rawCfg, _ := json.Marshal(st["config"])
		var m contract.Document
		_ = json.Unmarshal(rawCfg, &m)
		m["stepType"] = st["type"]
		compiled, err := step.CompileRegisteredAction(m)
		if err != nil {
			t.Fatalf("compile %v: %v", st["type"], err)
		}
		var created ops.ScriptRecord
		h.API(http.MethodPost, envBase+"/ops/scripts", ops.ScriptMutationInput{
			Name: fmt.Sprintf("w04-fileop-%d-%s", i, st["type"]), Type: "shell", Content: compiled, ExecuteUser: execUser,
		}, http.StatusCreated, &created)
		fileDigests = append(fileDigests, created.Digest)
	}
	waitForDualAgentSync(t, db, h.EnvID, node1, node2, fileDigests)

	var fileTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", doc{"name": "w04-five-file-ops", "version": "1.0", "steps": fileSteps}, http.StatusCreated, &fileTpl)
	var fileReopen deployapi.TemplateRecord
	h.API(http.MethodGet, base+"/templates/"+fileTpl.ID, nil, http.StatusOK, &fileReopen)
	if len(fileReopen.Steps) != 5 {
		t.Fatalf("Suite B reopened steps=%d want 5", len(fileReopen.Steps))
	}

	var fileStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", doc{"name": "w04-file-ops-dual-run", "templateId": fileTpl.ID, "templateVersion": "1.0"}, http.StatusAccepted, &fileStack)
	fileFinal := waitStackTerminal(t, h, base, fileStack.ID, 40*time.Second)
	if fileFinal.Status != execution.StatusSucceeded {
		t.Fatalf("Suite B dual-host file-ops stack failed: status=%s run=%+v", fileFinal.Status, fileFinal.Run)
	}
	fileDetail, fileEvents := verifySameRunReadback(t, h, envBase, fileStack.ID, fileStack.ExecutionRunID, execution.StatusSucceeded, 5)
	for i, st := range fileDetail.Run.Steps {
		if len(st.Input) > 0 || len(st.Targets) != 2 || st.Targets[0].Status != execution.StatusSucceeded || st.Targets[1].Status != execution.StatusSucceeded {
			t.Fatalf("Suite B step %d (%s) readback mismatch: inputLen=%d targets=%+v", i, st.ExecutorType, len(st.Input), st.Targets)
		}
	}
	// Verify 10 real leased agent executions in ops_basic_targets (5 steps x 2 hosts, empty ops_jobs.content).
	var realFileAgentCount int
	if err := db.QueryRow(`SELECT count(*) FROM ops_jobs o JOIN ops_basic_targets t ON t.job=o.job_oid
WHERE o.four_name=$1 AND o.content='{}' AND t.transport='agent' AND t.status='success' AND coalesce(t.lease_hash,'')<>'' AND t.finished_at IS NOT NULL`,
		fileStack.ExecutionRunID).Scan(&realFileAgentCount); err != nil || realFileAgentCount != 10 {
		t.Fatalf("Suite B expected 10 real leased agent targets, got %d err=%v", realFileAgentCount, err)
	}
	// Verify ACTUAL filesystem side effects produced by real hiops-agent subprocesses!
	if b, err := os.ReadFile(dstFile); err != nil || string(b) != "prefix NEW_VALUE suffix\n" {
		t.Fatalf("copyFile+sedProfile actual file=%q err=%v", string(b), err)
	}
	if fi, err := os.Stat(dstFile); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("updatePermissions actual mode=%o want 0640 err=%v", fi.Mode().Perm(), err)
	}
	if b, err := os.ReadFile(filepath.Join(extractDir, "nested", "payload.txt")); err != nil || string(b) != "real-zip-content-w04" {
		t.Fatalf("uncompress actual extracted file=%q err=%v", string(b), err)
	}
	if _, err := os.Stat(delFile); !os.IsNotExist(err) {
		t.Fatalf("deleteFile target still exists: err=%v", err)
	}
	t.Logf("W04 Suite B passed: all 5 file-op host actions (copyFile, sedProfile, uncompress, updatePermissions, deleteFile) executed on 2 real hiops-agents (10 leased targets), real disk outcomes verified, runId=%s events=%d", fileStack.ExecutionRunID, len(fileEvents))

	// =========================================================================
	// SUITE C: ALL 5 User/Group Host Actions with Pre-Dispatch Host Protection
	//          + passwordSet masking on reopen + dual-host & zero-secret audit
	// =========================================================================
	// Pre-dispatch host account protection:
	//  1. Never use fixed account names; generate per-run random names and verify
	//     BEFORE registration/dispatch that none exist on the host OS.
	//  2. Decide execution mode BEFORE dispatching mutating addUser/updateUser:
	//     - Provably unprivileged host (uid/euid!=0, CapEff==0, /etc/passwd|/etc/shadow
	//       non-writable, non-SUID account tools): run real dual-agent claim/refusal.
	//     - Privileged host WITHOUT HIOPS_TEST_DISPOSABLE_HOST_ACCOUNTS=1: NEVER run
	//       useradd/chpasswd on live host agents; verify dual-host admission, sealed
	//       credential storage, and zero-leak regression on 2 isolated synthetic nodes.
	//     - Disposable isolated container (HIOPS_TEST_DISPOSABLE_HOST_ACCOUNTS=1):
	//       register pre-dispatch cleanup and run serialized real dual-agent lifecycle.
	const userSecret1 = "W04-UserPass-Alpha-8821"
	const userSecret2 = "W04-UserPass-Beta-8822"
	existingGroup := w04ExistingNonRootGroup(t, primaryGroup)
	absentGroup := w04NewAbsentHostAccountName(t, "w04g")
	absentUser := w04NewAbsentHostAccountName(t, "w04u")
	ephemeralUser := w04NewAbsentHostAccountName(t, "w04a")
	canMutate, mutateReason := w04CanMutateHostAccounts()
	acctExecMode := w04DecideAccountExecMode(canMutate, os.Getenv("HIOPS_TEST_DISPOSABLE_HOST_ACCOUNTS"))

	idempotentAcctSteps := []doc{
		{"key": "u-addgrp", "name": "创建用户组", "type": "addGroup", "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "groupName": existingGroup}},
		{"key": "u-delgrp", "name": "删除用户组", "type": "delGroup", "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "groupName": absentGroup}},
		{"key": "u-delusr", "name": "删除用户", "type": "delUser", "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "userName": absentUser}},
	}
	secretAcctSteps := []doc{
		{"key": "u-addusr", "name": "创建用户", "type": "addUser", "policy": seqPolicy, "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "userName": ephemeralUser, "groupName": existingGroup, "password": userSecret1}},
		{"key": "u-updusr", "name": "修改用户", "type": "updateUser", "policy": seqPolicy, "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "userName": ephemeralUser, "password": userSecret2}},
	}
	allAcctSteps := append(append([]doc{}, idempotentAcctSteps...), secretAcctSteps...)

	var acctDigests []string
	var secretScriptRecords []ops.ScriptRecord
	for i, st := range allAcctSteps {
		rawCfg, _ := json.Marshal(st["config"])
		var m contract.Document
		_ = json.Unmarshal(rawCfg, &m)
		m["stepType"] = st["type"]
		compiled, err := step.CompileRegisteredAction(m)
		if err != nil {
			t.Fatalf("compile %v: %v", st["type"], err)
		}
		rules := map[string]string{}
		if m["password"] != nil {
			rules["HIOPS_BUILTIN_SECRET_PASS"] = ".+"
		}
		var created ops.ScriptRecord
		h.API(http.MethodPost, envBase+"/ops/scripts", ops.ScriptMutationInput{
			Name: fmt.Sprintf("w04-acct-%d-%s", i, st["type"]), Type: "shell", Content: compiled, ExecuteUser: execUser, ParamRules: rules,
		}, http.StatusCreated, &created)
		acctDigests = append(acctDigests, created.Digest)
		if i >= len(idempotentAcctSteps) {
			secretScriptRecords = append(secretScriptRecords, created)
		}
	}
	waitForDualAgentSync(t, db, h.EnvID, node1, node2, acctDigests)

	// Save combined 5-step account template and verify passwordSet-only masking on GET & export.
	var acctTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", doc{"name": "w04-five-acct-ops", "version": "1.0", "steps": allAcctSteps}, http.StatusCreated, &acctTpl)
	for _, suffix := range []string{"", "/export"} {
		var rawResp json.RawMessage
		h.API(http.MethodGet, base+"/templates/"+acctTpl.ID+suffix, nil, http.StatusOK, &rawResp)
		for _, leaked := range []string{userSecret1, userSecret2, "v1HostCredential", "HIOPS_BUILTIN_SECRET_PASS"} {
			if bytes.Contains(rawResp, []byte(leaked)) {
				t.Fatalf("GET /templates/%s%s leaked %q", acctTpl.ID, suffix, leaked)
			}
		}
	}
	var acctReopen deployapi.TemplateRecord
	h.API(http.MethodGet, base+"/templates/"+acctTpl.ID, nil, http.StatusOK, &acctReopen)
	if acctReopen.Steps[3].Config["passwordSet"] != true || acctReopen.Steps[3].Config["password"] != nil ||
		acctReopen.Steps[4].Config["passwordSet"] != true || acctReopen.Steps[4].Config["password"] != nil {
		t.Fatalf("Suite C reopened account steps must mask password as passwordSet=true only: %+v", acctReopen.Steps[3:])
	}

	// Sub-run C1: 3 pre-verified non-mutating account ops succeed on BOTH real hiops-agents (6 real targets).
	// addGroup short-circuits on existingGroup; delGroup/delUser short-circuit on pre-verified absent random names.
	w04AssertHostAccountAbsent(t, absentGroup)
	w04AssertHostAccountAbsent(t, absentUser)
	var idempTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", doc{"name": "w04-acct-idempotent", "version": "1.0", "steps": idempotentAcctSteps}, http.StatusCreated, &idempTpl)
	var idempStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", doc{"name": "w04-acct-idemp-run", "templateId": idempTpl.ID, "templateVersion": "1.0"}, http.StatusAccepted, &idempStack)
	idempFinal := waitStackTerminal(t, h, base, idempStack.ID, 40*time.Second)
	if idempFinal.Status != execution.StatusSucceeded {
		t.Fatalf("Suite C1 idempotent account ops stack failed: status=%s run=%+v", idempFinal.Status, idempFinal.Run)
	}
	_, c1Events := verifySameRunReadback(t, h, envBase, idempStack.ID, idempStack.ExecutionRunID, execution.StatusSucceeded, 3)
	var realC1Count int
	if err := db.QueryRow(`SELECT count(*) FROM ops_jobs o JOIN ops_basic_targets t ON t.job=o.job_oid
WHERE o.four_name=$1 AND o.content='{}' AND t.transport='agent' AND t.status='success' AND coalesce(t.lease_hash,'')<>''`,
		idempStack.ExecutionRunID).Scan(&realC1Count); err != nil || realC1Count != 6 {
		t.Fatalf("Suite C1 expected 6 real leased agent targets, got %d err=%v", realC1Count, err)
	}
	// Post-check: host OS accounts remained untouched by C1.
	w04AssertHostAccountAbsent(t, absentGroup)
	w04AssertHostAccountAbsent(t, absentUser)

	// Sub-run C2a (Always runs — zero OS account commands executed):
	// Dual-host admission, sealed credential storage, and zero-leak regression on 2 isolated
	// synthetic node_agents (no live OS subprocess). This is also the exact safe path enforced
	// on privileged/root hosts that have NOT explicitly opted into disposable container testing.
	w04AssertHostAccountAbsent(t, ephemeralUser)
	isoNode1, isoNode2 := "w04-iso-1-"+strings.ToLower(store.UID()[:6]), "w04-iso-2-"+strings.ToLower(store.UID()[:6])
	var maxRev int64
	var digs []string
	for _, rec := range secretScriptRecords {
		digs = append(digs, strings.ToLower(rec.Digest))
		if rec.Revision > maxRev {
			maxRev = rec.Revision
		}
	}
	digestsJSON, _ := json.Marshal(digs)
	for idx, isoName := range []string{isoNode1, isoNode2} {
		isoID := "id-" + isoName
		if _, err := h.DB.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen)
			VALUES($1,$2,$3,$4,'staging',$5,now())`, isoID, h.EnvID, isoName, fmt.Sprintf("192.0.2.%d", 81+idx), store.TokenDigest("iso-"+isoName)); err != nil {
			t.Fatalf("seed synthetic agent %s: %v", isoName, err)
		}
		if _, err := db.Exec(`INSERT INTO ops_node_script_sync(project_id,node_id,node_name,synced_revision,synced_digests,synced_at)
			VALUES($1,$2,$3,$4,$5::jsonb,now())`, h.EnvID, isoID, isoName, maxRev, string(digestsJSON)); err != nil {
			t.Fatalf("seed synthetic sync %s: %v", isoName, err)
		}
	}
	isoSecretSteps := []doc{
		{"key": "u-addusr-iso", "name": "隔离校验创建用户", "type": "addUser", "config": doc{"hosts": []string{isoNode1, isoNode2}, "execUser": execUser, "userName": ephemeralUser, "groupName": existingGroup, "password": userSecret1}},
		{"key": "u-updusr-iso", "name": "隔离校验修改用户", "type": "updateUser", "config": doc{"hosts": []string{isoNode1, isoNode2}, "execUser": execUser, "userName": ephemeralUser, "password": userSecret2}},
	}
	var isoTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", doc{"name": "w04-acct-secret-iso", "version": "1.0", "steps": isoSecretSteps}, http.StatusCreated, &isoTpl)
	var isoStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", doc{"name": "w04-acct-secret-iso-run", "templateId": isoTpl.ID, "templateVersion": "1.0"}, http.StatusAccepted, &isoStack)
	var queuedIso int
	isoDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(isoDeadline) {
		_, _ = h.Server.ExecutionService().AdvanceWithBurst(ctx, h.EnvID)
		if err := db.QueryRow(`SELECT count(*) FROM ops_jobs o JOIN ops_basic_targets t ON t.job=o.job_oid
WHERE o.four_name=$1 AND o.content='{}' AND t.transport='agent' AND t.lease_hash IS NULL`,
			isoStack.ExecutionRunID).Scan(&queuedIso); err == nil && queuedIso == 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if queuedIso != 2 {
		t.Fatalf("Suite C2a isolated synthetic admission expected 2 unleased targets, got %d", queuedIso)
	}
	h.API(http.MethodPost, base+"/stacks/"+isoStack.ID+"/actions/cancel", doc{"rationale": "w04 host protection cleanup"}, http.StatusOK, nil)
	c2Detail := waitStackTerminal(t, h, base, isoStack.ID, 15*time.Second)
	var isoLogsWrap struct {
		Events []execution.Event `json:"events"`
	}
	h.API(http.MethodGet, base+"/stacks/"+isoStack.ID+"/logs", nil, http.StatusOK, &isoLogsWrap)
	c2Events := isoLogsWrap.Events
	var realC2Leased int
	w04AssertHostAccountAbsent(t, ephemeralUser)

	// Sub-run C2b: Pre-dispatch gated real-agent execution of addUser & updateUser.
	switch acctExecMode {
	case w04AccountModeUnprivilegedRefusal:
		// Pre-dispatch proof: host process is unprivileged (uid/euid!=0, CapEff=0, non-writable
		// /etc/passwd|/etc/shadow|/etc/group, non-SUID account binaries). Safe to run on both real
		// hiops-agents to prove dual-host claim, kernel refusal, safe error projection, and zero leak.
		parallelSecretSteps := []doc{
			{"key": "u-addusr-p", "name": "双机创建用户", "type": "addUser", "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "userName": ephemeralUser, "groupName": existingGroup, "password": userSecret1}},
			{"key": "u-updusr-p", "name": "双机修改用户", "type": "updateUser", "config": doc{"hosts": []string{node1, node2}, "execUser": execUser, "userName": ephemeralUser, "password": userSecret2}},
		}
		var secParTpl deployapi.TemplateRecord
		h.API(http.MethodPost, base+"/templates", doc{"name": "w04-acct-secret-dual", "version": "1.0", "steps": parallelSecretSteps}, http.StatusCreated, &secParTpl)
		var secParStack deployapi.StackRecord
		h.API(http.MethodPost, base+"/stacks", doc{"name": "w04-acct-secret-dual-run", "templateId": secParTpl.ID, "templateVersion": "1.0"}, http.StatusAccepted, &secParStack)
		secParFinal := waitStackTerminal(t, h, base, secParStack.ID, 40*time.Second)
		if secParFinal.Status != execution.StatusFailed {
			t.Fatalf("Suite C2b dual-host unprivileged refusal status=%s want failed (euid=%d)", secParFinal.Status, os.Geteuid())
		}
		c2Detail, c2Events = verifySameRunReadback(t, h, envBase, secParStack.ID, secParStack.ExecutionRunID, execution.StatusFailed, 2)
		if err := db.QueryRow(`SELECT count(*) FROM ops_jobs o JOIN ops_basic_targets t ON t.job=o.job_oid
WHERE o.four_name=$1 AND o.content='{}' AND t.transport='agent' AND coalesce(t.lease_hash,'')<>'' AND t.finished_at IS NOT NULL`,
			secParStack.ExecutionRunID).Scan(&realC2Leased); err != nil || realC2Leased < 2 {
			t.Fatalf("Suite C2b expected >=2 real leased agent targets for dual-host addUser refusal, got %d err=%v", realC2Leased, err)
		}
		for _, tg := range c2Detail.Run.Steps[0].Targets {
			if tg.Status != execution.StatusFailed || tg.ErrorMessage != "主机操作失败" {
				t.Fatalf("Suite C2b dual-host non-root projected target mismatch: %+v", tg)
			}
		}
		w04AssertHostAccountAbsent(t, ephemeralUser)

	case w04AccountModeIsolatedNoOSExec:
		// Privileged host without HIOPS_TEST_DISPOSABLE_HOST_ACCOUNTS=1: skip live OS execution
		// BEFORE dispatch to protect host accounts (Sub-run C2a already verified dual-host admission,
		// sealed credential storage, and zero-leak regression safely without running useradd/chpasswd).
		t.Logf("W04 Suite C2b skipped live host OS account execution BEFORE dispatch to protect host accounts (%s); set HIOPS_TEST_DISPOSABLE_HOST_ACCOUNTS=1 only in a disposable isolated container", mutateReason)

	case w04AccountModeDisposableIsolated:
		// Explicitly opted-in disposable isolated container: register cleanup BEFORE dispatch.
		userdelBin := w04ResolveAccountToolPath("userdel")
		t.Cleanup(func() {
			if _, err := user.Lookup(ephemeralUser); err == nil {
				_ = osexec.Command(userdelBin, "-r", ephemeralUser).Run()
			}
		})
		var secTpl deployapi.TemplateRecord
		h.API(http.MethodPost, base+"/templates", doc{"name": "w04-acct-secret-disp", "version": "1.0", "steps": secretAcctSteps}, http.StatusCreated, &secTpl)
		var secStack deployapi.StackRecord
		h.API(http.MethodPost, base+"/stacks", doc{"name": "w04-acct-secret-disp-run", "templateId": secTpl.ID, "templateVersion": "1.0"}, http.StatusAccepted, &secStack)
		secFinal := waitStackTerminal(t, h, base, secStack.ID, 40*time.Second)
		if secFinal.Status != execution.StatusSucceeded {
			t.Fatalf("Suite C2b disposable isolated account ops status=%s want succeeded", secFinal.Status)
		}
		c2Detail, c2Events = verifySameRunReadback(t, h, envBase, secStack.ID, secStack.ExecutionRunID, execution.StatusSucceeded, 2)
		if err := db.QueryRow(`SELECT count(*) FROM ops_jobs o JOIN ops_basic_targets t ON t.job=o.job_oid
WHERE o.four_name=$1 AND o.content='{}' AND t.transport='agent' AND t.status='success' AND coalesce(t.lease_hash,'')<>''`,
			secStack.ExecutionRunID).Scan(&realC2Leased); err != nil || realC2Leased != 4 {
			t.Fatalf("Suite C2b disposable isolated expected 4 succeeded leased targets, got %d err=%v", realC2Leased, err)
		}
		if out, err := osexec.Command(userdelBin, "-r", ephemeralUser).CombinedOutput(); err != nil {
			t.Fatalf("cleanup ephemeral user %s failed: %v (%s)", ephemeralUser, err, out)
		}
		w04AssertHostAccountAbsent(t, ephemeralUser)
	}

	// Global zero-secret audit across all 9 DB tables, stack responses, stack logs, and agent stderrs.
	for _, table := range []string{"deploy_templates", "exec_steps", "exec_runs", "exec_targets", "exec_attempts", "ops_jobs", "ops_basic_jobs", "ops_basic_targets", "ops_task_logs"} {
		var leakCount int
		if err := db.QueryRow("SELECT count(*) FROM "+table+" m WHERE strpos(to_jsonb(m)::text,$1)>0 OR strpos(to_jsonb(m)::text,$2)>0 OR strpos(to_jsonb(m)::text,$3)>0",
			userSecret1, userSecret2, apiTokenSecret).Scan(&leakCount); err != nil || leakCount != 0 {
			t.Fatalf("secret leaked into %s: count=%d err=%v", table, leakCount, err)
		}
	}
	for _, rawBlob := range [][]byte{
		func() []byte { b, _ := json.Marshal(c2Detail); return b }(),
		func() []byte { b, _ := json.Marshal(c2Events); return b }(),
		[]byte(h.Agents[0].StderrText()),
		[]byte(h.Agents[1].StderrText()),
	} {
		for _, sec := range []string{userSecret1, userSecret2, apiTokenSecret} {
			if bytes.Contains(rawBlob, []byte(sec)) {
				t.Fatalf("secret %q leaked into output/logs/stderr", sec)
			}
		}
	}
	t.Logf("W04 Suite C passed: 5 account ops reopened with passwordSet=true only; pre-dispatch mode=%s (canMutate=%v reason=%q); C1 (addGroup/delGroup/delUser on random absent names) 6 real agent targets succeeded (events=%d); C2 (addUser/updateUser on random %s) status=%s leased=%d events=%d with zero host account mutation and zero secret leakage across 9 DB tables, API readback, logs, and agent stderr",
		acctExecMode, canMutate, mutateReason, len(c1Events), ephemeralUser, c2Detail.Status, realC2Leased, len(c2Events))
}
