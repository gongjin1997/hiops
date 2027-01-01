package sampleproduct

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/artifact"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/wire"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/ops/scriptread"
	"hiops/internal/outbound"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

var (
	agentBinOnce sync.Once
	agentBinPath string
	agentBinErr  error
)

const agentBinPrefix = "hiops-sample-agent-bin-"

// removeStaleAgentBuilds deletes the builds of test processes that are gone. A test process has no
// place to clean up after its last test, so the next one does it.
func removeStaleAgentBuilds() {
	root := os.TempDir()
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		tag, build := strings.CutPrefix(entry.Name(), agentBinPrefix)
		if !build || !entry.IsDir() {
			continue
		}
		// Older branches used a random suffix without a PID. Their tests
		// may still need the binary, even when that number is not a live PID.
		owner, suffix, tagged := strings.Cut(tag, "-")
		if _, err := strconv.ParseUint(suffix, 10, 32); !tagged || err != nil {
			continue
		}
		pid, err := strconv.ParseUint(owner, 10, 31)
		if err != nil || pid == 0 || !errors.Is(syscall.Kill(int(pid), 0), syscall.ESRCH) {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		_ = os.Remove(filepath.Join(dir, "hiops-agent"))
		_ = os.Remove(dir)
	}
}

// BuildAgentBinary compiles cmd/hiops-agent once per test process into a private directory.
func BuildAgentBinary(t testing.TB) string {
	t.Helper()
	agentBinOnce.Do(func() {
		removeStaleAgentBuilds()
		dir, err := os.MkdirTemp("", fmt.Sprintf("%s%d-*", agentBinPrefix, os.Getpid()))
		if err != nil {
			agentBinErr = err
			return
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			agentBinErr = err
			return
		}
		bin := filepath.Join(dir, "hiops-agent")
		_, thisFile, _, _ := runtime.Caller(0)
		repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))
		cmd := exec.Command("go", "build", "-o", bin, "./cmd/hiops-agent")
		cmd.Dir = repoRoot
		out, err := cmd.CombinedOutput()
		if err != nil {
			agentBinErr = fmt.Errorf("构建节点程序失败：%w\n%s", err, string(out))
			return
		}
		agentBinPath = bin
	})
	if agentBinErr != nil {
		t.Fatalf("compile hiops-agent: %v", agentBinErr)
	}
	return agentBinPath
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// ManagedAgent represents one real hiops-agent OS subprocess in the scenario cluster.
type ManagedAgent struct {
	Index       int
	NodeID      string
	Name        string
	Address     string
	TokenFile   string
	RootDir     string
	ExchangeDir string

	mu     sync.Mutex
	cmd    *exec.Cmd
	stderr lockedBuffer
}

// ClusterHarness runs an isolated app.Server + PostgreSQL schema + random environment
// + real hiops-agent OS subprocesses for delivery scenario acceptance (P5-14).
type ClusterHarness struct {
	T           testing.TB
	DB          *sql.DB
	DSN         string
	Server      *app.Server
	HTTP        *httptest.Server
	EnvID       string
	EnvName     string
	AdminPass   string
	AdminCookie *http.Cookie
	CSRFCookie  *http.Cookie
	KitRoot     string
	AgentBinary string
	Agents      []*ManagedAgent

	downloads *atomic.Int64
}

// TakeFileDownloads returns how many files the agents downloaded for their
// tasks since the last call.
func (h *ClusterHarness) TakeFileDownloads() int64 { return h.downloads.Swap(0) }

// CredentialKey is the key the harness seals credentials with.
const CredentialKey = "7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c"

