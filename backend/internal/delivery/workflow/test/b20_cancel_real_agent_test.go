package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"hiops/internal/conf"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	// kill(pid, 0) still succeeds for a terminated child until PID 1
	// reaps it. The name in parentheses can include spaces and ')'.
	if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		line := string(raw)
		if end := strings.LastIndexByte(line, ')'); end >= 0 {
			if state := strings.Fields(line[end+1:]); len(state) > 0 {
				return state[0] != "Z" && state[0] != "X"
			}
		}
	}
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func waitFileInt(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for PID file %s", path)
	return 0
}

// TestB20CancelRealAgentStopRaceAndOfflinePostgres verifies all 3 B20 scenarios with real hiops-agent processes:
//  1. Stopping a running "sleep 120" script first marks the target unconfirmed ("已请求停止，等待节点确认"),
//     terminates the OS process group within 10s via Agent 5s heartbeat, and transitions target & run to cancelled;
//  2. Stopping a script that finishes cleanly BEFORE the next 5s cancel heartbeat writes back actual succeeded
//     and updates live inventory per B08 (never falsely marks it cancelled);
//  3. Disconnecting the Agent before stopping leaves the dispatched target in unconfirmed (never falsely cancelled).
func TestB20CancelRealAgentStopRaceAndOfflinePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	execSvc := h.Server.ExecutionService()

	tmpDir := t.TempDir()
	pidFile1 := filepath.Join(tmpDir, "sleep1.pid")
	pidFile3 := filepath.Join(tmpDir, "sleep3.pid")

	art := "b20-art\n"
	// Case 1 script: spawns sleep 120, records sleep child PID, waits for it.
	sleepScript := fmt.Sprintf("#!/bin/sh\nset -eu\nsleep 120 &\nCHILD=$!\necho \"$CHILD\" > %q\necho \"started-sleep\"\nwait \"$CHILD\"\n", pidFile1)
	// Case 2 script: runs for 1.5s (shorter than 5s heartbeat!) then exits 0 cleanly.
	raceScript := "#!/bin/sh\nset -eu\necho \"race-start\"\nsleep 1.5\necho \"race-done\"\n"
	// Case 3 script: records PID then sleeps 120 while Agent gets disconnected.
	offlineScript := fmt.Sprintf("#!/bin/sh\nset -eu\nsleep 120 &\nCHILD=$!\necho \"$CHILD\" > %q\nwait \"$CHILD\"\n", pidFile3)

	// ---- Case 1: sleep 120 stopped -> unconfirmed first -> process disappears within 10s -> cancelled ----
	rel1 := writeManifestFixture(t, h.KitRoot, "b20/case1-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b20-sleep",
		"name":          "B20 停止运行中脚本测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app.conf", "service_name": "sleep-svc", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "sleep-svc", "app": "b20-sleep", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 180},
		},
		"scripts": []map[string]any{
			{"name": "b20-sleep-inst", "service": "sleep-svc", "action": "install", "type": "shell", "path": "/sleep.sh", "sha256": sha256Hex(sleepScript)},
		},
	}, map[string]string{"/app.conf": art, "/sleep.sh": sleepScript})
	var v1 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel1}, http.StatusCreated, &v1)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b20-sleep",
		"versionId": v1.ID,
		"bindings":  []map[string]any{{"serviceName": "sleep-svc", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)

	var p1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B20 停止睡眠脚本", "product": "b20-sleep", "scenario": "deploy", "targetVersionId": v1.ID,
	}, http.StatusCreated, &p1)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v1.ID}, http.StatusCreated, nil)
	var started1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started1)

	// Advance kernel until the script step is actually dispatched and running on Agent (PID file appears).
	go func() {
		for range 40 {
			_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
			if _, err := os.Stat(pidFile1); err == nil {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
	sleepPID := waitFileInt(t, pidFile1, 15*time.Second)
	if !processAlive(sleepPID) {
		t.Fatalf("Case 1: expected sleep child PID %d alive before cancel", sleepPID)
	}
	t.Cleanup(func() { _ = syscall.Kill(sleepPID, syscall.SIGKILL) })

	// Issue kernel CancelRun while sleep 120 is running!
	cancelStart := time.Now()
	canceledRun, err := execSvc.CancelRun(ctx, h.EnvID, started1.ExecutionRunID, execution.ResolutionInput{
		Rationale: "B20 实测停止运行中脚本",
		ActorID:   "admin",
	})
	if err != nil {
		t.Fatalf("Case 1: CancelRun failed: %v", err)
	}
	// Dispatched target MUST first become unconfirmed ("已请求停止，等待节点确认"), NOT immediately cancelled!
	var sleepTarget *execution.Target
	for si := range canceledRun.Steps {
		if canceledRun.Steps[si].ExecutorType == "script" {
			sleepTarget = &canceledRun.Steps[si].Targets[0]
		}
	}
	if sleepTarget == nil {
		t.Fatalf("Case 1: script step target not found in run %+v", canceledRun)
	}
	if sleepTarget.Status != execution.StatusUnconfirmed || !strings.Contains(sleepTarget.ErrorMessage, "已请求停止，等待节点确认") {
		t.Fatalf("Case 1: dispatched target must first be unconfirmed with '已请求停止，等待节点确认', got status=%q msg=%q", sleepTarget.Status, sleepTarget.ErrorMessage)
	}

	// Within 10s: OS process disappears AND kernel run transitions to cancelled!
	deadline1 := cancelStart.Add(10 * time.Second)
	var settled1 execution.Run
	for time.Now().Before(deadline1) {
		_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
		r, gerr := execSvc.GetRun(ctx, h.EnvID, started1.ExecutionRunID)
		if gerr == nil {
			settled1 = r
			if r.Status == execution.StatusCancelled && !processAlive(sleepPID) {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if processAlive(sleepPID) {
		t.Fatalf("Case 1: expected sleep process PID %d to be terminated within 10s of CancelRun (elapsed %s)", sleepPID, time.Since(cancelStart))
	}
	if settled1.Status != execution.StatusCancelled {
		t.Fatalf("Case 1: expected run status cancelled after Agent receipt, got %q (steps=%+v)", settled1.Status, settled1.Steps)
	}

	// ---- Case 2: Script finishes cleanly BEFORE next 5s heartbeat -> writes back succeeded & updates live inventory ----
	rel2 := writeManifestFixture(t, h.KitRoot, "b20/case2-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b20-race",
		"name":          "B20 完成竞态测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a2", "type": "package", "name": "app.conf", "service_name": "race-svc", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "race-svc", "app": "b20-race", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 60},
		},
		"scripts": []map[string]any{
			{"name": "b20-race-inst", "service": "race-svc", "action": "install", "type": "shell", "path": "/race.sh", "sha256": sha256Hex(raceScript)},
		},
	}, map[string]string{"/app.conf": art, "/race.sh": raceScript})
	var v2 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel2}, http.StatusCreated, &v2)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b20-race",
		"versionId": v2.ID,
		"bindings":  []map[string]any{{"serviceName": "race-svc", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)

	var p2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B20 竞态完成", "product": "b20-race", "scenario": "deploy", "targetVersionId": v2.ID,
	}, http.StatusCreated, &p2)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p2.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v2.ID}, http.StatusCreated, nil)
	var started2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p2.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started2)

	// Wait until script step has been claimed by Agent (ops_basic_targets status='running'), then cancel immediately
	// while the 1.5s script is still running (so it finishes cleanly BEFORE the 5s cancel heartbeat!).
	envTarget, err := h.Server.OpenEnvironment(ctx, h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	claimedRace := false
	for range 80 {
		_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
		r, gerr := execSvc.GetRun(ctx, h.EnvID, started2.ExecutionRunID)
		if gerr == nil {
			for _, st := range r.Steps {
				if st.ExecutorType == "script" && len(st.Targets) > 0 && st.Targets[0].ExternalRef != "" {
					parts := strings.SplitN(st.Targets[0].ExternalRef, ":", 3)
					if len(parts) == 3 {
						var btStatus string
						if envTarget.DB.QueryRowContext(ctx, `SELECT status FROM ops_basic_targets WHERE id=$1`, parts[2]).Scan(&btStatus) == nil && btStatus == "running" {
							claimedRace = true
						}
					}
				}
			}
		}
		if claimedRace {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !claimedRace {
		t.Fatal("Case 2: timed out waiting for Agent to claim race-svc script")
	}
	if _, err := execSvc.CancelRun(ctx, h.EnvID, started2.ExecutionRunID, execution.ResolutionInput{Rationale: "B20 竞态停止", ActorID: "admin"}); err != nil {
		t.Fatalf("Case 2: CancelRun failed: %v", err)
	}
	var settled2 execution.Run
	deadline2 := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline2) {
		_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
		r, gerr := execSvc.GetRun(ctx, h.EnvID, started2.ExecutionRunID)
		if gerr == nil {
			settled2 = r
			if execution.IsTerminalStatus(r.Status) {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	if settled2.Status != execution.StatusSucceeded {
		raw, _ := json.Marshal(settled2.Steps)
		t.Fatalf("Case 2: script finished before cancel heartbeat must write back succeeded, got %q (steps=%s)", settled2.Status, string(raw))
	}
	var invResp struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b20-race", nil, http.StatusOK, &invResp)
	if len(invResp.Items) != 1 || invResp.Items[0].ServiceName != "race-svc" || invResp.Items[0].Version != "1.0.0" {
		t.Fatalf("Case 2: expected live inventory updated for race-svc@1.0.0 per B08, got %+v", invResp.Items)
	}

	// ---- Case 3: Agent disconnected before stop -> target stays unconfirmed ----
	rel3 := writeManifestFixture(t, h.KitRoot, "b20/case3-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b20-offline",
		"name":          "B20 断网待核对测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a3", "type": "package", "name": "app.conf", "service_name": "off-svc", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "off-svc", "app": "b20-offline", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a3"}, "defaultReplicas": 1, "deployTimeoutSeconds": 180},
		},
		"scripts": []map[string]any{
			{"name": "b20-off-inst", "service": "off-svc", "action": "install", "type": "shell", "path": "/off.sh", "sha256": sha256Hex(offlineScript)},
		},
	}, map[string]string{"/app.conf": art, "/off.sh": offlineScript})
	var v3 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel3}, http.StatusCreated, &v3)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b20-offline",
		"versionId": v3.ID,
		"bindings":  []map[string]any{{"serviceName": "off-svc", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)

	var p3 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B20 断网停止", "product": "b20-offline", "scenario": "deploy", "targetVersionId": v3.ID,
	}, http.StatusCreated, &p3)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p3.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v3.ID}, http.StatusCreated, nil)
	var started3 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p3.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started3)

	go func() {
		for range 40 {
			_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
			if _, err := os.Stat(pidFile3); err == nil {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
	offPID := waitFileInt(t, pidFile3, 15*time.Second)
	t.Cleanup(func() { _ = syscall.Kill(offPID, syscall.SIGKILL) })

	// Disconnect Agent process before cancelling!
	h.StopAgent(h.Agents[0])

	if _, err := execSvc.CancelRun(ctx, h.EnvID, started3.ExecutionRunID, execution.ResolutionInput{Rationale: "B20 断网后停止", ActorID: "admin"}); err != nil {
		t.Fatalf("Case 3: CancelRun failed: %v", err)
	}
	// Advance several times -> MUST remain unconfirmed because offline Agent cannot send receipt!
	for range 5 {
		_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
		time.Sleep(250 * time.Millisecond)
	}
	got3, err := execSvc.GetRun(ctx, h.EnvID, started3.ExecutionRunID)
	if err != nil {
		t.Fatal(err)
	}
	if got3.Status != execution.StatusUnconfirmed {
		t.Fatalf("Case 3: offline Agent target must stay unconfirmed, got run status %q", got3.Status)
	}
	for _, st := range got3.Steps {
		if st.ExecutorType == "script" && st.Targets[0].Status != execution.StatusUnconfirmed {
			t.Fatalf("Case 3: script target must stay unconfirmed when Agent is offline, got %q", st.Targets[0].Status)
		}
	}
}

type disconnectTCPProxy struct {
	ln       net.Listener
	upstream string
	mu       sync.Mutex
	cut      bool
	closed   bool
	conns    map[net.Conn]struct{}
	seen     atomic.Int64
}

func newDisconnectTCPProxy(t *testing.T, upstream string) *disconnectTCPProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen disconnect proxy: %v", err)
	}
	p := &disconnectTCPProxy{
		ln:       ln,
		upstream: upstream,
		conns:    map[net.Conn]struct{}{},
	}
	go p.serve()
	t.Cleanup(func() { p.Close() })
	return p
}

