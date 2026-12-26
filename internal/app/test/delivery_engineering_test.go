package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hiops/internal/agent"
	"hiops/internal/app"
	"sync/atomic"

	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/workflow"

	"hiops/internal/deploy/apicall"
	"hiops/internal/observe"
	"hiops/internal/store"

	delivwire "hiops/internal/delivery/wire"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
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
	scriptFile := filepath.Join(agentRoot, "smoke_check.sh")
	if err := os.WriteFile(scriptFile, []byte(scriptContent), 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(scriptContent))
	scriptDigest := hex.EncodeToString(sum[:])

	opsFile := filepath.Join(agentRoot, "registered_ops.json")
	rawOps, _ := json.Marshal([]map[string]any{{
		"application": "main",
		"environment": "staging",
		"executeUser": curUser.Username,
		"sha256":      scriptDigest,
		"scriptType":  "shell",
		"file":        scriptFile,
		"parameters":  map[string]string{"TARGET": `[a-z0-9-]+`},
	}})
	if err := os.WriteFile(opsFile, rawOps, 0600); err != nil {
		t.Fatal(err)
	}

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
			Root:           agentRoot,
			ServerURL:      api.URL,
			NodeID:         "check-node-1",
			Token:          nodeToken,
			OperationsFile: opsFile,
			PollInterval:   25 * time.Millisecond,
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

