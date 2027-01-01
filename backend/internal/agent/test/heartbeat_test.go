package agent_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"hiops/internal/agent"
	"hiops/internal/agent/enroll"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func TestScriptTransferKeepsPolling(t *testing.T) {
	const node = "script-busy"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	key := []byte(strings.Repeat("x", agentproto.ScriptSigningKeyBytes))
	digest := agentproto.ScriptContentDigest("echo ok")
	reg := agentproto.SignedScriptRegistry{
		NodeID: node, ProjectID: "main", KeyVersion: 1, Revision: 1, IssuedAt: time.Now().UTC(),
		Scripts: []agentproto.SignedScriptEntry{{Environment: "main", ScriptRevision: 1, ScriptID: "one", ScriptName: "demo", ScriptType: "shell", Digest: digest, SizeBytes: 7}},
	}
	if err := agentproto.SignScriptRegistry(&reg, key); err != nil {
		t.Fatal(err)
	}
	var claims, downloads, receipts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.ReleaseClaimPath:
			if downloads.Load() > 0 && claims.Add(1) == 3 {
				cancel()
			}
			_, _ = io.WriteString(w, `{"work":null,"pending":[]}`)
		case agentproto.ScriptRegistryKeyPath:
			_ = json.NewEncoder(w).Encode(agentproto.ScriptSigningKeyProvision{NodeID: node, KeyVersion: 1, KeyHex: hex.EncodeToString(key), IssuedAt: time.Now().UTC()})
		case agentproto.ScriptRegistryPath:
			_ = json.NewEncoder(w).Encode(reg)
		case agentproto.ScriptRegistryFilePrefix + digest:
			downloads.Add(1)
			select {
			case <-ctx.Done():
			case <-r.Context().Done():
			}
		case agentproto.ScriptRegistryAckPath:
			receipts.Add(1)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer api.Close()
	p, err := enroll.Directory(filepath.Join(t.TempDir(), "node"))
	if err != nil {
		t.Fatal(err)
	}
	if err = enroll.SaveProfile(p, enroll.Profile{Version: 1, Phase: "online", ID: "enroll-script", NodeID: node, Name: "worker", Address: "127.0.0.1", AgentSHA256: strings.Repeat("b", 64), Server: api.URL, Credential: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if err = agent.Run(ctx, transport.Options{EnrollmentDir: p, PollInterval: 10 * time.Millisecond, SkipInventory: true}); err != nil {
		t.Fatal(err)
	}
	if claims.Load() < 3 || downloads.Load() != 1 || receipts.Load() != 0 {
		t.Fatalf("claims=%d downloads=%d receipts=%d", claims.Load(), downloads.Load(), receipts.Load())
	}
}

func TestHeartbeatRequiresRegisteredRoute(t *testing.T) {
	api := httptest.NewServer(http.NotFoundHandler())
	defer api.Close()
	c, err := transport.NewClient(transport.Options{ServerURL: api.URL, NodeID: "heartbeat", Token: "sample", Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Heartbeat(t.Context()); err == nil {
		t.Fatal("unavailable heartbeat accepted")
	}
}

type heartbeatTrace struct{ sent []time.Time }

func (tr *heartbeatTrace) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == agentproto.HeartbeatPath {
		tr.sent = append(tr.sent, time.Now())
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"work":null,"pending":[]}`))}, nil
}

func TestAgentHeartbeatCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		trace := &heartbeatTrace{}
		c, err := transport.NewClient(transport.Options{ServerURL: "http://127.0.0.1", NodeID: "test", Token: "sample", Root: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		c.HTTP.Transport = trace
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go c.KeepHeartbeat(ctx)
		poll := func() {
			for range 25 {
				if _, err := c.Claim(ctx, nil); err != nil {
					t.Fatal(err)
				}
				time.Sleep(3 * time.Second)
			}
		}
		poll()
		last := time.Now().Add(-3 * time.Second)
		time.Sleep(3 * 30 * time.Second)
		poll()
		cancel()
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(trace.sent) != 3 {
			t.Fatalf("busy: got %d heartbeats, want 3", len(trace.sent))
		}
		for i, at := range trace.sent {
			if at.Sub(last) != time.Duration(i+1)*30*time.Second {
				t.Errorf("heartbeat %d after %s", i+1, at.Sub(last))
			}
		}
	})
}

// 用实际 HTTP 请求确认领取阻塞后，心跳不依赖原请求完成。
func TestAgentHeartbeatWhileBusy(t *testing.T) {
	credential := strings.Repeat("d", 64)
	const interval = 200 * time.Millisecond
	var blocked, received atomic.Bool
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.HeartbeatPath:
			if r.Header.Get("X-Node-ID") != "busy-node" || r.Header.Get("Authorization") != "Bearer "+credential {
				t.Error("heartbeat omitted the node identity")
			}
			if !blocked.Load() {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			received.Store(true)
			w.WriteHeader(http.StatusNoContent)
			cancel()
			return
		case agentproto.ReleaseClaimPath:
			blocked.Store(true)
			select {
			case <-r.Context().Done():
			case <-ctx.Done():
			}
			return
		}
		_, _ = fmt.Fprint(w, `{"work":null,"pending":[]}`)
	}))
	defer api.Close()
	p, err := enroll.Directory(filepath.Join(t.TempDir(), "enrolled"))
	if err != nil {
		t.Fatal(err)
	}
	profile := enroll.Profile{Version: 1, Phase: "online", ID: "enroll-busy", NodeID: "busy-node",
		Name: "host", Address: "127.0.0.1", AgentSHA256: strings.Repeat("a", 64),
		Server: api.URL, Credential: credential}
	if err := enroll.SaveProfile(p, profile); err != nil {
		t.Fatal(err)
	}
	if err := agent.Run(ctx, transport.Options{
		EnrollmentDir: p, PollInterval: 10 * time.Millisecond, HeartbeatInterval: interval, SkipInventory: true,
	}); err != nil {
		t.Fatal(err)
	}
	if !blocked.Load() {
		t.Fatal("agent did not reach the blocked claim")
	}
	if !received.Load() {
		t.Fatal("agent sent no heartbeat while a call kept it from polling")
	}
}