func (p *disconnectTCPProxy) URL() string { return "http://" + p.ln.Addr().String() }

func (p *disconnectTCPProxy) Seen() int64 { return p.seen.Load() }

func (p *disconnectTCPProxy) SetCut(cut bool) {
	p.mu.Lock()
	p.cut = cut
	var active []net.Conn
	if cut {
		for c := range p.conns {
			active = append(active, c)
		}
		p.conns = map[net.Conn]struct{}{}
	}
	p.mu.Unlock()
	for _, c := range active {
		_ = c.Close()
	}
}

func (p *disconnectTCPProxy) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.cut = true
	var active []net.Conn
	for c := range p.conns {
		active = append(active, c)
	}
	p.conns = map[net.Conn]struct{}{}
	p.mu.Unlock()
	_ = p.ln.Close()
	for _, c := range active {
		_ = c.Close()
	}
}

func (p *disconnectTCPProxy) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cut || p.closed {
		return false
	}
	p.conns[c] = struct{}{}
	return true
}

func (p *disconnectTCPProxy) untrack(c net.Conn) {
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

func (p *disconnectTCPProxy) serve() {
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		if !p.track(client) {
			_ = client.Close()
			continue
		}
		go func(c net.Conn) {
			defer func() {
				p.untrack(c)
				_ = c.Close()
			}()
			up, err := net.DialTimeout("tcp", p.upstream, 3*time.Second)
			if err != nil {
				return
			}
			if !p.track(up) {
				_ = up.Close()
				return
			}
			defer func() {
				p.untrack(up)
				_ = up.Close()
			}()
			p.seen.Add(1)
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(up, c); done <- struct{}{} }()
			go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
			<-done
		}(client)
	}
}

type proxyLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *proxyLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *proxyLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// proxiedAgentEnv isolates the real hiops-agent subprocess from parent E2E/test
// HIOPS_* variables (matching sampleproduct.ClusterHarness.StartAgent) so strict
// conf.Load env validation in hiops-agent does not reject HIOPS_E2E_* flags.
func proxiedAgentEnv(getenv func(string) string) []string {
	return []string{
		"PATH=" + getenv("PATH"),
		"HOME=" + getenv("HOME"),
	}
}

func TestB22ProxiedAgentEnvIsolatesE2EVariables(t *testing.T) {
	t.Setenv("HIOPS_E2E_SCENARIOS", "1")
	t.Setenv("HIOPS_E2E_LARGE_ARTIFACT", "1")

	rawEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"HIOPS_E2E_SCENARIOS=1",
		"HIOPS_E2E_LARGE_ARTIFACT=1",
	}
	if _, _, err := conf.Load("", rawEnv); err == nil || !strings.Contains(err.Error(), "存在无法识别的配置环境变量") {
		t.Fatalf("expected strict conf.Load to reject inherited HIOPS_E2E_* env vars, got err=%v", err)
	}

	isolated := proxiedAgentEnv(os.Getenv)
	for _, entry := range isolated {
		if strings.HasPrefix(entry, "HIOPS_") {
			t.Fatalf("proxiedAgentEnv leaked HIOPS_* variable: %q", entry)
		}
	}
	if _, _, err := conf.Load("", isolated); err != nil {
		t.Fatalf("expected conf.Load to succeed with proxiedAgentEnv, got err=%v", err)
	}
}

