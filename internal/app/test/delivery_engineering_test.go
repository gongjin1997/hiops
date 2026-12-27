package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hiops/internal/agent"
	"sync/atomic"

	"hiops/internal/deploy/apicall"
	"hiops/internal/observe"
	"hiops/internal/store"

	delivwire "hiops/internal/delivery/wire"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A release-mode service whose bound release cannot be registered fails with the release's own
// reason, and duplicate or padded node IDs in the binding are tidied instead of breaking it.
func TestServiceChecksWithRealAgent(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()

	// Start local HTTP health service & TCP listener (zero external services).
	var healthy atomic.Bool
	healthy.Store(true)
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("not-ready"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","service":"checkout"}`))
	}))
	defer healthSrv.Close()

	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close()
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	tcpPort := tcpLn.Addr().(*net.TCPAddr).Port

	// Server configured with ZERO external providers (no Dialing, no IaCProvider).
	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      delivwire.Options{CredentialKey: strings.Repeat("8c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	h := s.Handler(nil)
	api := httptest.NewServer(h)
	defer api.Close()

	admin := loginProjectionUser(t, h, "admin")

	// Register an ops script in ops_script_t and register it on the local real hiops-agent.
	curUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	agentRoot := t.TempDir()
	if err := os.Chmod(agentRoot, 0700); err != nil {
		t.Fatal(err)
	}
	scriptContent := "#!/bin/sh\necho \"smoke-passed-$TARGET\"\nexit 0\n"
	sum := sha256.Sum256([]byte(scriptContent))
	scriptDigest := hex.EncodeToString(sum[:])

	if _, err := envDB.Exec(`INSERT INTO ops_scripts(id,appid,script_name,script_desc,type,content,sha256,execute_user,param_rules,script_status,parameters,grade,created_by,created_date,approved_by,approved_at)
 VALUES('chk-script-1','main','checkout-smoke','调测脚本','shell',$1,$2,$3,'{"TARGET":"[a-z0-9-]+"}'::jsonb,'approved','[{"key":"TARGET","desc":"目标"}]','ordinary','initial-admin',now(),'initial-admin',now())`, scriptContent, scriptDigest, curUser.Username); err != nil {
		t.Fatal(err)
	}

	// Enroll a real hiops-agent node.
	nodeToken := "svc-check-agent-token-0123456789abcdef"
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash)
 VALUES('check-node-1','main','app-node-1','127.0.0.1','staging',$1)`, tokenDigest(nodeToken)); err != nil {
		t.Fatal(err)
	}
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx, agent.Options{
			Root:         agentRoot,
			ServerURL:    api.URL,
			NodeID:       "check-node-1",
			Token:        nodeToken,
			PollInterval: 25 * time.Millisecond,
		})
	}()
	defer func() {
		stopAgent()
		<-agentDone
	}()

	// Use the current process's comm for a deterministic live process check on this Linux host.
	selfCommBytes, err := os.ReadFile("/proc/" + strconv.Itoa(os.Getpid()) + "/comm")
	if err != nil {
		t.Fatal(err)
	}
	// Platform HTTP and TCP checks reach only allowed addresses.
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict": true, "outboundAllowlist": []string{"127.0.0.1"},
	}, admin, http.StatusOK, nil)

	const checks = "/api/v1/environments/main/checks"
	node := []string{"app-node-1"}
	zero := 0
	ids := map[string]string{}
	for _, def := range []observe.CheckDefinition{
		{Name: "平台HTTP", CheckType: observe.CheckTypeHTTP, Executor: observe.ExecutorPlatform,
			Config: observe.CheckConfig{Method: "GET", URL: healthSrv.URL + "/healthz", ExpectStatusMin: 200, ExpectStatusMax: 299, ExpectBodyContains: "checkout"}},
		{Name: "平台TCP", CheckType: observe.CheckTypeTCP, Executor: observe.ExecutorPlatform, Config: observe.CheckConfig{Host: "127.0.0.1", Port: tcpPort}},
		{Name: "节点进程", CheckType: observe.CheckTypeProcess, Executor: observe.ExecutorNode,
			Config: observe.CheckConfig{ProcessName: strings.TrimSpace(string(selfCommBytes)), MinInstances: 1, TargetHosts: node}},
		{Name: "节点HTTP", CheckType: observe.CheckTypeHTTP, Executor: observe.ExecutorNode,
			Config: observe.CheckConfig{Method: "GET", URL: healthSrv.URL + "/healthz", ExpectStatusMin: 200, ExpectStatusMax: 299, ExpectBodyContains: "ok", TargetHosts: node}},
		{Name: "节点登记脚本", CheckType: observe.CheckTypeScript, Executor: observe.ExecutorNode,
			Config: observe.CheckConfig{ScriptID: "chk-script-1", ExecuteUser: curUser.Username, ScriptArgs: map[string]string{"TARGET": "checkout"}, ExpectExitCode: &zero, TargetHosts: node}},
	} {
		def.ScopeType, def.ScopeID, def.Stage = observe.ScopeService, "checkout", "test"
		def.Attempts, def.TimeoutSeconds, def.PassThresholdPercent = 1, 10, 100
		var created struct{ ID string }
		identityRequest(t, h, http.MethodPost, checks, def, admin, http.StatusCreated, &created)
		ids[def.Name] = created.ID
	}
	run := func(name, want string) observe.CheckRun {
		t.Helper()
		var out observe.CheckRun
		identityRequest(t, h, http.MethodPost, checks+"/"+ids[name]+"/run", map[string]any{}, admin, http.StatusOK, &out)
		if out.Status != want || len(out.Results) != 1 {
			t.Fatalf("%s: got %+v, want %s", name, out, want)
		}
		return out
	}
	for name := range ids {
		got := run(name, observe.VerdictPassed)
		if raw, _ := json.Marshal(got); name == "节点登记脚本" && !strings.Contains(string(raw), "smoke-passed-checkout") {
			t.Fatalf("the script output is missing: %s", raw)
		}
	}
	var passed int
	if err := db.QueryRow(`SELECT count(*) FROM observe_check_results WHERE verdict='passed'`).Scan(&passed); err != nil || passed != len(ids) {
		t.Fatalf("recorded passed results: %d, want %d: %v", passed, len(ids), err)
	}

	// The service stops answering: the platform and the node both say so.
	healthy.Store(false)
	run("平台HTTP", observe.VerdictFailed)
	run("节点HTTP", observe.VerdictFailed)
}

func TestServiceChecksReportHostsWithoutAgent(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()
	credKey := strings.Repeat("6d", 32)

	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close()
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	tcpPort := tcpLn.Addr().(*net.TCPAddr).Port

	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      delivwire.Options{CredentialKey: credKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mainSrv := mainEnvServer(t, s)
	envDB := mainSrv.DB
	h := s.Handler(nil)
	api := httptest.NewServer(h)
	defer api.Close()
	admin := loginProjectionUser(t, h, "admin")

	// One host has hiops-agent, the other is only a registered asset.
	const (
		agentNodeID = "mix-chk-agent-1"
		agentHost   = "mix-agent-host"
		agentToken  = "mix-check-agent-token-0123456789abcdef"
		bareHost    = "mix-bare-host"
	)
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash)
 VALUES($1,'main',$2,'127.0.0.1','staging',$3)`, agentNodeID, agentHost, tokenDigest(agentToken)); err != nil {
		t.Fatal(err)
	}
	seedHostAsset(t, s, "main", "asset-mix-chk-bare", bareHost, "10.33.0.20")

	agentRoot := t.TempDir()
	if err := os.Chmod(agentRoot, 0700); err != nil {
		t.Fatal(err)
	}
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx, agent.Options{
			Root:         agentRoot,
			ServerURL:    api.URL,
			NodeID:       agentNodeID,
			Token:        agentToken,
			PollInterval: 25 * time.Millisecond,
		})
	}()
	defer func() {
		stopAgent()
		<-agentDone
	}()

	const noAgent = "主机没有接入 hiops-agent，不能执行检查"

	// 1. The host with an agent runs the TCP check; the other one gets a clear failure.
	var createdTCP map[string]any
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks", map[string]any{
		"name":           "两台主机的TCP检查",
		"scopeType":      observe.ScopeService,
		"scopeId":        "mix-svc-1",
		"stage":          "start",
		"checkType":      observe.CheckTypeTCP,
		"executor":       observe.ExecutorNode,
		"timeoutSeconds": 10,
		"attempts":       1,
		"config": map[string]any{
			"host":        "127.0.0.1",
			"port":        tcpPort,
			"targetHosts": []string{agentHost, bareHost},
		},
	}, admin, http.StatusCreated, &createdTCP)
	tcpCheckID := createdTCP["id"].(string)

	var mixedRun struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Results []struct {
			TargetHost string `json:"targetHost"`
			Verdict    string `json:"verdict"`
			Message    string `json:"message"`
		} `json:"results"`
	}
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks/"+tcpCheckID+"/run", map[string]any{}, admin, http.StatusOK, &mixedRun)
	if len(mixedRun.Results) != 2 {
		t.Fatalf("expected 2 results (one per host), got %+v", mixedRun)
	}
	gotByHost := map[string]struct{ verdict, msg string }{}
	for _, r := range mixedRun.Results {
		gotByHost[r.TargetHost] = struct{ verdict, msg string }{r.Verdict, r.Message}
	}
	if gotByHost[agentHost].verdict != observe.VerdictPassed {
		t.Fatalf("expected hiops-agent host %s to pass via Dispatch, got %+v", agentHost, gotByHost[agentHost])
	}
	if gotByHost[bareHost].verdict != observe.VerdictFailed || gotByHost[bareHost].msg != noAgent {
		t.Fatalf("expected host %s to report %q, got %+v", bareHost, noAgent, gotByHost[bareHost])
	}

	// A registered node that never polls must not turn a completed sibling
	// into a timeout at the end of the synchronous wait.
	t.Run("keep completed receipts when another agent does not reply", func(t *testing.T) {
		const waitingHost = "mix-waiting-host"
		if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash)
 VALUES('mix-check-waiting','main',$1,'192.0.2.31','staging','enrolled')`, waitingHost); err != nil {
			t.Fatal(err)
		}
		var partial observe.CheckRun
		identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks/"+tcpCheckID+"/run",
			map[string]any{"targetHosts": []string{waitingHost, agentHost}}, admin, http.StatusOK, &partial)
		verdicts := make(map[string]string)
		for _, r := range partial.Results {
			verdicts[r.TargetHost] = r.Verdict
		}
		if len(partial.Results) != 2 || verdicts[agentHost] != observe.VerdictPassed || verdicts[waitingHost] != observe.VerdictTimeout {
			t.Fatalf("lost completed result at timeout: %v", verdicts)
		}
		var passed, timedOut int
		if err := db.QueryRow(`SELECT count(*) FILTER (WHERE target_host=$2 AND verdict='passed'),
 count(*) FILTER (WHERE target_host=$3 AND verdict='timeout') FROM observe_check_results WHERE run_id=$1`,
			partial.ID, agentHost, waitingHost).Scan(&passed, &timedOut); err != nil || passed != 1 || timedOut != 1 {
			t.Fatalf("persisted partial results: passed=%d timeout=%d err=%v", passed, timedOut, err)
		}
	})

	// 2. A node check without hosts does not run; it says that it still needs them.
	var noHosts struct{ ID string }
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks", map[string]any{
		"name": "没有选主机的节点检查", "scopeType": observe.ScopeService, "scopeId": "mix-svc-1", "stage": "start",
		"checkType": observe.CheckTypeTCP, "executor": observe.ExecutorNode, "timeoutSeconds": 5, "attempts": 1,
		"config": map[string]any{"host": "127.0.0.1", "port": tcpPort},
	}, admin, http.StatusCreated, &noHosts)
	var pending observe.CheckRun
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks/"+noHosts.ID+"/run", map[string]any{}, admin, http.StatusOK, &pending)
	if len(pending.Results) != 1 || pending.Results[0].Verdict != observe.VerdictPendingConfig || pending.Results[0].Message != "节点上的检查还没有选择主机" {
		t.Fatalf("a node check without hosts: %+v", pending)
	}

	// 3. An approved script check queues the host with an agent and fails the other one at once.
	scriptBody := "#!/bin/sh\necho mix-script-ok\n"
	scriptDigest := releaseHash([]byte(scriptBody))
	if _, err := envDB.Exec(`INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,execute_user,script_status,approved_by,approved_at)
 VALUES('mix-chk-script','main','混合检查脚本','shell',$1,$2,'root','approved','initial-admin',now())`, scriptBody, scriptDigest); err != nil {
		t.Fatal(err)
	}
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	zero := 0
	scriptDef := observe.CheckDefinition{
		ID: "chk-mix-script", Name: "混合脚本检查", CheckType: observe.CheckTypeScript, Executor: observe.ExecutorNode, TimeoutSeconds: 15,
		Config: observe.CheckConfig{ScriptID: "mix-chk-script", ExecuteUser: "root", ExpectExitCode: &zero, TargetHosts: []string{agentHost, bareHost}},
	}
	targets, err := mainSrv.EngineeringService().ResolveNodeCheckTargets(ctx, tx, "main", scriptDef.Config.TargetHosts)
	if err != nil {
		t.Fatalf("resolveNodeCheckTargets failed: %v", err)
	}
	spec, err := mainSrv.EngineeringService().BuildServiceCheckWork(ctx, tx, "main", scriptDef)
	if err != nil {
		t.Fatalf("buildServiceCheckWork failed: %v", err)
	}
	dispatched, immediate, err := mainSrv.EngineeringService().DispatchNodeServiceCheckTx(ctx, tx, "main", "main", "initial-admin", "run-mix-script", scriptDef, spec, targets, 1)
	if err != nil {
		t.Fatalf("dispatchNodeServiceCheckTx failed: %v", err)
	}
	if len(dispatched) != 1 || len(immediate) != 1 || immediate[0].TargetHost != bareHost || immediate[0].Message != noAgent {
		t.Fatalf("expected 1 queued job and 1 immediate failure, got dispatched=%+v immediate=%+v", dispatched, immediate)
	}
	var queued string
	if err := tx.QueryRow(`SELECT string_agg(node_name,',') FROM ops_basic_targets WHERE job=$1`, dispatched[0].JobID).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != agentHost {
		t.Fatalf("expected only the agent host to be queued, got %s", queued)
	}
}

func TestAPICallRuleAddressIsNormalized(t *testing.T) {
	_, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	var rule apicall.APICallRule
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name": "example-host-rule", "httpsPrefix": "HTTPS://API.Example.COM:443/", "authType": apicall.AuthTypeBearer,
		"credentials": map[string]any{"token": "demo-bearer-token"},
	}, admin, http.StatusCreated, &rule)
	if rule.HTTPSPrefix != "https://api.example.com" {
		t.Fatalf("expected normalized prefix https://api.example.com, got %q", rule.HTTPSPrefix)
	}
}

func TestFreshInstallHasNoOldObjectNamesPostgres(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	var retired int
	err := s.DB.QueryRowContext(t.Context(), `WITH scopes AS (
 SELECT oid FROM pg_namespace WHERE nspname=current_schema() OR nspname IN (SELECT namespace FROM env_storages)
), objects AS (
 SELECT relname AS name FROM pg_class WHERE relnamespace IN (SELECT oid FROM scopes)
 UNION ALL SELECT proname FROM pg_proc WHERE pronamespace IN (SELECT oid FROM scopes)
 UNION ALL SELECT tgname FROM pg_trigger JOIN pg_class ON tgrelid=pg_class.oid
 WHERE NOT tgisinternal AND relnamespace IN (SELECT oid FROM scopes)
)
SELECT count(*) FROM objects WHERE name ~ $1`, "^("+store.BootstrapTablePrefix+"|legacy_|relay_)").Scan(&retired)
	if err != nil || retired != 0 {
		t.Fatalf("objects with old prefixes=%d err=%v", retired, err)
	}
}
