package operation_test

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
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
	"sync"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

func randomAgentTestKey(t *testing.T) []byte {
	t.Helper()
	buf := make([]byte, agentproto.ScriptSigningKeyBytes)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return buf
}

func writeTestKeyFile(t *testing.T, root, nodeID string, key []byte, version int) {
	t.Helper()
	raw, err := json.Marshal(persistedScriptSigningKey{
		NodeID:     nodeID,
		KeyVersion: version,
		KeyHex:     hex.EncodeToString(key),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, scriptSigningKeyFilename), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSignedScriptRegistrySyncAndExecuteWithoutManualFile(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	nodeID := "node-signed-1"
	token := "super-secret-agent-token"
	signingKey := randomAgentTestKey(t)
	scriptBody := "#!/bin/sh\necho \"hello:${TARGET}\"\n"
	digest := agentproto.ScriptContentDigest(scriptBody)

	bundle := agentproto.SignedScriptRegistry{
		Version:    agentproto.ScriptRegistryVersion,
		NodeID:     nodeID,
		ProjectID:  "main",
		KeyVersion: 1,
		Revision:   7,
		IssuedAt:   time.Now().UTC(),
		Scripts: []agentproto.SignedScriptEntry{
			{
				ScriptID:    "scr-approved",
				ScriptName:  "hello-script",
				Application: "main",
				Environment: "prod",
				ExecuteUser: currentUser.Username,
				ScriptType:  "shell",
				Digest:      digest,
				Content:     scriptBody,
				Parameters:  map[string]string{"TARGET": `^[a-z0-9-]+$`},
			},
		},
	}
	if err := agentproto.SignScriptRegistry(&bundle, signingKey); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	keyDelivered := false
	var acked agentproto.ScriptRegistryAck
	var fetches []string
	acks := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.ScriptRegistryKeyPath:
			mu.Lock()
			defer mu.Unlock()
			if keyDelivered {
				w.WriteHeader(http.StatusConflict)
				return
			}
			keyDelivered = true
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(agentproto.ScriptSigningKeyProvision{
				NodeID:     nodeID,
				KeyVersion: 1,
				KeyHex:     hex.EncodeToString(signingKey),
				IssuedAt:   time.Now().UTC(),
			})
		case agentproto.ScriptRegistryPath:
			w.Header().Set(agentproto.ScriptKeyVersionHeader, "1")
			mu.Lock()
			fetches = append(fetches, r.Header.Get("If-None-Match"))
			mu.Unlock()
			if tag := agentproto.ScriptRegistryETag(&bundle); r.Header.Get("If-None-Match") == tag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(bundle)
		case agentproto.ScriptRegistryAckPath:
			mu.Lock()
			acks++
			mu.Unlock()
			_ = json.NewDecoder(r.Body).Decode(&acked)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	a, err := newAgent(Options{
		ServerURL:         srv.URL,
		NodeID:            nodeID,
		Token:             token,
		Root:              root,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Note: a.Opts.OperationsFile is intentionally empty — NO manual file on node!
	if err := a.SyncScriptRegistry(context.Background()); err != nil {
		t.Fatalf("syncScriptRegistry failed: %v", err)
	}
	if acked.Revision != 7 || acked.KeyVersion != 1 || len(acked.Digests) != 1 || acked.Digests[0] != digest {
		t.Fatalf("unexpected ack: %+v", acked)
	}
	// N-04: an unchanged registry is answered 304 and not re-acknowledged.
	if err := a.SyncScriptRegistry(context.Background()); err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	mu.Lock()
	if len(fetches) != 2 || fetches[0] != "" || fetches[1] != agentproto.ScriptRegistryETag(&bundle) || acks != 1 {
		t.Fatalf("conditional sync: fetches=%q acks=%d", fetches, acks)
	}
	mu.Unlock()

	work := &agentproto.OperationWork{
		Kind:         "runscript",
		Application:  "main",
		Environment:  "prod",
		User:         currentUser.Username,
		ScriptType:   "shell",
		ScriptDigest: digest,
		Parameters:   map[string]string{"TARGET": "web-01"},
		Timeout:      10,
	}
	out, err := a.RunRegisteredOperationForTest(context.Background(), work)
	if err != nil {
		t.Fatalf("runRegisteredOperation via signed cache failed: %v", err)
	}
	if out != "hello:web-01" {
		t.Fatalf("unexpected output: %q", out)
	}

	// Parameter violating registered regex must be rejected.
	badParam := *work
	badParam.Parameters = map[string]string{"TARGET": "bad;whoami"}
	if _, err := a.RunRegisteredOperationForTest(context.Background(), &badParam); err == nil {
		t.Fatal("expected parameter regex violation to be rejected")
	}

	// Unknown / unapproved script digest must be rejected.
	unknown := *work
	unknown.ScriptDigest = agentproto.ScriptContentDigest("echo unapproved\n")
	if _, err := a.RunRegisteredOperationForTest(context.Background(), &unknown); err == nil {
		t.Fatal("expected unapproved digest to be rejected")
	}
}

func TestSignedScriptRegistryRejectsUnsignedTamperedTokenHashAndOldKey(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	nodeID := "node-verify-1"
	token := "verify-secret-token"
	tokenHash := fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
	keyV1 := randomAgentTestKey(t)
	keyV2 := randomAgentTestKey(t)
	scriptBody := "#!/bin/sh\necho ok\n"
	digest := agentproto.ScriptContentDigest(scriptBody)

	makeAgent := func(t *testing.T, key []byte, keyVer int, reg agentproto.SignedScriptRegistry) *agent {
		t.Helper()
		root := t.TempDir()
		writeTestKeyFile(t, root, nodeID, key, keyVer)
		raw, err := json.Marshal(reg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, signedScriptRegistryFilename), raw, 0600); err != nil {
			t.Fatal(err)
		}
		a, err := newAgent(Options{
			ServerURL:         "http://127.0.0.1:1",
			NodeID:            nodeID,
			Token:             token,
			Root:              root,
			AllowInsecureHTTP: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	work := &agentproto.OperationWork{
		Kind:         "runscript",
		Application:  "main",
		Environment:  "prod",
		User:         currentUser.Username,
		ScriptType:   "shell",
		ScriptDigest: digest,
		Timeout:      10,
	}

	// 1. Unsigned local cache file must be rejected.
	unsignedReg := agentproto.SignedScriptRegistry{
		Version:    agentproto.ScriptRegistryVersion,
		NodeID:     nodeID,
		ProjectID:  "main",
		KeyVersion: 1,
		Revision:   1,
		IssuedAt:   time.Now().UTC(),
		Scripts: []agentproto.SignedScriptEntry{
			{ScriptID: "s1", ScriptName: "ok", Application: "main", ScriptType: "shell", Digest: digest, Content: scriptBody},
		},
		Signature: "",
	}
	a1 := makeAgent(t, keyV1, 1, unsignedReg)
	if _, err := a1.RunRegisteredOperationForTest(context.Background(), work); err == nil || !strings.Contains(err.Error(), "签名") {
		t.Fatalf("expected unsigned cache rejection, got err=%v", err)
	}

	// 2. Tampered signature must be rejected.
	signedV1 := unsignedReg
	if err := agentproto.SignScriptRegistry(&signedV1, keyV1); err != nil {
		t.Fatal(err)
	}
	badSig := signedV1
	badSig.Signature = strings.Repeat("0", 64)
	a2 := makeAgent(t, keyV1, 1, badSig)
	if _, err := a2.RunRegisteredOperationForTest(context.Background(), work); err == nil || !strings.Contains(err.Error(), "签名") {
		t.Fatalf("expected tampered signature rejection, got err=%v", err)
	}

	// 3. Tampered script body with original signature must be rejected.
	tamperedBody := signedV1
	tamperedBody.Scripts = append([]agentproto.SignedScriptEntry(nil), signedV1.Scripts...)
	tamperedBody.Scripts[0].Content = "echo pwned\n"
	a3 := makeAgent(t, keyV1, 1, tamperedBody)
	if _, err := a3.RunRegisteredOperationForTest(context.Background(), work); err == nil {
		t.Fatal("expected tampered body rejection")
	}

	// 4. Bundle forged using ONLY database data (nodes.token_hash) MUST be rejected!
	legacyMac := hmac.New(sha256.New, []byte("hiops-script-registry-v1"))
	_, _ = legacyMac.Write([]byte(tokenHash))
	forgedFromDBKey := legacyMac.Sum(nil)
	forgedBundle := unsignedReg
	if err := agentproto.SignScriptRegistry(&forgedBundle, forgedFromDBKey); err != nil {
		t.Fatal(err)
	}
	aForged := makeAgent(t, keyV1, 1, forgedBundle)
	if _, err := aForged.RunRegisteredOperationForTest(context.Background(), work); err == nil || !strings.Contains(err.Error(), "签名") {
		t.Fatalf("expected DB-forged (token_hash) bundle to be rejected, got err=%v", err)
	}

	// 5. Server pushing a token_hash-forged bundle must be rejected before caching.
	forgedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(forgedBundle)
	}))
	defer forgedSrv.Close()
	forgedRoot := t.TempDir()
	writeTestKeyFile(t, forgedRoot, nodeID, keyV1, 1)
	a4, err := newAgent(Options{
		ServerURL:         forgedSrv.URL,
		NodeID:            nodeID,
		Token:             token,
		Root:              forgedRoot,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a4.SyncScriptRegistry(context.Background()); err == nil {
		t.Fatal("expected syncScriptRegistry to reject DB token_hash forged bundle")
	}
	if a4.HasSignedScriptCache() {
		t.Fatal("forged bundle must not be written to local cache")
	}

	// 6. After key rotation to v2, old v1-key signed bundle must be rejected.
	aRotated := makeAgent(t, keyV2, 2, signedV1)
	if _, err := aRotated.RunRegisteredOperationForTest(context.Background(), work); err == nil {
		t.Fatal("expected old v1-signed bundle to be rejected after node rotated to v2")
	}
}

func TestSignedScriptRegistryRevocationAndPostImportOverrideOperationsFile(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	nodeID := "node-revoke-opsfile-1"
	token := "revoke-opsfile-token"
	keyV1 := randomAgentTestKey(t)

	// Create a local OperationsFile containing a script.
	tmp := t.TempDir()
	scriptPath := filepath.Join(tmp, "legacy.sh")
	scriptBody := "#!/bin/sh\necho from-legacy-file\n"
	digest := agentproto.ScriptContentDigest(scriptBody)
	if err := os.WriteFile(scriptPath, []byte(scriptBody), 0600); err != nil {
		t.Fatal(err)
	}
	opsFile := filepath.Join(tmp, "operations.json")
	rawOps, err := json.Marshal([]registeredOperation{
		{
			Application: "main",
			Environment: "prod",
			User:        currentUser.Username,
			Digest:      digest,
			Type:        "shell",
			File:        scriptPath,
			Parameters:  map[string]string{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opsFile, rawOps, 0600); err != nil {
		t.Fatal(err)
	}

	work := &agentproto.OperationWork{
		Kind:         "runscript",
		Application:  "main",
		Environment:  "prod",
		User:         currentUser.Username,
		ScriptType:   "shell",
		ScriptDigest: digest,
		Timeout:      10,
	}

	// Case A: Platform revoked the script (in RevokedDigests), while local OperationsFile still contains it.
	// Node MUST reject execution!
	rootA := t.TempDir()
	writeTestKeyFile(t, rootA, nodeID, keyV1, 1)
	revokedBundle := agentproto.SignedScriptRegistry{
		Version:        agentproto.ScriptRegistryVersion,
		NodeID:         nodeID,
		ProjectID:      "main",
		KeyVersion:     1,
		Revision:       2,
		IssuedAt:       time.Now().UTC(),
		RevokedDigests: []string{digest},
		Scripts:        []agentproto.SignedScriptEntry{},
	}
	if err := agentproto.SignScriptRegistry(&revokedBundle, keyV1); err != nil {
		t.Fatal(err)
	}
	rawRevoked, _ := json.Marshal(revokedBundle)
	if err := os.WriteFile(filepath.Join(rootA, signedScriptRegistryFilename), rawRevoked, 0600); err != nil {
		t.Fatal(err)
	}
	agentA, err := newAgent(Options{
		ServerURL:         "http://127.0.0.1:1",
		NodeID:            nodeID,
		Token:             token,
		Root:              rootA,
		OperationsFile:    opsFile,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentA.RunRegisteredOperationForTest(context.Background(), work); err == nil || !strings.Contains(err.Error(), "撤销") {
		t.Fatalf("expected revoked script still present in OperationsFile to be rejected, got err=%v", err)
	}

	// Case B: Platform completed import-legacy (LegacyImported=true), script is NOT approved in signed cache
	// even though it still exists in local OperationsFile. Node MUST stop reading OperationsFile and reject!
	rootB := t.TempDir()
	writeTestKeyFile(t, rootB, nodeID, keyV1, 1)
	importedBundle := agentproto.SignedScriptRegistry{
		Version:        agentproto.ScriptRegistryVersion,
		NodeID:         nodeID,
		ProjectID:      "main",
		KeyVersion:     1,
		Revision:       3,
		IssuedAt:       time.Now().UTC(),
		LegacyImported: true,
		Scripts:        []agentproto.SignedScriptEntry{},
	}
	if err := agentproto.SignScriptRegistry(&importedBundle, keyV1); err != nil {
		t.Fatal(err)
	}
	rawImported, _ := json.Marshal(importedBundle)
	if err := os.WriteFile(filepath.Join(rootB, signedScriptRegistryFilename), rawImported, 0600); err != nil {
		t.Fatal(err)
	}
	agentB, err := newAgent(Options{
		ServerURL:         "http://127.0.0.1:1",
		NodeID:            nodeID,
		Token:             token,
		Root:              rootB,
		OperationsFile:    opsFile,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentB.RunRegisteredOperationForTest(context.Background(), work); err == nil || !strings.Contains(err.Error(), "历史脚本导入") || !strings.Contains(err.Error(), "登记该脚本") || strings.Contains(err.Error(), "批准") {
		t.Fatalf("expected post-import OperationsFile script to be rejected with registration wording, got err=%v", err)
	}

	// Case C: Unregistered script without legacy file returns registration wording (no "批准").
	rootC := t.TempDir()
	writeTestKeyFile(t, rootC, nodeID, keyV1, 1)
	emptyBundle := agentproto.SignedScriptRegistry{
		Version:    agentproto.ScriptRegistryVersion,
		NodeID:     nodeID,
		ProjectID:  "main",
		KeyVersion: 1,
		Revision:   4,
		IssuedAt:   time.Now().UTC(),
		Scripts:    []agentproto.SignedScriptEntry{},
	}
	if err := agentproto.SignScriptRegistry(&emptyBundle, keyV1); err != nil {
		t.Fatal(err)
	}
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.ScriptRegistryPath:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set(agentproto.ScriptKeyVersionHeader, "1")
			_ = json.NewEncoder(w).Encode(emptyBundle)
		case agentproto.ScriptRegistryAckPath:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer emptySrv.Close()
	agentC, err := newAgent(Options{
		ServerURL:         emptySrv.URL,
		NodeID:            nodeID,
		Token:             token,
		Root:              rootC,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentC.RunRegisteredOperationForTest(context.Background(), work); err == nil || !strings.Contains(err.Error(), "节点未登记对应环境、执行账号与脚本摘要") || strings.Contains(err.Error(), "批准") {
		t.Fatalf("expected unregistered script error with registration wording, got err=%v", err)
	}
}

// The same content may be registered for one account and for any account.
// The node runs the row for exactly the requested account and refuses only
// when two rows fit equally well. The parameter rules tell the rows apart.
func TestSignedScriptRegistrySameContentForSeveralAccounts(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	nodeID := "node-signed-same"
	signingKey := randomAgentTestKey(t)
	body := "#!/bin/sh\necho \"same:${MODE:-none}\"\n"
	digest := agentproto.ScriptContentDigest(body)
	other := "#!/bin/sh\necho two-accounts\n"
	otherDigest := agentproto.ScriptContentDigest(other)
	row := func(id, account, content string, params map[string]string) agentproto.SignedScriptEntry {
		return agentproto.SignedScriptEntry{ScriptID: id, ScriptName: id, Application: "main", Environment: "prod",
			ExecuteUser: account, ScriptType: "shell", Digest: agentproto.ScriptContentDigest(content), Content: content, Parameters: params}
	}
	bundle := agentproto.SignedScriptRegistry{
		Version: agentproto.ScriptRegistryVersion, NodeID: nodeID, ProjectID: "main", KeyVersion: 1, Revision: 3, IssuedAt: time.Now().UTC(),
		Scripts: []agentproto.SignedScriptEntry{
			row("for-account", currentUser.Username, body, map[string]string{"MODE": `^[a-z]+$`}),
			row("for-any", "", body, nil),
			row("first-account", "first-sample", other, nil),
			row("second-account", "second-sample", other, nil),
		},
	}
	if err := agentproto.SignScriptRegistry(&bundle, signingKey); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.ScriptRegistryKeyPath:
			_ = json.NewEncoder(w).Encode(agentproto.ScriptSigningKeyProvision{NodeID: nodeID, KeyVersion: 1, KeyHex: hex.EncodeToString(signingKey), IssuedAt: time.Now().UTC()})
		case agentproto.ScriptRegistryPath:
			w.Header().Set(agentproto.ScriptKeyVersionHeader, "1")
			_ = json.NewEncoder(w).Encode(bundle)
		case agentproto.ScriptRegistryAckPath:
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a, err := newAgent(Options{ServerURL: srv.URL, NodeID: nodeID, Token: "sample-token", Root: t.TempDir(), AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SyncScriptRegistry(context.Background()); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	run := func(account, digest string, params map[string]string) (string, error) {
		return a.RunRegisteredOperationForTest(context.Background(), &agentproto.OperationWork{Kind: "runscript", Application: "main", Environment: "prod",
			User: account, ScriptType: "shell", ScriptDigest: digest, Parameters: params, Timeout: 10})
	}
	if out, err := run(currentUser.Username, digest, map[string]string{"MODE": "named"}); err != nil || out != "same:named" {
		t.Fatalf("row for the requested account not chosen: %q %v", out, err)
	}
	if out, err := run("", digest, nil); err != nil || out != "same:none" {
		t.Fatalf("row for any account not chosen: %q %v", out, err)
	}
	if _, err := run("", otherDigest, nil); err == nil || !strings.Contains(err.Error(), "多个执行账号") {
		t.Fatalf("two equally fitting accounts not refused: %v", err)
	}
	t.Log("same content for one account and any account: each request runs its own row; two named accounts with no account requested refused")
}
