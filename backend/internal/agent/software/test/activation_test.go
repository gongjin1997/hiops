package software_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func TestReadServicePolicies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "services.json")
	good := `{"services":[{"application":"catalog","unit":"catalog@staging.service","healthURL":"http://[::1]:8080/readyz"}]}`
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(good)
	policies, err := software.ReadServicePolicies(path)
	if p := policies["catalog"]; err != nil || p.RestartSeconds != 10 || p.HealthSeconds != 15 {
		t.Fatalf("unexpected policy/default: %+v, %v", p, err)
	}
	// N-06: private LAN addresses and longer waits that still fit the lease.
	for _, relaxed := range []string{
		strings.Replace(good, "[::1]:8080", "10.1.2.3:8080", 1),
		strings.Replace(good, "[::1]:8080", "192.168.1.5:8443", 1),
		strings.Replace(good, `"healthURL":`, `"healthTimeoutSeconds":45,"healthURL":`, 1),
	} {
		write(relaxed)
		if _, err := software.ReadServicePolicies(path); err != nil {
			t.Fatalf("rejected a relaxed policy %s: %v", relaxed, err)
		}
	}
	for _, mutated := range []string{
		strings.Replace(good, "[::1]:8080", "localhost:8080", 1),
		strings.Replace(good, "[::1]:8080", "192.0.2.1:8080", 1),
		strings.Replace(good, "[::1]:8080", "user@[::1]:8080", 1),
		strings.Replace(good, "[::1]:8080/readyz", "[::1]:8080/readyz?key=test", 1),
		strings.Replace(good, "catalog@staging.service", "--bad.service", 1),
		strings.Replace(good, `"healthURL":`, `"command":"unsafe","healthURL":`, 1),
		strings.Replace(good, `"healthURL":`, `"healthTimeoutSeconds":51,"healthURL":`, 1),
		strings.Replace(good, `"healthURL":`, `"restartTimeoutSeconds":61,"healthTimeoutSeconds":1,"healthURL":`, 1),
		good + "{}",
		"{}",
		"null",
	} {
		write(mutated)
		if _, err := software.ReadServicePolicies(path); err == nil {
			t.Fatalf("accepted an invalid policy: %s", mutated)
		}
	}
	write(good)
	if err := os.Chmod(path, 0660); err != nil {
		t.Fatal(err)
	}
	if _, err := software.ReadServicePolicies(path); err == nil {
		t.Fatal("accepted group-writable policy")
	}
	link := filepath.Join(filepath.Dir(path), "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := software.ReadServicePolicies(link); err == nil {
		t.Fatal("accepted policy symlink")
	}
}

func TestHealthDoesNotFollowRedirect(t *testing.T) {
	var reached bool
	var guard sync.Mutex
	redirected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		guard.Lock()
		reached = true
		guard.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer redirected.Close()
	initial := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirected.URL, http.StatusFound)
	}))
	defer initial.Close()
	resp, err := software.LocalHealthClient().Get(initial.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	guard.Lock()
	defer guard.Unlock()
	if reached || resp.StatusCode != http.StatusFound {
		t.Fatal("followed redirect or masked it as a success")
	}
}

type isolatedUnit struct {
	listener *os.File
	config   string
	child    *exec.Cmd
	restarts int
	stops    int
}

func (u *isolatedUnit) kill() {
	if u.child != nil {
		_ = u.child.Process.Kill()
		_ = u.child.Wait()
		u.child = nil
	}
}

