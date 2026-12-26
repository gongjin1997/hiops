package app_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"

	"hiops/internal/agent"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/node/enroll"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit"

	"hiops/internal/httpx"
	"hiops/internal/iam"

	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"hiops/internal/delivery/wire"
)

// --- from node_agent_install_test.go ---
func TestNodeSupervisorInstallsUpgradesRollsBackPostgres(t *testing.T) {
	oldMask := syscall.Umask(0077)
	t.Cleanup(func() { syscall.Umask(oldMask) })
	db := environmentTestDB(t)
	t.Setenv("HIOPS_AGENT_REPORT_INVENTORY", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: strings.Repeat("7d", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	const secret = "provision-fixture-node-token"
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES('provision-fixture','main','provision-node','staging','127.0.0.8',$1)`, releaseHash([]byte(secret))); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO cmdb_instances(kind,id,payload)
VALUES ('cmdb_host_t','provision-asset','{"id":"provision-asset","appid":"main","host_name":"provision-node","host_innerip":"127.0.0.8"}')`); err != nil {
		t.Fatal(err)
	}
	router := s.Handler(nil)
	server := httptest.NewServer(router)
	defer server.Close()
	admin := loginProjectionUser(t, router, "admin")
	root, state := t.TempDir(), t.TempDir()
	releases := t.TempDir()
	trust := map[string]string{}
	digest := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	for _, build := range []struct{ version, flags, target string }{
		{"1.0.0", "", "./cmd/hiops-agent"}, {"2.0.0", "-s -w", "./cmd/hiops-agent"},
		{"3.0.0", "-s -w", "fixture-failing-go-binary"},
	} {
		dir := filepath.Join(releases, build.version)
		if err = os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		artifact := filepath.Join(dir, "hiops-agent")
		target := build.target
		if target == "fixture-failing-go-binary" {
			target = filepath.Join(t.TempDir(), "main.go")
			if err = os.WriteFile(target, []byte("package main\nimport \"os\"\nfunc main(){os.Exit(2)}\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"build", "-buildvcs=false", "-o", artifact}
		if build.flags != "" {
			args = append(args, "-ldflags", build.flags)
		}
		args = append(args, target)
		command := exec.CommandContext(ctx, "go", args...)
		command.Dir = "../../.."
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("isolated agent binary build: %v\n%s", err, out)
		}
		trust[build.version] = digest(artifact)
	}
	if trust["1.0.0"] == trust["2.0.0"] {
		t.Fatal("test releases must have different digests")
	}
	writeJSONFile := func(name string, value any) {
		t.Helper()
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		tm := name + ".new"
		if err = os.WriteFile(tm, payload, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.Rename(tm, name); err != nil {
			t.Fatal(err)
		}
	}
	policy := filepath.Join(releases, "trust.json")
	writeJSONFile(policy, trust)
	stage := func(version string) {
		writeJSONFile(filepath.Join(releases, "release.json"), agentproto.ProvisionCandidate{Version: version, Digest: trust[version]})
	}
	stage("1.0.0")
	agentCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- agent.RunSupervisor(agentCtx, agent.SupervisorOptions{StateDir: state, ReleasesDir: releases, TrustFile: policy,
			Agent: agent.Options{ServerURL: server.URL, NodeID: "provision-fixture", Token: secret, Root: root, PollInterval: 100 * time.Millisecond}})
	}()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("supervisor shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("supervisor did not shut down")
		}
	}()
	wait := func(label string, check func() bool) {
		t.Helper()
		local, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		ticker := time.NewTicker(80 * time.Millisecond)
		defer ticker.Stop()
		for !check() {
			select {
			case <-local.Done():
				t.Fatal("timed out waiting for " + label)
			case <-ticker.C:
			}
		}
	}
	awaitCandidate := func(version string) {
		t.Helper()
		wait("candidate "+version, func() bool {
			var actual string
			return db.QueryRowContext(ctx, `SELECT digest FROM node_agent_candidates WHERE node_id='provision-fixture' AND version=$1`, version).Scan(&actual) == nil &&
				actual == trust[version]
		})
	}
	submit := func(action, version string) string {
		t.Helper()
		body := portalInput{"action": action}
		if version != "" {
			body["version"] = version
		}
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", testNativeAPI+"/environments/main/nodes/provision-fixture/provision", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(admin)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var out portalInput
		if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["status"] != "queued" {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
		id, _ := out["id"].(string)
		if id == "" {
			t.Fatalf("%s returned empty task id: %v", action, out)
		}
		return id
	}

	awaitReceipt := func(id, want, version string) {
		t.Helper()
		wait(want+" "+version, func() bool {
			var out portalInput
			identityRequest(t, router, "GET", testNativeAPI+"/environments/main/nodes/provision-fixture/provision/"+id, nil, admin, 200, &out)
			status, _ := out["status"].(string)
			observed, _ := out["observedSha256"].(string)
			if status == "queued" || status == "leased" {
				return false
			}
			if status != want || observed != trust[version] {
				t.Fatalf("want %s/%s got %s/%s", want, trust[version], status, observed)
			}
			return true
		})
	}
	awaitCandidate("1.0.0")
	viewer := grantProjectionUser(t, router, admin, "main", "provision-viewer", "viewer")
	observer := loginProjectionUser(t, router, viewer.Username)
	// Exercise permission, target identity and candidate selection on the current API.
	const provision = testNativeAPI + "/environments/main/nodes/provision-fixture/provision"
	input := portalInput{"action": "install", "version": "1.0.0"}
	identityRequest(t, router, "POST", provision, input, observer, 403, nil)
	identityRequest(t, router, "POST", testNativeAPI+"/environments/main/nodes/unregistered/provision", input, admin, 404, nil)
	installedID := submit("install", "1.0.0")
	awaitReceipt(installedID, "succeeded", "1.0.0")
	wait("local inventory from installed Go Agent", func() bool {
		var state string
		return envDB.QueryRowContext(ctx, `SELECT coalesce(payload->>'agent_status','')
FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='provision-asset'`).Scan(&state) == nil && state == "true"
	})
	active := filepath.Join(state, "hiops-agent")
	if digest(active) != trust["1.0.0"] {
		t.Fatal("first real executable absent")
	}
	stage("2.0.0")
	awaitCandidate("2.0.0")
	upgraded := submit("upgrade", "2.0.0")
	awaitReceipt(upgraded, "succeeded", "2.0.0")
	if digest(active) != trust["2.0.0"] {
		t.Fatal("second real executable absent")
	}
	stage("3.0.0")
	awaitCandidate("3.0.0")
	rolledBack := submit("upgrade", "3.0.0")
	awaitReceipt(rolledBack, "rolled_back", "2.0.0")
	if digest(active) != trust["2.0.0"] {
		t.Fatal("previous executable was not restored")
	}
	uninstalled := submit("uninstall", "")
	awaitReceipt(uninstalled, "succeeded", "")
	if _, err = os.Stat(active); !os.IsNotExist(err) {
		t.Fatal("uninstalled node still has an active executable", err)
	}
	stage("2.0.0")
	reinstalled := submit("install", "2.0.0")
	awaitReceipt(reinstalled, "succeeded", "2.0.0")
	if digest(active) != trust["2.0.0"] {
		t.Fatal("real Agent was not reinstalled")
	}
	var observations int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM node_agent_boot_observations WHERE node_id='provision-fixture'`).Scan(&observations); err != nil || observations != 4 {
		t.Fatal("not all four real process starts were observed", observations, err)
	}

	// The node page picks a verified release and shows what happened before.
	var kept enroll.NodeAgentMaintenance
	identityRequest(t, router, "GET", provision, nil, observer, 200, &kept)
	versions := map[string]string{}
	for _, c := range kept.Candidates {
		versions[c.Version] = c.SHA256
	}
	if len(versions) != 3 || versions["1.0.0"] != trust["1.0.0"] || versions["3.0.0"] != trust["3.0.0"] {
		t.Fatalf("candidates %v", versions)
	}
	history := []string{}
	for _, item := range kept.Items {
		if item.Actor == "" || item.FinishedAt == nil {
			t.Fatalf("unfinished maintenance %+v", item)
		}
		history = append(history, item.Action+" "+item.Version+" "+item.Status)
	}
	if want := []string{"install 2.0.0 succeeded", "uninstall  succeeded", "upgrade 3.0.0 rolled_back", "upgrade 2.0.0 succeeded", "install 1.0.0 succeeded"}; !slices.Equal(history, want) {
		t.Fatalf("maintenance history %q, want %q", history, want)
	}
	identityRequest(t, router, "GET", testNativeAPI+"/environments/main/nodes/unregistered/provision", nil, observer, 404, nil)
}

// --- from node_peer_probe_test.go ---
func TestNodePeerProbeUsesActualSourceAgentPostgres(t *testing.T) {
	t.Run("current", func(t *testing.T) { exercisePeerSource(t, checkCurrentPeerSource) })
	t.Run("originalConnectionAndSalt", func(t *testing.T) { exercisePeerSource(t, checkOriginalPeerSource) })
}

type peerSample struct {
	db               *sql.DB
	request          func(method, path string, data portalInput, want int) portalInput
	original         func(path string, data portalInput) portalInput
	permit           func(number int)
	accepted, denied *atomic.Int32
	listener         net.Listener
	port, deniedPort int
	ctx              context.Context
}

func exercisePeerSource(t *testing.T, check func(*testing.T, peerSample)) {
	db := environmentTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: strings.Repeat("8e", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	const sourceToken = "controlled-source-node-token"
	const targetToken = "controlled-target-node-token"
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES ('peer-source','main','source','staging','127.0.0.2',$1),
 ('peer-target','main','target','staging','127.0.0.1',$2)`, releaseHash([]byte(sourceToken)), releaseHash([]byte(targetToken))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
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
		if err = db.QueryRowContext(ctx, `SELECT count(*) FROM node_agents WHERE project_id='main' AND id IN ('peer-source','peer-target') AND last_seen IS NOT NULL`).Scan(&alive); err != nil {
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
	call := func(handler http.Handler, method, path string, data portalInput, want int) portalInput {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(admin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var result portalInput
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s %s: HTTP %d %s", method, path, w.Code, w.Body)
		}
		return result
	}
	request := func(method, path string, data portalInput, want int) portalInput {
		t.Helper()
		return call(h, method, path, data, want)
	}
	permit := func(number int) {
		t.Helper()
		request("PUT", httpx.APIV1Prefix+"/environments/main/nodes/peer-source/peer-permits", portalInput{"targetNode": "peer-target", "port": number}, 200)
	}

	// A separate in-process mux exercises the retained legacy adapter with
	// its real environment and session checks. It is never served by the web
	// listener. TestRetiredHTTPEntrypointsPostgres checks the public 404s.
	compatibility := historicalHandler(t, s)
	original := func(path string, data portalInput) portalInput {
		t.Helper()
		return call(compatibility, "POST", path, data, 200)
	}
	check(t, peerSample{db: db, request: request, original: original, permit: permit, accepted: &accepted, denied: &deniedConnections, listener: allowed, port: port, deniedPort: deniedPort, ctx: ctx})
}

func checkOriginalPeerSource(t *testing.T, f peerSample) {
	db, request, permit, accepted, deniedConnections := f.db, f.request, f.permit, f.accepted, f.denied
	allowed, port, deniedPort := f.listener, f.port, f.deniedPort
	probe := func(number int) map[string]any {
		t.Helper()
		got := f.original(originalConnection, portalInput{
			"sourceIp": []string{"127.0.0.2"},
			"targetIp": []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(number))},
		})
		return got["data"].([]any)[0].(map[string]any)
	}
	if refused := probe(port); refused["id"] != nil || refused["code"] != float64(3) {
		t.Fatal(refused)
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
	tokenReply := f.original(originalSaltAPI+"/login", portalInput{"hostList": []string{"peer-source"}})
	token := tokenReply["return"].([]any)[0].(map[string]any)["token"].(string)
	salt := f.original(originalSaltAPI, portalInput{"fun": "test.remote", "tgt": []string{"source"}, "token": token,
		"targetIps": []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}})
	if salt["data"].([]any)[0].(map[string]any)["code"] != float64(0) || accepted.Load() != 2 {
		t.Fatal(salt, accepted.Load())
	}
	history := request("GET", httpx.APIV1Prefix+"/environments/main/peer-probes/"+reached["id"].(string), nil, 200)
	if history["status"] != "reachable" || history["sourceNode"] != "peer-source" || history["targetNode"] != "peer-target" {
		t.Fatal(history)
	}
	if err := allowed.Close(); err != nil {
		t.Fatal(err)
	}
	unreachable := probe(port)
	if unreachable["status"] != "unreachable" || unreachable["code"] != float64(1) {
		t.Fatal(unreachable)
	}
	var receipts int
	if err := db.QueryRow(`SELECT count(*) FROM node_peer_probes WHERE project_id='main'
 AND source_node='peer-source' AND target_node='peer-target' AND finished_at IS NOT NULL`).Scan(&receipts); err != nil || receipts != 4 {
		t.Fatal(receipts, err)
	}
}

// Exercise only the current API. Both agents share a private server. Only
// the source has the local allowance for this temporary loopback listener.
func checkCurrentPeerSource(t *testing.T, f peerSample) {
	const base = httpx.APIV1Prefix + "/environments/main"
	const start = base + "/nodes/peer-source/peer-probes"
	input := func(port int) portalInput { return portalInput{"targetNode": "peer-target", "port": port} }
	if got := f.request("POST", start, input(f.port), 404); got["id"] != nil || f.accepted.Load() != 0 {
		t.Fatal("unpermitted", got)
	}
	seen := map[string]bool{}
	probe := func(port int, want string) {
		t.Helper()
		queued := f.request("POST", start, input(port), 202)
		id, _ := queued["id"].(string)
		if id == "" || seen[id] || queued["status"] != "queued" {
			t.Fatal(queued)
		}
		seen[id] = true
		verify := func(row portalInput) {
			t.Helper()
			if row["id"] != id || row["sourceNode"] != "peer-source" || row["targetNode"] != "peer-target" || row["port"] != float64(port) {
				t.Fatal(row)
			}
		}
		verify(queued)
		for {
			row := f.request("GET", base+"/peer-probes/"+id, nil, 200)
			verify(row)
			if row["status"] == want {
				break
			}
			if row["status"] != "queued" && row["status"] != "leased" {
				t.Fatal(row, want)
			}
			select {
			case <-f.ctx.Done():
				t.Fatal("missing final peer receipt", id)
			case <-time.After(20 * time.Millisecond):
			}
		}
		var match bool
		err := f.db.QueryRowContext(f.ctx, `SELECT host(source_address)='127.0.0.2' AND host(target_address)='127.0.0.1'
   AND source_node='peer-source' AND target_node='peer-target' AND target_port=$2 AND status=$3 AND finished_at IS NOT NULL
   FROM node_peer_probes WHERE project_id='main' AND id=$1`, id, port, want).Scan(&match)
		if err != nil || !match {
			t.Fatal("mismatched source or target", id, err)
		}
	}
	f.permit(f.deniedPort)
	probe(f.deniedPort, "refused")
	if f.denied.Load() != 0 {
		t.Fatal("locally denied connection reached listener")
	}
	f.permit(f.port)
	probe(f.port, "reachable")
	if f.accepted.Load() != 1 {
		t.Fatal("missing loopback connection")
	}
	if err := f.listener.Close(); err != nil {
		t.Fatal(err)
	}
	probe(f.port, "unreachable")
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM node_peer_probes WHERE project_id='main' AND source_node='peer-source'").Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
}

// TestNodeLocalServiceClaimedByAgentLoopPostgres runs two real agents: the one with a services
// file must claim the local service action queued from the nodes page and report back; the one
// without never polls for such actions, so its request stays queued.
func TestNodeLocalServiceClaimedByAgentLoopPostgres(t *testing.T) {
	db := environmentTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: strings.Repeat("8f", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	const serviceToken = "local-service-node-token"
	const plainToken = "plain-node-token"
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES ('service-node','main','service','staging','127.0.0.2',$1),
 ('plain-node','main','plain','staging','127.0.0.3',$2)`, releaseHash([]byte(serviceToken)), releaseHash([]byte(plainToken))); err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	api := httptest.NewServer(h)
	defer api.Close()
	// The unit does not exist, so the status query fails whether or not the machine runs systemd:
	// the action ends as failed, which shows the node claimed it and sent a receipt.
	unit := "hiops-lifecycle-fixture-" + strconv.FormatInt(time.Now().UnixNano(), 36) + ".service"
	policyFile := filepath.Join(t.TempDir(), "services.json")
	policy, err := json.Marshal(portalInput{"services": []portalInput{{
		"application": "main", "environment": "staging", "unit": unit, "healthURL": "http://127.0.0.1:9/health",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(policyFile, policy, 0600); err != nil {
		t.Fatal(err)
	}
	agents, stopAgents := context.WithCancel(ctx)
	done := make(chan error, 2)
	for _, options := range []agent.Options{
		{ServerURL: api.URL, NodeID: "service-node", Token: serviceToken, Root: t.TempDir(), ServicesFile: policyFile, PollInterval: 30 * time.Millisecond},
		{ServerURL: api.URL, NodeID: "plain-node", Token: plainToken, Root: t.TempDir(), PollInterval: 30 * time.Millisecond},
	} {
		go func() { done <- agent.Run(agents, options) }()
	}
	defer func() {
		stopAgents()
		for range 2 {
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("agent shutdown: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("agent did not exit")
			}
		}
	}()
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	wait := func(what string, ready func() bool) {
		t.Helper()
		for !ready() {
			select {
			case <-ctx.Done():
				t.Fatal(what)
			case <-tick.C:
			}
		}
	}
	wait("two agents did not register heartbeats", func() bool {
		var alive int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM node_agents WHERE project_id='main' AND id IN ('service-node','plain-node') AND last_seen IS NOT NULL`).Scan(&alive); err != nil {
			t.Fatal(err)
		}
		return alive == 2
	})
	submit := func(node string) string {
		t.Helper()
		var queued struct {
			ID string `json:"id"`
		}
		identityRequest(t, h, "POST", testNativeAPI+"/environments/main/node-lifecycle", map[string]string{"nodeId": node, "action": "status"}, admin, http.StatusAccepted, &queued)
		return queued.ID
	}
	status := func(id string) (string, bool) {
		t.Helper()
		var value string
		var finished bool
		if err := db.QueryRowContext(ctx, `SELECT status, finished_at IS NOT NULL FROM node_service_operations WHERE id=$1`, id).Scan(&value, &finished); err != nil {
			t.Fatal(err)
		}
		return value, finished
	}
	claimed, idle := submit("service-node"), submit("plain-node")
	wait("the agent with a services file did not claim the local service action", func() bool {
		value, finished := status(claimed)
		if value != "queued" && value != "leased" && value != "failed" {
			t.Fatalf("local service action for a missing unit ended as %q", value)
		}
		return value == "failed" && finished
	})
	// Ten more poll intervals: an agent that polled for local service actions would have taken it.
	for range 10 {
		<-tick.C
	}
	if value, finished := status(idle); value != "queued" || finished {
		t.Fatalf("an agent without a services file touched a local service action: %q finished=%t", value, finished)
	}
}