// TestB22RealAgentNetworkDisconnectReconcileAndSameRunRecoverPostgres verifies real-Agent
// socket-level network partition and recovery on a delivery project (P5-22 B19/B20/B22):
//  1. Live script running on real hiops-agent loses TCP connectivity before /actions/stop;
//  2. Staying partitioned past the 5s cancel heartbeat keeps the process alive and target unconfirmed;
//  3. /actions/retry returns 409 and offline /actions/reconcile keeps the item unconfirmed
//     (never falsely succeeded);
//  4. Restoring TCP lets the live hiops-agent receive cancel, terminate the OS process, and post its receipt;
//  5. Reconcile converges unconfirmed -> cancelled with zero false inventory, then /actions/retry reuses
//     the exact original executionRunId and completes all services into live inventory.
func TestB22RealAgentNetworkDisconnectReconcileAndSameRunRecoverPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	ma := h.Agents[0]
	nodeName := ma.Name
	execSvc := h.Server.ExecutionService()

	proxy := newDisconnectTCPProxy(t, h.HTTP.Listener.Addr().String())
	h.StopAgent(ma)
	var proxyStderr proxyLogBuffer
	proxyCmd := exec.Command(h.AgentBinary,
		"-server", proxy.URL(),
		"-node", ma.NodeID,
		"-token-file", ma.TokenFile,
		"-root", ma.RootDir,
		"-exchange-root", ma.ExchangeDir,
		"-exchange-prefix", "/opt/hiops/files",
		"-allow-http",
		"-poll", "100ms",
	)
	proxyCmd.Env = proxiedAgentEnv(os.Getenv)
	proxyCmd.Stderr = &proxyStderr
	if err := proxyCmd.Start(); err != nil {
		t.Fatalf("start proxied hiops-agent: %v", err)
	}
	t.Cleanup(func() {
		if proxyCmd.Process != nil {
			_ = proxyCmd.Process.Signal(syscall.SIGTERM)
			done := make(chan struct{})
			go func() { _ = proxyCmd.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = proxyCmd.Process.Kill()
				<-done
			}
		}
	})
	deadlineConn := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadlineConn) && proxy.Seen() == 0 {
		time.Sleep(100 * time.Millisecond)
	}
	if proxy.Seen() == 0 {
		t.Fatalf("proxied hiops-agent did not connect through TCP proxy (stderr=%q)", strings.TrimSpace(proxyStderr.String()))
	}
	h.WaitAgentsOnline(15 * time.Second)

	tmpDir := t.TempDir()
	pidFile := filepath.Join(tmpDir, "b22.pid")
	okFlag := filepath.Join(tmpDir, "b22.ok")
	countFile := filepath.Join(tmpDir, "b22.count")
	art := "b22-art\n"
	scriptA := fmt.Sprintf("#!/bin/sh\nset -eu\necho run >> %q\nif [ -f %q ]; then\n  echo \"b22-a-ok\"\n  exit 0\nfi\nsleep 120 &\nCHILD=$!\necho \"$CHILD\" > %q\nwait \"$CHILD\"\n", countFile, okFlag, pidFile)
	scriptB := "#!/bin/sh\nset -eu\necho \"b22-b-ok\"\n"

	rel := writeManifestFixture(t, h.KitRoot, "b22/disconnect-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b22-net",
		"name":          "B22 断网核对与恢复测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "a.conf", "service_name": "net-a", "version": "1.0.0", "path": "/a.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
			{"id": "a2", "type": "package", "name": "b.conf", "service_name": "net-b", "version": "1.0.0", "path": "/b.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "net-a", "app": "b22-net", "tier": "M1", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 180},
			{"name": "net-b", "app": "b22-net", "tier": "M2", "deployMode": "release", "dependsOn": []string{"net-a"}, "artifactRefs": []string{"a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 180},
		},
		"scripts": []map[string]any{
			{"name": "b22-a-inst", "service": "net-a", "action": "install", "type": "shell", "path": "/a.sh", "sha256": sha256Hex(scriptA)},
			{"name": "b22-b-inst", "service": "net-b", "action": "install", "type": "shell", "path": "/b.sh", "sha256": sha256Hex(scriptB)},
		},
	}, map[string]string{"/a.conf": art, "/b.conf": art, "/a.sh": scriptA, "/b.sh": scriptB})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b22-net",
		"versionId": ver.ID,
		"bindings": []map[string]any{
			{"serviceName": "net-a", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "net-b", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B22 断网核对恢复工程", "product": "b22-net", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)

	var started workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started)
	origRunID := started.ExecutionRunID

	go func() {
		for range 60 {
			_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
			if _, err := os.Stat(pidFile); err == nil {
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
	}()
	sleepPID := waitFileInt(t, pidFile, 15*time.Second)
	t.Cleanup(func() { _ = syscall.Kill(sleepPID, syscall.SIGKILL) })
	if !processAlive(sleepPID) {
		t.Fatalf("expected net-a child PID %d alive before TCP cut", sleepPID)
	}

	// 1. Sever TCP network while script is in-flight, then request stop.
	proxy.SetCut(true)
	var stopped workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/stop", map[string]any{
		"reason": "断网状态下请求停止",
	}, http.StatusOK, &stopped)

	findItem := func(items []workflow.PlanItem, svc string) workflow.PlanItem {
		for _, it := range items {
			if it.ServiceName == svc {
				return it
			}
		}
		t.Fatalf("service %q not found in plan items", svc)
		return workflow.PlanItem{}
	}
	itemA := findItem(stopped.PlanItems, "net-a")
	if itemA.ExecutionStatus != execution.StatusUnconfirmed {
		t.Fatalf("expected net-a unconfirmed after stop during partition, got %q", itemA.ExecutionStatus)
	}

	// 2. Stay partitioned past 5s Agent cancel heartbeat: process stays alive & target stays unconfirmed.
	time.Sleep(6200 * time.Millisecond)
	_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
	if !processAlive(sleepPID) {
		t.Fatalf("expected net-a child PID %d still alive while partitioned", sleepPID)
	}
	var stillOffline workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID, nil, http.StatusOK, &stillOffline)
	if findItem(stillOffline.PlanItems, "net-a").ExecutionStatus != execution.StatusUnconfirmed || stillOffline.Summary.UnconfirmedItems != 1 {
		t.Fatalf("expected net-a to stay unconfirmed during partition, got %+v", stillOffline.Summary)
	}

	// 3. Guards during partition: retry -> 409; offline reconcile -> HTTP 200 and MUST stay unconfirmed (B22).
	r409 := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/retry", map[string]any{}, nil)
	r409Body, _ := io.ReadAll(r409.Body)
	_ = r409.Body.Close()
	if r409.StatusCode != http.StatusConflict || !strings.Contains(string(r409Body), "net-a") {
		t.Fatalf("expected 409 listing unconfirmed net-a on retry, got %d: %s", r409.StatusCode, string(r409Body))
	}
	var offlineRec workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/reconcile", map[string]any{
		"planItemId": itemA.ID,
		"reason":     "断网期间尝试核对",
	}, http.StatusOK, &offlineRec)
	if findItem(offlineRec.PlanItems, "net-a").ExecutionStatus != execution.StatusUnconfirmed || offlineRec.Summary.UnconfirmedItems != 1 {
		t.Fatalf("offline reconcile must keep net-a unconfirmed, got status=%q summary=%+v",
			findItem(offlineRec.PlanItems, "net-a").ExecutionStatus, offlineRec.Summary)
	}

	// 4. Restore TCP network -> live hiops-agent kills sleep child & posts cancel receipt -> reconcile/sync converges to cancelled.
	proxy.SetCut(false)
	restoreDeadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(restoreDeadline) {
		_, _ = execSvc.AdvanceWithBurst(ctx, h.EnvID)
		if !processAlive(sleepPID) {
			var cur workflow.Project
			h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID, nil, http.StatusOK, &cur)
			if findItem(cur.PlanItems, "net-a").ExecutionStatus == execution.StatusCancelled && cur.Summary.UnconfirmedItems == 0 {
				break
			}
			h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/reconcile", map[string]any{
				"planItemId": itemA.ID,
				"reason":     "复网后核对取消回执",
			}, http.StatusOK, &cur)
			if findItem(cur.PlanItems, "net-a").ExecutionStatus == execution.StatusCancelled && cur.Summary.UnconfirmedItems == 0 {
				break
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	if processAlive(sleepPID) {
		t.Fatalf("expected net-a child PID %d terminated within 15s after network restore", sleepPID)
	}
	var afterReconcile workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID, nil, http.StatusOK, &afterReconcile)
	if findItem(afterReconcile.PlanItems, "net-a").ExecutionStatus != execution.StatusCancelled || afterReconcile.Summary.UnconfirmedItems != 0 {
		t.Fatalf("expected net-a cancelled and 0 unconfirmed after network restore, got status=%q summary=%+v",
			findItem(afterReconcile.PlanItems, "net-a").ExecutionStatus, afterReconcile.Summary)
	}
	var invBeforeRetry struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b22-net", nil, http.StatusOK, &invBeforeRetry)
	if len(invBeforeRetry.Items) != 0 {
		t.Fatalf("expected 0 inventory before retry, got %+v", invBeforeRetry.Items)
	}

	// 5. Clear fault & retry -> MUST reuse exact original ExecutionRunID and complete all services.
	if err := os.WriteFile(okFlag, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	var retried workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/retry", map[string]any{}, http.StatusAccepted, &retried)
	if retried.ExecutionRunID != origRunID {
		t.Fatalf("expected retry to reuse original executionRunId %q, got %q", origRunID, retried.ExecutionRunID)
	}
	settled := waitProjectSettled(t, h, proj.ID, 30*time.Second)
	if settled.Status != workflow.StatusPendingAcceptance || settled.ExecutionRunID != origRunID {
		raw, _ := json.Marshal(settled.PlanItems)
		t.Fatalf("expected pending_acceptance on reused run %q, got status=%q run=%q items=%s",
			origRunID, settled.Status, settled.ExecutionRunID, string(raw))
	}
	if len(findItem(settled.PlanItems, "net-a").Attempts) < 2 {
		t.Fatalf("expected >=2 attempts recorded for net-a, got %+v", findItem(settled.PlanItems, "net-a").Attempts)
	}
	var invAfter struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b22-net", nil, http.StatusOK, &invAfter)
	if len(invAfter.Items) != 2 {
		t.Fatalf("expected 2 live inventory items (net-a, net-b) after recovery retry, got %+v", invAfter.Items)
	}
	rawCount, _ := os.ReadFile(countFile)
	if runs := len(strings.Split(strings.TrimSpace(string(rawCount)), "\n")); runs != 2 {
		t.Fatalf("expected exactly 2 executions of net-a (1 partitioned + 1 recovered retry), got %d", runs)
	}
}