// NewClusterHarness boots a fresh isolated platform server with a random environment name
// and enrolls+starts agentCount real hiops-agent OS processes.
func NewClusterHarness(t testing.TB, agentCount int) *ClusterHarness {
	t.Helper()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var randBytes [4]byte
	_, _ = rand.Read(randBytes[:])
	suffix := hex.EncodeToString(randBytes[:])

	kitRoot := filepath.Join(t.TempDir(), "kit-root")
	if err := os.MkdirAll(kitRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	stageDir := filepath.Join(t.TempDir(), "stage-dir")
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// app.New sets a process-wide staging root. Restore it before the
	// fixture removes its private directory, including on setup failure.
	previousStage := software.StagingDirectory()
	t.Cleanup(func() { software.SetStagingDirectory(previousStage) })
	agentBin := BuildAgentBinary(t)
	adminPass := "SampleCluster!2026-" + suffix
	srv, err := app.New(context.Background(), db, app.Options{
		AdminPassword:         adminPass,
		DSN:                   dsn,
		EnrollmentAgentBinary: agentBin,

		SoftwareStageDir: stageDir,
		Delivery: wire.Options{
			CredentialKey:    CredentialKey,
			VersionSourceDir: kitRoot,
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}

	api, downloads := srv.Handler(nil), new(atomic.Int64)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/agent/v1/") && strings.HasSuffix(r.URL.Path, "/file") && r.Method == http.MethodGet {
			downloads.Add(1)
		}
		api.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	t.Cleanup(func() {
		outbound.SetDefaultCache(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})
	h := &ClusterHarness{
		T:           t,
		DB:          db,
		DSN:         dsn,
		Server:      srv,
		HTTP:        ts,
		AdminPass:   adminPass,
		KitRoot:     kitRoot,
		downloads:   downloads,
		AgentBinary: agentBin,
	}

	// Authenticate as admin.
	resp := h.DoRaw("POST", "/api/v1/login", map[string]string{
		"username": "admin",
		"password": adminPass,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("admin login failed: HTTP %d %s", resp.StatusCode, string(body))
	}
	for _, c := range resp.Cookies() {
		switch c.Name {
		case httpx.SessionCookieName:
			h.AdminCookie = c
		case httpx.CSRFCookieName:
			h.CSRFCookie = c
		}
	}
	_ = resp.Body.Close()

	// Create a randomized environment per Audit Section 8.4 to prevent advisory lock collisions.
	h.EnvName = "sample-env-" + suffix
	stageRoot := filepath.Join(t.TempDir(), "artifact-stage")
	var envResp struct {
		ID string `json:"id"`
	}
	h.API("POST", "/api/v1/system/environments", map[string]any{
		"name":      h.EnvName,
		"class":     "staging",
		"stageRoot": stageRoot,
	}, http.StatusCreated, &envResp)
	h.EnvID = envResp.ID

	if agentCount > 0 {
		h.StartRealAgents(agentCount)
	}
	return h
}

// DoRaw sends an authenticated HTTP request to the live httptest.Server.
func (h *ClusterHarness) DoRaw(method, path string, body any, extraHeaders map[string]string) *http.Response {
	h.T.Helper()
	var reader io.Reader
	if data, ok := body.(io.Reader); ok {
		reader = data
	} else if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.T.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, h.HTTP.URL+path, reader)
	if err != nil {
		h.T.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.AdminCookie != nil {
		req.AddCookie(h.AdminCookie)
	}
	if h.CSRFCookie != nil {
		req.AddCookie(h.CSRFCookie)
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
		}
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		h.T.Fatalf("HTTP %s %s: %v", method, path, err)
	}
	return resp
}

// SubmitCommand posts the registered script selected by the test and returns its pending receipt.
func (h *ClusterHarness) SubmitCommand(key string, req jobsapi.OpsCommandRequest) execution.Run {
	h.T.Helper()
	return h.submitJob("commands", key, req)
}

// UseArtifactMinIO selects an isolated, versioned test bucket through the same
// public API used by the local installer.
func (h *ClusterHarness) UseArtifactMinIO() string {
	h.T.Helper()
	endpoint := os.Getenv("HIOPS_TEST_MINIO_ENDPOINT")
	if endpoint == "" {
		h.T.Skip("requires HIOPS_TEST_MINIO_ENDPOINT")
	}
	var saved struct {
		ID       string
		Revision int
	}
	h.API("POST", "/api/v1/system/integrations/object-stores", map[string]any{
		"name": "artifact-test", "envId": "", "forArtifacts": true,
		"config":      map[string]any{"endpoint": endpoint, "bucket": os.Getenv("HIOPS_TEST_MINIO_BUCKET"), "region": ""},
		"credentials": map[string]any{"accessKey": os.Getenv("HIOPS_TEST_MINIO_ACCESS_KEY"), "secretKey": os.Getenv("HIOPS_TEST_MINIO_SECRET_KEY")},
	}, 201, &saved)
	h.API("PUT", "/api/v1/system/integrations/artifact-storage", map[string]any{
		"storeId": saved.ID, "storeRevision": saved.Revision, "revision": 1,
	}, 200, nil)
	return saved.ID
}

// UploadDispatch follows the same authenticated session, binary PUTs and
// receipt path as the web application, including the empty file case.
func (h *ClusterHarness) UploadDispatch(data []byte) string {
	h.T.Helper()
	base := "/api/v1/environments/" + h.EnvID + "/ops/file-dispatch/uploads"
	send := func(method, url string, body any, headers map[string]string) artifact.UploadProgress {
		res := h.DoRaw(method, url, body, headers)
		defer res.Body.Close()
		var progress artifact.UploadProgress
		if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&progress) != nil || progress.ID == "" || progress.ChunkBytes != artifact.BlockBytes {
			h.T.Fatalf("dispatch upload HTTP %d", res.StatusCode)
		}
		return progress
	}
	progress := send("POST", base, artifact.StartUpload{Size: fmt.Sprint(len(data)), SHA256: store.SHA256Hex(data)}, nil)
	for !progress.Ready {
		var offset int
		if _, err := fmt.Sscan(progress.Received, &offset); err != nil || offset < 0 || offset >= len(data) {
			h.T.Fatal("invalid upload cursor")
		}
		part := data[offset:min(len(data), offset+progress.ChunkBytes)]
		url := fmt.Sprintf("%s/%s/parts/%d/%s", base, progress.ID, offset, store.SHA256Hex(part))
		next := send("PUT", url, bytes.NewReader(part), map[string]string{"Content-Type": "application/octet-stream"})
		if next.ID != progress.ID || next.Received != fmt.Sprint(offset+len(part)) {
			h.T.Fatal("dispatch upload receipt")
		}
		progress = next
	}
	return progress.ID
}

func (h *ClusterHarness) SubmitFile(key string, req map[string]any) execution.Run {
	h.T.Helper()
	return h.submitJob("file-dispatch", key, req)
}

func (h *ClusterHarness) submitJob(action, key string, req any) execution.Run {
	h.T.Helper()
	resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/"+action, req, map[string]string{httpx.IdempotencyKeyHeader: key})
	defer resp.Body.Close()
	var run execution.Run
	if resp.StatusCode != http.StatusAccepted || json.NewDecoder(resp.Body).Decode(&run) != nil || run.ID == "" || run.EnvID != h.EnvID || run.Kind != execution.KindOpsJob || run.Status != execution.StatusPending {
		h.T.Fatalf("unexpected operations receipt: HTTP %d, id=%q status=%q", resp.StatusCode, run.ID, run.Status)
	}
	return run
}

// WaitJob advances work as the background worker does and reads the durable result.
func (h *ClusterHarness) WaitJob(id string) execution.Run {
	h.T.Helper()
	ctx, svc := h.T.Context(), h.Server.Execution
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := svc.AdvanceRun(ctx, id); err != nil {
			h.T.Fatal(err)
		}
		run, err := svc.GetRun(ctx, h.EnvID, id)
		if err != nil {
			h.T.Fatal(err)
		}
		if execution.IsTerminalStatus(run.Status) {
			return run
		}
	}
	h.T.Fatalf("job %s did not finish", id)
	return execution.Run{}
}

// BindReceiptSnapshot 为直接构造的交付执行关联参数快照，只用于回执落库测试。
func (h *ClusterHarness) BindReceiptSnapshot(project string) {
	h.T.Helper()
	_, err := h.DB.ExecContext(h.T.Context(), `WITH snapshot AS (
 INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc)
 VALUES($1,$1,'frozen','fixture') RETURNING id,project_id
 ) UPDATE delivery_v2_projects p SET param_snapshot_id=s.id FROM snapshot s WHERE p.id=s.project_id`, project)
	if err != nil {
		h.T.Fatal(err)
	}
}

// ReleaseArtifact 等待本次提交的发布完成，其他并发发布不会改变结果。
func (h *ClusterHarness) ReleaseArtifact(name, app, artifact, config, node string) {
	h.T.Helper()
	path := "/api/v1/environments/" + h.EnvID + "/releases"
	var created struct{ ID string }
	h.API(http.MethodPost, path, map[string]any{
		"name": name, "application": app, "artifactId": artifact, "configVersionId": config, "nodeIds": []string{node},
	}, http.StatusCreated, &created)
	if created.ID == "" {
		h.T.Fatal("发布响应缺少编号")
	}
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(150 * time.Millisecond) {
		var detail struct {
			Status string
			Nodes  []struct{ Status, Message string }
		}
		h.API(http.MethodGet, path+"/"+created.ID, nil, http.StatusOK, &detail)
		switch detail.Status {
		case "succeeded":
			return
		case "queued", "running", "unconfirmed":
			// 激活开始后要等最终回执，待核对仍计入同一轮等待时限。
			continue
		default:
			h.T.Fatalf("发布 %s 的状态为 %q，节点回执 %v", created.ID, detail.Status, detail.Nodes)
		}
	}
	h.T.Fatalf("等待发布 %s 完成超时", created.ID)
}

// API sends an authenticated JSON request, asserts wantStatus, and decodes into out if non-nil.
func (h *ClusterHarness) API(method, path string, body any, wantStatus int, out any) {
	h.T.Helper()
	resp := h.DoRaw(method, path, body, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.T.Fatalf("read response %s %s: %v", method, path, err)
	}
	if wantStatus > 0 && resp.StatusCode != wantStatus {
		h.T.Fatalf("%s %s: got HTTP %d, want %d: %s", method, path, resp.StatusCode, wantStatus, string(raw))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			h.T.Fatalf("decode %s %s: %v (body=%s)", method, path, err, string(raw))
		}
	}
}

