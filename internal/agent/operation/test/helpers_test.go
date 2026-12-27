package operation_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	scriptSigningKeyFilename     = operation.ScriptSigningKeyFilename
	signedScriptRegistryFilename = operation.SignedScriptRegistryFilename
)

type (
	Options                   = transport.Options
	agent                     = operation.Runner
	persistedScriptSigningKey = operation.PersistedScriptSigningKey
)

func newAgent(opts Options) (*agent, error) {
	c, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	return operation.NewRunner(c), nil
}

func newTestAgent(opts Options, base string, httpClient *http.Client) *agent {
	return operation.NewRunnerForTest(opts, base, httpClient)
}

func runNodeProcessCheck(ctx context.Context, procRoot string, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	operation.RunNodeProcessCheck(ctx, procRoot, spec, res)
}

// registeredScripts returns a node whose signed local cache holds the given
// scripts. The server is unreachable, so the node must work from the cache.
func registeredScripts(t *testing.T, scripts ...agentproto.SignedScriptEntry) *agent {
	t.Helper()
	const node = "node-registered-scripts"
	root, key := t.TempDir(), randomAgentTestKey(t)
	writeTestKeyFile(t, root, node, key, 1)
	for i := range scripts {
		scripts[i].Digest = agentproto.ScriptContentDigest(scripts[i].Content)
	}
	bundle := agentproto.SignedScriptRegistry{Version: agentproto.ScriptRegistryVersion, NodeID: node, ProjectID: "main",
		KeyVersion: 1, Revision: 1, IssuedAt: time.Now().UTC(), Scripts: scripts}
	if err := agentproto.SignScriptRegistry(&bundle, key); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, signedScriptRegistryFilename), raw, 0600); err != nil {
		t.Fatal(err)
	}
	a, err := newAgent(Options{ServerURL: "http://127.0.0.1:1", NodeID: node, Token: "sample-token", Root: root, AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	return a
}
