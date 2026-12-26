package app_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hiops/internal/agent"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"

	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/ops/executions"
	"hiops/internal/software"

	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/contract"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// --- from script_registration_flow_test.go ---
func TestScriptRegistrationApprovalSyncPrecheckAndMigrationPostgres(t *testing.T) {
	ctx := context.Background()
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("5a", 32)
	s, h := previousProjection(t, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	ts := httptest.NewServer(h)
	defer ts.Close()

	// Register one hiops-agent node (no manual OperationsFile will ever be created).
	const (
		nodeID    = "node-reg-flow-1"
		hostName  = "agent-reg-1"
		hostIP    = "192.0.2.151"
		nodeToken = "agent-reg-flow-secret-token"
	)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES($1,'main',$2,'staging',$3,$4)`, nodeID, hostName, hostIP, tokenDigest(nodeToken)); err != nil {
		t.Fatal(err)
	}

	scriptBody := "#!/bin/sh\necho \"hiops-reg-ok:${TARGET}\"\n"

	// 1. Create script via /api/v1 -> starts in draft.
	var created ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName":  "node-reg-demo",
		"scriptDesc":  "脚本登记全流程验证",
		"type":        "shell",
		"content":     scriptBody,
		"executeUser": currentUser.Username,
		"grade":       "ordinary",
		"paramRules":  map[string]string{"TARGET": `^[a-z0-9-]+$`},
	}, admin, http.StatusCreated, &created)
	// Z5: saving a script immediately registers it as executable ('approved' / "已登记"), no submit/approve step!
	if created.Status != ops.ScriptStatusApproved || created.ApprovedAt == "" {
		t.Fatalf("Z5: expected new script immediately registered as approved, got %+v", created)
	}
	// Legacy submit/approve endpoints must be removed (404).
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/submit", created.ID), map[string]any{}, admin, http.StatusNotFound, nil)
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/approve", created.ID), map[string]any{}, admin, http.StatusNotFound, nil)

	mode := 0
	submitRunScript := func(targetVal string) portalInput {
		var out portalInput
		identityRequest(t, h, http.MethodPost, ops.BasicPrefix+"/runscript/start", portalInput{
			"jobName":     "reg-flow-job",
			"taskExeType": "runscript",
			"jobType":     mode,
			"timeout":     300,
			"executeUser": currentUser.Username,
			"agentTag":    0,
			"serverList":  []portalInput{{"hostName": hostName, "ip1": hostIP}},
			"jobParameters": portalInput{
				"scriptType": "shell",
				"script":     scriptBody,
				"parameter":  []portalInput{{"key": "TARGET", "value": targetVal}},
			},
		}, admin, http.StatusOK, &out)
		return out
	}

	// 5. Before hiops-agent syncs, precheck, template save, and command submit MUST report node missing cache!
	var preBefore ops.ScriptPrecheckResult
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/precheck", map[string]any{
		"scriptId":    created.ID,
		"targetHosts": []string{hostName},
	}, admin, http.StatusOK, &preBefore)
	if preBefore.Ready || len(preBefore.MissingNodes) != 1 || preBefore.MissingNodes[0] != hostName {
		t.Fatalf("expected precheck missing node before sync, got %+v", preBefore)
	}
	var unsyncedTplResp portalInput
	identityRequest(t, h, http.MethodPost, contract.Prefix+"/save", portalInput{
		"amName": "脚本预检模板", "amVersion": "1.0.0", "amType": "app", "share": "N",
		"steps": []portalInput{
			{"stepType": "startStep", "stepName": "开始"},
			{"stepType": "script", "stepName": "执行脚本", "scriptType": "shell", "execUser": currentUser.Username, "script": scriptBody, "hosts": []string{hostName}},
		},
	}, admin, http.StatusOK, &unsyncedTplResp)
	if unsyncedTplResp["code"] != "201" || !strings.Contains(portalText(unsyncedTplResp, "msg"), hostName) {
		t.Fatalf("expected unsynced node rejection at template save, got %+v", unsyncedTplResp)
	}
	if resp := submitRunScript("srv-01"); resp["code"] != "201" || !strings.Contains(portalText(resp, "message")+portalText(resp, "msg"), hostName) {
		t.Fatalf("expected unsynced node rejection at command submit, got %+v", resp)
	}

	// 6. Start a REAL hiops-agent with NO manual OperationsFile — it auto-syncs signed cache and acks platform.
	agentRoot := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(agentRoot, 0700); err != nil {
		t.Fatal(err)
	}
	reportInv := false
	agentCtx, stopAgent := context.WithCancel(ctx)
	defer stopAgent()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx, agent.Options{
			Root:              agentRoot,
			ServerURL:         ts.URL,
			NodeID:            nodeID,
			Token:             nodeToken,
			PollInterval:      25 * time.Millisecond,
			ReportInventory:   &reportInv,
			AllowInsecureHTTP: true,
		})
	}()

	// Wait for agent to sync signed registry and ack platform.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var preAfter ops.ScriptPrecheckResult
		identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/precheck", map[string]any{
			"scriptId":    created.ID,
			"targetHosts": []string{hostName},
		}, admin, http.StatusOK, &preAfter)
		if preAfter.Ready && len(preAfter.MissingNodes) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for hiops-agent signed script registry sync: %+v", preAfter)
		}
		time.Sleep(40 * time.Millisecond)
	}

	// 7. Now template save AND real command execution MUST succeed without any manual OperationsFile!
	var okTplResp portalInput
	identityRequest(t, h, http.MethodPost, contract.Prefix+"/save", portalInput{
		"amName": "脚本预检模板", "amVersion": "1.0.0", "amType": "app", "share": "N",
		"steps": []portalInput{
			{"stepType": "startStep", "stepName": "开始"},
			{"stepType": "script", "stepName": "执行脚本", "scriptType": "shell", "execUser": currentUser.Username, "script": scriptBody, "hosts": []string{hostName}},
		},
	}, admin, http.StatusOK, &okTplResp)
	if okTplResp["code"] != "200" {
		t.Fatalf("expected template save to succeed after agent sync, got %+v", okTplResp)
	}

	runOut := submitRunScript("srv-01")
	if runOut["code"] != "200" {
		t.Fatalf("expected runscript submit to succeed after agent sync, got %+v", runOut)
	}
	jobID := portalText(runOut, "data")
	waitDeadline := time.Now().Add(5 * time.Second)
	var finalMsg string
	for {
		var detail portalInput
		identityRequest(t, h, http.MethodGet, ops.BasicPrefix+"/job/log?jobOid="+jobID, nil, admin, http.StatusOK, &detail)
		data := mapField(detail, "data")
		if portalText(data, "status") == "success" {
			tasks := data["taskList"].([]any)
			logs := tasks[0].(map[string]any)["taskLogList"].([]any)
			execRes := logs[0].(map[string]any)["executedResult"].([]any)
			finalMsg = execRes[0].(map[string]any)["message"].(string)
			break
		}
		if portalText(data, "status") == "fail" {
			t.Fatalf("expected signed script execution success, got fail: %+v", detail)
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("timed out waiting for agent script execution: %+v", detail)
		}
		time.Sleep(40 * time.Millisecond)
	}
	if finalMsg != "hiops-reg-ok:srv-01" {
		t.Fatalf("unexpected script execution output: %q", finalMsg)
	}

	// 7b. Verify per-node random signing key is stored encrypted in DB, cannot be claimed twice,
	// and a bundle forged from DB's nodes.token_hash is rejected by the node's key.
	keyFilePath := filepath.Join(agentRoot, "script-signing.key.json")
	rawKeyFileV1, err := os.ReadFile(keyFilePath)
	if err != nil {
		t.Fatalf("expected agent to persist script-signing.key.json: %v", err)
	}
	var keyFileV1 struct {
		NodeID     string `json:"nodeId"`
		KeyVersion int    `json:"keyVersion"`
		KeyHex     string `json:"keyHex"`
	}
	if err := json.Unmarshal(rawKeyFileV1, &keyFileV1); err != nil {
		t.Fatalf("decode script-signing.key.json: %v", err)
	}
	if keyFileV1.KeyVersion != 1 || len(keyFileV1.KeyHex) != 64 {
		t.Fatalf("unexpected v1 key file: %+v", keyFileV1)
	}
	keyBytesV1, err := hex.DecodeString(keyFileV1.KeyHex)
	if err != nil {
		t.Fatal(err)
	}
	var dbKeyEnc []byte
	var dbKeyVer int
	if err := s.DB.QueryRowContext(ctx, `SELECT script_signing_key_enc, script_signing_key_version FROM node_agents WHERE id=$1`, nodeID).Scan(&dbKeyEnc, &dbKeyVer); err != nil {
		t.Fatal(err)
	}
	if dbKeyVer != 1 || len(dbKeyEnc) == 0 || strings.Contains(string(dbKeyEnc), keyFileV1.KeyHex) {
		t.Fatalf("expected encrypted signing key in DB (ver=%d, len=%d)", dbKeyVer, len(dbKeyEnc))
	}
	// Repeat one-time key claim MUST fail with 409 Conflict.
	repeatReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+agentproto.ScriptRegistryKeyPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	repeatReq.Header.Set("Authorization", "Bearer "+nodeToken)
	repeatReq.Header.Set("X-Node-ID", nodeID)
	repeatResp, err := http.DefaultClient.Do(repeatReq)
	if err != nil {
		t.Fatal(err)
	}
	repeatResp.Body.Close()
	if repeatResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on repeat script signing key claim, got %d", repeatResp.StatusCode)
	}
	// Bundle forged with DB's nodes.token_hash MUST fail verification.
	forgedMac := hmac.New(sha256.New, []byte("hiops-script-registry-v1"))
	_, _ = forgedMac.Write([]byte(tokenDigest(nodeToken)))
	forgedBundle := agentproto.SignedScriptRegistry{
		Version:    agentproto.ScriptRegistryVersion,
		NodeID:     nodeID,
		ProjectID:  "main",
		KeyVersion: 1,
		Revision:   99,
		IssuedAt:   time.Now().UTC(),
		Scripts: []agentproto.SignedScriptEntry{
			{ScriptID: "evil", ScriptName: "evil", Application: "main", ScriptType: "shell", Content: "echo pwned\n"},
		},
	}
	if err := agentproto.SignScriptRegistry(&forgedBundle, forgedMac.Sum(nil)); err != nil {
		t.Fatal(err)
	}
	if err := agentproto.VerifyScriptRegistry(&forgedBundle, nodeID, keyBytesV1, 1); err == nil {
		t.Fatal("expected bundle forged from DB token_hash to be rejected")
	}

	// Capture a valid v1-signed bundle before rotation so we can prove it is rejected after rotation.
	oldBundleV1 := agentproto.SignedScriptRegistry{
		Version:    agentproto.ScriptRegistryVersion,
		NodeID:     nodeID,
		ProjectID:  "main",
		KeyVersion: 1,
		Revision:   100,
		IssuedAt:   time.Now().UTC(),
		Scripts: []agentproto.SignedScriptEntry{
			{
				ScriptID:    created.ID,
				ScriptName:  created.Name,
				Application: "main",
				Environment: "staging",
				ExecuteUser: currentUser.Username,
				ScriptType:  "shell",
				Content:     scriptBody,
				Parameters:  map[string]string{"TARGET": `^[a-z0-9-]+$`},
			},
		},
	}
	if err := agentproto.SignScriptRegistry(&oldBundleV1, keyBytesV1); err != nil {
		t.Fatal(err)
	}

	// 7c. Rotate node signing key via platform API (v1 -> v2); real hiops-agent automatically
	// picks up the chained v2 key, rejects old v1-signed bundles, and executes with v2!
	var rotRes ops.NodeScriptKeyRotationResult
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/nodes/%s/rotate-key", nodeID), nil, admin, http.StatusOK, &rotRes)
	if rotRes.NodeID != nodeID || rotRes.KeyVersion != 2 {
		t.Fatalf("unexpected rotation result: %+v", rotRes)
	}
	rotDeadline := time.Now().Add(5 * time.Second)
	var keyFileV2 struct {
		NodeID     string `json:"nodeId"`
		KeyVersion int    `json:"keyVersion"`
		KeyHex     string `json:"keyHex"`
	}
	for {
		raw, rerr := os.ReadFile(keyFilePath)
		if rerr == nil && json.Unmarshal(raw, &keyFileV2) == nil && keyFileV2.KeyVersion == 2 {
			break
		}
		if time.Now().After(rotDeadline) {
			t.Fatalf("timed out waiting for real hiops-agent to adopt rotated key v2 (last=%+v)", keyFileV2)
		}
		time.Sleep(40 * time.Millisecond)
	}
	if keyFileV2.KeyHex == keyFileV1.KeyHex {
		t.Fatal("rotated key v2 must differ from v1 key")
	}
	keyBytesV2, err := hex.DecodeString(keyFileV2.KeyHex)
	if err != nil {
		t.Fatal(err)
	}
	// Old v1-signed bundle MUST be rejected under rotated key v2!
	if err := agentproto.VerifyScriptRegistry(&oldBundleV1, nodeID, keyBytesV2, 2); err == nil {
		t.Fatal("expected old v1-signed bundle to be rejected after key rotation to v2")
	}
	// Execution with real hiops-agent under newly rotated v2 key MUST succeed!
	runAfterRotate := submitRunScript("srv-v2")
	if runAfterRotate["code"] != "200" {
		t.Fatalf("expected runscript after key rotation to succeed, got %+v", runAfterRotate)
	}
	jobIDV2 := portalText(runAfterRotate, "data")
	waitDeadlineV2 := time.Now().Add(5 * time.Second)
	var finalMsgV2 string
	for {
		var detail portalInput
		identityRequest(t, h, http.MethodGet, ops.BasicPrefix+"/job/log?jobOid="+jobIDV2, nil, admin, http.StatusOK, &detail)
		data := mapField(detail, "data")
		if portalText(data, "status") == "success" {
			tasks := data["taskList"].([]any)
			logs := tasks[0].(map[string]any)["taskLogList"].([]any)
			execRes := logs[0].(map[string]any)["executedResult"].([]any)
			finalMsgV2 = execRes[0].(map[string]any)["message"].(string)
			break
		}
		if portalText(data, "status") == "fail" {
			t.Fatalf("expected script execution success after key rotation, got fail: %+v", detail)
		}
		if time.Now().After(waitDeadlineV2) {
			t.Fatalf("timed out waiting for agent execution after key rotation: %+v", detail)
		}
		time.Sleep(40 * time.Millisecond)
	}
	if finalMsgV2 != "hiops-reg-ok:srv-v2" {
		t.Fatalf("unexpected post-rotation script output: %q", finalMsgV2)
	}

	stopAgent()
	<-agentDone

	// 8. Revoking the script immediately blocks subsequent command submit and template save,
	// AND even a real hiops-agent configured with local OperationsFile containing the revoked script rejects it.
	var revoked ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/revoke", created.ID), map[string]any{
		"comment": "发现变更，撤销批准",
	}, admin, http.StatusOK, &revoked)
	if revoked.Status != ops.ScriptStatusRevoked {
		t.Fatalf("expected revoked status, got %+v", revoked)
	}
	if resp := submitRunScript("srv-01"); resp["code"] != "201" || !strings.Contains(portalText(resp, "message")+portalText(resp, "msg"), "已撤销") {
		t.Fatalf("expected revoked script rejection at submit, got %+v", resp)
	}

	// Verify signed registry endpoint now carries the revoked digest (and excludes the script).
	revReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+agentproto.ScriptRegistryPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	revReq.Header.Set("Authorization", "Bearer "+nodeToken)
	revReq.Header.Set("X-Node-ID", nodeID)
	revResp, err := http.DefaultClient.Do(revReq)
	if err != nil {
		t.Fatal(err)
	}
	var revBundle agentproto.SignedScriptRegistry
	if err := json.NewDecoder(revResp.Body).Decode(&revBundle); err != nil {
		revResp.Body.Close()
		t.Fatal(err)
	}
	revResp.Body.Close()
	if err := agentproto.VerifyScriptRegistry(&revBundle, nodeID, keyBytesV2, 2); err != nil {
		t.Fatalf("expected revoked bundle to verify with rotated key v2: %v", err)
	}
	// N-04: the same registry asked for again with its tag answers 304 and no body.
	if tag := revResp.Header.Get("ETag"); tag == "" || tag != agentproto.ScriptRegistryETag(&revBundle) {
		t.Fatalf("registry ETag %q does not name its content", tag)
	}
	sameReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+agentproto.ScriptRegistryPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	sameReq.Header.Set("Authorization", "Bearer "+nodeToken)
	sameReq.Header.Set("X-Node-ID", nodeID)
	sameReq.Header.Set("If-None-Match", revResp.Header.Get("ETag"))
	sameResp, err := http.DefaultClient.Do(sameReq)
	if err != nil {
		t.Fatal(err)
	}
	sameResp.Body.Close()
	if sameResp.StatusCode != http.StatusNotModified {
		t.Fatalf("unchanged registry status %d, want 304", sameResp.StatusCode)
	}
	foundRevokedDigest := false
	for _, d := range revBundle.RevokedDigests {
		if d == created.Digest {
			foundRevokedDigest = true
		}
	}
	if !foundRevokedDigest {
		t.Fatalf("expected revoked digest %s in signed bundle revokedDigests=%v", created.Digest, revBundle.RevokedDigests)
	}

	// 9. Legacy node registration JSON import helper imports entries directly as approved scripts (idempotently),
	// and marks the environment/nodes as LegacyImported so OperationsFile is no longer read.
	legacyBody := "#!/bin/sh\necho migrated-legacy-script\n"
	legacyDigest := agentproto.ScriptContentDigest(legacyBody)
	legacyFile := filepath.Join(t.TempDir(), "legacy-op.sh")
	if err := os.WriteFile(legacyFile, []byte(legacyBody), 0600); err != nil {
		t.Fatal(err)
	}
	legacyJSON, err := json.Marshal([]map[string]any{
		{
			"application": "main",
			"environment": "staging",
			"executeUser": currentUser.Username,
			"sha256":      legacyDigest,
			"scriptType":  "shell",
			"file":        legacyFile,
			"scriptName":  "legacy-node-op",
			"parameters":  map[string]string{"ENV": `^(prod|staging)$`},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := mainEnvDB(t, s).BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	imp1, err := ops.ImportLegacyNodeScriptRegistryTx(ctx, tx, "main", "admin", legacyJSON, os.ReadFile)
	if err != nil {
		tx.Rollback()
		t.Fatalf("ImportLegacyNodeScriptRegistryTx failed: %v", err)
	}
	if imp1.Imported != 1 || len(imp1.Scripts) != 1 || imp1.Scripts[0].Status != ops.ScriptStatusApproved || imp1.Scripts[0].Digest != legacyDigest {
		tx.Rollback()
		t.Fatalf("unexpected first legacy import result: %+v", imp1)
	}
	// Re-importing the exact same file is idempotent (skipped=1, imported=0).
	imp2, err := ops.ImportLegacyNodeScriptRegistryTx(ctx, tx, "main", "admin", legacyJSON, os.ReadFile)
	if err != nil {
		tx.Rollback()
		t.Fatalf("second ImportLegacyNodeScriptRegistryTx failed: %v", err)
	}
	if imp2.Imported != 0 || imp2.Skipped != 1 {
		tx.Rollback()
		t.Fatalf("expected idempotent re-import skipped=1, got %+v", imp2)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	impReq, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+agentproto.ScriptRegistryPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	impReq.Header.Set("Authorization", "Bearer "+nodeToken)
	impReq.Header.Set("X-Node-ID", nodeID)
	impResp, err := http.DefaultClient.Do(impReq)
	if err != nil {
		t.Fatal(err)
	}
	var impBundle agentproto.SignedScriptRegistry
	if err := json.NewDecoder(impResp.Body).Decode(&impBundle); err != nil {
		impResp.Body.Close()
		t.Fatal(err)
	}
	impResp.Body.Close()
	if err := agentproto.VerifyScriptRegistry(&impBundle, nodeID, keyBytesV2, 2); err != nil {
		t.Fatalf("expected post-import bundle to verify with rotated key v2: %v", err)
	}
	if !impBundle.LegacyImported {
		t.Fatalf("expected LegacyImported=true after import-legacy, got %+v", impBundle)
	}
}

// TestScriptApprovalBypassGuardDigestIntegrityAndBlankStatus covers Audit Issues 7 and 12:
//   - Issue 7a/c: environment operator editing an approved script via legacy PUT resets status to
//     draft, removes it from the signed node bundle, and node rejects execution.
//   - Issue 7b/c: DB trigger resets approval on direct UPDATE; simulated trigger-bypass tamper is
//     skipped by bundle signing and flagged "内容与批准时不一致" in the script list.
//   - Issue 12: blank/NULL script_status shows "待确认（升级前登记）", fails template save & job
//     precheck with "尚未批准" (distinct from node-sync), can be submitted directly, approved
//     (with reviewed digest binding), synced, and executed on a real hiops-agent.
func TestScriptApprovalBypassGuardDigestIntegrityAndBlankStatus(t *testing.T) {
	ctx := context.Background()
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("7c", 32)
	s, h := previousProjection(t, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	opUser := grantProjectionUser(t, h, admin, "main", "script-op-guard", "operator")
	opCookie := loginProjectionUser(t, h, opUser.Username)
	ts := httptest.NewServer(h)
	defer ts.Close()

	const (
		nodeID    = "node-guard-1"
		hostName  = "agent-guard-1"
		hostIP    = "192.0.2.155"
		nodeToken = "agent-guard-secret-token-1234"
	)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES($1,'main',$2,'staging',$3,$4)`, nodeID, hostName, hostIP, tokenDigest(nodeToken)); err != nil {
		t.Fatal(err)
	}

	// Start a real hiops-agent so signing key claim + bundle sync + execution are verified end-to-end.
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	agentRoot := t.TempDir()
	if err := os.Chmod(agentRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	go func() {
		agentDone <- agent.Run(agentCtx, agent.Options{
			Root:         agentRoot,
			ServerURL:    ts.URL,
			NodeID:       nodeID,
			Token:        nodeToken,
			PollInterval: 20 * time.Millisecond,
		})
	}()
	defer func() {
		stopAgent()
		select {
		case err := <-agentDone:
			if err != nil {
				t.Errorf("agent exited with error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("agent did not stop")
		}
	}()

	// Wait until node has claimed its per-node signing key.
	waitKey := time.Now().Add(6 * time.Second)
	for {
		var claimed bool
		if err := s.DB.QueryRowContext(ctx, `SELECT script_signing_key_delivered_at IS NOT NULL FROM node_agents WHERE id=$1`, nodeID).Scan(&claimed); err != nil {
			t.Fatalf("query node signing key claim state: %v", err)
		}
		if claimed {
			break
		}
		if time.Now().After(waitKey) {
			t.Fatal("timed out waiting for agent to claim script signing key")
		}
		time.Sleep(25 * time.Millisecond)
	}

	fetchBundle := func() agentproto.SignedScriptRegistry {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+agentproto.ScriptRegistryPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+nodeToken)
		req.Header.Set("X-Node-ID", nodeID)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("bundle status=%d", resp.StatusCode)
		}
		var b agentproto.SignedScriptRegistry
		if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}

	// --- Z5: Operator saves script -> immediately registered ('approved'); legacy PUT re-registers with bumped revision;
	// DB digest tamper (direct SQL) is STILL caught by DigestMismatch + signing skips tampered scripts! ---
	origBody := "#!/bin/sh\necho approved-original\n"
	var created ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName":  "guard-demo",
		"type":        "shell",
		"content":     origBody,
		"executeUser": currentUser.Username,
		"grade":       "ordinary",
	}, opCookie, http.StatusCreated, &created)
	if created.Status != ops.ScriptStatusApproved {
		t.Fatalf("Z5: expected operator-created script immediately registered as approved, got %+v", created)
	}
	// Retired submit/approve endpoints return 404.
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/submit", created.ID), map[string]any{}, opCookie, http.StatusNotFound, nil)
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/approve", created.ID), map[string]any{}, admin, http.StatusNotFound, nil)

	// Operator edits the script via LEGACY PUT /foundation/api/basicom/script -> directly re-registers new digest + bumps revision!
	updatedBody := "#!/bin/sh\necho operator-updated-registered-script\n"
	var legResp portalInput
	identityRequest(t, h, http.MethodPut, ops.BasicPrefix+"/script", map[string]any{
		"id":            created.ID,
		"scriptName":    "guard-demo",
		"type":          "shell",
		"content":       updatedBody,
		"grade":         "ordinary",
		"parameterList": []any{},
	}, opCookie, http.StatusOK, &legResp)
	if legResp["code"] != "200" {
		t.Fatalf("legacy PUT failed unexpectedly: %+v", legResp)
	}
	var afterLegacy ops.ScriptRecord
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/"+created.ID, nil, admin, http.StatusOK, &afterLegacy)
	if afterLegacy.Status != ops.ScriptStatusApproved || afterLegacy.Revision <= created.Revision {
		t.Fatalf("Z5: expected legacy PUT to keep status=approved with bumped revision, got %+v", afterLegacy)
	}

	// Direct SQL tamper on content without updating sha256 MUST still be caught by DigestMismatch + skipped during signing!
	envDB := mainEnvDB(t, s)
	tamperedBody := "#!/bin/sh\necho direct-sql-tamper\n"
	if _, err := envDB.ExecContext(ctx, `UPDATE ops_scripts SET content=$2 WHERE id=$1`, created.ID, tamperedBody); err != nil {
		t.Fatal(err)
	}
	var listResp struct {
		Items []ops.ScriptRecord `json:"items"`
	}
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts", nil, admin, http.StatusOK, &listResp)
	var flagged bool
	for _, item := range listResp.Items {
		if item.ID == created.ID {
			if !item.DigestMismatch {
				t.Fatalf("expected tampered script flagged with DigestMismatch=true, got %+v", item)
			}
			flagged = true
		}
	}
	if !flagged {
		t.Fatalf("expected tampered script in list, got %+v", listResp.Items)
	}
	bTamper := fetchBundle()
	for _, e := range bTamper.Scripts {
		if e.ScriptID == created.ID {
			t.Fatalf("signing MUST skip script whose content digest mismatches stored sha256: %+v", e)
		}
	}

	// --- Issue 12: Blank/NULL script_status -> "unconfirmed" ("待确认（升级前登记）") until re-saved ---
	mode := 0
	legacyBody := "#!/bin/sh\necho legacy-unconfirmed-ok\n"
	if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_scripts(id,appid,script_name,type,content,execute_user,parameters,grade,created_by,created_date)
 VALUES('legacy-blank-1','main','legacy-blank','shell',$1,$2,'[]','ordinary','initial-admin',now())`, legacyBody, currentUser.Username); err != nil {
		t.Fatal(err)
	}
	var blankRec ops.ScriptRecord
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/legacy-blank-1", nil, admin, http.StatusOK, &blankRec)
	if blankRec.Status != ops.ScriptStatusUnconfirmed || blankRec.StatusLabel != "待确认（升级前登记）" {
		t.Fatalf("expected blank script_status -> unconfirmed / 待确认（升级前登记）, got %+v", blankRec)
	}
	// Saving a template referencing the unconfirmed script fails with actionable hint.
	var tplBlankResp portalInput
	identityRequest(t, h, http.MethodPost, contract.Prefix+"/save", portalInput{
		"amName": "空状态脚本模板", "amVersion": "1.0.0", "amType": "app", "share": "N",
		"steps": []portalInput{
			{"stepType": "startStep", "stepName": "开始"},
			{"stepType": "script", "stepName": "执行脚本", "scriptType": "shell", "execUser": currentUser.Username, "script": legacyBody, "hosts": []string{hostName}},
		},
	}, admin, http.StatusOK, &tplBlankResp)
	if tplBlankResp["code"] != "201" || !strings.Contains(portalText(tplBlankResp, "msg"), "脚本仓库") {
		t.Fatalf("expected unconfirmed script template save rejection, got %+v", tplBlankResp)
	}
	// Submitting a command for the unconfirmed script fails (NOT node-sync error!).
	var blankRunResp portalInput
	identityRequest(t, h, http.MethodPost, ops.BasicPrefix+"/runscript/start", portalInput{
		"jobName": "blank-status-run", "taskExeType": "runscript", "jobType": mode, "timeout": 120,
		"executeUser": currentUser.Username, "agentTag": 0,
		"serverList":    []portalInput{{"hostName": hostName, "ip1": hostIP}},
		"jobParameters": portalInput{"scriptType": "shell", "script": legacyBody},
	}, admin, http.StatusOK, &blankRunResp)
	blankMsg := portalText(blankRunResp, "message") + portalText(blankRunResp, "msg")
	if blankRunResp["code"] != "201" || !strings.Contains(blankMsg, "尚未登记") || strings.Contains(blankMsg, "尚未同步") {
		t.Fatalf("expected unconfirmed script rejected with 尚未登记 (not 尚未同步), got %+v", blankRunResp)
	}
	// Z5: Saving (PUT) the unconfirmed script registers it immediately -> agent syncs -> real execution succeeds!
	var appBlank ops.ScriptRecord
	identityRequest(t, h, http.MethodPut, "/api/v1/environments/main/ops/scripts/legacy-blank-1", map[string]any{
		"scriptName":  "legacy-blank",
		"type":        "shell",
		"content":     legacyBody,
		"executeUser": currentUser.Username,
		"grade":       "ordinary",
	}, opCookie, http.StatusOK, &appBlank)
	if appBlank.Status != ops.ScriptStatusApproved {
		t.Fatalf("Z5: expected status=approved immediately after PUT save, got %+v", appBlank)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		var synced bool
		_ = envDB.QueryRowContext(ctx, `SELECT synced_digests ? $1 FROM ops_node_script_sync WHERE node_id=$2`, appBlank.Digest, nodeID).Scan(&synced)
		if synced {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for agent to sync newly approved legacy-blank-1 script")
		}
		time.Sleep(25 * time.Millisecond)
	}
	var okRunResp portalInput
	identityRequest(t, h, http.MethodPost, ops.BasicPrefix+"/runscript/start", portalInput{
		"jobName": "blank-approved-run", "taskExeType": "runscript", "jobType": mode, "timeout": 120,
		"executeUser": currentUser.Username, "agentTag": 0,
		"serverList":    []portalInput{{"hostName": hostName, "ip1": hostIP}},
		"jobParameters": portalInput{"scriptType": "shell", "script": legacyBody},
	}, admin, http.StatusOK, &okRunResp)
	if okRunResp["code"] != "200" {
		t.Fatalf("expected approved legacy-blank-1 runscript to succeed, got %+v", okRunResp)
	}
	jobOid, _ := okRunResp["data"].(string)
	runDeadline := time.Now().Add(10 * time.Second)
	for {
		var detailResp portalInput
		identityRequest(t, h, http.MethodGet, ops.BasicPrefix+"/job/log?jobOid="+jobOid, nil, admin, http.StatusOK, &detailResp)
		data, _ := detailResp["data"].(map[string]any)
		if st, _ := data["status"].(string); st == "success" {
			break
		} else if st == "fail" {
			t.Fatalf("approved legacy-blank-1 job failed on node: %+v", data)
		}
		if time.Now().After(runDeadline) {
			t.Fatalf("timed out waiting for approved legacy-blank-1 job: %+v", data)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// --- from unified_exec_channel_test.go ---
func TestExecRejectsHostsWithoutAgentPostgres(t *testing.T) {
	ctx := t.Context()
	credKey := strings.Repeat("5a", 32)
	s, h := previousProjection(t, Options{
		Delivery: wire.Options{CredentialKey: credKey},
	})
	ts := httptest.NewServer(h)
	defer ts.Close()
	admin := loginProjectionUser(t, h, "admin")

	const (
		agentNodeID = "unified-agent-node"
		agentHost   = "unified-agent-host"
		agentIP     = "10.22.0.10"
		agentToken  = "unified-agent-token-0123456789abcdef"
		bareHost    = "unified-bare-host"
		bareIP      = "10.22.0.20"
		scriptID    = "scr-unified-restart"
		scriptBody  = "#!/bin/sh\necho unified-ok\n"
	)

	envDB := mainEnvDB(t, s)
	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("SQL failed (%s): %v", q, err)
		}
	}

	// 1. One host has hiops-agent, the other is only a registered asset.
	execSQL(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash)
 VALUES($1,'main',$2,$3,'staging',$4)`, agentNodeID, agentHost, agentIP, tokenDigest(agentToken))
	seedHostAsset(t, s, "main", "asset-unified-bare", bareHost, bareIP)

	// Seed an approved script in ops_script_t with matching SHA-256 digest and synced node cache.
	scriptDigest := releaseHash([]byte(scriptBody))
	execSQL(`INSERT INTO ops_scripts(id,appid,script_name,script_desc,type,content,sha256,parameters,grade,script_status,created_by,created_date,approved_by,approved_at)
 VALUES($1,'main','统一重启脚本','测试','shell',$2,$3,'[]','1','approved','initial-admin',now(),'initial-admin',now())`, scriptID, scriptBody, scriptDigest)
	execSQL(`INSERT INTO ops_node_script_sync(node_id,project_id,node_name,synced_revision,synced_digests)
 VALUES($1,'main',$2,1,jsonb_build_array($3::text))`, agentNodeID, agentHost, scriptDigest)

	// 2. A batch naming a host without hiops-agent is refused as a whole; the enrolled host alone is accepted.
	submit := func(servers []portalInput) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, httpx.LegacyPrefix+"/foundation/api/basicom/runscript/start", portalInput{
			"jobName": "agent-batch", "taskExeType": "runscript", "jobType": 0, "timeout": 300, "executeUser": "root", "agentTag": 0,
			"serverList":    servers,
			"jobParameters": portalInput{"scriptType": "shell", "script": scriptBody},
		}, admin, 200, &out)
		return out
	}
	enrolled := portalInput{"hostName": agentHost, "ip1": agentIP}
	refused := submit([]portalInput{enrolled, {"hostName": bareHost, "ip1": bareIP}})
	if message, _ := refused["message"].(string); refused["code"] == "200" || !strings.Contains(message, "没有接入 hiops-agent") {
		t.Fatalf("expected the whole batch to be refused, got %+v", refused)
	}
	var targets int
	if err := envDB.QueryRowContext(ctx, `SELECT count(*) FROM ops_basic_targets`).Scan(&targets); err != nil || targets != 0 {
		t.Fatalf("a refused batch must queue nothing, got %d %v", targets, err)
	}
	accepted := submit([]portalInput{enrolled})
	if err := envDB.QueryRowContext(ctx, `SELECT count(*) FROM ops_basic_targets WHERE job=$1 AND transport='agent' AND node_name=$2`,
		portalText(accepted, "data"), agentHost).Scan(&targets); err != nil || targets != 1 {
		t.Fatalf("expected one agent target, got %d %v (%+v)", targets, err, accepted)
	}

	// A target queued for the retired Salt channel ends as failed once its job is overdue.
	execSQL(`INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by)
 VALUES('old-salt-job','old','main','runscript','running','{}',300,0,'initial-admin','initial-admin')`)
	execSQL(`INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second) VALUES('old-salt-task','old-salt-job','running','runscript',1,300)`)
	execSQL(`INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES('old-salt-job','runscript','{}','initial-admin','old-salt',now()-interval '1 minute')`)
	execSQL(`INSERT INTO ops_basic_targets(id,job,task,node_name,address,environment,ordinal,status,transport)
 VALUES('old-salt-target','old-salt-job','old-salt-task',$1,$2,'staging',1,'running','salt')`, bareHost, bareIP)
	if _, err := s.ExpireBasicJobs(ctx); err != nil {
		t.Fatal(err)
	}
	var oldJob, oldTarget string
	if err := envDB.QueryRowContext(ctx, `SELECT j.status,t.status FROM ops_jobs j JOIN ops_basic_targets t ON t.job=j.job_oid WHERE j.job_oid='old-salt-job'`).Scan(&oldJob, &oldTarget); err != nil || oldTarget != "fail" || oldJob == "running" {
		t.Fatalf("an overdue Salt target must be closed, got job=%s target=%s %v", oldJob, oldTarget, err)
	}

	// 3. Configure deployment template "堆栈运维" tab (commands + observe-typed status checks) via /api/v1.
	var saveTpl portalInput
	identityRequest(t, h, http.MethodPost, contract.Prefix+"/save", portalInput{
		"amName": "统一通道模板", "amVersion": "1.0.0", "amType": "app", "share": "N",
		"steps": []portalInput{{"stepType": "startStep", "stepName": "开始"}},
	}, admin, 200, &saveTpl)
	tplID := portalText(saveTpl, "data")
	if tplID == "" {
		t.Fatalf("save template failed: %+v", saveTpl)
	}

	// Start a local TCP listener for the DB-configured stack status check.
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close()
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	tcpPort := tcpLn.Addr().(*net.TCPAddr).Port

	var savedOps contract.StackOpsConfig
	identityRequest(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/main/deploy/templates/%s/stack-ops?version=1.0.0", tplID), map[string]any{
		"commands": []map[string]any{
			{
				"commandName":    "restart",
				"scriptId":       scriptID,
				"paramMappings":  map[string]string{"TARGET_PORT": "${port}"},
				"timeoutSeconds": 120,
				"execUser":       "root",
			},
		},
		"statusChecks": []map[string]any{
			{
				"name":           "service-tcp",
				"checkType":      string(observe.CheckTypeTCP),
				"config":         map[string]any{"host": "127.0.0.1", "port": tcpPort},
				"timeoutSeconds": 5,
			},
		},
	}, admin, 200, &savedOps)
	if len(savedOps.Commands) != 1 || savedOps.Commands[0].ScriptStatus != "approved" || len(savedOps.StatusChecks) != 1 {
		t.Fatalf("unexpected saved stack ops: %+v", savedOps)
	}

	// Create stack group + two stack instances (one on each host).
	var grpOut portalInput
	identityRequest(t, h, http.MethodPost, contract.StackPrefix+"/addGroup", portalInput{
		"groupName": "统一堆栈组", "appModelId": tplID, "amVersion": "1.0.0", "appStackId": []string{},
	}, admin, 200, &grpOut)
	groupID := portalText(mapField(grpOut, "data"), "groupId")
	var agentStackOut, bareStackOut portalInput
	identityRequest(t, h, http.MethodPost, contract.StackPrefix+"/addStack", portalInput{
		"hostName": agentHost, "hostIp": agentIP, "port": fmt.Sprintf("%d", tcpPort), "runUser": "root",
		"groupId": groupID, "workPath": "/opt/hiops", "appModelId": tplID, "amVersion": "1.0.0", "command": []portalInput{},
	}, admin, 200, &agentStackOut)
	identityRequest(t, h, http.MethodPost, contract.StackPrefix+"/addStack", portalInput{
		"hostName": bareHost, "hostIp": bareIP, "port": "9090", "runUser": "root",
		"groupId": groupID, "workPath": "/opt/hiops", "appModelId": tplID, "amVersion": "1.0.0", "command": []portalInput{},
	}, admin, 200, &bareStackOut)
	agentStackID := portalText(agentStackOut, "data")
	bareStackID := portalText(bareStackOut, "data")

	// 4. The stack command runs on the enrolled host and is refused on the other one.
	var agentCmdResp, bareCmdResp map[string]any
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/deploy/stacks/%s/ops/commands/restart/run", agentStackID), nil, admin, 200, &agentCmdResp)
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/deploy/stacks/%s/ops/commands/restart/run", bareStackID), nil, admin, http.StatusUnprocessableEntity, &bareCmdResp)
	if agentCmdResp["receipt"].(map[string]any)["channel"] != "agent" {
		t.Fatalf("expected agent channel for agent stack, got %+v", agentCmdResp)
	}
	if message := fmt.Sprint(bareCmdResp); !strings.Contains(message, "hiops-agent") {
		t.Fatalf("expected the refusal to name hiops-agent, got %+v", bareCmdResp)
	}

	// 5. Run a real hiops-agent and verify DB-configured stack status check executes on the node and updates stack status!
	// Complete any queued runscript target on agentHost first so the real Agent picks up our check immediately.
	execSQL(`UPDATE ops_basic_targets SET status='success',finished_at=now() WHERE node_name=$1`, agentHost)
	agentDir := t.TempDir()
	agentRoot := filepath.Join(agentDir, "state")
	if err := os.MkdirAll(agentRoot, 0700); err != nil {
		t.Fatal(err)
	}
	reportInv := false
	agentCtx, stopAgent := context.WithCancel(ctx)
	defer stopAgent()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx, agent.Options{
			Root:            agentRoot,
			ServerURL:       ts.URL,
			NodeID:          agentNodeID,
			Token:           agentToken,
			PollInterval:    25 * time.Millisecond,
			ReportInventory: &reportInv,
		})
	}()

	var statusResp map[string]any
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/deploy/stacks/%s/ops/status/check", agentStackID), nil, admin, 200, &statusResp)
	stopAgent()
	<-agentDone
	if statusResp["verdict"] != observe.VerdictPassed {
		t.Fatalf("expected DB-configured stack status check to pass on real hiops-agent, got %+v", statusResp)
	}
	var opsView map[string]any
	identityRequest(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/main/deploy/stacks/%s/ops", agentStackID), nil, admin, 200, &opsView)
	if opsView["serviceStatus"] != "normal" || opsView["runningStatus"] != "running" {
		t.Fatalf("expected stack view updated to normal/running, got %+v", opsView)
	}
}

