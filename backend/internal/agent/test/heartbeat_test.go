package agent_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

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

// TestAgentHeartbeatWhileBusy checks N-02: while one call keeps the node from polling, the
// agent sends heartbeats, and it sends none while it polls normally.
func TestAgentHeartbeatWhileBusy(t *testing.T) {
	credential := strings.Repeat("d", 64)
	const interval = 200 * time.Millisecond
	// Count from the first actual poll, not from process startup. Leave a
	// claim in flight until the independent heartbeat has reached the server.
	firstClaim := sync.OnceValue(time.Now)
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
				t.Error("agent sent a heartbeat while polling normally")
			}
			received.Store(true)
			w.WriteHeader(http.StatusNoContent)
			cancel()
			return
		case "/agent/v1/claim":
			if time.Since(firstClaim()) >= 2*interval {
				blocked.Store(true)
				select {
				case <-r.Context().Done():
				case <-ctx.Done():
				}
				return
			}
		}
		_, _ = fmt.Fprint(w, `{"work":null,"pending":[]}`)
	}))
	defer api.Close()
	p, err := enrollmentDirectory(filepath.Join(t.TempDir(), "enrolled"))
	if err != nil {
		t.Fatal(err)
	}
	profile := enrollmentProfile{Version: 1, Phase: "online", ID: "enroll-busy", NodeID: "busy-node",
		Name: "host", Address: "127.0.0.1", AgentSHA256: strings.Repeat("a", 64),
		Server: api.URL, Credential: credential}
	if err := saveEnrollmentProfile(p, profile); err != nil {
		t.Fatal(err)
	}
	off := false
	if err := Run(ctx, Options{
		EnrollmentDir: p, PollInterval: 10 * time.Millisecond, HeartbeatInterval: interval, ReportInventory: &off,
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
