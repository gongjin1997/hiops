package app_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hiops/internal/agent"
	"hiops/internal/app"

	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/workflow"

	"hiops/internal/deploy/apicall"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/store"

	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/deploy/contract"
	"io/fs"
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

func recSuccess(r portalInput) bool { return r["code"] == "200" }

// A release-mode service whose bound release cannot be registered fails with the release's own
// reason, and duplicate or padded node IDs in the binding are tidied instead of breaking it.
func TestEngineeringReleaseBindingNamesTheReason(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()
	opts := Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")}
	s, e := New(ctx, db, opts)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := envDB.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	artifact := []byte("engineering binding artifact\n")
	exec("INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('binding-node','main','绑定节点','staging','fixture',$1)", releaseHash([]byte(strings.Repeat("26", 32))))
	exec("INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('elsewhere-node','main','别处节点','development','fixture',$1)", releaseHash([]byte(strings.Repeat("27", 32))))
	exec("INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('bind-key','main','main','staging','staging','Binding settings','release',1)")
	exec("INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('bind-key',1,'bind-config',convert_to('a=1','UTF8'),'utf8')")
	exec("INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('bind-artifact','main','main','release','binding','1','payload',$1,octet_length($2::bytea),'inline','inline://bind-artifact','Release',$2::bytea)", releaseHash(artifact), artifact)
	exec("INSERT INTO delivery_projects(id,name,version) VALUES('bind','工程','1'),('bind2','工程二','1')")
	addService := func(project, id string, nodes []string) {
		t.Helper()
		binding := portalInput{"goRelease": portalInput{"name": "rollout " + id, "application": "demo", "environment": "staging", "artifactId": "bind-artifact", "configVersionId": "bind-config", "nodeIds": nodes}}
		raw, _ := json.Marshal(binding)
		exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES($1::text,$3,'tpl-'||$1::text,'应用'||$1::text,'应用','demo','iac','M1',1,'suspend',$2)`, id, string(raw), project)
	}
	addService("bind", "tidy", []string{"binding-node", " binding-node ", ""})
	addService("bind2", "elsewhere", []string{"binding-node", "elsewhere-node"})
	call := func(op string) {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringServiceAPI+"/"+op, nil, admin, 200, &out)
		if !recSuccess(out) {
			t.Fatal(op, out)
		}
	}
	call("start?projectId=bind")
	call("start?projectId=bind2")
	for range 3 {
		call("schedule")
		if _, err := s.SchedulerRunner().DrainKindForTest(ctx, engineering.KindEngineeringRun, 6); err != nil {
			t.Fatal(err)
		}
	}
	var release string
	if e = envDB.QueryRow("SELECT coalesce(callback_parameter::jsonb->>'releaseId','') FROM delivery_service_logs WHERE id='tidy'").Scan(&release); e != nil || release == "" {
		t.Fatalf("binding with a repeated node did not register a release: %q %v", release, e)
	}
	var nodes int
	if e = db.QueryRow("SELECT count(*) FROM release_tasks WHERE release_id=$1", release).Scan(&nodes); e != nil || nodes != 1 {
		t.Fatalf("repeated node was not tidied: %d %v", nodes, e)
	}
	var status, message string
	if e = envDB.QueryRow("SELECT status,coalesce(deploy_result::jsonb->>'message','') FROM delivery_service_logs WHERE id='elsewhere'").Scan(&status, &message); e != nil {
		t.Fatal(e)
	}
	if status != "fail" || !strings.Contains(message, "Go 发布未能登记") || !strings.Contains(message, "属于 development 环境") {
		t.Fatalf("failed binding did not name the reason: %s %q", status, message)
	}
	// The failed service paused bind2's schedule; the pause says which service stopped it and why.
	var runType, pauseReason string
	if e = envDB.QueryRow("SELECT run_type,pause_reason FROM delivery_project_schedules WHERE project_id='bind2'").Scan(&runType, &pauseReason); e != nil {
		t.Fatal(e)
	}
	if runType != "paused/runBatch" || !strings.Contains(pauseReason, "应用elsewhere") || !strings.Contains(pauseReason, "属于 development 环境") {
		t.Fatalf("paused schedule did not keep its reason: %s %q", runType, pauseReason)
	}
	var logs portalInput
	identityRequest(t, h, "GET", delivwire.Prefix+"/service/log?projectId=bind2", nil, admin, 200, &logs)
	if !strings.Contains(fmt.Sprint(logs["data"]), "pauseReason:服务「应用elsewhere」失败") {
		t.Fatalf("service log list did not show the pause reason: %v", logs)
	}
	call("start?projectId=bind2")
	if e = envDB.QueryRow("SELECT run_type,pause_reason FROM delivery_project_schedules WHERE project_id='bind2'").Scan(&runType, &pauseReason); e != nil || runType != "runBatch" || pauseReason != "" {
		t.Fatalf("restarting the schedule kept the old pause: %s %q %v", runType, pauseReason, e)
	}
	// Cancelling a batch that has already ended is not an error.
	var cancelled portalInput
	identityRequest(t, h, "POST", engineeringAPI+"/cancel/batch?projectId=bind2", nil, admin, 200, &cancelled)
	if !recSuccess(cancelled) {
		t.Fatal("cancelling an ended batch failed", cancelled)
	}
}

func TestEngineeringSchedulerInstallsBoundArtifactOnNode(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()
	opts := Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")}
	s, e := New(ctx, db, opts)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := envDB.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	artifact := []byte("verified native engineering artifact\n")
	config := "priority=engineering\n"
	nodeToken := strings.Repeat("25", 32)
	exec("INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('engineering-node','main','原工程目标','staging','fixture',$1)", releaseHash([]byte(nodeToken)))
	exec("INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('eng-key','main','main','staging','staging','Engineering settings','release',1)")
	exec("INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('eng-key',1,'eng-config',convert_to($1,'UTF8'),'utf8')", config)
	exec("INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('eng-artifact','main','main','release','engineering','1','payload',$1,octet_length($2::bytea),'inline','inline://eng-artifact','Release',$2::bytea)", releaseHash(artifact), artifact)
	exec("INSERT INTO delivery_projects(id,name,version) VALUES('eng','工程','1')")
	binding := portalInput{"goRelease": portalInput{"name": "rollout", "application": "demo", "environment": "staging", "artifactId": "eng-artifact", "configVersionId": "eng-config", "nodeIds": []string{"engineering-node"}}}
	raw, _ := json.Marshal(binding)
	exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('service','eng','tpl','应用','应用','demo','iac','M1',1,'suspend',$1)`, string(raw))
	call := func(op string, body any, wanted bool) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringServiceAPI+"/"+op, body, admin, 200, &out)
		if recSuccess(out) != wanted {
			t.Fatal(op, out)
		}
		return out
	}
	scheduleAndDrain := func() {
		t.Helper()
		call("schedule", nil, true)
		if _, err := s.SchedulerRunner().DrainKindForTest(ctx, engineering.KindEngineeringRun, 4); err != nil {
			t.Fatalf("drain engineering.run after async schedule: %v", err)
		}
	}
	call("start?projectId=eng", nil, true)
	scheduleAndDrain()
	scheduleAndDrain()
	var release string
	if e = envDB.QueryRow("SELECT callback_parameter::jsonb->>'releaseId' FROM delivery_service_logs WHERE id='service'").Scan(&release); e != nil || release == "" {
		t.Fatal(release, e)
	}
	call("retry?id=service", nil, false)
	var cancelled portalInput
	identityRequest(t, h, "POST", engineeringAPI+"/cancel/batch?projectId=eng", nil, admin, 200, &cancelled)
	if !recSuccess(cancelled) {
		t.Fatal(cancelled)
	}
	var releaseState string
	if e = db.QueryRow("SELECT status FROM release_records WHERE id=$1", release).Scan(&releaseState); e != nil || releaseState != "cancelled" {
		t.Fatal("engineering cancel did not reach the native release", releaseState, e)
	}
	call("goon?id=service", nil, true)
	var serviceState string
	if e = envDB.QueryRow("SELECT status FROM delivery_service_logs WHERE id='service'").Scan(&serviceState); e != nil || serviceState != "cancel" {
		t.Fatal("engineering cancel did not preserve the native receipt", serviceState, e)
	}
	cancelledRelease := release
	call("retry?id=service", nil, true)
	scheduleAndDrain()
	if e = envDB.QueryRow("SELECT callback_parameter::jsonb->>'releaseId' FROM delivery_service_logs WHERE id='service'").Scan(&release); e != nil ||
		release == "" || release == cancelledRelease {
		t.Fatal("permitted retry did not create a distinct deployment", release, e)
	}
	if _, err := envDB.Exec("DELETE FROM delivery_service_logs WHERE id='service'"); err == nil {
		t.Fatal("running engineering evidence was deleted")
	}
	api := httptest.NewServer(h)
	defer api.Close()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	agentCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- agent.Run(agentCtx, agent.Options{Root: root, ServerURL: api.URL, NodeID: "engineering-node", Token: nodeToken, PollInterval: 30 * time.Millisecond})
	}()
	defer func() {
		stop()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(3 * time.Second):
			t.Error("node did not stop")
		}
	}()
	deadline := time.Now().Add(18 * time.Second)
	state := ""
	for time.Now().Before(deadline) {
		if e = db.QueryRow("SELECT status FROM release_records WHERE id=$1", release).Scan(&state); e != nil {
			t.Fatal(e)
		}
		if state == "succeeded" || state == "failed" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if state != "succeeded" {
		t.Fatalf("native release %s", state)
	}
	out := call("goon?id=service", nil, true)
	if !strings.Contains(fmt.Sprint(out["data"]), "success") {
		t.Fatal("published receipt did not see successful node install", out)
	}
	installedFile, installedConfig := false, false
	e = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			if bytes.Equal(b, artifact) {
				installedFile = true
			}
			if string(b) == config {
				installedConfig = true
			}
		}
		return nil
	})
	if e != nil || !installedFile || !installedConfig {
		t.Fatalf("node bytes %v %v %v", installedFile, installedConfig, e)
	}
	// A pre-upgrade engineering release reports releaseId, not a stack jobId.
	// Check the actual installation above, not just the service's success flag.
	if _, err := db.Exec(`INSERT INTO delivery_product_versions(id,product,version,format_version,scope,env_id,manifest_sha256)
VALUES ('old-version','prior-product','1',1,'env_local','main',repeat('a',64));
INSERT INTO delivery_version_services(id,version_id,service_name,app) VALUES ('old-service','old-version','应用','demo')`); err != nil {
		t.Fatal(err)
	}
	bootstrap := func(wantInserted, wantSkipped int) {
		t.Helper()
		var got struct{ Inserted, Skipped int }
		identityRequest(t, s.Handler(nil), "POST", testNativeAPI+"/environments/main/site/inventory/bootstrap-inferred", portalInput{"product": "prior-product"}, admin, 200, &got)
		if got.Inserted != wantInserted || got.Skipped != wantSkipped {
			t.Fatalf("release inference=%+v, want %d/%d", got, wantInserted, wantSkipped)
		}
	}
	// The callback alone is insufficient. Keep the original agent receipt
	// intact for the positive case and subsequent lifecycle checks.
	var original string
	if err := envDB.QueryRow("SELECT callback_parameter FROM delivery_service_logs WHERE id='service'").Scan(&original); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		"malformed",
		`{"releaseId":"missing"}`,
		`{"releaseId":"` + cancelledRelease + `"}`,
		`{"releaseId":"` + release + `","jobId":"other"}`,
	} {
		exec("UPDATE delivery_service_logs SET callback_parameter=$1 WHERE id='service'", invalid)
		bootstrap(0, 1)
	}
	exec("UPDATE delivery_service_logs SET callback_parameter=$1 WHERE id='service'", original)
	// Check the release actually installed, not a stale task or another app.
	change := func(q string, args ...any) {
		t.Helper()
		result, err := db.Exec(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("expected one changed record, got %d: %v", n, err)
		}
	}
	change("UPDATE delivery_version_services SET app='wrong' WHERE id='old-service'")
	bootstrap(0, 1)
	change("UPDATE delivery_version_services SET app='demo' WHERE id='old-service'")
	change("UPDATE release_installations SET queue_seq=queue_seq+1 WHERE release_id=$1", release)
	bootstrap(0, 1)
	change("UPDATE release_installations SET queue_seq=queue_seq-1 WHERE release_id=$1", release)
	change("UPDATE release_receipts SET attempt=attempt+1 WHERE task_id IN (SELECT id FROM release_tasks WHERE release_id=$1)", release)
	bootstrap(0, 1)
	change("UPDATE release_receipts SET attempt=attempt-1 WHERE task_id IN (SELECT id FROM release_tasks WHERE release_id=$1)", release)
	bootstrap(1, 0)
	bootstrap(0, 0)
	var matched int
	if err := db.QueryRow(`SELECT count(*) FROM delivery_live_inventory
 WHERE env_id='main' AND product='prior-product' AND version_id='old-version' AND version='1'
 AND service_name='应用' AND target_key=(SELECT name FROM node_agents WHERE id='engineering-node')
 AND last_execution_id=$1 AND source_status='inferred' AND confirmed_at IS NULL`, release).Scan(&matched); err != nil || matched != 1 {
		t.Fatalf("inferred matching installations=%d err=%v", matched, err)
	}
	call("dialingtest?id=service", nil, true)
	scheduleAndDrain()
	call("dialingstart?id=service", nil, true)
	scheduleAndDrain()
	call("dialingtest/all?projectId=eng", nil, true)
	scheduleAndDrain()
	call("retry/batch", []string{"service", "missing-service"}, false)
	var n int
	if e = envDB.QueryRow("SELECT count(*) FROM delivery_engineering_runs WHERE ended IS NULL").Scan(&n); e != nil || n != 1 {
		t.Fatal("valid retry should be durable", n, e)
	}
	call("schedule", nil, true)
}