// --- from basic_operations_test.go ---
func TestBasicJobsInstallCollectAndObserveEnrolledNodes(t *testing.T) {
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{
		AdminPassword:  testEnvironmentPassword,
		EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
		Delivery:       wire.Options{CredentialKey: strings.Repeat("4b", 32)},
	})
	if e != nil {
		t.Fatal(e)
	}
	h := historicalHandler(t, s)
	defer closeProjectionScopes(s)
	admin := loginProjectionUser(t, h, "admin")
	envDB := mainEnvDB(t, s)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := envDB.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	contents := bytes.Repeat([]byte("actual exchange file\n"), 110000)
	exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,version,source) VALUES('input','main','main','manual_upload','service.cfg','service.cfg','main/ManualUpload/9/service.cfg','9','ManualUpload')`)
	exec(`INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id) VALUES('main','/main/ManualUpload/9/service.cfg',$1,sha256($1),'initial-admin')`, contents)
	targets := []basicServer{{HostName: "edge1", Address: "192.0.2.31"}, {HostName: "edge2", Address: "节点收发地址"}}
	nodes := []string{"enrolled-1", "enrolled-2"}
	tokens := []string{strings.Repeat("a1", 24), strings.Repeat("2b", 24)}
	roots := []string{t.TempDir(), t.TempDir()}
	const source = "printf 'registered observation %s\\n' \"$label\"\n"
	current := strconv.Itoa(os.Geteuid())
	rules := filepath.Join(t.TempDir(), "operations.json")
	script := filepath.Join(filepath.Dir(rules), "observe.sh")
	if e = os.WriteFile(script, []byte(source), 0600); e != nil {
		t.Fatal(e)
	}
	spec, _ := json.Marshal([]portalInput{{"application": "main", "environment": "staging", "executeUser": current, "sha256": releaseHash([]byte(source)), "scriptType": "shell", "file": script, "parameters": portalInput{"label": "[A-Za-z0-9-]{1,20}"}}})
	if e = os.WriteFile(rules, spec, 0600); e != nil {
		t.Fatal(e)
	}
	for i, host := range targets {
		exec("INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES($1,'main',$2,'staging',$3,$4)", nodes[i], host.HostName, host.Address, releaseHash([]byte(tokens[i])))
	}
	api := httptest.NewServer(h)
	defer api.Close()
	agentCtx, stop := context.WithCancel(t.Context())
	done := make(chan error, 2)
	running := 0
	start := func(i int) {
		running++
		go func() {
			done <- agent.Run(agentCtx, agent.Options{Root: roots[i], ServerURL: api.URL, NodeID: nodes[i], Token: tokens[i], OperationsFile: rules, PollInterval: 15 * time.Millisecond})
		}()
	}
	defer func() {
		stop()
		for i := 0; i < running; i++ {
			select {
			case e := <-done:
				if e != nil {
					t.Error(e)
				}
			case <-time.After(4 * time.Second):
				t.Error("agent did not stop")
			}
		}
	}()
	trueValue := true
	serial := 1
	in := basicJobInput{Name: "归档文件", Type: "sendfile", Mode: &serial, Servers: targets, Parameters: basicParameters{Replace: &trueValue, Mode: "0640", Source: "ManualUpload", Name: "service.cfg", Package: "input", Destination: "/opt/hiops/files/config"}}
	call := func(kind, key string, body basicJobInput, code string) string {
		t.Helper()
		data, _ := json.Marshal(body)
		data = bytes.Replace(data, []byte(`"applyType":0`), []byte(`"applyType":"0"`), 1)
		req := httptest.NewRequest("POST", httpx.LegacyPrefix+"/foundation/api/basicom/"+kind+"/start", bytes.NewReader(data))
		req.AddCookie(admin)
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var out portalInput
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["code"] != code {
			t.Fatalf("%s %d: %s", kind, w.Code, w.Body.String())
		}
		id, _ := out["data"].(string)
		return id
	}
	wait := func(job, status string) portalInput {
		t.Helper()
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		for {
			var result portalInput
			identityRequest(t, h, "GET", httpx.LegacyPrefix+"/foundation/api/basicom/job/log?jobOid="+job, nil, admin, 200, &result)
			data, ok := result["data"].(map[string]any)
			if !ok {
				t.Fatal(result)
			}
			if data["status"] == status {
				return data
			}
			if data["status"] == "fail" {
				t.Fatal(data["taskList"])
			}
			select {
			case <-timer.C:
				t.Fatal("timed out waiting for", job, data)
			case <-time.After(30 * time.Millisecond):
			}
		}
	}
	for _, root := range roots {
		f := filepath.Join(root, "exchange/main/staging/config/service.cfg")
		if e = os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(f, []byte("previous file"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	bad := in
	bad.Servers = append([]basicServer{targets[0]}, basicServer{HostName: "foreign", Address: "192.0.2.100"})
	call("sendfile", "broken", bad, "201")
	var count int
	if e = envDB.QueryRow("SELECT count(*) FROM ops_jobs WHERE job_name=$1", in.Name).Scan(&count); e != nil || count != 0 {
		t.Fatal("partial job escaped rollback", count, e)
	}
	job := call("sendfile", "install", in, "200")
	if id := call("sendfile", "install", in, "200"); id != job {
		t.Fatal("duplicate job", id)
	}
	probe := func(i int) portalInput {
		t.Helper()
		req := httptest.NewRequest("POST", agentproto.OperationPrefix+"claim", nil)
		req.Header.Set("X-Node-ID", nodes[i])
		req.Header.Set("Authorization", "Bearer "+tokens[i])
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var v portalInput
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return v
	}
	if probe(1)["work"] != nil {
		t.Fatal("second serial node could claim early")
	}
	start(1)
	start(0)
	detail := wait(job, "success")
	if len(detail["taskList"].([]any)) != 2 {
		t.Fatal(detail)
	}
	for _, root := range roots {
		name := filepath.Join(root, "exchange/main/staging/config/service.cfg")
		got, e := os.ReadFile(name)
		if e != nil || !bytes.Equal(got, contents) {
			t.Fatal("node bytes mismatch", len(got), e)
		}
		info, e := os.Stat(name)
		if e != nil || info.Mode().Perm() != 0640 {
			t.Fatal(info, e)
		}
		backups, _ := filepath.Glob(name + ".backup-*")
		if len(backups) != 1 {
			t.Fatal(backups)
		}
		old, e := os.ReadFile(backups[0])
		if e != nil || string(old) != "previous file" {
			t.Fatal("backup", e)
		}
	}
	parallel := 0
	in.Mode = &parallel
	in.Type = "pushfile"
	in.Parameters = basicParameters{Path: "/opt/hiops/files/config/service.cfg"}
	for i, root := range roots {
		if e = os.WriteFile(filepath.Join(root, "exchange/main/staging/config/service.cfg"), []byte("node observation "+strconv.Itoa(i)), 0640); e != nil {
			t.Fatal(e)
		}
	}
	job = call("pushfile", "collect", in, "200")
	detail = wait(job, "success")
	tasks := detail["taskList"].([]any)
	if len(tasks) != 1 {
		t.Fatal("expected one parallel task")
	}
	entries := tasks[0].(map[string]any)["taskLogList"].([]any)
	if len(entries) != 2 {
		t.Fatal(entries)
	}
	for _, entry := range entries {
		row := entry.(map[string]any)
		receipt := row["executedResult"].([]any)[0].(map[string]any)
		w := identityRequest(t, h, "POST", software.TransferPrefix+"downLoadFile", portalInput{"tagerFilePath": receipt["message"]}, admin, 200, nil)
		expected := "node observation 0"
		if row["serverName"] == "edge2" {
			expected = "node observation 1"
		}
		if w.Body.String() != expected || receipt["sha256"] != releaseHash([]byte(expected)) {
			t.Fatal("collected file mismatch", receipt)
		}
		for _, suffix := range []string{"", "&type=basement"} {
			w = identityRequest(t, h, "GET", httpx.LegacyPrefix+"/opsSalt/api/salt/downLoadMasterFile?hostName="+row["serverName"].(string)+"&targetFile=/opt/hiops/files/config/service.cfg"+suffix, nil, admin, 200, nil)
			if w.Body.String() != expected {
				t.Fatal("original host download mismatch", w.Body.Len())
			}
		}
	}
	in.Servers = targets[:1]
	in.Type = "runscript"
	in.Parameters = basicParameters{ScriptType: "shell", Script: "hostname"}
	job = call("runscript", "inspect", in, "200")
	detail = wait(job, "success")
	names, e := os.Hostname()
	if e != nil {
		t.Fatal(e)
	}
	logs := detail["taskList"].([]any)[0].(map[string]any)["taskLogList"].([]any)
	if logs[0].(map[string]any)["executedResult"].([]any)[0].(map[string]any)["message"] != names {
		t.Fatal("node did not run registered check", logs)
	}
	in.Parameters.Script = "unregistered-check"
	call("runscript", "unknown", in, "201")
	in.User = current
	in.Parameters = basicParameters{ScriptType: "shell", Script: source, Parameters: []basicScriptParameter{{Key: "label", Value: "service-name"}}}
	call("runscript", "missing-library", in, "201")
	// Blank/NULL script_status ("unconfirmed") must NOT be treated as approved (Issue 12).
	exec("INSERT INTO ops_scripts(id,appid,script_name,type,content,parameters) VALUES('inspection','main','巡检','shell',$1,'[]')", source)
	call("runscript", "unconfirmed-library", in, "201")
	// Configure parameter rule & execute user -> Z5 PUT registers immediately, then wait for node sync.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/ops/scripts/inspection", map[string]any{
		"scriptName":  "巡检",
		"type":        "shell",
		"content":     source,
		"executeUser": current,
		"grade":       "ordinary",
		"paramRules":  map[string]string{"label": "[A-Za-z0-9-]{1,20}"},
	}, admin, 200, nil)
	wantDigest := releaseHash([]byte(source))
	syncDeadline := time.Now().Add(8 * time.Second)
	for {
		var synced bool
		_ = envDB.QueryRow(`SELECT synced_digests ? $1 FROM ops_node_script_sync WHERE node_id=$2`, wantDigest, nodes[0]).Scan(&synced)
		if synced {
			break
		}
		if time.Now().After(syncDeadline) {
			t.Fatal("timed out waiting for enrolled-1 to sync approved inspection script")
		}
		time.Sleep(25 * time.Millisecond)
	}
	job = call("runscript", "registered", in, "200")
	detail = wait(job, "success")
	logs = detail["taskList"].([]any)[0].(map[string]any)["taskLogList"].([]any)
	if logs[0].(map[string]any)["executedResult"].([]any)[0].(map[string]any)["message"] != "registered observation service-name" {
		t.Fatal(logs)
	}
	in.Parameters.Parameters[0].Value = "invalid value!"
	wait(call("runscript", "bad-param", in, "200"), "fail")
	in.Parameters.Parameters[0].Value = "valid"
	// Modifying the approved script resets its approval back to draft, rejecting execution.
	exec("UPDATE ops_scripts SET content='echo updated unapproved script' WHERE id='inspection'")
	call("runscript", "changed-source", in, "201")
	exec("INSERT INTO config_dictionaries(id,namespace,code,parent_code,name,ext_value1) VALUES('d_no_check','platform','no-observation','script_risk_patterns','巡检暂时停用','registered observation')")
	call("runscript", "risk-rule", in, "201")
	in.Type = "pushfile"
	in.Parameters = basicParameters{Path: "/outside/exchange/file"}
	wait(call("pushfile", "outside", in, "200"), "fail")
	in.Parameters.Path = "/opt/hiops/files/config/service.cfg"
	// A target that never sends a receipt must acquire a terminal failure after timeout.
	exec("INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('offline','main','offline','staging','192.0.2.99','offline')")
	in.Servers = []basicServer{{HostName: "offline", Address: "192.0.2.99"}}
	job = call("pushfile", "lost", in, "200")
	exec("UPDATE ops_basic_jobs SET deadline=clock_timestamp()-interval '1 second' WHERE job=$1", job)
	if work, e := s.ExpireBasicJobs(t.Context()); !work || e != nil {
		t.Fatal(work, e)
	}
	wait(job, "fail")
	var other systemEnvironmentView
	identityRequest(t, h, "POST", testSystemEnvironments, portalInput{"name": "其他文件环境", "class": "staging"}, admin, 201, &other)
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": other.ID}, admin, 200, nil)
	var denied portalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/opsSalt/api/salt/downLoadMasterFile?hostName=edge1&targetFile=/opt/hiops/files/config/service.cfg", nil, admin, 200, &denied)
	if denied["code"] != "201" {
		t.Fatal("another environment read the file", denied)
	}
	in.Servers = targets[:1]
	call("pushfile", "wrong-environment", in, "201")
	var foreign catalogNodeCredential
	identityRequest(t, h, "POST", testNativeAPI+"/environments/"+other.ID+"/nodes", portalInput{"name": "edge1", "address": targets[0].Address, "environment": other.DefaultTarget}, admin, 201, &foreign)
	job = call("pushfile", "new-environment", in, "200")
	foreignClaim := func(token string, want int) portalInput {
		t.Helper()
		req := httptest.NewRequest("POST", agentproto.OperationPrefix+"claim", nil)
		req.Header.Set("X-Node-ID", foreign.ID)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var value portalInput
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &value) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return value
	}
	foreignClaim(tokens[0], 401)
	w := foreignClaim(foreign.Token, 200)["work"].(map[string]any)
	if w["kind"] != "pushfile" || w["application"] != other.ID || w["environment"] != other.DefaultTarget {
		t.Fatal("wrong environment work", job, w["application"])
	}
}

// --- from execution_records_and_approval_test.go ---
func TestExecutionRecordsAndUnifiedApprovalPoliciesPostgres(t *testing.T) {
	s, h := previousProjection(t, Options{
		Delivery: wire.Options{CredentialKey: strings.Repeat("49", 32)},
	})
	db := s.DB

	admin := loginProjectionUser(t, h, "admin")
	opUser := grantProjectionUser(t, h, admin, "main", "p409-op", "operator")
	opCookie := loginProjectionUser(t, h, opUser.Username)
	admin2User := grantProjectionUser(t, h, admin, "main", "p409-admin2", "admin")
	admin2Cookie := loginProjectionUser(t, h, admin2User.Username)
	viewer := grantProjectionUser(t, h, admin, "main", "p409-viewer", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)

	doJSON := func(method, path string, body any, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, "https://hiops.local"+path, bytes.NewReader(raw))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// =========================================================================
	// 1. Unified Execution Records View across all 5 execution types (方案 6.7)
	// =========================================================================
	now := time.Now().UTC().Truncate(time.Second)
	tOld := now.Add(-48 * time.Hour)
	tMid := now.Add(-2 * time.Hour)
	tNew := now.Add(-10 * time.Minute)

	// Seed one record in each of the 5 execution tables/domains.
	envDB := mainEnvDB(t, s)
	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := envDB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	bodyBytes := []byte("exec-view-payload")
	execSQL(`INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES('exec-ops-1','巡检脚本作业','main','runscript','success','{}',60,0,'initial-admin','initial-admin',$1,$1,$1)`, tOld)
	execSQL(`INSERT INTO ops_job_logs(id,job_oid,running_log,created_date,created_by)
 VALUES('exec-ops-1','exec-ops-1','[{"taskType":"done","message":"ok"}]',$1,'initial-admin')`, tOld)
	execSQL(`INSERT INTO deploy_stacks(family,id,payload)
 VALUES('dp_appmodel_job_t','exec-stack-1',jsonb_build_object(
  'jobId','exec-stack-1','jobName','支付堆栈部署','amName','pay-template','appId','main',
  'targetEnvironment','staging','status','fail','createBy','initial-admin','createDate',$1::text
 ))`, tMid.Format("2006-01-02 15:04:05"))
	execSQL(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body)
 VALUES('exec-art-1','main','main','release','billing-svc','1.2.3','billing.bin',$1,octet_length($2::bytea),'inline','inline://exec-art-1','Release',$2::bytea)`, releaseHash(bodyBytes), bodyBytes)
	execSQL(`INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version)
 VALUES('exec-cfg-1','main','main','staging','staging','billing.conf','release',1),
       ('exec-cfg-prod','main','main','production','production','billing-prod.conf','release',1)`)
	execSQL(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding)
 VALUES('exec-cfg-1',1,'exec-cfgv-1',convert_to('PORT=8080','UTF8'),'utf8'),
       ('exec-cfg-prod',1,'exec-cfgv-prod',convert_to('PORT=8443','UTF8'),'utf8')`)
	execSQL(`INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,operation,requested_by,request_hash,created_at)
 VALUES('exec-rel-1','main','账单灰度发布','billing-svc','staging','exec-art-1','billing-svc','1.2.3','billing.bin',$1,octet_length($2::bytea),'exec-cfgv-1','PORT=8080',$1,'running','deploy','initial-admin','exec-rel-hash',$3)`, releaseHash(bodyBytes), bodyBytes, tNew)
	execSQL(`INSERT INTO delivery_projects(id,name,version) VALUES('exec-proj-1','核心交付工程','2.0.0')`)
	execSQL(`INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor,state,started)
 VALUES('exec-eng-1','exec-proj-1','singleTaskId_exec-svc-1','deploy','M1','initial-admin','fail',$1)`, tNew)
	execSQL(`INSERT INTO flow_templates(project_id,id,name,revision) VALUES('main','exec-flow-tpl','夜间编排',1)`)
	execSQL(`INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('main','exec-flow-tpl',1,'{"name":"夜间编排","steps":[]}'::jsonb)`)
	execSQL(`INSERT INTO flow_runs(project_id,id,template,revision,owner_id,state,intent_key,fingerprint,created_at)
 VALUES('main','exec-flow-1','exec-flow-tpl',1,'initial-admin','succeeded','ik-exec-1','fp-exec-1',$1)`, tNew)

	var allExec struct {
		Items            []executions.ExecutionRecordView  `json:"items"`
		Total            int                               `json:"total"`
		CountsByType     map[string]int                    `json:"countsByType"`
		StatusDictionary []executions.ExecutionStatusEntry `json:"statusDictionary"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions", nil, viewerCookie, 200, &allExec)
	if allExec.Total != 5 || len(allExec.StatusDictionary) != 11 {
		t.Fatalf("expected 5 unified execution records across 5 types and 11 statuses, got total=%d statuses=%d counts=%+v", allExec.Total, len(allExec.StatusDictionary), allExec.CountsByType)
	}
	for _, typ := range []string{executions.ExecTypeOpsJob, executions.ExecTypeDeployStack, executions.ExecTypeRelease, executions.ExecTypeEngineeringRun, executions.ExecTypeWorkflowRun} {
		if allExec.CountsByType[typ] != 1 {
			t.Fatalf("expected count=1 for type %s, got %+v", typ, allExec.CountsByType)
		}
	}

	// Filter by type.
	var byType struct {
		Items []executions.ExecutionRecordView `json:"items"`
		Total int                              `json:"total"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?type=ops_job,release", nil, viewerCookie, 200, &byType)
	if byType.Total != 2 {
		t.Fatalf("expected 2 records for ops_job,release, got %+v", byType)
	}

	// Filter by normalized status=failed (catches both deploy_stack 'fail' and engineering_run 'fail').
	var byStatus struct {
		Items []executions.ExecutionRecordView `json:"items"`
		Total int                              `json:"total"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?status=failed", nil, viewerCookie, 200, &byStatus)
	if byStatus.Total != 2 {
		t.Fatalf("expected 2 failed records across engines, got %+v", byStatus)
	}

	// Filter by time window (excludes 48h-old ops_job).
	var byTime struct {
		Total int `json:"total"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?from="+tMid.Add(-time.Minute).Format(time.RFC3339), nil, viewerCookie, 200, &byTime)
	if byTime.Total != 4 {
		t.Fatalf("expected 4 recent records since tMid, got %d", byTime.Total)
	}

	// Filter by object.
	var byObj struct {
		Items []executions.ExecutionRecordView `json:"items"`
		Total int                              `json:"total"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?object=billing-svc", nil, viewerCookie, 200, &byObj)
	if byObj.Total != 1 || byObj.Items[0].ID != "exec-rel-1" {
		t.Fatalf("expected billing-svc release match, got %+v", byObj)
	}

	// 按主机筛选：看执行目标，不看名称里有没有主机名；名称相近的 web-10 不算进 web-1。
	execSQL(`INSERT INTO cmdb_instances(kind,id,payload) VALUES
 ('cmdb_host_t','exec-host-1','{"id":"exec-host-1","host_name":"web-1","host_innerip":"10.9.0.1"}'),
 ('cmdb_host_t','exec-host-10','{"id":"exec-host-10","host_name":"web-10","host_innerip":"10.9.0.10"}')`)
	execSQL(`INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date) VALUES('exec-ops-1-t','exec-ops-1','success','runscript',1,60,$1)`, tOld)
	execSQL(`INSERT INTO ops_task_hosts(task_oid,host_name) VALUES('exec-ops-1-t','web-10')`)
	execSQL(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('exec-node-1','main','web-1','staging','10.9.0.1','')`)
	execSQL(`INSERT INTO release_tasks(id,release_id,node_id,node_name) VALUES('exec-rel-1-t','exec-rel-1','exec-node-1','web-1')`)
	for host, want := range map[string]string{"exec-host-1": "exec-rel-1", "exec-host-10": "exec-ops-1"} {
		var onHost struct {
			Items []executions.ExecutionRecordView `json:"items"`
			Total int                              `json:"total"`
		}
		identityRequest(t, h, "GET", "/api/v1/environments/main/executions?host="+host, nil, viewerCookie, 200, &onHost)
		if onHost.Total != 1 || onHost.Items[0].ID != want {
			t.Fatalf("host=%s want only %s, got %+v", host, want, onHost)
		}
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?host=nobody", nil, viewerCookie, 404, nil)

	// Detail endpoint resolves every single type cleanly.
	for _, probe := range []struct{ typ, id string }{
		{executions.ExecTypeOpsJob, "exec-ops-1"},
		{executions.ExecTypeDeployStack, "exec-stack-1"},
		{executions.ExecTypeRelease, "exec-rel-1"},
		{executions.ExecTypeEngineeringRun, "exec-eng-1"},
		{executions.ExecTypeWorkflowRun, "exec-flow-1"},
	} {
		var det map[string]any
		identityRequest(t, h, "GET", "/api/v1/environments/main/executions/"+probe.typ+"/"+probe.id, nil, viewerCookie, 200, &det)
		if det["id"] != probe.id || det["type"] != probe.typ {
			t.Fatalf("unexpected detail for %s/%s: %+v", probe.typ, probe.id, det)
		}
	}

	// =========================================================================
	// 2. Direct Deploy Paths & Retired Change-Plan Write Endpoints (Z4 / Z7)
	// =========================================================================
	execSQL(`INSERT INTO env_targets(project_id,slug,name,protected) VALUES('main','production','生产',true)
 ON CONFLICT(project_id,slug) DO UPDATE SET protected=true`)
	execSQL(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen) VALUES
  ('p409-prod-node','main','prod-host-01','production','10.49.0.10',$1,now()),
  ('p409-stg-node','main','stg-host-01','staging','10.49.0.20',$2,now())`, releaseHash([]byte("tok-prod-p409")), releaseHash([]byte("tok-stg-p409")))

	// Z7: change-plan write endpoints are retired (404); read-only GET /changes remains (200).
	chgCreateRec := doJSON("POST", "/api/v1/environments/main/changes", changeSpec{
		Name:            "生产保护目标变更单",
		Application:     "billing-svc",
		Environment:     "production",
		ArtifactID:      "exec-art-1",
		ConfigVersionID: "exec-cfgv-prod",
		Rationale:       "P4-09 受保护目标变更验收",
		Acceptance:      "部署完成且运行正常",
		Batches:         [][]string{{"p409-prod-node"}},
	}, opCookie, map[string]string{"Idempotency-Key": "p409-chg-1"})
	if chgCreateRec.Code != 404 {
		t.Fatalf("Z7: expected POST /changes to return 404, got HTTP %d %s", chgCreateRec.Code, chgCreateRec.Body.String())
	}
	if rec := doJSON("PATCH", "/api/v1/environments/main/changes/c-retired", map[string]any{"rationale": "retired"}, opCookie, nil); rec.Code != 404 {
		t.Fatalf("Z7: expected PATCH /changes/{id} to return 404, got HTTP %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON("POST", "/api/v1/environments/main/changes/c-retired/actions", map[string]any{
		"action": "approve", "reason": "retired", "revision": 1,
	}, admin, map[string]string{"Idempotency-Key": "p409-chg-approve"}); rec.Code != 404 {
		t.Fatalf("Z7: expected POST /changes/{id}/actions to return 404, got HTTP %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON("GET", "/api/v1/environments/main/changes", nil, viewerCookie, nil); rec.Code != 200 {
		t.Fatalf("Z7: expected read-only GET /changes to return 200, got HTTP %d %s", rec.Code, rec.Body.String())
	}

	// Path 1 (Release): direct release targeting "production" succeeds without a change plan.
	relOK := doJSON("POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "direct-prod-release", "application": "billing-svc", "environment": "production",
		"artifactId": "exec-art-1", "configVersionId": "exec-cfgv-prod", "nodeIds": []string{"p409-prod-node"},
	}, opCookie, map[string]string{"Idempotency-Key": "p409-prod-direct-rel"})
	if relOK.Code != 201 {
		t.Fatalf("expected direct release targeting production to succeed (201) under Z4/Z7, got HTTP %d: %s", relOK.Code, relOK.Body.String())
	}

	// Path 2 (Deploy Stack): create a simple deploy template and deploy directly to "production" without changePlanId.
	saveTplRec := doJSON("POST", contract.Prefix+"/save", map[string]any{
		"amName": "protected-tpl", "amVersion": "1.0", "amType": "app", "share": "N",
		"steps": []map[string]any{{"stepType": "startStep", "stepName": "继续部署"}},
	}, admin, nil)
	var saveTplOut map[string]any
	_ = json.Unmarshal(saveTplRec.Body.Bytes(), &saveTplOut)
	if saveTplOut["code"] != "200" {
		t.Fatalf("failed to create deploy template: %s", saveTplRec.Body.String())
	}
	tplID := saveTplOut["data"].(string)

	stackOK := doJSON("POST", contract.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "prod-stack-direct", "amId": tplID, "regions": "global", "timeOut": "60",
		"targetEnvironment": "production",
	}, admin, nil)
	var stackOKOut map[string]any
	_ = json.Unmarshal(stackOK.Body.Bytes(), &stackOKOut)
	if stackOKOut["code"] != "200" {
		t.Fatalf("expected deployApp targeting production without change plan to succeed under Z4/Z7, got: %s", stackOK.Body.String())
	}

	// Path 3 (Delivery Engineering Service Deploy): template deploy targeting "production" succeeds directly without changePlanId.
	if _, err := envDB.Exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('p409-svc-prod','exec-proj-1',$1,'prod-svc','protected-tpl','main','appDeploy','M1',1,'suspend',$2)`, tplID, `{"id":"`+tplID+`","appid":"main","deployMode":"template","targetEnvironment":"production"}`); err != nil {
		t.Fatal(err)
	}
	engOK := doJSON("POST", engineeringAPI+"/start/deploy/single?projectId=exec-proj-1&deployLevel=M1&id=p409-svc-prod", nil, admin, nil)
	var engOKOut map[string]any
	_ = json.Unmarshal(engOK.Body.Bytes(), &engOKOut)
	if engOKOut["code"] != "200" {
		t.Fatalf("expected engineering template deploy targeting production without change plan to succeed under Z4/Z7: %s", engOK.Body.String())
	}

	// =========================================================================
	// 3. Delivery Service Deploy Mode ("template" vs "release") (方案 6.7)
	// =========================================================================
	if _, err := envDB.Exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('p409-svc-mode','exec-proj-1',$1,'mode-svc','protected-tpl','main','appDeploy','M1',1,'suspend','{"id":"`+tplID+`","appid":"main"}')`, tplID); err != nil {
		t.Fatal(err)
	}
	// Viewer cannot change deploy mode.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "template",
	}, viewerCookie, 403, nil)
	// Missing goRelease for release mode -> 422 VALIDATION_FAILED with field errors (G05).
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "release",
	}, opCookie, 422, nil)
	// Valid release mode -> 200, persisted with deployMode="release".
	var modeOut map[string]any
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "release",
		"goRelease": map[string]any{
			"name": "delivery-go-release", "application": "billing-svc", "environment": "staging",
			"artifactId": "exec-art-1", "configVersionId": "exec-cfgv-1", "nodeIds": []string{"p409-stg-node"},
		},
	}, opCookie, 200, &modeOut)
	if modeOut["deployMode"] != "release" {
		t.Fatalf("expected deployMode=release, got %+v", modeOut)
	}
	// Run engineering release deploy via queue + worker -> creates real relay_releases row!
	engRelRec := doJSON("POST", engineeringAPI+"/start/deploy/single?projectId=exec-proj-1&deployLevel=M1&id=p409-svc-mode", nil, admin, nil)
	var engRelOut map[string]any
	_ = json.Unmarshal(engRelRec.Body.Bytes(), &engRelOut)
	if engRelOut["code"] != "200" {
		t.Fatalf("engineering release-mode start failed: %s", engRelRec.Body.String())
	}
	// Step worker twice to process pending engineering items (first may be p409-svc-prod, second p409-svc-mode).
	for range 4 {
		worked, err := s.ProcessEngineering(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			break
		}
	}
	var createdRelCount int
	if err := db.QueryRow(`SELECT count(*) FROM release_records WHERE name='delivery-go-release' AND project_id='main'`).Scan(&createdRelCount); err != nil || createdRelCount != 1 {
		t.Fatalf("expected engineering release-mode deploy to create relay_releases row, count=%d err=%v", createdRelCount, err)
	}
	// While the engineering release is still executing, changing deploy mode must be rejected (409).
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "template",
	}, opCookie, 409, nil)
	// Finish the release so the engineering item completes, then switch back to template mode cleanly.
	if _, err := db.Exec(`UPDATE release_records SET status='succeeded' WHERE name='delivery-go-release' AND project_id='main'`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`UPDATE delivery_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE service='p409-svc-mode'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProcessEngineering(t.Context()); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "template",
	}, opCookie, 200, &modeOut)
	if modeOut["deployMode"] != "template" {
		t.Fatalf("expected deployMode=template, got %+v", modeOut)
	}

	// =========================================================================
	// 4. Retired Approval Policies (404) & Direct Execution Across All 5 Ops Paths (Z4 / Z7)
	// =========================================================================
	identityRequest(t, h, "GET", "/api/v1/environments/main/approval-policies", nil, admin, 404, nil)
	for _, op := range []string{"file.dispatch", "file.collect", "command.run", "template.script", "stack.command"} {
		identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-policies/"+op, map[string]any{
			"enabled": true, "ttlHours": 24,
		}, admin, 404, nil)
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "command.run", "resource": "stg-host-01", "reason": "retired",
	}, opCookie, 404, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/ord-1/decision", map[string]any{
		"action": "approve", "reason": "retired",
	}, admin, 404, nil)

	// Seed approved script + file in unified software_artifacts + transfer_file + stack for ops/deploy tests.
	const approvedScript = "echo p409-approved-ok"
	execSQL(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,source)
 VALUES('p409-file','main','main','repository','demo.cfg','demo.cfg','main/demo.cfg','S3File')`)
	execSQL(`INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
 VALUES('main','/main/demo.cfg',convert_to('cfg=1','UTF8'),sha256(convert_to('cfg=1','UTF8')),'initial-admin')`)
	approvedDigest := releaseHash([]byte(approvedScript))
	execSQL(`INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status,created_by,created_date,approved_by,approved_at)
 VALUES('p409-script-1','main','p409-ok','shell',$1,$2,'approved','initial-admin',now(),'initial-admin',now())`, approvedScript, approvedDigest)
	execSQL(`INSERT INTO ops_node_script_sync(node_id,project_id,node_name,synced_revision,synced_digests)
 SELECT id, project_id, name, 1, jsonb_build_array($1::text) FROM node_agents WHERE project_id='main'`, approvedDigest)

	// The original endpoints must reject authenticated writes. Exercise the
	// corresponding operations through the real environment API without orders.
	current := s.Handler(nil)
	// Advertise collection support by an authenticated agent poll.
	endpoint := httptest.NewServer(current)
	t.Cleanup(endpoint.Close)
	peer := transport.Client{Base: endpoint.URL, HTTP: endpoint.Client(), Opts: transport.Options{NodeID: "p409-stg-node", Token: "tok-stg-p409"}}
	if _, err := peer.Claim(t.Context()); err != nil {
		t.Fatal("staging heartbeat failed")
	}
	headers := http.Header{}
	headers.Set("X-HiOPS-Collection", "exchange-user-v1")
	headers.Set("X-HiOPS-Collection-User", sampleproduct.CurrentOSUser(t))
	resp, err := peer.RequestHeaders(t.Context(), "POST", agentproto.OperationPrefix+"claim", "", nil, headers)
	if err != nil {
		t.Fatal("capability claim failed")
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("collection claim %d", resp.StatusCode)
	}
	storage := sampleproduct.NewCollectionStore(t)
	var saved struct {
		ID       string
		Revision int
	}
	identityRequest(t, current, "POST", "/api/v1/system/integrations/object-stores", storage.Form("main", "collect"), admin, 201, &saved)
	const env = "/api/v1/environments/main"
	identityRequest(t, current, "PUT", env+"/integrations/storage-bindings/file_collect", map[string]any{"storeId": saved.ID, "revision": 0, "storeRevision": saved.Revision}, admin, 200, nil)
	for _, entry := range []struct {
		old, path string
		input     map[string]any
	}{
		{"sendfile", "file-dispatch", map[string]any{"name": "p409-send", "path": "/opt/hiops/files/demo.cfg", "content": "cfg=1", "mode": 0644, "executeUser": "root"}},
		{"pushfile", "file-collect", map[string]any{"name": "p409-collect", "path": "/opt/hiops/files/demo.log"}},
		{"runscript", "commands", map[string]any{"name": "p409-cmd", "scriptName": "p409-ok", "scriptDigest": approvedDigest, "scriptType": "shell", "timeout": 300, "executeUser": "root"}},
	} {
		entry.input["hosts"] = []string{"stg-host-01"}
		path := env + "/ops/" + entry.path
		identityRequest(t, current, "POST", httpx.LegacyPrefix+"/foundation/api/basicom/"+entry.old+"/start", entry.input, opCookie, 404, nil)
		identityRequest(t, current, "POST", path, entry.input, viewerCookie, 403, nil)
		var run, persisted execution.Run
		identityRequest(t, current, "POST", path, entry.input, opCookie, http.StatusAccepted, &run)
		if run.ID == "" || run.Status == execution.StatusFailed || run.EnvID != "main" || run.Actor != opUser.ID || run.Kind != execution.KindOpsJob {
			t.Fatalf("%s invalid accepted execution: %s %s %s", entry.path, run.ID, run.Status, run.ErrorMessage)
		}
		identityRequest(t, current, "GET", env+"/executions/"+run.ID, nil, opCookie, 200, &persisted)
		if persisted.ID != run.ID || persisted.Name != entry.input["name"] || persisted.Actor != opUser.ID || persisted.EnvID != run.EnvID || persisted.Status != run.Status {
			t.Fatalf("%s execution was not preserved", entry.path)
		}
	}

	// Path 4d: template.script
	scriptTplRec := doJSON("POST", contract.Prefix+"/save", map[string]any{
		"amName": "p409-script-tpl", "amVersion": "1.0", "amType": "app", "share": "N",
		"steps": []map[string]any{{
			"stepType": "script", "stepName": "执行脚本", "scriptType": "shell",
			"script": approvedScript, "execUser": "root", "hosts": []string{"stg-host-01"},
		}},
	}, admin, nil)
	var scriptTplOut map[string]any
	_ = json.Unmarshal(scriptTplRec.Body.Bytes(), &scriptTplOut)
	if scriptTplOut["code"] != "200" {
		t.Fatalf("failed to create script template: %s", scriptTplRec.Body.String())
	}
	scriptTplID := scriptTplOut["data"].(string)
	var tplScriptOut map[string]any
	tplScriptOK := doJSON("POST", contract.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "tpl-script-ok", "amId": scriptTplID, "regions": "global", "timeOut": "60",
	}, opCookie, nil)
	_ = json.Unmarshal(tplScriptOK.Body.Bytes(), &tplScriptOut)
	if tplScriptOut["code"] != "200" {
		t.Fatalf("expected template script step without approval order to succeed under Z4/Z7: %s", tplScriptOK.Body.String())
	}

	// Path 4e: stack.command
	identityRequest(t, h, "PUT", "/api/v1/environments/main/deploy/templates/"+scriptTplID+"/stack-ops?version=1.0", map[string]any{
		"commands": []map[string]any{{
			"commandName": "reload-svc", "scriptId": "p409-script-1", "execUser": "root", "timeoutSeconds": 60,
		}},
	}, admin, 200, nil)
	if _, err := envDB.Exec(`INSERT INTO deploy_stack_entries(id,payload)
 VALUES('p409-stack-1',jsonb_build_object(
  'stackId','p409-stack-1','appId','main','appModelId',$1::text,'amVersion','1.0','hostName','stg-host-01','hostIp','10.49.0.20','runUser','root'
 ))`, scriptTplID); err != nil {
		t.Fatal(err)
	}
	var stackCmdOut map[string]any
	stackCmdOK := doJSON("POST", contract.StackPrefix+"/deployStack", map[string]any{
		"stackId": "p409-stack-1", "exceType": "reload-svc",
	}, admin2Cookie, nil)
	_ = json.Unmarshal(stackCmdOK.Body.Bytes(), &stackCmdOut)
	if stackCmdOut["code"] != "200" {
		t.Fatalf("expected stack command without approval order to succeed under Z4/Z7: %s", stackCmdOK.Body.String())
	}
}

