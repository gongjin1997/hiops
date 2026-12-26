package agent_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stackops"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/outbound"
	"hiops/internal/testkit"
)

func isolateP608TLSChild(t *testing.T, testName string) bool {
	t.Helper()
	const childEnv = "HIOPS_TEST_P608_TLS_CHILD"
	if os.Getenv(childEnv) == "1" {
		return false
	}
	if os.Getenv(testkit.DatabaseEnv) == "" {
		t.Skip("requires isolated Postgres (" + testkit.DatabaseEnv + ")")
	}
	probe := httptest.NewTLSServer(nil)
	certRaw := probe.Certificate().Raw
	probe.Close()
	caPath := filepath.Join(t.TempDir(), "p608-local-ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certRaw}), 0600); err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := osexec.CommandContext(t.Context(), bin, "-test.v", "-test.run=^"+testName+"$")
	cmd.Env = append(os.Environ(), childEnv+"=1", "SSL_CERT_FILE="+caPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated P6-08 TLS child failed: %v\n%s", err, string(out))
	}
	return true
}

type p608DiskReadback struct {
	HostName   string `json:"hostName"`
	TargetPath string `json:"targetPath"`
	SizeBytes  int    `json:"sizeBytes"`
	SHA256     string `json:"sha256"`
	Matched    bool   `json:"matched"`
}

type p608SharedSnapshot struct {
	SchemaVersion string `json:"schemaVersion"`
	GeneratedAt   string `json:"generatedAt"`
	Environment   string `json:"environment"`
	PeerEnv       string `json:"peerEnvironment"`
	Template      struct {
		ID               string   `json:"id"`
		Name             string   `json:"name"`
		PinnedVersion    string   `json:"pinnedVersion"`
		PinnedRevision   string   `json:"pinnedRevision"`
		NewerVersion     string   `json:"newerVersion"`
		NewerRevision    string   `json:"newerRevision"`
		AttachmentID     string   `json:"attachmentId"`
		AttachmentName   string   `json:"attachmentName"`
		AttachmentSHA256 string   `json:"attachmentSha256"`
		Hosts            []string `json:"hosts"`
		StepKeys         []string `json:"stepKeys"`
		Scripts          struct {
			DeployApplyID string `json:"deployApplyScriptId"`
			ReloadOKID    string `json:"opsReloadScriptId"`
			Fail42ID      string `json:"opsFail42ScriptId"`
			StatusProbeID string `json:"statusProbeScriptId"`
		} `json:"scripts"`
		APICallRule struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			AuthType       string `json:"authType"`
			HasCredentials bool   `json:"hasCredentials"`
		} `json:"apiCallRule"`
		StepTypes    json.RawMessage `json:"stepTypes"`
		DetailV1     json.RawMessage `json:"detailV1"`
		VersionsList json.RawMessage `json:"versionsList"`
	} `json:"template"`
	PrimaryStack struct {
		StackID        string             `json:"stackId"`
		ExecutionRunID string             `json:"executionRunId"`
		Status         string             `json:"status"`
		DiskReadbacks  []p608DiskReadback `json:"diskReadbacks"`
		StackDetail    json.RawMessage    `json:"stackDetail"`
		StackListItem  json.RawMessage    `json:"stackListItem"`
		ExecutionRun   json.RawMessage    `json:"executionRun"`
		StackLogs      json.RawMessage    `json:"stackLogs"`
	} `json:"primaryStack"`
	StackOps struct {
		ViewBeforeCheck    json.RawMessage `json:"viewBeforeCheck"`
		StatusCheckResult  json.RawMessage `json:"statusCheckResult"`
		ViewAfterCheck     json.RawMessage `json:"viewAfterCheck"`
		ReloadRunResponse  json.RawMessage `json:"reloadRunResponse"`
		ReloadJobFinal     json.RawMessage `json:"reloadJobFinal"`
		Fail42RunResponse  json.RawMessage `json:"fail42RunResponse"`
		Fail42JobFinal     json.RawMessage `json:"fail42JobFinal"`
		UnprovenJobSample  json.RawMessage `json:"unprovenJobSample"`
		StaleBindingStatus int             `json:"staleBindingHttpStatus"`
	} `json:"stackOps"`
	ControlledAPI struct {
		AllowedHits             int             `json:"allowedReceiverHits"`
		AllowedMethod           string          `json:"allowedMethod"`
		AllowedPath             string          `json:"allowedPath"`
		AllowedHMACVerified     bool            `json:"allowedHmacVerified"`
		AllowedIdempotencyFound bool            `json:"allowedIdempotencyHeaderFound"`
		AllowedBodyKeys         []string        `json:"allowedBodyKeys"`
		DisallowedRuleStatus    int             `json:"disallowedRuleHttpStatus"`
		UnmatchedURLStatus      int             `json:"unmatchedTemplateUrlHttpStatus"`
		MismatchStackID         string          `json:"mismatchStackId"`
		MismatchRunID           string          `json:"mismatchRunId"`
		MismatchHits            int             `json:"mismatchReceiverHits"`
		MismatchRetryStatus     int             `json:"mismatchRetryHttpStatus"`
		MismatchStackDetail     json.RawMessage `json:"mismatchStackDetail"`
		DeletedRuleCreateStatus int             `json:"deletedRuleStackCreateHttpStatus"`
		DeletedRuleHitsAfter    int             `json:"deletedRuleHitsAfter"`
	} `json:"controlledApi"`
	NegativeChecks struct {
		MissingStackDetailStatus int `json:"missingStackDetailHttpStatus"`
		MissingStackLogsStatus   int `json:"missingStackLogsHttpStatus"`
		MissingStackOpsStatus    int `json:"missingStackOpsHttpStatus"`
		MissingRunStatus         int `json:"missingExecutionRunHttpStatus"`
		CrossEnvStackStatus      int `json:"crossEnvStackHttpStatus"`
		CrossEnvLogsStatus       int `json:"crossEnvLogsHttpStatus"`
		CrossEnvOpsStatus        int `json:"crossEnvOpsHttpStatus"`
		CrossEnvRunStatus        int `json:"crossEnvRunHttpStatus"`
		NonMemberStackStatus     int `json:"nonMemberStackHttpStatus"`
		NonMemberOpsStatus       int `json:"nonMemberOpsHttpStatus"`
		ViewerExecCommandStatus  int `json:"viewerExecCommandHttpStatus"`
		ViewerStatusCheckStatus  int `json:"viewerStatusCheckHttpStatus"`
	} `json:"negativeChecks"`
}