// --- from installed_services_test.go ---
const testInstalledServices = testNativeAPI + "/environments/main/host-services"

func TestInstalledServiceOperationsPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	grantProjectionUser(t, h, admin, "main", "service-viewer", "viewer")
	viewer := loginProjectionUser(t, h, "service-viewer")
	grantProjectionUser(t, h, admin, "main", "service-operator", "operator")
	operator := loginProjectionUser(t, h, "service-operator")
	delegated := grantProjectionUser(t, h, admin, "main", "service-admin", "admin")
	delegate := loginProjectionUser(t, h, delegated.Username)
	foreign := createProjectionEnvironment(t, h, admin, "主机服务隔离环境")

	envDB := mainEnvDB(t, s)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	envExec := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const host = "managed-install-node"
	const spare = "spare-install-node"
	const token = "test-installed-service-node-credential"
	for _, node := range []string{host, spare} {
		exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES($1,'main',$1,'staging','192.0.2.20',$2)`, node, releaseHash([]byte(token)))
	}
	envExec(`INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('svc-config','main','main','staging','staging','config','release',1);
 INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding)
 VALUES('svc-config',1,'svc-config-v1',convert_to('node.name: managed','UTF8'),'utf8')`)
	manifest := []byte(`{"kind":"elasticsearch","version":"8.19.25","sha512":"` + strings.Repeat("a", 128) + `"}`)
	for _, artifact := range []struct {
		ID, Version string
		Body        []byte
	}{
		{"search-v1", "8.19.25", manifest},
		{"search-v2", "8.19.26", []byte(strings.ReplaceAll(string(manifest), "8.19.25", "8.19.26"))},
		{"elf-fixture", "1.1", []byte("\x7fELF test release fixture")},
	} {
		envExec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES ($1,'main','main','release',$1,$2,'package',$3,octet_length($4::bytea),'inline','inline://'||$1,'Release',$4::bytea)`,
			artifact.ID, artifact.Version, releaseHash(artifact.Body), artifact.Body)
	}
	release := func(node, app, artifact, format string) releaseRecord {
		t.Helper()
		var out releaseRecord
		in := releaseInput{PackageFormat: format, Name: artifact, Application: app, Environment: "staging",
			ArtifactID: artifact, ConfigVersionID: "svc-config-v1", NodeIDs: []string{node}}
		identityRequest(t, h, "POST", testNativeAPI+"/environments/main/releases", in, admin, 201, &out)
		return out
	}
	installClaim := func(node string) *releaseWork {
		t.Helper()
		req := httptest.NewRequest("POST", agentAPIPrefix+"/claim", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Node-ID", node)
		req.Header.Set("X-HiOPS-Software-Install", "1")
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		expectEnrollmentCode(t, resp, 200)
		var out struct{ Work *releaseWork }
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Work
	}
	installFinish := func(node string, job releaseRecord, work *releaseWork) {
		t.Helper()
		if work == nil || work.ReleaseID != job.ID || work.TaskID != job.Nodes[0].ID {
			t.Fatalf("unexpected install lease for release %s: %+v", job.ID, work)
		}
		report := releaseTaskReport{LeaseToken: work.LeaseToken, Status: "succeeded", Progress: 100, Message: "已确认安装"}
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentAPIPrefix+"/tasks/"+work.TaskID+"/report", node, token, report), 200)
	}
	list := func(path string, cookie *http.Cookie, want int) []installedService {
		t.Helper()
		var out catalogItems[installedService]
		identityRequest(t, h, "GET", path, nil, cookie, want, &out)
		return out.Items
	}
	servicePath := testInstalledServices + "/" + host + "/operations"
	history := func() []installedServiceOperation {
		t.Helper()
		var out catalogItems[installedServiceOperation]
		identityRequest(t, h, "GET", servicePath+"?application=search", nil, viewer, 200, &out)
		return out.Items
	}
	request := func(path, key string, input installedServiceInput, cookie *http.Cookie) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(input)
		req := httptest.NewRequest("POST", path, bytes.NewReader(raw))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		req.Header.Set("Idempotency-Key", key)
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		return resp
	}
	operationID := func(resp *httptest.ResponseRecorder) string {
		t.Helper()
		var out struct{ ID string }
		expectEnrollmentCode(t, resp, 202)
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil || out.ID == "" {
			t.Fatalf("missing operation ID: %s (%v)", resp.Body, err)
		}
		return out.ID
	}
	claim := func(node, path string) *agentproto.LifecycleWork {
		t.Helper()
		resp := enrollmentAgentCall(t, h, path, node, token, nil)
		expectEnrollmentCode(t, resp, 200)
		var out struct{ Work *agentproto.LifecycleWork }
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Work
	}
	report := func(node string, work *agentproto.LifecycleWork, receipt agentproto.LifecycleResult, want int) {
		t.Helper()
		receipt.Lease = work.Lease
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.LifecycleResultPath+work.ID, node, token, receipt), want)
	}
	assertLatest := func(id, status, state, health, reason string) {
		t.Helper()
		items := history()
		if len(items) == 0 {
			t.Fatal("operation history returned no items")
		}
		item := items[0]
		if item.ID != id || item.Status != status || item.State != state || item.Health != health || item.Reason != reason ||
			item.CreatedAt.IsZero() || (item.FinishedAt == nil) != (status == "queued" || status == "leased") {
			t.Fatalf("unexpected latest operation: %+v", item)
		}
		// 服务列表直接带上最近一次操作，页面不用逐个再查
		for _, service := range list(testInstalledServices, viewer, 200) {
			if service.NodeID == host && service.Application == "search" && (service.LastOperation == nil || service.LastOperation.ID != id || service.LastOperation.Status != status) {
				t.Fatalf("list shows another operation: %+v", service.LastOperation)
			}
		}
	}

	v1 := release(host, "search", "search-v1", "elasticsearch-tar")
	if got := list(testInstalledServices, viewer, 200); len(got) != 0 {
		t.Fatalf("queued release appeared as installed: %+v", got)
	}
	input := installedServiceInput{Application: "search", ReleaseID: v1.ID, TaskID: v1.Nodes[0].ID, Action: "status"}
	expectEnrollmentCode(t, request(servicePath, "unconfirmed", input, admin), 409)
	installFinish(host, v1, installClaim(host))
	ordinary := release(spare, "ordinary", "elf-fixture", "")
	installFinish(spare, ordinary, installClaim(spare))
	expectEnrollmentCode(t, request(testInstalledServices+"/"+spare+"/operations", "ordinary", installedServiceInput{
		Application: "ordinary", ReleaseID: ordinary.ID, TaskID: ordinary.Nodes[0].ID, Action: "status",
	}, admin), 409)
	elf := release(spare, "elf", "elf-fixture", "executable")
	installFinish(spare, elf, installClaim(spare))
	got := list(testInstalledServices, viewer, 200)
	if len(got) != 2 || got[0] != (installedService{NodeID: host, NodeName: host, Application: "search", Environment: "staging",
		ReleaseID: v1.ID, TaskID: v1.Nodes[0].ID, PackageFormat: "elasticsearch-tar", Version: "8.19.25"}) ||
		got[1].TaskID != elf.Nodes[0].ID || got[1].PackageFormat != "executable" {
		t.Fatalf("unexpected installed software list: %+v", got)
	}
	identityRequest(t, h, "GET", testInstalledServices, nil, nil, 401, nil)
	identityRequest(t, h, "GET", servicePath, nil, viewer, 400, nil)
	identityRequest(t, h, "GET", servicePath+"?application=search", nil, nil, 401, nil)
	foreignPath := testNativeAPI + "/environments/" + foreign + "/host-services"
	if got := list(foreignPath, admin, 200); len(got) != 0 {
		t.Fatalf("foreign installation leak: %+v", got)
	}
	identityRequest(t, h, "GET", foreignPath+"/"+host+"/operations?application=search", nil, admin, 404, nil)
	expectEnrollmentCode(t, request(foreignPath+"/"+host+"/operations", "foreign", input, admin), 404)
	expectEnrollmentCode(t, request(servicePath, "unauthorized", input, nil), 401)
	expectEnrollmentCode(t, request(servicePath, "viewer", input, viewer), 403)
	// Z1/Z3: node.service:control is LevelOperate, so operator can submit installed-service operations (tested on spare/elf).
	opResp := request(testInstalledServices+"/"+spare+"/operations", "operator-elf", installedServiceInput{
		Application: "elf", ReleaseID: elf.ID, TaskID: elf.Nodes[0].ID, Action: "status",
	}, operator)
	expectEnrollmentCode(t, opResp, 202)
	if opWork := claim(spare, agentproto.InstalledServicesClaimPath); opWork == nil {
		t.Fatal("expected spare node to claim operator-submitted service operation")
	} else {
		report(spare, opWork, agentproto.LifecycleResult{Success: true, State: "active", Health: "healthy"}, 200)
	}
	expectEnrollmentCode(t, request(servicePath, "", input, admin), 400)

	queued := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { queued <- request(servicePath, "status-first", input, admin) }()
	}
	id := operationID(<-queued)
	if retry := operationID(<-queued); retry != id {
		t.Fatalf("idempotent retry produced %q instead of %q", retry, id)
	}
	assertLatest(id, "queued", "", "", "")
	changed := input
	changed.Action = "stop"
	expectEnrollmentCode(t, request(servicePath, "status-first", changed, admin), 409)
	expectEnrollmentCode(t, request(servicePath, "competing", changed, admin), 409)
	identityRequest(t, h, "POST", testNativeAPI+"/environments/main/node-lifecycle",
		map[string]string{"nodeId": host, "action": "status"}, admin, 409, nil)
	identityRequest(t, h, "GET", testNativeAPI+"/environments/main/node-lifecycle/"+id, nil, admin, 404, nil)
	if claim(host, agentproto.LifecycleClaimPath) != nil || claim(spare, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("old agent or another node claimed the installed service operation")
	}
	work := claim(host, agentproto.InstalledServicesClaimPath)
	if work == nil || work.ID != id || work.Installed == nil || work.Installed.TaskID != input.TaskID ||
		work.Installed.ReleaseID != input.ReleaseID || work.Installed.PackageFormat != "elasticsearch-tar" ||
		work.Installed.ArtifactSHA256 != releaseHash(manifest) || work.Installed.ConfigSHA256 != releaseHash([]byte("node.name: managed")) {
		t.Fatalf("incomplete installation binding: %+v", work)
	}
	assertLatest(id, "leased", "", "", "")
	var leaseRoom bool
	if err := s.DB.QueryRow(`SELECT lease_until>clock_timestamp()+interval '90 seconds' FROM node_service_operations WHERE id=$1`, id).Scan(&leaseRoom); err != nil || !leaseRoom {
		t.Fatalf("service lease insufficient for two 30-second operations: %t (%v)", leaseRoom, err)
	}
	receipt := agentproto.LifecycleResult{Success: true, State: "active", Health: "unhealthy", Reason: "health-check-failed"}
	report(spare, work, receipt, 409)
	report(host, work, agentproto.LifecycleResult{Success: true, State: "inactive", Health: "healthy"}, 400)
	report(host, work, receipt, 200)
	report(host, work, receipt, 200)
	report(host, work, agentproto.LifecycleResult{Success: true, State: "active", Health: "healthy"}, 409)
	assertLatest(id, "succeeded", "active", "unhealthy", "health-check-failed")

	transition := operationID(request(servicePath, "transition", input, admin))
	work = claim(host, agentproto.InstalledServicesClaimPath)
	if work == nil || work.ID != transition {
		t.Fatalf("transitional status action was not leased: %+v", work)
	}
	report(host, work, agentproto.LifecycleResult{Success: true, State: "activating", Health: "unknown"}, 200)
	assertLatest(transition, "succeeded", "activating", "unknown", "")

	input.Action = "restart"
	stale := operationID(request(servicePath, "superseded", input, admin))
	v2 := release(host, "search", "search-v2", "elasticsearch-tar")
	install := installClaim(host)
	if install == nil || claim(host, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("install and typed service action obtained concurrent leases")
	}
	installFinish(host, v2, install)
	if claim(host, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("typed operation claimed against a superseded installation")
	}
	assertLatest(stale, "failed", "", "unknown", "installation-changed")
	if replay := operationID(request(servicePath, "superseded", input, admin)); replay != stale {
		t.Fatalf("retry of a superseded operation returned %q, want %q", replay, stale)
	}
	expectEnrollmentCode(t, request(servicePath, "new-request-old-version", input, admin), 409)

	input.ReleaseID, input.TaskID = v2.ID, v2.Nodes[0].ID
	lost := operationID(request(servicePath, "lost-receipt", input, admin))
	current := claim(host, agentproto.InstalledServicesClaimPath)
	if current == nil || current.ID != lost {
		t.Fatalf("current version was not claimed: %+v", current)
	}
	v3 := release(host, "search", "search-v1", "elasticsearch-tar")
	if installClaim(host) != nil {
		t.Fatal("release was leased during a service operation")
	}
	exec("UPDATE node_service_operations SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", lost)
	assertLatest(lost, "unknown", "", "unknown", "action-unconfirmed")
	report(host, current, agentproto.LifecycleResult{Success: true, State: "active", Health: "healthy"}, 409)
	installFinish(host, v3, installClaim(host))
	if claim(host, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("lease expiry reoffered a potentially executed operation")
	}
	assertLatest(lost, "unknown", "", "unknown", "action-unconfirmed")

	input.ReleaseID, input.TaskID, input.Action = v3.ID, v3.Nodes[0].ID, "start"
	drift := operationID(request(servicePath, "drift-after-claim", input, admin))
	current = claim(host, agentproto.InstalledServicesClaimPath)
	if current == nil || current.ID != drift {
		t.Fatalf("service action for the drift test was not leased: %+v", current)
	}
	// Model a head change outside the normal release queue, which honors the service lease.
	setHead := func(task string) {
		t.Helper()
		exec(`UPDATE release_installations i SET release_id=t.release_id,task_id=t.id,queue_seq=t.queue_seq
 FROM release_tasks t WHERE i.node_id=$1 AND i.application='search' AND t.id=$2`, host, task)
	}
	setHead(v2.Nodes[0].ID)
	report(host, current, agentproto.LifecycleResult{Success: true, State: "active", Health: "healthy"}, 409)
	assertLatest(drift, "leased", "", "", "")
	exec("UPDATE node_service_operations SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", drift)
	setHead(v3.Nodes[0].ID)
	assertLatest(drift, "unknown", "", "unknown", "action-unconfirmed")

	input.Action = "stop"
	memberPath := testSystemEnvironments + "/main/members/" + delegated.ID
	revoke := func(role string) {
		t.Helper()
		identityRequest(t, h, "PUT", memberPath, map[string]string{"role": role}, admin, 200, nil)
	}
	revokedBeforeClaim := operationID(request(servicePath, "revoked-queued", input, delegate))
	revoke("viewer")
	revoke("admin")
	if claim(host, agentproto.InstalledServicesClaimPath) != nil {
		t.Fatal("re-granted account revived a queued operation after revocation")
	}
	assertLatest(revokedBeforeClaim, "failed", "", "unknown", "")
	revokedAfterClaim := operationID(request(servicePath, "revoked-leased", input, delegate))
	current = claim(host, agentproto.InstalledServicesClaimPath)
	if current == nil || current.ID != revokedAfterClaim {
		t.Fatalf("authorized stop operation was not leased: %+v", current)
	}
	revoke("viewer")
	report(host, current, agentproto.LifecycleResult{Success: true, State: "inactive", Health: "not-running"}, 409)
	expectEnrollmentCode(t, request(servicePath, "while-may-still-be-running", input, admin), 409)
	exec("UPDATE node_service_operations SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", revokedAfterClaim)
	assertLatest(revokedAfterClaim, "unknown", "", "unknown", "action-unconfirmed")

	last := operationID(request(servicePath, "valid-stop", input, admin))
	current = claim(host, agentproto.InstalledServicesClaimPath)
	if current == nil || current.ID != last {
		t.Fatalf("subsequent stop operation was not leased: %+v", current)
	}
	report(host, current, agentproto.LifecycleResult{Success: true, State: "inactive", Health: "not-running"}, 200)
	assertLatest(last, "succeeded", "inactive", "not-running", "")
	items := history()
	if len(items) != 8 || items[0].TaskID != v3.Nodes[0].ID || items[4].ReleaseID != v2.ID || items[7].ID != id {
		t.Fatalf("history lost an operation or its installation version: %+v", items)
	}
}

