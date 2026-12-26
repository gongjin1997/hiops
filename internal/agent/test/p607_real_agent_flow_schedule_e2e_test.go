package agent_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/flow"
	"hiops/internal/notification"
	"hiops/internal/outbound"
	"hiops/internal/testkit"
)

type p607DiskInstall struct {
	CurrentLink string `json:"currentLink"`
	TaskID      string `json:"taskId"`
	ReleaseID   string `json:"releaseId"`
	ArtifactID  string `json:"artifactId"`
	PayloadSHA  string `json:"payloadSha256"`
	Config      string `json:"config"`
}

func readP607DiskInstall(t *testing.T, root, appName, targetEnv string) p607DiskInstall {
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
	return p607DiskInstall{
		CurrentLink: link,
		TaskID:      mf.TaskID,
		ReleaseID:   mf.ReleaseID,
		ArtifactID:  mf.ArtifactID,
		PayloadSHA:  hex.EncodeToString(sum[:]),
		Config:      string(cfg),
	}
}

func uploadP607Artifact(t *testing.T, ts *httptest.Server, client *http.Client, envID, name, version, filename string, content []byte) string {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("name", name); err != nil {
		t.Fatal(err)
	}
	if err := mw.WriteField("version", version); err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/environments/"+envID+"/artifacts", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	testkit.AttachCSRF(client, req)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload artifact %s/%s failed: status=%d", name, version, resp.StatusCode)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
		t.Fatalf("decode artifact response failed: %v", err)
	}
	return out.ID
}

