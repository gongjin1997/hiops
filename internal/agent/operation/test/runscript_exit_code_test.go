package operation_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/user"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

func TestOperationResultEqualWithOptionalExitCode(t *testing.T) {
	z1, z2, c42 := 0, 0, 42
	a := agentproto.OperationResult{Success: true, ExitCode: &z1, Message: "ok"}
	b := agentproto.OperationResult{Success: true, ExitCode: &z2, Message: "ok"}
	c := agentproto.OperationResult{Success: true, Message: "ok"}
	d := agentproto.OperationResult{Success: false, ExitCode: &c42, Message: "fail"}
	if !a.Equal(b) {
		t.Fatal("same exitCode value must compare equal")
	}
	if a.Equal(c) || c.Equal(a) {
		t.Fatal("present exitCode must not equal absent exitCode")
	}
	if a.Equal(d) {
		t.Fatal("different exitCode must not compare equal")
	}
}

func TestRegisteredRunscriptOptionalExitCodeSemantics(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	const (
		nodeID = "node-exitcode-1"
		token  = "tok-exitcode-1"
	)
	signingKey := randomAgentTestKey(t)

	okSrc := "echo ok\nexit 0\n"
	fail42Src := "echo fail42\nexit 42\n"
	sleepSrc := "sleep 5\n"
	entries := []agentproto.SignedScriptEntry{
		{
			ScriptID: "s-ok", ScriptName: "ok", Application: "main", Environment: "prod",
			ExecuteUser: currentUser.Username, ScriptType: "shell",
			Digest: agentproto.ScriptContentDigest(okSrc), Content: okSrc,
			Parameters: map[string]string{},
		},
		{
			ScriptID: "s-42", ScriptName: "fail42", Application: "main", Environment: "prod",
			ExecuteUser: currentUser.Username, ScriptType: "shell",
			Digest: agentproto.ScriptContentDigest(fail42Src), Content: fail42Src,
			Parameters: map[string]string{},
		},
		{
			ScriptID: "s-sleep", ScriptName: "sleep", Application: "main", Environment: "prod",
			ExecuteUser: currentUser.Username, ScriptType: "shell",
			Digest: agentproto.ScriptContentDigest(sleepSrc), Content: sleepSrc,
			Parameters: map[string]string{},
		},
	}
	paramSrc := "echo $ES_HEAP\n"
	entries = append(entries, agentproto.SignedScriptEntry{
		ScriptID: "s-param", ScriptName: "param", Application: "main", Environment: "prod",
		ExecuteUser: currentUser.Username, ScriptType: "shell",
		Digest: agentproto.ScriptContentDigest(paramSrc), Content: paramSrc,
		Parameters: map[string]string{"ES_HEAP": "[0-9]+g"},
	})
	bundle := agentproto.SignedScriptRegistry{
		Version: agentproto.ScriptRegistryVersion, NodeID: nodeID, ProjectID: "main",
		Revision: 1, KeyVersion: 1, IssuedAt: time.Now().UTC(), Scripts: entries,
	}
	if err := agentproto.SignScriptRegistry(&bundle, signingKey); err != nil {
		t.Fatal(err)
	}

	keyDelivered := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.ScriptRegistryKeyPath:
			if keyDelivered {
				w.WriteHeader(http.StatusConflict)
				return
			}
			keyDelivered = true
			_ = json.NewEncoder(w).Encode(agentproto.ScriptSigningKeyProvision{
				NodeID: nodeID, KeyVersion: 1, KeyHex: hex.EncodeToString(signingKey),
				IssuedAt: time.Now().UTC(),
			})
		case agentproto.ScriptRegistryPath:
			w.Header().Set(agentproto.ScriptKeyVersionHeader, "1")
			_ = json.NewEncoder(w).Encode(bundle)
		case agentproto.ScriptRegistryAckPath:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, err := newAgent(Options{
		ServerURL: srv.URL, NodeID: nodeID, Token: token,
		Root: t.TempDir(), AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SyncScriptRegistry(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 1. Normal exit 0 -> Success=true, ExitCode=0.
	resOK, _ := a.ApplyBasicOperation(context.Background(), &agentproto.OperationWork{
		Kind: "runscript", Application: "main", Environment: "prod",
		User: currentUser.Username, ScriptType: "shell",
		ScriptDigest: entries[0].Digest, Timeout: 10,
	})
	if !resOK.Success || resOK.Canceled || resOK.ExitCode == nil || *resOK.ExitCode != 0 {
		t.Fatalf("exit 0 result = %+v, want Success=true ExitCode=0", resOK)
	}

	// 2. Normal exit 42 -> Success=false, ExitCode=42.
	res42, _ := a.ApplyBasicOperation(context.Background(), &agentproto.OperationWork{
		Kind: "runscript", Application: "main", Environment: "prod",
		User: currentUser.Username, ScriptType: "shell",
		ScriptDigest: entries[1].Digest, Timeout: 10,
	})
	if res42.Success || res42.Canceled || res42.ExitCode == nil || *res42.ExitCode != 42 {
		t.Fatalf("exit 42 result = %+v, want Success=false ExitCode=42", res42)
	}

	// 3. Timeout -> Success=false, ExitCode MUST be nil (never guess 1).
	tctx, cancelTimeout := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancelTimeout()
	resTimeout, _ := a.ApplyBasicOperation(tctx, &agentproto.OperationWork{
		Kind: "runscript", Application: "main", Environment: "prod",
		User: currentUser.Username, ScriptType: "shell",
		ScriptDigest: entries[2].Digest, Timeout: 1,
	})
	if resTimeout.Success || resTimeout.Canceled || resTimeout.ExitCode != nil {
		t.Fatalf("timeout result = %+v, want Success=false ExitCode=nil", resTimeout)
	}

	// 4. Canceled -> Canceled=true, ExitCode MUST be nil.
	cctx, cancelNow := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancelNow()
	}()
	resCancel, _ := a.ApplyBasicOperation(cctx, &agentproto.OperationWork{
		Kind: "runscript", Application: "main", Environment: "prod",
		User: currentUser.Username, ScriptType: "shell",
		ScriptDigest: entries[2].Digest, Timeout: 5,
	})
	if resCancel.Success || !resCancel.Canceled || resCancel.ExitCode != nil {
		t.Fatalf("cancel result = %+v, want Canceled=true ExitCode=nil", resCancel)
	}

	// 5. Unregistered / never started -> Success=false, ExitCode MUST be nil.
	resUnreg, _ := a.ApplyBasicOperation(context.Background(), &agentproto.OperationWork{
		Kind: "runscript", Application: "main", Environment: "prod",
		User: currentUser.Username, ScriptType: "shell",
		ScriptDigest: agentproto.ScriptContentDigest("not-registered"), Timeout: 5,
	})
	if resUnreg.Success || resUnreg.Canceled || resUnreg.ExitCode != nil {
		t.Fatalf("unregistered result = %+v, want Success=false ExitCode=nil", resUnreg)
	}

	// 6. A refused parameter value is named by its key, never shown.
	resParam, _ := a.ApplyBasicOperation(context.Background(), &agentproto.OperationWork{
		Kind: "runscript", Application: "main", Environment: "prod",
		User: currentUser.Username, ScriptType: "shell",
		ScriptDigest: entries[3].Digest, Timeout: 5, Parameters: map[string]string{"ES_HEAP": "private-value"},
	})
	if resParam.Success || resParam.ExitCode != nil || resParam.Message != "参数 ES_HEAP 的值不符合已登记格式" {
		t.Fatalf("refused parameter result = %+v", resParam)
	}
}