// --- from node_enrollment_test.go ---
const enrollmentTestPath = testNativeAPI + "/environments/main/node-enrollments"

func enrollmentFixture(t *testing.T) (*Server, http.Handler, *http.Cookie, string) {
	t.Helper()
	const program = "trusted agent release fixture"
	file := filepath.Join(t.TempDir(), "hiops-agent")
	if err := os.WriteFile(file, []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{EnrollmentAgentBinary: file, LegacyAppID: "enrollment-installed-app"})
	return s, h, loginProjectionUser(t, h, "admin"), tokenDigest(program)
}

func enrollmentAgentCall(t *testing.T, h http.Handler, path, node, token string, in any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "https:/"+httpx.LegacyPrefix+".invalid"+path, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Node-ID", node)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func expectEnrollmentCode(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", w.Code, status, w.Body.String())
	}
}

func issueEnrollmentFixture(t *testing.T, h http.Handler, path string, admin *http.Cookie, in nodeEnrollmentInput) agentproto.EnrollRecord {
	t.Helper()
	var record agentproto.EnrollRecord
	w := identityRequest(t, h, "POST", path, in, admin, 201, &record)
	if record.ID == "" || record.NodeID == "" || record.Status != "issued" || len(record.Token) != 64 ||
		record.ExpiresAt.IsZero() || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("invalid issue result: id=%q node=%q status=%q", record.ID, record.NodeID, record.Status)
	}
	return record
}