func TestProtectedTargetActualHostEnforcementAcrossAllDeployPaths(t *testing.T) {
	s, h := previousProjection(t, Options{
		Delivery: wire.Options{CredentialKey: strings.Repeat("51", 32)},
	})
	db := s.DB
	admin := loginProjectionUser(t, h, "admin")
	opUser := grantProjectionUser(t, h, admin, "main", "p10-op", "operator")
	opCookie := loginProjectionUser(t, h, opUser.Username)

	doJSON := func(method, path string, body any, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	envDB := mainEnvDB(t, s)
	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := envDB.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	_ = db

	// Ensure environment main has unprotected default target "staging", change_approval_required=false,
	// and protected target "production".
	execSQL(`UPDATE env_environments SET environment_default_target='staging', default_target_protected=false, change_approval_required=false WHERE id='main'`)
	execSQL(`INSERT INTO env_targets(project_id,slug,name,protected) VALUES
	  ('main','staging','预发布',false),
	  ('main','production','生产',true)
	 ON CONFLICT(project_id,slug) DO UPDATE SET protected=excluded.protected`)
	execSQL(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen) VALUES
	  ('p10-prod-node','main','prod-srv-1','production','10.10.1.10',$1,now()),
	  ('p10-stg-node','main','stg-srv-1','staging','10.10.1.20',$2,now())`, releaseHash([]byte("p10-tok-prod")), releaseHash([]byte("p10-tok-stg")))
	execSQL(`INSERT INTO env_apps(project_id,slug,name) VALUES('main','pay-svc','支付服务') ON CONFLICT DO NOTHING`)
	execSQL(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body)
	 VALUES('p10-art-1','main','main','release','pay-svc','1.0.0','pay.bin',$1,12,'inline','inline://p10-art-1','Release','pay-binary-1')`,
		releaseHash([]byte("pay-binary-1")))
	execSQL(`INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES
	  ('p10-cfg-stg','main','main','staging','staging','app.env','release',1),
	  ('p10-cfg-prod','main','main','production','production','app.env','release',1)`)
	execSQL(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES
	  ('p10-cfg-stg',1,'p10-cfgv-stg',convert_to('ENV=staging','UTF8'),'utf8'),
	  ('p10-cfg-prod',1,'p10-cfgv-prod',convert_to('ENV=production','UTF8'),'utf8')`)

	// Register an approved script for deploy template script steps.
	scriptBody := "#!/bin/sh\necho deploy-ok\n"
	execSQL(`INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,execute_user,script_status,approved_by,approved_at)
	 VALUES('p10-script-1','main','p10-deploy-script','sh',$1,$2,'root','approved','admin',now())`, scriptBody, releaseHash([]byte(scriptBody)))

	// Create a deploy template targeting prod-srv-1 (belongs to protected production).
	saveTpl := doJSON("POST", contract.Prefix+"/save", map[string]any{
		"amName": "p10-prod-script-tpl", "amVersion": "1.0", "amType": "app", "share": "N",
		"steps": []map[string]any{{
			"stepType": "script", "stepName": "执行部署脚本", "scriptType": "sh",
			"scriptId": "p10-script-1", "script": scriptBody, "execUser": "root", "hostInfos": "${targets}",
		}},
	}, admin, nil)
	var saveTplOut map[string]any
	_ = json.Unmarshal(saveTpl.Body.Bytes(), &saveTplOut)
	if saveTplOut["code"] != "200" {
		t.Fatalf("save prod template failed: %s", saveTpl.Body.String())
	}
	prodTplID := saveTplOut["data"].(string)

	prodHostInputs := []map[string]any{{
		"key": "targets", "type": "hosts",
		"value": []map[string]any{{"hostName": "prod-srv-1", "ip": "10.10.1.10"}},
	}}

	foreignHostInputs := []map[string]any{{
		"key": "targets", "type": "hosts",
		"value": []map[string]any{{"hostName": "foreign-srv-99", "ip": "10.99.9.99"}},
	}}
	// Seed a disabled node in main to verify disabled host rejection across paths.
	execSQL(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,disabled_at) VALUES
	  ('p10-disabled-node','main','disabled-srv-1','staging','10.10.1.30',$1,now())`, releaseHash([]byte("p10-tok-dis")))

	// 1. deployApp: active env host executes directly WITHOUT change plan; foreign host REJECTED!
	var out map[string]any
	rec := doJSON("POST", contract.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "z4-prod-direct", "amId": prodTplID, "regions": "global", "timeOut": "60",
		"inputParams": prodHostInputs,
	}, admin, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["code"] != "200" {
		t.Fatalf("expected deployApp to active env host without change plan to succeed under Z4, got %s", rec.Body.String())
	}
	rec = doJSON("POST", contract.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "z4-foreign-host", "amId": prodTplID, "regions": "global", "timeOut": "60",
		"inputParams": foreignHostInputs,
	}, admin, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["code"] == "200" || !strings.Contains(portalText(out, "msg"), "不属于当前环境") {
		t.Fatalf("expected deployApp targeting foreign host to be rejected, got %s", rec.Body.String())
	}

	// 2. deployGroup: active env host executes directly WITHOUT change plan; foreign host REJECTED!
	saveGrp := doJSON("POST", contract.GroupPrefix+"/save", map[string]any{
		"groupName": "p10-prod-group", "groupVersion": "1.0", "serviceName": "pay-svc", "microService": "pay-svc", "defaultFlageId": "global",
		"amMembers": []map[string]any{{"amId": prodTplID, "aliaName": "m1"}},
	}, admin, nil)
	var saveGrpOut map[string]any
	_ = json.Unmarshal(saveGrp.Body.Bytes(), &saveGrpOut)
	if saveGrpOut["code"] != "200" {
		t.Fatalf("save group failed: %s", saveGrp.Body.String())
	}
	queryGrp := doJSON("POST", contract.GroupPrefix+"/query", map[string]any{"groupName": "p10-prod-group"}, admin, nil)
	var queryGrpOut map[string]any
	_ = json.Unmarshal(queryGrp.Body.Bytes(), &queryGrpOut)
	grpList, _ := queryGrpOut["data"].([]any)
	if len(grpList) == 0 {
		t.Fatalf("query group failed: %s", queryGrp.Body.String())
	}
	groupID := grpList[0].(map[string]any)["id"].(string)
	// Mark prior deployApp job terminal so Issue 26b same-target mutual exclusion allows deployGroup test.
	execSQL(`UPDATE deploy_stacks SET payload=jsonb_set(payload,'{status}','"success"') WHERE family='dp_appmodel_job_t'`)
	rec = doJSON("POST", contract.GroupPrefix+"/deploy", map[string]any{
		"groupId": groupID, "jobName": "z4-group-direct", "timeout": "60",
		"inputParams": prodHostInputs,
	}, admin, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["code"] != "200" {
		t.Fatalf("expected deployGroup to active env host without change plan to succeed under Z4, got %s", rec.Body.String())
	}
	rec = doJSON("POST", contract.GroupPrefix+"/deploy", map[string]any{
		"groupId": groupID, "jobName": "z4-group-foreign", "timeout": "60",
		"inputParams": foreignHostInputs,
	}, admin, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["code"] == "200" || !strings.Contains(portalText(out, "msg"), "不属于当前环境") {
		t.Fatalf("expected deployGroup targeting foreign host to be rejected, got %s", rec.Body.String())
	}

	// 3. Engineering template deploy: active env host succeeds WITHOUT change plan; foreign host REJECTED!
	execSQL(`INSERT INTO delivery_projects(id,name,version) VALUES('p10-proj','P10 工程','1.0.0') ON CONFLICT DO NOTHING`)
	execSQL(`INSERT INTO delivery_project_schedules(project_id,run_type) VALUES('p10-proj','suspend') ON CONFLICT DO NOTHING`)
	engParamOK, _ := json.Marshal(map[string]any{
		"id": prodTplID, "appid": "main", "deployMode": "template",
		"serviceConfig": prodHostInputs,
	})
	execSQL(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
	 VALUES('p10-eng-ok','p10-proj',$1,'pay-svc','p10-prod-script-tpl','main','appDeploy','M1',1,'suspend',$2)`, prodTplID, string(engParamOK))
	rec = doJSON("POST", engineeringAPI+"/start/deploy/single?projectId=p10-proj&deployLevel=M1&id=p10-eng-ok", nil, admin, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["code"] != "200" {
		t.Fatalf("expected engineering template deploy to active env host without change plan to succeed, got %s", rec.Body.String())
	}
	engParamForeign, _ := json.Marshal(map[string]any{
		"id": prodTplID, "appid": "main", "deployMode": "template",
		"serviceConfig": foreignHostInputs,
	})
	execSQL(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
	 VALUES('p10-eng-foreign','p10-proj',$1,'pay-svc','p10-prod-script-tpl','main','appDeploy','M1',1,'suspend',$2)`, prodTplID, string(engParamForeign))
	rec = doJSON("POST", engineeringAPI+"/start/deploy/single?projectId=p10-proj&deployLevel=M1&id=p10-eng-foreign", nil, admin, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["code"] == "200" {
		t.Fatalf("expected engineering template deploy targeting foreign host to fail, got %s", rec.Body.String())
	}

	// 4. Direct production release: succeeds WITHOUT change plan (Migration v157 drops relay_production_change trigger!),
	// while disabled or foreign host is rejected with 422!
	relOK := doJSON("POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "z4-prod-direct-rel", "application": "pay-svc", "environment": "production",
		"artifactId": "p10-art-1", "configVersionId": "p10-cfgv-prod", "nodeIds": []string{"p10-prod-node"},
	}, opCookie, map[string]string{"Idempotency-Key": "z4-rel-prod-ok"})
	if relOK.Code != 201 {
		t.Fatalf("expected direct production release without change plan to succeed (201), got HTTP %d: %s", relOK.Code, relOK.Body.String())
	}
	relDis := doJSON("POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "z4-dis-rel", "application": "pay-svc", "environment": "staging",
		"artifactId": "p10-art-1", "configVersionId": "p10-cfgv-stg", "nodeIds": []string{"p10-disabled-node"},
	}, opCookie, map[string]string{"Idempotency-Key": "z4-rel-dis"})
	if relDis.Code != 422 {
		t.Fatalf("expected release targeting disabled host to fail (422), got HTTP %d: %s", relDis.Code, relDis.Body.String())
	}

	// 5. Workflows & Schedules: disabled host rejected (422); active host succeeds, and disabling host mid-flight blocks run!
	badFlow := doJSON("POST", "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "disabled-host-flow",
			"steps": []map[string]any{{
				"key": "deploy", "kind": "deploy", "after": []string{},
				"release": map[string]any{
					"name": "wf-deploy", "application": "pay-svc", "environment": "staging",
					"artifactId": "p10-art-1", "configVersionId": "p10-cfgv-stg", "nodeIds": []string{"p10-disabled-node"},
				},
			}},
		},
	}, opCookie, nil)
	if badFlow.Code != 422 {
		t.Fatalf("expected workflow template targeting disabled node to be rejected (422), got HTTP %d: %s", badFlow.Code, badFlow.Body.String())
	}
	var savedFlow struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	okFlow := doJSON("POST", "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "valid-staging-flow",
			"steps": []map[string]any{{
				"key": "deploy", "kind": "deploy", "after": []string{},
				"release": map[string]any{
					"name": "wf-deploy", "application": "pay-svc", "environment": "staging",
					"artifactId": "p10-art-1", "configVersionId": "p10-cfgv-stg", "nodeIds": []string{"p10-stg-node"},
				},
			}},
		},
	}, opCookie, nil)
	if okFlow.Code != 200 && okFlow.Code != 201 {
		t.Fatalf("expected valid staging workflow template to save, got HTTP %d: %s", okFlow.Code, okFlow.Body.String())
	}
	_ = json.Unmarshal(okFlow.Body.Bytes(), &savedFlow)

	start := time.Now().UTC().Add(time.Hour).Truncate(time.Minute)
	badSched := doJSON("POST", "/api/v1/environments/main/schedules", scheduleInput{
		Name: "sched-disabled-node", TemplateID: savedFlow.ID, Revision: savedFlow.Revision,
		Kind: "once", Timezone: "UTC", LocalStart: start.Format(scheduleLocalLayout), MissedPolicy: "latest",
		Bindings: map[string]scheduleBinding{"deploy": {NodeIDs: []string{"p10-disabled-node"}}},
	}, opCookie, map[string]string{"Idempotency-Key": "p10-sched-bad"})
	if badSched.Code != 422 {
		t.Fatalf("expected schedule binding disabled node to be rejected (422), got HTTP %d: %s", badSched.Code, badSched.Body.String())
	}

	var goodSched scheduleRecord
	okSched := doJSON("POST", "/api/v1/environments/main/schedules", scheduleInput{
		Name: "sched-becomes-disabled", TemplateID: savedFlow.ID, Revision: savedFlow.Revision,
		Kind: "once", Timezone: "UTC", LocalStart: start.Format(scheduleLocalLayout), MissedPolicy: "latest",
	}, opCookie, map[string]string{"Idempotency-Key": "p10-sched-good"})
	if okSched.Code != 201 {
		t.Fatalf("expected valid staging schedule to save, got HTTP %d: %s", okSched.Code, okSched.Body.String())
	}
	_ = json.Unmarshal(okSched.Body.Bytes(), &goodSched)

	// Disable p10-stg-node after template/schedule creation -> runtime workflow advance & schedule trigger MUST reject!
	execSQL(`UPDATE node_agents SET disabled_at=now() WHERE id='p10-stg-node'`)
	var wfCreated struct {
		ID string `json:"id"`
	}
	runWF := doJSON("POST", "/api/v1/environments/main/workflows/runs", map[string]any{
		"template": savedFlow.ID, "revision": savedFlow.Revision,
	}, opCookie, map[string]string{"Idempotency-Key": "p10-wf-run-disabled"})
	if runWF.Code != 201 && runWF.Code != 200 {
		t.Fatalf("start workflow run unexpected HTTP %d: %s", runWF.Code, runWF.Body.String())
	}
	_ = json.Unmarshal(runWF.Body.Bytes(), &wfCreated)
	if err := s.FlowService().AdvanceFlow(t.Context(), "main", wfCreated.ID); err != nil {
		t.Fatalf("advanceFlow failed: %v", err)
	}
	readWF := doJSON("GET", "/api/v1/environments/main/workflows/runs/"+wfCreated.ID, nil, opCookie, nil)
	if readWF.Code != 200 {
		t.Fatalf("read workflow run failed: HTTP %d %s", readWF.Code, readWF.Body.String())
	}
	var wfDetail struct {
		Run struct {
			State string `json:"state"`
		} `json:"run"`
		Steps []struct {
			Key    string `json:"key"`
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"steps"`
	}
	_ = json.Unmarshal(readWF.Body.Bytes(), &wfDetail)
	if wfDetail.Run.State != "failed" || len(wfDetail.Steps) == 0 || wfDetail.Steps[0].State != "failed" {
		t.Fatalf("expected workflow run hitting disabled node to fail, got %s", readWF.Body.String())
	}
	trigSched := doJSON("POST", "/api/v1/environments/main/schedules/"+goodSched.ID+"/runs", nil, opCookie, map[string]string{"Idempotency-Key": "p10-sched-trig"})
	if trigSched.Code == 200 || trigSched.Code == 201 {
		var occ struct {
			State         string `json:"state"`
			WorkflowRunID string `json:"workflowRunId"`
		}
		_ = json.Unmarshal(trigSched.Body.Bytes(), &occ)
		if occ.WorkflowRunID != "" || occ.State == "started" || occ.State == "succeeded" {
			t.Fatalf("expected schedule trigger hitting disabled node to be blocked, got HTTP %d %s", trigSched.Code, trigSched.Body.String())
		}
	}

	// 6. Engineering precheck MUST return an error when ResolveDeliveryPlanHosts fails (nonexistent template ID).
	engParamMissingModel, _ := json.Marshal(map[string]any{
		"id": "nonexistent-model-id", "appid": "main", "deployMode": "template",
	})
	execSQL(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
	 VALUES('p10-eng-bad-model','p10-proj','nonexistent-model-id','broken-svc','missing-tpl','main','appDeploy','M1',1,'suspend',$1)`, string(engParamMissingModel))
	rec = doJSON("POST", engineeringAPI+"/start/deploy/single?projectId=p10-proj&deployLevel=M1&id=p10-eng-bad-model", nil, admin, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["code"] == "200" {
		t.Fatalf("expected engineering precheck to fail when ResolveDeliveryPlanHosts errors, got %s", rec.Body.String())
	}
}
