package operation_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func newAgent(opts transport.Options) (*operation.Runner, error) {
	c, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	return operation.NewRunner(c), nil
}

// registeredScripts returns a node whose signed local cache holds the given
// scripts. The server is unreachable, so the node must work from the cache.
func registeredScripts(t *testing.T, bodies map[string]string, scripts ...agentproto.SignedScriptEntry) *operation.Runner {
	t.Helper()
	const node = "node-registered-scripts"
	root, key := t.TempDir(), randomAgentTestKey(t)
	writeTestKeyFile(t, root, node, key, 1)
	dir := filepath.Join(root, operation.ScriptCacheDirectory)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range scripts {
		sc := &scripts[i]
		data := bodies[sc.ScriptID]
		sc.Digest = agentproto.ScriptContentDigest(data)
		sc.SizeBytes = int64(len(data))
		if err := os.WriteFile(filepath.Join(dir, sc.Digest), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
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
	if err := os.WriteFile(filepath.Join(root, operation.SignedScriptRegistryFilename), raw, 0600); err != nil {
		t.Fatal(err)
	}
	a, err := newAgent(transport.Options{ServerURL: "http://127.0.0.1:1", NodeID: node, Token: "sample-token", Root: root, AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	return a
}