// --- from engineering_service_check_test.go ---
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

	// 1. Create a service catalog entry with legacy external probe testType -> auto-migrates to pending_config checks.
	var catResp portalInput
	identityRequest(t, h, "POST", preparation.CatalogPrefix, portalInput{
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
	identityRequest(t, h, "GET", preparation.CatalogPrefix+"?pageNum=1&pageSize=10&id="+serviceCatalogID, nil, admin, 200, &listResp)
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
	if _, err := envDB.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES('p302-proj','服务检查工程','1.0.0');
 INSERT INTO delivery_service_logs(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,start_result,dialing_test)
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
	if did, err := s.ProcessEngineering(ctx); err != nil || !did {
		t.Fatalf("processEngineering pending_config: did=%v err=%v", did, err)
	}
	var svcStatus, startJSON string
	if err := envDB.QueryRow(`SELECT status, start_result FROM delivery_service_logs WHERE id='p302-svc-1'`).Scan(&svcStatus, &startJSON); err != nil {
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
	// Explicitly allowlist local test fixture IP for platform HTTP/TCP service checks (P4-15).
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, admin, http.StatusOK, nil)
	var updateResp portalInput
	identityRequest(t, h, "PUT", preparation.CatalogPrefix, portalInput{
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
			_, _ = envDB.Exec(`UPDATE delivery_engineering_items SET due=clock_timestamp() WHERE service='p302-svc-1' AND state IN ('waiting','watch')`)
			_, err := s.ProcessEngineering(ctx)
			if err != nil {
				t.Fatalf("processEngineering(%s): %v", stage, err)
			}
			if _, cerr := s.ProcessEngineeringCheck(ctx); cerr != nil {
				t.Fatalf("processEngineeringCheck(%s): %v", stage, cerr)
			}
			var st, doc string
			col := "start_result"
			if stage == "test" {
				col = "dialing_test"
			}
			if err := envDB.QueryRow(`SELECT status, `+col+` FROM delivery_service_logs WHERE id='p302-svc-1'`).Scan(&st, &doc); err != nil {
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

	// 4. Resume start stage -> platform HTTP + real hiops-agent process check MUST PASS!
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

	// 5. Run test stage -> platform TCP + real hiops-agent local HTTP + real hiops-agent registered script check MUST PASS!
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

func TestExtractExplicitCheckTargetHostsIgnoresHeuristicParamNames(t *testing.T) {
	cfg := portalInput{
		"params": portalInput{
			"serviceConfig": []any{
				portalInput{"name": "description", "value": "order-service-desc"},
				portalInput{"name": "script", "value": "/opt/run.sh"},
				portalInput{"name": "zip", "value": "bundle.zip"},
				portalInput{"name": "host_label", "value": "fake-host"},
				portalInput{"name": "node_note", "value": "fake-node"},
				portalInput{"name": "ip_comment", "value": "10.0.0.1"},
			},
		},
	}
	if got := ExtractExplicitCheckTargetHosts(nil, cfg); len(got) != 0 {
		t.Fatalf("expected description/script/zip/host_label params NOT to be treated as target hosts, got %v", got)
	}

	// Explicit goRelease.nodeIds is honored.
	cfgWithRelease := portalInput{
		"params": portalInput{
			"goRelease": portalInput{"nodeIds": []any{"node-a", "node-b"}},
		},
	}
	if got := ExtractExplicitCheckTargetHosts(nil, cfgWithRelease); len(got) != 2 || got[0] != "node-a" || got[1] != "node-b" {
		t.Fatalf("expected explicit goRelease.nodeIds, got %v", got)
	}

	// Explicit check targetHosts takes priority.
	if got := ExtractExplicitCheckTargetHosts([]string{"app-1", "app-2"}, cfgWithRelease); len(got) != 2 || got[0] != "app-1" || got[1] != "app-2" {
		t.Fatalf("expected explicit targetHosts, got %v", got)
	}
}

func TestEngineeringServiceChecksReportHostsWithoutAgent(t *testing.T) {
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
	if gotByHost[bareHost].verdict != observe.VerdictFailed || gotByHost[bareHost].msg != engineering.HostWithoutAgentMessage {
		t.Fatalf("expected host %s to report %q, got %+v", bareHost, engineering.HostWithoutAgentMessage, gotByHost[bareHost])
	}

	// 2. Node check without explicit targetHosts in an engineering service having
	//    params named "description", "script", "zip" must produce pending_config (NOT failed).
	if _, err := envDB.Exec(`INSERT INTO delivery_projects(id,name,version,status) VALUES('mix-eng-proj','混合检查工程','1.0','running') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO delivery_project_schedules(project_id,run_type) VALUES('mix-eng-proj','runBatch') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks", map[string]any{
		"name":           "缺少显式主机的节点检查",
		"scopeType":      observe.ScopeService,
		"scopeId":        "mix-nohost-svc",
		"stage":          "start",
		"checkType":      observe.CheckTypeTCP,
		"executor":       observe.ExecutorNode,
		"timeoutSeconds": 5,
		"attempts":       1,
		"config":         map[string]any{"host": "127.0.0.1", "port": tcpPort},
	}, admin, http.StatusCreated, nil)
	deployParam, _ := json.Marshal(map[string]any{
		"serviceConfig": []map[string]any{
			{"name": "description", "value": "should-not-be-host"},
			{"name": "script", "value": "should-not-be-host"},
			{"name": "zip", "value": "archive.zip"},
		},
	})
	if _, err := envDB.Exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('mix-nohost-svc','mix-eng-proj','mix-nohost-svc','mix-nohost-svc','tpl','main','appDeploy','M1',1,'suspend',$1)`, string(deployParam)); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, http.MethodPost, engineeringAPI+"/start/start/single?projectId=mix-eng-proj&deployLevel=M1&id=mix-nohost-svc", nil, admin, http.StatusOK, nil)
	for range 5 {
		if worked, err := s.ProcessEngineering(ctx); err != nil {
			t.Fatal(err)
		} else if !worked {
			break
		}
	}
	var startResultJSON string
	if err := envDB.QueryRow(`SELECT coalesce(start_result,'') FROM delivery_service_logs WHERE id='mix-nohost-svc'`).Scan(&startResultJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(startResultJSON, observe.VerdictPendingConfig) {
		t.Fatalf("expected missing targetHosts with description/script/zip params to yield pending_config, got %s", startResultJSON)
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
	targets, err := mainSrv.EngineeringService().ResolveNodeCheckTargets(ctx, tx, "main", scriptDef.Config.TargetHosts, nil)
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
	if len(dispatched) != 1 || len(immediate) != 1 || immediate[0].TargetHost != bareHost || immediate[0].Message != engineering.HostWithoutAgentMessage {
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

// TestSendAPIStepRuleStructuralSaveValidation covers Audit Issue 8 save-time validation:
// structural host/port/path-segment matching and rejection of dynamic scheme/host or
// all-variable URLs at template save time.
func TestSendAPIStepRuleStructuralSaveValidation(t *testing.T) {
	s, h := projectionServer(t, Options{})
	_ = s
	admin := loginProjectionUser(t, h, "admin")

	var rule apicall.APICallRule
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "example-host-rule",
		"httpsPrefix": "HTTPS://API.Example.COM:443/",
		"authType":    apicall.AuthTypeBearer,
		"credentials": map[string]any{"token": "demo-bearer-token"},
	}, admin, http.StatusCreated, &rule)
	if rule.HTTPSPrefix != "https://api.example.com" {
		t.Fatalf("expected normalized prefix https://api.example.com, got %q", rule.HTTPSPrefix)
	}

	saveWithURL := func(name, apiURL string) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, contract.Prefix+"/save", portalInput{
			"amName": name, "amVersion": "1.0.0", "amType": "app", "share": "N",
			"steps": []portalInput{
				{"stepType": "startStep", "stepName": "开始"},
				{"stepType": "sendAPI", "stepName": "调用接口", "execMachine": "local", "apiType": "POST", "apiUrl": apiURL, "successCode": "200", "outParam": "API_RES::code"},
			},
		}, admin, http.StatusOK, &out)
		return out
	}

	for i, badURL := range []string{
		"https://${host}/x",
		"${apiUrl}",
		"https://api.example.com.attacker.example/steal",
		"https://api.example.com:8443/other-service",
		"https://api.example.computer/x",
	} {
		resp := saveWithURL("bad-api-"+strings.Repeat("x", i+1), badURL)
		if resp["code"] != "201" {
			t.Fatalf("expected save rejection for %q, got %+v", badURL, resp)
		}
	}

	for i, goodURL := range []string{
		"https://api.example.com/v1/orders",
		"https://api.example.com/${path}",
	} {
		resp := saveWithURL("good-api-"+strings.Repeat("g", i+1), goodURL)
		if resp["code"] != "200" {
			t.Fatalf("expected save acceptance for %q, got %+v", goodURL, resp)
		}
	}
}

// TestTemplateSameTargetMutualExclusionPostgres verifies Issue 26b:
// Submitting the same template against an overlapping host while an unfinished
// job exists is rejected; submitting against a disjoint host succeeds; once the
// first job finishes, submitting against the original host succeeds again.
func TestTemplateSameTargetMutualExclusionPostgres(t *testing.T) {
	ctx := t.Context()
	s, h := projectionServer(t, Options{
		Delivery: delivwire.Options{CredentialKey: strings.Repeat("52", 32)},
	})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	post := func(path string, body any) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, path, body, admin, 200, &out)
		return out
	}

	saveRes := post(contract.Prefix+"/save", portalInput{
		"amName": "MutexTemplate", "amVersion": "1", "amType": "app", "share": "N",
		"steps": []portalInput{
			{
				"stepType": "createStack", "stepName": "Catalog", "hostInfos": "$" + "{targetHosts}",
				"groupId": "orig-mutex", "groupName": "mutex-grp", "port": 8082,
				"processRule": "mutex-proc", "runUser": "ops", "workPath": "/opt/hiops/mutex", "logPath": "/opt/hiops/log",
				"command": []portalInput{{"name": "Check", "script": "ok"}},
			},
			{"stepType": "startStep", "stepName": "Start"},
		},
	})
	modelID := portalText(saveRes, "data")
	if !recSuccess(saveRes) || modelID == "" {
		t.Fatalf("save mutex template failed: %+v", saveRes)
	}

	// Seed target hosts in main environment (Z4 host-scope check).
	for _, hSpec := range [][2]string{
		{"host-alpha", "10.26.0.1"}, {"host-beta", "10.26.0.2"}, {"host-gamma", "10.26.0.3"},
	} {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES($1,'main',$2,'staging',$3,$4)`, "node-"+hSpec[0], hSpec[0], hSpec[1], releaseHash([]byte("tok-"+hSpec[0]))); err != nil {
			t.Fatal(err)
		}
	}

	deployHosts := func(jobName string, hosts []portalInput) portalInput {
		return post(httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
			"amId": modelID, "jobName": jobName, "regions": "global", "timeOut": "600",
			"inputParams": []portalInput{{"key": "targetHosts", "type": "hosts", "value": hosts}},
		})
	}

	// 1. First deployment on host-alpha -> accepted.
	first := deployHosts("mutex-job-1", []portalInput{{"hostName": "host-alpha", "ip": "10.26.0.1"}})
	job1ID := portalText(first, "jobId")
	if !recSuccess(first) || job1ID == "" {
		t.Fatalf("first deploy on host-alpha failed: %+v", first)
	}

	// 2. Second deployment of SAME template on SAME host-alpha -> rejected!
	dup := deployHosts("mutex-job-2", []portalInput{{"hostName": "host-alpha", "ip": "10.26.0.1"}})
	if recSuccess(dup) {
		t.Fatalf("expected duplicate template deployment on host-alpha to be rejected, got %+v", dup)
	}

	// 3. Deployment of SAME template on DIFFERENT host-beta -> allowed!
	other := deployHosts("mutex-job-3", []portalInput{{"hostName": "host-beta", "ip": "10.26.0.2"}})
	if !recSuccess(other) || portalText(other, "jobId") == "" {
		t.Fatalf("expected same template on different host-beta to succeed, got %+v", other)
	}

	// 4. Deployment of SAME template on [host-gamma, host-alpha] (partial overlap) -> rejected!
	partial := deployHosts("mutex-job-4", []portalInput{
		{"hostName": "host-gamma", "ip": "10.26.0.3"},
		{"hostName": "host-alpha", "ip": "10.26.0.1"},
	})
	if recSuccess(partial) {
		t.Fatalf("expected overlapping host set deployment to be rejected, got %+v", partial)
	}

	// 5. After job1 reaches terminal 'success', deploying on host-alpha succeeds again.
	if _, err := envDB.ExecContext(ctx, `UPDATE deploy_stacks SET payload=jsonb_set(payload,'{status}','"success"') WHERE family='dp_appmodel_job_t' AND id=$1`, job1ID); err != nil {
		t.Fatal(err)
	}
	afterDone := deployHosts("mutex-job-5", []portalInput{{"hostName": "host-alpha", "ip": "10.26.0.1"}})
	if !recSuccess(afterDone) || portalText(afterDone, "jobId") == "" {
		t.Fatalf("expected deploy on host-alpha after job1 finished to succeed, got %+v", afterDone)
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
