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

	"hiops/internal/agent"
	"hiops/internal/agent/enroll"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

// 只有队列里有作业时才请求作业接口。连通性检查还要定期回收过期租约。
func TestAgentPollsOnlyPendingClaimPaths(t *testing.T) {
	const rounds = 2 * agentproto.FullPollEvery
	for _, tc := range []struct {
		name, reply            string
		everyRound, operations bool
	}{
		{"idle", `{"work":null,"pending":[]}`, false, false},
		{"probes", fmt.Sprintf(`{"work":null,"pending":[%q]}`, agentproto.PendingPeerProbes), true, false},
		{"operations", fmt.Sprintf(`{"work":null,"pending":[%q]}`, agentproto.PendingOperations), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The next claim starts only when the previous poll (including
			// its probe, if any) has completed. Wall time is just a watchdog.
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			var claims atomic.Int32
			var probes, operations [rounds + 1]atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/agent/v1/claim":
					if claims.Add(1) > rounds {
						cancel()
						return
					}
					_, _ = fmt.Fprint(w, tc.reply)
					return
				case agentproto.OperationPrefix + "claim":
					if n := claims.Load(); n <= rounds {
						operations[n].Add(1)
					}
				case agentproto.ScriptRegistryKeyPath:
					w.WriteHeader(http.StatusNotFound)
					return
				case agentproto.PeerProbeClaimPath:
					if n := claims.Load(); n <= rounds {
						probes[n].Add(1)
					}
				}
				_, _ = fmt.Fprint(w, `{"work":null}`)
			}))
			defer api.Close()
			dir := t.TempDir()
			peers := filepath.Join(dir, "peers.json")
			if err := os.WriteFile(peers, []byte(`{"targets":[{"targetNode":"peer-b","address":"127.0.0.1","port":8443}]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			p, err := enroll.Directory(filepath.Join(dir, "enrolled"))
			if err != nil {
				t.Fatal(err)
			}
			profile := enroll.Profile{Version: 1, Phase: "online", ID: "enroll-pending", NodeID: "pending-node",
				Name: "host", Address: "127.0.0.1", AgentSHA256: strings.Repeat("a", 64),
				Server: api.URL, Credential: strings.Repeat("e", 64)}
			if err := enroll.SaveProfile(p, profile); err != nil {
				t.Fatal(err)
			}
			off := false
			if err := agent.Run(ctx, transport.Options{EnrollmentDir: p, PollInterval: time.Millisecond, PeerChecksFile: peers, ReportInventory: &off}); err != nil {
				t.Fatal(err)
			}
			if n := claims.Load(); n != rounds+1 {
				t.Fatalf("got %d claims, want %d completed rounds and the next claim", n, rounds)
			}
			for i := range probes {
				var jobs int32
				if i > 0 && tc.operations {
					jobs = 1
				}
				if got := operations[i].Load(); got != jobs {
					t.Errorf("round %d: operations=%d, want %d", i, got, jobs)
				}
				var want int32
				if i > 0 && (tc.everyRound || i%agentproto.FullPollEvery == 0) {
					want = 1
				}
				if got := probes[i].Load(); got != want {
					t.Errorf("round %d: got %d probe claims, want %d", i, got, want)
				}
			}
		})
	}
}