func (u *isolatedUnit) run(ctx context.Context, args ...string) ([]byte, error) {
	if len(args) < 6 || strings.Join(args[:3], " ") != "--system --no-ask-password --no-pager" ||
		args[len(args)-2] != "--" || args[len(args)-1] != "isolated.service" {
		return nil, errors.New("unexpected systemctl arguments")
	}
	switch args[3] {
	case "show":
		if args[4] != "--property=Id,LoadState,ActiveState" {
			return nil, errors.New("unexpected systemctl properties")
		}
		state := "inactive"
		if u.child != nil {
			state = "active"
		}
		return []byte("Id=isolated.service\nLoadState=loaded\nActiveState=" + state + "\n"), nil
	case "stop":
		u.stops++
		u.kill()
		return nil, nil
	case "restart":
		u.kill()
		u.restarts++
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		u.child = exec.Command(os.Args[0], "-test.run=^TestIsolatedNodeServiceProcess$")
		u.child.Env = append(os.Environ(), "HIOPS_TEST_UNIT_CONFIG="+u.config)
		reader, notify, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		u.child.ExtraFiles = []*os.File{u.listener, notify}
		err = u.child.Start()
		notify.Close()
		if err != nil {
			return nil, err
		}
		// Process startup under -race is separate from the service's readiness
		// verdict. Start the probe budget after the replacement owns the listener.
		deadline := time.Now().Add(10 * time.Second)
		if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
			deadline = limit
		}
		if err = reader.SetReadDeadline(deadline); err == nil {
			var mark [1]byte
			_, err = io.ReadFull(reader, mark[:])
		}
		if err != nil {
			u.kill()
		}
		return nil, err
	default:
		return nil, errors.New("unexpected systemctl operation")
	}
}

// This separate process stands in for the service controlled by the system manager.
func TestIsolatedNodeServiceProcess(t *testing.T) {
	path := os.Getenv("HIOPS_TEST_UNIT_CONFIG")
	if path == "" {
		return
	}
	fd := os.NewFile(3, "isolated-health-listener")
	listener, err := net.FileListener(fd)
	if err != nil {
		t.Fatal(err)
	}
	fd.Close()
	defer listener.Close()
	config, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	code := http.StatusServiceUnavailable
	if string(config) == "ready" {
		code = http.StatusNoContent
	}
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/readyz" || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(code)
	})}
	notify := os.NewFile(4, "isolated-service-started")
	if _, err := notify.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	notify.Close()
	if err := server.Serve(listener); err != nil {
		t.Fatal(err)
	}
}

type activationAPI struct {
	mu         sync.Mutex
	downloads  int
	unhealthy  string
	terminals  []software.ActivationResult
	cancelFrom int
	denyFrom   int
}

func (f *activationAPI) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/config") {
		content := "ready"
		if r.URL.Path == agentproto.TaskPath(f.unhealthy)+agentproto.TaskConfig {
			content = "not-ready"
		}
		_, _ = io.WriteString(w, content)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/artifact") {
		f.downloads++
		_, _ = io.WriteString(w, "payload")
		return
	}
	var payload struct {
		Status   string `json:"status"`
		Progress int    `json:"progress"`
		Message  string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if payload.Status == "running" && f.denyFrom != 0 && payload.Progress >= f.denyFrom {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if payload.Status != "running" {
		f.terminals = append(f.terminals, software.ActivationResult{Status: payload.Status, Message: payload.Message})
	}
	_ = json.NewEncoder(w).Encode(agentproto.ReleaseReportReply{Accepted: true, CancelRequested: f.cancelFrom != 0 && payload.Progress >= f.cancelFrom, LeaseSeconds: 75})
}

func (f *activationAPI) terminal(t *testing.T, status, contains string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.terminals) == 0 {
		t.Fatal("missing terminal result")
	}
	last := f.terminals[len(f.terminals)-1]
	if last.Status != status || !strings.Contains(last.Message, contains) {
		t.Fatalf("got %+v, want %s with %q", last, status, contains)
	}
}