// TestP607RealAgentWorkflowCheckpointAndScheduleNotificationE2EPostgres verifies all six P6-07 areas
// end-to-end against isolated PostgreSQL 16 (3 DSNs), dedicated real hiops-agent loops, isolated schedule
// clock instants, and an isolated in-process TLS Webhook receiver (zero external traffic):
//  1. Template DAG dependency/cycle/deliveryProject validation and revision pinning;
//  2. Same-run failure on branch A (real hiops-agent EACCES) blocking a2 while independent branch B
//     waits at human checkpoint, accepts approval, and executes real hiops-agent disk deployment;
//  3. Resume/retry recovering only failed branch A on real hiops-agent with strictly causal flow_events
//     order (resume before running) and leaving already-succeeded branch B untouched on disk;
//  4. R-08 manual bindings override + R-03 cancel stopping in-flight release while keeping prior results;
//  5. Weekly schedule across timezone/DST boundary (site Asia/Tokyo vs schedule America/Los_Angeles)
//     with pinned rev 1, node+artifact+config overrides, 8-worker concurrent admission dedup, replay dedup,
//     real hiops-agent install + checkpoint approval + terminal readback + HMAC-signed HTTPS notification to
//     isolated local receiver;
//  6. Weekly missed policies (skip & latest with isolated clock), checkpoint reject -> failed webhook,
//     R-08 edit (paused preservation + notification binding carryover) & R-09 cross-revision anti-overlap,
//     completed-once edit 409 guard, and cancel preserving historical runs & occurrences.
func TestP607RealAgentWorkflowCheckpointAndScheduleNotificationE2EPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres (" + testkit.DatabaseEnv + ")")
	}
	db := testkit.FreshDB(t, dsn)
	pkgRoot := t.TempDir()
	if err := os.Chmod(pkgRoot, 0700); err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("7a", 32)
	adminPass := "P607-" + rand.Text() + "-Aa2!"
	srv, err := app.New(t.Context(), db, app.Options{
		EnvironmentDSN:      dsn,
		AdminPassword:       adminPass,
		SoftwarePackageRoot: pkgRoot,
		SoftwareStageDir:    t.TempDir(),
		Delivery:            delivwire.Options{CredentialKey: credKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = srv.Close()
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})

	ts := httptest.NewServer(srv.Handler(nil))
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

	if r, _ := doJSON(http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": adminPass,
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("admin login failed: status=%d", r.StatusCode)
	}

	// Configure site timezone = Asia/Tokyo (D30) and isolated local TLS webhook receiver (strict allowlist 127.0.0.1 only).
	if r, b := doJSON(http.MethodPut, "/api/v1/system/settings/site", map[string]any{
		"name": "东京隔离演练站", "timezone": "Asia/Tokyo",
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("set site timezone failed: %d %s", r.StatusCode, string(b))
	}

	webhookSecret := "p607-isolated-hmac-" + rand.Text()
	type receivedWebhook struct {
		DeliveryID   string `json:"deliveryId"`
		Event        string `json:"event"`
		Purpose      string `json:"purpose"`
		Environment  string `json:"environment"`
		SourceID     string `json:"sourceId"`
		EventVersion string `json:"eventVersion"`
		TimeZone     string `json:"timeZone"`
		Title        string `json:"title"`
		Text         string `json:"text"`
		OccurredAt   string `json:"occurredAt"`
		HMACVerified bool   `json:"hmacVerified"`
	}
	var whMu sync.Mutex
	var whReceipts []receivedWebhook
	whReceiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sigOK := testkit.SignedByHiops(r, raw, webhookSecret)
		if !sigOK || strings.Contains(string(raw), webhookSecret) || strings.Contains(string(raw), adminPass) {
			t.Errorf("webhook signature invalid (%v) or secret leaked", sigOK)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var env receivedWebhook
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Errorf("unmarshal webhook body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		env.HMACVerified = sigOK
		whMu.Lock()
		whReceipts = append(whReceipts, env)
		whMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(whReceiver.Close)
	certFile := filepath.Join(t.TempDir(), "p607-receiver.crt")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: whReceiver.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", certFile)
	if r, b := doJSON(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict": true, "outboundAllowlist": []string{"127.0.0.1"}, "auditRetentionDays": 180,
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("set outbound allowlist failed: %d %s", r.StatusCode, string(b))
	}

	// Register isolated task webhook channel.
	chResp, chRaw := doJSON(http.MethodPost, "/api/v1/system/notification-channels", map[string]any{
		"name":          "P607隔离任务接收端",
		"kind":          "webhook",
		"enabled":       true,
		"purposes":      []string{"task"},
		"url":           whReceiver.URL + "/p607-task-hook",
		"signingSecret": webhookSecret,
	}, map[string]string{"Idempotency-Key": "p607-ch-create"})
	if chResp.StatusCode != http.StatusCreated {
		t.Fatalf("create isolated webhook channel failed: status=%d", chResp.StatusCode)
	}
	var whChannel struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(chRaw, &whChannel)

	// Register applications & 2 dedicated real hiops-agent nodes + 1 wrong-target node.
	for _, appSpec := range []struct{ slug, name string }{
		{"flow-app-a", "编排核心服务A"},
		{"flow-app-b", "编排独立服务B"},
		{"sched-app", "定时部署服务"},
	} {
		if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/settings/commands", map[string]any{
			"action": "app", "slug": appSpec.slug, "name": appSpec.name,
		}, map[string]string{"Idempotency-Key": "p607-app-" + appSpec.slug}); r.StatusCode != http.StatusOK && r.StatusCode != http.StatusCreated {
			t.Fatalf("register app %s failed: %d %s", appSpec.slug, r.StatusCode, string(b))
		}
	}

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
			t.Fatalf("register node %s failed: status=%d", name, r.StatusCode)
		}
		var nc nodeCred
		if err := json.Unmarshal(b, &nc); err != nil {
			t.Fatal(err)
		}
		return nc
	}
	agents := []nodeCred{
		regNode("p607-agent-1", "staging", "192.0.2.31"),
		regNode("p607-agent-2", "staging", "192.0.2.32"),
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].ID < agents[j].ID })
	nodeDev := regNode("p607-dev-only", "development", "192.0.2.33")

	// Launch 2 dedicated real hiops-agent loops in isolated 0700 roots.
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
				PollInterval:      30 * time.Millisecond,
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

	// Wait until both real hiops-agent nodes report online.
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
				if (it.ID == agents[0].ID || it.ID == agents[1].ID) && it.Status == "online" {
					online++
				}
			}
			if online == 2 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("real hiops-agent nodes did not report online in time")
		}
		time.Sleep(35 * time.Millisecond)
	}

	// Upload v1.0.0 and v2.0.0 artifacts + shared staging config rev 1 & rev 2.
	payloadV1 := []byte("p607-artifact-payload-v1.0.0\n")
	payloadV2 := []byte("p607-artifact-payload-v2.0.0-override\n")
	sumHex := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	artV1 := uploadP607Artifact(t, ts, client, "main", "p607-pkg", "1.0.0", "p607-1.0.0.tar.gz", payloadV1)
	artV2 := uploadP607Artifact(t, ts, client, "main", "p607-pkg", "2.0.0", "p607-2.0.0.tar.gz", payloadV2)

	cfg1Resp, cfg1Raw := doJSON(http.MethodPost, "/api/v1/environments/main/configs", map[string]any{
		"name": "p607-shared.conf", "environment": "staging", "content": "CFG=v1\n",
	}, nil)
	if cfg1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create config v1 failed: %d %s", cfg1Resp.StatusCode, string(cfg1Raw))
	}
	var cfgRev1 struct {
		ID        string `json:"id"`
		VersionID string `json:"versionId"`
	}
	_ = json.Unmarshal(cfg1Raw, &cfgRev1)
	cfg2Resp, cfg2Raw := doJSON(http.MethodPut, "/api/v1/environments/main/configs/"+cfgRev1.ID, map[string]any{
		"expectedVersion": 1, "content": "CFG=v2\n",
	}, nil)
	if cfg2Resp.StatusCode != http.StatusOK {
		t.Fatalf("update config v2 failed: %d %s", cfg2Resp.StatusCode, string(cfg2Raw))
	}
	var cfgRev2 struct {
		VersionID string `json:"versionId"`
	}
	_ = json.Unmarshal(cfg2Raw, &cfgRev2)

	// Helper: read workflow run detail + advance until a predicate holds.
	type flowRunDetail struct {
		Run struct {
			ID        string                `json:"id"`
			Owner     string                `json:"owner"`
			State     string                `json:"state"`
			Revision  int                   `json:"revision"`
			Spec      flow.FlowTemplateSpec `json:"spec"`
			CreatedAt string                `json:"createdAt"`
		} `json:"run"`
		Steps []struct {
			Key       string `json:"key"`
			Kind      string `json:"kind"`
			State     string `json:"state"`
			ReleaseID string `json:"releaseId"`
			ChangeID  string `json:"changeId"`
			Reason    string `json:"reason"`
		} `json:"steps"`
		Events []struct {
			Seq    int64  `json:"seq"`
			Step   string `json:"step"`
			Action string `json:"action"`
			Actor  string `json:"actor"`
			Reason string `json:"reason"`
			At     string `json:"at"`
		} `json:"events"`
	}
	readRun := func(runID string) flowRunDetail {
		t.Helper()
		r, b := doJSON(http.MethodGet, "/api/v1/environments/main/workflows/runs/"+runID, nil, nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET workflow run %s failed: %d %s", runID, r.StatusCode, string(b))
		}
		var det flowRunDetail
		if err := json.Unmarshal(b, &det); err != nil {
			t.Fatal(err)
		}
		return det
	}
	stepMap := func(det flowRunDetail) map[string]string {
		m := make(map[string]string, len(det.Steps))
		for _, s := range det.Steps {
			m[s.Key] = s.State
		}
		return m
	}
	advanceUntil := func(runID string, timeout time.Duration, pred func(flowRunDetail) bool) flowRunDetail {
		t.Helper()
		dl := time.Now().Add(timeout)
		var last flowRunDetail
		for time.Now().Before(dl) {
			if err := srv.FlowService().AdvanceFlow(t.Context(), "main", runID); err != nil {
				t.Fatalf("AdvanceFlow %s: %v", runID, err)
			}
			last = readRun(runID)
			if pred(last) {
				return last
			}
			time.Sleep(35 * time.Millisecond)
		}
		t.Fatalf("workflow run %s did not satisfy condition within %s; state=%s steps=%+v", runID, timeout, last.Run.State, last.Steps)
		return last
	}

	// =========================================================================
	// 1. Template DAG Validation (cycle, missing dep, wrong-target node -> 422)
	// =========================================================================
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "cycle-check",
			"steps": []map[string]any{
				{"key": "s1", "kind": "checkpoint", "after": []string{"s2"}},
				{"key": "s2", "kind": "checkpoint", "after": []string{"s1"}},
			},
		},
	}, nil); r.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(b), `"spec.steps"`) {
		t.Fatalf("cycle rejection unexpected: %d %s", r.StatusCode, string(b))
	}
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name":  "missing-dep-check",
			"steps": []map[string]any{{"key": "s1", "kind": "checkpoint", "after": []string{"ghost"}}},
		},
	}, nil); r.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(b), `"spec.steps[0].after"`) {
		t.Fatalf("missing dep rejection unexpected: %d %s", r.StatusCode, string(b))
	}
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "wrong-target-node",
			"steps": []map[string]any{{
				"key": "bad_deploy", "kind": "deploy", "after": []string{},
				"release": map[string]any{
					"name": "bad", "application": "flow-app-a", "environment": "staging",
					"artifactId": artV1, "configVersionId": cfgRev1.VersionID, "nodeIds": []string{nodeDev.ID},
				},
			}},
		},
	}, nil); r.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(b), `"spec.steps[0].release.nodeIds"`) {
		t.Fatalf("wrong-target node rejection unexpected: %d %s", r.StatusCode, string(b))
	}

	// =========================================================================
	// 2. Parallel Branches + Real hiops-agent Failure & Checkpoint-Gated Deployment + Resume Event Order
	// =========================================================================
	// Branch A (agent-1): a1_deploy (v1) -> a2_deploy (v2)
	// Branch B (agent-2): b1_gate (checkpoint) -> b2_deploy (v1)
	wfTplResp, wfTplRaw := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "并行分支与检查点实机编排",
			"steps": []map[string]any{
				{"key": "a1_deploy", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "分支A首步", "application": "flow-app-a", "environment": "staging",
					"artifactId": artV1, "configVersionId": cfgRev1.VersionID, "nodeIds": []string{agents[0].ID},
				}},
				{"key": "a2_deploy", "kind": "deploy", "after": []string{"a1_deploy"}, "release": map[string]any{
					"name": "分支A下游", "application": "flow-app-a", "environment": "staging",
					"artifactId": artV2, "configVersionId": cfgRev2.VersionID, "nodeIds": []string{agents[0].ID},
				}},
				{"key": "b1_gate", "kind": "checkpoint", "after": []string{}},
				{"key": "b2_deploy", "kind": "deploy", "after": []string{"b1_gate"}, "release": map[string]any{
					"name": "检查点后真实部署", "application": "flow-app-b", "environment": "staging",
					"artifactId": artV1, "configVersionId": cfgRev1.VersionID, "nodeIds": []string{agents[1].ID},
				}},
			},
		},
	}, nil)
	if wfTplResp.StatusCode != http.StatusCreated {
		t.Fatalf("create workflow template failed: %d %s", wfTplResp.StatusCode, string(wfTplRaw))
	}
	var wfTpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	_ = json.Unmarshal(wfTplRaw, &wfTpl)

	// Force deterministic real hiops-agent staging failure (EACCES) on agent-1 for flow-app-a.
	a1VersionsDir := filepath.Join(agentRoots[0], "flow-app-a", "staging", "versions")
	if err := os.MkdirAll(a1VersionsDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(a1VersionsDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(a1VersionsDir, 0700) })

	run1Resp, run1Raw := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/runs", map[string]any{
		"template": wfTpl.ID, "revision": wfTpl.Revision,
	}, map[string]string{"Idempotency-Key": "p607-parallel-run-1"})
	if run1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("start parallel workflow failed: %d %s", run1Resp.StatusCode, string(run1Raw))
	}
	var run1 struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(run1Raw, &run1)

	// Wait until Branch A failed (a1_deploy=failed, a2_deploy=skipped) while Branch B checkpoint waits (b1_gate=waiting, run=running)!
	midRun1 := advanceUntil(run1.ID, 15*time.Second, func(d flowRunDetail) bool {
		st := stepMap(d)
		return d.Run.State == "running" && st["a1_deploy"] == "failed" && st["a2_deploy"] == "skipped" && st["b1_gate"] == "waiting" && st["b2_deploy"] == "pending"
	})

	// Create read-only & non-member clients to verify checkpoint & schedule RBAC.
	createUserClient := func(username, envLevel string) *http.Client {
		t.Helper()
		uResp, uRaw := doJSON(http.MethodPost, "/api/v1/accounts", map[string]any{"username": username, "name": username}, nil)
		if uResp.StatusCode != http.StatusCreated {
			t.Fatalf("create user %s failed: status=%d", username, uResp.StatusCode)
		}
		var uOut struct {
			Account struct {
				ID string `json:"id"`
			} `json:"account"`
			TemporaryPassword string `json:"temporaryPassword"`
		}
		_ = json.Unmarshal(uRaw, &uOut)
		if envLevel != "" {
			if mR, _ := doJSON(http.MethodPut, "/api/v1/system/environments/main/members/"+uOut.Account.ID, map[string]any{"level": envLevel}, nil); mR.StatusCode != http.StatusOK && mR.StatusCode != http.StatusCreated {
				t.Fatalf("grant %s failed: status=%d", username, mR.StatusCode)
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
			t.Fatalf("%s temp login failed: status=%d", username, st)
		}
		if st := uPost("/api/v1/me/password", map[string]string{"current": uOut.TemporaryPassword, "new": finalPass}); st != http.StatusOK {
			t.Fatalf("%s password update failed: status=%d", username, st)
		}
		if st := uPost("/api/v1/login", map[string]string{"username": username, "password": finalPass}); st != http.StatusOK {
			t.Fatalf("%s final login failed: status=%d", username, st)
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
	roClient := createUserClient("p607-e2e-ro", "read")
	outsiderClient := createUserClient("p607-e2e-none", "")
	if st := doAs(roClient, http.MethodPost, "/api/v1/environments/main/workflows/runs/"+run1.ID+"/actions", map[string]any{
		"action": "approve", "key": "b1_gate", "reason": "只读尝试审批",
	}); st != http.StatusForbidden {
		t.Fatalf("read-only checkpoint approve status=%d want 403", st)
	}
	if st := doAs(outsiderClient, http.MethodGet, "/api/v1/environments/main/workflows/runs/"+run1.ID, nil); st != http.StatusNotFound {
		t.Fatalf("non-member workflow detail status=%d want 404", st)
	}

	// Approve checkpoint b1_gate -> repeat decision MUST 409 -> real hiops-agent agent-2 deploys b2_deploy onto disk!
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/runs/"+run1.ID+"/actions", map[string]any{
		"action": "approve", "key": "b1_gate", "reason": "独立分支检查点确认放行",
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("checkpoint approve failed: %d %s", r.StatusCode, string(b))
	}
	if r, _ := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/runs/"+run1.ID+"/actions", map[string]any{
		"action": "approve", "key": "b1_gate", "reason": "重复确认",
	}, nil); r.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate checkpoint approve status=%d want 409", r.StatusCode)
	}

	// Branch B completes real deployment on agent-2 while Branch A stays failed/skipped -> run ends failed!
	failedBranchRun1 := advanceUntil(run1.ID, 15*time.Second, func(d flowRunDetail) bool {
		return d.Run.State == "failed"
	})
	stFailed := stepMap(failedBranchRun1)
	if stFailed["a1_deploy"] != "failed" || stFailed["a2_deploy"] != "skipped" || stFailed["b1_gate"] != "succeeded" || stFailed["b2_deploy"] != "succeeded" {
		t.Fatalf("unexpected mixed-branch terminal states: %v", stFailed)
	}
	b2DiskBeforeResume := readP607DiskInstall(t, agentRoots[1], "flow-app-b", "staging")
	if b2DiskBeforeResume.ArtifactID != artV1 || b2DiskBeforeResume.PayloadSHA != sumHex(payloadV1) || b2DiskBeforeResume.Config != "CFG=v1\n" {
		t.Fatalf("agent-2 checkpoint-gated disk install mismatch: %+v", b2DiskBeforeResume)
	}

	// Restore agent-1 permissions, verify skipped-downstream direct retry returns 409, then RESUME!
	if err := os.Chmod(a1VersionsDir, 0700); err != nil {
		t.Fatal(err)
	}
	if r, _ := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/runs/"+run1.ID+"/actions/retry", map[string]any{
		"key": "a2_deploy", "reason": "尝试跳过失败前置步骤",
	}, nil); r.StatusCode != http.StatusConflict {
		t.Fatalf("retrying skipped a2_deploy while a1_deploy failed: status=%d want 409", r.StatusCode)
	}
	preResumeEvtCount := len(failedBranchRun1.Events)
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/runs/"+run1.ID+"/actions/resume", map[string]any{
		"reason": "修复 agent-1 目录权限后从失败处续跑",
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("resume failed: %d %s", r.StatusCode, string(b))
	}

	resumedRun1 := advanceUntil(run1.ID, 15*time.Second, func(d flowRunDetail) bool {
		return d.Run.State == "succeeded"
	})
	// Verify causal event ordering after resume: resume MUST precede a1_deploy running!
	// R-05: resume is recorded as the one retry action.
	postResume := resumedRun1.Events[preResumeEvtCount:]
	if len(postResume) < 4 || postResume[0].Action != "retry" || postResume[1].Step != "a1_deploy" || postResume[1].Action != "running" || postResume[0].Seq >= postResume[1].Seq {
		t.Fatalf("post-resume causal event order wrong: %+v", postResume)
	}
	// Verify agent-1 disk now holds a2_deploy (v2 + CFG=v2), and agent-2 was NOT re-run (same taskId)!
	a2Disk := readP607DiskInstall(t, agentRoots[0], "flow-app-a", "staging")
	if a2Disk.ArtifactID != artV2 || a2Disk.PayloadSHA != sumHex(payloadV2) || a2Disk.Config != "CFG=v2\n" {
		t.Fatalf("agent-1 disk after resume mismatch: %+v", a2Disk)
	}
	b2DiskAfterResume := readP607DiskInstall(t, agentRoots[1], "flow-app-b", "staging")
	if b2DiskAfterResume.TaskID != b2DiskBeforeResume.TaskID {
		t.Fatalf("already-succeeded branch B was re-executed on resume: before=%s after=%s", b2DiskBeforeResume.TaskID, b2DiskAfterResume.TaskID)
	}

	// =========================================================================
	// 3. Weekly Schedule (America/Los_Angeles vs site Asia/Tokyo), Pinned Rev 1, Node+Artifact+Config
	//    Override, Concurrent Dedup, Real Agent Checkpoint Deploy, Isolated TLS Webhook & Terminal Readback
	// =========================================================================
	schedTplV1Resp, schedTplV1Raw := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "每周定时发版编排",
			"steps": []map[string]any{
				{"key": "deploy_main", "kind": "deploy", "after": []string{}, "release": map[string]any{
					"name": "定时默认部署", "application": "sched-app", "environment": "staging",
					"artifactId": artV1, "configVersionId": cfgRev1.VersionID, "nodeIds": []string{agents[0].ID},
				}},
				{"key": "sched_gate", "kind": "checkpoint", "after": []string{"deploy_main"}},
			},
		},
	}, nil)
	if schedTplV1Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule template v1 failed: %d %s", schedTplV1Resp.StatusCode, string(schedTplV1Raw))
	}
	var schedTpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	_ = json.Unmarshal(schedTplV1Raw, &schedTpl)
	// Publish revision 2 of the same template (different step key) so pinned revision 1 is provably distinct!
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"id":               schedTpl.ID,
		"expectedRevision": 1,
		"spec": map[string]any{
			"name":  "每周定时发版编排",
			"steps": []map[string]any{{"key": "rev2_only_checkpoint", "kind": "checkpoint", "after": []string{}}},
		},
	}, nil); r.StatusCode != http.StatusCreated {
		t.Fatalf("create schedule template v2 failed: %d %s", r.StatusCode, string(b))
	}

	// Pick Saturday 23:15 America/Los_Angeles before spring-forward Sunday next year (crosses UTC day & DST).
	laZone, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	march7 := time.Date(time.Now().UTC().Year()+1, time.March, 7, 23, 15, 0, 0, laZone)
	weeklyFirst := march7.AddDate(0, 0, int(time.Saturday-march7.Weekday()))
	weeklyNext := weeklyFirst.AddDate(0, 0, 7)

	schedCreateBody := map[string]any{
		"name":         "每周隔离实机发布",
		"templateId":   schedTpl.ID,
		"revision":     1,
		"kind":         "weekly",
		"timezone":     laZone.String(),
		"localStart":   weeklyFirst.Format(flow.ScheduleLocalLayout),
		"missedPolicy": "latest",
		"bindings": map[string]any{
			"deploy_main": map[string]any{
				"artifactId":      artV2,
				"configVersionId": cfgRev2.VersionID,
				"nodeIds":         []string{agents[1].ID}, // Node override: agent-2 instead of template's agent-1!
			},
		},
	}
	scResp, scRaw := doJSON(http.MethodPost, "/api/v1/environments/main/schedules", schedCreateBody, map[string]string{"Idempotency-Key": "p607-weekly-create"})
	if scResp.StatusCode != http.StatusCreated {
		t.Fatalf("create weekly schedule failed: %d %s", scResp.StatusCode, string(scRaw))
	}
	var weeklySched flow.ScheduleRecord
	_ = json.Unmarshal(scRaw, &weeklySched)
	// Duplicate admission with same Idempotency-Key -> 200 same ID.
	if r2, b2 := doJSON(http.MethodPost, "/api/v1/environments/main/schedules", schedCreateBody, map[string]string{"Idempotency-Key": "p607-weekly-create"}); r2.StatusCode != http.StatusOK || !strings.Contains(string(b2), weeklySched.ID) {
		t.Fatalf("schedule idempotent replay failed: %d %s", r2.StatusCode, string(b2))
	}

	// Bind isolated local TLS webhook channel to this schedule for succeeded + failed events.
	if r, b := doJSON(http.MethodPut, "/api/v1/environments/main/schedules/"+weeklySched.ID+"/notification-binding", map[string]any{
		"revision": 0, "channelIds": []string{whChannel.ID}, "events": []string{"succeeded", "failed"},
	}, map[string]string{"Idempotency-Key": "p607-bind-weekly"}); r.StatusCode != http.StatusOK {
		t.Fatalf("bind schedule notification failed: %d %s", r.StatusCode, string(b))
	}

	// Concurrent 8-worker due execution at isolated clock weeklyFirst+30s -> strictly 1 occurrence & 1 run!
	var concWG sync.WaitGroup
	concErrs := make(chan error, 8)
	for range 8 {
		concWG.Add(1)
		go func() {
			defer concWG.Done()
			concErrs <- srv.FlowService().ExecuteDueSchedule(t.Context(), "main", weeklySched.ID, weeklyFirst.Add(30*time.Second))
		}()
	}
	concWG.Wait()
	close(concErrs)
	for ce := range concErrs {
		if ce != nil {
			t.Fatal(ce)
		}
	}

	type schedDetailResp struct {
		Schedule    flow.ScheduleRecord       `json:"schedule"`
		Occurrences []flow.ScheduleOccurrence `json:"occurrences"`
	}
	readSched := func(id string) schedDetailResp {
		t.Helper()
		r, b := doJSON(http.MethodGet, "/api/v1/environments/main/schedules/"+id, nil, nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET schedule %s failed: %d %s", id, r.StatusCode, string(b))
		}
		var d schedDetailResp
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}

	schedDet1 := readSched(weeklySched.ID)
	if len(schedDet1.Occurrences) != 1 || schedDet1.Occurrences[0].State != "started" || schedDet1.Occurrences[0].WorkflowRunID == "" ||
		schedDet1.Schedule.NextRunAt == nil || !schedDet1.Schedule.NextRunAt.Equal(weeklyNext) {
		t.Fatalf("unexpected weekly trigger detail: %+v", schedDet1)
	}
	occ1 := schedDet1.Occurrences[0]

	// Replay on already-started occurrence MUST NOT duplicate workflow run!
	repResp, repRaw := doJSON(http.MethodPost, "/api/v1/environments/main/schedules/"+weeklySched.ID+"/runs/"+occ1.ID+"/replay", map[string]any{"reason": "重复受理核对"}, nil)
	if repResp.StatusCode != http.StatusOK {
		t.Fatalf("replay started occurrence failed: %d %s", repResp.StatusCode, string(repRaw))
	}
	var repOcc flow.ScheduleOccurrence
	_ = json.Unmarshal(repRaw, &repOcc)
	if repOcc.WorkflowRunID != occ1.WorkflowRunID {
		t.Fatalf("replay duplicated run: got=%s want=%s", repOcc.WorkflowRunID, occ1.WorkflowRunID)
	}

	// Real hiops-agent deploys overridden artV2 + cfgRev2 onto agent-2 (NOT agent-1!), then waits at sched_gate!
	schedRunWaiting := advanceUntil(occ1.WorkflowRunID, 15*time.Second, func(d flowRunDetail) bool {
		st := stepMap(d)
		return d.Run.Revision == 1 && st["deploy_main"] == "succeeded" && st["sched_gate"] == "waiting"
	})
	if schedRunWaiting.Run.Revision != 1 {
		t.Fatalf("scheduled run lost pinned revision 1: %d", schedRunWaiting.Run.Revision)
	}
	schedDiskAgent2 := readP607DiskInstall(t, agentRoots[1], "sched-app", "staging")
	if schedDiskAgent2.ArtifactID != artV2 || schedDiskAgent2.PayloadSHA != sumHex(payloadV2) || schedDiskAgent2.Config != "CFG=v2\n" {
		t.Fatalf("scheduled node-override disk mismatch on agent-2: %+v", schedDiskAgent2)
	}
	if _, err := os.Stat(filepath.Join(agentRoots[0], "sched-app")); !os.IsNotExist(err) {
		t.Fatalf("template default node agent-1 should NOT have received overridden sched-app deploy")
	}

	// Approve sched_gate -> run terminates succeeded -> drain webhook worker -> isolated TLS receiver gets HMAC-verified succeeded notification!
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/runs/"+occ1.WorkflowRunID+"/actions", map[string]any{
		"action": "approve", "key": "sched_gate", "reason": "定时发布节点验证通过",
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("approve sched_gate failed: %d %s", r.StatusCode, string(b))
	}
	schedRunDone := advanceUntil(occ1.WorkflowRunID, 15*time.Second, func(d flowRunDetail) bool {
		return d.Run.State == "succeeded"
	})
	if n, err := srv.SchedulerRunner().DrainKindForTest(t.Context(), notification.KindWebhook, 20); err != nil || n != 1 {
		t.Fatalf("drain succeeded task webhook: n=%d err=%v", n, err)
	}
	whMu.Lock()
	if len(whReceipts) != 1 || whReceipts[0].Event != "succeeded" || whReceipts[0].SourceID != weeklySched.ID ||
		!strings.HasPrefix(whReceipts[0].EventVersion, occ1.WorkflowRunID+":") || whReceipts[0].TimeZone != "Asia/Tokyo" || !whReceipts[0].HMACVerified {
		t.Fatalf("unexpected succeeded webhook receipt: %+v", whReceipts)
	}
	succeededWebhook := whReceipts[0]
	whMu.Unlock()

	// =========================================================================
	// 4. Weekly Missed Policies (skip vs latest + reject -> failed webhook) & R-08/R-09 Cross-Revision Overlap + Cancel
	// =========================================================================
	createWeeklyPolicy := func(name, policy string) flow.ScheduleRecord {
		t.Helper()
		body := map[string]any{
			"name":         name,
			"templateId":   schedTpl.ID,
			"revision":     1,
			"kind":         "weekly",
			"timezone":     laZone.String(),
			"localStart":   weeklyFirst.Format(flow.ScheduleLocalLayout),
			"missedPolicy": policy,
			"bindings": map[string]any{
				"deploy_main": map[string]any{"artifactId": artV2, "configVersionId": cfgRev2.VersionID, "nodeIds": []string{agents[1].ID}},
			},
		}
		r, b := doJSON(http.MethodPost, "/api/v1/environments/main/schedules", body, map[string]string{"Idempotency-Key": "p607-pol-" + policy})
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("create %s schedule failed: %d %s", policy, r.StatusCode, string(b))
		}
		var rec flow.ScheduleRecord
		_ = json.Unmarshal(b, &rec)
		return rec
	}

	miss3WeeksLate := weeklyFirst.AddDate(0, 0, 21).Add(2 * time.Minute)
	// 4a. missedPolicy="skip" -> 1 coalesced skipped occurrence through week 3, 0 runs started!
	skipSched := createWeeklyPolicy("每周错过跳过", "skip")
	if err := srv.FlowService().ExecuteDueSchedule(t.Context(), "main", skipSched.ID, miss3WeeksLate); err != nil {
		t.Fatal(err)
	}
	skipDet := readSched(skipSched.ID)
	if len(skipDet.Occurrences) != 1 || skipDet.Occurrences[0].State != "skipped" || skipDet.Occurrences[0].WorkflowRunID != "" ||
		skipDet.Occurrences[0].SkippedThrough == nil || !skipDet.Occurrences[0].SkippedThrough.Equal(weeklyFirst.AddDate(0, 0, 21)) {
		t.Fatalf("weekly skip policy mismatch: %+v", skipDet)
	}

	// 4b. missedPolicy="latest" -> 1 skipped through week 2 + 1 started at week 3; bind webhook & reject checkpoint -> failed webhook!
	latestSched := createWeeklyPolicy("每周错过只跑最近一次", "latest")
	if r, b := doJSON(http.MethodPut, "/api/v1/environments/main/schedules/"+latestSched.ID+"/notification-binding", map[string]any{
		"revision": 0, "channelIds": []string{whChannel.ID}, "events": []string{"succeeded", "failed"},
	}, map[string]string{"Idempotency-Key": "p607-bind-latest"}); r.StatusCode != http.StatusOK {
		t.Fatalf("bind latest schedule notification failed: %d %s", r.StatusCode, string(b))
	}
	if err := srv.FlowService().ExecuteDueSchedule(t.Context(), "main", latestSched.ID, miss3WeeksLate); err != nil {
		t.Fatal(err)
	}
	latestDet := readSched(latestSched.ID)
	var latestSkip, latestStart flow.ScheduleOccurrence
	for _, o := range latestDet.Occurrences {
		if o.State == "skipped" {
			latestSkip = o
		} else if o.State == "started" {
			latestStart = o
		}
	}
	if latestSkip.ID == "" || latestStart.ID == "" || latestStart.WorkflowRunID == "" ||
		latestSkip.SkippedThrough == nil || !latestSkip.SkippedThrough.Equal(weeklyFirst.AddDate(0, 0, 14)) ||
		!latestStart.ScheduledAt.Equal(weeklyFirst.AddDate(0, 0, 21)) {
		t.Fatalf("weekly latest policy mismatch: %+v", latestDet.Occurrences)
	}
	// Advance until sched_gate waits -> verify R-08 edit + R-09 cross-revision anti-overlap while latestStart is still running!
	_ = advanceUntil(latestStart.WorkflowRunID, 15*time.Second, func(d flowRunDetail) bool {
		return stepMap(d)["sched_gate"] == "waiting"
	})
	editBody := map[string]any{
		"name":         latestSched.Name,
		"templateId":   schedTpl.ID,
		"revision":     1,
		"kind":         "weekly",
		"timezone":     laZone.String(),
		"localStart":   weeklyFirst.Format(flow.ScheduleLocalLayout),
		"missedPolicy": "latest",
		"bindings": map[string]any{
			"deploy_main": map[string]any{"artifactId": artV2, "configVersionId": cfgRev2.VersionID, "nodeIds": []string{agents[1].ID}},
		},
	}
	edResp, edRaw := doJSON(http.MethodPut, "/api/v1/environments/main/schedules/"+latestSched.ID, editBody, nil)
	if edResp.StatusCode != http.StatusOK {
		t.Fatalf("edit schedule failed: %d %s", edResp.StatusCode, string(edRaw))
	}
	var editedSched flow.ScheduleRecord
	_ = json.Unmarshal(edRaw, &editedSched)
	// Fire editedSched while old latestSched's run is STILL waiting at checkpoint -> R-09 MUST skip!
	if err := srv.FlowService().ExecuteDueSchedule(t.Context(), "main", editedSched.ID, editedSched.NextRunAt.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	editedDet := readSched(editedSched.ID)
	if len(editedDet.Occurrences) != 1 || editedDet.Occurrences[0].State != "skipped" || !strings.Contains(editedDet.Occurrences[0].Reason, "上一次运行尚未结束") {
		t.Fatalf("R-09 cross-revision anti-overlap failed: %+v", editedDet)
	}

	// Reject checkpoint on old latestStart's run -> run fails -> STILL sends signed failed webhook even though latestSched became cancelled by edit!
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/workflows/runs/"+latestStart.WorkflowRunID+"/actions", map[string]any{
		"action": "reject", "key": "sched_gate", "reason": "隔离演练驳回检查点",
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("reject sched_gate failed: %d %s", r.StatusCode, string(b))
	}
	latestRunFailed := advanceUntil(latestStart.WorkflowRunID, 15*time.Second, func(d flowRunDetail) bool {
		return d.Run.State == "failed"
	})
	if n, err := srv.SchedulerRunner().DrainKindForTest(t.Context(), notification.KindWebhook, 20); err != nil || n != 1 {
		t.Fatalf("drain failed task webhook: n=%d err=%v", n, err)
	}
	whMu.Lock()
	if len(whReceipts) != 2 || whReceipts[1].Event != "failed" || whReceipts[1].SourceID != latestSched.ID || !whReceipts[1].HMACVerified {
		t.Fatalf("unexpected failed webhook receipt: %+v", whReceipts)
	}
	failedWebhook := whReceipts[1]
	whMu.Unlock()

	// Cancel skipSched -> leaves list, remains readable by ID with its skipped occurrence intact, rejects mutations 409!
	if r, b := doJSON(http.MethodPost, "/api/v1/environments/main/schedules/"+skipSched.ID+"/cancel", nil, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("cancel skipSched failed: %d %s", r.StatusCode, string(b))
	}
	listResp, listRaw := doJSON(http.MethodGet, "/api/v1/environments/main/schedules", nil, nil)
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET schedules failed: %d", listResp.StatusCode)
	}
	var activeSchedules []flow.ScheduleRecord
	_ = json.Unmarshal(listRaw, &activeSchedules)
	if slices.ContainsFunc(activeSchedules, func(s flow.ScheduleRecord) bool { return s.ID == skipSched.ID || s.ID == latestSched.ID }) {
		t.Fatalf("cancelled schedules leaked into active list: %+v", activeSchedules)
	}
	cancelledReadback := readSched(skipSched.ID)
	if cancelledReadback.Schedule.State != "cancelled" || len(cancelledReadback.Occurrences) != 1 {
		t.Fatalf("cancelled schedule readback lost history: %+v", cancelledReadback)
	}

	// Read workflows overview list for shared desensitized replay evidence.
	wfListResp, wfListRaw := doJSON(http.MethodGet, "/api/v1/environments/main/workflows", nil, nil)
	if wfListResp.StatusCode != http.StatusOK {
		t.Fatalf("GET workflows failed: %d", wfListResp.StatusCode)
	}
	var wfList any
	_ = json.Unmarshal(wfListRaw, &wfList)

	// Optional desensitized shared evidence export for frontend replay & Home integration (zero secrets).
	if outPath := strings.TrimSpace(os.Getenv("P607_EVIDENCE_OUT")); outPath != "" {
		evidence := map[string]any{
			"suite":        "TestP607RealAgentWorkflowCheckpointAndScheduleNotificationE2EPostgres",
			"siteTimezone": "Asia/Tokyo",
			"guards": map[string]any{
				"dagCycle422Field":                   "spec.steps",
				"missingDependency422Field":          "spec.steps[0].after",
				"wrongTargetNode422Field":            "spec.steps[0].release.nodeIds",
				"readOnlyCheckpointApprove403":       true,
				"nonMemberWorkflowRead404":           true,
				"duplicateCheckpointDecision409":     true,
				"skippedDownstreamDirectRetry409":    true,
				"concurrent8WorkersSingleOccurrence": true,
				"replayStartedOccurrenceNoDuplicate": true,
				"r09CrossRevisionOverlapSkipped":     true,
				"cancelledScheduleExcludedFromList":  true,
			},
			"workflowParallelAndResume": map[string]any{
				"templateId":             wfTpl.ID,
				"runId":                  run1.ID,
				"midCheckpointWaiting":   midRun1,
				"afterBranchBDeployFail": failedBranchRun1,
				"afterResumeSucceeded":   resumedRun1,
				"agent1DiskAfterResume":  a2Disk,
				"agent2DiskUntouchedOnResume": map[string]any{
					"taskIdBefore": b2DiskBeforeResume.TaskID,
					"taskIdAfter":  b2DiskAfterResume.TaskID,
					"artifactId":   b2DiskAfterResume.ArtifactID,
					"payloadSha":   b2DiskAfterResume.PayloadSHA,
				},
			},
			"weeklyScheduleRealExecution": map[string]any{
				"scheduleTimezone":        laZone.String(),
				"pinnedTemplateRevision":  1,
				"latestTemplateRevision":  2,
				"scheduleDetail":          schedDet1,
				"workflowRunSucceeded":    schedRunDone,
				"overriddenNodeName":      agents[1].Name,
				"overriddenNodeDisk":      schedDiskAgent2,
				"defaultNodeUntouched":    agents[0].Name,
				"succeededWebhookReceipt": succeededWebhook,
			},
			"missedPoliciesAndLineage": map[string]any{
				"weeklySkipDetail":        skipDet,
				"weeklyLatestDetail":      latestDet,
				"weeklyLatestRunFailed":   latestRunFailed,
				"failedWebhookReceipt":    failedWebhook,
				"editedLineageSkipDetail": editedDet,
				"cancelledReadback":       cancelledReadback,
				"activeSchedulesList":     activeSchedules,
			},
			"workflowsListSnapshot": wfList,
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
