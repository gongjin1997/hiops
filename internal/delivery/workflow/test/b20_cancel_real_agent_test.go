package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return !errors.Is(err, syscall.ESRCH)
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
		"bindings":  []map[string]any{{"serviceName": "sleep-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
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
		"bindings":  []map[string]any{{"serviceName": "race-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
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
		"bindings":  []map[string]any{{"serviceName": "off-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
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