func enrollmentClaim(record agentproto.EnrollRecord, digest, secret string) agentproto.EnrollClaim {
	return agentproto.EnrollClaim{ID: record.ID, Name: record.Name, Address: record.Address, AgentSHA256: digest, CredentialHash: tokenDigest(secret)}
}

func enrollmentObservation(record agentproto.EnrollRecord, digest string) agentproto.EnrollObserve {
	return agentproto.EnrollObserve{ID: record.ID, Name: record.Name, Address: record.Address, AgentSHA256: digest}
}

func assertEnrollmentNodeState(t *testing.T, db *sql.DB, node, digest string, online bool) {
	t.Helper()
	var hash string
	var heartbeat bool
	if err := db.QueryRow("SELECT token_hash,last_seen IS NOT NULL FROM node_agents WHERE id=$1", node).Scan(&hash, &heartbeat); err != nil {
		t.Fatal(err)
	}
	if hash != digest || heartbeat != online {
		t.Fatalf("unexpected node state: credential matches=%t heartbeat=%t want=%t", hash == digest, heartbeat, online)
	}
}

func TestExistingHostNativeEnrollmentPostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	input := nodeEnrollmentInput{Name: "lan-node", Address: "192.0.2.81", Environment: "staging"}
	member := grantProjectionUser(t, h, admin, "main", "enrollment-operator", "operator")
	operator := loginProjectionUser(t, h, member.Username)
	identityRequest(t, h, "POST", enrollmentTestPath, input, nil, 401, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, input, operator, 403, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, nodeEnrollmentInput{Name: input.Name, Address: input.Address}, admin, 422, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, nodeEnrollmentInput{Name: input.Name, Address: "not-an-ip", Environment: input.Environment}, admin, 422, nil)
	record := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, input)
	assertEnrollmentNodeState(t, s.DB, record.NodeID, "", false)
	identityRequest(t, h, "POST", enrollmentTestPath, input, admin, 409, nil)
	other := createProjectionEnvironment(t, h, admin, "独立入网权限验收")
	foreignPath := testNativeAPI + "/environments/" + other + "/node-enrollments"
	identityRequest(t, h, "GET", foreignPath+"/"+record.ID, nil, admin, 404, nil)
	identityRequest(t, h, "POST", foreignPath+"/"+record.ID+"/revoke", nil, admin, 404, nil)
	var listed catalogItems[agentproto.EnrollRecord]
	list := identityRequest(t, h, "GET", enrollmentTestPath, nil, admin, 200, &listed)
	if len(listed.Items) != 1 || listed.Items[0].ID != record.ID || listed.Items[0].Token != "" ||
		strings.Contains(list.Body.String(), record.Token) {
		t.Fatal("list lost the reservation or exposed the bearer")
	}
	// Z1/Z3: GET /node-enrollments/{id} requires node.agent:read (LevelRead -> operator 200),
	// while write/revoke requires node.agent:write (LevelManage -> operator 403).
	identityRequest(t, h, "GET", enrollmentTestPath+"/"+record.ID, nil, operator, 200, nil)
	identityRequest(t, h, "POST", enrollmentTestPath+"/"+record.ID+"/revoke", nil, operator, 403, nil)
	secret := "random-fixture-token-from-the-target-machine"
	in := enrollmentClaim(record, digest, secret)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", "wrong-token", in), 401)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, enrollmentObservation(record, digest)), 401)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentAPIPrefix+"/claim", record.NodeID, record.Token, nil), 401)
	in.Address = "192.0.2.82"
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in), 409)
	in.Address, in.AgentSHA256 = record.Address, strings.Repeat("a", 64)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in), 409)
	in.AgentSHA256 = digest
	in.CredentialHash = tokenDigest(record.Token)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in), 409)
	in.CredentialHash = tokenDigest(secret)
	// Two requests with the same persisted secret model a retry after its first response was lost.
	var claims [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i := range claims {
		wg.Go(func() { claims[i] = enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in) })
	}
	wg.Wait()
	for _, result := range claims {
		expectEnrollmentCode(t, result, 200)
		var replay agentproto.EnrollRecord
		if err := json.Unmarshal(result.Body.Bytes(), &replay); err != nil || replay.Status != "claimed" || replay.NodeID != record.NodeID || replay.Token != "" {
			t.Fatalf("invalid claim replay: %v", err)
		}
	}
	assertEnrollmentNodeState(t, s.DB, record.NodeID, "", false)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentAPIPrefix+"/claim", record.NodeID, secret, nil), 401)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, digest, "other-secret")), 409)
	observation := enrollmentObservation(record, digest)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, "another-node", secret, observation), 401)
	observation.AgentSHA256 = strings.Repeat("a", 64)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, observation), 409)
	observation.AgentSHA256 = digest
	state := enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, observation)
	expectEnrollmentCode(t, state, 200)
	assertEnrollmentNodeState(t, s.DB, record.NodeID, tokenDigest(secret), true)
	if _, err := s.DB.Exec("UPDATE node_enrollments SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", record.ID); err != nil {
		t.Fatal(err)
	}
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, in), 410)
	state = enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, observation)
	expectEnrollmentCode(t, state, 200)
	var recovered agentproto.EnrollRecord
	if err := json.Unmarshal(state.Body.Bytes(), &recovered); err != nil || recovered.Status != "online" || recovered.NodeID != record.NodeID || recovered.Token != "" {
		t.Fatalf("invalid online recovery response: %+v %v", recovered, err)
	}
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentAPIPrefix+"/claim", record.NodeID, secret, nil), 200)
	identityRequest(t, h, "POST", enrollmentTestPath+"/"+record.ID+"/revoke", nil, admin, 409, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, nodeEnrollmentInput{Name: input.Name, Address: input.Address, NodeID: record.NodeID,
		Environment: input.Environment, ReplaceCredential: true}, admin, 409, nil)
	var auditCount int
	if err := s.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE resource_id=$1
 AND action IN ('node.enrollment.issue','node.enrollment.claimed','node.enrollment.online')`, record.ID).Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatalf("idempotent claim/observation audit count %d: %v", auditCount, err)
	}
}

func TestHostEnrollmentRejectsChangedAuthorityAndTargetPostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	requester := grantProjectionUser(t, h, admin, "main", "enrollment-issuer", "admin")
	issuer := loginProjectionUser(t, h, requester.Username)
	issue := func(name, address string, cookie *http.Cookie) agentproto.EnrollRecord {
		return issueEnrollmentFixture(t, h, enrollmentTestPath, cookie, nodeEnrollmentInput{Name: name, Address: address, Environment: "staging"})
	}
	const secret = "node-generated-recovery-secret-fixture"
	claim := func(ticket agentproto.EnrollRecord, code int) {
		t.Helper()
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", ticket.Token, enrollmentClaim(ticket, digest, secret)), code)
	}
	observe := func(ticket agentproto.EnrollRecord, code int) {
		t.Helper()
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, ticket.NodeID, secret, enrollmentObservation(ticket, digest)), code)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	revoked := issue("revoked-node", "192.0.2.85", admin)
	claim(revoked, 200)
	var reply agentproto.EnrollRecord
	identityRequest(t, h, "POST", enrollmentTestPath+"/"+revoked.ID+"/revoke", nil, admin, 200, &reply)
	if reply.Status != "revoked" || reply.Token != "" {
		t.Fatal("invalid revoke state")
	}
	claim(revoked, 410)
	observe(revoked, 401)
	assertEnrollmentNodeState(t, s.DB, revoked.NodeID, "", false)
	reissued := issue(revoked.Name, revoked.Address, admin)
	if reissued.ID == revoked.ID || reissued.NodeID != revoked.NodeID || reissued.Token == revoked.Token {
		t.Fatal("reissuing the same reservation changed its node or reused a bearer")
	}
	claim(reissued, 200)
	exec("UPDATE node_enrollments SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", reissued.ID)
	claim(reissued, 410)
	observe(reissued, 410)
	identityRequest(t, h, "GET", enrollmentTestPath+"/"+reissued.ID, nil, admin, 200, &reply)
	if reply.Status != "expired" || reply.Token != "" {
		t.Fatal("invalid expired state")
	}
	membershipChanged := issue("membership-node", "192.0.2.86", issuer)
	claim(membershipChanged, 200)
	identityRequest(t, h, "PUT", testSystemEnvironments+"/main/members/"+requester.ID, map[string]string{"role": "viewer"}, admin, 200, nil)
	observe(membershipChanged, 403)
	identityRequest(t, h, "PUT", testSystemEnvironments+"/main/members/"+requester.ID, map[string]string{"role": "admin"}, admin, 200, nil)
	claim(membershipChanged, 403)
	observe(membershipChanged, 403)
	assertEnrollmentNodeState(t, s.DB, membershipChanged.NodeID, "", false)

	targetChanged := issue("target-node", "192.0.2.87", admin)
	claim(targetChanged, 200)
	exec("UPDATE env_targets SET revision=revision+1 WHERE project_id='main' AND slug='staging'")
	observe(targetChanged, 409)
	identityChanged := issue("identity-node", "192.0.2.88", admin)
	claim(identityChanged, 200)
	exec("UPDATE node_agents SET address='192.0.2.89' WHERE id=$1", identityChanged.NodeID)
	observe(identityChanged, 409)
	paused := issue("paused-node", "192.0.2.91", admin)
	claim(paused, 200)
	exec(`INSERT INTO iam_policy_env_bindings(env,source,source_name,name,enabled,creator,updater)
 VALUES('main','fixture','fixture','fixture',false,'fixture','fixture')`)
	observe(paused, 403)
	assertEnrollmentNodeState(t, s.DB, paused.NodeID, "", false)
}

func TestEnrollmentKeepsExistingNodeCredentialsAndCandidatePostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	const oldNode, oldSecret = "historical-node", "already-configured-agent-credential"
	if _, err := s.DB.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash)
 VALUES($1,'main','preexisting-host','192.0.2.107','staging',$2)`, oldNode, tokenDigest(oldSecret)); err != nil {
		t.Fatal(err)
	}
	input := nodeEnrollmentInput{Name: "preexisting-host", Address: "192.0.2.107", Environment: "staging"}
	identityRequest(t, h, "POST", enrollmentTestPath, input, admin, 409, nil)
	input.NodeID = oldNode
	identityRequest(t, h, "POST", enrollmentTestPath, input, admin, 409, nil)
	input.ReplaceCredential = true
	if _, err := s.DB.Exec(`INSERT INTO node_agent_candidates(node_id,project_id,token_hash,version,digest)
 VALUES($1,'main',$2,'1.0.0',$3)`, oldNode, tokenDigest(oldSecret), digest); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", enrollmentTestPath, input, admin, 409, nil)
	if _, err := s.DB.Exec("DELETE FROM node_agent_candidates WHERE node_id=$1", oldNode); err != nil {
		t.Fatal(err)
	}
	record := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, input)
	if record.NodeID != oldNode {
		t.Fatal("created a second node record for the same existing machine")
	}
	secret := "new-secret-from-preexisting-target"
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, digest, secret)), 200)
	assertEnrollmentNodeState(t, s.DB, oldNode, tokenDigest(oldSecret), false)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentAPIPrefix+"/claim", oldNode, oldSecret, nil), 200)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, oldNode, secret, enrollmentObservation(record, digest)), 409)
	assertEnrollmentNodeState(t, s.DB, oldNode, tokenDigest(oldSecret), true)
}

