package agent_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

// TestAgentHeartbeatWhileBusy checks N-02: while one call keeps the node from polling, the
// agent sends heartbeats, and it sends none while it polls normally.
func TestAgentHeartbeatWhileBusy(t *testing.T) {
	credential := strings.Repeat("d", 64)
	var blockClaim atomic.Bool
	var heartbeats atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentproto.HeartbeatPath:
			if r.Header.Get("X-Node-ID") != "busy-node" || r.Header.Get("Authorization") != "Bearer "+credential {
				t.Error("heartbeat omitted the node identity")
			}
			heartbeats.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		case "/agent/v1/claim":
			if blockClaim.Load() {
				select {
				case <-r.Context().Done():
				case <-time.After(600 * time.Millisecond):
				}
			}
		}
		_, _ = fmt.Fprint(w, `{"work":null}`)
	}))
	defer api.Close()
	p, err := enrollmentDirectory(filepath.Join(t.TempDir(), "enrolled"))
	if err != nil {
		t.Fatal(err)
	}
	profile := enrollmentProfile{Version: 1, Phase: "online", ID: "enroll-busy", NodeID: "busy-node",
		Name: "host", Address: "127.0.0.1", Environment: "staging", AgentSHA256: strings.Repeat("a", 64),
		Server: api.URL, Credential: credential}
	if err := saveEnrollmentProfile(p, profile); err != nil {
		t.Fatal(err)
	}
	off := false
	run := func(d time.Duration) {
		ctx, cancel := context.WithTimeout(t.Context(), d)
		defer cancel()
		if err := Run(ctx, Options{EnrollmentDir: p, PollInterval: 10 * time.Millisecond, HeartbeatInterval: 80 * time.Millisecond, ReportInventory: &off}); err != nil {
			t.Fatal(err)
		}
	}
	run(400 * time.Millisecond)
	if n := heartbeats.Load(); n != 0 {
		t.Fatalf("agent sent %d heartbeats while polling normally", n)
	}
	blockClaim.Store(true)
	run(500 * time.Millisecond)
	if heartbeats.Load() == 0 {
		t.Fatal("agent sent no heartbeat while a call kept it from polling")
	}
}
