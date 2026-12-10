package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/delivery"
	"hiops/internal/httpx"
)

func TestNodePeerProbeUsesActualSourceAgentPostgres(t *testing.T) {
	db := environmentTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("8e", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	const sourceToken = "controlled-source-node-token"
	const targetToken = "controlled-target-node-token"
	if _, err = db.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES ('peer-source','main','source','staging','127.0.0.2',$1),
 ('peer-target','main','target','staging','127.0.0.1',$2)`,
		releaseHash([]byte(sourceToken)), releaseHash([]byte(targetToken))); err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	api := httptest.NewServer(h)
	defer api.Close()
	allowed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer allowed.Close()
	denied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer denied.Close()
	var accepted, deniedConnections atomic.Int32
	observe := func(listener net.Listener, count *atomic.Int32) {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			count.Add(1)
			_ = conn.Close()
		}
	}
	go observe(allowed, &accepted)
	go observe(denied, &deniedConnections)
	port := allowed.Addr().(*net.TCPAddr).Port
	deniedPort := denied.Addr().(*net.TCPAddr).Port
	rootSource, rootTarget := t.TempDir(), t.TempDir()
	policyFile := filepath.Join(t.TempDir(), "allowed-peers.json")
	policy := portalInput{"targets": []portalInput{{"targetNode": "peer-target", "address": "127.0.0.1", "port": port}}}
	bytesPolicy, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(policyFile, bytesPolicy, 0600); err != nil {
		t.Fatal(err)
	}
	agents, stopAgents := context.WithCancel(ctx)
	done := make(chan error, 2)
	for _, options := range []agent.Options{
		{ServerURL: api.URL, NodeID: "peer-source", Token: sourceToken, Root: rootSource, PeerChecksFile: policyFile, PollInterval: 30 * time.Millisecond},
		{ServerURL: api.URL, NodeID: "peer-target", Token: targetToken, Root: rootTarget, PollInterval: 30 * time.Millisecond},
	} {
		go func() { done <- agent.Run(agents, options) }()
	}
	defer func() {
		stopAgents()
		for range 2 {
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("isolated agent shutdown: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("isolated agent did not exit")
			}
		}
	}()
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	for {
		var alive int
		if err = db.QueryRowContext(ctx, `SELECT count(*) FROM nodes WHERE project_id='main' AND id IN ('peer-source','peer-target') AND last_seen IS NOT NULL`).Scan(&alive); err != nil {
			t.Fatal(err)
		}
		if alive == 2 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("two isolated agents did not register heartbeats")
		case <-tick.C:
		}
	}
	request := func(method, path string, data portalInput, want int) portalInput {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(admin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var result portalInput
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s %s: HTTP %d %s", method, path, w.Code, w.Body)
		}
		return result
	}
	probe := func(number int) map[string]any {
		t.Helper()
		got := request("POST", originalConnection, portalInput{
			"sourceIp": []string{"127.0.0.2"},
			"targetIp": []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(number))},
		}, 200)
		return got["data"].([]any)[0].(map[string]any)
	}
	if refused := probe(port); refused["id"] != nil || refused["code"] != float64(3) {
		t.Fatal(refused)
	}
	permit := func(number int) {
		t.Helper()
		request("PUT", httpx.LegacyPrefix+"/api/v1/projects/main/nodes/peer-source/peer-permits", portalInput{"targetNode": "peer-target", "port": number}, 200)
	}
	permit(deniedPort)
	refused := probe(deniedPort)
	if refused["status"] != "refused" || deniedConnections.Load() != 0 {
		t.Fatal(refused, deniedConnections.Load())
	}
	permit(port)
	reached := probe(port)
	if reached["status"] != "reachable" || reached["code"] != float64(0) || accepted.Load() != 1 ||
		reached["sourceIp"] != "127.0.0.2" || reached["target"] != net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) {
		t.Fatal(reached, accepted.Load())
	}
	tokenReply := request("POST", originalSaltAPI+"/login", portalInput{"hostList": []string{"peer-source"}}, 200)
	token := tokenReply["return"].([]any)[0].(map[string]any)["token"].(string)
	salt := request("POST", originalSaltAPI, portalInput{"fun": "test.remote", "tgt": []string{"source"}, "token": token,
		"targetIps": []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}}, 200)
	if salt["data"].([]any)[0].(map[string]any)["code"] != float64(0) || accepted.Load() != 2 {
		t.Fatal(salt, accepted.Load())
	}
	history := request("GET", httpx.LegacyPrefix+"/api/v1/environments/main/peer-probes/"+reached["id"].(string), nil, 200)
	if history["status"] != "reachable" || history["sourceNode"] != "peer-source" || history["targetNode"] != "peer-target" {
		t.Fatal(history)
	}
	if err = allowed.Close(); err != nil {
		t.Fatal(err)
	}
	unreachable := probe(port)
	if unreachable["status"] != "unreachable" || unreachable["code"] != float64(1) {
		t.Fatal(unreachable)
	}
	var receipts int
	if err = db.QueryRow(`SELECT count(*) FROM relay_node_peer_probes WHERE project_id='main'
 AND source_node='peer-source' AND target_node='peer-target' AND finished_at IS NOT NULL`).Scan(&receipts); err != nil || receipts != 4 {
		t.Fatal(receipts, err)
	}
}