// A ticket issued with a host asset (tickets of earlier versions) marks that host
// observed on first contact, and is refused once the host was replaced.
func TestEnrollmentWithHostAssetPostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	env := mainEnvDB(t, s)
	issue := func(name, address string) (agentproto.EnrollRecord, string) {
		t.Helper()
		asset := testkit.SeedHost(t, env, s.LegacyAppID(), name, address, map[string]any{"agent_status": "false", "remark": "手工备注"})
		record := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, nodeEnrollmentInput{Name: name, Address: address, Environment: "staging"})
		if _, err := s.DB.Exec(`UPDATE node_enrollments SET cmdb_app=$2,cmdb_asset=$3 WHERE id=$1`, record.ID, s.LegacyAppID(), asset); err != nil {
			t.Fatal(err)
		}
		return record, asset
	}
	state := func(asset string) string {
		t.Helper()
		var status, remark string
		if err := env.QueryRow(`SELECT payload->>'agent_status',payload->>'remark' FROM cmdb_instances WHERE kind='cmdb_host_t' AND id=$1`, asset).Scan(&status, &remark); err != nil || remark != "手工备注" {
			t.Fatalf("host %s: remark=%q err=%v", asset, remark, err)
		}
		return status
	}
	const secret = "host-credential-generated-locally"
	record, asset := issue("cmdb-first-host", "192.0.2.101")
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, digest, secret)), 200)
	if got := state(asset); got != "false" {
		t.Fatalf("claiming already marked the host observed: %s", got)
	}
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, enrollmentObservation(record, digest)), 200)
	var linked string
	if err := s.DB.QueryRow(`SELECT host_asset_id FROM node_agents WHERE id=$1`, record.NodeID).Scan(&linked); err != nil || linked != asset || state(asset) != "true" {
		t.Fatalf("host not linked: node.host_asset_id=%q status=%s err=%v", linked, state(asset), err)
	}

	const otherSecret = "other-credential-generated-locally"
	replaced, old := issue("cmdb-replaced-host", "192.0.2.102")
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", replaced.Token, enrollmentClaim(replaced, digest, otherSecret)), 200)
	if _, err := env.Exec(`DELETE FROM cmdb_instances WHERE kind='cmdb_host_t' AND id=$1`, old); err != nil {
		t.Fatal(err)
	}
	successor := testkit.SeedHost(t, env, s.LegacyAppID(), "cmdb-replaced-host", "192.0.2.102", map[string]any{"agent_status": "false", "remark": "手工备注"})
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, replaced.NodeID, otherSecret, enrollmentObservation(replaced, digest)), 409)
	if got := state(successor); got != "false" {
		t.Fatalf("a ticket for a deleted host changed its successor: %s", got)
	}
	assertEnrollmentNodeState(t, s.DB, replaced.NodeID, "", false)
}