// StartRealAgents registers n nodes in the random environment and spawns real hiops-agent OS processes,
// waiting until every agent reports online via heartbeat.
func (h *ClusterHarness) StartRealAgents(n int) {
	h.T.Helper()
	startIdx := len(h.Agents)
	for i := 0; i < n; i++ {
		idx := startIdx + i + 1
		name := fmt.Sprintf("sample-node-%d", idx)
		addr := fmt.Sprintf("192.0.2.%d", 10+idx)
		var node struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		h.API("POST", "/api/v1/environments/"+h.EnvID+"/nodes", map[string]any{
			"name":    name,
			"address": addr,
		}, http.StatusCreated, &node)

		baseDir := filepath.Join(h.T.TempDir(), name)
		rootDir := filepath.Join(baseDir, "root")
		exchDir := filepath.Join(baseDir, "exchange")
		for _, d := range []string{baseDir, rootDir, exchDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				h.T.Fatal(err)
			}
			if err := os.Chmod(d, 0o700); err != nil {
				h.T.Fatal(err)
			}
		}
		tokFile := filepath.Join(baseDir, "agent.token")
		if err := os.WriteFile(tokFile, []byte(node.Token), 0o600); err != nil {
			h.T.Fatal(err)
		}

		ma := &ManagedAgent{
			Index:       idx - 1,
			NodeID:      node.ID,
			Name:        name,
			Address:     addr,
			TokenFile:   tokFile,
			RootDir:     rootDir,
			ExchangeDir: exchDir,
		}
		h.Agents = append(h.Agents, ma)
		h.StartAgent(ma)
	}
	h.WaitAgentsOnline(20 * time.Second)
}

