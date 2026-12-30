package agent_test

import (
	"context"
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
	off := false
	if err := agent.Run(ctx, transport.Options{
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