type dispatchPauseExecutor struct {
	execution.StepExecutor
	mu      sync.Mutex
	armed   bool
	onAfter func(res execution.DispatchResult, err error)
	release <-chan struct{}
}

func (d *dispatchPauseExecutor) Arm(onAfter func(execution.DispatchResult, error), release <-chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.armed = true
	d.onAfter = onAfter
	d.release = release
}

func (d *dispatchPauseExecutor) Dispatch(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	res, err := d.StepExecutor.Dispatch(ctx, req)
	d.mu.Lock()
	armed := d.armed
	onAfter := d.onAfter
	release := d.release
	if armed {
		d.armed = false
		d.onAfter = nil
		d.release = nil
	}
	d.mu.Unlock()
	if armed {
		if onAfter != nil {
			onAfter(res, err)
		}
		if release != nil {
			<-release
		}
	}
	return res, err
}

// TestB20CancelDuringDispatchRealDeliveryAgentPostgres verifies the real delivery stop chain
// (StopExecution -> CancelRun -> AdvanceRun -> dispatchKernelHostScript/cancelKernelBasicTarget/queryKernelBasicTarget)
// with a real hiops-agent when StopExecution lands mid-dispatch before external_ref is persisted:
//  1. Late external_ref: StopExecution marks target unconfirmed (not cancelled), retains exec_target_locks,
//     and blocks retry with HTTP 409; once Phase 3 commits external_ref and sends late Cancel, the real Agent
//     kills the running sleep process group, ReconcileTarget transitions target/run to cancelled and releases
//     the lock, and RetryFailed (HTTP 202) reuses the original run to finish deployment.
//  2. Late completion: when the real Agent already finished the script before Phase 3 returns external_ref,
//     StopExecution keeps unconfirmed + lock until ReconcileTarget observes the true succeeded receipt,
//     updates delivery_live_inventory (B08), and releases the lock.
func TestB20CancelDuringDispatchRealDeliveryAgentPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	execSvc := h.Server.ExecutionService()

	realScript, ok := execSvc.Registry.Get("script")
	if !ok {
		t.Fatal("real script StepExecutor not registered")
	}
	pausedScript := &dispatchPauseExecutor{StepExecutor: realScript}
	execSvc.Registry.MustRegister(pausedScript)
	t.Cleanup(func() { execSvc.Registry.MustRegister(realScript) })

	envTarget, err := h.Server.OpenEnvironment(ctx, h.EnvID)
	if err != nil {
		t.Fatalf("open env db: %v", err)
	}

	lockCount := func(runID string) int {
		var n int
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id=$1`, runID).Scan(&n); err != nil {
			t.Fatalf("count locks: %v", err)
		}
		return n
	}
	scriptTargetState := func(runID string) (status, ref, errMsg string) {
		if err := h.DB.QueryRowContext(ctx, `SELECT t.status, t.external_ref, t.error_message
 FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id
 WHERE t.run_id=$1 AND s.executor_type='script' LIMIT 1`, runID).Scan(&status, &ref, &errMsg); err != nil {
			t.Fatalf("query script target: %v", err)
		}
		return
	}
	advanceUntilArtifactDone := func(runID string) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			r, gerr := execSvc.GetRun(ctx, h.EnvID, runID)
			if gerr != nil {
				t.Fatalf("GetRun: %v", gerr)
			}
			artDone := true
			for _, st := range r.Steps {
				if st.ExecutorType != "script" && !execution.IsSuccessLikeStatus(st.Status) {
					artDone = false
					break
				}
			}
			if artDone {
				return
			}
			if _, aerr := execSvc.AdvanceRun(ctx, runID); aerr != nil {
				t.Fatalf("AdvanceRun (artifact): %v", aerr)
			}
			time.Sleep(150 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for artifact staging before script dispatch on run %s", runID)
	}

	tmpDir := t.TempDir()
	art := "b20-mid-art\n"

	// ---- Case A: Real delivery StopExecution mid-dispatch of sleep 120 -> late external_ref -> real Agent killed -> Reconcile -> Retry ----
	pidFileA := filepath.Join(tmpDir, "mid-sleep.pid")
	okFlagA := filepath.Join(tmpDir, "mid-sleep.ok")
	sleepOrOkScript := fmt.Sprintf("#!/bin/sh\nset -eu\nif [ -f %q ]; then\n  echo \"retry-ok\"\n  exit 0\nfi\nsleep 120 &\nCHILD=$!\necho \"$CHILD\" > %q\nwait \"$CHILD\"\n", okFlagA, pidFileA)

	relA := writeManifestFixture(t, h.KitRoot, "b20-mid/case-a-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b20-mid-sleep",
		"name":          "B20 下发中停止实测",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app.conf", "service_name": "mid-sleep-svc", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "mid-sleep-svc", "app": "b20-mid-sleep", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 180},
		},
		"scripts": []map[string]any{
			{"name": "b20-mid-sleep-inst", "service": "mid-sleep-svc", "action": "install", "type": "shell", "path": "/sleep.sh", "sha256": sha256Hex(sleepOrOkScript)},
		},
	}, map[string]string{"/app.conf": art, "/sleep.sh": sleepOrOkScript})
	var vA version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relA}, http.StatusCreated, &vA)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b20-mid-sleep",
		"versionId": vA.ID,
		"bindings":  []map[string]any{{"serviceName": "mid-sleep-svc", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)

	var pA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B20 下发中停止", "product": "b20-mid-sleep", "scenario": "deploy", "targetVersionId": vA.ID,
	}, http.StatusCreated, &pA)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pA.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vA.ID}, http.StatusCreated, nil)
	var startedA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pA.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &startedA)
	runA := startedA.ExecutionRunID

	advanceUntilArtifactDone(runA)

	extRefChA := make(chan string, 1)
	releaseA := make(chan struct{})
	var closeAOnce sync.Once
	closeA := func() { closeAOnce.Do(func() { close(releaseA) }) }
	t.Cleanup(closeA)
	pausedScript.Arm(func(res execution.DispatchResult, derr error) {
		if derr != nil {
			extRefChA <- "ERR:" + derr.Error()
			return
		}
		extRefChA <- res.ExternalRef
	}, releaseA)

	advDoneA := make(chan error, 1)
	go func() {
		_, aerr := execSvc.AdvanceRun(ctx, runA)
		advDoneA <- aerr
	}()

	var extRefA string
	select {
	case extRefA = <-extRefChA:
	case <-time.After(15 * time.Second):
		t.Fatal("Case A: timed out waiting for real script Dispatch to commit node target")
	}
	if !strings.HasPrefix(extRefA, "basic:") {
		t.Fatalf("Case A: expected basic externalRef, got %q", extRefA)
	}
	pidA := waitFileInt(t, pidFileA, 15*time.Second)
	if !processAlive(pidA) {
		t.Fatalf("Case A: expected real agent child sleep PID %d alive before stop", pidA)
	}
	t.Cleanup(func() { _ = syscall.Kill(pidA, syscall.SIGKILL) })

	// Issue real delivery StopExecution while Phase 2 has NOT returned external_ref to Phase 3!
	stopStartA := time.Now()
	var stoppedA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pA.ID+"/actions/stop", map[string]any{"reason": "下发中停止实测"}, http.StatusOK, &stoppedA)

	stA, refA, msgA := scriptTargetState(runA)
	if stA != execution.StatusUnconfirmed || refA != "" {
		t.Fatalf("Case A: mid-dispatch StopExecution must mark target unconfirmed with empty ref (not cancelled), got status=%q ref=%q msg=%q", stA, refA, msgA)
	}
	if lockCount(runA) != 1 {
		t.Fatalf("Case A: exec_target_locks must remain held mid-dispatch, got %d", lockCount(runA))
	}
	findPlanItem := func(items []workflow.PlanItem, svc string) *workflow.PlanItem {
		for i := range items {
			if items[i].ServiceName == svc {
				return &items[i]
			}
		}
		return nil
	}
	if gotItem := findPlanItem(stoppedA.PlanItems, "mid-sleep-svc"); gotItem == nil || gotItem.ExecutionStatus != execution.StatusUnconfirmed {
		t.Fatalf("Case A: expected delivery plan item unconfirmed mid-dispatch, got %+v", gotItem)
	}
	// Retry MUST be blocked with 409 while unconfirmed!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pA.ID+"/actions/retry", map[string]any{}, http.StatusConflict, nil)

	// Unblock Phase 3 -> late external_ref persisted, lock kept, and real cancelKernelBasicTarget invoked!
	closeA()
	if aerr := <-advDoneA; aerr != nil {
		t.Fatalf("Case A: AdvanceRun failed: %v", aerr)
	}
	stA, refA, _ = scriptTargetState(runA)
	if stA != execution.StatusUnconfirmed || refA != extRefA {
		t.Fatalf("Case A: after Phase 3 expected unconfirmed with externalRef=%q, got status=%q ref=%q", extRefA, stA, refA)
	}
	if lockCount(runA) != 1 {
		t.Fatalf("Case A: lock must stay held awaiting node stop confirmation, got %d", lockCount(runA))
	}
	partsA := strings.SplitN(extRefA, ":", 3)
	var cancelReqAt *time.Time
	if err := envTarget.DB.QueryRowContext(ctx, `SELECT cancel_requested_at FROM ops_basic_targets WHERE id=$1`, partsA[2]).Scan(&cancelReqAt); err != nil {
		t.Fatalf("Case A: query ops_basic_targets cancel_requested_at: %v", err)
	}
	if cancelReqAt == nil {
		t.Fatal("Case A: late Cancel did not set ops_basic_targets.cancel_requested_at")
	}

	// Wait <= 10s for real hiops-agent to terminate sleep 120 and report canceled receipt.
	deadlineA := stopStartA.Add(12 * time.Second)
	for time.Now().Before(deadlineA) {
		var btStatus string
		if envTarget.DB.QueryRowContext(ctx, `SELECT status FROM ops_basic_targets WHERE id=$1`, partsA[2]).Scan(&btStatus) == nil && btStatus == "canceled" && !processAlive(pidA) {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if processAlive(pidA) {
		t.Fatalf("Case A: sleep process PID %d still alive after late Cancel", pidA)
	}

	// ReconcileTarget observes canceled receipt -> target/run cancelled and lock released!
	reconciledA, err := execSvc.ReconcileTarget(ctx, h.EnvID, runA, execution.ResolutionInput{Rationale: "核对下发中停止回执", ActorID: "admin"})
	if err != nil {
		t.Fatalf("Case A: ReconcileTarget failed: %v", err)
	}
	if reconciledA.Status != execution.StatusCancelled {
		t.Fatalf("Case A: expected run cancelled after ReconcileTarget, got %q", reconciledA.Status)
	}
	if lockCount(runA) != 0 {
		t.Fatalf("Case A: expected lock released after node confirmed stop, got %d", lockCount(runA))
	}

	// RetryFailed MUST now succeed (202), reuse original run ID, and finish cleanly.
	if err := os.WriteFile(okFlagA, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	var retriedA workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pA.ID+"/actions/retry", map[string]any{}, http.StatusAccepted, &retriedA)
	if retriedA.ExecutionRunID != runA {
		t.Fatalf("Case A: retry should reuse original run %q, got %q", runA, retriedA.ExecutionRunID)
	}
	settledA := waitProjectSettled(t, h, pA.ID, 25*time.Second)
	if settledA.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("Case A: expected pending_acceptance after retry, got %q", settledA.Status)
	}
	if lockCount(runA) != 0 {
		t.Fatalf("Case A: lock leaked after retry completion: %d", lockCount(runA))
	}

	// ---- Case B: Real delivery StopExecution mid-dispatch while real Agent already finished -> late completion writes back succeeded + B08 inventory + releases lock ----
	fastScript := "#!/bin/sh\nset -eu\necho \"mid-dispatch-already-done\"\n"
	relB := writeManifestFixture(t, h.KitRoot, "b20-mid/case-b-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b20-mid-done",
		"name":          "B20 下发中完工实测",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a2", "type": "package", "name": "app.conf", "service_name": "mid-done-svc", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "mid-done-svc", "app": "b20-mid-done", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 60},
		},
		"scripts": []map[string]any{
			{"name": "b20-mid-done-inst", "service": "mid-done-svc", "action": "install", "type": "shell", "path": "/done.sh", "sha256": sha256Hex(fastScript)},
		},
	}, map[string]string{"/app.conf": art, "/done.sh": fastScript})
	var vB version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relB}, http.StatusCreated, &vB)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b20-mid-done",
		"versionId": vB.ID,
		"bindings":  []map[string]any{{"serviceName": "mid-done-svc", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)

	var pB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B20 下发中已完工", "product": "b20-mid-done", "scenario": "deploy", "targetVersionId": vB.ID,
	}, http.StatusCreated, &pB)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pB.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vB.ID}, http.StatusCreated, nil)
	var startedB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pB.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &startedB)
	runB := startedB.ExecutionRunID

	advanceUntilArtifactDone(runB)

	extRefChB := make(chan string, 1)
	releaseB := make(chan struct{})
	var closeBOnce sync.Once
	closeB := func() { closeBOnce.Do(func() { close(releaseB) }) }
	t.Cleanup(closeB)
	pausedScript.Arm(func(res execution.DispatchResult, derr error) {
		if derr != nil {
			extRefChB <- "ERR:" + derr.Error()
			return
		}
		extRefChB <- res.ExternalRef
	}, releaseB)

	advDoneB := make(chan error, 1)
	go func() {
		_, berr := execSvc.AdvanceRun(ctx, runB)
		advDoneB <- berr
	}()

	var extRefB string
	select {
	case extRefB = <-extRefChB:
	case <-time.After(15 * time.Second):
		t.Fatal("Case B: timed out waiting for real script Dispatch")
	}
	partsB := strings.SplitN(extRefB, ":", 3)
	// Wait until real hiops-agent finishes the fast script BEFORE StopExecution runs.
	doneOnNode := false
	for range 80 {
		var btStatus string
		if envTarget.DB.QueryRowContext(ctx, `SELECT status FROM ops_basic_targets WHERE id=$1`, partsB[2]).Scan(&btStatus) == nil && btStatus == "success" {
			doneOnNode = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !doneOnNode {
		t.Fatal("Case B: timed out waiting for real Agent to finish fast script")
	}

	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pB.ID+"/actions/stop", map[string]any{"reason": "已完工竞态停止"}, http.StatusOK, nil)
	if stB, refB, _ := scriptTargetState(runB); stB != execution.StatusUnconfirmed || refB != "" {
		t.Fatalf("Case B: expected unconfirmed mid-dispatch before Phase 3, got status=%q ref=%q", stB, refB)
	}
	if lockCount(runB) != 1 {
		t.Fatalf("Case B: expected lock held mid-dispatch, got %d", lockCount(runB))
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pB.ID+"/actions/retry", map[string]any{}, http.StatusConflict, nil)

	closeB()
	if berr := <-advDoneB; berr != nil {
		t.Fatalf("Case B: AdvanceRun failed: %v", berr)
	}
	if stB, refB, _ := scriptTargetState(runB); stB != execution.StatusUnconfirmed || refB != extRefB {
		t.Fatalf("Case B: after Phase 3 expected unconfirmed + ref=%q, got status=%q ref=%q", extRefB, stB, refB)
	}

	reconciledB, err := execSvc.ReconcileTarget(ctx, h.EnvID, runB, execution.ResolutionInput{Rationale: "核对已完工真实回执", ActorID: "admin"})
	if err != nil {
		t.Fatalf("Case B: ReconcileTarget failed: %v", err)
	}
	if reconciledB.Status != execution.StatusSucceeded {
		t.Fatalf("Case B: expected actual succeeded writeback, got %q", reconciledB.Status)
	}
	if lockCount(runB) != 0 {
		t.Fatalf("Case B: expected lock released after succeeded writeback, got %d", lockCount(runB))
	}
	var invB struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b20-mid-done", nil, http.StatusOK, &invB)
	if len(invB.Items) != 1 || invB.Items[0].ServiceName != "mid-done-svc" || invB.Items[0].Version != "1.0.0" {
		t.Fatalf("Case B: expected B08 live inventory updated for mid-done-svc@1.0.0, got %+v", invB.Items)
	}
}

// TestB20SyncSQLToolCommittedOnMidDispatchStopPostgres verifies that when a synchronous sqlTool
// migration has already committed in PostgreSQL during Phase 2 and delivery StopExecution lands
// before Phase 3 returns, the kernel preserves the true succeeded status, output_json, and B08
// live inventory update, and releases exec_target_locks (never overwriting committed SQL to cancelled).
func TestB20SyncSQLToolCommittedOnMidDispatchStopPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	jdbcURL, pgUser, pgPass, pgSchema := h.PGTargetSchema()
	execSvc := h.Server.ExecutionService()

	realSQL, ok := execSvc.Registry.Get("sqlTool")
	if !ok {
		t.Fatal("real sqlTool StepExecutor not registered")
	}
	pausedSQL := &dispatchPauseExecutor{StepExecutor: realSQL}
	execSvc.Registry.MustRegister(pausedSQL)
	t.Cleanup(func() { execSvc.Registry.MustRegister(realSQL) })

	sqlScript := "CREATE TABLE IF NOT EXISTS b20_mid_sql_ok (id int PRIMARY KEY, note text NOT NULL);\nINSERT INTO b20_mid_sql_ok(id, note) VALUES (42, 'committed-before-stop') ON CONFLICT DO NOTHING;\n"
	rel := writeManifestFixture(t, h.KitRoot, "b20-sql/1.0.0", map[string]any{
		"formatVersion": 2,
		"connections":   sqlFixtureConnections(),
		"product":       "b20-sql-sync",
		"name":          "B20 同步 SQL 提交竞态测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a-sql", "type": "sql", "name": "init.sql", "service_name": "db-sync-svc", "version": "1.0.0", "path": "/init.sql", "checksum_sha256": sha256Hex(sqlScript), "size": len(sqlScript)},
		},
		"services": []map[string]any{
			{"name": "db-sync-svc", "app": "b20-sql-sync", "tier": "M1", "deployMode": "template", "artifactRefs": []string{"a-sql"}, "connection": "test", "sqlFile": "/init.sql", "sqlVersion": "b20-sql-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{},
	}, map[string]string{"/init.sql": sqlScript})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b20-sql-sync",
		"versionId": ver.ID,
		"bindings":  []map[string]any{},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "B20 同步 SQL 竞态", "product": "b20-sql-sync", "scenario": "deploy", "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)
	var started workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started)
	runID := started.ExecutionRunID

	committed := make(chan execution.DispatchResult, 1)
	release := make(chan struct{})
	var closeOnce sync.Once
	closeRel := func() { closeOnce.Do(func() { close(release) }) }
	t.Cleanup(closeRel)
	pausedSQL.Arm(func(res execution.DispatchResult, derr error) {
		if derr != nil {
			committed <- execution.DispatchResult{Status: "ERR:" + derr.Error()}
			return
		}
		committed <- res
	}, release)

	advDone := make(chan error, 1)
	go func() {
		_, aerr := execSvc.AdvanceRun(ctx, runID)
		advDone <- aerr
	}()

	var res execution.DispatchResult
	select {
	case res = <-committed:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for real sqlTool Dispatch to commit")
	}
	if !res.Done || res.Status != execution.StatusSucceeded {
		t.Fatalf("expected committed sqlTool DispatchResult succeeded, got %+v", res)
	}

	// Confirm the SQL row is ALREADY committed in the target PostgreSQL schema before StopExecution runs!
	var note string
	if err := h.DB.QueryRowContext(ctx, `SELECT note FROM "`+pgSchema+`".b20_mid_sql_ok WHERE id=42`).Scan(&note); err != nil || note != "committed-before-stop" {
		t.Fatalf("expected committed SQL row in %s, got note=%q err=%v", pgSchema, note, err)
	}

	// StopExecution lands AFTER sqlTool committed in target DB but BEFORE Phase 3 writes back!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/stop", map[string]any{"reason": "SQL 提交后停止"}, http.StatusOK, nil)
	var midStatus string
	if err := h.DB.QueryRowContext(ctx, `SELECT t.status FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id WHERE t.run_id=$1 AND s.executor_type='sqlTool' LIMIT 1`, runID).Scan(&midStatus); err != nil {
		t.Fatal(err)
	}
	if midStatus != execution.StatusUnconfirmed {
		t.Fatalf("expected sqlTool target unconfirmed mid-dispatch before Phase 3, got %q", midStatus)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/retry", map[string]any{}, http.StatusConflict, nil)

	// Unblock Phase 3 -> MUST preserve true succeeded status, output_json, B08 inventory, and release lock!
	closeRel()
	if err := <-advDone; err != nil {
		t.Fatalf("AdvanceRun failed: %v", err)
	}
	var tgtStatus, tgtOut string
	if err := h.DB.QueryRowContext(ctx, `SELECT t.status, t.output_json::text
 FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id
 WHERE t.run_id=$1 AND s.executor_type='sqlTool' LIMIT 1`, runID).Scan(&tgtStatus, &tgtOut); err != nil {
		t.Fatalf("query sqlTool target: %v", err)
	}
	if tgtStatus != execution.StatusSucceeded {
		t.Fatalf("committed sqlTool must preserve true succeeded status (not cancelled), got %q", tgtStatus)
	}
	if !strings.Contains(tgtOut, "b20-sql-1.0.0") || !strings.Contains(tgtOut, `"rowsAffected"`) {
		t.Fatalf("committed sqlTool output_json lost: %s", tgtOut)
	}
	var afterLocks int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id=$1`, runID).Scan(&afterLocks); err != nil {
		t.Fatal(err)
	}
	if afterLocks != 0 {
		t.Fatalf("expected target lock released after sqlTool succeeded writeback, got %d", afterLocks)
	}
	var gotProj workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID, nil, http.StatusOK, &gotProj)
	var sqlItem *workflow.PlanItem
	for i := range gotProj.PlanItems {
		if gotProj.PlanItems[i].ServiceName == "db-sync-svc" {
			sqlItem = &gotProj.PlanItems[i]
			break
		}
	}
	if sqlItem == nil || sqlItem.ExecutionStatus != execution.StatusSucceeded {
		t.Fatalf("expected delivery plan item db-sync-svc succeeded, got %+v", sqlItem)
	}
	var inv struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b20-sql-sync", nil, http.StatusOK, &inv)
	if len(inv.Items) != 1 || inv.Items[0].ServiceName != "db-sync-svc" || inv.Items[0].Version != "1.0.0" {
		t.Fatalf("expected B08 live inventory updated for committed sqlTool db-sync-svc@1.0.0, got %+v", inv.Items)
	}
}
