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
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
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
	raw, err := json.Marshal(operation.PersistedScriptSigningKey{
		NodeID:     nodeID,
		KeyVersion: version,
		KeyHex:     hex.EncodeToString(key),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, operation.ScriptSigningKeyFilename), raw, 0600); err != nil {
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
				ScriptRevision: 1, ScriptID: "scr-approved",
				ScriptName:  "hello-script",
				Environment: "prod",
				ExecuteUser: currentUser.Username,
				ScriptType:  "shell",
				Digest:      digest,
				SizeBytes:   int64(len(scriptBody)),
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
		case agentproto.ScriptRegistryFilePrefix + digest:
			_, _ = w.Write([]byte(scriptBody))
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
	a, err := newAgent(transport.Options{
		ServerURL:         srv.URL,
		NodeID:            nodeID,
		Token:             token,
		Root:              root,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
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
		Kind:          "runscript",
		Environment:   "prod",
		User:          currentUser.Username,
		ScriptBinding: agentproto.BindScript("scr-approved", 1, "shell", digest),
		Parameters:    map[string]string{"TARGET": "web-01"},
		Timeout:       10,
	}
	out, err := a.RunRegisteredOperationForTest(context.Background(), work)
	if err != nil {
		t.Fatalf("runRegisteredOperation via signed cache failed: %v", err)
	}
	if out != "hello:web-01" {
		t.Fatalf("unexpected output: %q", out)
	}

	// A file of the same length changed after synchronization must never be
	// interpreted. The next sync must repair it even if the directory is unchanged.
	cacheFile := filepath.Join(a.Opts.Root, operation.ScriptCacheDirectory, digest)
	if err := os.WriteFile(cacheFile, []byte(strings.Repeat(" ", len(scriptBody))), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunRegisteredOperationForTest(t.Context(), work); err == nil || !strings.Contains(err.Error(), "与已登记摘要不符") {
		t.Fatalf("damaged cache: %v", err)
	}
	if err := a.SyncScriptRegistry(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := a.RunRegisteredOperationForTest(t.Context(), work); err != nil || got != "hello:web-01" {
		t.Fatalf("cache repair failed, got %q: %v", got, err)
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

	makeAgent := func(t *testing.T, key []byte, keyVer int, reg agentproto.SignedScriptRegistry) *operation.Runner {
		t.Helper()
		root := t.TempDir()
		writeTestKeyFile(t, root, nodeID, key, keyVer)
		raw, err := json.Marshal(reg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, operation.SignedScriptRegistryFilename), raw, 0600); err != nil {
			t.Fatal(err)
		}
		a, err := newAgent(transport.Options{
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
		Kind:          "runscript",
		Environment:   "prod",
		User:          currentUser.Username,
		ScriptBinding: agentproto.BindScript("s1", 1, "shell", digest),
		Timeout:       10,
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
			{ScriptRevision: 1, ScriptID: "s1", ScriptName: "ok", ScriptType: "shell", Digest: digest, SizeBytes: int64(len(scriptBody))},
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
	tamperedBody.Scripts[0].SizeBytes++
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
	a4, err := newAgent(transport.Options{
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

func TestSignedScriptRegistryRevokedAndUnregistered(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	nodeID := "node-revoke-opsfile-1"
	token := "revoke-opsfile-token"
	keyV1 := randomAgentTestKey(t)

	scriptBody := "#!/bin/sh\necho revoked\n"
	digest := agentproto.ScriptContentDigest(scriptBody)

	work := &agentproto.OperationWork{
		Kind:          "runscript",
		Environment:   "prod",
		User:          currentUser.Username,
		ScriptBinding: agentproto.BindScript("removed", 1, "shell", digest),
		Timeout:       10,
	}

	// The platform revoked the script. The node refuses it and says so.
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
	if err := os.WriteFile(filepath.Join(rootA, operation.SignedScriptRegistryFilename), rawRevoked, 0600); err != nil {
		t.Fatal(err)
	}
	agentA, err := newAgent(transport.Options{
		ServerURL:         "http://127.0.0.1:1",
		NodeID:            nodeID,
		Token:             token,
		Root:              rootA,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentA.RunRegisteredOperationForTest(context.Background(), work); err == nil || !strings.Contains(err.Error(), "撤销") {
		t.Fatalf("expected revoked script to be rejected, got err=%v", err)
	}

	// A script that was never registered is refused with the registration wording.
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
	agentC, err := newAgent(transport.Options{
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

// 账号、参数规则不同的脚本内容可以相同。只执行作业选中的登记。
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
		return agentproto.SignedScriptEntry{ScriptRevision: 1, ScriptID: id, ScriptName: id, Environment: "prod",
			ExecuteUser: account, ScriptType: "shell", Digest: agentproto.ScriptContentDigest(content), SizeBytes: int64(len(content)), Parameters: params}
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
	var reads, otherReads atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.ScriptRegistryFilePrefix + digest:
			reads.Add(1)
			_, _ = w.Write([]byte(body))
		case agentproto.ScriptRegistryFilePrefix + otherDigest:
			otherReads.Add(1)
			_, _ = w.Write([]byte(other))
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
	a, err := newAgent(transport.Options{ServerURL: srv.URL, NodeID: nodeID, Token: "sample-token", Root: t.TempDir(), AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SyncScriptRegistry(context.Background()); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	// A full metadata refresh must verify the two local files, not download four.
	if err := a.SyncScriptRegistry(t.Context()); err != nil {
		t.Fatal(err)
	}
	if reads.Load() != 1 || otherReads.Load() != 1 {
		t.Fatalf("file requests %d/%d for four registrations", reads.Load(), otherReads.Load())
	}

	run := func(id, account, digest string, rev int64, params map[string]string) (string, error) {
		return a.RunRegisteredOperationForTest(t.Context(), &agentproto.OperationWork{Kind: "runscript", Environment: "prod",
			User: account, ScriptBinding: agentproto.BindScript(id, rev, "shell", digest), Parameters: params, Timeout: 10})
	}
	if out, err := run("for-account", currentUser.Username, digest, 1, map[string]string{"MODE": "named"}); err != nil || out != "same:named" {
		t.Fatalf("named registration: %q %v", out, err)
	}
	for _, user := range []string{"", currentUser.Username} {
		if out, err := run("for-any", user, digest, 1, nil); err != nil || out != "same:none" {
			t.Fatalf("unbound registration for %q: %q %v", user, out, err)
		}
	}
	for _, tc := range []struct {
		id, user, digest string
		revision         int64
	}{
		{"", currentUser.Username, digest, 1}, {"missing", currentUser.Username, digest, 1},
		{"for-any", currentUser.Username, digest, 2}, {"for-account", "other", digest, 1},
		{"for-any", "", otherDigest, 1}, {"first-account", "", otherDigest, 1},
	} {
		if _, err := run(tc.id, tc.user, tc.digest, tc.revision, nil); err == nil {
			t.Fatalf("ran a different registration for %q", tc.id)
		}
	}
}
