package app_test

import (
	"bytes"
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
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/flow"
	"hiops/internal/execution"
	"hiops/internal/ops"
	"hiops/internal/ops/executions"
	"hiops/internal/ops/scriptread"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func TestScriptRegistrationSyncAndRevocationPostgres(t *testing.T) {
	ctx := context.Background()
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("5a", 32)
	s, h := projectionServer(t, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	ts := httptest.NewServer(h)
	defer ts.Close()

	// Register one hiops-agent node .
	const (
		nodeID    = "node-reg-flow-1"
		hostName  = "agent-reg-1"
		hostIP    = "192.0.2.151"
		nodeToken = "agent-reg-flow-secret-token"
	)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 VALUES($1,'main',$2,$3,$4)`, nodeID, hostName, hostIP, tokenDigest(nodeToken)); err != nil {
		t.Fatal(err)
	}

	scriptBody := "#!/bin/sh\necho \"hiops-reg-ok:${TARGET}\"\n"

	// 1. Saving immediately registers the script.
	var created ops.ScriptSummary
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName":  "node-reg-demo",
		"scriptDesc":  "脚本登记全流程验证",
		"type":        "shell",
		"uploadId":    testkit.ScriptUpload(t, s.DB, "main", "initial-admin", scriptBody),
		"executeUser": currentUser.Username,
		"grade":       "ordinary",
		"paramRules":  map[string]string{"TARGET": `^[a-z0-9-]+$`},
	}, admin, http.StatusCreated, &created)
	// Z5: saving a script immediately registers it as executable ('approved' / "已登记"), no submit/approve step!
	if created.Status != scriptread.Approved || created.ApprovedAt == "" {
		t.Fatalf("Z5: expected new script immediately registered as approved, got %+v", created)
	}

	run := func(value string) (execution.Run, string) {
		t.Helper()
		return runRegisteredScript(t, s, h, admin, created, hostName, map[string]string{"TARGET": value})
	}

	// 5. Before hiops-agent syncs, the precheck names the node without the script.
	for _, old := range []map[string]any{
		{"content": scriptBody, "scriptType": "shell", "targetHosts": []string{hostName}},
		{"scriptId": created.ID, "content": scriptBody, "targetHosts": []string{hostName}},
	} {
		identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/precheck", old, admin, http.StatusBadRequest, nil)
	}
	for _, empty := range []map[string]any{
		{"targetHosts": []string{hostName}},
		{"scriptId": created.ID},
		{"scriptId": created.ID, "targetHosts": []string{" "}},
	} {
		identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/precheck", empty, admin, http.StatusUnprocessableEntity, nil)
	}
	var preBefore ops.ScriptPrecheckResult
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts/precheck", map[string]any{
		"scriptId":    created.ID,
		"targetHosts": []string{hostName},
	}, admin, http.StatusOK, &preBefore)
	if preBefore.Ready || len(preBefore.MissingNodes) != 1 || preBefore.MissingNodes[0] != hostName {
		t.Fatalf("expected precheck missing node before sync, got %+v", preBefore)
	}

	// 6. Start a REAL hiops-agent with NO manual OperationsFile — it auto-syncs signed cache and acks platform.
	agentRoot := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(agentRoot, 0700); err != nil {
		t.Fatal(err)
	}
	agentCtx, stopAgent := context.WithCancel(ctx)
	defer stopAgent()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx, transport.Options{
			Root:              agentRoot,
			ServerURL:         ts.URL,
			NodeID:            nodeID,
			Token:             nodeToken,
			PollInterval:      25 * time.Millisecond,
			SkipInventory:     true,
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

	// 7. Now the command runs without any manual OperationsFile.
	if done, refused := run("srv-01"); done.Status != execution.StatusSucceeded || !strings.Contains(runOutput(done), "hiops-reg-ok:srv-01") {
		t.Fatalf("script run after the sync: %s %q %s", done.Status, runOutput(done), refused)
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
			{ScriptRevision: 1, ScriptID: "evil", ScriptName: "evil", ScriptType: "shell", Digest: agentproto.ScriptContentDigest("echo pwned\n"), SizeBytes: int64(len("echo pwned\n"))},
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
				ScriptRevision: 1, ScriptID: created.ID,
				ScriptName:  created.Name,
				Environment: "staging",
				ExecuteUser: currentUser.Username,
				ScriptType:  "shell",
				Digest:      agentproto.ScriptContentDigest(scriptBody), SizeBytes: int64(len(scriptBody)),
				Parameters: map[string]string{"TARGET": `^[a-z0-9-]+$`},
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
	// The agent runs scripts signed with the new key.
	if done, refused := run("srv-v2"); done.Status != execution.StatusSucceeded || !strings.Contains(runOutput(done), "hiops-reg-ok:srv-v2") {
		t.Fatalf("script run after the key rotation: %s %q %s", done.Status, runOutput(done), refused)
	}

	stopAgent()
	<-agentDone

	// 8. Revoking the script immediately blocks further commands.
	scriptURL := "/api/v1/environments/main/ops/scripts/" + created.ID
	revokeURL := scriptURL + "/actions/revoke"
	identityRequest(t, h, http.MethodPost, revokeURL, map[string]any{"comment": false}, admin, http.StatusUnprocessableEntity, nil)
	var unchanged ops.ScriptSummary
	identityRequest(t, h, http.MethodGet, scriptURL, nil, admin, http.StatusOK, &unchanged)
	if unchanged.Status != scriptread.Approved || unchanged.Revision != created.Revision {
		t.Fatalf("invalid revoke changed status or revision: %+v", unchanged)
	}
	var revoked ops.ScriptSummary
	identityRequest(t, h, http.MethodPost, revokeURL, map[string]any{
		"revision": created.Revision, "comment": "发现变更，撤销登记",
	}, admin, http.StatusOK, &revoked)
	if revoked.Status != scriptread.Revoked || revoked.RevokeComment != "发现变更，撤销登记" {
		t.Fatalf("expected revoked status, got %+v", revoked)
	}
	if _, refused := run("srv-01"); !strings.Contains(refused, "脚本登记或摘要已变化") {
		t.Fatalf("expected revoked script rejection, got %q", refused)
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
}

// Registration is immediate. Invalid states are rejected before a node can receive them.
func TestScriptApprovalBypassGuardDigestIntegrityAndBlankStatus(t *testing.T) {
	ctx := context.Background()
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("7c", 32)
	s, h := projectionServer(t, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	opUser := grantProjectionUser(t, h, admin, "main", "script-op-guard", "operate")
	opCookie := loginProjectionUser(t, h, opUser.Username)
	ts := httptest.NewServer(h)
	defer ts.Close()

	const (
		nodeID    = "node-guard-1"
		hostName  = "agent-guard-1"
		hostIP    = "192.0.2.155"
		nodeToken = "agent-guard-secret-token-1234"
	)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 VALUES($1,'main',$2,$3,$4)`, nodeID, hostName, hostIP, tokenDigest(nodeToken)); err != nil {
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
		agentDone <- agent.Run(agentCtx, transport.Options{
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

	// --- Z5: Operator saves script -> immediately registered ('approved'); saving again re-registers with a new revision;
	// DB digest tamper (direct SQL) is STILL caught by DigestMismatch + signing skips tampered scripts! ---
	origBody := "#!/bin/sh\necho approved-original\n"
	var created ops.ScriptSummary
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/ops/scripts", map[string]any{
		"scriptName":  "guard-demo",
		"type":        "shell",
		"uploadId":    testkit.ScriptUpload(t, s.DB, "main", opUser.ID, origBody),
		"executeUser": currentUser.Username,
		"grade":       "ordinary",
	}, opCookie, http.StatusCreated, &created)
	if created.Status != scriptread.Approved {
		t.Fatalf("Z5: expected operator-created script immediately registered as approved, got %+v", created)
	}

	var updated ops.ScriptSummary
	identityRequest(t, h, http.MethodPut, "/api/v1/environments/main/ops/scripts/"+created.ID, map[string]any{
		"revision":   created.Revision,
		"scriptName": "guard-demo", "type": "shell", "uploadId": testkit.ScriptUpload(t, s.DB, "main", opUser.ID, "#!/bin/sh\necho operator-updated-registered-script\n"),
		"executeUser": currentUser.Username, "grade": "ordinary",
	}, opCookie, http.StatusOK, &updated)
	scriptPath := "/api/v1/environments/main/ops/scripts/" + created.ID
	identityRequest(t, h, http.MethodPut, scriptPath, map[string]any{"revision": created.Revision, "scriptName": "guard-demo", "type": "shell", "uploadId": testkit.ScriptUpload(t, s.DB, "main", opUser.ID, "echo stale")}, opCookie, http.StatusConflict, nil)
	identityRequest(t, h, http.MethodPost, scriptPath+"/actions/revoke", map[string]any{"revision": created.Revision}, opCookie, http.StatusConflict, nil)
	var current ops.ScriptSummary
	identityRequest(t, h, http.MethodGet, scriptPath, nil, admin, http.StatusOK, &current)
	if current.Revision != updated.Revision || current.Digest != updated.Digest || current.Status != scriptread.Approved {
		t.Fatal("stale registration changed the stored script")
	}
	if updated.Status != scriptread.Approved || updated.Revision <= created.Revision {
		t.Fatalf("Z5: expected the saved script registered with a new revision, got %+v", updated)
	}

	// Direct SQL tamper on content without updating sha256 MUST still be caught by DigestMismatch + skipped during signing!
	tamperedBody := "#!/bin/sh\necho direct-sql-tamper\n"
	if _, err := s.DB.ExecContext(ctx, `UPDATE ops_scripts SET file_id=$2 WHERE id=$1`, created.ID, testkit.ScriptFile(t, s.DB, "main", tamperedBody)); err != nil {
		t.Fatal(err)
	}
	var listResp struct {
		Items []ops.ScriptSummary `json:"items"`
	}
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts", nil, admin, http.StatusOK, &listResp)
	var flagged bool
	for _, item := range listResp.Items {
		if item.ID == created.ID {
			if item.SizeBytes != int64(len(tamperedBody)) || item.Digest != agentproto.ScriptContentDigest(tamperedBody) {
				t.Fatal("registry list returned a script body or reported the wrong digest")
			}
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

	// Only registered and revoked scripts can be stored, even with a valid digest.
	for _, status := range []any{nil, "", "draft", "pending_approval", "disabled", " approved ", "APPROVED", "approvedv"} {
		if _, err := s.DB.ExecContext(ctx, `UPDATE ops_scripts SET script_status=$2 WHERE id=$1`, created.ID, status); err == nil {
			t.Fatalf("accepted invalid script state %v", status)
		}
	}
	// Re-saving a revoked script registers the edit and clears the previous revocation.
	scriptURL := "/api/v1/environments/main/ops/scripts/" + created.ID
	var revoked, restored ops.ScriptSummary
	identityRequest(t, h, http.MethodPost, scriptURL+"/actions/revoke", map[string]any{"revision": updated.Revision, "comment": "更正内容"}, opCookie, http.StatusOK, &revoked)
	if revoked.RevokeComment != "更正内容" {
		t.Fatalf("missing revoke reason: %+v", revoked)
	}
	identityRequest(t, h, http.MethodPut, scriptURL, map[string]any{
		"revision":   revoked.Revision,
		"scriptName": "guard-demo", "type": "shell", "uploadId": testkit.ScriptUpload(t, s.DB, "main", opUser.ID, "#!/bin/sh\necho registered-again\n"),
		"executeUser": currentUser.Username, "grade": "ordinary"}, opCookie, http.StatusOK, &restored)
	if restored.Status != scriptread.Approved || restored.Revision <= revoked.Revision || restored.RevokeComment != "" || restored.RevokedAt != "" || restored.RevokedBy != "" {
		t.Fatalf("saving did not replace the revocation: %+v", restored)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		var synced bool
		_ = s.DB.QueryRowContext(ctx, `SELECT synced_digests ? $1 FROM ops_node_script_sync WHERE node_id=$2`, restored.Digest, nodeID).Scan(&synced)
		if synced {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for agent to sync re-registered script")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if done, refused := runRegisteredScript(t, s, h, admin, restored, hostName, nil); done.Status != execution.StatusSucceeded || !strings.Contains(runOutput(done), "registered-again") {
		t.Fatalf("run of the registered script: %s %q %s", done.Status, runOutput(done), refused)
	}
}

func TestExecRejectsHostsWithoutAgentPostgres(t *testing.T) {
	ctx := t.Context()
	credKey := strings.Repeat("5a", 32)
	s, h := projectionServer(t, Options{
		Delivery: wire.Options{CredentialKey: credKey},
	})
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

	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("SQL failed (%s): %v", q, err)
		}
	}

	// 1. One host has hiops-agent, the other is only a registered asset.
	execSQL(`INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 VALUES($1,'main',$2,$3,$4)`, agentNodeID, agentHost, agentIP, tokenDigest(agentToken))
	testkit.SeedHost(t, s.DB, "main", bareHost, bareIP)

	// Seed an approved script with its current digest.
	scriptDigest := releaseHash([]byte(scriptBody))
	execSQL(`INSERT INTO ops_scripts(environment_id,id,script_name,script_desc,type,execute_user,file_id,sha256,grade,script_status,created_by,created_date,approved_by,approved_at)
 VALUES('main',$1,'统一重启脚本','测试','shell','root',$2,$3,'ordinary','approved','initial-admin',now(),'initial-admin',now())`, scriptID, testkit.ScriptFile(t, s.DB, "main", scriptBody), scriptDigest)
	execSQL(`INSERT INTO ops_node_script_sync(node_id,environment_id,node_name,synced_revision,synced_digests)
 VALUES($1,'main',$2,1,jsonb_build_array($3::text))`, agentNodeID, agentHost, scriptDigest)

	// 2. The target without hiops-agent ends as failed and says why; nothing is queued for it.
	record := ops.ScriptSummary{ID: scriptID, Name: "统一重启脚本", Digest: scriptDigest, Type: "shell", ExecuteUser: "root"}
	done, refused := runRegisteredScript(t, s, h, admin, record, bareHost, nil)
	if !strings.Contains(refused, "没有接入 hiops-agent") {
		t.Fatalf("expected the refusal to name hiops-agent, got %s %q", done.Status, refused)
	}
	var targets int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM ops_job_targets`).Scan(&targets); err != nil || targets != 0 {
		t.Fatalf("a refused target must queue nothing, got %d %v", targets, err)
	}
}

func TestExecutionRecordsAndUnifiedApprovalPoliciesPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{
		Delivery: wire.Options{CredentialKey: strings.Repeat("49", 32)},
	})

	admin := loginProjectionUser(t, h, "admin")
	opUser := grantProjectionUser(t, h, admin, "main", "p409-op", "operate")
	opCookie := loginProjectionUser(t, h, opUser.Username)
	viewer := grantProjectionUser(t, h, admin, "main", "p409-viewer", "read")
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
	// 1. Unified Execution Records View across every execution type (方案 6.7)
	// =========================================================================
	now := time.Now().UTC().Truncate(time.Second)
	tOld := now.Add(-48 * time.Hour)
	tMid := now.Add(-2 * time.Hour)
	tNew := now.Add(-10 * time.Minute)

	// Seed one record in each of the 5 execution tables/domains.
	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	bodyBytes := []byte("exec-view-payload")
	execSQL(`INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,fingerprint,started_at,deadline,finished_at)
 VALUES('main','exec-ops-1','巡检脚本作业','runscript','success','{"parameters":{"private":"job-private-parameter"}}','initial-admin','sample',$1,$1,$1)`, tOld)
	execSQL(`INSERT INTO ops_job_logs(environment_id,id,job,running_log,created_date,created_by)
 VALUES('main','exec-ops-1','exec-ops-1','[{"taskType":"done","message":"ok"}]',$1,'initial-admin')`, tOld)
	execSQL(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,status,actor,started_at,finished_at) VALUES('exec-stack-1','main','template','pay-template','failed','initial-admin',$1,$1)`, tMid)
	testkit.SeedArtifact(t, s.DB, testkit.Artifact{ID: "exec-art-1", Env: "main", Name: "billing-svc", Version: "1.2.3", Filename: "billing.bin", Content: bodyBytes})
	execSQL(`INSERT INTO config_files(environment_id,id,file_name,current_version)
 VALUES('main','exec-cfg-1','billing.conf',1),
       ('main','exec-cfg-prod','billing-prod.conf',1)`)
	execSQL(`INSERT INTO config_file_revisions(environment_id,file_id,revision,version_id,contents,content_encoding)
 VALUES('main','exec-cfg-1',1,'exec-cfgv-1',convert_to('PORT=8080','UTF8'),'utf8'),
       ('main','exec-cfg-prod',1,'exec-cfgv-prod',convert_to('PORT=8443','UTF8'),'utf8')`)
	execSQL(`INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,operation,requested_by,request_hash,created_at)
 VALUES('exec-rel-1','main','账单灰度发布','billing-svc','exec-art-1','billing-svc','1.2.3','billing.bin',$1,octet_length($2::bytea),'exec-cfgv-1',encode(sha256('PORT=8080'),'hex'),'queued','deploy','initial-admin','exec-rel-hash',$3)`, releaseHash(bodyBytes), bodyBytes, tNew)
	execSQL(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,status,actor,started_at,finished_at) VALUES('exec-eng-1','main','delivery_plan','核心交付工程','failed','initial-admin',$1,$1)`, tNew)
	execSQL(`INSERT INTO flow_templates(environment_id,id,name,revision) VALUES('main','exec-flow-tpl','夜间编排',1)`)
	execSQL(`INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES('main','exec-flow-tpl',1,'{"name":"夜间编排","steps":[]}'::jsonb)`)
	execSQL(`INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint,created_at)
 VALUES('main','exec-flow-1','exec-flow-tpl',1,'initial-admin','succeeded','ik-exec-1','fp-exec-1',$1)`, tNew)

	executionsPath := "/api/v1/environments/main/executions"
	readRecords := func(query string) executions.ExecutionRecordPage {
		t.Helper()
		var page executions.ExecutionRecordPage
		identityRequest(t, h, "GET", executionsPath+query, nil, viewerCookie, 200, &page)
		return page
	}
	allExec := readRecords("")
	if allExec.Total != 5 || len(allExec.Items) != 5 {
		t.Fatalf("expected 5 independent execution records, got %+v", allExec)
	}
	for _, typ := range []string{executions.ExecTypeOpsJob, executions.ExecTypeDeployStack, executions.ExecTypeRelease, executions.ExecTypeDeliveryPlan, executions.ExecTypeWorkflowRun} {
		if allExec.CountsByType[typ] != 1 {
			t.Fatalf("expected count=1 for type %s, got %+v", typ, allExec.CountsByType)
		}
	}

	// Filter by type.
	byType := readRecords("?type=ops_job,release")
	if byType.Total != 2 {
		t.Fatalf("expected 2 records for ops_job,release, got %+v", byType)
	}

	// Filter by normalized status=failed (deployment and delivery runs).
	byStatus := readRecords("?status=failed")
	if byStatus.Total != 2 {
		t.Fatalf("expected 2 failed records across engines, got %+v", byStatus)
	}

	// Filter by time window (excludes 48h-old ops_job).
	byTime := readRecords("?from=" + tMid.Add(-time.Minute).Format(time.RFC3339))
	if byTime.Total != 4 {
		t.Fatalf("expected 4 recent records since tMid, got %d", byTime.Total)
	}

	// Filter by object.
	byObj := readRecords("?object=billing-svc")
	if byObj.Total != 1 || byObj.Items[0].ID != "exec-rel-1" {
		t.Fatalf("expected billing-svc release match, got %+v", byObj)
	}

	// 按主机筛选：看执行目标，不看名称里有没有主机名；名称相近的 web-10 不算进 web-1。
	host1, host10 := testkit.SeedHost(t, s.DB, "main", "web-1", "10.9.0.1"), testkit.SeedHost(t, s.DB, "main", "web-10", "10.9.0.10")
	execSQL(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,host_asset_id) VALUES('exec-node-10','main','web-10','10.9.0.10','example-10',$1)`, host10)
	execSQL(`INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status) VALUES('main','exec-target-10','exec-ops-1','exec-node-10','web-10','10.9.0.10','example-10','success')`)
	execSQL(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,host_asset_id) VALUES('exec-node-1','main','web-1','10.9.0.1','',$1)`, host1)
	execSQL(`INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name) VALUES('main','exec-rel-1-t','exec-rel-1','exec-node-1','web-1')`)
	for host, want := range map[string]string{host1: "exec-rel-1", host10: "exec-ops-1"} {
		onHost := readRecords("?host=" + host)
		if onHost.Total != 1 || onHost.Items[0].ID != want {
			t.Fatalf("host=%s want only %s, got %+v", host, want, onHost)
		}
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?host=nobody", nil, viewerCookie, 404, nil)

	const jobsPath = "/api/v1/environments/main/ops/jobs/"
	const workflowsPath = "/api/v1/environments/main/workflows/runs/"
	var det map[string]any
	identityRequest(t, h, "GET", jobsPath+"exec-ops-1", nil, viewerCookie, 200, &det)
	if det["envId"] != "main" || det["id"] != "exec-ops-1" || det["type"] != executions.ExecTypeOpsJob || det["actor"] != "平台管理员" || det["startedAt"] == nil || det["detail"] != nil || strings.Contains(fmt.Sprint(det), "job-private-parameter") {
		t.Errorf("missing metadata or unfiltered job: %+v", det)
	}
	if det["name"] != "巡检脚本作业" || det["status"] != "succeeded" || det["endedAt"] != tOld.Format(time.RFC3339) || det["runningLog"] != `[{"taskType":"done","message":"ok"}]` {
		t.Errorf("job metadata and log: %+v", det)
	}
	for _, suffix := range []string{"?follow=false", "?after=1", "?bad=%ZZ"} {
		identityRequest(t, h, "GET", jobsPath+"exec-ops-1"+suffix, nil, viewerCookie, 400, nil)
	}
	var finalFlow flow.WorkflowRunDetail
	identityRequest(t, h, "GET", workflowsPath+"exec-flow-1", nil, viewerCookie, 200, &finalFlow)
	if finalFlow.Run.Spec.Name != "夜间编排" || finalFlow.Run.EndedAt != nil || finalFlow.Run.Revision != 1 {
		t.Fatalf("workflow: %+v", finalFlow.Run)
	}
	for _, old := range []string{"/release/exec-rel-1", "/ops_job/exec-ops-1", "/workflow_run/exec-flow-1"} {
		identityRequest(t, h, "GET", executionsPath+old, nil, viewerCookie, 404, nil)
	}

	for _, id := range []string{"exec-stack-1", "exec-eng-1"} {
		var run struct{ ID, Status string }
		identityRequest(t, h, "GET", "/api/v1/environments/main/executions/"+id, nil, viewerCookie, 200, &run)
		if run.ID != id || run.Status != "failed" {
			t.Fatalf("unexpected run %s: %+v", id, run)
		}
	}

	// 排队中的发布、待执行的内核运行和待配置的检查不能互相命中。
	execSQL(`INSERT INTO exec_runs(id,environment_id,kind,status) VALUES
		('exec-pending','main','template','pending'),('exec-skipped','main','delivery_plan','skipped')`)
	execSQL(`INSERT INTO observe_check_runs(id,environment_id,trigger_type,status) VALUES
		('exec-config','main','manual','pending_config'),('exec-timeout','main','manual','timeout')`)
	execSQL(`INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint) VALUES
		('main','exec-cancelling','exec-flow-tpl',1,'initial-admin','cancelling','ik-exec-2','fp-exec-2'),
		('main','exec-waiting','exec-flow-tpl',1,'initial-admin','running','ik-exec-3','fp-exec-3')`)
	execSQL(`INSERT INTO flow_steps(environment_id,run_id,key,kind,state) VALUES
		('main','exec-waiting','approve','checkpoint','waiting')`)
	var workflow flow.WorkflowRunDetail
	identityRequest(t, h, "GET", workflowsPath+"exec-waiting", nil, viewerCookie, 200, &workflow)
	if steps := workflow.Steps; len(steps) != 1 || steps[0].State != "waiting" {
		t.Errorf("waiting checkpoint lost its status: %+v", steps)
	}
	for status, want := range map[string]string{
		"queued": "exec-rel-1", "pending": "exec-pending", "pending_config": "exec-config",
		"skipped": "exec-skipped", "cancelling": "exec-cancelling", "running": "exec-waiting",
	} {
		rows := readRecords("?status=" + status)
		if rows.Total != 1 || len(rows.Items) != 1 || rows.Items[0].ID != want || rows.Items[0].Status != status {
			t.Errorf("status=%s want only %s, got %+v", status, want, rows)
		}
	}
	if rows := readRecords("?type=ops_job&status=failed"); rows.Total != 1 || len(rows.Items) != 1 || rows.Items[0].ID != "exec-timeout" {
		t.Errorf("timeout check not included in failed results: %+v", rows)
	}
	if rows := readRecords("?status=succeeded"); rows.Total != 2 {
		t.Errorf("successful jobs and workflows must be classified together: %+v", rows)
	}

	// =========================================================================
	// 2. Direct Deploy Paths
	// =========================================================================
	execSQL(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES
  ('p409-prod-node','main','prod-host-01','10.49.0.10',$1,now()),
  ('p409-stg-node','main','stg-host-01','10.49.0.20',$2,now())`, releaseHash([]byte("tok-prod-p409")), releaseHash([]byte("tok-stg-p409")))

	// Path 1 (Release): direct release targeting "production" succeeds without a change plan.
	relOK := doJSON("POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "direct-prod-release", "application": "billing-svc",
		"artifactId": "exec-art-1", "configVersionId": "exec-cfgv-prod", "nodeIds": []string{"p409-prod-node"},
	}, opCookie, map[string]string{"Idempotency-Key": "p409-prod-direct-rel"})
	if relOK.Code != 201 {
		t.Fatalf("expected direct release targeting production to succeed (201) under Z4/Z7, got HTTP %d: %s", relOK.Code, relOK.Body.String())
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

	// Seed an approved script and a file in the software repository.
	const approvedScript = "echo p409-approved-ok"
	demoSHA := testkit.SeedArtifact(t, s.DB, testkit.Artifact{ID: "p409-file", Env: "main", Name: "demo-config", Version: "1", Filename: "demo.cfg", Content: []byte("cfg=1")})
	approvedDigest := releaseHash([]byte(approvedScript))
	execSQL(`INSERT INTO ops_scripts(environment_id,id,script_name,type,execute_user,file_id,sha256,script_status,created_by,created_date,approved_by,approved_at)
 VALUES('main','p409-script-1','p409-ok','shell','root',$1,$2,'approved','initial-admin',now(),'initial-admin',now())`, testkit.ScriptFile(t, s.DB, "main", approvedScript), approvedDigest)
	execSQL(`INSERT INTO ops_node_script_sync(node_id,environment_id,node_name,synced_revision,synced_digests)
 SELECT id, environment_id, name, 1, jsonb_build_array($1::text) FROM node_agents WHERE environment_id='main'`, approvedDigest)

	// Send a file, collect a file, run a command: nobody has to approve them.
	current := s.Handler(nil)
	// Advertise collection support by an authenticated agent poll.
	endpoint := httptest.NewServer(current)
	t.Cleanup(endpoint.Close)
	peer := transport.Client{Base: endpoint.URL, HTTP: endpoint.Client(), Opts: transport.Options{NodeID: "p409-stg-node", Token: "tok-stg-p409"}}
	if _, err := peer.Claim(t.Context(), nil); err != nil {
		t.Fatal("staging heartbeat failed")
	}
	headers := http.Header{}
	headers.Set(agentproto.CollectionHeader, agentproto.CollectionVersion)
	headers.Set(agentproto.CollectionUserHeader, sampleproduct.CurrentOSUser(t))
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
		path  string
		input map[string]any
	}{
		{"file-dispatch", map[string]any{"name": "p409-send", "path": "/opt/hiops/files/demo.cfg", "repositoryFileId": "p409-file", "repositoryFileSha256": demoSHA, "mode": 0644}},
		{"file-collect", map[string]any{"name": "p409-collect", "path": "/opt/hiops/files/demo.log"}},
		{"commands", map[string]any{"name": "p409-cmd", "scriptId": "p409-script-1", "scriptName": "p409-ok", "scriptDigest": approvedDigest, "scriptType": "shell", "timeout": 300, "executeUser": "root"}},
	} {
		entry.input["hosts"] = []string{"stg-host-01"}
		path := env + "/ops/" + entry.path
		identityRequest(t, current, "POST", path, entry.input, viewerCookie, 403, nil)
		var run, persisted execution.Run
		reply := doJSON("POST", path, entry.input, opCookie, map[string]string{"Idempotency-Key": "p409-" + entry.path})
		if reply.Code != http.StatusAccepted || json.Unmarshal(reply.Body.Bytes(), &run) != nil {
			t.Fatalf("%s HTTP %d: %s", entry.path, reply.Code, reply.Body.String())
		}
		if run.ID == "" || run.Status == execution.StatusFailed || run.EnvID != "main" || run.Actor != opUser.ID || run.Kind != execution.KindOpsJob {
			t.Fatalf("%s invalid accepted execution: %s %s %s", entry.path, run.ID, run.Status, run.ErrorMessage)
		}
		identityRequest(t, current, "GET", env+"/executions/"+run.ID, nil, opCookie, 200, &persisted)
		if persisted.ID != run.ID || persisted.Name != entry.input["name"] || persisted.Actor != opUser.ID || persisted.EnvID != run.EnvID || persisted.Status != run.Status {
			t.Fatalf("%s execution was not preserved", entry.path)
		}
	}
}