// TestP608RealAgentDeployStackOpsAndSendAPIE2EPostgres verifies all three P6-08 backend gaps
// end-to-end against isolated PostgreSQL 16 (3 DSNs), 2 real hiops-agent nodes (signed script auto-sync,
// physical disk write + SHA-256 readback, real script & stack-ops command/check execution),
// and an isolated local HTTPS sendAPI receiver under strict loopback-only outbound allowlist.
func TestP608RealAgentDeployStackOpsAndSendAPIE2EPostgres(t *testing.T) {
	if isolateP608TLSChild(t, t.Name()) {
		return
	}
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres (" + testkit.DatabaseEnv + ")")
	}
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	db := testkit.FreshDB(t, dsn)
	pkgRoot := t.TempDir()
	if err := os.Chmod(pkgRoot, 0700); err != nil {
		t.Fatal(err)
	}
	credKey := strings.Repeat("6b", 32)
	adminPass := "P608-" + rand.Text() + "-Aa2!"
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

	newClient := func() *http.Client {
		jar, jerr := cookiejar.New(nil)
		if jerr != nil {
			t.Fatal(jerr)
		}
		return &http.Client{Jar: jar, Timeout: 25 * time.Second}
	}
	adminClient := newClient()
	doJSON := func(c *http.Client, method, path string, body any, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if body != nil {
			raw, merr := json.Marshal(body)
			if merr != nil {
				t.Fatal(merr)
			}
			reader = bytes.NewReader(raw)
		}
		req, rerr := http.NewRequest(method, ts.URL+path, reader)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		testkit.AttachCSRF(c, req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, derr := c.Do(req)
		if derr != nil {
			t.Fatalf("HTTP %s %s failed: %v", method, path, derr)
		}
		raw, rerr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if rerr != nil {
			t.Fatal(rerr)
		}
		return resp, raw
	}

	if r, _ := doJSON(adminClient, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": adminPass,
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("admin login failed: status=%d", r.StatusCode)
	}

	// Create a second environment (peer) for cross-env 404 isolation verification.
	peerResp, peerRaw := doJSON(adminClient, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name": "p608-peer-env", "class": "staging",
	}, map[string]string{"Idempotency-Key": "p608-env-peer"})
	if peerResp.StatusCode != http.StatusCreated {
		t.Fatalf("create peer env failed: status=%d", peerResp.StatusCode)
	}
	var peerEnv struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(peerRaw, &peerEnv); err != nil || peerEnv.ID == "" {
		t.Fatalf("decode peer env failed: %v", err)
	}

	// Create a non-member account (no membership in main) for 403 authorization verification.
	outsiderPass := "Out-" + rand.Text() + "-Zz9!"
	outResp, outRaw := doJSON(adminClient, http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": "p608-outsider", "name": "P608外部只读校验",
	}, map[string]string{"Idempotency-Key": "p608-outsider-acct"})
	if outResp.StatusCode != http.StatusCreated {
		t.Fatalf("create outsider account failed: status=%d", outResp.StatusCode)
	}
	var outsiderCreated struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	if err := json.Unmarshal(outRaw, &outsiderCreated); err != nil || outsiderCreated.TemporaryPassword == "" {
		t.Fatalf("decode outsider account failed: %v", err)
	}
	outsiderClient := newClient()
	if r, _ := doJSON(outsiderClient, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "p608-outsider", "password": outsiderCreated.TemporaryPassword,
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("outsider login failed: status=%d", r.StatusCode)
	}
	if r, _ := doJSON(outsiderClient, http.MethodPost, "/api/v1/me/password", map[string]string{
		"current": outsiderCreated.TemporaryPassword,
		"new":     outsiderPass,
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("outsider password change failed: status=%d", r.StatusCode)
	}
	if r, _ := doJSON(outsiderClient, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "p608-outsider", "password": outsiderPass,
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("outsider re-login failed: status=%d", r.StatusCode)
	}

	// Private/secret markers that MUST NEVER appear in any API response, stack detail/log, or shared snapshot.
	hmacSecret := "p608-hmac-secret-" + rand.Text()
	deploySecret := "p608-deploy-secret-" + rand.Text()
	const (
		upstreamPrivateToken   = "P608_UPSTREAM_PRIVATE_BODY_TOKEN_9911"
		upstreamMismatchSecret = "P608_UPSTREAM_MISMATCH_SECRET_8822"
		privateCmdStdout       = "P608_PRIVATE_CMD_STDOUT_MARKER_7733"
		privateCmdStderr       = "P608_PRIVATE_CMD_STDERR_MARKER_6644"
		privateCheckOutput     = "P608_PRIVATE_CHECK_STDOUT_MARKER_5555"
	)

	// Isolated local HTTPS receiver for controlled sendAPI verification.
	var (
		apiMu            sync.Mutex
		allowedHits      int
		allowedMethod    string
		allowedPath      string
		allowedHMACOK    bool
		allowedIdemFound bool
		allowedBodyKeys  []string
		mismatchHits     atomic.Int32
	)
	apiReceiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, rerr := io.ReadAll(r.Body)
		if rerr != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sigOK := httpx.VerifyHiopsHMACSHA256(r, raw, hmacSecret)
		if !sigOK || strings.Contains(string(raw), hmacSecret) || strings.Contains(string(raw), deploySecret) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/v1/p608/release-hook":
			var bodyObj map[string]any
			if json.Unmarshal(raw, &bodyObj) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			keys := make([]string, 0, len(bodyObj))
			for k := range bodyObj {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			apiMu.Lock()
			allowedHits++
			allowedMethod = r.Method
			allowedPath = r.URL.Path
			allowedHMACOK = sigOK
			allowedIdemFound = strings.TrimSpace(r.Header.Get("Idempotency-Key")) != ""
			allowedBodyKeys = keys
			apiMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"accepted","upstreamToken":"` + upstreamPrivateToken + `"}`))
		case "/v1/p608/mismatch-hook":
			mismatchHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"rejected","detail":"` + upstreamMismatchSecret + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(apiReceiver.Close)

	// Strict outbound allowlist: local loopback 127.0.0.1 ONLY (zero external targets).
	if r, _ := doJSON(adminClient, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict": true, "outboundAllowlist": []string{"127.0.0.1"}, "auditRetentionDays": 180,
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("configure strict loopback outbound allowlist failed: status=%d", r.StatusCode)
	}

	// Area 3 negative: disallowed private/loopback/metadata targets NOT in outboundAllowlist (127.0.0.1 only)
	// MUST fail closed 422 before any network dial.
	disallowedRuleResp, _ := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "p608-blocked-private",
		"httpsPrefix": "https://10.255.255.1/v1/",
		"authType":    apicall.AuthTypeNone,
	}, nil)
	if disallowedRuleResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected disallowed private api-call-rule rejected 422, got %d", disallowedRuleResp.StatusCode)
	}
	if metaResp, _ := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "p608-blocked-metadata",
		"httpsPrefix": "https://169.254.169.254/v1/",
		"authType":    apicall.AuthTypeNone,
	}, nil); metaResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected metadata api-call-rule rejected 422, got %d", metaResp.StatusCode)
	}

	// Area 3 positive: create isolated HTTPS HMAC-SHA256 API call rule.
	ruleResp, ruleRaw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "p608-isolated-tls-hmac",
		"httpsPrefix": apiReceiver.URL + "/v1/p608/",
		"authType":    apicall.AuthTypeHMACSHA256,
		"credentials": map[string]any{"secret": hmacSecret},
	}, nil)
	if ruleResp.StatusCode != http.StatusCreated {
		t.Fatalf("create isolated api-call-rule failed: status=%d", ruleResp.StatusCode)
	}
	if bytes.Contains(ruleRaw, []byte(hmacSecret)) {
		t.Fatal("api-call-rule response leaked hmac secret")
	}
	var createdRule apicall.APICallRule
	if err := json.Unmarshal(ruleRaw, &createdRule); err != nil || createdRule.ID == "" || !createdRule.HasCredentials {
		t.Fatalf("decode api-call-rule failed: err=%v hasCredentials=%v", err, createdRule.HasCredentials)
	}

	// Start isolated local TCP listener and HTTP health server for real hiops-agent stack-ops status checks.
	tcpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcpListener.Close() })
	go func() {
		for {
			c, aerr := tcpListener.Accept()
			if aerr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	tcpPort := tcpListener.Addr().(*net.TCPAddr).Port

	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("p608-healthy-ok"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(healthSrv.Close)

	// Register 2 dedicated real hiops-agent nodes in main environment.
	type nodeCred struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	registerNode := func(name, envTag, addr string) nodeCred {
		t.Helper()
		r, b := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/nodes", map[string]any{
			"name": name, "environment": envTag, "address": addr,
		}, nil)
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("register node %s failed: status=%d", name, r.StatusCode)
		}
		var nc nodeCred
		if err := json.Unmarshal(b, &nc); err != nil || nc.ID == "" || nc.Token == "" {
			t.Fatalf("decode node %s failed: %v", name, err)
		}
		return nc
	}
	nodes := []nodeCred{
		registerNode("p608-agent-1", "staging", "192.0.2.201"),
		registerNode("p608-agent-2", "staging", "192.0.2.202"),
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })

	// Launch 2 dedicated real hiops-agent nodes with separate isolated 0700 roots & exchange roots.
	agentCtx, stopAgents := context.WithCancel(t.Context())
	var agentWG sync.WaitGroup
	agentExchangeRoots := make(map[string]string, len(nodes))
	reportInv := false
	for _, n := range nodes {
		root := filepath.Join(t.TempDir(), n.Name)
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		exRoot := filepath.Join(root, "exchange")
		if err := os.MkdirAll(exRoot, 0700); err != nil {
			t.Fatal(err)
		}
		agentExchangeRoots[n.Name] = exRoot
		agentWG.Add(1)
		go func(nc nodeCred, dir, exDir string) {
			defer agentWG.Done()
			_ = agent.Run(agentCtx, agent.Options{
				ServerURL:         ts.URL,
				NodeID:            nc.ID,
				Token:             nc.Token,
				Root:              dir,
				ExchangeRoot:      exDir,
				ExchangePrefix:    "/opt/hiops/files",
				PollInterval:      20 * time.Millisecond,
				HeartbeatInterval: 2 * time.Second,
				ReportInventory:   &reportInv,
				AllowInsecureHTTP: true,
			})
		}(n, root, exRoot)
	}
	t.Cleanup(func() {
		stopAgents()
		agentWG.Wait()
	})

	// Seed a template attachment inside main environment DB and verify candidate API readback.
	mainEnvSrv, err := srv.OpenEnvironment(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	mainAppID := mainEnvSrv.LegacyAppID()
	attachmentID := "p608-app-config-v1"
	attachmentName := "app-config.conf"
	attachmentBody := []byte("service=p608-demo\nmode=dual-agent-verified\nversion=1.0.0\n")
	attachmentSum := sha256.Sum256(attachmentBody)
	attachmentSHA := hex.EncodeToString(attachmentSum[:])
	attTx, err := mainEnvSrv.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := contract.SaveTemplateAttachment(t.Context(), attTx, mainAppID, attachmentID, attachmentName, attachmentBody, "admin"); err != nil {
		_ = attTx.Rollback()
		t.Fatal(err)
	}
	if err := attTx.Commit(); err != nil {
		t.Fatal(err)
	}
	candResp, candRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/template-attachments/candidates?q=app-config", nil, nil)
	if candResp.StatusCode != http.StatusOK || !bytes.Contains(candRaw, []byte(attachmentID)) || !bytes.Contains(candRaw, []byte(attachmentSHA)) {
		t.Fatalf("template-attachments candidate readback failed: status=%d", candResp.StatusCode)
	}

	// Register 4 scripts via real /ops/scripts API (auto-registered as approved; hiops-agent nodes auto-sync signed cache).
	registerScript := func(name, desc, content string, rules map[string]string) ops.ScriptRecord {
		t.Helper()
		r, b := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/ops/scripts", map[string]any{
			"scriptName":  name,
			"scriptDesc":  desc,
			"type":        "shell",
			"content":     content,
			"executeUser": currentUser.Username,
			"grade":       "ordinary",
			"paramRules":  rules,
		}, nil)
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("register script %s failed: status=%d", name, r.StatusCode)
		}
		var rec ops.ScriptRecord
		if err := json.Unmarshal(b, &rec); err != nil || rec.ID == "" || rec.Status != ops.ScriptStatusApproved {
			t.Fatalf("decode script %s failed: err=%v status=%s", name, err, rec.Status)
		}
		return rec
	}

	deployScript := registerScript(
		"p608-deploy-apply",
		"P6-08 双节点部署执行脚本",
		"#!/bin/sh\nprintf 'P608_DEPLOY_OK env=%s tag=%s\\n' \"$APP_ENV\" \"$RELEASE_TAG\"\n",
		map[string]string{"APP_ENV": `[a-z0-9-]+`, "RELEASE_TAG": `[a-z0-9._-]+`},
	)
	reloadScript := registerScript(
		"p608-ops-reload-ok",
		"P6-08 堆栈运维成功命令（退出码 0）",
		"#!/bin/sh\nprintf '"+privateCmdStdout+" zone=%s stack=%s\\n' \"$ZONE\" \"$STACK_ID\"\nexit 0\n",
		map[string]string{"ZONE": `[a-z0-9-]+`, "STACK_ID": `[A-Za-z0-9_-]+`},
	)
	fail42Script := registerScript(
		"p608-ops-diag-fail42",
		"P6-08 堆栈运维可信非零退出码命令（退出码 42）",
		"#!/bin/sh\nprintf '"+privateCmdStderr+" zone=%s\\n' \"$ZONE\" >&2\nexit 42\n",
		map[string]string{"ZONE": `[a-z0-9-]+`},
	)
	probeScript := registerScript(
		"p608-status-probe",
		"P6-08 堆栈状态检查脚本",
		"#!/bin/sh\nprintf '"+privateCheckOutput+" mode=%s\\n' \"$MODE\"\nif [ \"$MODE\" = \"ok\" ]; then exit 0; fi\nexit 3\n",
		map[string]string{"MODE": `ok|fail`},
	)

	// Wait for BOTH real hiops-agent nodes to sync signed script registry for all 4 scripts.
	hostNames := []string{nodes[0].Name, nodes[1].Name}
	waitScriptSynced := func(scriptID string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			r, b := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/ops/scripts/precheck", map[string]any{
				"scriptId":    scriptID,
				"targetHosts": hostNames,
			}, nil)
			if r.StatusCode == http.StatusOK {
				var pre ops.ScriptPrecheckResult
				if json.Unmarshal(b, &pre) == nil && pre.Ready && len(pre.MissingNodes) == 0 {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for dual hiops-agent nodes to sync script %s", scriptID)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	for _, sid := range []string{deployScript.ID, reloadScript.ID, fail42Script.ID, probeScript.ID} {
		waitScriptSynced(sid)
	}

	// Area 3 negative: saving template with unmatched/disallowed sendAPI URL MUST fail 422 before any call.
	unmatchedResp, _ := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/templates", map[string]any{
		"name":    "p608-unmatched-api-tpl",
		"version": "1.0.0",
		"steps": []map[string]any{{
			"key": "bad-api", "type": "sendAPI", "name": "未匹配受控接口",
			"config": map[string]any{
				"apiUrl": "https://10.255.255.1/v1/blocked", "apiType": "POST",
				"bodyFormat": "json", "bodyFields": []map[string]any{{"key": "k", "type": "string", "value": "v"}},
			},
		}},
	}, nil)
	if unmatchedResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected unmatched sendAPI template rejected 422, got %d", unmatchedResp.StatusCode)
	}

	// Create main multi-step deployment template at version 1.0.0:
	//   distribute-cfg (sendFile) -> apply-svc (script) -> notify-upstream (sendAPI)
	tplV1Body := map[string]any{
		"name":        "p608-dual-node-svc",
		"version":     "1.0.0",
		"description": "P6-08 双节点文件分发、脚本执行与受控接口调用实证模板",
		"parameters": []map[string]any{
			{"key": "targetHosts", "type": "host", "required": true, "description": "目标双节点"},
			{"key": "envTag", "type": "string", "required": true, "defaultValue": "staging-a", "description": "共享环境标识"},
			{"key": "releaseTag", "type": "string", "required": true, "defaultValue": "2026.12.20-r1", "description": "发布标签"},
			{"key": "apiNote", "type": "string", "required": true, "defaultValue": "p608-hook-ok", "description": "接口回调说明"},
			{"key": "dryRun", "type": "bool", "required": true, "defaultValue": "false", "description": "演练标记"},
			{"key": "deploySecret", "type": "string", "required": false, "sensitive": true, "description": "敏感凭据占位"},
		},
		"steps": []map[string]any{
			{
				"key": "distribute-cfg", "type": "sendFile", "name": "分发配置文件",
				"config": map[string]any{
					"hosts":      "${targetHosts}",
					"filePath":   attachmentID,
					"targetPath": "/opt/hiops/files/p608/app-config.conf",
					"execUser":   currentUser.Username,
					"mode":       0600,
				},
			},
			{
				"key": "apply-svc", "type": "script", "name": "双节点执行部署脚本",
				"dependsOn": []string{"distribute-cfg"},
				"config": map[string]any{
					"hosts":    "${targetHosts}",
					"scriptId": deployScript.ID,
					"execUser": currentUser.Username,
					"params": map[string]string{
						"APP_ENV":     "${envTag}",
						"RELEASE_TAG": "${releaseTag}",
					},
				},
			},
			{
				"key": "notify-upstream", "type": "sendAPI", "name": "受控HTTPS回调通知",
				"dependsOn": []string{"apply-svc"},
				"config": map[string]any{
					"apiUrl":     apiReceiver.URL + "/v1/p608/release-hook",
					"apiType":    "POST",
					"bodyFormat": "json",
					"bodyFields": []map[string]any{
						{"key": "note", "type": "ref", "value": "${apiNote}"},
						{"key": "dryRun", "type": "ref", "value": "${dryRun}"},
						{"key": "schemaRev", "type": "number", "value": 1},
					},
					"successCode":  "200",
					"successTexts": []string{"accepted"},
				},
			},
		},
	}
	tplResp, tplRaw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/templates", tplV1Body, nil)
	if tplResp.StatusCode != http.StatusCreated {
		t.Fatalf("create template 1.0.0 failed: status=%d", tplResp.StatusCode)
	}
	var tplV1 deployapi.TemplateRecord
	if err := json.Unmarshal(tplRaw, &tplV1); err != nil || tplV1.ID == "" || tplV1.Revision == "" {
		t.Fatalf("decode template 1.0.0 failed: %v", err)
	}
	stepTypesResp, stepTypesRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/step-types", nil, nil)
	if stepTypesResp.StatusCode != http.StatusOK || !bytes.Contains(stepTypesRaw, []byte(`"sendAPI"`)) || !bytes.Contains(stepTypesRaw, []byte(`"sendFile"`)) {
		t.Fatalf("GET /deploy/step-types failed: status=%d", stepTypesResp.StatusCode)
	}
	tplDetailResp, tplDetailRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/templates/"+tplV1.ID, nil, nil)
	if tplDetailResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /deploy/templates/%s failed: status=%d", tplV1.ID, tplDetailResp.StatusCode)
	}

	// Configure StackOps for template version 1.0.0 (2 commands + 3 real hiops-agent checks: tcp, http, script).
	opsSaveV1Resp, _ := doJSON(adminClient, http.MethodPut, "/api/v1/environments/main/deploy/templates/"+tplV1.ID+"/stack-ops", map[string]any{
		"templateVersion": "1.0.0",
		"commands": []map[string]any{
			{
				"commandName":    "reload",
				"scriptId":       reloadScript.ID,
				"execUser":       currentUser.Username,
				"paramMappings":  map[string]string{"ZONE": "${envTag}", "STACK_ID": "${stackId}"},
				"timeoutSeconds": 60,
			},
			{
				"commandName":    "fail-check",
				"scriptId":       fail42Script.ID,
				"execUser":       currentUser.Username,
				"paramMappings":  map[string]string{"ZONE": "${envTag}"},
				"timeoutSeconds": 60,
			},
		},
		"statusChecks": []map[string]any{
			{
				"name": "TCP端口检查", "checkType": "tcp", "timeoutSeconds": 5,
				"config": map[string]any{"host": "127.0.0.1", "port": tcpPort},
			},
			{
				"name": "HTTP健康检查", "checkType": "http", "timeoutSeconds": 5,
				"config": map[string]any{"url": healthSrv.URL + "/healthz", "method": "GET", "expectStatusMin": 200, "expectStatusMax": 200, "expectBodyContains": "p608-healthy-ok"},
			},
			{
				"name": "登记脚本状态检查", "checkType": "script", "timeoutSeconds": 15,
				"config": map[string]any{
					"scriptId":       probeScript.ID,
					"executeUser":    currentUser.Username,
					"scriptArgs":     map[string]string{"MODE": "ok"},
					"expectExitCode": 0,
				},
			},
		},
	}, nil)
	if opsSaveV1Resp.StatusCode != http.StatusOK {
		t.Fatalf("save template 1.0.0 stack-ops failed: status=%d", opsSaveV1Resp.StatusCode)
	}

	// =========================================================================
	// Area 1: Create primary dual-node stack pinned to 1.0.0 and execute end-to-end
	// =========================================================================
	createResp, createRaw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks", map[string]any{
		"name":            "p608-primary-stack",
		"templateId":      tplV1.ID,
		"templateVersion": "1.0.0",
		"serviceName":     "p608-demo-svc",
		"parameters": map[string]string{
			"targetHosts":  strings.Join(hostNames, ","),
			"envTag":       "staging-a",
			"releaseTag":   "2026.12.20-r1",
			"apiNote":      "p608-hook-ok",
			"dryRun":       "false",
			"deploySecret": deploySecret,
		},
	}, map[string]string{"Idempotency-Key": "p608-primary-stack-create"})
	if createResp.StatusCode != http.StatusAccepted {
		t.Fatalf("create primary stack failed: status=%d", createResp.StatusCode)
	}
	var primaryStack deployapi.StackRecord
	if err := json.Unmarshal(createRaw, &primaryStack); err != nil || primaryStack.ID == "" || primaryStack.ExecutionRunID == "" {
		t.Fatalf("decode primary stack failed: %v", err)
	}

	// Drive Execution Kernel AdvanceRun while BOTH real hiops-agent nodes claim and complete sendFile & script,
	// then sendAPI dispatches to local isolated TLS receiver.
	waitRunTerminal := func(envID, runID string) execution.Run {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			_, _ = srv.ExecutionService().AdvanceRun(t.Context(), runID)
			r, b := doJSON(adminClient, http.MethodGet, "/api/v1/environments/"+envID+"/executions/"+runID, nil, nil)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("GET execution %s failed: status=%d", runID, r.StatusCode)
			}
			var run execution.Run
			if err := json.Unmarshal(b, &run); err != nil {
				t.Fatal(err)
			}
			switch run.Status {
			case execution.StatusSucceeded, execution.StatusFailed, execution.StatusCancelled, execution.StatusUnconfirmed, execution.StatusManualIntervention:
				return run
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for execution %s terminal status (last=%s)", runID, run.Status)
			}
			time.Sleep(60 * time.Millisecond)
		}
	}

	finalRun := waitRunTerminal("main", primaryStack.ExecutionRunID)
	if finalRun.Status != execution.StatusSucceeded {
		t.Fatalf("expected primary dual-node run succeeded, got %s", finalRun.Status)
	}
	if len(finalRun.Steps) != 3 {
		t.Fatalf("expected 3 steps in primary run, got %d", len(finalRun.Steps))
	}

	// Verify physical disk files written by BOTH real hiops-agent nodes and SHA-256 digests!
	diskReadbacks := make([]p608DiskReadback, 0, len(hostNames))
	for _, host := range hostNames {
		physPath := filepath.Join(agentExchangeRoots[host], mainAppID, "staging", "p608", "app-config.conf")
		data, rerr := os.ReadFile(physPath)
		if rerr != nil {
			t.Fatalf("expected physical sendFile output on %s: %v", host, rerr)
		}
		sum := sha256.Sum256(data)
		gotSHA := hex.EncodeToString(sum[:])
		matched := gotSHA == attachmentSHA && bytes.Equal(data, attachmentBody)
		if !matched {
			t.Fatalf("disk SHA-256 mismatch on %s: got=%s want=%s", host, gotSHA, attachmentSHA)
		}
		diskReadbacks = append(diskReadbacks, p608DiskReadback{
			HostName:   host,
			TargetPath: "/opt/hiops/files/p608/app-config.conf",
			SizeBytes:  len(data),
			SHA256:     gotSHA,
			Matched:    matched,
		})
	}

	// Reconcile SAME run across 4 endpoints: /executions/{runId}, /deploy/stacks, /deploy/stacks/{id}, /deploy/stacks/{id}/logs.
	execResp, execRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/executions/"+primaryStack.ExecutionRunID, nil, nil)
	stackResp, stackRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID, nil, nil)
	listResp, listRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks", nil, nil)
	logsResp, logsRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/logs", nil, nil)
	if execResp.StatusCode != 200 || stackResp.StatusCode != 200 || listResp.StatusCode != 200 || logsResp.StatusCode != 200 {
		t.Fatalf("same-run reconciliation HTTP statuses: exec=%d stack=%d list=%d logs=%d", execResp.StatusCode, stackResp.StatusCode, listResp.StatusCode, logsResp.StatusCode)
	}
	var stackDetail deployapi.StackRecord
	if err := json.Unmarshal(stackRaw, &stackDetail); err != nil {
		t.Fatal(err)
	}
	var stackList struct {
		Items []deployapi.StackRecord `json:"items"`
	}
	if err := json.Unmarshal(listRaw, &stackList); err != nil {
		t.Fatal(err)
	}
	var matchedListItem *deployapi.StackRecord
	for i := range stackList.Items {
		if stackList.Items[i].ID == primaryStack.ID {
			matchedListItem = &stackList.Items[i]
			break
		}
	}
	if matchedListItem == nil {
		t.Fatal("primary stack absent from GET /deploy/stacks")
	}
	if stackDetail.Status != execution.StatusSucceeded || matchedListItem.Status != execution.StatusSucceeded ||
		stackDetail.Run == nil || matchedListItem.Run == nil ||
		stackDetail.Run.ID != primaryStack.ExecutionRunID || matchedListItem.Run.ID != primaryStack.ExecutionRunID ||
		stackDetail.Run.Status != execution.StatusSucceeded || matchedListItem.Run.Status != execution.StatusSucceeded ||
		len(stackDetail.Run.Steps) != 3 || len(matchedListItem.Run.Steps) != 3 {
		t.Fatalf("same-run state mismatch across detail/list/exec")
	}
	// Verify sendFile SHA-256, script dual-node output & exitCode=0, and sendAPI safe receipt on stack detail!
	sendFileStep := stackDetail.Run.Steps[0]
	scriptStep := stackDetail.Run.Steps[1]
	apiStep := stackDetail.Run.Steps[2]
	if sendFileStep.StepKey != "distribute-cfg" || len(sendFileStep.Targets) != 2 ||
		scriptStep.StepKey != "apply-svc" || len(scriptStep.Targets) != 2 ||
		apiStep.StepKey != "notify-upstream" || len(apiStep.Targets) != 1 {
		t.Fatalf("unexpected step target layout: file=%d script=%d api=%d", len(sendFileStep.Targets), len(scriptStep.Targets), len(apiStep.Targets))
	}
	for _, tgt := range sendFileStep.Targets {
		if tgt.Status != execution.StatusSucceeded || !bytes.Contains(tgt.Output, []byte(attachmentSHA)) {
			t.Fatalf("sendFile target %s missing SHA-256 receipt", tgt.TargetKey)
		}
	}
	for _, tgt := range scriptStep.Targets {
		if tgt.Status != execution.StatusSucceeded || !bytes.Contains(tgt.Output, []byte(`"exitCode":0`)) ||
			!bytes.Contains(tgt.Output, []byte("P608_DEPLOY_OK env=staging-a tag=2026.12.20-r1")) {
			t.Fatalf("script target %s missing credible exitCode=0 or expected output", tgt.TargetKey)
		}
	}
	if apiStep.Targets[0].Status != execution.StatusSucceeded ||
		!bytes.Contains(apiStep.Targets[0].Output, []byte(`"httpStatus":200`)) ||
		!bytes.Contains(apiStep.Targets[0].Output, []byte(`"state":"succeeded"`)) ||
		!strings.HasPrefix(apiStep.Targets[0].ExternalRef, "api:") {
		t.Fatalf("sendAPI target receipt unexpected: status=%s", apiStep.Targets[0].Status)
	}
	// Verify sensitive parameter & sendAPI-consumed parameters are withheld from public stack.parameters while shared envTag remains.
	if _, leaked := stackDetail.Parameters["deploySecret"]; leaked {
		t.Fatal("sensitive deploySecret exposed in stack parameters")
	}
	if _, leaked := stackDetail.Parameters["apiNote"]; leaked {
		t.Fatal("sendAPI-consumed apiNote exposed in stack parameters")
	}
	if stackDetail.Parameters["envTag"] != "staging-a" {
		t.Fatalf("expected shared envTag=staging-a in stack parameters, got %q", stackDetail.Parameters["envTag"])
	}
	var stackLogs struct {
		StackID        string            `json:"stackId"`
		ExecutionRunID string            `json:"executionRunId"`
		Events         []execution.Event `json:"events"`
	}
	if err := json.Unmarshal(logsRaw, &stackLogs); err != nil || stackLogs.StackID != primaryStack.ID ||
		stackLogs.ExecutionRunID != primaryStack.ExecutionRunID || len(stackLogs.Events) == 0 {
		t.Fatalf("stack logs reconciliation failed: err=%v events=%d", err, len(stackLogs.Events))
	}

	// Verify negative cases: missing IDs (404), cross-env access (404), non-member user (403).
	missingStackResp, _ := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/p608-missing-id", nil, nil)
	missingLogsResp, _ := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/p608-missing-id/logs", nil, nil)
	missingOpsResp, _ := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/p608-missing-id/ops", nil, nil)
	missingRunResp, _ := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/executions/p608-missing-run", nil, nil)
	crossStackResp, _ := doJSON(adminClient, http.MethodGet, "/api/v1/environments/"+peerEnv.ID+"/deploy/stacks/"+primaryStack.ID, nil, nil)
	crossLogsResp, _ := doJSON(adminClient, http.MethodGet, "/api/v1/environments/"+peerEnv.ID+"/deploy/stacks/"+primaryStack.ID+"/logs", nil, nil)
	crossOpsResp, _ := doJSON(adminClient, http.MethodGet, "/api/v1/environments/"+peerEnv.ID+"/deploy/stacks/"+primaryStack.ID+"/ops", nil, nil)
	crossRunResp, _ := doJSON(adminClient, http.MethodGet, "/api/v1/environments/"+peerEnv.ID+"/executions/"+primaryStack.ExecutionRunID, nil, nil)
	nonMemberStackResp, _ := doJSON(outsiderClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID, nil, nil)
	nonMemberOpsResp, _ := doJSON(outsiderClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops", nil, nil)

	if missingStackResp.StatusCode != 404 || missingLogsResp.StatusCode != 404 || missingOpsResp.StatusCode != 404 || missingRunResp.StatusCode != 404 ||
		crossStackResp.StatusCode != 404 || crossLogsResp.StatusCode != 404 || crossOpsResp.StatusCode != 404 || crossRunResp.StatusCode != 404 ||
		nonMemberStackResp.StatusCode != 404 || nonMemberOpsResp.StatusCode != 404 {
		t.Fatalf("negative status check mismatch: missing=(%d,%d,%d,%d) cross=(%d,%d,%d,%d) nonMember=(%d,%d)",
			missingStackResp.StatusCode, missingLogsResp.StatusCode, missingOpsResp.StatusCode, missingRunResp.StatusCode,
			crossStackResp.StatusCode, crossLogsResp.StatusCode, crossOpsResp.StatusCode, crossRunResp.StatusCode,
			nonMemberStackResp.StatusCode, nonMemberOpsResp.StatusCode)
	}

	// Grant outsider read-only membership in main to verify viewer 403 on write/exec stack-ops endpoints.
	if r, _ := doJSON(adminClient, http.MethodPut, "/api/v1/system/environments/main/members/"+outsiderCreated.Account.ID, map[string]any{
		"level": "read",
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("grant read membership to outsider failed: status=%d", r.StatusCode)
	}

	// =========================================================================
	// Area 2: Create template v2.0.0 with newer stack-ops -> verify v1.0.0 pinning,
	//         real dual-agent status checks, modern whole-stack commands (exit 0 & exit 42),
	//         stale binding 409, and unproven/incomplete receipt -> unknown boundary.
	// =========================================================================
	tplV2Body := map[string]any{
		"version":     "2.0.0",
		"name":        tplV1.Name,
		"description": "P6-08 v2 新版本（用于验证旧堆栈固定 1.0.0 运维配置与 hasNewerOpsConfig）",
		"parameters":  tplV1Body["parameters"],
		"steps":       tplV1Body["steps"],
	}
	v2Resp, v2Raw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/templates/"+tplV1.ID+"/versions", tplV2Body, map[string]string{"Idempotency-Key": "p608-tpl-v2"})
	if v2Resp.StatusCode != http.StatusCreated {
		t.Fatalf("create template 2.0.0 failed: status=%d", v2Resp.StatusCode)
	}
	var tplV2 deployapi.TemplateRecord
	if err := json.Unmarshal(v2Raw, &tplV2); err != nil || tplV2.Version != "2.0.0" {
		t.Fatalf("decode template 2.0.0 failed: %v", err)
	}
	versionsResp, versionsRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/templates/"+tplV1.ID+"/versions", nil, nil)
	if versionsResp.StatusCode != http.StatusOK || !bytes.Contains(versionsRaw, []byte(`"1.0.0"`)) || !bytes.Contains(versionsRaw, []byte(`"2.0.0"`)) {
		t.Fatalf("GET /deploy/templates/%s/versions failed: status=%d", tplV1.ID, versionsResp.StatusCode)
	}
	if r, _ := doJSON(adminClient, http.MethodPut, "/api/v1/environments/main/deploy/templates/"+tplV1.ID+"/stack-ops", map[string]any{
		"templateVersion": "2.0.0",
		"commands": []map[string]any{{
			"commandName": "v2-only-cmd", "scriptId": reloadScript.ID, "execUser": currentUser.Username,
			"paramMappings": map[string]string{"ZONE": "${envTag}", "STACK_ID": "${stackId}"}, "timeoutSeconds": 60,
		}},
		"statusChecks": []map[string]any{},
	}, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("save template 2.0.0 stack-ops failed: status=%d", r.StatusCode)
	}

	opsViewResp1, opsViewRaw1 := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops", nil, nil)
	if opsViewResp1.StatusCode != http.StatusOK {
		t.Fatalf("GET /ops before check failed: status=%d", opsViewResp1.StatusCode)
	}
	var opsView1 map[string]any
	if err := json.Unmarshal(opsViewRaw1, &opsView1); err != nil {
		t.Fatal(err)
	}
	cmdBinding, _ := opsView1["commandBinding"].(string)
	chkBinding, _ := opsView1["checkBinding"].(string)
	if opsView1["templateVersion"] != "1.0.0" || opsView1["hasNewerOpsConfig"] != true ||
		opsView1["bindingState"] != "verified" || opsView1["commandExecutionAvailable"] != true ||
		len(cmdBinding) != 64 || len(chkBinding) != 64 || cmdBinding == chkBinding ||
		bytes.Contains(opsViewRaw1, []byte("v2-only-cmd")) {
		t.Fatalf("stack /ops version pinning or binding check failed")
	}
	cmdTargets, _ := opsView1["commandTargets"].([]any)
	if len(cmdTargets) != 2 {
		t.Fatalf("expected 2 proven hiops-agent commandTargets, got %d", len(cmdTargets))
	}

	// Execute real dual-agent fixed-version status checks (tcp + http + registered script).
	chkResp, chkRaw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops/status/check", map[string]any{
		"expectedBinding":       chkBinding,
		"expectedCheckSequence": 0,
	}, nil)
	if chkResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /ops/status/check failed: status=%d", chkResp.StatusCode)
	}
	var chkResult struct {
		StackID       string `json:"stackId"`
		CheckSequence int64  `json:"checkSequence"`
		CheckState    string `json:"checkState"`
		Verdict       string `json:"verdict"`
		Results       []struct {
			TargetHost string `json:"targetHost"`
			CheckName  string `json:"checkName"`
			CheckType  string `json:"checkType"`
			Verdict    string `json:"verdict"`
			CheckedAt  string `json:"checkedAt"`
		} `json:"results"`
	}
	if err := json.Unmarshal(chkRaw, &chkResult); err != nil || chkResult.CheckSequence != 1 ||
		chkResult.CheckState != "complete" || chkResult.Verdict != "passed" || len(chkResult.Results) != 6 {
		t.Fatalf("status check result unexpected: seq=%d state=%s verdict=%s count=%d", chkResult.CheckSequence, chkResult.CheckState, chkResult.Verdict, len(chkResult.Results))
	}
	for _, r := range chkResult.Results {
		if r.Verdict != "passed" || r.CheckedAt == "" {
			t.Fatalf("status check member result not passed: host=%s type=%s verdict=%s", r.TargetHost, r.CheckType, r.Verdict)
		}
	}
	opsViewResp2, opsViewRaw2 := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops", nil, nil)
	if opsViewResp2.StatusCode != http.StatusOK ||
		!bytes.Contains(opsViewRaw2, []byte(`"serviceStatus":"normal"`)) ||
		!bytes.Contains(opsViewRaw2, []byte(`"runningStatus":"running"`)) {
		t.Fatalf("GET /ops after check did not reflect normal/running status: status=%d", opsViewResp2.StatusCode)
	}

	// Execute modern whole-stack command "reload" (exit 0 on BOTH real hiops-agent nodes).
	pollCommandJob := func(cmdName, jobID string) (stackops.StackCommandJob, []byte) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			r, b := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops/commands/"+cmdName+"/jobs/"+jobID, nil, nil)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("GET stack command job %s/%s failed: status=%d", cmdName, jobID, r.StatusCode)
			}
			var job stackops.StackCommandJob
			if err := json.Unmarshal(b, &job); err != nil {
				t.Fatal(err)
			}
			if job.Status != "queued" && job.Status != "running" {
				return job, b
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for stack command %s job %s (status=%s)", cmdName, jobID, job.Status)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	reloadRunResp, reloadRunRaw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops/commands/reload/run", map[string]any{
		"expectedBinding": cmdBinding,
	}, nil)
	if reloadRunResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /ops/commands/reload/run failed: status=%d", reloadRunResp.StatusCode)
	}
	var reloadAck stackops.DeployStackOpsCommandRunResponse
	if err := json.Unmarshal(reloadRunRaw, &reloadAck); err != nil || reloadAck.JobID == "" || len(reloadAck.Receipts) != 2 {
		t.Fatalf("decode reload run ack failed: err=%v receipts=%d", err, len(reloadAck.Receipts))
	}
	reloadJob, reloadJobRaw := pollCommandJob("reload", reloadAck.JobID)
	if reloadJob.Status != "success" || reloadJob.FinishedAt == "" || len(reloadJob.Targets) != 2 {
		t.Fatalf("reload job unexpected: status=%s targets=%d", reloadJob.Status, len(reloadJob.Targets))
	}
	for _, tgt := range reloadJob.Targets {
		if tgt.Status != "success" || tgt.ExitCode == nil || *tgt.ExitCode != 0 || tgt.FinishedAt == "" || tgt.Diagnostic != "" {
			t.Fatalf("reload target %s unexpected: status=%s exit=%v diag=%q", tgt.HostName, tgt.Status, tgt.ExitCode, tgt.Diagnostic)
		}
	}

	// Execute modern whole-stack command "fail-check" (exit 42 on BOTH real hiops-agent nodes).
	failRunResp, failRunRaw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops/commands/fail-check/run", map[string]any{
		"expectedBinding": cmdBinding,
	}, nil)
	if failRunResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /ops/commands/fail-check/run failed: status=%d", failRunResp.StatusCode)
	}
	var failAck stackops.DeployStackOpsCommandRunResponse
	if err := json.Unmarshal(failRunRaw, &failAck); err != nil || failAck.JobID == "" || len(failAck.Receipts) != 2 {
		t.Fatalf("decode fail-check run ack failed: err=%v receipts=%d", err, len(failAck.Receipts))
	}
	failJob, failJobRaw := pollCommandJob("fail-check", failAck.JobID)
	if failJob.Status != "fail" || failJob.FinishedAt == "" || len(failJob.Targets) != 2 {
		t.Fatalf("fail-check job unexpected: status=%s targets=%d", failJob.Status, len(failJob.Targets))
	}
	for _, tgt := range failJob.Targets {
		if tgt.Status != "fail" || tgt.ExitCode == nil || *tgt.ExitCode != 42 || tgt.FinishedAt == "" || tgt.Diagnostic != "已登记脚本非零退出" {
			t.Fatalf("fail-check target %s unexpected: status=%s exit=%v diag=%q", tgt.HostName, tgt.Status, tgt.ExitCode, tgt.Diagnostic)
		}
	}

	// Verify stale expectedBinding is rejected with 409 and zero extra ops_jobs rows.
	var jobsBefore int
	if err := mainEnvSrv.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM ops_jobs`).Scan(&jobsBefore); err != nil {
		t.Fatal(err)
	}
	staleResp, _ := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops/commands/reload/run", map[string]any{
		"expectedBinding": strings.Repeat("0", 64),
	}, nil)
	var jobsAfter int
	if err := mainEnvSrv.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM ops_jobs`).Scan(&jobsAfter); err != nil {
		t.Fatal(err)
	}
	if staleResp.StatusCode != http.StatusConflict || jobsAfter != jobsBefore {
		t.Fatalf("stale commandBinding check failed: status=%d jobsBefore=%d jobsAfter=%d", staleResp.StatusCode, jobsBefore, jobsAfter)
	}

	// Verify read-only member (viewer) is rejected 403 on stack-ops command run & status check trigger.
	viewerCmdResp, _ := doJSON(outsiderClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops/commands/reload/run", map[string]any{
		"expectedBinding": cmdBinding,
	}, nil)
	viewerChkResp, _ := doJSON(outsiderClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops/status/check", map[string]any{
		"expectedBinding": chkBinding, "expectedCheckSequence": 1,
	}, nil)
	if viewerCmdResp.StatusCode != http.StatusForbidden || viewerChkResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected viewer 403 on stack-ops exec, got cmd=%d check=%d", viewerCmdResp.StatusCode, viewerChkResp.StatusCode)
	}

	// Verify unproven/incomplete receipt boundary: wipe success boolean on one target's receipt in isolated DB
	// and prove GET /jobs/{jobId} reports status="unknown", empty finishedAt, nil exitCode, closed-set diagnostic.
	if _, err := mainEnvSrv.DB.ExecContext(t.Context(), `UPDATE ops_basic_targets SET receipt='{}'::jsonb WHERE id=$1`, failJob.Targets[0].TargetID); err != nil {
		t.Fatal(err)
	}
	unprovenResp, unprovenRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+primaryStack.ID+"/ops/commands/fail-check/jobs/"+failAck.JobID, nil, nil)
	if unprovenResp.StatusCode != http.StatusOK {
		t.Fatalf("GET unproven command job failed: status=%d", unprovenResp.StatusCode)
	}
	var unprovenJob stackops.StackCommandJob
	if err := json.Unmarshal(unprovenRaw, &unprovenJob); err != nil {
		t.Fatal(err)
	}
	if unprovenJob.Status != "unknown" || unprovenJob.FinishedAt != "" || len(unprovenJob.Targets) != 2 ||
		unprovenJob.Targets[0].Status != "unknown" || unprovenJob.Targets[0].FinishedAt != "" ||
		unprovenJob.Targets[0].ExitCode != nil || unprovenJob.Targets[0].Diagnostic != "未收到可核验的节点执行回执" ||
		unprovenJob.Targets[1].Status != "fail" || unprovenJob.Targets[1].ExitCode == nil || *unprovenJob.Targets[1].ExitCode != 42 {
		t.Fatalf("unproven receipt projection mismatch: status=%s t0=(%s,%v) t1=(%s,%v)",
			unprovenJob.Status, unprovenJob.Targets[0].Status, unprovenJob.Targets[0].ExitCode, unprovenJob.Targets[1].Status, unprovenJob.Targets[1].ExitCode)
	}

	// =========================================================================
	// Area 3: Controlled HTTPS sendAPI response mismatch -> failed + no-replay 409
	// =========================================================================
	mismatchTplResp, mismatchTplRaw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/templates", map[string]any{
		"name":    "p608-api-mismatch",
		"version": "1.0.0",
		"steps": []map[string]any{{
			"key": "invoke-mismatch", "type": "sendAPI", "name": "受控接口响应不匹配检查",
			"config": map[string]any{
				"apiUrl":       apiReceiver.URL + "/v1/p608/mismatch-hook",
				"apiType":      "POST",
				"bodyFormat":   "json",
				"bodyFields":   []map[string]any{{"key": "probe", "type": "string", "value": "mismatch"}},
				"successCode":  "200",
				"successTexts": []string{"accepted"},
			},
		}},
	}, nil)
	if mismatchTplResp.StatusCode != http.StatusCreated {
		t.Fatalf("create mismatch template failed: status=%d", mismatchTplResp.StatusCode)
	}
	var mismatchTpl deployapi.TemplateRecord
	if err := json.Unmarshal(mismatchTplRaw, &mismatchTpl); err != nil || mismatchTpl.ID == "" {
		t.Fatal("decode mismatch template failed")
	}
	mmStackResp, mmStackRaw := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks", map[string]any{
		"name":            "p608-api-mismatch-stack",
		"templateId":      mismatchTpl.ID,
		"templateVersion": "1.0.0",
		"serviceName":     "p608-api-check",
	}, map[string]string{"Idempotency-Key": "p608-mismatch-stack-create"})
	if mmStackResp.StatusCode != http.StatusAccepted {
		t.Fatalf("create mismatch stack failed: status=%d", mmStackResp.StatusCode)
	}
	var mmStack deployapi.StackRecord
	if err := json.Unmarshal(mmStackRaw, &mmStack); err != nil || mmStack.ID == "" || mmStack.ExecutionRunID == "" {
		t.Fatal("decode mismatch stack failed")
	}
	mmFinalRun := waitRunTerminal("main", mmStack.ExecutionRunID)
	if mmFinalRun.Status != execution.StatusFailed || mismatchHits.Load() != 1 {
		t.Fatalf("expected mismatch run failed with 1 hit, got status=%s hits=%d", mmFinalRun.Status, mismatchHits.Load())
	}
	mmDetailResp, mmDetailRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/deploy/stacks/"+mmStack.ID, nil, nil)
	if mmDetailResp.StatusCode != http.StatusOK || !bytes.Contains(mmDetailRaw, []byte(`"httpStatus":200`)) || !bytes.Contains(mmDetailRaw, []byte(`"state":"failed"`)) {
		t.Fatalf("mismatch stack detail unexpected: status=%d", mmDetailResp.StatusCode)
	}
	// Retry on already-sent sendAPI MUST be rejected 409 with zero replay!
	mmRetryResp, _ := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks/"+mmStack.ID+"/actions/retry", map[string]any{}, nil)
	if mmRetryResp.StatusCode != http.StatusConflict || mismatchHits.Load() != 1 {
		t.Fatalf("expected mismatch sendAPI retry rejected 409 without replay: status=%d hits=%d", mmRetryResp.StatusCode, mismatchHits.Load())
	}

	// Soft-delete the API call rule (migration 193) and verify subsequent stack creation fails closed 422 with zero hits.
	delRuleResp, _ := doJSON(adminClient, http.MethodDelete, "/api/v1/environments/main/api-call-rules/"+createdRule.ID, nil, nil)
	if delRuleResp.StatusCode != http.StatusOK {
		t.Fatalf("soft-delete api-call-rule failed: status=%d", delRuleResp.StatusCode)
	}
	ruleListResp, ruleListRaw := doJSON(adminClient, http.MethodGet, "/api/v1/environments/main/api-call-rules", nil, nil)
	if ruleListResp.StatusCode != http.StatusOK || bytes.Contains(ruleListRaw, []byte(createdRule.ID)) {
		t.Fatalf("soft-deleted api-call-rule still visible in list: status=%d", ruleListResp.StatusCode)
	}
	deletedRuleStackResp, _ := doJSON(adminClient, http.MethodPost, "/api/v1/environments/main/deploy/stacks", map[string]any{
		"name":            "p608-after-rule-delete",
		"templateId":      mismatchTpl.ID,
		"templateVersion": "1.0.0",
		"serviceName":     "p608-api-check",
	}, map[string]string{"Idempotency-Key": "p608-deleted-rule-stack"})
	if deletedRuleStackResp.StatusCode != http.StatusUnprocessableEntity || mismatchHits.Load() != 1 {
		t.Fatalf("expected deleted api-call-rule stack creation rejected 422 with zero extra hits: status=%d hits=%d", deletedRuleStackResp.StatusCode, mismatchHits.Load())
	}

	apiMu.Lock()
	gotAllowedHits := allowedHits
	gotAllowedMethod := allowedMethod
	gotAllowedPath := allowedPath
	gotAllowedHMAC := allowedHMACOK
	gotAllowedIdem := allowedIdemFound
	gotAllowedKeys := append([]string(nil), allowedBodyKeys...)
	apiMu.Unlock()
	if gotAllowedHits != 1 || gotAllowedMethod != http.MethodPost || gotAllowedPath != "/v1/p608/release-hook" || !gotAllowedHMAC || !gotAllowedIdem {
		t.Fatalf("controlled HTTPS sendAPI receiver proof failed: hits=%d method=%s path=%s hmac=%v idem=%v",
			gotAllowedHits, gotAllowedMethod, gotAllowedPath, gotAllowedHMAC, gotAllowedIdem)
	}

	// Global zero-leak verification across ALL captured payloads!
	forbiddenSecrets := []string{
		adminPass, outsiderPass, outsiderCreated.TemporaryPassword, credKey, hmacSecret, deploySecret,
		nodes[0].Token, nodes[1].Token,
		upstreamPrivateToken, upstreamMismatchSecret, privateCmdStdout, privateCmdStderr, privateCheckOutput,
	}
	checkNoLeak := func(label string, payload []byte) {
		t.Helper()
		for _, sec := range forbiddenSecrets {
			if sec != "" && bytes.Contains(payload, []byte(sec)) {
				t.Fatalf("secret or private output leaked into %s", label)
			}
		}
	}
	for label, payload := range map[string][]byte{
		"ruleCreate":       ruleRaw,
		"stepTypes":        stepTypesRaw,
		"tplDetail":        tplDetailRaw,
		"tplVersions":      versionsRaw,
		"primaryExec":      execRaw,
		"primaryStack":     stackRaw,
		"stackList":        listRaw,
		"primaryStackLogs": logsRaw,
		"opsViewBefore":    opsViewRaw1,
		"statusCheck":      chkRaw,
		"opsViewAfter":     opsViewRaw2,
		"reloadRun":        reloadRunRaw,
		"reloadJob":        reloadJobRaw,
		"fail42Run":        failRunRaw,
		"fail42Job":        failJobRaw,
		"unprovenJob":      unprovenRaw,
		"mismatchDetail":   mmDetailRaw,
	} {
		checkNoLeak(label, payload)
	}

	// Optional export of reusable desensitized shared snapshot for frontend & Home alignment.
	if exportPath := strings.TrimSpace(os.Getenv("HIOPS_P608_EXPORT_SHARED_JSON")); exportPath != "" {
		listItemRaw, _ := json.Marshal(matchedListItem)
		var snap p608SharedSnapshot
		snap.SchemaVersion = "p6-08-backend-real-agent-v1"
		snap.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
		snap.Environment = "main"
		snap.PeerEnv = peerEnv.ID
		snap.Template.ID = tplV1.ID
		snap.Template.Name = tplV1.Name
		snap.Template.PinnedVersion = tplV1.Version
		snap.Template.PinnedRevision = tplV1.Revision
		snap.Template.NewerVersion = tplV2.Version
		snap.Template.NewerRevision = tplV2.Revision
		snap.Template.AttachmentID = attachmentID
		snap.Template.AttachmentName = attachmentName
		snap.Template.AttachmentSHA256 = attachmentSHA
		snap.Template.Hosts = hostNames
		snap.Template.StepKeys = []string{"distribute-cfg", "apply-svc", "notify-upstream"}
		snap.Template.Scripts.DeployApplyID = deployScript.ID
		snap.Template.Scripts.ReloadOKID = reloadScript.ID
		snap.Template.Scripts.Fail42ID = fail42Script.ID
		snap.Template.Scripts.StatusProbeID = probeScript.ID
		snap.Template.APICallRule.ID = createdRule.ID
		snap.Template.APICallRule.Name = createdRule.Name
		snap.Template.APICallRule.AuthType = createdRule.AuthType
		snap.Template.APICallRule.HasCredentials = createdRule.HasCredentials
		snap.Template.StepTypes = stepTypesRaw
		snap.Template.DetailV1 = tplDetailRaw
		snap.Template.VersionsList = versionsRaw
		snap.PrimaryStack.StackID = primaryStack.ID
		snap.PrimaryStack.ExecutionRunID = primaryStack.ExecutionRunID
		snap.PrimaryStack.Status = stackDetail.Status
		snap.PrimaryStack.DiskReadbacks = diskReadbacks
		snap.PrimaryStack.StackDetail = stackRaw
		snap.PrimaryStack.StackListItem = listItemRaw
		snap.PrimaryStack.ExecutionRun = execRaw
		snap.PrimaryStack.StackLogs = logsRaw
		snap.StackOps.ViewBeforeCheck = opsViewRaw1
		snap.StackOps.StatusCheckResult = chkRaw
		snap.StackOps.ViewAfterCheck = opsViewRaw2
		snap.StackOps.ReloadRunResponse = reloadRunRaw
		snap.StackOps.ReloadJobFinal = reloadJobRaw
		snap.StackOps.Fail42RunResponse = failRunRaw
		snap.StackOps.Fail42JobFinal = failJobRaw
		snap.StackOps.UnprovenJobSample = unprovenRaw
		snap.StackOps.StaleBindingStatus = staleResp.StatusCode
		snap.ControlledAPI.AllowedHits = gotAllowedHits
		snap.ControlledAPI.AllowedMethod = gotAllowedMethod
		snap.ControlledAPI.AllowedPath = gotAllowedPath
		snap.ControlledAPI.AllowedHMACVerified = gotAllowedHMAC
		snap.ControlledAPI.AllowedIdempotencyFound = gotAllowedIdem
		snap.ControlledAPI.AllowedBodyKeys = gotAllowedKeys
		snap.ControlledAPI.DisallowedRuleStatus = disallowedRuleResp.StatusCode
		snap.ControlledAPI.UnmatchedURLStatus = unmatchedResp.StatusCode
		snap.ControlledAPI.MismatchStackID = mmStack.ID
		snap.ControlledAPI.MismatchRunID = mmStack.ExecutionRunID
		snap.ControlledAPI.MismatchHits = int(mismatchHits.Load())
		snap.ControlledAPI.MismatchRetryStatus = mmRetryResp.StatusCode
		snap.ControlledAPI.MismatchStackDetail = mmDetailRaw
		snap.ControlledAPI.DeletedRuleCreateStatus = deletedRuleStackResp.StatusCode
		snap.ControlledAPI.DeletedRuleHitsAfter = int(mismatchHits.Load())
		snap.NegativeChecks.MissingStackDetailStatus = missingStackResp.StatusCode
		snap.NegativeChecks.MissingStackLogsStatus = missingLogsResp.StatusCode
		snap.NegativeChecks.MissingStackOpsStatus = missingOpsResp.StatusCode
		snap.NegativeChecks.MissingRunStatus = missingRunResp.StatusCode
		snap.NegativeChecks.CrossEnvStackStatus = crossStackResp.StatusCode
		snap.NegativeChecks.CrossEnvLogsStatus = crossLogsResp.StatusCode
		snap.NegativeChecks.CrossEnvOpsStatus = crossOpsResp.StatusCode
		snap.NegativeChecks.CrossEnvRunStatus = crossRunResp.StatusCode
		snap.NegativeChecks.NonMemberStackStatus = nonMemberStackResp.StatusCode
		snap.NegativeChecks.NonMemberOpsStatus = nonMemberOpsResp.StatusCode
		snap.NegativeChecks.ViewerExecCommandStatus = viewerCmdResp.StatusCode
		snap.NegativeChecks.ViewerStatusCheckStatus = viewerChkResp.StatusCode
		encoded, merr := json.MarshalIndent(snap, "", "  ")
		if merr != nil {
			t.Fatal(merr)
		}
		checkNoLeak("exportedSharedSnapshot", encoded)
		if err := os.WriteFile(exportPath, append(encoded, '\n'), 0644); err != nil {
			t.Fatalf("write exported shared snapshot failed: %v", err)
		}
		if err := os.Chmod(exportPath, 0644); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Printf("P6-08 real-agent E2E PASS: stack=%s run=%s reloadJob=%s fail42Job=%s mismatchStack=%s\n",
		primaryStack.ID, primaryStack.ExecutionRunID, reloadAck.JobID, failAck.JobID, mmStack.ID)
}