// --- from node_lifecycle_test.go ---
func TestNodeLifecycleLeasesPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is unset")
	}
	db := freshIntegrationDB(t, dsn)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := applySchema(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	var installed bool
	if err := tx.QueryRow("SELECT to_regclass('node_service_operations') IS NOT NULL").Scan(&installed); err != nil || !installed {
		t.Fatalf("migration 61 did not create the lifecycle queue: installed=%t, error=%v", installed, err)
	}
	if _, err := tx.Exec(`INSERT INTO env_environments(id,name) VALUES('managed','Managed'),('outside','Outside');
INSERT INTO iam_users(id,username,name,password_hash,is_admin) VALUES('actor','lifecycle-test','Lifecycle test','fixture',false);`); err != nil {
		t.Fatal(err)
	}
	if err := iam.SyncLegacyMembershipBindingTx(t.Context(), tx, "managed", "actor", "admin", "test"); err != nil {
		t.Fatal(err)
	}
	for _, node := range []struct{ id, project, name, address string }{
		{"node-a", "managed", "managed-name", "192.0.2.21"},
		{"node-b", "managed", "different-name", "192.0.2.22"},
		{"node-outside", "outside", "managed-name", "192.0.2.21"},
	} {
		if _, err := tx.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash)
 VALUES($1,$2,$3,$4,'staging',$5)`, node.id, node.project, node.name, node.address, releaseHash([]byte("fixture-node-token"))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s := app.NewWithDB(db, Options{})
	mux := http.NewServeMux()
	s.ReleaseService().RegisterRoutes(mux)
	s.NodeService().RegisterNodeLifecycle(mux)
	call := func(node, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("X-Node-ID", node)
		req.Header.Set("Authorization", "Bearer fixture-node-token")
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s received %d: %s; want %d", node, out.Code, out.Body.String(), want)
		}
		return out
	}
	queue := func(action string) (string, bool, error) {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.SetPathValue("project", "managed")
		req.Header.Set("ops-appid", "fixture-application")
		req.Header.Set("userid", "actor")
		return s.NodeService().QueueNodeAction(req, action, "managed-name", "192.0.2.21", "")
	}
	queueByID := func(action, node string) (string, bool, error) {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.SetPathValue("project", "managed")
		req.Header.Set("ops-appid", "fixture-application")
		req.Header.Set("userid", "actor")
		return s.NodeService().QueueNodeAction(req, action, "", "", node)
	}
	if _, matched, err := queueByID("status", "node-outside"); err != nil || matched {
		t.Fatalf("foreign ID resolution: matched=%t (%v)", matched, err)
	}
	byID, matched, err := queueByID("reload", "node-b")
	if err != nil || !matched || byID == "" {
		t.Fatalf("stable id should select the registered node: %q %t (%v)", byID, matched, err)
	}
	responseByID := call("node-b", agentproto.LifecycleClaimPath, "", http.StatusOK)
	var itemByID struct{ Work *agentproto.LifecycleWork }
	if err := json.Unmarshal(responseByID.Body.Bytes(), &itemByID); err != nil || itemByID.Work == nil || itemByID.Work.ID != byID || itemByID.Work.Action != "reload" {
		t.Fatalf("stable ID reload: %s (%v)", responseByID.Body, err)
	}
	receiptByID, err := json.Marshal(agentproto.LifecycleResult{Lease: itemByID.Work.Lease, State: "active", Success: true})
	if err != nil {
		t.Fatal(err)
	}
	call("node-b", agentproto.LifecycleResultPath+byID, string(receiptByID), http.StatusOK)

	checkReleaseGuard := func(want bool) {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		inFlight, err := nodeLifecycleInFlight(t.Context(), tx, "node-a")
		if err != nil || inFlight != want {
			t.Fatalf("pending lifecycle vs release gate: %t (%v), want %t", inFlight, err, want)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	checkReleaseGuard(false)
	unknownID, matched, err := queueByID("reload", "node-b")
	if err != nil || !matched || unknownID == "" {
		t.Fatalf("queue operation for uncertainty: %q %t (%v)", unknownID, matched, err)
	}
	claimedUnknown := call("node-b", agentproto.LifecycleClaimPath, "", http.StatusOK)
	if err := json.Unmarshal(claimedUnknown.Body.Bytes(), &itemByID); err != nil || itemByID.Work == nil || itemByID.Work.ID != unknownID {
		t.Fatalf("claim operation for uncertainty: %s (%v)", claimedUnknown.Body, err)
	}
	invalidReceipt, err := json.Marshal(agentproto.LifecycleResult{Lease: itemByID.Work.Lease, Success: true, Uncertain: true, State: "active"})
	if err != nil {
		t.Fatal(err)
	}
	call("node-b", agentproto.LifecycleResultPath+unknownID, string(invalidReceipt), http.StatusBadRequest)
	unknownReceipt, err := json.Marshal(agentproto.LifecycleResult{Lease: itemByID.Work.Lease, Uncertain: true})
	if err != nil {
		t.Fatal(err)
	}
	call("node-b", agentproto.LifecycleResultPath+unknownID, string(unknownReceipt), http.StatusOK)
	var unknownStatus string
	if err := db.QueryRow("SELECT status FROM node_service_operations WHERE id=$1 AND observed_state IS NULL AND finished_at IS NOT NULL", unknownID).Scan(&unknownStatus); err != nil || unknownStatus != "unknown" {
		t.Fatalf("reported uncertainty was not recorded: %q (%v)", unknownStatus, err)
	}

	id, matched, err := queue("start")
	if err != nil || !matched || id == "" {
		t.Fatalf("queue %q %t: %v", id, matched, err)
	}
	again, _, err := queue("start")
	if err != nil || again != id {
		t.Fatalf("duplicate start %q: %v", again, err)
	}
	if _, _, err := queue("stop"); err == nil {
		t.Fatal("conflicting action accepted")
	}
	if out := call("node-outside", agentproto.LifecycleClaimPath, "", 200); !strings.Contains(out.Body.String(), `"work":null`) {
		t.Fatalf("outside node claimed another environment's action: %s", out.Body)
	}
	out := call("node-a", agentproto.LifecycleClaimPath, "", 200)
	var task struct{ Work *agentproto.LifecycleWork }
	if err := json.Unmarshal(out.Body.Bytes(), &task); err != nil || task.Work == nil || task.Work.ID != id ||
		task.Work.Application != "fixture-application" || task.Work.Action != "start" || task.Work.Environment != "staging" {
		t.Fatalf("queued lifecycle work: %s (%v)", out.Body, err)
	}
	finish := func(node, state string, want int) {
		t.Helper()
		data, err := json.Marshal(agentproto.LifecycleResult{Lease: task.Work.Lease, State: state, Success: true})
		if err != nil {
			t.Fatal(err)
		}
		call(node, agentproto.LifecycleResultPath+id, string(data), want)
	}
	checkReleaseGuard(true)
	if release := call("node-a", agentAPIPrefix+"/claim", "", http.StatusOK); !strings.Contains(release.Body.String(), `"work":null`) {
		t.Fatalf("release claim during a leased service action %s", release.Body)
	}
	finish("node-b", "active", http.StatusConflict)
	finish("node-a", "inactive", http.StatusBadRequest)
	finish("node-a", "active", http.StatusOK)
	finish("node-a", "active", http.StatusConflict)
	checkReleaseGuard(false)
	var status, state string
	if err := db.QueryRow("SELECT status,observed_state FROM node_service_operations WHERE id=$1", id).Scan(&status, &state); err != nil || status != "succeeded" || state != "active" {
		t.Fatalf("persisted lifecycle result: %q/%q (%v)", status, state, err)
	}
	pending, matched, err := queue("stop")
	if err != nil || !matched || pending == id {
		t.Fatalf("later operation %q %t (%v)", pending, matched, err)
	}
	stopping := call("node-a", agentproto.LifecycleClaimPath, "", http.StatusOK)
	if err := json.Unmarshal(stopping.Body.Bytes(), &task); err != nil || task.Work == nil || task.Work.ID != pending {
		t.Fatalf("stop lease: %s (%v)", stopping.Body, err)
	}
	stopReceipt, err := json.Marshal(agentproto.LifecycleResult{Lease: task.Work.Lease, State: "inactive", Success: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE node_agents SET address='192.0.2.24' WHERE id='node-a'"); err != nil {
		t.Fatal(err)
	}
	call("node-a", agentproto.LifecycleResultPath+pending, string(stopReceipt), http.StatusConflict)
	if _, err := db.Exec("UPDATE node_service_operations SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", pending); err != nil {
		t.Fatal(err)
	}
	call("node-a", agentproto.LifecycleClaimPath, "", http.StatusOK)
	if err := db.QueryRow("SELECT status FROM node_service_operations WHERE id=$1", pending).Scan(&status); err != nil || status != "unknown" {
		t.Fatalf("expired stale operation: %q (%v)", status, err)
	}
	// The unknown or finished lease must allow release processing.
	checkReleaseGuard(false)
	if _, matched, err := queueByID("stop", "node-a"); err != nil || !matched {
		t.Fatalf("new request for updated registration: matched=%t (%v)", matched, err)
	}
	setTestEnvRole(t, db, "managed", "actor", "viewer")
	if out := call("node-a", agentproto.LifecycleClaimPath, "", 200); !strings.Contains(out.Body.String(), `"work":null`) {
		t.Fatalf("revoked actor's operation was claimed: %s", out.Body)
	}
}

// --- from catalog_test.go ---
func TestCatalogToken(t *testing.T) {
	first, hash, err := catalogToken()
	if err != nil {
		t.Fatal(err)
	}
	second, secondHash, err := catalogToken()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(first))
	if len(first) != 43 || hash != hex.EncodeToString(sum[:]) || first == second || hash == secondHash {
		t.Fatal("credentials must be unique and stored as SHA-256 hex digests")
	}
}

func TestCatalogCredentialResponse(t *testing.T) {
	node := catalogNode{ID: "example-node", Environment: "staging"}
	list, err := json.Marshal(catalogItems[catalogNode]{Items: []catalogNode{node}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(list), "token") || !strings.Contains(string(list), `"lastSeen":null`) {
		t.Fatalf("unexpected list body: %s", list)
	}
	response, err := json.Marshal(catalogNodeCredential{CatalogNode: node, Token: "one-time-example"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(response), `"token":"one-time-example"`) ||
		!strings.Contains(string(response), `"id":"example-node"`) {
		t.Fatalf("credential body does not contain node and token: %s", response)
	}
}

func TestCatalogRouteRegistration(t *testing.T) {
	mux := http.NewServeMux()
	new(Server).ReleaseService().RegisterCatalog(mux)
	for _, route := range []struct{ method, suffix string }{
		{"GET", "/nodes"}, {"POST", "/nodes"},
		{"POST", "/nodes/n/offline"}, {"POST", "/nodes/n/rotate"},
		{"GET", "/configs"}, {"POST", "/configs"},
		{"PUT", "/configs/c"}, {"GET", "/configs/c/versions"},
		{"GET", "/artifacts"}, {"POST", "/artifacts"},
		{"GET", "/artifacts/a/download"},
	} {
		request := httptest.NewRequest(route.method, httpx.APIV1Prefix+"/environments/example"+route.suffix, nil)
		if _, pattern := mux.Handler(request); pattern == "" {
			t.Errorf("missing handler for %s %s", route.method, route.suffix)
		}
	}
}

func TestCatalogPostgresConstraints(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_CATALOG_DSN")
	if dsn == "" {
		t.Skip("HIOPS_TEST_CATALOG_DSN is not set")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, statement := range []string{"CREATE TABLE projects (id text PRIMARY KEY, name text)", "CREATE TABLE nodes (id text PRIMARY KEY, project_id text, name text, environment text, address text, token_hash text, last_seen timestamptz)", "CREATE TABLE artifacts (id text PRIMARY KEY, project_id text, name text, version text, filename text, sha256 text, body bytea)",
		"CREATE TABLE config_sets (id text PRIMARY KEY, project_id text, name text, environment text, current_version integer, UNIQUE(project_id,environment,name))",
		"CREATE TABLE config_versions (id text PRIMARY KEY, project_id text, config_id text, name text, version integer, content text, environment text)",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		for _, statement := range strings.Split(catalogSchema, ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO artifacts VALUES ('a','x','same','v1','a.bin','digest',decode('0001ff','hex')),('b','y','same','v1','b.bin','digest',decode('0001ff','hex'))"); err != nil {
		t.Fatal(err)
	}
	var body []byte
	if err := tx.QueryRowContext(ctx, "SELECT body FROM artifacts WHERE project_id=$1 AND id=$2", "x", "a").Scan(&body); err != nil || hex.EncodeToString(body) != "0001ff" {
		t.Fatalf("unexpected artifact bytes %x: %v", body, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO artifacts VALUES ('c','x','same','v1','c.bin','digest',decode('00','hex'))"); !catalogConflict(err) {
		t.Fatalf("expected same-project artifact conflict, got %v", err)
	}
}

// A heartbeat is not evidence of a build unless that authenticated client
// actually supplied one. Installation records and registration are separate.
func TestNodeRuntimeReportPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	other := createProjectionEnvironment(t, h, admin, "runtime-other")
	var reg struct{ ID, Token string }
	const base = "/api/v1/environments/main/nodes"
	identityRequest(t, h, "POST", base, portalInput{"name": "runtime", "address": "192.0.2.213", "environment": "staging"}, admin, 201, &reg)
	path := base + "/" + reg.ID + "/runtime"
	identityRequest(t, h, "GET", path, nil, nil, 401, nil)
	identityRequest(t, h, "GET", strings.Replace(path, "/main/", "/"+other+"/", 1), nil, admin, 404, nil)
	read := func(status, protocol string) release.AgentRuntimeReport {
		t.Helper()
		var report release.AgentRuntimeReport
		rec := identityRequest(t, h, "GET", path, nil, admin, 200, &report)
		if report.EnvID != "main" || report.NodeID != reg.ID || report.Status != status || report.Protocol != protocol || strings.Contains(rec.Body.String(), reg.Token) {
			t.Fatal("invalid runtime projection", report)
		}
		if status != "reported" && (report.Revision != "" || report.Version != "") {
			t.Fatal("unexpected current build", report)
		}
		return report
	}
	if read("unknown", "").ObservedAt != nil {
		t.Fatal("registration alone established a build")
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	revision := strings.Repeat("ab", 20)
	c, err := transport.NewClient(transport.Options{ServerURL: ts.URL, NodeID: reg.ID, Token: reg.Token, Root: t.TempDir(), BuildVersion: "1.2.3", BuildRevision: revision})
	if err != nil {
		t.Fatal(err)
	}
	if work, err := c.Claim(t.Context()); err != nil || work != nil {
		t.Fatal(work, err)
	}
	first := read("reported", "agent-v1")
	if first.ObservedAt == nil || first.LastLegacyPollAt != nil || first.Revision != revision || first.Version != "1.2.3" {
		t.Fatal(first)
	}
	var listed release.CatalogNodeList
	identityRequest(t, h, "GET", base, nil, admin, 200, &listed)
	if len(listed.Items) != 1 || listed.Items[0].AgentVersion != "1.2.3" {
		t.Fatalf("node list %+v", listed.Items)
	}
	c.Opts.BuildVersion = ""
	c.Opts.BuildRevision = revision + "-dirty"
	if err := c.Heartbeat(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := read("reported", "agent-v1")
	if second.Revision != revision+"-dirty" || second.Version != "" || !second.ObservedAt.After(*first.ObservedAt) {
		t.Fatal(second)
	}
	poll := func(path, token, version string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Node-ID", reg.ID)
		if version != "" {
			r.Header.Set(agentproto.AgentVersionHeader, version)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatal(path, rec.Code)
		}
	}
	poll(agentproto.HeartbeatPath, "wrong", "8.9.9", 401)
	if !read("reported", "agent-v1").ObservedAt.Equal(*second.ObservedAt) {
		t.Fatal("failed identity changed observation")
	}
	if _, err = s.DB.Exec("UPDATE node_agents SET poll_observed_at=now()-interval '3 minutes' WHERE id=$1", reg.ID); err != nil {
		t.Fatal(err)
	}
	read("stale", "agent-v1")
	poll(agentproto.HeartbeatPath, reg.Token, "private-marker", 204)
	read("unknown", "agent-v1")
	// Historical evidence survives retirement. A rejected legacy poll cannot
	// create or change any node observation.
	before404 := read("unknown", "agent-v1")
	poll(legacyAgentPrefix+"/claim", reg.Token, "", 404)
	rejected := read("unknown", "agent-v1")
	if rejected.LastLegacyPollAt != nil || !rejected.ObservedAt.Equal(*before404.ObservedAt) {
		t.Fatal("retired path recorded a poll")
	}
	if _, err = s.DB.Exec("UPDATE node_agents SET last_legacy_poll_at=now()-interval '1 day' WHERE id=$1", reg.ID); err != nil {
		t.Fatal(err)
	}
	legacy := read("unknown", "agent-v1")
	if legacy.LastLegacyPollAt == nil {
		t.Fatal("previous observation missing")
	}
	if err := c.Heartbeat(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !read("reported", "agent-v1").LastLegacyPollAt.Equal(*legacy.LastLegacyPollAt) {
		t.Fatal("legacy evidence lost")
	}
	poll(agentproto.ReleaseClaimPath, reg.Token, "", 200)
	read("unknown", "agent-v1")
	if _, err = s.DB.Exec("UPDATE node_agents SET disabled_at=now() WHERE id=$1", reg.ID); err != nil {
		t.Fatal(err)
	}
	poll(agentproto.HeartbeatPath, reg.Token, "2.0.0", 401)
	read("disabled", "agent-v1")
}

func TestCompatibilityTrafficPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	const endpoint = "/api/v1/system/metrics/compatibility"
	identityRequest(t, h, "GET", endpoint, nil, nil, 401, nil)
	var before, after app.CompatibilityTraffic
	identityRequest(t, h, "GET", endpoint, nil, admin, 200, &before)
	paths := map[string]string{
		"agent": legacyAgentPrefix + "/heartbeat", "apiAlias": legacyAPIV1Prefix + "/me", "projectsAlias": "/api/v1/projects/main/nodes", "deliveryTrack1": wire.Prefix + "/progress",
		"archiveImage": wire.RuleFoundationPrefix + "uploadImage", "saltHistory": wire.FoundationAPI + "basicom/job/log",
		"connection": originalConnection, "salt": originalSaltAPI + "/login", "portal": "/healthy", "other": httpx.LegacyPrefix + "/private-marker",
	}
	for _, p := range paths {
		r := httptest.NewRequest("GET", p+"?q=private-marker", nil)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/nodes", nil, admin, 200, nil)
	rec := identityRequest(t, h, "GET", endpoint, nil, admin, 200, &after)
	if !after.Since.Equal(before.Since) || after.ObservedAt.Before(after.Since) || len(after.Items) != len(paths) || strings.Contains(rec.Body.String(), "private-marker") {
		t.Fatal(after)
	}
	for i, item := range after.Items {
		if item.Requests != before.Items[i].Requests+1 || item.LastAt == nil || item.LastAt.After(after.ObservedAt) || paths[item.Family] == "" {
			t.Fatal(item)
		}
	}
	if _, err := s.DB.Exec(`UPDATE iam_users SET is_admin=false WHERE id='initial-admin';
 INSERT INTO iam_memberships(project_id,user_id,role,level) VALUES('main','initial-admin','admin','manage')
 ON CONFLICT(project_id,user_id) DO UPDATE SET role='admin',level='manage'`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "GET", endpoint, nil, admin, 403, nil)
}

func TestAgentReportUpgradeFrom196Postgres(t *testing.T) {
	db := environmentTestDB(t)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	migrations := app.SchemaMigrations()
	i := 0
	for i < len(migrations) && migrations[i].Version < 197 {
		i++
	}
	if i == len(migrations) || migrations[i].Version != 197 || migrations[i-1].Version != 196 {
		t.Fatal("missing report migration")
	}
	if err := store.ApplyMigrations(ctx, tx, migrations[:i]); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO env_environments(id,name) VALUES('main','默认环境') ON CONFLICT DO NOTHING;
 INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES ('existing','main','existing','staging','192.0.2.20','fixture',now())`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.ApplyMigrations(ctx, tx, migrations[:i+1]); err != nil {
			t.Fatal(err)
		}
		var preserved bool
		if err := tx.QueryRowContext(ctx, `SELECT last_seen=now() AND token_hash='fixture' AND project_id='main' AND
    reported_version IS NULL AND reported_revision IS NULL AND poll_observed_at IS NULL AND poll_protocol IS NULL AND last_legacy_poll_at IS NULL
    FROM node_agents WHERE id='existing'`).Scan(&preserved); err != nil || !preserved {
			t.Fatal("changed historical node", preserved, err)
		}
	}
}

