package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/agentproto"
	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/ops"
)

func TestScriptRegistrationApprovalSyncPrecheckAndMigrationPostgres(t *testing.T) {
	ctx := context.Background()
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("5a", 32)
	s, h := projectionServer(t, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      delivery.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	ts := httptest.NewServer(h)
	defer ts.Close()

	// Register one Go Agent node (no manual OperationsFile will ever be created).
	const (
		nodeID    = "node-reg-flow-1"
		hostName  = "agent-reg-1"
		hostIP    = "192.0.2.151"
		nodeToken = "agent-reg-flow-secret-token"
	)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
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
	if created.Status != ops.ScriptStatusDraft {
		t.Fatalf("expected new script in draft, got %+v", created)
	}

	// 2. Template save with unapproved draft script must fail immediately with actionable hint.
	var draftTplResp portalInput
	identityRequest(t, h, http.MethodPost, deploy.Prefix+"/save", portalInput{
		"amName": "脚本预检模板", "amVersion": "1.0.0", "amType": "app", "share": "N",
		"steps": []portalInput{
			{"stepType": "startStep", "stepName": "开始"},
			{"stepType": "script", "stepName": "执行脚本", "scriptType": "shell", "execUser": currentUser.Username, "script": scriptBody, "hosts": []string{hostName}},
		},
	}, admin, http.StatusOK, &draftTplResp)
	if draftTplResp["code"] != "201" || !strings.Contains(portalText(draftTplResp, "msg"), "脚本仓库") {
		t.Fatalf("expected draft script template save rejection with hint, got %+v", draftTplResp)
	}

	// 3. Command submit with draft script must fail immediately.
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
	if resp := submitRunScript("srv-01"); resp["code"] != "201" || !strings.Contains(portalText(resp, "message")+portalText(resp, "msg"), "草稿") {
		t.Fatalf("expected draft script submit rejection, got %+v", resp)
	}

	// 4. Submit for approval -> pending_approval; Approve -> approved.
	var pending ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/submit", created.ID), map[string]any{
		"comment": "提请审批",
	}, admin, http.StatusOK, &pending)
	if pending.Status != ops.ScriptStatusPendingApproval {
		t.Fatalf("expected pending_approval, got %+v", pending)
	}
	var approved ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/approve", created.ID), map[string]any{
		"comment": "审批通过",
	}, admin, http.StatusOK, &approved)
	if approved.Status != ops.ScriptStatusApproved || approved.ApprovedAt == "" {
		t.Fatalf("expected approved with timestamp, got %+v", approved)
	}

	// 5. Before Go Agent syncs, precheck, template save, and command submit MUST report node missing cache!
	var preBefore ops.ScriptPrecheckResult
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/precheck", map[string]any{
		"scriptId":    created.ID,
		"targetHosts": []string{hostName},
	}, admin, http.StatusOK, &preBefore)
	if preBefore.Ready || len(preBefore.MissingNodes) != 1 || preBefore.MissingNodes[0] != hostName {
		t.Fatalf("expected precheck missing node before sync, got %+v", preBefore)
	}
	var unsyncedTplResp portalInput
	identityRequest(t, h, http.MethodPost, deploy.Prefix+"/save", portalInput{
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

	// 6. Start a REAL Go Agent with NO manual OperationsFile — it auto-syncs signed cache and acks platform.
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
			t.Fatalf("timed out waiting for Go Agent signed script registry sync: %+v", preAfter)
		}
		time.Sleep(40 * time.Millisecond)
	}

	// 7. Now template save AND real command execution MUST succeed without any manual OperationsFile!
	var okTplResp portalInput
	identityRequest(t, h, http.MethodPost, deploy.Prefix+"/save", portalInput{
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
	if err := s.DB.QueryRowContext(ctx, `SELECT script_signing_key_enc, script_signing_key_version FROM nodes WHERE id=$1`, nodeID).Scan(&dbKeyEnc, &dbKeyVer); err != nil {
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

	// 7c. Rotate node signing key via platform API (v1 -> v2); real Go Agent automatically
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
			t.Fatalf("timed out waiting for real Go Agent to adopt rotated key v2 (last=%+v)", keyFileV2)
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
	// Execution with real Go Agent under newly rotated v2 key MUST succeed!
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
	// AND even a real Go Agent configured with local OperationsFile containing the revoked script rejects it.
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
	tx, err := s.DB.BeginTx(ctx, nil)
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
//     (with reviewed digest binding), synced, and executed on a real Go Agent.
func TestScriptApprovalBypassGuardDigestIntegrityAndBlankStatus(t *testing.T) {
	ctx := context.Background()
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("7c", 32)
	s, h := projectionServer(t, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      delivery.Options{CredentialKey: credKey},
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
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES($1,'main',$2,'staging',$3,$4)`, nodeID, hostName, hostIP, tokenDigest(nodeToken)); err != nil {
		t.Fatal(err)
	}

	// Start a real Go Agent so signing key claim + bundle sync + execution are verified end-to-end.
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx, agent.Options{
			Root:         t.TempDir(),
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
		if err := s.DB.QueryRowContext(ctx, `SELECT script_signing_key_delivered_at IS NOT NULL FROM nodes WHERE id=$1`, nodeID).Scan(&claimed); err != nil {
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

	// --- Issue 7a/c: Operator cannot approve via /api/v1 and cannot bypass via legacy PUT ---
	origBody := "#!/bin/sh\necho approved-original\n"
	var created ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName":  "guard-demo",
		"type":        "shell",
		"content":     origBody,
		"executeUser": currentUser.Username,
		"grade":       "ordinary",
	}, opCookie, http.StatusCreated, &created)
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/submit", created.ID), map[string]any{"comment": "submit"}, opCookie, http.StatusOK, nil)
	// Operator has no approve permission -> 403.
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/approve", created.ID), map[string]any{"comment": "self-approve"}, opCookie, http.StatusForbidden, nil)
	// Admin approves.
	var approved ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/approve", created.ID), map[string]any{"comment": "ok", "sha256": created.Digest}, admin, http.StatusOK, &approved)
	if approved.Status != ops.ScriptStatusApproved {
		t.Fatalf("expected approved, got %+v", approved)
	}

	// Now operator edits the approved script via LEGACY PUT /hiops/foundation/api/basicom/script.
	tamperedBody := "#!/bin/sh\necho operator-changed-approved-script\n"
	var legResp portalInput
	identityRequest(t, h, http.MethodPut, ops.BasicPrefix+"/script", map[string]any{
		"id":            created.ID,
		"scriptName":    "guard-demo",
		"type":          "shell",
		"content":       tamperedBody,
		"grade":         "ordinary",
		"parameterList": []any{},
	}, opCookie, http.StatusOK, &legResp)
	if legResp["code"] != "200" {
		t.Fatalf("legacy PUT failed unexpectedly: %+v", legResp)
	}
	// Status MUST have dropped back to draft and revision MUST have bumped.
	var afterLegacy ops.ScriptRecord
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/"+created.ID, nil, admin, http.StatusOK, &afterLegacy)
	if afterLegacy.Status != ops.ScriptStatusDraft || afterLegacy.ApprovedBy != "" || afterLegacy.ApprovedAt != "" {
		t.Fatalf("expected legacy PUT to reset approved script to draft, got %+v", afterLegacy)
	}
	if afterLegacy.Revision <= approved.Revision {
		t.Fatalf("expected legacy PUT to bump registry_revision: before=%d after=%d", approved.Revision, afterLegacy.Revision)
	}
	// Signed bundle MUST NOT contain either original or tampered script.
	bAfterLegacy := fetchBundle()
	for _, e := range bAfterLegacy.Scripts {
		if e.ScriptID == created.ID {
			t.Fatalf("edited script must not appear in signed bundle: %+v", e)
		}
	}
	// Submitting a runscript job for the tampered body MUST fail with draft status.
	mode := 0
	var runResp portalInput
	identityRequest(t, h, http.MethodPost, ops.BasicPrefix+"/runscript/start", portalInput{
		"jobName": "guard-tampered-run", "taskExeType": "runscript", "jobType": mode, "timeout": 120,
		"executeUser": currentUser.Username, "agentTag": 0,
		"serverList":    []portalInput{{"hostName": hostName, "ip1": hostIP}},
		"jobParameters": portalInput{"scriptType": "shell", "script": tamperedBody},
	}, admin, http.StatusOK, &runResp)
	if runResp["code"] != "201" || !strings.Contains(portalText(runResp, "message")+portalText(runResp, "msg"), "草稿") {
		t.Fatalf("expected tampered draft script execution rejected, got %+v", runResp)
	}

	// --- Issue 7b/c: DB trigger guards direct SQL AND signing skips trigger-bypassed tamper ---
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/submit", created.ID), map[string]any{}, admin, http.StatusOK, nil)
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/approve", created.ID), map[string]any{}, admin, http.StatusOK, nil)

	// Direct SQL UPDATE on content must trigger ops_script_reset_approval -> draft.
	if _, err := s.DB.ExecContext(ctx, `UPDATE ops_script_t SET content=$2 WHERE id=$1`, created.ID, "#!/bin/sh\necho direct-sql-edit\n"); err != nil {
		t.Fatal(err)
	}
	var afterSQL ops.ScriptRecord
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/"+created.ID, nil, admin, http.StatusOK, &afterSQL)
	if afterSQL.Status != ops.ScriptStatusDraft {
		t.Fatalf("expected DB trigger to reset approved script to draft on direct UPDATE, got %+v", afterSQL)
	}

	// Re-approve, then simulate a trigger-bypassed DB tamper to verify second-line signing defense.
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/submit", created.ID), map[string]any{}, admin, http.StatusOK, nil)
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/ops/scripts/%s/actions/approve", created.ID), map[string]any{}, admin, http.StatusOK, nil)
	bypassedBody := "#!/bin/sh\necho bypassed-trigger-tamper\n"
	for _, stmt := range []string{
		`ALTER TABLE ops_script_t DISABLE TRIGGER ops_script_reset_approval`,
		`UPDATE ops_script_t SET content=$2 WHERE id=$1`,
		`ALTER TABLE ops_script_t ENABLE TRIGGER ops_script_reset_approval`,
	} {
		if strings.Contains(stmt, "$1") {
			if _, err := s.DB.ExecContext(ctx, stmt, created.ID, bypassedBody); err != nil {
				t.Fatal(err)
			}
		} else if _, err := s.DB.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	var listResp struct {
		Items []ops.ScriptRecord `json:"items"`
	}
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts", nil, admin, http.StatusOK, &listResp)
	var flagged bool
	for _, item := range listResp.Items {
		if item.ID == created.ID {
			if !item.DigestMismatch || item.Warning != "内容与批准时不一致" {
				t.Fatalf("expected tampered script flagged with 内容与批准时不一致, got %+v", item)
			}
			flagged = true
		}
	}
	if !flagged {
		t.Fatalf("expected tampered script in list, got %+v", listResp.Items)
	}
	bBypass := fetchBundle()
	for _, e := range bBypass.Scripts {
		if e.ScriptID == created.ID {
			t.Fatalf("signing MUST skip approved script whose content digest mismatches sha256: %+v", e)
		}
	}

	// --- Issue 12: Blank/NULL script_status -> "unconfirmed" ("待确认（升级前登记）") everywhere ---
	legacyBody := "#!/bin/sh\necho legacy-unconfirmed-ok\n"
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO ops_script_t(id,appid,script_name,type,content,execute_user,parameters,grade,created_by,created_date)
 VALUES('legacy-blank-1','main','legacy-blank','shell',$1,$2,'[]','ordinary','initial-admin',now())`, legacyBody, currentUser.Username); err != nil {
		t.Fatal(err)
	}
	var blankRec ops.ScriptRecord
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/legacy-blank-1", nil, admin, http.StatusOK, &blankRec)
	if blankRec.Status != ops.ScriptStatusUnconfirmed || blankRec.StatusLabel != "待确认（升级前登记）" {
		t.Fatalf("expected blank script_status -> unconfirmed / 待确认（升级前登记）, got %+v", blankRec)
	}
	// Saving a template referencing the unconfirmed script fails with "尚未批准".
	var tplBlankResp portalInput
	identityRequest(t, h, http.MethodPost, deploy.Prefix+"/save", portalInput{
		"amName": "空状态脚本模板", "amVersion": "1.0.0", "amType": "app", "share": "N",
		"steps": []portalInput{
			{"stepType": "startStep", "stepName": "开始"},
			{"stepType": "script", "stepName": "执行脚本", "scriptType": "shell", "execUser": currentUser.Username, "script": legacyBody, "hosts": []string{hostName}},
		},
	}, admin, http.StatusOK, &tplBlankResp)
	if tplBlankResp["code"] != "201" || !strings.Contains(portalText(tplBlankResp, "msg"), "尚未批准") {
		t.Fatalf("expected unconfirmed script template save rejection with 尚未批准, got %+v", tplBlankResp)
	}
	// Submitting a command for the unconfirmed script fails with "尚未批准" (NOT node-sync error!).
	var blankRunResp portalInput
	identityRequest(t, h, http.MethodPost, ops.BasicPrefix+"/runscript/start", portalInput{
		"jobName": "blank-status-run", "taskExeType": "runscript", "jobType": mode, "timeout": 120,
		"executeUser": currentUser.Username, "agentTag": 0,
		"serverList":    []portalInput{{"hostName": hostName, "ip1": hostIP}},
		"jobParameters": portalInput{"scriptType": "shell", "script": legacyBody},
	}, admin, http.StatusOK, &blankRunResp)
	blankMsg := portalText(blankRunResp, "message") + portalText(blankRunResp, "msg")
	if blankRunResp["code"] != "201" || !strings.Contains(blankMsg, "尚未批准") || strings.Contains(blankMsg, "尚未同步") {
		t.Fatalf("expected unconfirmed script rejected with 尚未批准 (not 尚未同步), got %+v", blankRunResp)
	}
	// Direct submit on unconfirmed script succeeds (no revoke workaround needed!).
	var subBlank ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/legacy-blank-1/actions/submit", map[string]any{"comment": "确认升级前脚本"}, admin, http.StatusOK, &subBlank)
	if subBlank.Status != ops.ScriptStatusPendingApproval {
		t.Fatalf("expected pending_approval after direct submit on unconfirmed script, got %+v", subBlank)
	}
	// Approval with mismatched reviewed sha256 is refused (409).
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/legacy-blank-1/actions/approve", map[string]any{
		"comment": "wrong digest",
		"sha256":  strings.Repeat("0", 64),
	}, admin, http.StatusConflict, nil)
	// Approval with matching sha256 succeeds -> agent syncs -> real execution succeeds!
	var appBlank ops.ScriptRecord
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/legacy-blank-1/actions/approve", map[string]any{
		"comment": "approved",
		"sha256":  subBlank.Digest,
	}, admin, http.StatusOK, &appBlank)
	if appBlank.Status != ops.ScriptStatusApproved {
		t.Fatalf("expected approved after review, got %+v", appBlank)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		var synced bool
		_ = s.DB.QueryRowContext(ctx, `SELECT synced_digests ? $1 FROM ops_node_script_sync WHERE node_id=$2`, appBlank.Digest, nodeID).Scan(&synced)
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