func TestDisabledHostsRefusedOnReleasesAndFlows(t *testing.T) {
	s, h := projectionServer(t, Options{
		Delivery: wire.Options{CredentialKey: strings.Repeat("51", 32)},
	})
	admin := loginProjectionUser(t, h, "admin")
	opUser := grantProjectionUser(t, h, admin, "main", "p10-op", "operate")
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
	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}

	execSQL(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES
	  ('p10-prod-node','main','prod-srv-1','10.10.1.10',$1,now()),
	  ('p10-stg-node','main','stg-srv-1','10.10.1.20',$2,now())`, releaseHash([]byte("p10-tok-prod")), releaseHash([]byte("p10-tok-stg")))
	execSQL(`INSERT INTO env_apps(environment_id,slug,name) VALUES('main','pay-svc','支付服务') ON CONFLICT DO NOTHING`)
	testkit.SeedArtifact(t, s.DB, testkit.Artifact{ID: "p10-art-1", Env: "main", Name: "pay-svc", Version: "1.0.0", Filename: "pay.bin", Content: []byte("pay-binary-1")})
	execSQL(`INSERT INTO config_files(environment_id,id,file_name,current_version) VALUES
	  ('main','p10-cfg-stg','app.env',1),
	  ('main','p10-cfg-prod','prod.env',1)`)
	execSQL(`INSERT INTO config_file_revisions(environment_id,file_id,revision,version_id,contents,content_encoding) VALUES
	  ('main','p10-cfg-stg',1,'p10-cfgv-stg',convert_to('ENV=staging','UTF8'),'utf8'),
	  ('main','p10-cfg-prod',1,'p10-cfgv-prod',convert_to('ENV=production','UTF8'),'utf8')`)

	// Seed a disabled node in main to verify that disabled hosts are refused.
	execSQL(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,disabled_at) VALUES
	  ('p10-disabled-node','main','disabled-srv-1','10.10.1.30',$1,now())`, releaseHash([]byte("p10-tok-dis")))

	// 1. A release goes out directly; one that names a disabled host is refused.
	relOK := doJSON("POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "z4-prod-direct-rel", "application": "pay-svc",
		"artifactId": "p10-art-1", "configVersionId": "p10-cfgv-prod", "nodeIds": []string{"p10-prod-node"},
	}, opCookie, map[string]string{"Idempotency-Key": "z4-rel-prod-ok"})
	if relOK.Code != 201 {
		t.Fatalf("expected a direct release to succeed (201), got HTTP %d: %s", relOK.Code, relOK.Body.String())
	}
	relDis := doJSON("POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "z4-dis-rel", "application": "pay-svc",
		"artifactId": "p10-art-1", "configVersionId": "p10-cfgv-stg", "nodeIds": []string{"p10-disabled-node"},
	}, opCookie, map[string]string{"Idempotency-Key": "z4-rel-dis"})
	if relDis.Code != 422 {
		t.Fatalf("expected release targeting disabled host to fail (422), got HTTP %d: %s", relDis.Code, relDis.Body.String())
	}

	// 2. Workflows & Schedules: disabled host rejected (422); active host succeeds, and disabling host mid-flight blocks run!
	badFlow := doJSON("POST", "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "disabled-host-flow",
			"steps": []map[string]any{{
				"key": "deploy", "kind": "deploy", "after": []string{},
				"release": map[string]any{
					"name": "wf-deploy", "application": "pay-svc",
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
					"name": "wf-deploy", "application": "pay-svc",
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
}

// runRegisteredScript runs a registered script on one host and follows it to its end. The second
// result is why it did not run: the refusal of the request or the message of the failed run.
func runRegisteredScript(t *testing.T, s *Server, h http.Handler, cookie *http.Cookie, script ops.ScriptSummary, host string, params map[string]string) (execution.Run, string) {
	t.Helper()
	path := "/api/v1/environments/main/ops/commands"
	body := map[string]any{
		"name": script.Name, "hosts": []string{host}, "scriptId": script.ID, "scriptName": script.Name, "scriptDigest": script.Digest,
		"scriptType": script.Type, "executeUser": script.ExecuteUser, "timeout": 120,
	}
	if params != nil {
		body["params"] = params
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", fmt.Sprintf("run-%d", time.Now().UnixNano()))
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		return execution.Run{}, rec.Body.String()
	}
	var run execution.Run
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); !execution.IsTerminalStatus(run.Status); time.Sleep(40 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the script did not finish: %+v", run)
		}
		if _, err := s.Execution.AdvanceRun(t.Context(), run.ID); err != nil {
			t.Fatal(err)
		}
		identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/executions/"+run.ID, nil, cookie, http.StatusOK, &run)
	}
	if run.Status == execution.StatusSucceeded {
		return run, ""
	}
	reason := run.ErrorMessage
	for _, step := range run.Steps {
		for _, target := range step.Targets {
			reason += " " + target.ErrorMessage
		}
	}
	return run, reason
}

// runOutput is what the script printed on its first host.
func runOutput(run execution.Run) string {
	if len(run.Steps) == 0 || len(run.Steps[0].Targets) == 0 {
		return ""
	}
	raw, _ := json.Marshal(run.Steps[0].Targets[0])
	return string(raw)
}
