package nodeagent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"liveops/internal/nodeprovision"
)

func TestSupervisorStagesDefaultAndExplicitAgentRole(t *testing.T) {
	payload := []byte("local-candidate")
	hash := sha256.Sum256(payload)
	digest := hex.EncodeToString(hash[:])
	root := t.TempDir()
	version := "1.0"
	if err := os.Mkdir(filepath.Join(root, version), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, version, "liveops-agent"), payload, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("trust.json", map[string]string{version: digest})
	s := agentSupervisor{opts: SupervisorOptions{StateDir: t.TempDir(), ReleasesDir: root, TrustFile: filepath.Join(root, "trust.json"), Role: "agent"}}
	for _, local := range []string{"", "agent"} {
		candidate := nodeprovision.Candidate{Role: local, Version: version, Digest: digest}
		write("release.json", candidate)
		for _, remote := range []string{"", "agent", "master"} {
			candidate.Role = remote
			_, err := s.stage(candidate)
			if (err == nil) != (remote != "master") {
				t.Fatalf("local role %q, work role %q: %v", local, remote, err)
			}
		}
	}
}

func TestManagedRoleLifecycle(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "liveops-agent")
	if output, err := exec.Command("go", "build", "-o", binary, "../../cmd/liveops-agent").CombinedOutput(); err != nil {
		t.Fatalf("build role executable: %v: %s", err, output)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	controller := &lifecycleTestControl{}
	server := httptest.NewServer(http.HandlerFunc(controller.serve))
	defer server.Close()

	t.Run("router", func(t *testing.T) {
		router := lifecycleTestSupervisor(t, "router", server.URL, data, digest, nil)
		other := lifecycleTestSupervisor(t, "router", server.URL, data, digest, nil)
		if _, _, err := other.launch(t.Context()); err != nil {
			t.Fatal(err)
		}
		testApp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
		defer testApp.Close()

		exerciseManagedRoleLifecycle(t, router, controller)
		assertLocalRoleHealth(t, localRoleURL(t, other), true)
		assertLocalRoleHealth(t, testApp.URL, true)

		work := managedTestWork(t, router, "stop", "retire-router", digest)
		if ok, err := router.applyRoleLifecycle(t.Context(), work); !ok || err != nil {
			t.Fatalf("second stop: %v %v", ok, err)
		}
		bad := lifecycleTestUpgrade(t, router, "bad", []byte("invalid executable"), digest)
		if got := router.apply(t.Context(), bad); got.Status != "failed" || !router.roleStopped() || router.child != nil {
			t.Fatalf("failed upgrade changed stopped role: %+v", got)
		}
		assertLocalRoleHealth(t, localRoleURL(t, router), false)
		good := lifecycleTestUpgrade(t, router, "new", append(append([]byte(nil), data...), 0), digest)
		if got := router.apply(t.Context(), good); got.Status != "succeeded" || got.Digest != good.Digest || router.roleStopped() {
			t.Fatalf("successful upgrade did not activate new role: %+v", got)
		}
		assertLocalRoleHealth(t, localRoleURL(t, router), true)
		work = managedTestWork(t, router, "stop", "retire-upgraded-router", good.Digest)
		work.Version = good.Version
		if ok, err := router.applyRoleLifecycle(t.Context(), work); !ok || err != nil {
			t.Fatalf("stop after upgrade: %v %v", ok, err)
		}
		uninstall := work
		uninstall.Action = "uninstall"
		if got := router.apply(t.Context(), uninstall); got.Status != "succeeded" || router.roleStopped() {
			t.Fatalf("uninstall: %+v", got)
		}
		if _, err := os.Stat(router.active()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("active file after uninstall: %v", err)
		}
		assertLocalRoleHealth(t, localRoleURL(t, other), true)
	})

	t.Run("agent", func(t *testing.T) {
		agent := lifecycleTestSupervisor(t, "agent", server.URL, data, digest, nil)
		exerciseManagedRoleLifecycle(t, agent, controller)
	})

	t.Run("master", func(t *testing.T) {
		parent := lifecycleTestSupervisor(t, "router", server.URL, data, digest, nil)
		if _, _, err := parent.launch(t.Context()); err != nil {
			t.Fatal(err)
		}
		master := lifecycleTestSupervisor(t, "master", server.URL, data, digest, parent)
		exerciseManagedRoleLifecycle(t, master, controller)
		if !controller.deliveredParentEvent(master.childNonce) {
			t.Fatal("master startup did not relay a fresh event through its configured parent")
		}
		assertLocalRoleHealth(t, localRoleURL(t, parent), true)
	})

	t.Run("agent-supervisor-killed", func(t *testing.T) {
		agent := lifecycleTestSupervisor(t, "agent", server.URL, data, digest, nil)
		opts := agent.opts
		parent := exec.Command(binary, "-supervisor-state", opts.StateDir,
			"-supervisor-trust", opts.TrustFile, "-supervisor-releases", opts.StateDir,
			"-server", server.URL, "-node", opts.Agent.NodeID, "-root", opts.Agent.Root)
		parent.Env = append(os.Environ(), "LIVEOPS_AGENT_TOKEN="+opts.Agent.Token)
		if err := parent.Start(); err != nil {
			t.Fatal(err)
		}
		defer parent.Wait()
		defer parent.Process.Kill()
		child, err := findManagedTestChild(parent.Process.Pid, agent.active())
		if err != nil {
			t.Fatal(err)
		}
		if err := parent.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			actual, err := observeRoleProcess(child.PID)
			if errors.Is(err, os.ErrNotExist) || err == nil && actual != child {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("managed Agent PID %d outlived its supervisor: %v", child.PID, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

func findManagedTestChild(parent int, executable string) (roleProcess, error) {
	installed, err := os.Stat(executable)
	if err != nil {
		return roleProcess{}, err
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		threads, _ := filepath.Glob("/proc/" + strconv.Itoa(parent) + "/task/*/children")
		for _, thread := range threads {
			children, _ := os.ReadFile(thread)
			for _, value := range strings.Fields(string(children)) {
				running, err := os.Stat("/proc/" + value + "/exe")
				if err == nil && os.SameFile(running, installed) {
					pid, err := strconv.Atoi(value)
					if err != nil {
						return roleProcess{}, err
					}
					return observeRoleProcess(pid)
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return roleProcess{}, errors.New("managed child did not start")
}

func exerciseManagedRoleLifecycle(t *testing.T, s *agentSupervisor, control *lifecycleTestControl) {
	t.Helper()
	ctx := t.Context()
	digest, oldNonce, err := s.launch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stop := managedTestWork(t, s, "stop", "stop-"+s.opts.Role, digest)
	oldPID := s.child.Process.Pid
	wrong := stop
	wrong.Digest = strings.Repeat("1", 64)
	if ok, err := s.applyRoleLifecycle(ctx, wrong); ok || err != nil || s.child.Process.Pid != oldPID {
		t.Fatalf("wrong digest stop: %v %v", ok, err)
	}
	wrong = stop
	wrong.Version = "other"
	if ok, err := s.applyRoleLifecycle(ctx, wrong); ok || err != nil || s.child.Process.Pid != oldPID {
		t.Fatalf("wrong version stop: %v %v", ok, err)
	}
	if s.opts.Role != "agent" {
		wrong = stop
		cfg := *stop.Config
		cfg.Directory++
		wrong.Config = &cfg
		if ok, err := s.applyRoleLifecycle(ctx, wrong); ok || err != nil || s.child.Process.Pid != oldPID {
			t.Fatalf("wrong topology stop: %v %v", ok, err)
		}
		assertLocalRoleHealth(t, localRoleURL(t, s), true)
	}
	// The role poll consumes a real claim and leaves a durable receipt.
	control.queue(stop, true)
	if err := s.poll(ctx); err == nil || s.child == nil || s.child.Process.Pid != oldPID {
		t.Fatalf("lost claim response changed the owned role: %v", err)
	}
	s.claimLease = ""
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.roleStopped() || s.child != nil || s.lifecycle.Nonce != oldNonce {
		t.Fatalf("wrong locally stopped identity: %+v", s.lifecycle)
	}
	if _, err := observeRoleProcess(oldPID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old role PID %d remains alive: %v", oldPID, err)
	}
	if s.opts.Role != "agent" {
		assertLocalRoleHealth(t, localRoleURL(t, s), false)
	}
	installed, err := readLocalProvisionJSON[nodeprovision.Candidate](s.statePath("installed-release.json"))
	if err != nil || installed != stop.Candidate {
		t.Fatalf("previous supervisor installation did not bind: %+v %v", installed, err)
	}
	before, err := os.Stat(s.active())
	if err != nil {
		t.Fatal(err)
	}

	control.dropResultReply()
	if err := s.poll(ctx); err == nil {
		t.Fatal("expected lost result response")
	}
	// Reconstruct the supervisor's in-memory state from disk and retry.
	s.lifecycle, s.claimLease = nil, ""
	if err := s.loadLifecycle(); err != nil {
		t.Fatal(err)
	}
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}
	want := nodeprovision.Result{Role: s.opts.Role, Lease: stop.Lease, Status: "succeeded", Nonce: oldNonce, Digest: digest}
	if first, second := control.resultPair(); first != want || second != want {
		t.Fatalf("non-identical stop receipt after restart: %+v %+v", first, second)
	}
	if s.child != nil || s.lifecycle.Pending {
		t.Fatalf("role restarted during receipt replay: %+v", s.lifecycle)
	}
	if ok, err := s.applyRoleLifecycle(ctx, stop); !ok || err != nil || s.lifecycle.Nonce != oldNonce || s.child != nil {
		t.Fatalf("repeated stop had another side effect: %v %v", ok, err)
	}
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}

	start := managedTestWork(t, s, "start", "start-"+s.opts.Role, digest)
	control.queue(start, false)
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}
	freshNonce := s.childNonce
	if s.child == nil || s.roleStopped() || freshNonce == oldNonce || !nodeprovision.ValidDigest(freshNonce) {
		t.Fatalf("start did not boot a fresh role: %+v", s.lifecycle)
	}
	if s.opts.Role != "agent" {
		assertLocalRoleHealth(t, localRoleURL(t, s), true)
	}
	after, err := os.Stat(s.active())
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("lifecycle replaced the installed file: %v", err)
	}
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.applyRoleLifecycle(ctx, start); !ok || err != nil || s.childNonce != freshNonce {
		t.Fatalf("repeated start launched another role: %v %v", ok, err)
	}
	if err := s.poll(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestManagedRoleStopRecoveryBeforeSignal(t *testing.T) {
	// A separate local process represents a child of the supervisor that
	// previously wrote the stop journal. Recovery must wait for that identity
	// to exit and must never signal a process read from the journal.
	proc := exec.Command("/bin/sleep", "30")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Process.Kill()
		_ = proc.Wait()
	}()
	identity, err := observeRoleProcess(proc.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	s := agentSupervisor{opts: SupervisorOptions{Role: "agent", StateDir: root}}
	work := managedTestWork(t, &s, "stop", "interrupted-stop", strings.Repeat("a", 64))
	if err := s.storeLifecycle(roleLifecycle{Work: work, Nonce: strings.Repeat("b", 64), Pending: true, Process: &identity}); err != nil {
		t.Fatal(err)
	}
	restarted := agentSupervisor{opts: s.opts}
	if err := restarted.loadLifecycle(); err != nil {
		t.Fatal(err)
	}
	if err := restarted.finishRoleStop(); err == nil || !restarted.roleStopped() {
		t.Fatalf("recovered stop did not wait for prior process: %v", err)
	}
	if actual, err := observeRoleProcess(proc.Process.Pid); err != nil || actual != identity {
		t.Fatalf("recovery altered another process: %+v %v", actual, err)
	}
	if err := proc.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = proc.Wait()
	if err := restarted.finishRoleStop(); err != nil || restarted.lifecycle.Process != nil || !restarted.lifecycle.Pending {
		t.Fatalf("recover after process exit: %+v %v", restarted.lifecycle, err)
	}
}

func lifecycleTestSupervisor(t *testing.T, role, server string, data []byte, digest string, parent *agentSupervisor) *agentSupervisor {
	t.Helper()
	dir := t.TempDir()
	opts := SupervisorOptions{
		Role: role, StateDir: dir, TrustFile: filepath.Join(dir, "policy.json"),
		Agent: Options{ServerURL: server, Token: "test-token", NodeID: "role-test", Root: t.TempDir()},
	}
	if role != "agent" {
		portCount := 1
		if role == "master" {
			portCount = 2
		}
		var ports []int
		for range portCount {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			ports = append(ports, listener.Addr().(*net.TCPAddr).Port)
		}
		cfg := nodeprovision.RoleConfig{Role: role, Application: "test-app", Directory: ports[0], Parent: -1, Address: "127.0.0.1", Ports: ports}
		if parent != nil {
			local := managedTestWork(t, parent, "start", "parent-config", digest).Config
			cfg.Parent = local.Directory
			cfg.ParentAddress = net.JoinHostPort(local.Address, strconv.Itoa(local.Ports[0]))
		}
		opts.RoleConfigFile = filepath.Join(dir, "config.json")
		if err := writeActivationJSON(opts.RoleConfigFile, cfg); err != nil {
			t.Fatal(err)
		}
	}
	client, err := newAgent(opts.Agent)
	if err != nil {
		t.Fatal(err)
	}
	s := &agentSupervisor{opts: opts, client: client}
	t.Cleanup(s.stop)
	if err := os.WriteFile(s.active(), data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeActivationJSON(opts.TrustFile, map[string]string{"installed": digest}); err != nil {
		t.Fatal(err)
	}
	return s
}

func lifecycleTestUpgrade(t *testing.T, s *agentSupervisor, version string, data []byte, installedDigest string) nodeprovision.Work {
	t.Helper()
	s.opts.ReleasesDir = t.TempDir()
	candidate := managedTestWork(t, s, "upgrade", "upgrade-"+version, fmt.Sprintf("%x", sha256.Sum256(data)))
	candidate.Version = version
	dir := filepath.Join(s.opts.ReleasesDir, version)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, s.binaryName()), data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeActivationJSON(filepath.Join(s.opts.ReleasesDir, "release.json"), candidate.Candidate); err != nil {
		t.Fatal(err)
	}
	if err := writeActivationJSON(s.opts.TrustFile, map[string]string{"installed": installedDigest, version: candidate.Digest}); err != nil {
		t.Fatal(err)
	}
	return candidate
}

func managedTestWork(t *testing.T, s *agentSupervisor, action, id, digest string) nodeprovision.Work {
	t.Helper()
	var cfg *nodeprovision.RoleConfig
	if s.opts.Role != "agent" {
		v, err := readLocalProvisionJSON[nodeprovision.RoleConfig](s.opts.RoleConfigFile)
		if err != nil {
			t.Fatal(err)
		}
		cfg = &v
	}
	lease := sha256.Sum256([]byte(id))
	return nodeprovision.Work{ID: id, Action: action, Config: cfg, Lease: hex.EncodeToString(lease[:]),
		Candidate: nodeprovision.Candidate{Role: s.opts.Role, Version: "installed", Digest: digest}}
}

func localRoleURL(t *testing.T, s *agentSupervisor) string {
	t.Helper()
	cfg, err := readLocalProvisionJSON[nodeprovision.RoleConfig](s.opts.RoleConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	return "http://" + net.JoinHostPort(cfg.Address, strconv.Itoa(cfg.Ports[0])) + "/healthz"
}

func assertLocalRoleHealth(t *testing.T, address string, wantUp bool) {
	t.Helper()
	resp, err := http.Get(address)
	if err == nil {
		resp.Body.Close()
	}
	if wantUp && (err != nil || resp.StatusCode != http.StatusNoContent) || !wantUp && err == nil {
		t.Fatalf("health endpoint %s up=%t: %v %v", address, wantUp, resp, err)
	}
}

type lifecycleTestControl struct {
	mu         sync.Mutex
	work       *nodeprovision.Work
	lastLease  string
	lostClaim  bool
	lostResult bool
	receipts   []nodeprovision.Result
	lastBoot   nodeprovision.Boot
	routerBoot string
	events     map[string]string
	delivered  string
}

func (c *lifecycleTestControl) queue(work nodeprovision.Work, lostReply bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.work, c.lostClaim, c.lastLease = &work, lostReply, ""
	c.receipts = nil
}

func (c *lifecycleTestControl) dropResultReply() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lostResult = true
}

func (c *lifecycleTestControl) resultPair() (nodeprovision.Result, nodeprovision.Result) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.receipts) != 2 {
		return nodeprovision.Result{}, nodeprovision.Result{}
	}
	return c.receipts[0], c.receipts[1]
}

func (c *lifecycleTestControl) deliveredParentEvent(nonce string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.delivered == nonce
}

func (c *lifecycleTestControl) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case r.URL.Path == nodeprovision.ObservePath:
		if err := json.NewDecoder(r.Body).Decode(&c.lastBoot); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if c.lastBoot.Role == "router" {
			c.routerBoot = c.lastBoot.Nonce
		}
		w.WriteHeader(http.StatusOK)
	case r.URL.Path == nodeprovision.RoleEventRequestPath:
		var event nodeprovision.RoleEvent
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil || event.ID != c.lastBoot.Nonce || event.Role != c.lastBoot.Role {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(event.ID)))
		if c.events == nil {
			c.events = make(map[string]string)
		}
		c.events[id] = event.ID
		_ = json.NewEncoder(w).Encode(nodeprovision.RoleEvent{ID: id})
	case r.URL.Path == nodeprovision.RoleEventReceivePath:
		var event nodeprovision.RoleEvent
		nonce := r.Header.Get(nodeprovision.ParentBootHeader)
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil || c.events[event.ID] == "" || nonce == "" || nonce != c.routerBoot {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.delivered = c.events[event.ID]
		w.WriteHeader(http.StatusOK)
	case r.URL.Path == nodeprovision.ClaimPath:
		lease := r.Header.Get(nodeprovision.ClaimLeaseHeader)
		if r.Header.Get(nodeprovision.LifecycleHeader) != "1" || !nodeprovision.ValidDigest(lease) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if c.lostClaim {
			c.lostClaim, c.lastLease = false, lease
			dropLifecycleTestResponse(w)
			return
		}
		if c.lastLease != "" && lease != c.lastLease {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"work": c.work})
		c.work, c.lastLease = nil, ""
	case strings.HasPrefix(r.URL.Path, nodeprovision.ResultPath):
		var receipt nodeprovision.Result
		if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.receipts = append(c.receipts, receipt)
		if c.lostResult {
			c.lostResult = false
			dropLifecycleTestResponse(w)
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func dropLifecycleTestResponse(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}