// TestMigrationV142ThreeWayPostgres verifies Migration v142 across fresh install,
// idempotent replay, and step upgrade from v141 with existing rows (开发指南「加一张表或改表」).
func TestMigrationV142ThreeWayPostgres(t *testing.T) {
	ctx := t.Context()

	// 1. Fresh install + 2. Idempotent replay.
	s, _ := projectionServer(t, Options{
		Delivery: delivwire.Options{CredentialKey: strings.Repeat("53", 32)},
	})
	envDB := mainEnvDB(t, s)
	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_services(id,service_name,service_level,app_id,template_match,deploy_timeout)
 VALUES('v142-svc','svc-v142','1','main','m-v142',7200)`); err != nil {
		t.Fatalf("insert delivery_services with deploy_timeout on fresh install: %v", err)
	}
	if _, err := envDB.ExecContext(ctx, engineering.ReliabilitySchema); err != nil {
		t.Fatalf("idempotent replay of v142 failed: %v", err)
	}
	var gotTimeout int
	if err := envDB.QueryRowContext(ctx, `SELECT deploy_timeout FROM delivery_services WHERE id='v142-svc'`).Scan(&gotTimeout); err != nil || gotTimeout != 7200 {
		t.Fatalf("v142 replay lost deploy_timeout: got %d err=%v", gotTimeout, err)
	}

	// 3. Step upgrade from v141 with pre-existing data via real New() startup.
	upgradeDB := environmentTestDB(t)
	allMigrations := schemaMigrations()
	var upTo140 []store.Migration
	var v141 store.Migration
	for _, m := range allMigrations {
		if m.Version <= 140 {
			upTo140 = append(upTo140, m)
		} else if m.Version == 141 {
			v141 = m
		}
	}
	if v141.Version != 141 {
		t.Fatal("missing migration v141")
	}
	tx140, err := upgradeDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx140, upTo140); err != nil {
		tx140.Rollback()
		t.Fatalf("apply migrations 1..140: %v", err)
	}
	if _, err := tx140.ExecContext(ctx, `INSERT INTO iam_users(id,username,name,password_hash,is_admin) VALUES('initial-admin','admin','平台管理员','dummy',true) ON CONFLICT DO NOTHING;
INSERT INTO env_environments(id,name) VALUES('main','默认环境') ON CONFLICT DO NOTHING;
INSERT INTO delivery_services(id,service_name,service_level,app_id,template_match) VALUES('pre-svc','svc-pre','1','main','m-pre');
INSERT INTO delivery_projects(id,name,version) VALUES('pre-proj','Pre','1');
INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,app_id,deploy_type,deploy_level,batch_id,status) VALUES('pre-log','pre-proj','m-pre','svc-pre','main','appDeploy','M1',1,'run');
INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor,state) VALUES('pre-run','pre-proj','singleTaskId_pre-log','deploy','M1','admin','running');
INSERT INTO delivery_engineering_items(run_id,service,position,state,inputs,receipt) VALUES('pre-run','pre-log',0,'watch','{}','{}')`); err != nil {
		tx140.Rollback()
		t.Fatalf("seed pre-v141/v142 data: %v", err)
	}
	if err := store.ApplyMigrations(ctx, tx140, []store.Migration{v141}); err != nil {
		tx140.Rollback()
		t.Fatalf("apply migration v141: %v", err)
	}
	if err := tx140.Commit(); err != nil {
		t.Fatal(err)
	}

	// Start real server -> upgrades registered env_storages from v141 to v142.
	upSrv, err := New(ctx, upgradeDB, Options{
		AdminPassword:  testEnvironmentPassword,
		EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("53", 32)},
	})
	if err != nil {
		t.Fatalf("step upgrade to v142 via New() failed: %v", err)
	}
	defer upSrv.Close()

	var schemaVer int
	if err := upgradeDB.QueryRowContext(ctx, `SELECT schema_version FROM env_storages WHERE environment_id='main'`).Scan(&schemaVer); err != nil || schemaVer < 142 {
		t.Fatalf("expected main env schema_version >= 142 after upgrade, got %d err=%v", schemaVer, err)
	}
	upEnvDB := mainEnvDB(t, upSrv)
	if _, err := upEnvDB.ExecContext(ctx, `UPDATE delivery_engineering_items SET state='unconfirmed', error_count=2, last_error='probe' WHERE run_id='pre-run' AND service='pre-log'`); err != nil {
		t.Fatalf("expected unconfirmed & error columns valid after v142 upgrade: %v", err)
	}
	var errCount int
	var svcName string
	if err := upEnvDB.QueryRowContext(ctx, `SELECT error_count FROM delivery_engineering_items WHERE run_id='pre-run' AND service='pre-log'`).Scan(&errCount); err != nil || errCount != 2 {
		t.Fatalf("unexpected error_count after v142 upgrade: %d %v", errCount, err)
	}
	if err := upEnvDB.QueryRowContext(ctx, `SELECT service_name FROM delivery_services WHERE id='pre-svc'`).Scan(&svcName); err != nil || svcName != "svc-pre" {
		t.Fatalf("pre-v142 delivery_services row lost: %q %v", svcName, err)
	}
}

// v149 created one control-plane table shared by all environments. Check the
// actual search path as well as the registry so a shadow table cannot hide it.
func checkV174Projects(t *testing.T, s *Server, envIDs ...string) {
	t.Helper()
	ctx := t.Context()
	var tableID int64
	if err := s.DB.QueryRowContext(ctx, "SELECT 'delivery_v2_projects'::regclass::oid").Scan(&tableID); err != nil {
		t.Fatal(err)
	}
	for _, envID := range envIDs {
		db, err := s.OpenEnvironmentDB(ctx, envID)
		if err != nil {
			t.Fatal(err)
		}
		var version int
		var visibleID int64
		var hasPause bool
		err = db.QueryRowContext(ctx, `SELECT schema_version, 'delivery_v2_projects'::regclass::oid,
 EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid='delivery_v2_projects'::regclass
         AND attname='pause_after_services' AND NOT attisdropped)
 FROM env_storages WHERE environment_id=$1 AND namespace=current_schema()`, envID).Scan(&version, &visibleID, &hasPause)
		if err != nil || hasPause || visibleID != tableID || version < 174 {
			t.Fatalf("env %s: version=%d pause_after_services=%t shared=%t err=%v", envID, version, hasPause, visibleID == tableID, err)
		}
	}
}

func TestMigrationV174FreshInstallPostgres(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	checkV174Projects(t, s, "main")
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

func TestMigrationV174ReplayPostgres(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	ctx := t.Context()
	migrations := app.SchemaMigrations()
	i := slices.IndexFunc(migrations, func(m store.Migration) bool { return m.Version == 174 })
	if i < 0 || migrations[i].PerEnvironment {
		t.Fatal("expected control-plane migration 174")
	}
	// Replay the DDL itself too. The normal runner skips recorded versions.
	if _, err := s.DB.ExecContext(ctx, migrations[i].DDL); err != nil {
		t.Fatal(err)
	}
	if err := app.MigrateSchema(ctx, s.DB, "main"); err != nil {
		t.Fatal(err)
	}
	var checksum string
	err := s.DB.QueryRowContext(ctx, "SELECT checksum FROM store_schema_versions WHERE version=174").Scan(&checksum)
	if err != nil || checksum != store.TokenDigest(migrations[i].DDL) {
		t.Fatalf("v174 checksum=%q err=%v", checksum, err)
	}
	checkV174Projects(t, s, "main")
}

func TestMigrationV174UpgradeFrom173Postgres(t *testing.T) {
	ctx := t.Context()
	db := environmentTestDB(t)
	migrations := app.SchemaMigrations()
	last := slices.IndexFunc(migrations, func(m store.Migration) bool { return m.Version == 173 })
	if last < 0 {
		t.Fatal("missing v173")
	}
	// Install both the control plane and a registered environment at v173.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := store.ApplyMigrations(ctx, tx, migrations[:last+1]); err != nil {
		t.Fatal(err)
	}
	var base string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&base); err != nil {
		t.Fatal(err)
	}
	ns := environmentNamespace(base, "before")
	if _, err := tx.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(ns)); err != nil {
		t.Fatal(err)
	}
	if err := store.WithEnvironmentTables(ctx, tx, ns, func() error {
		for _, m := range migrations[:last+1] {
			if m.PerEnvironment {
				if _, err := tx.ExecContext(ctx, m.DDL); err != nil {
					return fmt.Errorf("environment migration %d: %w", m.Version, err)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO env_environments(id,name) VALUES('before','升级前环境');
INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,selected_services,force_reinstall_services,
 pause_after_services,description,plan_digest,plan_frozen,created_by)
VALUES('old','before','升级样本','sample-erp','deploy','stopped','["svc-a","svc-b"]','["svc-b"]',
 '["svc-a"]','保留说明','digest',true,'operator');
INSERT INTO delivery_k8s_manifest_revisions(id,env_id,service_name,revision,status,content,content_sha256)
VALUES('rev-1','before','svc-a',1,'active','kind: ConfigMap',encode(sha256('kind: ConfigMap'::bytea),'hex'));
INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,target_kind,action,manifest_revision_id)
VALUES('item','old','before','svc-a','svc-a','container','install','rev-1');
INSERT INTO delivery_v2_events(project_id,env_id,event_type,message) VALUES('old','before','project.created','保留事件');
CREATE VIEW depends_on_pause AS SELECT pause_after_services FROM delivery_v2_projects`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO env_storages(environment_id,namespace,schema_version) VALUES('before',$1,173)", ns); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		var data string
		err := db.QueryRowContext(ctx, `SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(p)-'pause_after_services' ORDER BY id) FROM delivery_v2_projects p),
 (SELECT jsonb_agg(to_jsonb(i)-'template_version'-'plan_issue' ORDER BY id) FROM delivery_v2_plan_items i),
 (SELECT jsonb_agg(r ORDER BY id) FROM delivery_k8s_manifest_revisions r),
 (SELECT jsonb_agg(e ORDER BY seq) FROM delivery_v2_events e),
 (SELECT jsonb_agg(v ORDER BY version) FROM store_schema_versions v WHERE version<=173))::text`).Scan(&data)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := snapshot()
	// A dependency must abort the upgrade without cascading or advancing the version.
	if err := app.MigrateSchema(ctx, db, "main"); err == nil || !strings.Contains(err.Error(), "174") {
		t.Fatalf("expected migration 174 to reject a dependent view, got %v", err)
	}
	var intact bool
	err = db.QueryRowContext(ctx, `SELECT (SELECT max(version) FROM store_schema_versions)=173
 AND (SELECT schema_version FROM env_storages WHERE environment_id='before')=173
 AND (SELECT pause_after_services FROM depends_on_pause)='["svc-a"]'::jsonb`).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("rollback failed to preserve the v173 data and version: %v", err)
	}
	if _, err := db.ExecContext(ctx, "DROP VIEW depends_on_pause"); err != nil {
		t.Fatal(err)
	}
	if err := app.MigrateSchema(ctx, db, "main"); err != nil {
		t.Fatal(err)
	}
	if snapshot() != before {
		t.Fatal("upgrade changed other project fields, plan items, manifest revisions, events or published migration records")
	}
	// v181 adds a column to plans that predate version snapshots.
	// Check the original row separately: a missing row or NULL must fail.
	var emptyVersion bool
	if err := db.QueryRowContext(ctx, `SELECT template_version IS NOT NULL AND template_version=''
 FROM delivery_v2_plan_items WHERE id='item' AND project_id='old' AND env_id='before'`).Scan(&emptyVersion); err != nil || !emptyVersion {
		t.Fatalf("expected the original plan item with an empty template_version after upgrade: %v", err)
	}
	// Verify propagation before New or OpenEnvironmentDB can upgrade storage on demand.
	var version int
	if err := db.QueryRowContext(ctx, "SELECT schema_version FROM env_storages WHERE environment_id='before'").Scan(&version); err != nil || version < 174 {
		t.Fatalf("registered environment version=%d err=%v", version, err)
	}
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	newEnv := createProjectionEnvironment(t, h, admin, "升级后环境")
	checkV174Projects(t, s, "before", "main", newEnv)
	var old workflow.Project
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/before/delivery/projects/old", nil, admin, http.StatusOK, &old)
	if old.Status != workflow.StatusStopped || !old.PlanFrozen || len(old.PlanItems) != 1 || old.PlanItems[0].ManifestRevisionID != "rev-1" {
		t.Fatal("upgraded project lost its stopped state, frozen plan or manifest revision")
	}
	basePath := "/api/v1/environments/" + newEnv + "/delivery/projects"
	identityRequest(t, h, http.MethodGet, basePath+"/old", nil, admin, http.StatusNotFound, nil)
	var project workflow.Project
	identityRequest(t, h, http.MethodPost, basePath, map[string]any{
		"name": "升级样本", "product": "sample-erp", "scenario": workflow.ScenarioDialingTest,
		"description": "新建", "selectedServices": []string{"svc-a"},
	}, admin, http.StatusCreated, &project)
	path := basePath + "/" + project.ID
	identityRequest(t, h, http.MethodPatch, path, map[string]string{"description": "已编辑"}, admin, http.StatusOK, nil)
	var detail workflow.Project
	identityRequest(t, h, http.MethodGet, path, nil, admin, http.StatusOK, &detail)
	if project.Description != "新建" || detail.ID != project.ID || detail.EnvID != newEnv ||
		detail.Description != "已编辑" || !slices.Equal(detail.SelectedServices, []string{"svc-a"}) {
		t.Fatal("project configuration did not round-trip in the new environment")
	}
}