// StartAgent spawns the real hiops-agent OS process for ma.
func (h *ClusterHarness) StartAgent(ma *ManagedAgent) {
	h.T.Helper()
	ma.mu.Lock()
	defer ma.mu.Unlock()
	if ma.cmd != nil && ma.cmd.Process != nil {
		return
	}
	cmd := exec.Command(h.AgentBinary,
		"-server", h.HTTP.URL,
		"-node", ma.NodeID,
		"-token-file", ma.TokenFile,
		"-root", ma.RootDir,
		"-exchange-root", ma.ExchangeDir,
		"-exchange-prefix", "/opt/hiops/files",
		"-allow-http",
		"-poll", "100ms",
	)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
	}
	cmd.Stderr = &ma.stderr
	if err := cmd.Start(); err != nil {
		h.T.Fatalf("start hiops-agent %s: %v", ma.Name, err)
	}
	ma.cmd = cmd
	h.T.Cleanup(func() {
		h.StopAgent(ma)
	})
}

// PID returns this test agent's process ID, or zero when it is stopped.
func (ma *ManagedAgent) PID() int {
	ma.mu.Lock()
	defer ma.mu.Unlock()
	if ma.cmd == nil || ma.cmd.Process == nil {
		return 0
	}
	return ma.cmd.Process.Pid
}

