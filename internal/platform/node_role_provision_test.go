package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/nodeagent"
	"liveops/internal/nodeprovision"
)

func TestNodeRoleProvisionUsesRealSupervisorAndParentReceipts(t *testing.T) {
	db := environmentTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	router := s.Handler(nil)
	claimLoss := roleProvisionReplyDrop{node: "child-router", path: nodeprovision.ClaimPath}
	bootLoss := roleProvisionReplyDrop{node: "child-router", path: nodeprovision.ObservePath}
	eventGrantLoss := roleProvisionReplyDrop{node: "child-router", path: nodeprovision.RoleEventRequestPath}
	parentReceiptLoss := roleProvisionReplyDrop{node: "root-router", path: nodeprovision.RoleEventReceivePath}
	successLoss := roleProvisionReplyDrop{node: "child-router", path: nodeprovision.ResultPath}
	failureLoss := roleProvisionReplyDrop{node: "master-role", path: nodeprovision.ResultPath}
	losses := []*roleProvisionReplyDrop{&claimLoss, &bootLoss, &eventGrantLoss, &parentReceiptLoss, &successLoss, &failureLoss}
	for _, loss := range losses[:len(losses)-1] {
		loss.armed.Store(true)
	}
	var rootBoot, childBoot atomic.Pointer[nodeprovision.Boot]
	var holdChildFinish, holdChildEvent, holdRootHealth atomic.Bool
	type interceptedRoleResult struct {
		path   string
		result nodeprovision.Result
	}
	intercepted := make(chan interceptedRoleResult, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.Header.Get("X-Node-ID")
		if r.URL.Path == nodeprovision.ObservePath && (name == "root-router" || name == "child-router") {
			raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
			var boot nodeprovision.Boot
			if err != nil || json.Unmarshal(raw, &boot) != nil {
				t.Error("cannot capture fixture boot")
			} else if name == "root-router" {
				rootBoot.Store(&boot)
			} else {
				childBoot.Store(&boot)
			}
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		if name == "root-router" && holdRootHealth.Load() && r.URL.Path == nodeprovision.RoleHealthPath {
			http.Error(w, "fixture defers new parent health", http.StatusServiceUnavailable)
			return
		}
		if name == "child-router" && holdChildEvent.Load() && r.URL.Path == nodeprovision.RoleEventRequestPath {
			http.Error(w, "fixture defers new event", http.StatusServiceUnavailable)
			return
		}
		if name == "child-router" && holdChildFinish.Load() && strings.HasPrefix(r.URL.Path, nodeprovision.ResultPath) {
			var result nodeprovision.Result
			if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
				t.Error(err)
			}
			if result.Status == "succeeded" {
				select {
				case intercepted <- interceptedRoleResult{r.URL.Path, result}:
				default:
				}
			}
			http.Error(w, "fixture delays the status", http.StatusServiceUnavailable)
			return
		}
		for _, loss := range losses {
			if loss.matches(r) {
				loss.serve(t, router, w, r)
				return
			}
		}
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	admin := loginProjectionUser(t, router, "admin")
	viewer := grantProjectionUser(t, router, admin, "main", "role-reader", "viewer")
	reader := loginProjectionUser(t, router, viewer.Username)

	run := func(q string, args ...any) {
		t.Helper()
		if _, err = db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err == nil {
			err = os.WriteFile(name+".new", data, 0600)
		}
		if err == nil {
			err = os.Rename(name+".new", name)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	binaries := map[string][]byte{}
	for _, build := range []struct{ version, ldflags, source string }{
		{"v1", "", "./cmd/liveops-agent"}, {"v2", "-s -w", "./cmd/liveops-agent"},
		{"bad", "", filepath.Join(t.TempDir(), "main.go")},
	} {
		out := filepath.Join(t.TempDir(), "candidate")
		if build.version == "bad" {
			if err = os.WriteFile(build.source, []byte("package main\nimport \"os\"\nfunc main(){os.Exit(2)}\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"build", "-buildvcs=false", "-o", out}
		if build.ldflags != "" {
			args = append(args, "-ldflags", build.ldflags)
		}
		command := exec.CommandContext(ctx, "go", append(args, build.source)...)
		command.Dir = "../.."
		if raw, e := command.CombinedOutput(); e != nil {
			t.Fatalf("role candidate build: %v %s", e, raw)
		}
		binaries[build.version], err = os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
	}

	type fixture struct {
		name, token string
		config      nodeprovision.RoleConfig
		opts        nodeagent.SupervisorOptions
		trust       map[string]string
		stop        context.CancelFunc
		done        chan error
	}
	var reservations []net.Listener
	port := func(address string) int {
		t.Helper()
		listener, err := net.Listen("tcp", net.JoinHostPort(address, "0"))
		if err != nil {
			t.Fatal(err)
		}
		reservations = append(reservations, listener)
		t.Cleanup(func() { listener.Close() })
		return listener.Addr().(*net.TCPAddr).Port
	}
	makeFixture := func(role, name, address string, id, parent int, parentAddr string, ports ...int) *fixture {
		t.Helper()
		f := &fixture{name: name, token: "role-fixture-" + name, config: nodeprovision.RoleConfig{
			Role: role, Address: address, Directory: id, Parent: parent, ParentAddress: parentAddr, Application: "main", Ports: ports,
		}}
		run("INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES($1,'main',$1,'staging',$2,$3)",
			f.name, address, releaseHash([]byte(f.token)))
		if role == "master" {
			run("INSERT INTO ap_master_t(id,app_id,router_id,host_name,host_ip,pub_port,rep_port,state) VALUES($1,'main',$2,$3,$4,$5,$6,1)",
				id, parent, name, address, ports[0], ports[1])
		} else {
			run("INSERT INTO ap_router_t(id,app_id,parent_id,host_name,host_ip,tcp_port,state) VALUES($1,'main',$2,$3,$4,$5,1)",
				id, parent, name, address, ports[0])
		}
		releases := t.TempDir()
		config, trust := filepath.Join(releases, "topology.json"), filepath.Join(releases, "trust.json")
		f.opts = nodeagent.SupervisorOptions{StateDir: t.TempDir(), ReleasesDir: releases, TrustFile: trust, Role: role, RoleConfigFile: config,
			Agent: nodeagent.Options{ServerURL: server.URL, NodeID: f.name, Token: f.token, Root: t.TempDir(), PollInterval: 100 * time.Millisecond}}
		write(config, f.config)
		f.trust = map[string]string{}
		for version, content := range binaries {
			dir := filepath.Join(releases, version)
			if err = os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, "liveops-agent-"+role), content, 0700); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(content)
			f.trust[version] = hex.EncodeToString(sum[:])
		}
		write(trust, f.trust)
		t.Cleanup(func() {
			if f.stop != nil {
				f.stop()
				<-f.done
			}
		})
		return f
	}
	rootAddr, childAddr, masterAddr := "127.0.0.21", "127.0.0.22", "127.0.0.23"
	rootPort, childPort := port(rootAddr), port(childAddr)
	root := makeFixture("router", "root-router", rootAddr, 101, -1, "", rootPort)
	child := makeFixture("router", "child-router", childAddr, 102, 101, fmt.Sprintf("%s:%d", rootAddr, rootPort), childPort)
	master := makeFixture("master", "master-role", masterAddr, 201, 102, fmt.Sprintf("%s:%d", childAddr, childPort), port(masterAddr), port(masterAddr))
	for _, l := range reservations {
		l.Close()
	}
	wait := func(expect string, limit time.Duration, check func() (bool, string)) {
		t.Helper()
		tick := time.NewTicker(30 * time.Millisecond)
		defer tick.Stop()
		deadline := time.NewTimer(limit)
		defer deadline.Stop()
		for {
			done, observed := check()
			if done {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s (%s): %v", expect, observed, ctx.Err())
			case <-deadline.C:
				t.Fatalf("%s (%s)", expect, observed)
			case <-tick.C:
			}
		}
	}
	advertise := func(f *fixture, version string) {
		t.Helper()
		write(filepath.Join(f.opts.ReleasesDir, "release.json"), nodeprovision.Candidate{Role: f.config.Role, Version: version, Digest: f.trust[version]})
	}
	start := func(f *fixture) {
		t.Helper()
		childCtx, stop := context.WithCancel(ctx)
		f.stop, f.done = stop, make(chan error, 1)
		go func() { f.done <- nodeagent.RunSupervisor(childCtx, f.opts) }()
	}
	stop := func(f *fixture) {
		t.Helper()
		f.stop()
		if err := <-f.done; err != nil {
			t.Fatal(err)
		}
		f.stop = nil
	}
	candidate := func(f *fixture, version string) {
		t.Helper()
		advertise(f, version)
		wait("candidate "+f.name+" "+version, 9*time.Second, func() (bool, string) {
			var found bool
			err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM relay_node_agent_candidates WHERE node_id=$1 AND role=$2 AND version=$3)", f.name, f.config.Role, version).Scan(&found)
			return err == nil && found, fmt.Sprintf("registered=%t err=%v", found, err)
		})
	}
	submit := func(f *fixture, action, version string, auth *http.Cookie, success bool) string {
		t.Helper()
		var out portalInput
		body := portalInput{f.config.Role + "Id": f.config.Directory, "version": version}
		if auth == reader {
			identityRequest(t, router, "POST", "/liveops/foundation/api/"+f.config.Role+"/"+action, body, auth, 403, nil)
			return ""
		}
		identityRequest(t, router, "POST", "/liveops/foundation/api/"+f.config.Role+"/"+action, body, auth, 200, &out)
		id := portalText(out, "requestId")
		if success != (portalText(out, "code") == "200" && id != "") {
			t.Fatalf("%s %s rejected or accepted unexpectedly: %v", f.name, action, out)
		}
		return id
	}
	observation := func(f *fixture, action, version, expected string) string {
		t.Helper()
		id := submit(f, action, version, admin, true)
		// Allow the claim/receipt round trips and the supervisor's own boot and rollback deadlines.
		wait("role job "+f.name+" "+action+" "+expected, 32*time.Second, func() (bool, string) {
			var state string
			var boot, parentCount int
			err := db.QueryRowContext(ctx, `SELECT status,
 (SELECT count(*) FROM relay_node_agent_boot_observations b WHERE b.node_id=q.node_id AND b.role=q.role AND b.observed_at>=q.claimed_at),
 (SELECT count(*) FROM relay_node_role_events e WHERE e.child_node=q.node_id AND e.child_role=q.role AND e.received_at>=q.claimed_at)
 FROM relay_node_agent_installs q WHERE id=$1`, id).Scan(&state, &boot, &parentCount)
			observed := fmt.Sprintf("state=%s boot=%d parent=%d err=%v", state, boot, parentCount, err)
			if err == nil && (state == "failed" || state == "rolled_back" || state == "expired" || state == "succeeded") && state != expected {
				t.Fatalf("%s %s want %s (%s)", f.name, action, expected, observed)
			}
			return err == nil && state == expected, observed
		})
		var receipt portalInput
		identityRequest(t, router, "GET", "/liveops/api/v1/projects/main/nodes/"+f.name+"/provision/"+id, nil, admin, 200, &receipt)
		if portalText(receipt, "role") != f.config.Role || portalText(receipt, "status") != expected {
			t.Fatal(receipt)
		}
		return id
	}
	assertState := func(f *fixture, state int, version string) {
		t.Helper()
		var status int
		var actual string
		err := db.QueryRowContext(ctx, "SELECT state,coalesce(version,'') FROM "+roleDirectoryTable(f.config.Role)+" WHERE id=$1", f.config.Directory).Scan(&status, &actual)
		if err != nil || status != state || actual != version {
			t.Fatalf("directory %s %d %s (%v)", f.name, status, actual, err)
		}
	}
	assertEvent := func(f, p *fixture, job string) {
		t.Helper()
		var count int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM relay_node_role_events e JOIN relay_node_agent_installs j ON j.id=$4
 WHERE e.project_id='main' AND e.child_node=$1 AND e.parent_node=$2 AND e.child_role=$3 AND e.received_at>=j.claimed_at`,
			f.name, p.name, f.config.Role, job).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("expected a single %s -> %s event, got %d (%v)", f.name, p.name, count, err)
		}
	}
	assertReplyReplay := func(f *fixture, action, state string, loss *roleProvisionReplyDrop) {
		t.Helper()
		wait("receipt replay "+f.name+" "+state, 9*time.Second, func() (bool, string) {
			_, err := os.Stat(filepath.Join(f.opts.StateDir, "pending-receipt.json"))
			confirmed := loss.delivered.Load()
			return confirmed && os.IsNotExist(err), fmt.Sprintf("confirmed=%t pending=%v", confirmed, err)
		})
		if _, err := os.Stat(filepath.Join(f.opts.StateDir, "unconfirmed-receipt.json")); !os.IsNotExist(err) {
			t.Fatalf("%s saved an unconfirmed receipt (%v)", f.name, err)
		}
		var count int
		err := db.QueryRowContext(ctx, "SELECT count(*) FROM audit_events WHERE target=$1 AND action=$2",
			f.name, "node."+f.config.Role+"."+action+"."+state).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("%s %s expected one %s audit, got %d (%v)", f.name, action, state, count, err)
		}
	}
	start(root)
	start(child)
	start(master)
	for _, f := range []*fixture{root, child, master} {
		candidate(f, "v1")
	}
	if err := nodeagent.RunSupervisor(ctx, child.opts); err == nil {
		t.Fatal("second child supervisor acquired the role directory lock")
	}
	submit(child, "install", "v1", admin, false)
	submit(master, "install", "v1", admin, false)
	submit(root, "install", "v1", reader, false)
	observation(root, "install", "v1", "succeeded")
	assertEvent(child, root, observation(child, "install", "v1", "succeeded"))
	assertReplyReplay(child, "install", "succeeded", &successLoss)
	for _, loss := range losses[:len(losses)-1] {
		if !loss.dropped.Load() || !loss.delivered.Load() {
			t.Fatalf("missing committed response loss and replay for %s %s", loss.node, loss.path)
		}
	}
	assertEvent(master, child, observation(master, "install", "v1", "succeeded"))
	for _, f := range []*fixture{root, child, master} {
		assertState(f, 0, "v1")
	}
	refreshRouters := func() {
		t.Helper()
		var out portalInput
		identityRequest(t, router, "POST", "/liveops/foundation/api/router/refresh", portalInput{}, admin, 200, &out)
		if portalText(out, "code") != "200" {
			t.Fatal(out)
		}
	}
	run("UPDATE ap_router_t SET parent_id=-1,version='old-directory' WHERE id=$1", child.config.Directory)
	refreshRouters()
	assertState(child, 0, "v1")
	var parent int
	if err = db.QueryRowContext(ctx, "SELECT parent_id FROM ap_router_t WHERE id=$1", child.config.Directory).Scan(&parent); err != nil || parent != root.config.Directory {
		t.Fatal(parent, err)
	}
	run("UPDATE nodes SET token_hash=$2 WHERE id=$1", root.name, releaseHash([]byte("rotated-test-credential")))
	refreshRouters()
	assertState(root, 1, "v1")
	assertState(child, 1, "v1")
	run("UPDATE nodes SET token_hash=$2 WHERE id=$1", root.name, releaseHash([]byte(root.token)))
	refreshRouters()
	assertState(child, 0, "v1")
	postRole := func(target *fixture, endpoint string, input any, want int) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw)).WithContext(ctx)
		req.Header.Set("X-Node-ID", target.name)
		req.Header.Set("Authorization", "Bearer "+target.token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: %d want %d %s", endpoint, w.Code, want, w.Body.String())
		}
		return w
	}
	restartParent := func(rotate bool) *nodeprovision.Boot {
		t.Helper()
		prior := rootBoot.Load()
		if prior == nil {
			t.Fatal("fixture parent boot missing")
		}
		stop(root)
		if rotate {
			root.token = "rotated-" + uid()
			root.opts.Agent.Token = root.token
			run("UPDATE nodes SET token_hash=$2 WHERE id=$1", root.name, releaseHash([]byte(root.token)))
		}
		start(root)
		wait("same-digest parent re-registers with current identity", 9*time.Second, func() (bool, string) {
			boot := rootBoot.Load()
			if boot == nil || boot.Nonce == prior.Nonce || boot.Digest != prior.Digest {
				return false, "missing fresh parent boot"
			}
			var known bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_boot_observations
 WHERE node_id=$1 AND nonce_hash=$2 AND token_hash=$3 AND digest=$4)`, root.name, bootObservationKey(boot.Nonce), releaseHash([]byte(root.token)), boot.Digest).Scan(&known)
			return err == nil && known, fmt.Sprint(err)
		})
		return prior
	}
	rotateParent := func() {
		t.Helper()
		restartParent(true)
		postRole(root, nodeprovision.RoleHealthPath, nodeprovision.RoleEvent{Role: "router", ID: rootBoot.Load().Nonce}, 200)
	}
	replayCurrentChild := func(nonce string) {
		t.Helper()
		out := postRole(child, nodeprovision.RoleEventRequestPath, nodeprovision.RoleEvent{Role: "router", ID: nonce}, 200)
		var event nodeprovision.RoleEvent
		if err := json.Unmarshal(out.Body.Bytes(), &event); err != nil || !nodeprovision.ValidDigest(event.ID) {
			t.Fatal(out.Body.String(), err)
		}
		b, _ := json.Marshal(event)
		res, err := http.Post("http://"+child.config.ParentAddress+nodeprovision.PeerEventPath, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusOK {
			t.Fatal(res.Status)
		}
	}
	var oldReceipt string
	if err = db.QueryRowContext(ctx, `SELECT id FROM relay_node_role_events WHERE child_node=$1 AND received_at IS NOT NULL
 ORDER BY received_at DESC LIMIT 1`, child.name).Scan(&oldReceipt); err != nil {
		t.Fatal(err)
	}
	holdChildEvent.Store(true)
	holdRootHealth.Store(true)
	priorParentBoot := restartParent(false)
	currentParentBoot := rootBoot.Load()
	var heartbeatAt, bootAt time.Time
	var withinWindow bool
	err = db.QueryRowContext(ctx, `SELECT a.observed_at,b.observed_at,
 a.observed_at>=statement_timestamp()-interval '2 minutes'
 FROM relay_node_role_active a JOIN relay_node_agent_boot_observations b
 ON b.node_id=a.node_id AND b.project_id=a.project_id AND b.role=a.role AND b.digest=a.digest
 WHERE a.node_id=$1 AND b.nonce_hash=$2`, root.name, bootObservationKey(currentParentBoot.Nonce)).
		Scan(&heartbeatAt, &bootAt, &withinWindow)
	if err != nil || !withinWindow || !heartbeatAt.Before(bootAt) {
		t.Fatalf("fixture needs a still-recent pre-boot parent observation: %s / %s / %t (%v)", heartbeatAt, bootAt, withinWindow, err)
	}
	t.Logf("same-version Router restart: prior observation=%s current boot=%s same digest=%t same credential=true",
		heartbeatAt.UTC().Format(time.RFC3339Nano), bootAt.UTC().Format(time.RFC3339Nano), priorParentBoot.Digest == currentParentBoot.Digest)
	refreshRouters()
	assertState(root, 1, "v1")
	assertState(child, 1, "v1")
	postRole(child, nodeprovision.RoleEventRequestPath, nodeprovision.RoleEvent{Role: "router", ID: childBoot.Load().Nonce}, 409)
	postRole(root, nodeprovision.RoleEventReceivePath, nodeprovision.RoleEvent{ID: oldReceipt}, 409)
	postRole(root, nodeprovision.RoleHealthPath, nodeprovision.RoleEvent{Role: "router", ID: priorParentBoot.Nonce}, 409)
	submit(child, "upgrade", "v1", admin, false)
	postRole(root, nodeprovision.RoleHealthPath, nodeprovision.RoleEvent{Role: "router", ID: currentParentBoot.Nonce}, 200)
	err = db.QueryRowContext(ctx, "SELECT observed_at FROM relay_node_role_active WHERE project_id='main' AND node_id=$1 AND role='router'", root.name).
		Scan(&heartbeatAt)
	if err != nil || heartbeatAt.Before(bootAt) {
		t.Fatalf("current boot did not refresh the parent health: %s / %s (%v)", heartbeatAt, bootAt, err)
	}
	t.Logf("Router observation accepted for current boot: %s", heartbeatAt.UTC().Format(time.RFC3339Nano))
	refreshRouters()
	assertState(root, 0, "v1")
	assertState(child, 1, "v1")
	postRole(child, nodeprovision.RoleHealthPath, nodeprovision.RoleEvent{Role: "router", ID: childBoot.Load().Nonce}, 409)
	postRole(root, nodeprovision.RoleEventReceivePath, nodeprovision.RoleEvent{ID: oldReceipt}, 409)
	replayCurrentChild(childBoot.Load().Nonce)
	postRole(child, nodeprovision.RoleHealthPath, nodeprovision.RoleEvent{Role: "router", ID: childBoot.Load().Nonce}, 200)
	var parentReceivedAt time.Time
	err = db.QueryRowContext(ctx, `SELECT received_at FROM relay_node_role_events
 WHERE project_id='main' AND parent_node=$1 AND child_node=$2 AND received_at >= $3
 ORDER BY received_at DESC LIMIT 1`, root.name, child.name, bootAt).Scan(&parentReceivedAt)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("new child receipt relayed over the restarted Router: %s", parentReceivedAt.UTC().Format(time.RFC3339Nano))
	refreshRouters()
	assertState(child, 0, "v1")
	holdChildEvent.Store(false)
	holdRootHealth.Store(false)
	submit(child, "uninstall", "", admin, false)

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+nodeprovision.RoleEventReceivePath,
		bytes.NewBufferString(fmt.Sprintf(`{"id":%q}`, strings.Repeat("0", 64))))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Node-ID", root.name)
	request.Header.Set("Authorization", "Bearer "+root.token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusConflict {
		t.Fatal(response.StatusCode)
	}
	candidate(child, "v2")
	holdChildFinish.Store(true)
	childUpgrade := submit(child, "upgrade", "v2", admin, true)
	var actual interceptedRoleResult
	select {
	case actual = <-intercepted:
	case <-time.After(8 * time.Second):
		t.Fatal("child upgrade never reached its real result callback")
	}
	if actual.path != nodeprovision.ResultPath+childUpgrade || actual.result.Digest != child.trust["v2"] {
		t.Fatalf("uncorrelated child completion %s", actual.path)
	}
	holdChildEvent.Store(true)
	rotateParent()
	postRole(child, actual.path, actual.result, 409)
	var upgradeState string
	if err = db.QueryRowContext(ctx, "SELECT status FROM relay_node_agent_installs WHERE id=$1", childUpgrade).Scan(&upgradeState); err != nil || upgradeState != "leased" {
		t.Fatal(upgradeState, err)
	}
	replayCurrentChild(actual.result.Nonce)
	postRole(child, actual.path, actual.result, 200)
	postRole(child, actual.path, actual.result, 200)
	holdChildEvent.Store(false)
	holdChildFinish.Store(false)
	assertState(child, 0, "v2")
	candidate(master, "v2")
	assertEvent(master, child, observation(master, "upgrade", "v2", "succeeded"))
	candidate(master, "bad")
	assertEvent(master, child, observation(master, "upgrade", "bad", "rolled_back"))
	assertState(master, 0, "v2")
	stop(master)
	start(master)
	wait("master restart after rollback", 12*time.Second, func() (bool, string) {
		res, err := http.Get(fmt.Sprintf("http://%s:%d/healthz", masterAddr, master.config.Ports[0]))
		if err != nil {
			return false, err.Error()
		}
		res.Body.Close()
		return res.StatusCode == http.StatusNoContent, res.Status
	})
	observation(master, "uninstall", "", "succeeded")
	failureLoss.armed.Store(true)
	observation(master, "install", "bad", "failed")
	assertReplyReplay(master, "install", "failed", &failureLoss)
	for _, f := range []*fixture{master, child, root} {
		if f != master {
			observation(f, "uninstall", "", "succeeded")
		}
		assertState(f, 1, "")
		for _, port := range f.config.Ports {
			listener, err := net.Listen("tcp", net.JoinHostPort(f.config.Address, fmt.Sprint(port)))
			if err != nil {
				t.Fatalf("uninstalled role port %s %d: %v", f.name, port, err)
			}
			listener.Close()
		}
	}
	run("UPDATE nodes SET last_seen=clock_timestamp() WHERE id IN ($1,$2,$3)", master.name, child.name, root.name)
	for _, f := range []*fixture{master, child} {
		var scan portalInput
		identityRequest(t, router, "POST", "/liveops/foundation/api/"+f.config.Role+"/scan", portalInput{}, admin, 200, &scan)
		if portalText(scan, "code") != "200" {
			t.Fatal(scan)
		}
		assertState(f, 1, "")
	}
}

// roleProvisionReplyDrop closes a response only after the real handler commits.
type roleProvisionReplyDrop struct {
	node, path                string
	armed, dropped, delivered atomic.Bool
}

func (f *roleProvisionReplyDrop) matches(r *http.Request) bool {
	return f.armed.Load() && !f.delivered.Load() && r.Header.Get("X-Node-ID") == f.node &&
		(r.URL.Path == f.path || f.path == nodeprovision.ResultPath && strings.HasPrefix(r.URL.Path, f.path))
}

func (f *roleProvisionReplyDrop) serve(t *testing.T, next http.Handler, w http.ResponseWriter, r *http.Request) {
	captured := httptest.NewRecorder()
	next.ServeHTTP(captured, r)
	committed := captured.Code == http.StatusOK
	if f.path == nodeprovision.ClaimPath {
		var reply struct {
			Work *nodeprovision.Work
		}
		committed = committed && json.Unmarshal(captured.Body.Bytes(), &reply) == nil && reply.Work != nil
	}
	if committed {
		if f.dropped.CompareAndSwap(false, true) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
				return
			}
			t.Errorf("cannot drop committed %s response", f.path)
		} else {
			f.delivered.Store(true)
		}
	}
	for k, values := range captured.Header() {
		w.Header()[k] = values
	}
	w.WriteHeader(captured.Code)
	_, _ = w.Write(captured.Body.Bytes())
}
