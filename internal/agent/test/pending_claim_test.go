package agent_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

// N-03: an idle agent asks for peer probes only when the claim answer lists
// them, with a full round every agentproto.FullPollEvery polls. A server that
// sends no list (an older server) still gets a probe claim on every round.
func TestAgentPollsOnlyPendingClaimPaths(t *testing.T) {
	credential := strings.Repeat("e", 64)
	var mode atomic.Int32 // 0: nothing pending, 1: probes pending, 2: no list
	var claims, probes atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent/v1/claim":
			claims.Add(1)
			switch mode.Load() {
			case 0:
				_, _ = fmt.Fprint(w, `{"work":null,"pending":[]}`)
			case 1:
				_, _ = fmt.Fprintf(w, `{"work":null,"pending":[%q]}`, agentproto.PendingPeerProbes)
			default:
				_, _ = fmt.Fprint(w, `{"work":null}`)
			}
			return
		case agentproto.PeerProbeClaimPath:
			probes.Add(1)
		}
		_, _ = fmt.Fprint(w, `{"work":null}`)
	}))
	defer api.Close()
	dir := t.TempDir()
	peers := filepath.Join(dir, "peers.json")
	if err := os.WriteFile(peers, []byte(`{"targets":[{"targetNode":"peer-b","address":"127.0.0.1","port":8443}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := enrollmentDirectory(filepath.Join(dir, "enrolled"))
	if err != nil {
		t.Fatal(err)
	}
	profile := enrollmentProfile{Version: 1, Phase: "online", ID: "enroll-pending", NodeID: "pending-node",
		Name: "host", Address: "127.0.0.1", Environment: "staging", AgentSHA256: strings.Repeat("a", 64),
		Server: api.URL, Credential: credential}
	if err := saveEnrollmentProfile(p, profile); err != nil {
		t.Fatal(err)
	}
	off := false
	run := func(m int32) (int64, int64) {
		mode.Store(m)
		c0, p0 := claims.Load(), probes.Load()
		ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
		defer cancel()
		if err := Run(ctx, Options{EnrollmentDir: p, PollInterval: 10 * time.Millisecond, PeerChecksFile: peers, ReportInventory: &off}); err != nil {
			t.Fatal(err)
		}
		return claims.Load() - c0, probes.Load() - p0
	}
	if c, pr := run(0); c < 20 || pr*4 > c {
		t.Fatalf("nothing pending: %d claims led to %d probe claims, want about one in %d", c, pr, agentproto.FullPollEvery)
	}
	if c, pr := run(1); c < 20 || pr < c-1 {
		t.Fatalf("probes pending: %d claims but only %d probe claims", c, pr)
	}
	if c, pr := run(2); c < 20 || pr < c-1 {
		t.Fatalf("server without a list: %d claims but only %d probe claims", c, pr)
	}
}