// StderrText returns captured stderr logs from this agent subprocess.
func (ma *ManagedAgent) StderrText() string {
	ma.mu.Lock()
	defer ma.mu.Unlock()
	return ma.stderr.String()
}

// StopAgent gracefully stops the real hiops-agent OS process for ma.
func (h *ClusterHarness) StopAgent(ma *ManagedAgent) {
	ma.mu.Lock()
	cmd := ma.cmd
	ma.cmd = nil
	ma.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

// WaitAgentsOnline blocks until all started ManagedAgents report status="online".
func (h *ClusterHarness) WaitAgentsOnline(timeout time.Duration) {
	h.T.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var list struct {
			Items []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"items"`
		}
		h.API("GET", "/api/v1/environments/"+h.EnvID+"/nodes", nil, http.StatusOK, &list)
		statusByID := map[string]string{}
		for _, item := range list.Items {
			statusByID[item.ID] = item.Status
		}
		allOnline := true
		for _, a := range h.Agents {
			if statusByID[a.NodeID] != "online" {
				allOnline = false
				break
			}
		}
		if allOnline {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	h.T.Fatalf("timed out waiting for %d real hiops-agent processes to come online", len(h.Agents))
}

// AllowLocalOutbound enables loopback 127.0.0.1 in platform outbound policy so local
// PostgreSQL (sqlTool) and local HTTP service check test fixtures are permitted.
func (h *ClusterHarness) AllowLocalOutbound() {
	h.T.Helper()
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, http.StatusOK, nil)
}

// SeedInventory writes a fixture through the same transaction path as delivery.
func (h *ClusterHarness) SeedInventory(t testing.TB, entry site.LiveInventoryEntry) {
	t.Helper()
	testkit.InTx(t, h.Server.Sites.DB, func(tx *sql.Tx) error {
		return h.Server.Sites.RecordExecutionSuccessTx(t.Context(), tx, entry)
	})
}

// AgentNames returns the host names of all enrolled ManagedAgents.
func (h *ClusterHarness) AgentNames() []string {
	names := make([]string, len(h.Agents))
	for i, a := range h.Agents {
		names[i] = a.Name
	}
	return names
}

// CurrentOSUser returns the current Linux username for local real hiops-agent script execution.
func CurrentOSUser(t testing.TB) string {
	t.Helper()
	u, err := user.Current()
	if err != nil || strings.TrimSpace(u.Username) == "" {
		t.Fatalf("resolve current OS user: %v", err)
	}
	return u.Username
}

// PGTargetSchema creates a fresh schema in the isolated test PostgreSQL database and returns
// its JDBC URL, username, password, and schema name for real sqlTool steps.
func (h *ClusterHarness) PGTargetSchema() (jdbcURL, username, password, schema string) {
	h.T.Helper()
	var b [4]byte
	_, _ = rand.Read(b[:])
	schema = "sample_erp_target_" + hex.EncodeToString(b[:])
	if _, err := h.DB.Exec(`CREATE SCHEMA "` + schema + `"`); err != nil {
		h.T.Fatalf("create target schema %s: %v", schema, err)
	}
	h.T.Cleanup(func() {
		_, _ = h.DB.Exec(`DROP SCHEMA IF EXISTS "` + schema + `" CASCADE`)
	})

	u, err := url.Parse(h.DSN)
	if err != nil {
		h.T.Fatalf("parse test DSN: %v", err)
	}
	if u.User != nil {
		username = u.User.Username()
		password, _ = u.User.Password()
	}
	q := u.Query()
	q.Set("sslmode", "disable")
	q.Set("search_path", schema)
	jdbcURL = fmt.Sprintf("jdbc:postgresql://%s%s?%s", u.Host, u.Path, q.Encode())
	return jdbcURL, username, password, schema
}

// RegisterApproveAndSyncScripts registers scripts into the environment script library,
// approves them, and blocks until every running real hiops-agent has synced them.
func (h *ClusterHarness) RegisterApproveAndSyncScripts(scripts []version.ScriptEntry, execUser string) map[string]string {
	h.T.Helper()
	ids := make(map[string]string, len(scripts))
	hosts := h.AgentNames()
	for _, sc := range scripts {
		var created ops.ScriptRecord
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts", map[string]any{
			"scriptName":  sc.Name,
			"scriptDesc":  "样例产品脚本 " + sc.Name,
			"type":        sc.Type,
			"content":     sc.Content,
			"executeUser": execUser,
			"grade":       "ordinary",
		}, http.StatusCreated, &created)
		// Z5: saving a script immediately registers it as executable (approved), no submit/approve step.
		if created.Status != scriptread.Approved {
			h.T.Fatalf("expected created script %s to be immediately registered (approved), got %+v", sc.Name, created)
		}
		ids[sc.Name] = created.ID
	}
	deadline := time.Now().Add(20 * time.Second)
	for _, sc := range scripts {
		id := ids[sc.Name]
		synced := false
		for time.Now().Before(deadline) {
			var pre ops.ScriptPrecheckResult
			h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts/precheck", map[string]any{
				"scriptId":    id,
				"targetHosts": hosts,
			}, http.StatusOK, &pre)
			if pre.Ready && len(pre.MissingNodes) == 0 {
				synced = true
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if !synced {
			h.T.Fatalf("timed out waiting for real agents to sync script %s (%s)", sc.Name, id)
		}
	}
	return ids
}

// StartScheduler starts a unified background scheduler runner
// and returns a stop function that cancels and waits for clean shutdown.
func (h *ClusterHarness) StartScheduler() func() {
	h.T.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	runner := h.Server.SchedulerRunner()
	go func() {
		defer close(done)
		runner.Run(ctx)
	}()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		<-done
	}
	h.T.Cleanup(stop)
	return stop
}

// RegisterProductConnection 创建隔离的业务库 schema，并通过正式接口登记环境连接。
func (h *ClusterHarness) RegisterProductConnection(env, name string) (dbconn.DatabaseConnectionInput, string, string) {
	h.T.Helper()
	jdbc, user, pw, schema := h.PGTargetSchema()
	in, id := h.registerProductConnection(env, name, jdbc, user, pw, schema)
	return in, id, schema
}

// RegisterSampleERP sets up the SQL execution target and supplies the sample
// application's independently declared runtime settings.
func (h *ClusterHarness) RegisterSampleERP() (jdbc, user, pw, schema string) {
	h.T.Helper()
	jdbc, user, pw, schema = h.PGTargetSchema()
	h.registerProductConnection(h.EnvID, "erp", jdbc, user, pw, schema)
	return
}

func (h *ClusterHarness) registerProductConnection(env, name, jdbc, user, pw, schema string) (dbconn.DatabaseConnectionInput, string) {
	h.T.Helper()
	u, err := url.Parse(strings.TrimPrefix(jdbc, "jdbc:"))
	if err != nil || u.Hostname() != "127.0.0.1" {
		h.T.Fatal("private PostgreSQL required")
	}
	port, _ := strconv.Atoi(u.Port())
	in := dbconn.DatabaseConnectionInput{Name: name, DBName: strings.TrimPrefix(u.Path, "/"), Password: pw, Config: dbconn.Config{
		Host: u.Hostname(), Port: port, Username: user, Settings: []dbconn.Setting{{Key: "sslmode", Value: "disable"}, {Key: "currentSchema", Value: schema}},
	}}
	var d dbconn.DatabaseConnectionDetail
	h.API("POST", "/api/v1/environments/"+env+"/database-connections", in, 201, &d)
	return in, d.ID
}