// elfHeader 只有程序文件头，足够平台认出 CPU 架构。
func elfHeader(machine elf.Machine, note string) []byte {
	raw := make([]byte, 64)
	copy(raw, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(raw[16:], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(raw[18:], uint16(machine))
	binary.LittleEndian.PutUint32(raw[20:], 1)
	binary.LittleEndian.PutUint16(raw[52:], 64)
	return append(raw, note...)
}

func TestEnrollmentServesEachArchitecturePostgres(t *testing.T) {
	x86, arm := elfHeader(elf.EM_X86_64, "x86"), elfHeader(elf.EM_AARCH64, "arm")
	file := filepath.Join(t.TempDir(), "hiops-agent")
	for name, raw := range map[string][]byte{file: x86, file + "-linux-arm64": arm} {
		if err := os.WriteFile(name, raw, 0700); err != nil {
			t.Fatal(err)
		}
	}
	_, h := projectionServer(t, Options{EnrollmentAgentBinary: file, LegacyAppID: "enrollment-installed-app"})
	admin := loginProjectionUser(t, h, "admin")

	var builds struct {
		Items []struct {
			Arch, SHA256 string
			SizeBytes    int64
		}
	}
	identityRequest(t, h, "GET", enrollmentTestPath+"/agent/builds", nil, admin, 200, &builds)
	if len(builds.Items) != 2 || builds.Items[0].Arch != "amd64" || builds.Items[0].SHA256 != tokenDigest(string(x86)) ||
		builds.Items[1].Arch != "arm64" || builds.Items[1].SHA256 != tokenDigest(string(arm)) || builds.Items[1].SizeBytes != int64(len(arm)) {
		t.Fatalf("可下载的程序不对：%+v", builds.Items)
	}
	for query, want := range map[string][]byte{"": x86, "?arch=amd64": x86, "?arch=arm64": arm} {
		w := identityRequest(t, h, "GET", enrollmentTestPath+"/agent"+query, nil, admin, 200, nil)
		if !bytes.Equal(w.Body.Bytes(), want) || w.Header().Get("X-HiOPS-Agent-SHA256") != tokenDigest(string(want)) {
			t.Fatalf("%q 下载到的不是对应架构的程序", query)
		}
	}
	identityRequest(t, h, "GET", enrollmentTestPath+"/agent?arch=loong64", nil, admin, 400, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, nodeEnrollmentInput{Name: "arch-bad", Address: "192.0.2.90", Environment: "staging", Arch: "loong64"}, admin, 422, nil)

	// ARM 的凭证只认 ARM 程序，拿 x86 程序来领会被拒绝。
	record := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, nodeEnrollmentInput{Name: "arch-arm", Address: "192.0.2.91", Environment: "staging", Arch: "arm64"})
	secret := strings.Repeat("7", 64)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, tokenDigest(string(x86)), secret)), 409)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, tokenDigest(string(arm)), secret)), 200)

	// 没放 ARM 程序的平台：不列出来，也不签发领不了的凭证。
	if err := os.Remove(file + "-linux-arm64"); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "GET", enrollmentTestPath+"/agent/builds", nil, admin, 200, &builds)
	if len(builds.Items) != 1 || builds.Items[0].Arch != "amd64" {
		t.Fatalf("没有的架构不该列出：%+v", builds.Items)
	}
	identityRequest(t, h, "GET", enrollmentTestPath+"/agent?arch=arm64", nil, admin, 404, nil)
	identityRequest(t, h, "POST", enrollmentTestPath, nodeEnrollmentInput{Name: "arch-none", Address: "192.0.2.92", Environment: "staging", Arch: "arm64"}, admin, 422, nil)
}