func activationFixture(t *testing.T, unhealthy string) (*software.Manager, *isolatedUnit, *activationAPI, software.ServicePolicy) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	fd, err := listener.File()
	listener.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fd.Close() })
	api := &activationAPI{unhealthy: unhealthy}
	server := httptest.NewServer(http.HandlerFunc(api.handler))
	t.Cleanup(server.Close)
	a, err := newAgent(transport.Options{ServerURL: server.URL, Root: t.TempDir(), NodeID: "n1", Token: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	policy := software.ServicePolicy{Application: "catalog", Unit: "isolated.service", HealthURL: "http://" + address + "/readyz", RestartSeconds: 10, HealthSeconds: 1}
	unit := &isolatedUnit{listener: fd, config: filepath.Join(a.Opts.Root, "catalog", "current", "config")}
	t.Cleanup(unit.kill)
	a.Services = map[string]software.ServicePolicy{policy.Application: policy}
	a.Units = software.NewSystemdControllerForTest("", unit.run)
	a.ActivationHeartbeat = 20 * time.Millisecond
	return a, unit, api, policy
}

func TestServiceActivationAndRestoreUsingIsolatedProcess(t *testing.T) {
	a, unit, api, _ := activationFixture(t, "t2")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	first := fixture("t1", "payload", "ready")
	a.Handle(ctx, first)
	api.terminal(t, "succeeded", "服务已重启并通过业务健康")
	if unit.restarts != 1 || unit.child == nil {
		t.Fatal("the isolated service did not start")
	}
	oldPID := unit.child.Process.Pid
	first.Attempt++
	a.Handle(ctx, first)
	api.terminal(t, "succeeded", "服务已重启并通过业务健康")
	if unit.restarts != 1 || unit.child.Process.Pid != oldPID {
		t.Fatal("a completed activation restarted during replay")
	}
	bad := fixture("t2", "payload", "not-ready")
	a.Handle(ctx, bad)
	api.terminal(t, "failed", "已还原先前版本")
	if unit.restarts != 3 || unit.child == nil || unit.child.Process.Pid == oldPID {
		t.Fatal("candidate and the restored previous service were not both restarted")
	}
	if current, err := a.VerifyCurrent(first); err != nil || !current {
		t.Fatalf("previous contents not restored: %t, %v", current, err)
	}
	bad.Attempt++
	a.Handle(ctx, bad)
	api.terminal(t, "failed", "业务健康检查未通过")
	api.mu.Lock()
	downloads := api.downloads
	api.mu.Unlock()
	if downloads != 2 || unit.restarts != 3 {
		t.Fatal("failed activation replay caused another download or restart")
	}
}

func TestFirstInstallFailureStopsCandidate(t *testing.T) {
	a, unit, api, _ := activationFixture(t, "t1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	w := fixture("t1", "payload", "not-ready")
	a.Handle(ctx, w)
	api.terminal(t, "failed", "首次安装无先前版本")
	if unit.child != nil || unit.stops != 1 || unit.restarts != 1 {
		t.Fatal("the first failure did not stop the candidate process")
	}
	env, _, err := a.Locations(w)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := software.CurrentInstallKey(env); err != nil || got != "" {
		t.Fatalf("first-install current: %q, %v", got, err)
	}
}

func TestActivationRecoveryCutAndLeaseDecisions(t *testing.T) {
	a, unit, api, policy := activationFixture(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()
	first := fixture("t1", "payload", "ready")
	a.Handle(ctx, first)
	api.terminal(t, "succeeded", "业务健康")
	pending := fixture("t2", "payload", "ready")
	staged, err := a.Stage(ctx, pending)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(staged)
	if _, err := a.PrepareActivation(ctx, policy, pending); err != nil {
		t.Fatal(err)
	}
	// Crash cut between changing current and persisting the installed phase.
	if err := a.Install(ctx, pending, staged); err != nil {
		t.Fatal(err)
	}
	if err := a.RecoverActivation(ctx); err != nil {
		t.Fatal(err)
	}
	pending.Attempt++
	a.Handle(ctx, pending)
	api.terminal(t, "failed", "未确认该版本激活")
	if unit.restarts != 2 {
		t.Fatal("recovery must restart the previous service exactly once")
	}
	// N-05: a re-attempt that never reached activation installs again.
	missing := fixture("t3", "payload", "ready")
	missing.Attempt = 2
	missing.Cancel = true
	a.Handle(ctx, missing)
	api.terminal(t, "cancelled", "安装前收到取消")
	blocked := fixture("t3b", "payload", "ready")
	blocked.Attempt = 2
	if err := os.WriteFile(a.PendingPath(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Handle(ctx, blocked)
	api.terminal(t, "failed", "此前激活记录尚未恢复")
	if err := os.Remove(a.PendingPath()); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		id           string
		cancel, deny int
		status       string
		message      string
	}{
		{"t4", 92, 0, "cancelled", "已还原先前版本"},
		{"t5", 0, 92, "failed", "租约中断"},
	} {
		api.mu.Lock()
		api.cancelFrom, api.denyFrom = check.cancel, check.deny
		api.mu.Unlock()
		before := unit.restarts
		a.Handle(ctx, fixture(check.id, "payload", "ready"))
		api.terminal(t, check.status, check.message)
		if unit.restarts != before+1 {
			t.Fatal("cancel or lost lease restarted the candidate")
		}
		if current, err := a.VerifyCurrent(first); err != nil || !current {
			t.Fatalf("previous contents not restored: %t, %v", current, err)
		}
	}
	api.mu.Lock()
	api.cancelFrom, api.denyFrom = 0, 0
	api.mu.Unlock()
	retried := fixture("t3c", "payload", "ready")
	retried.Attempt = 2
	a.Handle(ctx, retried)
	api.terminal(t, "succeeded", "业务健康")
}

func TestActivationRecoveryRetainsJournalWhenPreviousCannotBeVerified(t *testing.T) {
	a, unit, api, policy := activationFixture(t, "t2")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first := fixture("t1", "payload", "ready")
	a.Handle(ctx, first)
	api.terminal(t, "succeeded", "业务健康")
	second := fixture("t2", "payload", "not-ready")
	staged, err := a.Stage(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(staged)
	if _, err := a.PrepareActivation(ctx, policy, second); err != nil {
		t.Fatal(err)
	}
	if err := a.Install(ctx, second, staged); err != nil {
		t.Fatal(err)
	}
	_, versions, err := a.Locations(first)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(versions, first.InstallKey, "config")
	if err := os.WriteFile(config, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.RecoverActivation(ctx); err == nil {
		t.Fatal("unverified prior installation was accepted")
	}
	if current, err := a.VerifyCurrent(second); err != nil || !current || unit.restarts != 1 {
		t.Fatalf("unsafe activation recovery: current=%t, restarts=%d, err=%v", current, unit.restarts, err)
	}
	if pending, err := a.ReadPending(); err != nil || pending.Phase != "restoring" {
		t.Fatalf("pending recovery lost: %+v, %v", pending, err)
	}
	if err := os.WriteFile(config, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.RecoverActivation(ctx); err != nil {
		t.Fatal(err)
	}
	if current, err := a.VerifyCurrent(first); err != nil || !current || unit.restarts != 2 {
		t.Fatalf("repaired prior installation not restored: current=%t, restarts=%d, err=%v", current, unit.restarts, err)
	}
}

func TestFileAlreadyInstalledDoesNotProveActivation(t *testing.T) {
	a, unit, api, _ := activationFixture(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	w := fixture("t1", "payload", "ready")
	staged, err := a.Stage(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(staged)
	if err := a.Install(ctx, w, staged); err != nil {
		t.Fatal(err)
	}
	a.Handle(ctx, w)
	api.terminal(t, "failed", "缺少服务激活确认")
	if unit.restarts != 0 {
		t.Fatal("an installed-only task unexpectedly restarted a service")
	}
}

// N-06: a changed services file takes effect without restarting the agent; a
// broken edit leaves the previous policies in force.
func TestServicePoliciesReloadWithoutRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "services.json")
	one := `{"services":[{"application":"catalog","unit":"catalog@staging.service","healthURL":"http://[::1]:8080/readyz"}]}`
	two := `{"services":[{"application":"catalog","unit":"catalog@staging.service","healthURL":"http://[::1]:8080/readyz"},` +
		`{"application":"orders","unit":"orders@staging.service","healthURL":"http://10.0.0.5:9000/readyz"}]}`
	if err := os.WriteFile(path, []byte(one), 0600); err != nil {
		t.Fatal(err)
	}
	m := software.NewManagerForTest(transport.Options{}, "http://127.0.0.1:1", nil, nil, nil, nil)
	m.WatchServicesFileForTest(path)
	if got := m.Policies(); len(got) != 1 {
		t.Fatalf("first read %d policies", len(got))
	}
	if err := os.WriteFile(path, []byte(two), 0600); err != nil {
		t.Fatal(err)
	}
	m.WatchServicesFileForTest(path)
	if _, ok := m.Policies()["orders"]; !ok {
		t.Fatal("added service not picked up without restart")
	}
	if err := os.WriteFile(path, []byte(`{"services":[{"application":"broken"`), 0600); err != nil {
		t.Fatal(err)
	}
	m.WatchServicesFileForTest(path)
	if got := m.Policies(); len(got) != 2 {
		t.Fatalf("broken edit replaced the policies in force: %d", len(got))
	}
}
