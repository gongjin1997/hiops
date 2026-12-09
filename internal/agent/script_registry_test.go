package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

func TestSignedScriptRegistrySyncAndExecuteWithoutManualFile(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	nodeID := "node-signed-1"
	token := "super-secret-agent-token"
	tokenHash := agentproto.TokenHashHex(token)
	scriptBody := "#!/bin/sh\necho \"hello:${TARGET}\"\n"
	digest := agentproto.ScriptContentDigest(scriptBody)

	bundle := agentproto.SignedScriptRegistry{
		Version:   agentproto.ScriptRegistryVersion,
		NodeID:    nodeID,
		ProjectID: "main",
		Revision:  7,
		IssuedAt:  time.Now().UTC(),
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
	if err := agentproto.SignScriptRegistry(&bundle, tokenHash); err != nil {
		t.Fatal(err)
	}

	var acked agentproto.ScriptRegistryAck
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.ScriptRegistryPath:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(bundle)
		case agentproto.ScriptRegistryAckPath:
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
	// Note: a.opts.OperationsFile is intentionally empty — NO manual file on node!
	if err := a.syncScriptRegistry(context.Background()); err != nil {
		t.Fatalf("syncScriptRegistry failed: %v", err)
	}
	if acked.Revision != 7 || len(acked.Digests) != 1 || acked.Digests[0] != digest {
		t.Fatalf("unexpected ack: %+v", acked)
	}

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
	out, err := a.runRegisteredOperation(context.Background(), work)
	if err != nil {
		t.Fatalf("runRegisteredOperation via signed cache failed: %v", err)
	}
	if out != "hello:web-01" {
		t.Fatalf("unexpected output: %q", out)
	}

	// Parameter violating registered regex must be rejected.
	badParam := *work
	badParam.Parameters = map[string]string{"TARGET": "bad;whoami"}
	if _, err := a.runRegisteredOperation(context.Background(), &badParam); err == nil {
		t.Fatal("expected parameter regex violation to be rejected")
	}

	// Unknown / unapproved script digest must be rejected.
	unknown := *work
	unknown.ScriptDigest = agentproto.ScriptContentDigest("echo unapproved\n")
	if _, err := a.runRegisteredOperation(context.Background(), &unknown); err == nil {
		t.Fatal("expected unapproved digest to be rejected")
	}
}

func TestSignedScriptRegistryRejectsUnsignedTamperedAndDigestMismatch(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	nodeID := "node-verify-1"
	token := "verify-secret-token"
	tokenHash := agentproto.TokenHashHex(token)
	scriptBody := "#!/bin/sh\necho ok\n"
	digest := agentproto.ScriptContentDigest(scriptBody)

	makeAgent := func(t *testing.T, reg agentproto.SignedScriptRegistry) *agent {
		t.Helper()
		root := t.TempDir()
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
		Version:   agentproto.ScriptRegistryVersion,
		NodeID:    nodeID,
		ProjectID: "main",
		Revision:  1,
		IssuedAt:  time.Now().UTC(),
		Scripts: []agentproto.SignedScriptEntry{
			{ScriptID: "s1", ScriptName: "ok", Application: "main", ScriptType: "shell", Digest: digest, Content: scriptBody},
		},
		Signature: "",
	}
	a1 := makeAgent(t, unsignedReg)
	if _, err := a1.runRegisteredOperation(context.Background(), work); err == nil || !strings.Contains(err.Error(), "签名") {
		t.Fatalf("expected unsigned cache rejection, got err=%v", err)
	}

	// 2. Tampered signature must be rejected.
	signedReg := unsignedReg
	if err := agentproto.SignScriptRegistry(&signedReg, tokenHash); err != nil {
		t.Fatal(err)
	}
	badSig := signedReg
	badSig.Signature = strings.Repeat("0", 64)
	a2 := makeAgent(t, badSig)
	if _, err := a2.runRegisteredOperation(context.Background(), work); err == nil || !strings.Contains(err.Error(), "签名") {
		t.Fatalf("expected tampered signature rejection, got err=%v", err)
	}

	// 3. Tampered script body with original signature must be rejected.
	tamperedBody := signedReg
	tamperedBody.Scripts = append([]agentproto.SignedScriptEntry(nil), signedReg.Scripts...)
	tamperedBody.Scripts[0].Content = "echo pwned\n"
	a3 := makeAgent(t, tamperedBody)
	if _, err := a3.runRegisteredOperation(context.Background(), work); err == nil {
		t.Fatal("expected tampered body rejection")
	}

	// 4. Server pushing an improperly signed bundle must be rejected before caching.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(badSig)
	}))
	defer badSrv.Close()
	a4, err := newAgent(Options{
		ServerURL:         badSrv.URL,
		NodeID:            nodeID,
		Token:             token,
		Root:              t.TempDir(),
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a4.syncScriptRegistry(context.Background()); err == nil {
		t.Fatal("expected syncScriptRegistry to reject invalid server signature")
	}
	if a4.hasSignedScriptCache() {
		t.Fatal("invalid signed bundle must not be written to local cache")
	}
}
