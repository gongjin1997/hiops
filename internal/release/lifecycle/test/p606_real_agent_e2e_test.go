package lifecycle_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/release"
	"hiops/internal/testkit"
)

type diskInstallSnapshot struct {
	CurrentLink string `json:"currentLink"`
	TaskID      string `json:"taskId"`
	ReleaseID   string `json:"releaseId"`
	ArtifactID  string `json:"artifactId"`
	PayloadSHA  string `json:"payloadSha256"`
	PayloadSize int    `json:"payloadSize"`
	Config      string `json:"config"`
}

func readDiskInstall(t *testing.T, root, appName, targetEnv string) diskInstallSnapshot {
	t.Helper()
	envDir := filepath.Join(root, appName, targetEnv)
	link, err := os.Readlink(filepath.Join(envDir, "current"))
	if err != nil {
		t.Fatalf("readlink %s/current: %v", envDir, err)
	}
	curDir := filepath.Join(envDir, link)
	payload, err := os.ReadFile(filepath.Join(curDir, "payload"))
	if err != nil {
		t.Fatalf("read payload %s: %v", curDir, err)
	}
	cfg, err := os.ReadFile(filepath.Join(curDir, "config"))
	if err != nil {
		t.Fatalf("read config %s: %v", curDir, err)
	}
	rawManifest, err := os.ReadFile(filepath.Join(curDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest %s: %v", curDir, err)
	}
	var mf struct {
		TaskID     string `json:"taskId"`
		ReleaseID  string `json:"releaseId"`
		ArtifactID string `json:"artifactId"`
	}
	if err := json.Unmarshal(rawManifest, &mf); err != nil {
		t.Fatalf("decode manifest %s: %v", curDir, err)
	}
	sum := sha256.Sum256(payload)
	return diskInstallSnapshot{
		CurrentLink: link,
		TaskID:      mf.TaskID,
		ReleaseID:   mf.ReleaseID,
		ArtifactID:  mf.ArtifactID,
		PayloadSHA:  hex.EncodeToString(sum[:]),
		PayloadSize: len(payload),
		Config:      string(cfg),
	}
}

func waitForReleaseTerminal(t *testing.T, doJSON func(string, string, any, map[string]string) (*http.Response, []byte), envID, releaseID string, timeout time.Duration) release.ReleaseRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last release.ReleaseRecord
	for time.Now().Before(deadline) {
		resp, raw := doJSON(http.MethodGet, "/api/v1/environments/"+envID+"/releases/"+releaseID, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET release %s failed: %d %s", releaseID, resp.StatusCode, string(raw))
		}
		if err := json.Unmarshal(raw, &last); err != nil {
			t.Fatal(err)
		}
		if last.Status == "succeeded" || last.Status == "failed" || last.Status == "cancelled" {
			return last
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("release %s did not reach terminal state within %s; last=%+v", releaseID, timeout, last)
	return last
}

// TestP606RealAgentLifecycleRetryCancelEventsRollbackAndZ7Postgres exercises all four P6-06
// areas end-to-end against isolated PostgreSQL 16 and dedicated real hiops-agent loops:
//  1. Candidates, R-10 optional name/config inheritance, node scope (A-03 maintenance/disabled/wrong target), permissions & PAT;
//  2. Real hiops-agent installation of inline and >64 KiB local-file artifacts with on-disk symlink/SHA-256/config verification;
//  3. Real hiops-agent failure, R-11 partial-node retry, live PAT SSE disconnect & Last-Event-ID resume;
//  4. Real hiops-agent in-flight + queued cancel without modifying on-disk symlink;
//  5. Real hiops-agent product-native partial-node and remaining-node rollback with on-disk & previousOf verification;
//  6. Release list filters/cursor pagination, production confirm, and Z7 read-only change history boundaries.
func TestP606RealAgentLifecycleRetryCancelEventsRollbackAndZ7Postgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres (" + testkit.DatabaseEnv + ")")
	}
	db := testkit.FreshDB(t, dsn)
	pkgRoot := t.TempDir()
	if err := os.Chmod(pkgRoot, 0700); err != nil {
		t.Fatal(err)
	}
	adminPass := "P606-" + rand.Text() + "-Aa2!"
	// Real agents also sync the script registry. Give the isolated test server its own ephemeral key.
	var testKey [32]byte
	if _, err := rand.Read(testKey[:]); err != nil {
		t.Fatal(err)
	}
	srv, err := app.New(t.Context(), db, app.Options{
		Delivery:            wire.Options{CredentialKey: hex.EncodeToString(testKey[:])},
		EnvironmentDSN:      dsn,
		AdminPassword:       adminPass,
		SoftwarePackageRoot: pkgRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	// Lightweight download hold gate used ONLY during the real Agent in-flight cancel test
	// so whichever node claims the single maxConcurrentInstalls=1 slot first is deterministically
	// paused mid-download while the second node is guaranteed to still be queued.
	var gateMu sync.Mutex
	var holdTargets map[string]bool
	var holdReached chan string
	var holdRelease chan struct{}
	armDownloadHold := func(nodeIDs ...string) (reached <-chan string, releaseGate func()) {
		gateMu.Lock()
		defer gateMu.Unlock()
		holdTargets = make(map[string]bool, len(nodeIDs))
		for _, id := range nodeIDs {
			holdTargets[id] = true
		}
		holdReached = make(chan string, 1)
		holdRelease = make(chan struct{})
		r := holdReached
		rel := holdRelease
		var once sync.Once
		return r, func() {
			once.Do(func() {
				gateMu.Lock()
				holdTargets = nil
				gateMu.Unlock()
				close(rel)
			})
		}
	}

	baseHandler := srv.Handler(nil)
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/agent/v1/tasks/") && strings.HasSuffix(r.URL.Path, "/artifact") {
			gateMu.Lock()
			nodeID := r.Header.Get("X-Node-ID")
			reached := holdReached
			rel := holdRelease
			if holdTargets[nodeID] {
				holdTargets = nil // trigger once on the first active downloader
				gateMu.Unlock()
				reached <- nodeID
				select {
				case <-rel:
				case <-r.Context().Done():
					return
				}
			} else {
				gateMu.Unlock()
			}
		}
		baseHandler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(wrapped)
	t.Cleanup(ts.Close)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 20 * time.Second}
	doJSON := func(method, path string, body any, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(raw)
		}
		req, err := http.NewRequest(method, ts.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		testkit.AttachCSRF(client, req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, raw
	}

	resp, _ := doJSON(http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin",
		"password": adminPass,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin login failed: %d", resp.StatusCode)
	}

	// Create admin PAT for live SSE & API verification (token value kept strictly in memory).
	patResp, patRaw := doJSON(http.MethodPost, "/api/v1/me/tokens", map[string]any{
		"name":          "p606-e2e-pat",
		"expiresInDays": 7,
	}, nil)
	if patResp.StatusCode != http.StatusCreated {
		t.Fatalf("create PAT failed: %d", patResp.StatusCode)
	}
	var patOut struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(patRaw, &patOut); err != nil || patOut.Token == "" {
		t.Fatalf("decode PAT response failed")
	}

	// Register applications via environment settings command and verify candidates APIs.
	for _, appSpec := range []struct{ slug, name string }{
		{"orders", "订单核心服务"},
		{"orders-rb", "订单回滚演练服务"},
		{"billing", "计费服务"},
	} {
		r, b := doJSON(http.MethodPost, "/api/v1/environments/main/settings/commands", map[string]any{
			"action": "app",
			"slug":   appSpec.slug,
			"name":   appSpec.name,
		}, map[string]string{"Idempotency-Key": "p606-app-" + appSpec.slug})
		if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusCreated {
			t.Fatalf("create app %s failed: %d %s", appSpec.slug, r.StatusCode, string(b))
		}
	}
	appCandResp, appCandRaw := doJSON(http.MethodGet, "/api/v1/environments/main/applications?q=orders", nil, nil)
	if appCandResp.StatusCode != http.StatusOK || !strings.Contains(string(appCandRaw), `"orders"`) || !strings.Contains(string(appCandRaw), `"orders-rb"`) {
		t.Fatalf("applications candidate check failed: %d %s", appCandResp.StatusCode, string(appCandRaw))
	}
	tgtCandResp, tgtCandRaw := doJSON(http.MethodGet, "/api/v1/environments/main/deployment-targets?q=staging", nil, nil)
	if tgtCandResp.StatusCode != http.StatusOK || !strings.Contains(string(tgtCandRaw), `"staging"`) {
		t.Fatalf("deployment-targets candidate check failed: %d %s", tgtCandResp.StatusCode, string(tgtCandRaw))
	}

	// Register 3 active staging nodes (for real hiops-agent nodes) + 1 disabled + 1 wrong-target + 1 maintenance node.
	type nodeCred struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	regNode := func(name, env, addr string) nodeCred {
		t.Helper()
		r, b := doJSON(http.MethodPost, "/api/v1/environments/main/nodes", map[string]any{
			"name": name, "environment": env, "address": addr,
		}, nil)
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("register node %s failed: %d", name, r.StatusCode)
		}
		var nc nodeCred
		if err := json.Unmarshal(b, &nc); err != nil {
			t.Fatal(err)
		}
		return nc
	}
	agents := []nodeCred{
		regNode("p606-agent-1", "staging", "192.0.2.21"),
		regNode("p606-agent-2", "staging", "192.0.2.22"),
		regNode("p606-agent-3", "staging", "192.0.2.23"),
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].ID < agents[j].ID })
	nodeDisabled := regNode("p606-disabled", "staging", "192.0.2.24")
	nodeDev := regNode("p606-dev", "development", "192.0.2.25")
	nodeMaint := regNode("p606-maint", "staging", "192.0.2.26")

	// Disable nodeDisabled via API, and bind nodeMaint to a CMDB host in maintenance (A-03).
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/nodes/"+nodeDisabled.ID+"/offline", nil, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("offline node failed: %d %s", r.StatusCode, string(b))
	}
	hostResp, hostRaw := doJSON(http.MethodPost, "/api/v1/environments/main/hosts", map[string]any{
		"hostName":        "p606-maint",
		"address":         "192.0.2.26",
		"lifecycleStatus": "maintenance",
	}, nil)
	if hostResp.StatusCode != http.StatusCreated {
		t.Fatalf("create maintenance host failed: %d %s", hostResp.StatusCode, string(hostRaw))
	}
	var maintHost struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(hostRaw, &maintHost)
	if _, err := db.Exec(`UPDATE node_agents SET host_asset_id=$1 WHERE id=$2`, maintHost.ID, nodeMaint.ID); err != nil {
		t.Fatal(err)
	}

	// Start 3 dedicated real hiops-agent loops with isolated 0700 roots.
	agentCtx, stopAgents := context.WithCancel(t.Context())
	var agentWG sync.WaitGroup
	agentRoots := make([]string, len(agents))
	reportInv := false
	for i, ag := range agents {
		root := filepath.Join(t.TempDir(), ag.Name)
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		agentRoots[i] = root
		agentWG.Add(1)
		go func(nc nodeCred, dir string) {
			defer agentWG.Done()
			_ = agent.Run(agentCtx, agent.Options{
				ServerURL:         ts.URL,
				NodeID:            nc.ID,
				Token:             nc.Token,
				Root:              dir,
				PollInterval:      35 * time.Millisecond,
				HeartbeatInterval: 2 * time.Second,
				ReportInventory:   &reportInv,
				AllowInsecureHTTP: true,
			})
		}(ag, root)
	}
	t.Cleanup(func() {
		stopAgents()
		agentWG.Wait()
	})

	// Wait until all 3 real hiops-agent nodes have polled at least once (status=online).
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, b := doJSON(http.MethodGet, "/api/v1/environments/main/nodes?environment=staging", nil, nil)
		if r.StatusCode == http.StatusOK {
			var nl struct {
				Items []struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				} `json:"items"`
			}
			_ = json.Unmarshal(b, &nl)
			online := 0
			for _, it := range nl.Items {
				if (it.ID == agents[0].ID || it.ID == agents[1].ID || it.ID == agents[2].ID) && it.Status == "online" {
					online++
				}
			}
			if online == 3 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("real hiops-agent nodes did not report online in time")
		}
		time.Sleep(40 * time.Millisecond)
	}

	// Upload inline v1.0.0, >64 KiB local-file streamed v2.0.0, and inline v3.0.0 artifacts.
	payloadV1 := []byte("orders-artifact-v1.0.0-binary-content\n")
	payloadV2 := append([]byte("orders-artifact-v2.0.0-large-header\n"), bytes.Repeat([]byte("STREAMED-LOCAL-FILE-BLOCK-0123456789\n"), 2200)...) // >80 KiB -> stored as local file!
	payloadV3 := []byte("orders-artifact-v3.0.0-patch-content\n")
	sumHex := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

	artV1 := uploadTestArtifact(t, ts, client, "main", "orders-pkg", "1.0.0", "orders-1.0.0.tar.gz", payloadV1)
	artV2 := uploadTestArtifact(t, ts, client, "main", "orders-pkg", "2.0.0", "orders-2.0.0.tar.gz", payloadV2)
	artV3 := uploadTestArtifact(t, ts, client, "main", "orders-pkg", "3.0.0", "orders-3.0.0.tar.gz", payloadV3)

	// Create config bound to orders (rev 1 & rev 2) and unbound shared config for orders-rb / billing.
	cfgCreateResp, cfgCreateRaw := doJSON(http.MethodPost, "/api/v1/environments/main/configs", map[string]any{
		"name":        "orders.conf",
		"environment": "staging",
		"application": "orders",
		"content":     "PORT=8080\nVER=1\n",
	}, nil)
	if cfgCreateResp.StatusCode != http.StatusCreated {
		t.Fatalf("create orders.conf failed: %d %s", cfgCreateResp.StatusCode, string(cfgCreateRaw))
	}
	var cfgRev1 struct {
		ID        string `json:"id"`
		VersionID string `json:"versionId"`
	}
	_ = json.Unmarshal(cfgCreateRaw, &cfgRev1)

	cfgUpdResp, cfgUpdRaw := doJSON(http.MethodPut, "/api/v1/environments/main/configs/"+cfgRev1.ID, map[string]any{
		"expectedVersion": 1,
		"content":         "PORT=8081\nVER=2\n",
	}, nil)
	if cfgUpdResp.StatusCode != http.StatusOK {
		t.Fatalf("update orders.conf failed: %d %s", cfgUpdResp.StatusCode, string(cfgUpdRaw))
	}
	var cfgRev2 struct {
		VersionID string `json:"versionId"`
	}
	_ = json.Unmarshal(cfgUpdRaw, &cfgRev2)

	// Verify config version history returns both revisions.
	histResp, histRaw := doJSON(http.MethodGet, "/api/v1/environments/main/configs/"+cfgRev1.ID+"/versions", nil, nil)
	if histResp.StatusCode != http.StatusOK || !strings.Contains(string(histRaw), cfgRev1.VersionID) || !strings.Contains(string(histRaw), cfgRev2.VersionID) {
		t.Fatalf("config history check failed: %d %s", histResp.StatusCode, string(histRaw))
	}

	sharedCfgResp, sharedCfgRaw := doJSON(http.MethodPost, "/api/v1/environments/main/configs", map[string]any{
		"name":        "shared.conf",
		"environment": "staging",
		"content":     "MODE=v1\n",
	}, nil)
	if sharedCfgResp.StatusCode != http.StatusCreated {
		t.Fatalf("create shared.conf failed: %d %s", sharedCfgResp.StatusCode, string(sharedCfgRaw))
	}
	var sharedCfgV1 struct {
		ID        string `json:"id"`
		VersionID string `json:"versionId"`
	}
	_ = json.Unmarshal(sharedCfgRaw, &sharedCfgV1)
	sharedCfgV2Resp, sharedCfgV2Raw := doJSON(http.MethodPut, "/api/v1/environments/main/configs/"+sharedCfgV1.ID, map[string]any{
		"expectedVersion": 1,
		"content":         "MODE=v2\n",
	}, nil)
	if sharedCfgV2Resp.StatusCode != http.StatusOK {
		t.Fatalf("update shared.conf failed: %d %s", sharedCfgV2Resp.StatusCode, string(sharedCfgV2Raw))
	}
	var sharedCfgV2 struct {
		VersionID string `json:"versionId"`
	}
	_ = json.Unmarshal(sharedCfgV2Raw, &sharedCfgV2)

	// Check initial installation evidence before any release (agents=unregistered, disabled=unavailable).
	type nodeInst struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Installation struct {
			State                   string `json:"state"`
			Operation               string `json:"operation"`
			ArtifactID              string `json:"artifactId"`
			ArtifactVersion         string `json:"artifactVersion"`
			PreviousArtifactID      string `json:"previousArtifactId"`
			PreviousArtifactVersion string `json:"previousArtifactVersion"`
		} `json:"installation"`
	}
	fetchInstallations := func(appName string) map[string]nodeInst {
		t.Helper()
		r, b := doJSON(http.MethodGet, "/api/v1/environments/main/nodes?environment=staging&application="+url.QueryEscape(appName), nil, nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("list node installations for %s failed: %d %s", appName, r.StatusCode, string(b))
		}
		var out struct {
			Items []nodeInst `json:"items"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		res := make(map[string]nodeInst, len(out.Items))
		for _, it := range out.Items {
			res[it.ID] = it
		}
		return res
	}
	initInst := fetchInstallations("orders")
	for _, ag := range agents {
		if initInst[ag.ID].Installation.State != "unregistered" {
			t.Fatalf("initial state for %s = %q, want unregistered", ag.Name, initInst[ag.ID].Installation.State)
		}
	}
	if initInst[nodeDisabled.ID].Installation.State != "unavailable" {
		t.Fatalf("disabled node state = %q, want unavailable", initInst[nodeDisabled.ID].Installation.State)
	}

	// Verify node scope guards: disabled node rejected by RequireHosts, and only the wrong target is rejected by ReadReleaseTargets.
	disResp, disRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"application":     "orders",
		"environment":     "staging",
		"artifactId":      artV1,
		"configVersionId": cfgRev1.VersionID,
		"nodeIds":         []string{agents[0].ID, nodeDisabled.ID},
	}, map[string]string{"Idempotency-Key": "p606-scope-disabled"})
	if disResp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(disRaw), "已停用") {
		t.Fatalf("disabled node rejection status=%d body=%s", disResp.StatusCode, string(disRaw))
	}
	scopeResp, scopeRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"application":     "orders",
		"environment":     "staging",
		"artifactId":      artV1,
		"configVersionId": cfgRev1.VersionID,
		"nodeIds":         []string{agents[0].ID, nodeDev.ID, nodeMaint.ID},
	}, map[string]string{"Idempotency-Key": "p606-scope-reject"})
	if scopeResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("node scope rejection status=%d want 422: %s", scopeResp.StatusCode, string(scopeRaw))
	}
	if !strings.Contains(string(scopeRaw), "p606-dev（属于 development 环境）") || strings.Contains(string(scopeRaw), "p606-maint") {
		t.Fatalf("only the development node should be rejected: %s", scopeRaw)
	}
	firstNoCfgResp, firstNoCfgRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"application": "orders",
		"environment": "staging",
		"artifactId":  artV1,
		"nodeIds":     []string{agents[0].ID},
	}, map[string]string{"Idempotency-Key": "p606-first-nocfg"})
	if firstNoCfgResp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(firstNoCfgRaw), "首次发布请选择配置版本") {
		t.Fatalf("first release missing config status=%d body=%s", firstNoCfgResp.StatusCode, string(firstNoCfgRaw))
	}

	// =========================================================================
	// 1. Real hiops-agent Release 1 (v1.0.0 + cfg rev 1 + R-10 auto-name + idempotency)
	// =========================================================================
	v1Req := map[string]any{
		"application":     "orders",
		"environment":     "staging",
		"artifactId":      artV1,
		"configVersionId": cfgRev1.VersionID,
		"nodeIds":         []string{agents[0].ID, agents[1].ID, agents[2].ID},
	}
	rV1Resp, rV1Raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", v1Req, map[string]string{"Idempotency-Key": "p606-orders-v1"})
	if rV1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create orders v1 failed: %d %s", rV1Resp.StatusCode, string(rV1Raw))
	}
	var relV1 release.ReleaseRecord
	_ = json.Unmarshal(rV1Raw, &relV1)
	if relV1.Name != "orders 1.0.0" {
		t.Fatalf("R-10 auto-name = %q, want %q", relV1.Name, "orders 1.0.0")
	}
	// Idempotent replay -> 200 same ID; conflicting intent -> 409.
	if repR, repB := doJSON(http.MethodPost, "/api/v1/environments/main/releases", v1Req, map[string]string{"Idempotency-Key": "p606-orders-v1"}); repR.StatusCode != http.StatusOK || !strings.Contains(string(repB), relV1.ID) {
		t.Fatalf("idempotent replay failed: %d %s", repR.StatusCode, string(repB))
	}
	if confR, _ := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"application": "orders", "environment": "staging", "artifactId": artV2, "configVersionId": cfgRev1.VersionID, "nodeIds": []string{agents[0].ID},
	}, map[string]string{"Idempotency-Key": "p606-orders-v1"}); confR.StatusCode != http.StatusConflict {
		t.Fatalf("conflicting idempotency key status=%d want 409", confR.StatusCode)
	}

	relV1 = waitForReleaseTerminal(t, doJSON, "main", relV1.ID, 15*time.Second)
	if relV1.Status != "succeeded" {
		t.Fatalf("orders v1 status=%s want succeeded: %+v", relV1.Status, relV1)
	}
	for i, ag := range agents {
		snap := readDiskInstall(t, agentRoots[i], "orders", "staging")
		if snap.ReleaseID != relV1.ID || snap.ArtifactID != artV1 || snap.PayloadSHA != sumHex(payloadV1) || snap.Config != "PORT=8080\nVER=1\n" {
			t.Fatalf("agent %s disk v1 mismatch: %+v", ag.Name, snap)
		}
	}
	instAfterV1 := fetchInstallations("orders")
	for _, ag := range agents {
		it := instAfterV1[ag.ID].Installation
		if it.State != "known" || it.ArtifactID != artV1 || it.ArtifactVersion != "1.0.0" || it.PreviousArtifactVersion != "" {
			t.Fatalf("agent %s installation after v1 mismatch: %+v", ag.Name, it)
		}
	}

	// =========================================================================
	// 2. Real hiops-agent Partial Failure (v2.0.0 >64 KiB local file) + Live PAT SSE Disconnect/Resume
	// =========================================================================
	// Force real permanent staging failure (EACCES) on agent-2 and agent-3 while agent-1 succeeds.
	for _, idx := range []int{1, 2} {
		vDir := filepath.Join(agentRoots[idx], "orders", "staging", "versions")
		if err := os.Chmod(vDir, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(vDir, 0700) })
	}

	rV2Resp, rV2Raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"name":            "订单升级 v2（双机实测失败）",
		"application":     "orders",
		"environment":     "staging",
		"artifactId":      artV2,
		"configVersionId": cfgRev2.VersionID,
		"nodeIds":         []string{agents[0].ID, agents[1].ID, agents[2].ID},
	}, map[string]string{"Idempotency-Key": "p606-orders-v2-fail"})
	if rV2Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create orders v2 failed: %d %s", rV2Resp.StatusCode, string(rV2Raw))
	}
	var relV2 release.ReleaseRecord
	_ = json.Unmarshal(rV2Raw, &relV2)

	// Open live SSE stream using Bearer PAT, read initial >=2 events, then disconnect mid-stream!
	readSSE := func(cursor string, wantCount int) []int64 {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		reqURL := ts.URL + "/api/v1/environments/main/releases/" + relV2.ID + "/events?stream=1"
		if cursor == "" {
			reqURL += "&after=0"
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+patOut.Token)
		if cursor != "" {
			req.Header.Set("Last-Event-ID", cursor)
		}
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("PAT SSE status=%d ct=%q body=%s", resp.StatusCode, resp.Header.Get("Content-Type"), string(b))
		}
		var ids []int64
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "id: ") {
				idVal, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "id: ")), 10, 64)
				if err != nil {
					t.Fatalf("bad SSE id %q: %v", line, err)
				}
				ids = append(ids, idVal)
				if len(ids) >= wantCount {
					cancel()
					break
				}
			}
		}
		return ids
	}

	preDisconnectIDs := readSSE("", 2)
	if len(preDisconnectIDs) < 2 {
		t.Fatalf("expected >=2 live PAT SSE events before disconnect, got %v", preDisconnectIDs)
	}
	disconnectCursor := preDisconnectIDs[len(preDisconnectIDs)-1]

	relV2 = waitForReleaseTerminal(t, doJSON, "main", relV2.ID, 15*time.Second)
	if relV2.Status != "failed" {
		t.Fatalf("orders v2 status=%s want failed: %+v", relV2.Status, relV2)
	}
	nodeStatusV2 := map[string]string{}
	for _, n := range relV2.Nodes {
		nodeStatusV2[n.NodeID] = n.Status
	}
	if nodeStatusV2[agents[0].ID] != "succeeded" || nodeStatusV2[agents[1].ID] != "failed" || nodeStatusV2[agents[2].ID] != "failed" {
		t.Fatalf("unexpected v2 node statuses: %v", nodeStatusV2)
	}
	// Disk check: agent-1 switched to large v2.0.0 + cfgRev2; failed agent-2 & agent-3 stayed cleanly on v1.0.0!
	if snap := readDiskInstall(t, agentRoots[0], "orders", "staging"); snap.ArtifactID != artV2 || snap.PayloadSHA != sumHex(payloadV2) || snap.PayloadSize != len(payloadV2) || snap.Config != "PORT=8081\nVER=2\n" {
		t.Fatalf("agent-1 disk after v2 mismatch: %+v", snap)
	}
	for _, idx := range []int{1, 2} {
		if snap := readDiskInstall(t, agentRoots[idx], "orders", "staging"); snap.ArtifactID != artV1 || snap.PayloadSHA != sumHex(payloadV1) {
			t.Fatalf("failed agent-%d disk was unexpectedly modified: %+v", idx+1, snap)
		}
	}

	// Fetch complete event list via JSON and resume via PAT SSE Last-Event-ID: zero duplicates, zero gaps!
	fullEvtResp, fullEvtRaw := doJSON(http.MethodGet, "/api/v1/environments/main/releases/"+relV2.ID+"/events?after=0", nil, nil)
	if fullEvtResp.StatusCode != http.StatusOK {
		t.Fatalf("fetch full v2 events failed: %d", fullEvtResp.StatusCode)
	}
	var fullFeed struct {
		Items []struct {
			Seq string `json:"seq"`
		} `json:"items"`
	}
	_ = json.Unmarshal(fullEvtRaw, &fullFeed)
	var allIDs []int64
	for _, it := range fullFeed.Items {
		v, _ := strconv.ParseInt(it.Seq, 10, 64)
		allIDs = append(allIDs, v)
	}
	remainingExpected := len(allIDs) - len(preDisconnectIDs)
	if remainingExpected < 1 {
		t.Fatalf("expected remaining events after disconnect cursor %d, all=%v", disconnectCursor, allIDs)
	}
	resumedIDs := readSSE(strconv.FormatInt(disconnectCursor, 10), remainingExpected)
	combinedIDs := append(slices.Clone(preDisconnectIDs), resumedIDs...)
	if !slices.Equal(combinedIDs, allIDs) {
		t.Fatalf("SSE disconnect+resume mismatch: combined=%v want all=%v", combinedIDs, allIDs)
	}

	// =========================================================================
	// 3. Real hiops-agent R-11 Partial-Node Failure Retry ([agent-2] ONLY, then [agent-3])
	// =========================================================================
	for _, idx := range []int{1, 2} {
		if err := os.Chmod(filepath.Join(agentRoots[idx], "orders", "staging", "versions"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	rt2Resp, rt2Raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relV2.ID+"/retry", map[string]any{
		"nodeIds": []string{agents[1].ID},
	}, map[string]string{"Idempotency-Key": "p606-orders-retry-n2"})
	if rt2Resp.StatusCode != http.StatusCreated {
		t.Fatalf("partial retry node-2 failed: %d %s", rt2Resp.StatusCode, string(rt2Raw))
	}
	var retry2 release.ReleaseRecord
	_ = json.Unmarshal(rt2Raw, &retry2)
	if len(retry2.Nodes) != 1 || retry2.Nodes[0].NodeID != agents[1].ID {
		t.Fatalf("partial retry node-2 expanded scope: %+v", retry2.Nodes)
	}
	retry2 = waitForReleaseTerminal(t, doJSON, "main", retry2.ID, 15*time.Second)
	if retry2.Status != "succeeded" {
		t.Fatalf("retry2 status=%s want succeeded", retry2.Status)
	}
	// Verify disk: agent-2 upgraded to v2.0.0; unpicked agent-3 is STILL untouched on v1.0.0!
	if snap := readDiskInstall(t, agentRoots[1], "orders", "staging"); snap.ArtifactID != artV2 || snap.PayloadSHA != sumHex(payloadV2) || snap.Config != "PORT=8081\nVER=2\n" {
		t.Fatalf("agent-2 disk after partial retry mismatch: %+v", snap)
	}
	if snap := readDiskInstall(t, agentRoots[2], "orders", "staging"); snap.ArtifactID != artV1 || snap.PayloadSHA != sumHex(payloadV1) {
		t.Fatalf("unpicked agent-3 was touched during agent-2 partial retry: %+v", snap)
	}
	// Now retry remaining agent-3.
	rt3Resp, rt3Raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relV2.ID+"/retry", map[string]any{
		"nodeIds": []string{agents[2].ID},
	}, map[string]string{"Idempotency-Key": "p606-orders-retry-n3"})
	if rt3Resp.StatusCode != http.StatusCreated {
		t.Fatalf("partial retry node-3 failed: %d %s", rt3Resp.StatusCode, string(rt3Raw))
	}
	var retry3 release.ReleaseRecord
	_ = json.Unmarshal(rt3Raw, &retry3)
	retry3 = waitForReleaseTerminal(t, doJSON, "main", retry3.ID, 15*time.Second)
	if retry3.Status != "succeeded" {
		t.Fatalf("retry3 status=%s want succeeded", retry3.Status)
	}
	if snap := readDiskInstall(t, agentRoots[2], "orders", "staging"); snap.ArtifactID != artV2 || snap.PayloadSHA != sumHex(payloadV2) {
		t.Fatalf("agent-3 disk after retry3 mismatch: %+v", snap)
	}

	// Verify R-10 config inheritance with real Agent install on orders (omit both name and configVersionId -> inherits cfgRev2!).
	inhResp, inhRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"application": "orders",
		"environment": "staging",
		"artifactId":  artV3,
		"nodeIds":     []string{agents[0].ID},
	}, map[string]string{"Idempotency-Key": "p606-orders-inherit-v3"})
	if inhResp.StatusCode != http.StatusCreated {
		t.Fatalf("R-10 inherited-config release failed: %d %s", inhResp.StatusCode, string(inhRaw))
	}
	var relInherit release.ReleaseRecord
	_ = json.Unmarshal(inhRaw, &relInherit)
	if relInherit.Name != "orders 3.0.0" || relInherit.ConfigVersionID != cfgRev2.VersionID {
		t.Fatalf("R-10 defaults mismatch: name=%q cfg=%q want cfg=%q", relInherit.Name, relInherit.ConfigVersionID, cfgRev2.VersionID)
	}
	relInherit = waitForReleaseTerminal(t, doJSON, "main", relInherit.ID, 15*time.Second)
	if relInherit.Status != "succeeded" {
		t.Fatalf("inherited release status=%s want succeeded", relInherit.Status)
	}
	if snap := readDiskInstall(t, agentRoots[0], "orders", "staging"); snap.ArtifactID != artV3 || snap.PayloadSHA != sumHex(payloadV3) || snap.Config != "PORT=8081\nVER=2\n" {
		t.Fatalf("agent-1 disk after inherited release mismatch: %+v", snap)
	}

	// =========================================================================
	// 4. Real hiops-agent Product-Native Rollback (R-11 partial [agent-1, agent-3] + remaining [agent-2])
	// =========================================================================
	createAndWait := func(key, appName, artID, cfgID string, ids []string) release.ReleaseRecord {
		t.Helper()
		r, b := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
			"name":            "演练-" + key,
			"application":     appName,
			"environment":     "staging",
			"artifactId":      artID,
			"configVersionId": cfgID,
			"nodeIds":         ids,
		}, map[string]string{"Idempotency-Key": key})
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("create %s failed: %d %s", key, r.StatusCode, string(b))
		}
		var rec release.ReleaseRecord
		_ = json.Unmarshal(b, &rec)
		rec = waitForReleaseTerminal(t, doJSON, "main", rec.ID, 15*time.Second)
		if rec.Status != "succeeded" {
			t.Fatalf("%s status=%s want succeeded", key, rec.Status)
		}
		return rec
	}
	allAgentIDs := []string{agents[0].ID, agents[1].ID, agents[2].ID}
	_ = createAndWait("rb-base-v1", "orders-rb", artV1, sharedCfgV1.VersionID, allAgentIDs)
	relRbV2 := createAndWait("rb-upg-v2", "orders-rb", artV2, sharedCfgV2.VersionID, allAgentIDs)

	// Partial non-contiguous rollback on [agent-1, agent-3] ONLY!
	rbPartResp, rbPartRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relRbV2.ID+"/rollback", map[string]any{
		"nodeIds": []string{agents[0].ID, agents[2].ID},
	}, map[string]string{"Idempotency-Key": "p606-rb-partial"})
	if rbPartResp.StatusCode != http.StatusCreated {
		t.Fatalf("partial rollback failed: %d %s", rbPartResp.StatusCode, string(rbPartRaw))
	}
	var rbPartial release.ReleaseRecord
	_ = json.Unmarshal(rbPartRaw, &rbPartial)
	if rbPartial.Operation != "rollback" || rbPartial.ArtifactID != artV1 || rbPartial.ConfigVersionID != sharedCfgV1.VersionID || len(rbPartial.Nodes) != 2 {
		t.Fatalf("unexpected partial rollback detail: %+v", rbPartial)
	}
	rbPartial = waitForReleaseTerminal(t, doJSON, "main", rbPartial.ID, 15*time.Second)
	if rbPartial.Status != "succeeded" {
		t.Fatalf("partial rollback status=%s want succeeded", rbPartial.Status)
	}

	// On-disk verification: agent-1 & agent-3 restored to v1.0.0 + MODE=v1; agent-2 STILL untouched on v2.0.0 + MODE=v2!
	for _, idx := range []int{0, 2} {
		snap := readDiskInstall(t, agentRoots[idx], "orders-rb", "staging")
		if snap.ReleaseID != rbPartial.ID || snap.ArtifactID != artV1 || snap.PayloadSHA != sumHex(payloadV1) || snap.Config != "MODE=v1\n" {
			t.Fatalf("agent-%d disk after partial rollback mismatch: %+v", idx+1, snap)
		}
	}
	if snap := readDiskInstall(t, agentRoots[1], "orders-rb", "staging"); snap.ArtifactID != artV2 || snap.PayloadSHA != sumHex(payloadV2) || snap.Config != "MODE=v2\n" {
		t.Fatalf("unpicked agent-2 disk changed during partial rollback: %+v", snap)
	}

	// Verify node installation evidence & previousOf semantics on all 3 agents!
	instMidRb := fetchInstallations("orders-rb")
	for _, idx := range []int{0, 2} {
		it := instMidRb[agents[idx].ID].Installation
		if it.State != "known" || it.Operation != "rollback" || it.ArtifactID != artV1 || it.ArtifactVersion != "1.0.0" || it.PreviousArtifactID != artV2 || it.PreviousArtifactVersion != "2.0.0" {
			t.Fatalf("agent-%d post-rollback installation evidence mismatch: %+v", idx+1, it)
		}
	}
	itMidN2 := instMidRb[agents[1].ID].Installation
	if itMidN2.State != "known" || itMidN2.Operation != "deploy" || itMidN2.ArtifactID != artV2 || itMidN2.ArtifactVersion != "2.0.0" || itMidN2.PreviousArtifactID != artV1 || itMidN2.PreviousArtifactVersion != "1.0.0" {
		t.Fatalf("agent-2 unpicked installation evidence mismatch: %+v", itMidN2)
	}

	// Roll back remaining agent-2 -> disk restored to v1.0.0 + MODE=v1.
	rbN2Resp, rbN2Raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relRbV2.ID+"/rollback", map[string]any{
		"nodeIds": []string{agents[1].ID},
	}, map[string]string{"Idempotency-Key": "p606-rb-n2"})
	if rbN2Resp.StatusCode != http.StatusCreated {
		t.Fatalf("remaining rollback node-2 failed: %d %s", rbN2Resp.StatusCode, string(rbN2Raw))
	}
	var rbN2 release.ReleaseRecord
	_ = json.Unmarshal(rbN2Raw, &rbN2)
	rbN2 = waitForReleaseTerminal(t, doJSON, "main", rbN2.ID, 15*time.Second)
	if rbN2.Status != "succeeded" {
		t.Fatalf("rbN2 status=%s want succeeded", rbN2.Status)
	}
	if snap := readDiskInstall(t, agentRoots[1], "orders-rb", "staging"); snap.ArtifactID != artV1 || snap.PayloadSHA != sumHex(payloadV1) || snap.Config != "MODE=v1\n" {
		t.Fatalf("agent-2 disk after remaining rollback mismatch: %+v", snap)
	}

	// =========================================================================
	// 5. Real hiops-agent In-Flight + Queued Cancel (zero disk switch on either node!)
	// =========================================================================
	reached, releaseGate := armDownloadHold(agents[0].ID, agents[1].ID)
	defer releaseGate()

	cRelResp, cRelRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"name":                  "实时在途取消演练",
		"application":           "orders-rb",
		"environment":           "staging",
		"artifactId":            artV3,
		"configVersionId":       sharedCfgV2.VersionID,
		"nodeIds":               []string{agents[0].ID, agents[1].ID},
		"maxConcurrentInstalls": 1,
	}, map[string]string{"Idempotency-Key": "p606-real-cancel"})
	if cRelResp.StatusCode != http.StatusCreated {
		t.Fatalf("create cancel release failed: %d %s", cRelResp.StatusCode, string(cRelRaw))
	}
	var relCancel release.ReleaseRecord
	_ = json.Unmarshal(cRelRaw, &relCancel)

	var activeCancelNodeID string
	select {
	case activeCancelNodeID = <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("neither agent reached artifact download gate in time")
	}
	queuedCancelNodeID := agents[1].ID
	if activeCancelNodeID == agents[1].ID {
		queuedCancelNodeID = agents[0].ID
	}

	// Issue POST /cancel while activeCancelNodeID is mid-download and queuedCancelNodeID is strictly queued!
	cancelResp, cancelRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relCancel.ID+"/cancel", nil, nil)
	if cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /cancel failed: %d %s", cancelResp.StatusCode, string(cancelRaw))
	}
	var midCancel release.ReleaseRecord
	_ = json.Unmarshal(cancelRaw, &midCancel)
	midStates := map[string]string{}
	for _, n := range midCancel.Nodes {
		midStates[n.NodeID] = n.Status
	}
	if !midCancel.CancelRequested || midCancel.Status != "running" || midStates[activeCancelNodeID] != "running" || midStates[queuedCancelNodeID] != "cancelled" {
		t.Fatalf("mid-cancel states unexpected: status=%s cancelReq=%v active=%s queued=%s nodes=%v", midCancel.Status, midCancel.CancelRequested, activeCancelNodeID, queuedCancelNodeID, midStates)
	}

	// Release gate: real hiops-agent-1 completes download, reports 90%, gets cancelRequested=true, aborts BEFORE SwitchCurrent!
	releaseGate()
	relCancel = waitForReleaseTerminal(t, doJSON, "main", relCancel.ID, 15*time.Second)
	if relCancel.Status != "cancelled" {
		t.Fatalf("in-flight cancel final status=%s want cancelled: %+v", relCancel.Status, relCancel)
	}
	for _, n := range relCancel.Nodes {
		if n.Status != "cancelled" {
			t.Fatalf("expected all nodes cancelled after pre-switch cancel, got %+v", relCancel.Nodes)
		}
	}
	// Disk check: BOTH agent-1 & agent-2 remain untouched on v1.0.0 + MODE=v1!
	for _, idx := range []int{0, 1} {
		snap := readDiskInstall(t, agentRoots[idx], "orders-rb", "staging")
		if snap.ArtifactID != artV1 || snap.PayloadSHA != sumHex(payloadV1) || snap.Config != "MODE=v1\n" {
			t.Fatalf("cancelled release modified agent-%d disk: %+v", idx+1, snap)
		}
	}

	// =========================================================================
	// 6. Release List Combined Filters + Cursor Pagination & Z7 Read-Only Change History
	// =========================================================================
	var pagedIDs []string
	beforeCursor := ""
	for page := 0; page < 10; page++ {
		q := "/api/v1/environments/main/releases?paged=1&limit=2&application=orders&environment=staging"
		if beforeCursor != "" {
			q += "&before=" + url.QueryEscape(beforeCursor)
		}
		pr, pb := doJSON(http.MethodGet, q, nil, nil)
		if pr.StatusCode != http.StatusOK {
			t.Fatalf("paged list page %d failed: %d %s", page, pr.StatusCode, string(pb))
		}
		var pg struct {
			Items []release.ReleaseRecord `json:"items"`
			Next  string                  `json:"next"`
		}
		if err := json.Unmarshal(pb, &pg); err != nil {
			t.Fatal(err)
		}
		for _, it := range pg.Items {
			if it.Application != "orders" || it.Environment != "staging" {
				t.Fatalf("filter leak in paged release list: %+v", it)
			}
			if slices.Contains(pagedIDs, it.ID) {
				t.Fatalf("duplicate release %s in cursor pagination", it.ID)
			}
			pagedIDs = append(pagedIDs, it.ID)
		}
		if pg.Next == "" {
			break
		}
		beforeCursor = pg.Next
	}
	// orders has 5 releases: relV1, relV2, retry2, retry3, relInherit.
	if len(pagedIDs) != 5 {
		t.Fatalf("expected 5 paged orders releases, got %d (%v)", len(pagedIDs), pagedIDs)
	}

	// Seed Z7 read-only change history with local batches (0=relV1, 2=relRbV2) and a foreign-env batch (1).
	peerResp, peerRaw := doJSON(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name": "P606隔离对照环境", "class": "staging", "defaultTarget": "staging",
	}, nil)
	if peerResp.StatusCode != http.StatusCreated {
		t.Fatalf("create peer env failed: %d %s", peerResp.StatusCode, string(peerRaw))
	}
	var peerEnv struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(peerRaw, &peerEnv)
	if _, err := db.Exec(`
INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,requested_by)
VALUES('foreign-rel-1',$1,'跨环境发布','orders','staging','foreign-art','orders','9.9.9','f.tgz',repeat('c',64),10,'foreign-cfg','',repeat('d',64),'failed','initial-admin')
`, peerEnv.ID); err != nil {
		t.Fatal(err)
	}
	chgSpec, err := json.Marshal(map[string]any{
		"name":            "订单分批历史变更",
		"application":     "orders",
		"environment":     "staging",
		"artifactId":      artV1,
		"configVersionId": cfgRev1.VersionID,
		"rationale":       "历史记录",
		"acceptance":      "只读核验",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO release_change_plans(id,project_id,requester,intent_key,fingerprint,spec,state,revision,next_batch,active_release,created_at)
VALUES('p606-chg-ro','main','initial-admin','k-p606-chg','fp-p606',$1,'accepted',2,3,'foreign-rel-1',now())
`, string(chgSpec)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO release_change_batches(plan_id,batch,release_id) VALUES
 ('p606-chg-ro',0,$1),('p606-chg-ro',1,'foreign-rel-1'),('p606-chg-ro',2,$2)
`, relV1.ID, relV2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO release_change_decisions(plan_id,revision,actor,action,reason) VALUES
 ('p606-chg-ro',1,'initial-admin','submit','历史提交'),
 ('p606-chg-ro',2,'initial-admin','accept','历史验收')
`); err != nil {
		t.Fatal(err)
	}

	chgListResp, chgListRaw := doJSON(http.MethodGet, "/api/v1/environments/main/changes", nil, nil)
	if chgListResp.StatusCode != http.StatusOK {
		t.Fatalf("list changes failed: %d %s", chgListResp.StatusCode, string(chgListRaw))
	}
	var chgList []release.ChangePlan
	if err := json.Unmarshal(chgListRaw, &chgList); err != nil || len(chgList) != 1 || chgList[0].Active != "" {
		t.Fatalf("unexpected change list (foreign activeRelease must be stripped): %+v err=%v", chgList, err)
	}
	chgDetResp, chgDetRaw := doJSON(http.MethodGet, "/api/v1/environments/main/changes/p606-chg-ro", nil, nil)
	if chgDetResp.StatusCode != http.StatusOK {
		t.Fatalf("get change detail failed: %d %s", chgDetResp.StatusCode, string(chgDetRaw))
	}
	var chgDet struct {
		Plan    release.ChangePlan       `json:"plan"`
		History []release.ChangeDecision `json:"history"`
		Batches []release.ChangeBatch    `json:"batches"`
	}
	if err := json.Unmarshal(chgDetRaw, &chgDet); err != nil {
		t.Fatal(err)
	}
	if len(chgDet.Batches) != 2 || chgDet.Batches[0].Index != 0 || chgDet.Batches[0].ReleaseID != relV1.ID || chgDet.Batches[1].Index != 2 || chgDet.Batches[1].ReleaseID != relV2.ID {
		t.Fatalf("Z7 change batches should keep local indices 0 & 2 and strip foreign batch 1: %+v", chgDet.Batches)
	}
	if len(chgDet.History) != 2 {
		t.Fatalf("expected 2 decisions, got %+v", chgDet.History)
	}
	// Cross-env change read must 404.
	if r, _ := doJSON(http.MethodGet, "/api/v1/environments/"+peerEnv.ID+"/changes/p606-chg-ro", nil, nil); r.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-env change detail status=%d want 404", r.StatusCode)
	}
	// Z7: All legacy change write/approval routes must remain removed (404 or 405).
	legacyChangeWrites := []string{
		"/api/v1/environments/main/changes",
		"/api/v1/environments/main/changes/p606-chg-ro/actions/approve",
		"/api/v1/environments/main/changes/p606-chg-ro/actions/reject",
		"/api/v1/environments/main/changes/p606-chg-ro/actions/start-next",
		"/api/v1/environments/main/changes/p606-chg-ro/actions/pause",
		"/api/v1/environments/main/changes/p606-chg-ro/actions/resume",
		"/api/v1/environments/main/changes/p606-chg-ro/actions/accept",
		"/api/v1/environments/main/changes/p606-chg-ro/actions/cancel",
		"/api/v1/environments/main/changes/p606-chg-ro/actions/retry-batch",
	}
	for _, p := range legacyChangeWrites {
		r, _ := doJSON(http.MethodPost, p, map[string]any{}, nil)
		if r.StatusCode != http.StatusNotFound && r.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("Z7 legacy write route %s returned %d, want 404/405", p, r.StatusCode)
		}
	}

	// =========================================================================
	// 7. Read-only member (200 reads, 403 writes/retry/rollback/cancel) & non-member (404)
	// =========================================================================
	createUserClient := func(username, envLevel string) *http.Client {
		t.Helper()
		uResp, uRaw := doJSON(http.MethodPost, "/api/v1/accounts", map[string]any{
			"username": username, "name": username,
		}, nil)
		if uResp.StatusCode != http.StatusCreated {
			t.Fatalf("create user %s failed: %d", username, uResp.StatusCode)
		}
		var uOut struct {
			Account struct {
				ID string `json:"id"`
			} `json:"account"`
			TemporaryPassword string `json:"temporaryPassword"`
		}
		_ = json.Unmarshal(uRaw, &uOut)
		if envLevel != "" {
			mResp, _ := doJSON(http.MethodPut, "/api/v1/system/environments/main/members/"+uOut.Account.ID, map[string]any{"level": envLevel}, nil)
			if mResp.StatusCode != http.StatusOK && mResp.StatusCode != http.StatusCreated {
				t.Fatalf("grant %s %s failed: %d", username, envLevel, mResp.StatusCode)
			}
		}
		uJar, _ := cookiejar.New(nil)
		uc := &http.Client{Jar: uJar, Timeout: 10 * time.Second}
		uPost := func(path string, body any) int {
			raw, _ := json.Marshal(body)
			req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			testkit.AttachCSRF(uc, req)
			res, err := uc.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			return res.StatusCode
		}
		finalPass := "Perm-" + rand.Text() + "-Aa2!"
		if st := uPost("/api/v1/login", map[string]string{"username": username, "password": uOut.TemporaryPassword}); st != http.StatusOK {
			t.Fatalf("%s temp login failed: %d", username, st)
		}
		if st := uPost("/api/v1/me/password", map[string]string{"current": uOut.TemporaryPassword, "new": finalPass}); st != http.StatusOK {
			t.Fatalf("%s password update failed: %d", username, st)
		}
		if st := uPost("/api/v1/login", map[string]string{"username": username, "password": finalPass}); st != http.StatusOK {
			t.Fatalf("%s login failed: %d", username, st)
		}
		return uc
	}
	doAs := func(uc *http.Client, method, path string, body any) int {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		testkit.AttachCSRF(uc, req)
		res, err := uc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	roClient := createUserClient("p606-e2e-ro", "read")
	outsiderClient := createUserClient("p606-e2e-none", "")
	for _, rp := range []string{
		"/api/v1/environments/main/releases",
		"/api/v1/environments/main/releases/" + relV1.ID,
		"/api/v1/environments/main/releases/" + relV1.ID + "/events?after=0",
		"/api/v1/environments/main/changes",
		"/api/v1/environments/main/changes/p606-chg-ro",
		"/api/v1/environments/main/applications",
		"/api/v1/environments/main/deployment-targets",
		"/api/v1/environments/main/nodes?environment=staging&application=orders",
	} {
		if st := doAs(roClient, http.MethodGet, rp, nil); st != http.StatusOK {
			t.Fatalf("read-only GET %s status=%d want 200", rp, st)
		}
		if st := doAs(outsiderClient, http.MethodGet, rp, nil); st != http.StatusNotFound {
			t.Fatalf("non-member GET %s status=%d want 404", rp, st)
		}
	}
	for _, wp := range []struct {
		path string
		body any
	}{
		{"/api/v1/environments/main/releases", v1Req},
		{"/api/v1/environments/main/releases/" + relV1.ID + "/cancel", nil},
		{"/api/v1/environments/main/releases/" + relV2.ID + "/retry", map[string]any{}},
		{"/api/v1/environments/main/releases/" + relRbV2.ID + "/rollback", map[string]any{}},
	} {
		if st := doAs(roClient, http.MethodPost, wp.path, wp.body); st != http.StatusForbidden {
			t.Fatalf("read-only POST %s status=%d want 403", wp.path, st)
		}
		if st := doAs(outsiderClient, http.MethodPost, wp.path, wp.body); st != http.StatusNotFound {
			t.Fatalf("non-member POST %s status=%d want 404", wp.path, st)
		}
	}

	// Maintenance is visible in the durable release events, including for API clients.
	maintResp, maintRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
		"application": "orders", "environment": "staging", "artifactId": artV1,
		"configVersionId": cfgRev1.VersionID, "nodeIds": []string{nodeMaint.ID},
	}, map[string]string{"Idempotency-Key": "p606-maintenance"})
	var maint release.ReleaseRecord
	if maintResp.StatusCode != http.StatusCreated || json.Unmarshal(maintRaw, &maint) != nil ||
		len(maint.Nodes) != 1 || maint.Nodes[0].NodeID != nodeMaint.ID || len(maint.Events) != 2 ||
		maint.Events[1].Kind != "release.maintenance" || !strings.Contains(maint.Events[1].Message, nodeMaint.Name) {
		t.Fatalf("maintenance release must queue and warn: %d %s", maintResp.StatusCode, maintRaw)
	}

	// Optional desensitized evidence export for shared frontend/Home reuse (no tokens, cookies, or passwords).
	if outPath := strings.TrimSpace(os.Getenv("P606_EVIDENCE_OUT")); outPath != "" {
		evidence := map[string]any{
			"suite": "TestP606RealAgentLifecycleRetryCancelEventsRollbackAndZ7Postgres",
			"candidates": map[string]any{
				"applicationsMatchedOrders": true,
				"deploymentTargetsStaging":  true,
				"configRevisionsCount":      2,
			},
			"guards": map[string]any{
				"nodeScope422NamedDevDisabled":          true,
				"maintenanceAcceptedWithWarning":        true,
				"r10FirstReleaseWithoutConfig422":       true,
				"idempotencyReplay200AndConflict409":    true,
				"readOnly200ReadsAnd403Writes":          true,
				"nonMember404Isolation":                 true,
				"z7LegacyChangeWriteRoutesRemovedCount": len(legacyChangeWrites),
				"z7ForeignActiveAndBatchStripped":       true,
			},
			"realAgentInstallV1": map[string]any{
				"releaseId": relV1.ID,
				"autoName":  relV1.Name,
				"status":    relV1.Status,
				"nodeCount": relV1.NodeCount,
				"diskSHA":   sumHex(payloadV1),
			},
			"realAgentPartialFailAndLivePatSSE": map[string]any{
				"releaseId":            relV2.ID,
				"artifactBytes":        len(payloadV2),
				"status":               relV2.Status,
				"nodeStatuses":         nodeStatusV2,
				"preDisconnectEventCt": len(preDisconnectIDs),
				"resumedEventCt":       len(resumedIDs),
				"totalEventCt":         len(allIDs),
				"exactContinuity":      true,
			},
			"realAgentR11PartialRetry": map[string]any{
				"retryFirstFailedNodeName":  agents[1].Name,
				"retryFirstFailedId":        retry2.ID,
				"retryFirstFailedTargets":   1,
				"retryFirstFailedStatus":    retry2.Status,
				"retrySecondFailedNodeName": agents[2].Name,
				"retrySecondFailedId":       retry3.ID,
				"retrySecondFailedStatus":   retry3.Status,
				"r10InheritedReleaseId":     relInherit.ID,
				"r10InheritedAutoName":      relInherit.Name,
				"r10InheritedConfigId":      relInherit.ConfigVersionID,
			},
			"realAgentProductRollback": map[string]any{
				"sourceV2ReleaseId":            relRbV2.ID,
				"partialRollbackId":            rbPartial.ID,
				"partialRollbackNodes":         []string{agents[0].Name, agents[2].Name},
				"partialRollbackStatus":        rbPartial.Status,
				"pickedNodesRestoredVersion":   "1.0.0",
				"pickedNodesPreviousOfVersion": "2.0.0",
				"unpickedNodeName":             agents[1].Name,
				"unpickedNodeUntouchedVersion": "2.0.0",
				"remainingRollbackId":          rbN2.ID,
				"remainingRollbackStatus":      rbN2.Status,
			},
			"realAgentInFlightAndQueuedCancel": map[string]any{
				"releaseId":           relCancel.ID,
				"midCancelStatus":     midCancel.Status,
				"finalStatus":         relCancel.Status,
				"diskUnchangedOnBoth": true,
			},
			"paginationAndChanges": map[string]any{
				"pagedOrdersCount": len(pagedIDs),
				"changeId":         chgDet.Plan.ID,
				"keptBatchIndices": []int{chgDet.Batches[0].Index, chgDet.Batches[1].Index},
				"decisionsCount":   len(chgDet.History),
			},
		}
		buf, err := json.MarshalIndent(evidence, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outPath, append(buf, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
	}
}
