package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/store"
)

func TestEngineeringServiceChecksWithRealAgentNoExternalServices(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()

	// Start local HTTP health service & TCP listener (zero external services).
	healthy := true
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy {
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
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("8c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	api := httptest.NewServer(h)
	defer api.Close()

	admin := loginProjectionUser(t, h, "admin")

	// Register an ops script in ops_script_t and register it on the local real Go Agent.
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

	if _, err := db.Exec(`INSERT INTO ops_script_t(id,appid,script_name,script_desc,type,content,sha256,execute_user,param_rules,script_status,parameters,grade,created_by,created_date,approved_by,approved_at)
 VALUES('chk-script-1','main','checkout-smoke','调测脚本','shell',$1,$2,$3,'{"TARGET":"[a-z0-9-]+"}'::jsonb,'approved','[{"key":"TARGET","desc":"目标"}]','ordinary','initial-admin',now(),'initial-admin',now())`, scriptContent, scriptDigest, curUser.Username); err != nil {
		t.Fatal(err)
	}

	// Enroll a real Go Agent node.
	nodeToken := "svc-check-agent-token-0123456789abcdef"
	if _, err := db.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash)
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

	// 1. Create a service catalog entry with legacy external probe testType -> auto-migrates to pending_config checks.
	var catResp portalInput
	identityRequest(t, h, "POST", delivery.CatalogPrefix, portalInput{
		"serviceName":   "checkout",
		"serviceLevel":  "2",
		"appId":         "main",
		"templateMatch": "checkout_app",
		"deployType":    "ECS",
		"testType":      httpx.LegacyProbeType,
		"startDelay":    0,
		"startInterval": 1,
		"startTimeout":  30,
		"testDelay":     0,
		"testInterval":  1,
		"testMaxtime":   2,
	}, admin, 200, &catResp)
	if !recSuccess(catResp) {
		t.Fatalf("create catalog service failed: %+v", catResp)
	}
	serviceCatalogID, _ := catResp["data"].(string)
	if serviceCatalogID == "" {
		t.Fatalf("expected service catalog id, got %+v", catResp)
	}

	// Verify GET service catalog returns checkItems with pending_config.
	var listResp portalInput
	identityRequest(t, h, "GET", delivery.CatalogPrefix+"?pageNum=1&pageSize=10&id="+serviceCatalogID, nil, admin, 200, &listResp)
	if !recSuccess(listResp) {
		t.Fatalf("list catalog failed: %+v", listResp)
	}
	rows := mapField(listResp, "data")["list"].([]any)
	if len(rows) != 1 {
		t.Fatalf("expected 1 catalog row, got %d", len(rows))
	}
	rowObj := rows[0].(map[string]any)
	checkItems, _ := rowObj["checkItems"].([]any)
	if len(checkItems) != 2 {
		t.Fatalf("expected 2 migrated pending_config check items (start+test), got %+v", checkItems)
	}
	for _, rawItem := range checkItems {
		item := rawItem.(map[string]any)
		if item["status"] != observe.CheckStatusPendingConfig {
			t.Fatalf("expected migrated check status=pending_config, got %+v", item)
		}
	}

	// Seed delivery project and service log row.
	if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('p302-proj','服务检查工程','1.0.0');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,start_result,dialing_test)
 VALUES('p302-svc-1','p302-proj','main','checkout-tpl','checkout','appDeploy','M2',1,'deploy','success',
 '{"delay":0,"interval":1,"timeout":30,"config":{}}',
 '{"delay":0,"interval":1,"maxtime":2,"config":{}}')`); err != nil {
		t.Fatal(err)
	}

	// 2. Run start stage while check is still pending_config -> must SUSPEND with prompt, NOT fail!
	var submitResp portalInput
	identityRequest(t, h, "POST", engineeringAPI+"/start/start/single?projectId=p302-proj&deployLevel=M2&id=p302-svc-1", nil, admin, 200, &submitResp)
	if !recSuccess(submitResp) {
		t.Fatalf("submit start stage failed: %+v", submitResp)
	}
	if did, err := s.processEngineering(ctx); err != nil || !did {
		t.Fatalf("processEngineering pending_config: did=%v err=%v", did, err)
	}
	var svcStatus, startJSON string
	if err := db.QueryRow(`SELECT status, start_result FROM legacy_deploy_service_log WHERE id='p302-svc-1'`).Scan(&svcStatus, &startJSON); err != nil {
		t.Fatal(err)
	}
	if svcStatus != "suspend" {
		t.Fatalf("expected status=suspend on pending_config check (not fail), got %q (%s)", svcStatus, startJSON)
	}
	if !strings.Contains(startJSON, `"pending_config"`) || !strings.Contains(startJSON, "补全") {
		t.Fatalf("expected pending_config verdict and completion prompt in start_result, got %s", startJSON)
	}

	// 3. Complete check configuration in service catalog with BOTH platform and real-agent node checks!
	// Use the current process's comm for a deterministic live process check on this Linux host.
	selfCommBytes, err := os.ReadFile("/proc/" + strconv.Itoa(os.Getpid()) + "/comm")
	if err != nil {
		t.Fatal(err)
	}
	selfComm := strings.TrimSpace(string(selfCommBytes))

	zero := 0
	var updateResp portalInput
	identityRequest(t, h, "PUT", delivery.CatalogPrefix, portalInput{
		"id":            serviceCatalogID,
		"serviceName":   "checkout",
		"serviceLevel":  "2",
		"appId":         "main",
		"templateMatch": "checkout_app",
		"deployType":    "ECS",
		"testType":      "CHECK",
		"checkItems": []observe.CheckDefinition{
			{
				Stage:                "start",
				Name:                 "平台HTTP健康检查",
				CheckType:            observe.CheckTypeHTTP,
				Executor:             observe.ExecutorPlatform,
				Status:               observe.CheckStatusActive,
				Config:               observe.CheckConfig{Method: "GET", URL: healthSrv.URL + "/healthz", ExpectStatusMin: 200, ExpectStatusMax: 299, ExpectBodyContains: "checkout"},
				Attempts:             1,
				TimeoutSeconds:       5,
				PassThresholdPercent: 100,
			},
			{
				Stage:                "start",
				Name:                 "节点进程存活检查",
				CheckType:            observe.CheckTypeProcess,
				Executor:             observe.ExecutorNode,
				Status:               observe.CheckStatusActive,
				Config:               observe.CheckConfig{ProcessName: selfComm, MinInstances: 1, TargetHosts: []string{"app-node-1"}},
				Attempts:             1,
				TimeoutSeconds:       5,
				PassThresholdPercent: 100,
			},
			{
				Stage:                "test",
				Name:                 "平台TCP端口检查",
				CheckType:            observe.CheckTypeTCP,
				Executor:             observe.ExecutorPlatform,
				Status:               observe.CheckStatusActive,
				Config:               observe.CheckConfig{Host: "127.0.0.1", Port: tcpPort},
				Attempts:             1,
				TimeoutSeconds:       5,
				PassThresholdPercent: 100,
			},
			{
				Stage:                "test",
				Name:                 "节点本地HTTP检查",
				CheckType:            observe.CheckTypeHTTP,
				Executor:             observe.ExecutorNode,
				Status:               observe.CheckStatusActive,
				Config:               observe.CheckConfig{Method: "GET", URL: healthSrv.URL + "/healthz", ExpectStatusMin: 200, ExpectStatusMax: 299, ExpectBodyContains: "ok", TargetHosts: []string{"app-node-1"}},
				Attempts:             1,
				TimeoutSeconds:       5,
				PassThresholdPercent: 100,
			},
			{
				Stage:                "test",
				Name:                 "节点登记脚本调测",
				CheckType:            observe.CheckTypeScript,
				Executor:             observe.ExecutorNode,
				Status:               observe.CheckStatusActive,
				Config:               observe.CheckConfig{ScriptID: "chk-script-1", ExecuteUser: curUser.Username, ScriptArgs: map[string]string{"TARGET": "checkout"}, ExpectExitCode: &zero, TargetHosts: []string{"app-node-1"}},
				Attempts:             1,
				TimeoutSeconds:       10,
				PassThresholdPercent: 100,
			},
		},
	}, admin, 200, &updateResp)
	if !recSuccess(updateResp) {
		t.Fatalf("update catalog with checkItems failed: %+v", updateResp)
	}

	driveStage := func(stage string) (string, string) {
		t.Helper()
		var sub portalInput
		identityRequest(t, h, "POST", engineeringAPI+"/start/"+stage+"/single?projectId=p302-proj&deployLevel=M2&id=p302-svc-1", nil, admin, 200, &sub)
		if !recSuccess(sub) {
			t.Fatalf("submit %s failed: %+v", stage, sub)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			_, _ = db.Exec(`UPDATE ` + store.LegacyTablePrefix + `engineering_items SET due=clock_timestamp() WHERE service='p302-svc-1' AND state IN ('waiting','watch')`)
			_, err := s.processEngineering(ctx)
			if err != nil {
				t.Fatalf("processEngineering(%s): %v", stage, err)
			}
			var st, doc string
			col := "start_result"
			if stage == "test" {
				col = "dialing_test"
			}
			if err := db.QueryRow(`SELECT status, `+col+` FROM legacy_deploy_service_log WHERE id='p302-svc-1'`).Scan(&st, &doc); err != nil {
				t.Fatal(err)
			}
			if st == "success" || st == "fail" || st == "suspend" {
				return st, doc
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatalf("stage %s did not finish before timeout", stage)
		return "", ""
	}

	// 4. Resume start stage -> platform HTTP + real Go Agent process check MUST PASS!
	startStatus, startDoc := driveStage("start")
	if startStatus != "success" {
		t.Fatalf("expected start stage success, got %q (%s)", startStatus, startDoc)
	}
	var startObj portalInput
	if err := json.Unmarshal([]byte(startDoc), &startObj); err != nil {
		t.Fatalf("unmarshal start_result: %v (%s)", err, startDoc)
	}
	if engineeringInt(mapField(startObj, "startSummary")["passRate"]) != 100 || !strings.Contains(startDoc, "节点进程存活检查") || !strings.Contains(startDoc, "平台HTTP健康检查") {
		t.Fatalf("expected startSummary checkItems and passRate=100, got %s", startDoc)
	}

	// 5. Run test stage -> platform TCP + real Go Agent local HTTP + real Go Agent registered script check MUST PASS!
	testStatus, testDoc := driveStage("test")
	if testStatus != "success" {
		t.Fatalf("expected test stage success, got %q (%s)", testStatus, testDoc)
	}
	var testObj portalInput
	if err := json.Unmarshal([]byte(testDoc), &testObj); err != nil {
		t.Fatalf("unmarshal dialing_test: %v (%s)", err, testDoc)
	}
	if engineeringInt(testObj["successPercentage"]) != 100 || !strings.Contains(testDoc, "smoke-passed-checkout") || !strings.Contains(testDoc, "平台TCP端口检查") {
		t.Fatalf("expected testSummary checkItems, script output, and successPercentage=100, got %s", testDoc)
	}

	// 6. Verify observe_check_runs and observe_check_results recorded all checks cleanly.
	var runCount, resultCount int
	if err := db.QueryRow(`SELECT count(*) FROM observe_check_runs WHERE project_id='main' AND trigger_type IN ('delivery_start','delivery_test')`).Scan(&runCount); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM observe_check_results WHERE verdict='passed'`).Scan(&resultCount); err != nil {
		t.Fatal(err)
	}
	if runCount < 3 || resultCount < 5 {
		t.Fatalf("expected >=3 runs (pending+start+test) and >=5 passed results, got runs=%d results=%d", runCount, resultCount)
	}

	// 7. Verify manual execution of a node check via REST API POST /api/v1/environments/main/checks/{id}/run!
	var checksList map[string]any
	identityRequest(t, h, "GET", "/api/v1/environments/main/checks?scopeType=service&scopeId="+serviceCatalogID+"&stage=test", nil, admin, 200, &checksList)
	listed := checksList["items"].([]any)
	var scriptCheckID string
	for _, raw := range listed {
		m := raw.(map[string]any)
		if m["checkType"] == observe.CheckTypeScript {
			scriptCheckID = m["id"].(string)
		}
	}
	if scriptCheckID == "" {
		t.Fatalf("missing script check id in %+v", listed)
	}
	var manualRun map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/checks/"+scriptCheckID+"/run", map[string]any{"targetHosts": []string{"app-node-1"}}, admin, 200, &manualRun)
	if manualRun["status"] != observe.VerdictPassed || manualRun["passRate"] != float64(100) {
		t.Fatalf("expected manual node script check pass, got %+v", manualRun)
	}

	// 8. Verify unhealthy service causes stage failure with accurate passRate < 100.
	healthy = false
	failStatus, failDoc := driveStage("start")
	if failStatus != "fail" {
		t.Fatalf("expected start stage fail when HTTP unhealthy, got %q (%s)", failStatus, failDoc)
	}
	var failObj portalInput
	if err := json.Unmarshal([]byte(failDoc), &failObj); err != nil {
		t.Fatalf("unmarshal fail start_result: %v (%s)", err, failDoc)
	}
	failSummary := mapField(failObj, "startSummary")
	if portalText(failSummary, "verdict") != observe.VerdictFailed || engineeringInt(failSummary["passRate"]) != 50 {
		t.Fatalf("expected 50%% passRate (1 of 2 passed) and failed verdict, got %s", failDoc)
	}
}
