package app_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hiops/internal/agent"
	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/configcenter"

	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/workflow"

	"hiops/internal/deploy/apicall"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/observe"
	"hiops/internal/store"

	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/deploy/contract"
	"io"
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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
)

// --- from engineering_runs_test.go ---
func TestEngineeringRunsClaimsStopsAndExecutionReceipts(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()
	var probes atomic.Int32
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("service-healthy"))
	}))
	defer healthSrv.Close()
	opts := Options{
		AdminPassword:  testEnvironmentPassword,
		EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("8b", 32)},
	}
	s, e := New(ctx, db, opts)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	h := historicalHandler(t, s)
	admin := loginProjectionUser(t, h, "admin")
	// Explicitly allowlist local test fixture IP for user-supplied HTTP service checks (P4-15).
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, admin, http.StatusOK, nil)
	user := grantProjectionUser(t, h, admin, "main", "delivery-reader", "viewer")
	viewer := loginProjectionUser(t, h, user.Username)
	var created portalInput
	identityRequest(t, h, "POST", contract.Prefix+"/save", portalInput{"amName": "基础控制", "amVersion": "1", "amType": "app", "share": "N", "steps": []any{portalInput{"stepType": "startStep", "stepName": "继续部署"}}}, admin, 200, &created)
	model, ok := created["data"].(string)
	if !ok || model == "" {
		t.Fatal(created)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := envDB.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO delivery_projects(id,name,version) VALUES('engineering','delivery','1'),('other','second','1')`)
	exec(`INSERT INTO delivery_services(id,service_name,app_id,template_match) VALUES('svc-one','one','main','one'),('svc-two','two','main','two')`)
	// Configure native self-hosted platform HTTP service checks (P3-01/P3-02 replacing external dialing).
	for _, svcID := range []string{"svc-one", "svc-two"} {
		for _, stage := range []string{"start", "test"} {
			identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks", map[string]any{
				"scopeType":            observe.ScopeService,
				"scopeId":              svcID,
				"stage":                stage,
				"name":                 svcID + "-" + stage + "-http",
				"checkType":            observe.CheckTypeHTTP,
				"executor":             observe.ExecutorPlatform,
				"config":               map[string]any{"url": healthSrv.URL + "/health", "expectBodyContains": "service-healthy"},
				"timeoutSeconds":       5,
				"attempts":             1,
				"intervalSeconds":      1,
				"passThresholdPercent": 100,
			}, admin, http.StatusCreated, nil)
		}
	}
	for _, v := range []struct {
		id, project, level, kind, model string
		params                          portalInput
	}{{"one", "engineering", "M2", "appDeploy", model, portalInput{}}, {"two", "engineering", "M2", "appDeploy", model, portalInput{}}, {"iac", "engineering", "M3", "iac", "external", portalInput{"version": "3"}}, {"foreign", "other", "M2", "appDeploy", model, portalInput{}}} {
		raw, _ := json.Marshal(v.params)
		exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,stage,deploy_parameter,start_result,dialing_test)
 VALUES($1,$2,$3,$1,$1,'main',$4,$5,1,'suspend','',$6,'{"config":{}}','{"config":{"scriptTestConfig":"skip"}}')`, v.id, v.project, v.model, v.kind, v.level, string(raw))
	}
	call := func(method, path string, body any, cookie *http.Cookie, success bool) any {
		t.Helper()
		var res portalInput
		identityRequest(t, h, method, engineeringAPI+path, body, cookie, 200, &res)
		if (recSuccess(res)) != success {
			t.Fatalf("%s -> %v", path, res)
		}
		return res["data"]
	}
	work := func(run *Server, did bool) {
		t.Helper()
		ok, e := run.ProcessEngineering(ctx)
		if e != nil || ok != did {
			t.Fatalf("worker got %v %v want %v", ok, e, did)
		}
	}
	const project = "projectId=engineering"
	const batch = "/start/deploy/batch?" + project + "&deployLevel=M2&finishStopIds=one"
	identityRequest(t, h, "POST", engineeringAPI+batch, []string{"one", "two"}, viewer, 403, nil)
	call("POST", batch, []string{"one", "foreign"}, admin, false)
	// Repeated and blank service ids are dropped instead of rejecting the batch.
	call("POST", batch, []string{"one", " two", "one", ""}, admin, true)
	call("POST", batch, []string{"one", "two"}, admin, false)
	if v := call("GET", "/ifrun/batch?"+project, nil, viewer, true); v != true {
		t.Fatal(v)
	}
	if v := call("GET", "/taskid/list", nil, viewer, true).([]any); len(v) != 1 || v[0] != "batchTaskId_engineering" {
		t.Fatal(v)
	}
	work(s, true)
	work(s, false)
	var first, second, receipt string
	e = envDB.QueryRow(`SELECT (SELECT status FROM delivery_service_logs WHERE id='one'),(SELECT status FROM delivery_service_logs WHERE id='two'),callback_parameter::jsonb->>'jobId' FROM delivery_service_logs WHERE id='one'`).Scan(&first, &second, &receipt)
	if e != nil || first != "success" || second != "create" || receipt == "" {
		t.Fatal("pause did not preserve untouched service", first, second, receipt, e)
	}
	again, e := New(ctx, db, opts)
	if e != nil {
		t.Fatal(e)
	}
	defer again.Close()
	work(again, false)
	call("POST", "/skip/deploy/stop?"+project+"&id=one", nil, admin, true)
	work(again, true)
	if v := call("GET", "/ifrun/batch?"+project, nil, viewer, true); v != false {
		t.Fatal("finished batch", v)
	}
	// External IaC provider is retired in P3-08; running an iac service fails closed cleanly.
	const single = "/start/deploy/single?" + project + "&deployLevel=M3&id=iac"
	call("POST", single, nil, admin, true)
	if v := call("GET", "/ifrun/single?"+project+"&id=iac", nil, viewer, true); v != true {
		t.Fatal(v)
	}
	call("POST", "/cancel/single?"+project+"&id=iac", nil, admin, true)
	call("POST", single, nil, admin, true)
	work(again, true)
	var iacStatus string
	if e = envDB.QueryRow("SELECT status FROM delivery_service_logs WHERE id='iac'").Scan(&iacStatus); e != nil || iacStatus != "fail" {
		t.Fatalf("retired iac deploy must fail closed, got %q (%v)", iacStatus, e)
	}
	// Native self-hosted service checks execute via the unified engineering.check worker with zero external providers.
	call("POST", "/start/start/single?"+project+"&deployLevel=M2&id=one", nil, admin, true)
	work(again, true)
	if didCheck, cerr := again.ProcessEngineeringCheck(ctx); cerr != nil || !didCheck {
		t.Fatalf("expected engineering.check worker to execute start check: did=%v err=%v", didCheck, cerr)
	}
	if probes.Load() != 1 {
		t.Fatal("missing native platform HTTP start check", probes.Load())
	}
	call("POST", "/start/test/batch?"+project+"&deployLevel=M2", []string{"one", "two"}, admin, true)
	call("POST", "/cancel/batch?"+project, nil, admin, true)
	work(again, false)
	var records int
	if e = envDB.QueryRow("SELECT count(*) FROM delivery_engineering_runs WHERE ended IS NOT NULL").Scan(&records); e != nil || records != 5 {
		t.Fatal("durable receipts", records, e)
	}
	if e = envDB.QueryRow("SELECT start_result FROM delivery_service_logs WHERE id='one'").Scan(&receipt); e != nil || !strings.Contains(receipt, "service_check") {
		t.Fatalf("missing start service_check receipt %v %v", receipt, e)
	}
	if data := call("GET", "/taskid/list", nil, viewer, true); fmt.Sprint(data) != "[]" {
		t.Fatal("pending after completion", data)
	}
	call("POST", "/start/start/batch?"+project+"&deployLevel=M2", []string{"one", "two"}, admin, true)
	for range 2 {
		work(again, true)
		if didCheck, cerr := again.ProcessEngineeringCheck(ctx); cerr != nil || !didCheck {
			t.Fatalf("expected engineering.check worker to execute batch start check: did=%v err=%v", didCheck, cerr)
		}
	}
	if probes.Load() != 3 {
		t.Fatal("batch did not execute both startup service checks", probes.Load())
	}
	// No first service may be queued when the final member of an all-service
	// test is already executing under another task.
	call("POST", single, nil, admin, true)
	var all portalInput
	identityRequest(t, h, "POST", engineeringServiceAPI+"/dialingtest/all?"+project, nil, admin, 200, &all)
	if recSuccess(all) {
		t.Fatal("overlapping test-all accepted")
	}
	var running int
	if e = envDB.QueryRow("SELECT count(*) FROM delivery_engineering_runs WHERE ended IS NULL").Scan(&running); e != nil || running != 1 {
		t.Fatal("non-atomic test-all", running, e)
	}
	call("POST", "/cancel/single?"+project+"&id=iac", nil, admin, true)
}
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
	h := historicalHandler(t, s)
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
		if _, err := s.SchedulerRunner().DrainKind(ctx, engineering.KindEngineeringRun, 6); err != nil {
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
	h := historicalHandler(t, s)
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
		if _, err := s.SchedulerRunner().DrainKind(ctx, engineering.KindEngineeringRun, 4); err != nil {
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

func TestEngineeringImportedGroupDeployAndRetry(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	h := historicalHandler(t, s)
	admin := loginProjectionUser(t, h, "admin")
	if _, err = envDB.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES ('group-eng','原运行组工程','1');
 INSERT INTO deploy_templates(family,id,payload) VALUES
 ('dp_appmodel_t','group-member','{"amId":"group-member","amName":"组内控制步骤","appId":"main","steps":[{"stepType":"startStep","stepName":"开始"}]}');
 INSERT INTO deploy_run_groups(family,id,payload) VALUES
 ('dp_appmodelgroup_t','deployment-group','{"id":"deployment-group","groupName":"运行组","appId":"main","amMembers":[{"amId":"group-member","aliaName":"first"}]}');
 INSERT INTO delivery_service_logs(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,deploy_parameter)
 VALUES ('group-row','group-eng','main','registry-row-id','运行组','appDeploy','M2',1,'deploy','suspend',
 '{"templateType":"groupModel","appid":"main","id":"deployment-group","serviceConfig":[]}');`); err != nil {
		t.Fatal(err)
	}
	var first string
	for _, path := range []string{engineeringAPI + "/start/deploy/single?projectId=group-eng&deployLevel=M2&id=group-row", engineeringServiceAPI + "/retry?id=group-row"} {
		var submitted portalInput
		identityRequest(t, h, "POST", path, nil, admin, 200, &submitted)
		if !recSuccess(submitted) {
			t.Fatal(submitted)
		}
		if done, err := s.ProcessEngineering(ctx); err != nil || !done {
			t.Fatal(done, err)
		}
		var id, state, child string
		err = envDB.QueryRow(`SELECT d.id,l.status,d.payload#>>'{groupMembers,0,jobId}' FROM delivery_service_logs l
 JOIN deploy_run_group_stacks d ON d.id=l.callback_parameter::jsonb->>'id'
 WHERE l.id='group-row' AND l.callback_parameter::jsonb->>'templateType'='groupModel' AND d.payload->>'appId'='main'`).Scan(&id, &state, &child)
		if err != nil || state != "success" || child == "" || id == first {
			t.Fatal(id, state, child, err)
		}
		first = id
	}
}

// --- from engineering_model_file_test.go ---
func TestEngineeringModelFileApprovalPostgres(t *testing.T) {
	for _, kind := range []string{"single", "batch"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			const file, target = "/fixture/input.bin", "/opt/hiops/files/engineering-fixture.bin"
			const risk = httpx.LegacyPrefix + "/api/v1/projects/main/operation-risk"
			const forged = "fake-client-approval"
			action := engineeringAPI + "/start/deploy/" + kind
			rule := contract.IACFileRule{Environment: "main", App: "main", User: "1000", Source: "local", Reference: file,
				LocalFile: "/fixture/registered.bin", Destination: target, Mode: "0640", SHA256: releaseHash([]byte("fixture"))}
			raw, err := json.Marshal([]contract.IACFileRule{rule})
			if err != nil {
				t.Fatal(err)
			}
			rules, err := contract.ParseIACFileRegistry(string(raw))
			if err != nil {
				t.Fatal(err)
			}
			s, h := previousProjection(t, Options{IACFileRules: rules, Delivery: delivwire.Options{CredentialKey: strings.Repeat("71", 32)}})
			mainSrv := mainEnvServer(t, s)
			envDB := mainSrv.DB
			admin := loginProjectionUser(t, h, "admin")
			actor := grantProjectionUser(t, h, admin, "main", "engineering-file-fixture", "operator")
			owner := loginProjectionUser(t, h, actor.Username)
			owners, admins := []*http.Cookie{owner}, []*http.Cookie{admin}
			call := func(method, path string, body any, cookies []*http.Cookie, headers map[string]string, status int) (*httptest.ResponseRecorder, portalInput) {
				t.Helper()
				req := httptest.NewRequest(method, path, bytes.NewBufferString(marshalEngineering(body))).WithContext(ctx)
				for _, c := range cookies {
					req.AddCookie(c)
				}
				for key, val := range headers {
					req.Header.Set(key, val)
				}
				res := httptest.NewRecorder()
				h.ServeHTTP(res, req)
				var v portalInput
				if res.Code != status || json.Unmarshal(res.Body.Bytes(), &v) != nil {
					t.Fatalf("%s %s: HTTP %d, expected %d: %s", method, path, res.Code, status, res.Body)
				}
				return res, v
			}
			post := func(path string, body any) portalInput {
				t.Helper()
				_, v := call("POST", path, body, owners, nil, 200)
				if !recSuccess(v) {
					t.Fatalf("%s rejected the fixture: %v", path, v)
				}
				return v
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := envDB.ExecContext(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
			}
			template := portalText(post(contract.Prefix+"/save", portalInput{"amName": "Fixture File", "amVersion": "1", "amType": "app", "share": "N",
				"steps": []portalInput{{"stepType": "sendFile", "stepName": "Registered File", "hostInfos": "$" + "{targets}", "filePath": file, "targetPath": target, "execUser": "1000"}}}), "data")
			if kind == "batch" {
				post(contract.GroupPrefix+"/save", portalInput{"groupName": "Fixture Group", "groupVersion": "1", "serviceName": "Fixture", "microService": "Fixture",
					"amMembers": []portalInput{{"amId": template, "aliaName": "member"}}})
				rows := post(contract.GroupPrefix+"/query", portalInput{"groupName": "Fixture Group"})["data"].([]any)
				template = portalText(rows[0].(map[string]any), "id")
			}
			if template == "" {
				t.Fatal("model or group ID missing")
			}
			if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('node-eng-fixture','main','fixture','staging','192.0.2.67',$1)`, releaseHash([]byte("eng-fixture-tok"))); err != nil {
				t.Fatal(err)
			}
			for _, service := range []string{"approved", "copy", "no-risk"} {
				exec("INSERT INTO delivery_projects(id,name,version) VALUES($1,'Fixture','1')", "engineering-file-"+service)
				params := portalInput{"id": template, "appid": "main", "modelFileApproval": forged, engineeringFileApprovalField: forged,
					"serviceConfig": []portalInput{{"key": "targets", "type": "hosts", "value": []portalInput{{"hostName": "fixture", "ip": "192.0.2.67"}}}}}
				if kind == "batch" {
					params["templateType"] = "groupModel"
				}
				exec("INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter) VALUES($1,$2,$3,$1,$1,'main','appDeploy','M3',1,'suspend',$4)", service, "engineering-file-"+service, template, marshalEngineering(params))
			}
			// Also seed one service targeting an unregistered host to verify Z4 host-scope enforcement.
			exec("INSERT INTO delivery_projects(id,name,version) VALUES('engineering-file-foreign','Fixture','1')")
			foreignParams := portalInput{"id": template, "appid": "main",
				"serviceConfig": []portalInput{{"key": "targets", "type": "hosts", "value": []portalInput{{"hostName": "unregistered-host", "ip": "192.0.2.99"}}}}}
			if kind == "batch" {
				foreignParams["templateType"] = "groupModel"
			}
			exec("INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter) VALUES('foreign','engineering-file-foreign',$1,'foreign','foreign','main','appDeploy','M3',1,'suspend',$2)", template, marshalEngineering(foreignParams))

			submit := func(service string, headers map[string]string, want string) {
				t.Helper()
				query := "?projectId=engineering-file-" + service + "&deployLevel=M3"
				var body any
				if kind == "single" {
					query += "&id=" + service
				} else {
					body = []string{service}
				}
				_, v := call("POST", action+query, body, owners, headers, 200)
				if v["code"] != want || strings.Contains(marshalEngineering(v), forged) {
					t.Fatalf("%s: %v, want %s", service, v, want)
				}
			}
			// Z7: /operation-risk endpoints are retired (404), and model file delivery executes directly
			// without high-risk approval for hosts in the environment while stripping forged fields.
			call("PUT", risk+"/policy/"+riskSendFile, portalInput{"enabled": true}, admins, nil, 404)
			call("GET", testNativeAPI+"/environments/main/operation-risk/policies", nil, admins, nil, 404)
			call("PUT", testNativeAPI+"/environments/main/operation-risk/policy/"+riskSendFile, portalInput{"enabled": true}, admins, nil, 404)
			call("POST", testNativeAPI+"/environments/main/operation-risk/orders", portalInput{"operation": riskSendFile, "resource": target}, owners, nil, 404)
			submit("foreign", nil, "5000")
			submit("approved", nil, "200")
			var run, snapshot string
			err = envDB.QueryRowContext(ctx, "SELECT run_id,inputs FROM delivery_engineering_items WHERE service='approved'").Scan(&run, &snapshot)
			if err != nil || strings.Contains(snapshot, forged) {
				t.Fatalf("forged approval field was not stripped: %v", err)
			}
			if ok, err := s.ProcessEngineering(ctx); !ok || err != nil {
				t.Fatalf("engineering worker did not admit work: %v", err)
			}
			var state, savedAction, savedActor, app string
			err = envDB.QueryRowContext(ctx, "SELECT i.state,w.action,w.actor,w.app_id FROM delivery_engineering_items i JOIN deploy_runtime_works w ON w.job_id=i.receipt->>'jobId' OR EXISTS(SELECT 1 FROM deploy_stacks d WHERE d.family='dp_appmodel_job_t' AND d.id=w.job_id AND d.payload->>'groupId'=i.receipt->>'id') WHERE i.run_id=$1 AND i.service='approved'", run).
				Scan(&state, &savedAction, &savedActor, &app)
			if err != nil || state != "watch" || savedAction != action || savedActor != actor.ID || app != "main" {
				var detail string
				_ = envDB.QueryRowContext(ctx, "SELECT detail FROM delivery_engineering_items WHERE run_id=$1 AND service='approved'", run).Scan(&detail)
				t.Fatalf("engineering worker lost its app model's origin: %s %s %v", state, detail, err)
			}
			submit("no-risk", nil, "200")
			var hasProof bool
			err = envDB.QueryRowContext(ctx, "SELECT jsonb_exists(inputs,'sealedModelFileApproval') FROM delivery_engineering_items WHERE service='no-risk'").Scan(&hasProof)
			if err != nil || hasProof {
				t.Fatalf("unexpected sealedModelFileApproval claim: %v", err)
			}
		})
	}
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
	h := historicalHandler(t, s)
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

	if _, err := envDB.Exec(`INSERT INTO ops_scripts(id,appid,script_name,script_desc,type,content,sha256,execute_user,param_rules,script_status,parameters,grade,created_by,created_date,approved_by,approved_at)
 VALUES('chk-script-1','main','checkout-smoke','调测脚本','shell',$1,$2,$3,'{"TARGET":"[a-z0-9-]+"}'::jsonb,'approved','[{"key":"TARGET","desc":"目标"}]','ordinary','initial-admin',now(),'initial-admin',now())`, scriptContent, scriptDigest, curUser.Username); err != nil {
		t.Fatal(err)
	}

	// Enroll a real Go Agent node.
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
	if got := ExtractExplicitCheckTargetHosts([]string{"app-1", "salt-1"}, cfgWithRelease); len(got) != 2 || got[0] != "app-1" || got[1] != "salt-1" {
		t.Fatalf("expected explicit targetHosts, got %v", got)
	}
}

func TestEngineeringServiceChecksMixedAgentAndSaltThroughDispatch(t *testing.T) {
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
	h := historicalHandler(t, s)
	api := httptest.NewServer(h)
	defer api.Close()
	admin := loginProjectionUser(t, h, "admin")

	// Seed 1 Go Agent host and 1 Salt-bound host in the same environment.
	const (
		agentNodeID = "mix-chk-agent-1"
		agentHost   = "mix-agent-host"
		agentToken  = "mix-check-agent-token-0123456789abcdef"
		saltHost    = "mix-salt-host"
		saltIP      = "10.33.0.20"
		saltAssetID = "asset-mix-chk-salt-1"
	)
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash)
 VALUES($1,'main',$2,'127.0.0.1','staging',$3)`, agentNodeID, agentHost, tokenDigest(agentToken)); err != nil {
		t.Fatal(err)
	}
	seedSaltHostFixture(t, s, credKey, "https://127.0.0.1:8000", "main", saltAssetID, saltHost, saltIP, saltHost)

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

	// 1. Mixed Go Agent + Salt TCP check dispatched via exec.TxRouter.DispatchTx:
	//    Go Agent host passes, Salt host reports exact unsupported channel message.
	var createdTCP map[string]any
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks", map[string]any{
		"name":           "混合通道TCP检查",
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
			"targetHosts": []string{agentHost, saltHost},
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
		t.Fatalf("expected 2 results (1 Go Agent + 1 Salt), got %+v", mixedRun)
	}
	gotByHost := map[string]struct{ verdict, msg string }{}
	for _, r := range mixedRun.Results {
		gotByHost[r.TargetHost] = struct{ verdict, msg string }{r.Verdict, r.Message}
	}
	if gotByHost[agentHost].verdict != observe.VerdictPassed {
		t.Fatalf("expected Go Agent host %s to pass via Dispatch, got %+v", agentHost, gotByHost[agentHost])
	}
	if gotByHost[saltHost].verdict != observe.VerdictFailed || gotByHost[saltHost].msg != unsupportedCheckChannelMessage {
		t.Fatalf("expected Salt host %s to report %q, got %+v", saltHost, unsupportedCheckChannelMessage, gotByHost[saltHost])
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

	// 3. Mixed Go Agent + Salt approved script check dispatches BOTH transport='agent' and transport='salt' via DispatchTx!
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
		Config: observe.CheckConfig{ScriptID: "mix-chk-script", ExecuteUser: "root", ExpectExitCode: &zero, TargetHosts: []string{agentHost, saltHost}},
	}
	targets, err := mainSrv.EngineeringService().ResolveNodeCheckTargets(ctx, tx, "main", scriptDef.Config.TargetHosts, nil)
	if err != nil {
		t.Fatalf("resolveNodeCheckTargets mixed agent+salt failed: %v", err)
	}
	spec, content, err := mainSrv.EngineeringService().BuildServiceCheckWork(ctx, tx, "main", scriptDef)
	if err != nil {
		t.Fatalf("buildServiceCheckWork failed: %v", err)
	}
	dispatched, immediate, err := mainSrv.EngineeringService().DispatchNodeServiceCheckTx(ctx, tx, "main", "main", "initial-admin", "run-mix-script", scriptDef, spec, content, targets, 1)
	if err != nil {
		t.Fatalf("dispatchNodeServiceCheckTx mixed script failed: %v", err)
	}
	if len(immediate) != 0 || len(dispatched) != 2 {
		t.Fatalf("expected 2 queued channel jobs (agent + salt) and 0 immediate failures, got dispatched=%+v immediate=%+v", dispatched, immediate)
	}
	var agentRows, saltRows int
	if err := tx.QueryRow(`SELECT
 count(*) FILTER (WHERE transport='agent' AND node_name=$1),
 count(*) FILTER (WHERE transport='salt' AND node_name=$2)
 FROM ops_basic_targets WHERE job IN ($3,$4)`, agentHost, saltHost, dispatched[0].JobID, dispatched[1].JobID).Scan(&agentRows, &saltRows); err != nil {
		t.Fatal(err)
	}
	if agentRows != 1 || saltRows != 1 {
		t.Fatalf("expected 1 agent target and 1 salt target queued via DispatchTx, got agent=%d salt=%d", agentRows, saltRows)
	}
}

// --- from model_install_engineering_test.go ---
func TestModelInstallEngineeringOriginPostgres(t *testing.T) {
	for _, outcome := range []string{"authorized-lease", "revoked-before-node-admission", "revoked-after-node-admission"} {
		t.Run(outcome, func(t *testing.T) {
			const project, app = "main", "engineering-minion-app"
			s, h := previousProjection(t, Options{LegacyAppID: app, Delivery: delivwire.Options{CredentialKey: strings.Repeat("49", 32)}})
			envDB := mainEnvDB(t, s)
			admin := loginProjectionUser(t, h, "admin")
			actor := grantProjectionUser(t, h, admin, project, "minion-engineering-owner", "admin")
			owner := loginProjectionUser(t, h, actor.Username)
			const node, host, address, master = "engineering-install-node", "engineering-fixture", "192.0.2.71", "192.0.2.72"
			const token = "engineering-install-local-node-fixture"
			exec := func(command string, args ...any) {
				t.Helper()
				if _, err := envDB.ExecContext(t.Context(), command, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES($1,$2,$3,'staging',$4,$5)`, node, project, host, address, releaseHash([]byte(token)))
			exec(`INSERT INTO node_salt_masters(endpoint,address,username,secret,properties,creator,updater)
 VALUES('https://192.0.2.72',$1,'fixture','unused'::bytea,'{}','fixture','fixture')`, master)
			postAgent := func(path string, body any) portalInput {
				t.Helper()
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(raw))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("X-Node-ID", node)
				result := httptest.NewRecorder()
				h.ServeHTTP(result, req)
				var response portalInput
				if err := json.Unmarshal(result.Body.Bytes(), &response); result.Code != 200 || err != nil {
					t.Fatalf("agent endpoint %s returned HTTP %d: %s (%v)", path, result.Code, result.Body, err)
				}
				return response
			}
			postAgent(agentproto.ProvisionCandidatePath, agentproto.ProvisionCandidate{Version: "1.0.0", Digest: strings.Repeat("a", 64)})
			var model portalInput
			identityRequest(t, h, http.MethodPost, contract.Prefix+"/save", portalInput{
				"amName": "工程节点安装", "amVersion": "1", "amType": "app", "share": "N",
				"steps": []portalInput{{"stepType": "installMinion", "stepName": "安装", "masterIp": master,
					"minionIp": address, "minionHostName": host, "outParam": "fixtureHosts", "timeOut": 90},
					{"stepType": "startStep", "stepName": "后继"}},
			}, owner, 200, &model)
			modelID := portalText(model, "data")
			if !recSuccess(model) || modelID == "" {
				t.Fatalf("could not save engineering install model: %+v", model)
			}
			exec(`INSERT INTO delivery_projects(id,name,version) VALUES('minion-engineering','工程','1')`)
			payload, err := json.Marshal(portalInput{"id": modelID, "appid": app, "serviceConfig": []portalInput{}})
			if err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('install-service','minion-engineering',$1,'应用','应用',$2,'appDeploy','M3',1,'suspend',$3)`, modelID, app, string(payload))
			const action = engineeringAPI + "/start/deploy/single"
			var accepted portalInput
			identityRequest(t, h, http.MethodPost, action+"?projectId=minion-engineering&deployLevel=M3&id=install-service", nil, owner, 200, &accepted)
			if !recSuccess(accepted) {
				t.Fatalf("could not queue original engineering operation: %+v", accepted)
			}
			if worked, err := s.ProcessEngineering(t.Context()); !worked || err != nil {
				t.Fatalf("engineering worker did not admit install model: %t %v", worked, err)
			}
			var modelJob, engineeringState, modelState, origin, ownerID, workApp, binding string
			err = envDB.QueryRow(`SELECT d.id,i.state,d.payload->>'status',w.action,w.actor,w.app_id,w.binding
 FROM delivery_engineering_items i JOIN deploy_stacks d ON d.id=i.receipt->>'jobId' AND d.family='dp_appmodel_job_t'
 JOIN deploy_runtime_works w ON w.job_id=d.id WHERE i.service='install-service'`).
				Scan(&modelJob, &engineeringState, &modelState, &origin, &ownerID, &workApp, &binding)
			if err != nil || engineeringState != "watch" || modelState != "create" || origin != action || ownerID != actor.ID || workApp != app || binding == "" {
				t.Fatalf("engineering did not persist the correct private admission: job=%s item=%s state=%s action=%s actor=%s app=%s binding=%t: %v",
					modelJob, engineeringState, modelState, origin, ownerID, workApp, binding != "", err)
			}
			nativeCount := func() int {
				t.Helper()
				var count int
				if err := s.DB.QueryRow(`SELECT count(*) FROM node_agent_installs WHERE node_id=$1`, node).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			revokeInstall := func() {
				t.Helper()
				identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/"+project+"/members/"+actor.ID, portalInput{"role": "operator"}, admin, 200, nil)
			}
			if nativeCount() != 0 {
				t.Fatal("engineering planning dispatched a native installation before graph execution")
			}
			if outcome == "revoked-before-node-admission" {
				revokeInstall()
			}
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
			if outcome == "revoked-before-node-admission" {
				if nativeCount() != 0 {
					t.Fatal("graph admitted a native installation after permission revocation")
				}
				var state string
				if err := envDB.QueryRow(`SELECT payload->>'status' FROM deploy_stack_tasks WHERE family='dp_appmodel_task_t' AND payload->>'jobId'=$1 AND payload->>'taskType'='installMinion'`, modelJob).Scan(&state); err != nil || state != "fail" {
					t.Fatalf("install task did not record the revoked admission: %s %v", state, err)
				}
				return
			}
			var target, targetProject, targetApp, parentAction, parentActor, nativeJob, modelTask, queueState string
			err = envDB.QueryRow(`SELECT c.id,p.payload->>'project',p.payload->>'appid',p.payload->>'modelAction',p.payload->>'createdBy',p.id,p.payload->>'modelTask',q.status
 FROM deploy_stacks p JOIN deploy_stack_tasks c ON c.family='iac_sub_job_t' AND c.payload->>'parentJobId'=p.id
 JOIN node_agent_installs q ON q.id=c.id
 JOIN deploy_runtime_works w ON w.job_id=p.payload->>'modelJob' AND w.pending_task=p.payload->>'modelTask' AND w.pending_request IS NOT NULL
 WHERE p.family='iac_job_t' AND p.payload->>'modelJob'=$1 AND p.payload->>'executor'=$2`, modelJob, contract.IACInstallMinionExecutor).
				Scan(&target, &targetProject, &targetApp, &parentAction, &parentActor, &nativeJob, &modelTask, &queueState)
			if err != nil || targetProject != project || targetApp != app || parentAction != origin || parentActor != ownerID || queueState != "queued" ||
				!strings.HasPrefix(target, contract.ModelInstallIDPrefix) || !strings.HasPrefix(nativeJob, "model-install-") || modelTask == "" || nativeCount() != 1 {
				t.Fatalf("native job did not retain engineering scope/action and pending task: %s %s %s %s %s %s %s: %v", target, targetProject, targetApp, parentAction, parentActor, modelTask, queueState, err)
			}
			if outcome == "revoked-after-node-admission" {
				revokeInstall()
			}
			claimed := postAgent(agentproto.ProvisionClaimPath, nil)
			if outcome == "revoked-after-node-admission" {
				if claimed["work"] != nil {
					t.Fatal("supervisor received installation after original source authority was revoked")
				}
				var leased bool
				if err := s.DB.QueryRow(`SELECT lease_hash IS NOT NULL FROM node_agent_installs WHERE id=$1`, target).Scan(&leased); err != nil || leased {
					t.Fatalf("revoked supervisor work obtained a lease: %t %v", leased, err)
				}
				return
			}
			work, ok := claimed["work"].(map[string]any)
			if !ok || work["id"] != target {
				t.Fatal("valid supervisor did not lease the original engineering target")
			}
		})
	}
}

// --- from model_stack_catalog_test.go ---
func TestModelStackCatalogEngineeringPermissionPostgres(t *testing.T) {
	const project, app = "main", "engineering-catalog-app"
	const action = engineeringAPI + "/start/deploy/single"
	s, h := previousProjection(t, Options{LegacyAppID: app, Delivery: delivwire.Options{CredentialKey: strings.Repeat("71", 32)}})
	admin := loginProjectionUser(t, h, "admin")
	actor := grantProjectionUser(t, h, admin, project, "engineering-catalog-owner", "operator")
	owner := loginProjectionUser(t, h, actor.Username)
	ctx := t.Context()

	post := func(path string, input any, session *http.Cookie, expectedStatus int) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, path, input, session, expectedStatus, &out)
		return out
	}
	setCatalogGrants := func(revoked string) {
		t.Helper()
		role := "operator"
		if revoked != "" {
			role = "viewer"
		}
		identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/"+project+"/members/"+actor.ID, portalInput{"role": role}, admin, 200, nil)
	}
	setCatalogGrants("")
	envDB := mainEnvDB(t, s)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_projects(id,name,version) VALUES('catalog-engineering','Fixture engineering','1')`)

	var groupIDs []string
	for idx, revoked := range []string{"addGroup", "addStack"} {
		t.Run(revoked, func(t *testing.T) {
			defer setCatalogGrants("")
			suffix := fmt.Sprint(idx + 1)
			serviceID, groupName := "catalog-entry-"+suffix, "catalog-group-"+suffix
			host, address, port := "catalog-host-"+suffix, "192.0.2.8"+suffix, 8090+idx
			if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES($1,$2,$3,'staging',$4,$5)`, "node-"+host, project, host, address, releaseHash([]byte("tok-"+host))); err != nil {
				t.Fatal(err)
			}
			model := post(contract.Prefix+"/save", portalInput{
				"amName": "Engineering catalog " + suffix, "amVersion": "1", "amType": "app", "share": "N",
				"steps": []portalInput{
					{"stepType": "createStack", "stepName": "Catalog", "hostInfos": "$" + "{catalogHosts}",
						"groupId": "original-placeholder", "groupName": groupName, "port": port,
						"processRule": "fixture-process", "runUser": "fixture-user", "workPath": "/fixture/work", "logPath": "/fixture/log",
						"command": []portalInput{{"name": "Display", "script": "fixture-display-text"}}},
					{"stepType": "startStep", "stepName": "Successor"},
				},
			}, owner, 200)
			modelID := portalText(model, "data")
			if !recSuccess(model) || modelID == "" {
				t.Fatalf("original model save refused the stack definition: %+v", model)
			}
			parameters, err := json.Marshal(portalInput{"id": modelID, "appid": app, "serviceConfig": []portalInput{
				{"key": "catalogHosts", "type": "hosts", "value": []portalInput{{"hostName": host, "ip": address}}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO delivery_service_logs
(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
VALUES($1,'catalog-engineering',$2,$1,'Fixture model',$3,'appDeploy','M3',1,'suspend',$4)`, serviceID, modelID, app, string(parameters))
			start := post(action+"?projectId=catalog-engineering&deployLevel=M3&id="+serviceID, nil, owner, 200)
			if !recSuccess(start) {
				t.Fatalf("original engineering endpoint did not accept the operator: %+v", start)
			}
			if worked, err := s.ProcessEngineering(ctx); !worked || err != nil {
				t.Fatalf("engineering worker did not admit the catalog model: %t %v", worked, err)
			}
			var jobID, state, origin, admittedActor, admittedApp, binding string
			err = envDB.QueryRowContext(ctx, `SELECT d.id,i.state,w.action,w.actor,w.app_id,w.binding
FROM delivery_engineering_items i JOIN deploy_stacks d ON d.id=i.receipt->>'jobId' AND d.family='dp_appmodel_job_t'
JOIN deploy_runtime_works w ON w.job_id=d.id WHERE i.service=$1`, serviceID).
				Scan(&jobID, &state, &origin, &admittedActor, &admittedApp, &binding)
			if err != nil || jobID == "" || state != "watch" || origin != action ||
				admittedActor != actor.ID || admittedApp != app || !strings.HasPrefix(binding, "stack-catalog:") {
				var detail string
				_ = envDB.QueryRowContext(ctx, "SELECT detail FROM delivery_engineering_items WHERE service=$1", serviceID).Scan(&detail)
				t.Fatalf("engineering lost the original job identity or failed admission: state=%q origin=%q detail=%q err=%v", state, origin, detail, err)
			}

			checkWrites := func(want int) {
				t.Helper()
				var count int
				if err := envDB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM deploy_stack_groups WHERE payload->>'modelJobId'=$1 OR payload->>'groupName'=$2)
 +(SELECT count(*) FROM deploy_stack_entries WHERE payload->>'modelJobId'=$1 OR payload->>'hostName'=$3)`,
					jobID, groupName, host).Scan(&count); err != nil || count != want {
					t.Fatalf("catalog writes=%d, want %d: %v", count, want, err)
				}
			}
			checkWrites(0)
			setCatalogGrants(revoked)
			post(contract.StackPrefix+"/"+revoked, portalInput{}, owner, 403)
			if err := s.ReconcileLegacyAppDeploy(ctx); err != nil {
				t.Fatal(err)
			}
			checkWrites(0)
			var taskID, stepState, successor string
			err = envDB.QueryRowContext(ctx, `SELECT t.id,t.payload->>'status',n.payload->>'status'
FROM deploy_stack_tasks t JOIN deploy_stack_tasks n ON n.family=t.family
 AND n.payload->>'jobId'=t.payload->>'jobId' AND n.payload->>'taskType'='startStep'
WHERE t.family='dp_appmodel_task_t' AND t.payload->>'jobId'=$1 AND t.payload->>'taskType'='createStack'`, jobID).
				Scan(&taskID, &stepState, &successor)
			if err != nil || (stepState != "create" && stepState != "running") || successor != "create" {
				t.Fatalf("revocation released the graph: %s/%s %v", stepState, successor, err)
			}
			setCatalogGrants("")
			for range 4 {
				exec(`UPDATE deploy_stacks SET payload=payload-'controlCheckedAt' WHERE family='dp_appmodel_job_t' AND id=$1`, jobID)
				if err := s.ReconcileLegacyAppDeploy(ctx); err != nil {
					t.Fatal(err)
				}
			}
			checkWrites(2)
			var gid, child, jobLink, templateLink, hostName, ip, portText, loggedStack, loggedState, command string
			err = envDB.QueryRowContext(ctx, `SELECT g.id,m.id,g.payload->'appStackId'->>0,g.payload->>'appModelId',
 m.payload->>'hostName',m.payload->>'hostIp',m.payload->>'port',l.payload->>'stackId',l.payload->>'status',
 m.payload->'command'->0->>'script'
FROM deploy_stack_groups g
JOIN deploy_stack_entries m ON m.payload->>'groupId'=g.id AND m.payload->>'appId'=$2
JOIN deploy_stack_logs l ON l.family='dp_appmodel_tasklog_t' AND l.id=m.payload->>'modelHostLogId'
 AND l.payload->>'jobId'=$1 AND l.payload->>'taskId'=$3 AND l.payload->>'appId'=$2
WHERE g.payload->>'modelJobId'=$1 AND g.payload->>'appId'=$2
 AND g.payload->>'modelTaskId'=$3 AND g.payload->>'createBy'=$4 AND g.payload->>'groupName'=$5`, jobID, app, taskID, actor.ID, groupName).
				Scan(&gid, &child, &jobLink, &templateLink, &hostName, &ip, &portText, &loggedStack, &loggedState, &command)
			if err != nil || gid == "" || child == "" || jobLink != jobID || templateLink != modelID || hostName != host || ip != address ||
				portText != fmt.Sprint(port) || loggedState != "success" || loggedStack != child || command != "fixture-display-text" {
				t.Fatalf("restored grant did not retain the original job, group, member and metadata: group=%q host=%q log=%q %v", gid, hostName, loggedState, err)
			}
			groupIDs = append(groupIDs, gid)

			exec("UPDATE delivery_engineering_items SET due=clock_timestamp() WHERE service=$1", serviceID)
			if worked, err := s.ProcessEngineering(ctx); !worked || err != nil {
				t.Fatalf("engineering did not see the restored job's terminal receipt: %t %v", worked, err)
			}
			var jobLinkFinal, itemState, runState, serviceState, successorState string
			err = envDB.QueryRowContext(ctx, `SELECT i.receipt->>'jobId',i.state,r.state,l.status,n.payload->>'status'
FROM delivery_engineering_items i JOIN delivery_engineering_runs r ON r.id=i.run_id
JOIN delivery_service_logs l ON l.id=i.service
JOIN deploy_stack_tasks n ON n.family='dp_appmodel_task_t' AND n.payload->>'taskType'='startStep'
 AND n.payload->>'jobId'=i.receipt->>'jobId' WHERE i.service=$1`, serviceID).
				Scan(&jobLinkFinal, &itemState, &runState, &serviceState, &successorState)
			if err != nil || jobLinkFinal != jobID || itemState != "success" || runState != "success" ||
				serviceState != "success" || successorState != "success" {
				t.Fatalf("engineering did not retain the original job through completion: %s %s %s %s %s %v",
					jobLinkFinal, itemState, runState, serviceState, successorState, err)
			}
		})
	}

	other := createProjectionEnvironment(t, h, admin, "Catalog isolation")
	identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/"+other+"/members/"+actor.ID,
		portalInput{"role": "operator"}, admin, 200, nil)
	identityRequest(t, h, http.MethodPost, testNativeAPI+"/session/environment", portalInput{"environmentId": other}, owner, 200, nil)
	for _, groupID := range groupIDs {
		for _, route := range []string{"queryGroup", "queryStack"} {
			result := post(contract.StackPrefix+"/"+route, portalInput{"groupId": groupID}, owner, 200)
			rows, ok := result["data"].([]any)
			if !recSuccess(result) || !ok || len(rows) != 0 {
				t.Fatalf("selected foreign environment could see %s for group %s", route, groupID)
			}
		}
	}
}

// --- from model_update_config_engineering_test.go ---
func TestModelUpdateConfigEngineeringPermissionsPostgres(t *testing.T) {
	const config = configcenter.DeploymentConfigUpdatePath
	for _, action := range []string{engineeringAPI + "/start/deploy/single", contract.GroupPrefix + "/deploy"} {
		for _, target := range []string{"config", "origin"} {
			t.Run(action[strings.LastIndexByte(action, '/')+1:]+"-"+target, func(t *testing.T) {
				ctx := t.Context()
				const app = "main"
				s, h := previousProjection(t, Options{Delivery: delivwire.Options{CredentialKey: strings.Repeat("71", 32)}})
				envDB := mainEnvDB(t, s)
				admin := loginProjectionUser(t, h, "admin")
				actor := grantProjectionUser(t, h, admin, "main", "update-config-fixture-operator", "operator")
				owner := loginProjectionUser(t, h, actor.Username)
				post := func(route string, input any, session *http.Cookie, status int) portalInput {
					t.Helper()
					payload, err := json.Marshal(input)
					if err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(payload)).WithContext(ctx)
					req.Header.Set("Content-Type", "application/json")
					req.AddCookie(session)
					out := httptest.NewRecorder()
					h.ServeHTTP(out, req)
					var rep portalInput
					if err := json.Unmarshal(out.Body.Bytes(), &rep); out.Code != status || err != nil {
						t.Fatalf("%s: HTTP %d, want %d: %s (%v)", route, out.Code, status, out.Body, err)
					}
					return rep
				}
				success := func(route string, body any, session *http.Cookie) portalInput {
					t.Helper()
					rep := post(route, body, session, http.StatusOK)
					if !recSuccess(rep) {
						t.Fatalf("%s: %v", route, rep)
					}
					return rep
				}
				grant := func(revoked string) {
					t.Helper()
					role := "operator"
					if revoked != "" {
						role = "viewer"
					}
					identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/main/members/"+actor.ID, portalInput{"role": role}, admin, 200, nil)
				}
				grant("")
				const labelName = "FixtureUpdateLabel"
				success(configcenter.ManagerPrefix+"/addLabelConfig", portalInput{
					"labelName": labelName, "attribute": "fixture", "configs": []portalInput{
						{"name": "Current display name", "key": "fixtureKey", "type": "string", "value": "original-fixture"},
					},
				}, admin)
				var pid string
				err := envDB.QueryRowContext(ctx, "SELECT p.id FROM config_items p JOIN config_labels l ON l.id=p.payload->>'confId' WHERE l.payload->>'labelName'=$1", labelName).Scan(&pid)
				if err != nil || pid == "" {
					t.Fatalf("no owned fixture setting: %v", err)
				}
				assertValue := func(value string) {
					t.Helper()
					var stored string
					if err := envDB.QueryRowContext(ctx, "SELECT payload->>'value' FROM config_items WHERE id=$1", pid).Scan(&stored); err != nil || stored != value {
						t.Fatalf("fixture config was not %q: got %q, %v", value, stored, err)
					}
				}
				template := portalText(success(contract.Prefix+"/save", portalInput{
					"amName": "Engineering configuration fixture", "amVersion": "1", "amType": "app", "share": "N",
					"steps": []portalInput{
						{"stepType": "updateConfig", "stepName": "Set configuration", "configs": []portalInput{
							{"pid": pid, "key": "fixtureKey", "name": "Previous display name", "type": "string", "value": "updated-fixture"},
						}},
						{"stepType": "startStep", "stepName": "Successor"},
					},
				}, owner), "data")
				isEngineering := strings.HasPrefix(action, engineeringAPI)
				group := ""
				exec := func(q string, args ...any) {
					t.Helper()
					if _, err := envDB.ExecContext(ctx, q, args...); err != nil {
						t.Fatal(err)
					}
				}
				if isEngineering {
					exec("INSERT INTO delivery_projects(id,name,version) VALUES('update-config-fixture','Fixture','1')")
				} else {
					cfg := success(contract.GroupPrefix+"/save", portalInput{
						"groupName": "Fixture update group", "groupVersion": "1", "serviceName": "Fixture", "microService": "Fixture",
						"amMembers": []portalInput{{"amId": template, "aliaName": "member"}},
					}, owner)
					group = portalText(cfg, "data")
					if group == "" {
						filter := success(contract.GroupPrefix+"/query", portalInput{"groupName": "Fixture update group"}, owner)
						group = portalText(filter["data"].([]any)[0].(map[string]any), "id")
					}
				}
				submit := func(n int) string {
					t.Helper()
					name := fmt.Sprintf("fixture-update-%d", n)
					var id string
					if isEngineering {
						exec("INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter) VALUES($1,'update-config-fixture',$2,$1,$1,$3,'appDeploy','M3',1,'suspend',$4)", name, template, app, marshalEngineering(portalInput{"id": template, "appid": app}))
						success(action+"?projectId=update-config-fixture&deployLevel=M3&id="+name, nil, owner)
						if done, err := s.ProcessEngineering(ctx); !done || err != nil {
							t.Fatalf("engine worker: %t %v", done, err)
						}
						err := envDB.QueryRowContext(ctx, "SELECT receipt->>'jobId' FROM delivery_engineering_items WHERE service=$1 AND state='watch'", name).Scan(&id)
						if err != nil {
							var detail string
							_ = envDB.QueryRowContext(ctx, "SELECT detail FROM delivery_engineering_items WHERE service=$1", name).Scan(&detail)
							t.Fatalf("engine did not admit private job: %v %s", err, detail)
						}
					} else {
						out := success(action, portalInput{"groupId": group, "jobName": name, "timeout": 120}, owner)
						children := out["data"].(map[string]any)["groupMembers"].([]any)
						id = portalText(children[0].(map[string]any), "jobId")
					}
					var actualActor, actualApp, actualAction, binding string
					err := envDB.QueryRowContext(ctx, "SELECT actor,app_id,action,binding FROM deploy_runtime_works WHERE job_id=$1", id).Scan(&actualActor, &actualApp, &actualAction, &binding)
					if err != nil || actualActor != actor.ID || actualApp != app || actualAction != action || !strings.HasPrefix(binding, "model-update-config:") {
						t.Fatalf("private job has wrong request identity: %v %s %s", err, actualAction, binding)
					}
					return id
				}
				step := func(job, typ string) string {
					t.Helper()
					var state string
					if err := envDB.QueryRowContext(ctx, "SELECT payload->>'status' FROM deploy_stack_tasks WHERE family='dp_appmodel_task_t' AND payload->>'jobId'=$1 AND payload->>'taskType'=$2", job, typ).Scan(&state); err != nil {
						t.Fatal(err)
					}
					return state
				}
				reconcile := func(job, expected string) {
					t.Helper()
					for range 10 {
						exec("UPDATE deploy_stacks SET payload=payload-'controlCheckedAt' WHERE family='dp_appmodel_job_t' AND id=$1", job)
						if err := s.ReconcileLegacyAppDeploy(ctx); err != nil {
							t.Fatal(err)
						}
						if step(job, "updateConfig") == expected {
							return
						}
					}
					t.Fatalf("updateConfig did not reach %s, got %s", expected, step(job, "updateConfig"))
				}
				first := submit(1)
				assertValue("original-fixture")
				grant(target)
				if target == "config" {
					post(config, portalInput{"configs": []portalInput{{"pid": pid, "value": "blocked-fixture"}}}, owner, 403)
				} else {
					post(action, portalInput{}, owner, 403)
				}
				reconcile(first, "fail")
				assertValue("original-fixture")
				if state := step(first, "startStep"); state != "create" {
					t.Fatalf("failure released successor: %q", state)
				}
				grant("")
				if isEngineering {
					for range 4 {
						if _, err := s.ProcessEngineering(ctx); err != nil {
							t.Fatal(err)
						}
					}
				}
				second := submit(2)
				reconcile(second, "success")
				assertValue("updated-fixture")
				if step(first, "updateConfig") != "fail" || step(first, "startStep") != "create" || step(second, "startStep") != "success" {
					t.Fatal("restored authorization did not isolate old and new graph outcomes")
				}
			})
		}
	}
}

// --- from appmodel_script_sendapi_cancel_test.go ---
func TestAppModelScriptAndSendAPIAndPauseResumePostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "model-script-api-app"
	credKey := strings.Repeat("84", 32)
	mockSalt := newMockSaltServer(t)

	var apiMu sync.Mutex
	var apiHits []string
	var lastSig, lastHiopsDate, lastBody string
	apiSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		apiMu.Lock()
		apiHits = append(apiHits, r.Method+" "+r.URL.Path)
		lastSig = r.Header.Get(apicall.HiopsSignatureHeader)
		lastHiopsDate = r.Header.Get(apicall.HiopsDateHeader)
		lastBody = string(body)
		apiMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"code":"200","msg":"deployed-ok","data":{"items":[{"token":"tok-v98-verified"}]}}`))
	}))
	defer apiSrv.Close()

	scriptBody := "RESULT=salt-v96-ok\n"
	sum := sha256.Sum256([]byte(scriptBody))
	scriptDigest := hex.EncodeToString(sum[:])
	rulesRaw, _ := json.Marshal([]contract.IACScriptRule{{
		Environment: "main", App: app, User: "appuser", Type: "sh", Digest: scriptDigest, Outputs: []string{"RESULT"},
	}})
	scriptRules, err := contract.ParseIACScriptRegistry(string(rulesRaw))
	if err != nil {
		t.Fatal(err)
	}

	s, h := previousProjection(t, Options{
		LegacyAppID:    app,
		Delivery:       delivwire.Options{CredentialKey: credKey},
		IACScriptRules: scriptRules,
	})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	// Explicitly allowlist local test fixture IP for user-supplied sendAPI target (P4-15).
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, admin, http.StatusOK, nil)
	seedSaltHostFixture(t, s, credKey, mockSalt.server.URL, app, "ms-asset-1", "ms-salt-1", "192.0.2.95", "ms-salt-minion-1")

	// Register a DB-backed HMAC-SHA256 API call rule via /api/v1 (P3-09, 方案 5.7).
	const ruleSecret = "hiops-sendapi-hmac-secret-key"
	var createdRule apicall.APICallRule
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "deploy-v1-hmac",
		"httpsPrefix": apiSrv.URL + "/v1/",
		"authType":    apicall.AuthTypeHMACSHA256,
		"credentials": map[string]any{"secret": ruleSecret},
	}, admin, http.StatusCreated, &createdRule)
	if !createdRule.HasCredentials {
		t.Fatalf("expected hasCredentials=true: %+v", createdRule)
	}

	saveModel := func(amID string, steps []portalInput) {
		t.Helper()
		payload := portalInput{
			"amId": amID, "amName": amID, "amVersion": "1.0", "amType": "app", "appId": app,
			"steps": steps,
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := envDB.Exec(`INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, amID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	// Model 1: script (Salt 3008.6 + exportParams) -> sendAPI (HiOPS HMAC-SHA256 + ${SCRIPT_OUT} + outParam)
	saveModel("model-script-api", []portalInput{
		{
			"stepName": "run-salt-script", "stepType": "script", "scriptType": "sh",
			"execUser": "appuser", "script": scriptBody, "hostInfos": "${hosts}",
			"exportParams": []portalInput{{"key": "SCRIPT_OUT", "value": "RESULT"}},
		},
		{
			"stepName": "notify-api", "stepType": "sendAPI", "apiType": "POST",
			"apiUrl": apiSrv.URL + "/v1/deploy", "body": `{"result":"${SCRIPT_OUT}"}`,
			"successCode": "200", "successTexts": []string{"deployed-ok"},
			"outParam": "API_TOKEN::data.items.0.token",
		},
	})

	// Model 2: sendAPI to unmatched URL must fail closed without outbound call
	saveModel("model-blocked-api", []portalInput{
		{
			"stepName": "blocked-api", "stepType": "sendAPI", "apiType": "GET",
			"apiUrl": apiSrv.URL + "/admin/secret", "successCode": "200",
		},
	})

	// Model 3: migrated legacy signed sendAPI step flagged "需重新配置认证" must fail execution with hint.
	saveModel("model-migrated-api", []portalInput{
		{
			"stepName": "migrated-api", "stepType": "sendAPI", "apiType": "POST",
			"apiUrl": apiSrv.URL + "/v1/deploy", "successCode": "200",
			"authMigrationStatus": apicall.SendAPIAuthMigrationRequired,
		},
	})

	driveAll := func(n int) {
		t.Helper()
		for range n {
			_, _ = envDB.Exec(`UPDATE deploy_stacks SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, _ = envDB.Exec(`UPDATE node_basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
			for range 3 {
				if _, err := s.ProcessFoundationSaltOp(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	// 1. Run Model 1 end-to-end via deployApp
	var deployOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "script-and-api", "amId": "model-script-api", "regions": "global", "timeOut": "300",
		"inputParams": []portalInput{{"key": "hosts", "type": "hosts", "value": []portalInput{{"hostName": "ms-salt-1", "ip": "192.0.2.95"}}}},
	}, admin, 200, &deployOut)
	if deployOut["code"] != "200" {
		t.Fatalf("deployApp failed: %+v", deployOut)
	}
	jobID := deployOut["jobId"].(string)
	driveAll(5)

	var status string
	if err := envDB.QueryRow(`SELECT payload->>'status' FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&status); err != nil || status != "success" {
		t.Fatalf("model-script-api status=%q err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 1 || apiHits[0] != "POST /v1/deploy" || lastBody != `{"result":"salt-v96-ok"}` ||
		len(lastSig) != 64 || lastHiopsDate == "" {
		t.Fatalf("sendAPI verification failed: hits=%v body=%q sig=%q date=%q", apiHits, lastBody, lastSig, lastHiopsDate)
	}
	apiMu.Unlock()

	// Ensure credentials are never persisted in deployment logs or runtime_work pending_request.
	var leakedCount int
	if err := envDB.QueryRow(`SELECT (SELECT count(*) FROM deploy_stacks WHERE payload::text LIKE $1)+(SELECT count(*) FROM deploy_stack_tasks WHERE payload::text LIKE $1)+(SELECT count(*) FROM deploy_stack_logs WHERE payload::text LIKE $1)`, "%"+ruleSecret+"%").Scan(&leakedCount); err != nil || leakedCount != 0 {
		t.Fatalf("sendAPI secret leaked into deployment tables: count=%d err=%v", leakedCount, err)
	}

	// 1b. Migrated legacy signed step ("需重新配置认证") must fail execution without hitting upstream.
	var migOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "migrated-api", "amId": "model-migrated-api", "regions": "global", "timeOut": "300",
	}, admin, 200, &migOut)
	migJob := migOut["jobId"].(string)
	driveAll(3)
	if err := envDB.QueryRow(`SELECT payload->>'status' FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, migJob).Scan(&status); err != nil || status != "fail" {
		t.Fatalf("migrated sendAPI status=%q want fail err=%v", status, err)
	}

	// 2. Verify un-allowlisted sendAPI fails closed with 0 hits
	var blockedOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "blocked-api", "amId": "model-blocked-api", "regions": "global", "timeOut": "300",
	}, admin, 200, &blockedOut)
	blockedJob := blockedOut["jobId"].(string)
	driveAll(3)
	if err := envDB.QueryRow(`SELECT payload->>'status' FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, blockedJob).Scan(&status); err != nil || status != "fail" {
		t.Fatalf("blocked sendAPI status=%q want fail err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 1 {
		t.Fatalf("un-allowlisted URL was contacted: %v", apiHits)
	}
	apiMu.Unlock()

	// 3. Pause before sendAPI runs, verify zero call while paused, then resume via modifyJobStatus
	var pauseDeploy portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "pause-resume-test", "amId": "model-script-api", "regions": "global", "timeOut": "300",
		"inputParams": []portalInput{{"key": "hosts", "type": "hosts", "value": []portalInput{{"hostName": "ms-salt-1", "ip": "192.0.2.95"}}}},
	}, admin, 200, &pauseDeploy)
	pauseJob := pauseDeploy["jobId"].(string)
	// Stop immediately before any step executes!
	var stopOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/modifyJobStatus", portalInput{
		"jobId": pauseJob, "newStatus": "stop",
	}, admin, 200, &stopOut)
	if stopOut["code"] != "200" {
		t.Fatalf("modifyJobStatus stop failed: %+v", stopOut)
	}
	driveAll(3)
	apiMu.Lock()
	if len(apiHits) != 1 {
		t.Fatalf("stopped job must not call sendAPI: %v", apiHits)
	}
	apiMu.Unlock()
	// Resume via modifyJobStatus(running) and verify completion!
	var resumeOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/modifyJobStatus", portalInput{
		"jobId": pauseJob, "newStatus": "running",
	}, admin, 200, &resumeOut)
	if resumeOut["code"] != "200" {
		t.Fatalf("modifyJobStatus running failed: %+v", resumeOut)
	}
	driveAll(5)
	if err := envDB.QueryRow(`SELECT payload->>'status' FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, pauseJob).Scan(&status); err != nil || status != "success" {
		t.Fatalf("resumed job status=%q want success err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 2 {
		t.Fatalf("resumed job should execute sendAPI once: %v", apiHits)
	}
	apiMu.Unlock()
}

func TestEngineeringDialingScriptAndBatchCancelPropagationPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "eng-script-cancel-app"
	credKey := strings.Repeat("93", 32)
	mockSalt := newMockSaltServer(t)
	s, h := previousProjection(t, Options{
		LegacyAppID: app,
		Delivery:    delivwire.Options{CredentialKey: credKey},
	})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, mockSalt.server.URL, app, "eng-asset-1", "eng-salt-1", "192.0.2.96", "eng-salt-minion-1")

	// Seed a dialing AppModel with a built-in Salt script check ("uname -s").
	dialModel := `{"amId":"dial-script-m","amName":"dial-script-m","amVersion":"1.0","amType":"app","appId":"` + app + `","steps":[{"stepName":"check-os","stepType":"script","scriptType":"sh","execUser":"root","script":"uname -s","hosts":["eng-salt-1"]}]}`
	if _, err := envDB.Exec(`INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','dial-script-m',$1::jsonb)`, dialModel); err != nil {
		t.Fatal(err)
	}
	// Seed engineering project & service for dialingtest!
	if _, err := envDB.Exec(`INSERT INTO delivery_projects(id,name,version,status) VALUES('eng-proj-1','Dialing Proj','v1','running')`); err != nil {
		t.Fatal(err)
	}
	dialCfg := `{"config":{"scriptTestConfig":"require","scriptTest":{"appId":"` + app + `","testScriptId":"dial-script-m","serviceConfig":[]}}}`
	if _, err := envDB.Exec(`INSERT INTO delivery_service_logs(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 VALUES('eng-svc-1','eng-proj-1',$1,'dial-script-m','SvcDial','appDeploy','M2',1,'deploy','success',$2::jsonb)`, app, dialCfg); err != nil {
		t.Fatal(err)
	}

	// 1. Trigger POST dialingtest and drive to real Salt script completion
	var dialOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/project/service/dialingtest?id=eng-svc-1", nil, admin, 200, &dialOut)
	if dialOut["code"] != "200" {
		t.Fatalf("dialingtest admission failed: %+v", dialOut)
	}
	for range 8 {
		_, _ = envDB.Exec(`UPDATE delivery_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE state IN ('waiting','watch')`)
		if _, err := s.ProcessEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = envDB.Exec(`UPDATE deploy_stacks SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = envDB.Exec(`UPDATE node_basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
		for range 3 {
			if _, err := s.ProcessFoundationSaltOp(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	var svcStage, svcStatus string
	if err := envDB.QueryRow(`SELECT stage,status FROM delivery_service_logs WHERE id='eng-svc-1'`).Scan(&svcStage, &svcStatus); err != nil || svcStage != "test" || svcStatus != "success" {
		t.Fatalf("dialingtest with real local script step: stage=%q status=%q err=%v", svcStage, svcStatus, err)
	}

	// 2. Batch cancel propagates to in-flight local appDeploy job!
	const cancelJob = "local-eng-inflight-job"
	if _, err := envDB.Exec(`INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_appmodel_job_t',$1,jsonb_build_object('jobId',$1::text,'appId',$2::text,'status','running','pluginType','local-model-script','createBy','initial-admin','taskList','[]'::jsonb))`, cancelJob, app); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO delivery_service_logs(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status)
 VALUES('eng-svc-2','eng-proj-1',$1,'svc-cancel','SvcCancel','appDeploy','M2',2,'deploy','run')`, app); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor,state)
 VALUES('eng-run-cancel','eng-proj-1',$1,'deploy','M2','initial-admin','running')`, engineeringKey("batch", "eng-proj-1", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO delivery_engineering_items(run_id,service,position,state,inputs,receipt,due)
 VALUES('eng-run-cancel','eng-svc-2',1,'watch','{}'::jsonb,jsonb_build_object('provider','appDeploy','jobId',$1::text,'appId',$2::text),clock_timestamp()+interval '1 minute')`, cancelJob, app); err != nil {
		t.Fatal(err)
	}
	var cancelOut portalInput
	identityRequest(t, h, "POST", engineeringAPI+"/cancel/batch?projectId=eng-proj-1", nil, admin, 200, &cancelOut)
	if cancelOut["code"] != "200" {
		t.Fatalf("engineering batch cancel failed: %+v", cancelOut)
	}
	var jobStatus string
	if err := envDB.QueryRow(`SELECT payload->>'status' FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, cancelJob).Scan(&jobStatus); err != nil || jobStatus != "stop" {
		t.Fatalf("in-flight local appDeploy job was not stopped by batch cancel: status=%q err=%v", jobStatus, err)
	}
	// Reconcile engineering item so it reaches 'cancel' cleanly.
	if _, err := s.ProcessEngineering(t.Context()); err != nil {
		t.Fatal(err)
	}
	var itemState, runState string
	if err := envDB.QueryRow(`SELECT i.state, r.state FROM delivery_engineering_items i JOIN delivery_engineering_runs r ON r.id=i.run_id WHERE i.run_id='eng-run-cancel'`).Scan(&itemState, &runState); err != nil || itemState != "cancel" || runState != "cancel" {
		t.Fatalf("batch cancel engineering item/run state mismatch: item=%q run=%q err=%v", itemState, runState, err)
	}
}

// TestSendAPIStepRuleStructuralSaveValidation covers Audit Issue 8 save-time validation:
// structural host/port/path-segment matching and rejection of dynamic scheme/host or
// all-variable URLs at template save time.
func TestSendAPIStepRuleStructuralSaveValidation(t *testing.T) {
	s, h := previousProjection(t, Options{})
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

// --- from iac_component_file_stack_config_test.go ---
func TestStackConfigNativeTransportPostgres(t *testing.T) {
	const env, app, host, address, nodeID = "main", "main", "stack-file-fixture", "192.0.2.84", "stack-file-node"
	const token = "stack-file-local-fixture-credential"
	const command, groupName = "Deliver configuration", "stack-file-fixture-group"
	const workPath, filename = "/opt/hiops/files/fixture", "nested/settings.yml"
	const firstText, secondText = "fixture: first-value\n", "fixture: second-value\n"
	const path = workPath + "/" + filename
	const user = "fixture"
	ctx := t.Context()
	key := strings.Repeat("71", 32)
	rules := contract.IACFileRegistry{}
	s, h := previousProjection(t, Options{IACFileRules: rules, Delivery: delivwire.Options{CredentialKey: key}})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	account := grantProjectionUser(t, h, admin, env, "stack-file-operator", "operator")
	actor := loginProjectionUser(t, h, account.Username)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen) VALUES($1,$2,$3,'staging',$4,$5,clock_timestamp())", nodeID, env, host, address, releaseHash([]byte(token)))
	post := func(route string, body portalInput, cookie *http.Cookie, code string) portalInput {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(encoded)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var reply portalInput
		if err := json.Unmarshal(w.Body.Bytes(), &reply); w.Code != 200 || err != nil || reply["code"] != code {
			t.Fatalf("request %s returned HTTP %d business %v: %v", route, w.Code, reply["code"], err)
		}
		return reply
	}
	sourceRoute := configcenter.ConfigPrefix + "manAppConfig"
	source := post(sourceRoute, portalInput{"groupName": "fixture", "fileName": "settings.yml", "currFileText": firstText}, admin, "200")["data"].(map[string]any)
	configID := portalText(source, "confId")
	raw, err := json.Marshal([]contract.IACFileRule{
		{Environment: env, App: app, Source: "stack-config", Reference: configID, Destination: path, User: user, Mode: "0640"},
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := contract.ParseIACFileRegistry(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	for id, rule := range parsed {
		rules[id] = rule
	}
	model := post(contract.Prefix+"/save", portalInput{
		"amName": "Stack file fixture", "amVersion": "1", "amType": "app", "share": "N",
		"steps": []portalInput{{"stepType": "startStep", "stepName": "Start"}},
	}, actor, "200")["data"]
	group := post(contract.StackPrefix+"/addGroup",
		portalInput{"groupName": groupName, "appModelId": model, "appStackId": []any{}}, actor, "200")["data"].(map[string]any)["groupId"]
	directory := portalInput{"hostName": host, "hostIp": address, "port": 18884, "groupId": group, "processRule": "fixture",
		"runUser": user, "workPath": workPath, "logPath": workPath, "command": []portalInput{
			{"name": command, "type": "config", "script": configID + " " + filename},
		}}
	stack := post(contract.StackPrefix+"/addStack", directory, actor, "200")["data"]
	op := portalInput{"stackId": stack, "exceType": command, "pluginType": "go"}
	start := func() string {
		t.Helper()
		id := portalText(post(contract.StackStatusDeployPath, op, actor, "200"), "jobId")
		if id == "" {
			t.Fatal("original stack command returned no original job ID")
		}
		return id
	}
	var transport string
	log := func(id, want string) map[string]any {
		t.Helper()
		reply := post(contract.StackPrefix+"/queryStackLog", portalInput{"stackId": stack, "stackLogId": id}, admin, "200")
		rows := reply["data"].([]any)
		if len(rows) != 1 {
			t.Fatal("identified stack log not present")
		}
		row := rows[0].(map[string]any)
		if row["status"] != want || row["executor"] != "go-stack-config" || strings.Contains(marshalEngineering(row), "fixture: ") {
			t.Fatalf("expected a sanitized original %s receipt, got %v", want, row["status"])
		}
		transport = portalText(row, "fileJobId")
		return row
	}
	agent := func(method, suffix, version, lease string, body any, want ...int) *httptest.ResponseRecorder {
		t.Helper()
		wire, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			req := httptest.NewRequest(method, agentproto.OperationPrefix+suffix, bytes.NewReader(wire)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Node-ID", nodeID)
			req.Header.Set("X-Lease-Token", lease)
			req.Header.Set(agentproto.ModelFileHeader, version)
			req.Header.Set(agentproto.FileReceiptHeader, agentproto.FileReceiptVersion)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if slices.Contains(want, w.Code) {
				return w
			}
			// A concurrent environment write may defer this lease while the
			// database locks are acquired in the opposite order.
			if w.Code != http.StatusServiceUnavailable || time.Now().After(deadline) {
				t.Fatalf("node %s returned HTTP %d, expected %v", method, w.Code, want)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	claim := func(version string, present bool) *agentproto.OperationWork {
		t.Helper()
		var reply struct{ Work *agentproto.OperationWork }
		var r *httptest.ResponseRecorder
		deadline := time.Now().Add(10 * time.Second)
		for {
			r = agent(http.MethodPost, "claim", version, "", nil, 200)
			if json.Unmarshal(r.Body.Bytes(), &reply) != nil {
				t.Fatal("invalid file claim response")
			}
			if (reply.Work != nil) == present {
				break
			}
			if !present || time.Now().After(deadline) {
				t.Fatal("unexpected loan of a native file target")
			}
			time.Sleep(25 * time.Millisecond)
		}
		if work := reply.Work; work != nil && (work.Kind != "sendfile" || work.ModelFile == nil || work.Path != path || work.User != user ||
			work.Mode != 0640 || !work.OwnerPrimaryGroup || work.IACScript != nil || work.StackStatus != nil ||
			bytes.Contains(r.Body.Bytes(), []byte(configID)) || bytes.Contains(r.Body.Bytes(), []byte("fixture: "))) {
			t.Fatal("stack configuration work leaked another transport or source data")
		}
		return reply.Work
	}
	stackResult := func(work *agentproto.OperationWork, mode string) agentproto.OperationResult {
		return agentproto.OperationResult{Success: true, Message: work.Path, SHA256: work.SHA256, FileUser: work.User, FileMode: mode, OwnerPrimaryGroup: true}
	}

	id := start()
	log(id, "running")
	var fingerprint, params, exposed, digest string
	var sealed []byte
	var size int64
	err = envDB.QueryRowContext(ctx, `SELECT j.fingerprint,j.parameters,o.content,j.payload,j.digest,j.size_bytes
 FROM ops_basic_jobs j JOIN ops_jobs o ON o.job_oid=j.job WHERE j.job=$1`, transport).
		Scan(&fingerprint, &params, &exposed, &sealed, &digest, &size)
	if err != nil || !strings.HasPrefix(fingerprint, stackConfigFileFingerprintPrefix) || bytes.Contains(sealed, []byte(firstText)) ||
		size != int64(len(firstText)) || digest != releaseHash([]byte(firstText)) ||
		strings.Contains(params, "fixture: ") || strings.Contains(exposed, "fixture: ") {
		t.Fatalf("stack configuration queue stored an invalid snapshot: %v", err)
	}
	var metadata struct{ ModelFile contract.ModelFileOrder }
	if err := json.Unmarshal([]byte(params), &metadata); err != nil || metadata.ModelFile.StackConfig == nil {
		t.Fatal("missing typed sealed transport ownership")
	}
	malformed := metadata.ModelFile
	badOrigin := *malformed.StackConfig
	badOrigin.WorkPath = "//"
	malformed.StackConfig = &badOrigin
	if validModelFileOrder(malformed) {
		t.Fatal("the transport accepted a work path rejected by the stack command parser")
	}
	clear, err := keyring.OpenCredential(key, stackConfigSnapshotOwner(metadata.ModelFile, fingerprint), sealed)
	if err != nil || clear != firstText {
		t.Fatal("queue did not seal the actual original config bytes")
	}
	cross := metadata.ModelFile
	cross.ID += "-copied"
	if _, err := keyring.OpenCredential(key, stackConfigSnapshotOwner(cross, fingerprint), sealed); err == nil {
		t.Fatal("a copied configuration ciphertext authenticated for a different transport")
	}
	claim("", false)
	work := claim(agentproto.ModelFileVersion, true)
	// Advance the source to another revision before downloading.
	post(sourceRoute, portalInput{"confId": configID, "groupName": "fixture", "fileName": "settings.yml",
		"currVersion": "V0", "currFileText": secondText}, admin, "200")
	// Hold the same environment lock as a concurrent authorization edit.
	// No receipt may be accepted while that transaction is still open.
	func() {
		lock, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Rollback()
		if _, err = lock.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "hiops:release:project:"+env); err != nil {
			t.Fatal(err)
		}
		agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), http.StatusServiceUnavailable)
	}()
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), 422)
	exec("UPDATE ops_basic_jobs SET payload=$2 WHERE job=$1", transport, []byte("fixture-invalid-seal"))
	agent(http.MethodGet, work.ID+"/file", "", work.Lease, nil, 409)
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), 422)
	exec("UPDATE ops_basic_jobs SET payload=$2 WHERE job=$1", transport, sealed)
	got := agent(http.MethodGet, work.ID+"/file", "", work.Lease, nil, 200)
	if got.Body.String() != firstText || got.Header().Get("Content-Length") != "21" {
		t.Fatalf("authorized download did not retain the admitted revision")
	}
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, portalInput{"success": false, "message": "", "stackStatus": portalInput{"state": "running"}}, 400)
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0600"), 422)
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), 200)
	// The result transaction has already published the original log before a reader polls it.
	var status string
	err = envDB.QueryRowContext(ctx, "SELECT payload->>'status' FROM deploy_stack_logs WHERE family='dp_stack_log_t' AND id=$1", id).Scan(&status)
	if err != nil || status != "success" {
		t.Fatalf("original log did not enter the same terminal transaction: %v %s", err, status)
	}
	if version := log(id, "success")["configurationVersion"]; version != float64(0) {
		t.Fatalf("published the wrong source revision: %v", version)
	}
	agent(http.MethodPost, work.ID+"/result", "", work.Lease, stackResult(work, "0640"), 200)
	claim(agentproto.ModelFileVersion, false)

	deniedID := start()
	log(deniedID, "running")
	leased := claim(agentproto.ModelFileVersion, true)
	identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/main/members/"+account.ID, portalInput{"role": "viewer"}, admin, 200, nil)
	agent(http.MethodGet, leased.ID+"/file", "", leased.Lease, nil, 403)
	agent(http.MethodPost, leased.ID+"/result", "", leased.Lease, stackResult(leased, "0640"), 403)
	log(deniedID, "fail")
	var purged bool
	err = envDB.QueryRowContext(ctx, `SELECT j.payload IS NULL AND t.status='canceled' FROM ops_basic_jobs j
 JOIN ops_basic_targets t ON t.job=j.job WHERE j.job=$1 AND t.id=$2`, transport, leased.ID).Scan(&purged)
	if err != nil || !purged {
		t.Fatalf("revocation did not close and clear the pending snapshot: %v", err)
	}
	log(id, "success")
	identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/main/members/"+account.ID, portalInput{"role": "operator"}, admin, 200, nil)
	reboundID := start()
	log(reboundID, "running")
	rebound := claim(agentproto.ModelFileVersion, true)
	directory["stackId"] = stack
	directory["workPath"] = "/opt/hiops/files/rebound"
	post(contract.StackPrefix+"/addStack", directory, actor, "200")
	// The configuration cannot be issued after an edit of the member binding.
	got = agent(http.MethodGet, rebound.ID+"/file", "", rebound.Lease, nil, 403, 409)
	if strings.Contains(got.Body.String(), secondText) {
		t.Fatal("a rebound stack received source configuration bytes")
	}
	log(reboundID, "fail")
}

// TestEngineeringDeployTimeoutUnconfirmedAndLateWritebackPostgres verifies Issue 25 & Issue 26a:
// - Service catalog deployTimeout and template step timeout sum propagate to watch deadline & job timeOut.
// - Watch expiration marks item/service "unconfirmed" without cancelling subsequent M1/M2 services.
// - Retry while previous job is running is rejected; deploy-mode edit while unconfirmed is rejected.
// - Late terminal job success writes back and advances subsequent M1 services; late fail cancels subsequent services.
// - Explicit reconcile API checks live job or abandons when confirmed.
// - Unified executions API filters "unconfirmed" and exposes unconfirmed/manual_intervention in statusDictionary.
func TestEngineeringDeployTimeoutUnconfirmedAndLateWritebackPostgres(t *testing.T) {
	ctx := t.Context()
	s, h := previousProjection(t, Options{
		Delivery: delivwire.Options{CredentialKey: strings.Repeat("51", 32)},
	})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	post := func(path string, body any, want int) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, path, body, admin, want, &out)
		return out
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %s: %v", query, err)
		}
	}

	saveCatalogModel := func(name, groupName string, stepTimeouts []string) string {
		t.Helper()
		step1 := portalInput{
			"stepType": "createStack", "stepName": "Catalog", "hostInfos": "$" + "{catalogHosts}",
			"groupId": "orig-placeholder", "groupName": groupName, "port": 8081,
			"processRule": "svc-proc", "runUser": "ops", "workPath": "/opt/hiops/work", "logPath": "/opt/hiops/log",
			"command": []portalInput{{"name": "Check", "script": "ok"}},
		}
		step2 := portalInput{"stepType": "startStep", "stepName": "Start"}
		if len(stepTimeouts) > 0 && stepTimeouts[0] != "" {
			step1["timeOut"] = stepTimeouts[0]
		}
		if len(stepTimeouts) > 1 && stepTimeouts[1] != "" {
			step2["timeOut"] = stepTimeouts[1]
		}
		res := post(contract.Prefix+"/save", portalInput{
			"amName": name, "amVersion": "1", "amType": "app", "share": "N",
			"steps": []portalInput{step1, step2},
		}, 200)
		id := portalText(res, "data")
		if !recSuccess(res) || id == "" {
			t.Fatalf("save model %s failed: %+v", name, res)
		}
		return id
	}

	// Seed target hosts in main environment (Z4 host-scope check).
	for _, hSpec := range [][2]string{
		{"h25-a", "10.25.0.1"}, {"h25-b", "10.25.0.2"},
		{"h25-f1", "10.25.0.11"}, {"h25-f2", "10.25.0.12"},
		{"h25-a1", "10.25.0.21"}, {"h25-a2", "10.25.0.22"},
	} {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES($1,'main',$2,'staging',$3,$4)`, "node-"+hSpec[0], hSpec[0], hSpec[1], releaseHash([]byte("tok-"+hSpec[0]))); err != nil {
			t.Fatal(err)
		}
	}

	// --- Scenario 1: Service catalog deployTimeout=5400 -> watch expiry -> unconfirmed -> late success advances svc-2 ---
	exec(`INSERT INTO delivery_projects(id,name,version) VALUES('proj-25-ok','Project 25 OK','1')`)
	catResp := post(preparation.CatalogPrefix, portalInput{
		"serviceName": "svc-cat-1", "serviceLevel": "1", "appId": "main",
		"templateMatch": "match-1", "deployType": "ECS", "deployTimeout": 5400,
	}, 200)
	if !recSuccess(catResp) {
		t.Fatalf("create service catalog with deployTimeout failed: %+v", catResp)
	}
	model1 := saveCatalogModel("Model-25-1", "grp-25-1", nil)
	model2 := saveCatalogModel("Model-25-2", "grp-25-2", nil)
	p1, _ := json.Marshal(portalInput{"id": model1, "appid": "main", "serviceConfig": []portalInput{
		{"key": "catalogHosts", "type": "hosts", "value": []portalInput{{"hostName": "h25-a", "ip": "10.25.0.1"}}},
	}})
	p2, _ := json.Marshal(portalInput{"id": model2, "appid": "main", "serviceConfig": []portalInput{
		{"key": "catalogHosts", "type": "hosts", "value": []portalInput{{"hostName": "h25-b", "ip": "10.25.0.2"}}},
	}})
	exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
VALUES('svc-25-1','proj-25-ok',$1,'svc-cat-1','Model-25-1','main','appDeploy','M1',1,'suspend',$2),
      ('svc-25-2','proj-25-ok',$3,'svc-cat-2','Model-25-2','main','appDeploy','M1',1,'suspend',$4)`,
		model1, string(p1), model2, string(p2))

	batchRes := post(engineeringAPI+"/start/deploy/batch?projectId=proj-25-ok&deployLevel=M1", []string{"svc-25-1", "svc-25-2"}, 200)
	if !recSuccess(batchRes) {
		t.Fatalf("start M1 batch failed: %+v", batchRes)
	}
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("ProcessEngineering dispatch svc-25-1 failed: worked=%t err=%v", worked, err)
	}
	var job1ID, job1Timeout, item1State string
	var deadlineSecs float64
	if err := envDB.QueryRowContext(ctx, `SELECT i.state, i.receipt->>'jobId', EXTRACT(EPOCH FROM (i.deadline - clock_timestamp())), d.payload->>'timeOut'
 FROM delivery_engineering_items i JOIN deploy_stacks d ON d.family='dp_appmodel_job_t' AND d.id=i.receipt->>'jobId'
 WHERE i.service='svc-25-1'`).Scan(&item1State, &job1ID, &deadlineSecs, &job1Timeout); err != nil {
		t.Fatalf("query admitted job1: %v", err)
	}
	if item1State != "watch" || job1Timeout != "5400" || deadlineSecs < 5000 || deadlineSecs > 5500 {
		t.Fatalf("expected watch with catalog timeout 5400s, got state=%q jobTimeout=%q deadlineIn=%.0fs", item1State, job1Timeout, deadlineSecs)
	}

	// Expire watch deadline while job1 is still 'create' (unfinished).
	exec(`UPDATE delivery_engineering_items SET deadline=clock_timestamp()-interval '5 seconds', due=clock_timestamp()-interval '1 second' WHERE service='svc-25-1'`)
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("ProcessEngineering expire svc-25-1 failed: worked=%t err=%v", worked, err)
	}
	var svc1Status, svc2ItemState, svc2Status, runState string
	var runEnded bool
	if err := envDB.QueryRowContext(ctx, `SELECT i1.state, l1.status, i2.state, l2.status, r.state, r.ended IS NOT NULL
 FROM delivery_engineering_items i1
 JOIN delivery_service_logs l1 ON l1.id=i1.service
 JOIN delivery_engineering_items i2 ON i2.run_id=i1.run_id AND i2.service='svc-25-2'
 JOIN delivery_service_logs l2 ON l2.id=i2.service
 JOIN delivery_engineering_runs r ON r.id=i1.run_id
 WHERE i1.service='svc-25-1'`).Scan(&item1State, &svc1Status, &svc2ItemState, &svc2Status, &runState, &runEnded); err != nil {
		t.Fatalf("query post-expiry state: %v", err)
	}
	if item1State != "unconfirmed" || svc1Status != "unconfirmed" || svc2ItemState != "waiting" || runEnded {
		t.Fatalf("expected unconfirmed without cancelling svc-25-2, got item1=%q svc1=%q item2=%q svc2=%q run=%q ended=%t",
			item1State, svc1Status, svc2ItemState, svc2Status, runState, runEnded)
	}

	// Unified executions endpoint must surface "unconfirmed" & include statusDictionary entries.
	var execOut map[string]any
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/executions?type=engineering_run&status=unconfirmed", nil, admin, 200, &execOut)
	itemsList, _ := execOut["items"].([]any)
	if len(itemsList) == 0 {
		t.Fatalf("expected unconfirmed engineering run in /executions filter, got %+v", execOut)
	}
	dictRaw, _ := json.Marshal(execOut["statusDictionary"])
	if !strings.Contains(string(dictRaw), `"unconfirmed"`) || !strings.Contains(string(dictRaw), `"manual_intervention"`) {
		t.Fatalf("statusDictionary missing unconfirmed/manual_intervention: %s", string(dictRaw))
	}

	// Suggestion 6.3: deploy-mode edit rejected while service is unconfirmed.
	identityRequest(t, h, http.MethodPut, "/api/v1/environments/main/delivery/projects/proj-25-ok/services/svc-25-1/deploy-mode",
		map[string]any{"deployMode": "template"}, admin, 409, nil)

	// Issue 26a: retry while previous job is still running MUST be rejected without launching a second job.
	retryRes := post(engineeringServiceAPI+"/retry?id=svc-25-1", nil, 200)
	if recSuccess(retryRes) {
		t.Fatalf("expected retry to be rejected while previous job is running, got %+v", retryRes)
	}
	var unfinishedCount int
	if err := envDB.QueryRowContext(ctx, `SELECT count(*) FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND payload->>'amId'=$1 AND lower(payload->>'status') IN ('create','running')`, model1).Scan(&unfinishedCount); err != nil || unfinishedCount != 1 {
		t.Fatalf("expected exactly 1 unfinished job for model1, got %d err=%v", unfinishedCount, err)
	}

	// Reconcile check while job1 still running -> stays unconfirmed.
	var recCheck map[string]any
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/delivery/projects/proj-25-ok/services/svc-25-1/reconcile",
		map[string]any{"action": "check"}, admin, 200, &recCheck)
	if recCheck["state"] != "unconfirmed" || recCheck["reconciled"] != false {
		t.Fatalf("expected check to keep unconfirmed while running, got %+v", recCheck)
	}

	// Now let original job1 finish with 'success' after deadline -> must write back success AND advance svc-25-2!
	exec(`UPDATE deploy_stacks SET payload=jsonb_set(payload,'{status}','"success"') WHERE family='dp_appmodel_job_t' AND id=$1`, job1ID)
	exec(`UPDATE delivery_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE service='svc-25-1'`)
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("ProcessEngineering late writeback svc-25-1 failed: worked=%t err=%v", worked, err)
	}
	// Dispatch svc-25-2 now that svc-25-1 succeeded!
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("ProcessEngineering dispatch svc-25-2 failed: worked=%t err=%v", worked, err)
	}
	var job2ID string
	if err := envDB.QueryRowContext(ctx, `SELECT receipt->>'jobId' FROM delivery_engineering_items WHERE service='svc-25-2' AND state='watch'`).Scan(&job2ID); err != nil || job2ID == "" {
		t.Fatalf("expected svc-25-2 to advance to watch after svc-25-1 late success: job2=%q err=%v", job2ID, err)
	}
	exec(`UPDATE deploy_stacks SET payload=jsonb_set(payload,'{status}','"success"') WHERE family='dp_appmodel_job_t' AND id=$1`, job2ID)
	exec(`UPDATE delivery_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE service='svc-25-2'`)
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("ProcessEngineering finish svc-25-2 failed: worked=%t err=%v", worked, err)
	}
	if err := envDB.QueryRowContext(ctx, `SELECT l1.status, l2.status, r.state FROM delivery_service_logs l1
 JOIN delivery_service_logs l2 ON l2.id='svc-25-2'
 JOIN delivery_engineering_runs r ON r.project='proj-25-ok'
 WHERE l1.id='svc-25-1'`).Scan(&svc1Status, &svc2Status, &runState); err != nil {
		t.Fatalf("query final success states: %v", err)
	}
	if svc1Status != "success" || svc2Status != "success" || runState != "success" {
		t.Fatalf("expected both services & run to succeed, got svc1=%q svc2=%q run=%q", svc1Status, svc2Status, runState)
	}

	// --- Scenario 2: Template step timeout sum (2400+1800=4200) -> expiry -> late fail cancels svc-f2 ---
	exec(`INSERT INTO delivery_projects(id,name,version) VALUES('proj-25-fail','Project 25 Fail','1')`)
	modelSum := saveCatalogModel("Model-25-Sum", "grp-25-sum", []string{"2400", "1800"})
	modelNext := saveCatalogModel("Model-25-Next", "grp-25-next", nil)
	pf1, _ := json.Marshal(portalInput{"id": modelSum, "appid": "main", "serviceConfig": []portalInput{
		{"key": "catalogHosts", "type": "hosts", "value": []portalInput{{"hostName": "h25-f1", "ip": "10.25.0.11"}}},
	}})
	pf2, _ := json.Marshal(portalInput{"id": modelNext, "appid": "main", "serviceConfig": []portalInput{
		{"key": "catalogHosts", "type": "hosts", "value": []portalInput{{"hostName": "h25-f2", "ip": "10.25.0.12"}}},
	}})
	exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
VALUES('svc-25-f1','proj-25-fail',$1,'svc-sum-1','Model-25-Sum','main','appDeploy','M1',1,'suspend',$2),
      ('svc-25-f2','proj-25-fail',$3,'svc-sum-2','Model-25-Next','main','appDeploy','M1',1,'suspend',$4)`,
		modelSum, string(pf1), modelNext, string(pf2))
	if res := post(engineeringAPI+"/start/deploy/batch?projectId=proj-25-fail&deployLevel=M1", []string{"svc-25-f1", "svc-25-f2"}, 200); !recSuccess(res) {
		t.Fatalf("start fail batch: %+v", res)
	}
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("dispatch svc-25-f1: %t %v", worked, err)
	}
	var jobF1ID, jobF1Timeout string
	if err := envDB.QueryRowContext(ctx, `SELECT i.receipt->>'jobId', d.payload->>'timeOut'
 FROM delivery_engineering_items i JOIN deploy_stacks d ON d.family='dp_appmodel_job_t' AND d.id=i.receipt->>'jobId'
 WHERE i.service='svc-25-f1'`).Scan(&jobF1ID, &jobF1Timeout); err != nil {
		t.Fatalf("query jobF1: %v", err)
	}
	if jobF1Timeout != "4200" {
		t.Fatalf("expected job timeOut=4200 from step timeout sum (2400+1800), got %q", jobF1Timeout)
	}
	exec(`UPDATE delivery_engineering_items SET deadline=clock_timestamp()-interval '5 seconds', due=clock_timestamp()-interval '1 second' WHERE service='svc-25-f1'`)
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("expire svc-25-f1: %t %v", worked, err)
	}
	// Mark underlying job fail -> svc-25-f1 becomes fail, svc-25-f2 cancelled.
	exec(`UPDATE deploy_stacks SET payload=jsonb_set(payload,'{status}','"fail"') WHERE family='dp_appmodel_job_t' AND id=$1`, jobF1ID)
	exec(`UPDATE delivery_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE service='svc-25-f1'`)
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("late fail writeback svc-25-f1: %t %v", worked, err)
	}
	if err := envDB.QueryRowContext(ctx, `SELECT l1.status, l2.status, i2.state, r.state FROM delivery_service_logs l1
 JOIN delivery_service_logs l2 ON l2.id='svc-25-f2'
 JOIN delivery_engineering_items i2 ON i2.service='svc-25-f2'
 JOIN delivery_engineering_runs r ON r.id=i2.run_id
 WHERE l1.id='svc-25-f1'`).Scan(&svc1Status, &svc2Status, &svc2ItemState, &runState); err != nil {
		t.Fatalf("query late fail states: %v", err)
	}
	if svc1Status != "fail" || svc2Status != "cancel" || svc2ItemState != "cancel" || runState != "fail" {
		t.Fatalf("expected late fail to cancel svc-25-f2, got svc1=%q svc2=%q item2=%q run=%q", svc1Status, svc2Status, svc2ItemState, runState)
	}

	// --- Scenario 3: Explicit reconcile abandon + stale-fail retry guard when previous job still runs ---
	exec(`INSERT INTO delivery_projects(id,name,version) VALUES('proj-25-ab','Project 25 Abandon','1')`)
	modelAb1 := saveCatalogModel("Model-25-Ab1", "grp-25-ab1", nil)
	modelAb2 := saveCatalogModel("Model-25-Ab2", "grp-25-ab2", nil)
	pa1, _ := json.Marshal(portalInput{"id": modelAb1, "appid": "main", "serviceConfig": []portalInput{
		{"key": "catalogHosts", "type": "hosts", "value": []portalInput{{"hostName": "h25-a1", "ip": "10.25.0.21"}}},
	}})
	pa2, _ := json.Marshal(portalInput{"id": modelAb2, "appid": "main", "serviceConfig": []portalInput{
		{"key": "catalogHosts", "type": "hosts", "value": []portalInput{{"hostName": "h25-a2", "ip": "10.25.0.22"}}},
	}})
	exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
VALUES('svc-25-a1','proj-25-ab',$1,'svc-ab-1','Model-25-Ab1','main','appDeploy','M1',1,'suspend',$2),
      ('svc-25-a2','proj-25-ab',$3,'svc-ab-2','Model-25-Ab2','main','appDeploy','M1',1,'suspend',$4)`,
		modelAb1, string(pa1), modelAb2, string(pa2))
	if res := post(engineeringAPI+"/start/deploy/batch?projectId=proj-25-ab&deployLevel=M1", []string{"svc-25-a1", "svc-25-a2"}, 200); !recSuccess(res) {
		t.Fatalf("start abandon batch: %+v", res)
	}
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("dispatch svc-25-a1: %t %v", worked, err)
	}
	exec(`UPDATE delivery_engineering_items SET deadline=clock_timestamp()-interval '5 seconds', due=clock_timestamp()-interval '1 second' WHERE service='svc-25-a1'`)
	if worked, err := s.ProcessEngineering(ctx); err != nil || !worked {
		t.Fatalf("expire svc-25-a1: %t %v", worked, err)
	}
	var abOut map[string]any
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/delivery/projects/proj-25-ab/services/svc-25-a1/reconcile",
		map[string]any{"action": "abandon", "reason": "确认人工放弃"}, admin, 200, &abOut)
	if abOut["abandoned"] != true || abOut["state"] != "fail" {
		t.Fatalf("expected abandon reconcile to fail svc-25-a1, got %+v", abOut)
	}
	if err := envDB.QueryRowContext(ctx, `SELECT status FROM delivery_service_logs WHERE id='svc-25-a2'`).Scan(&svc2Status); err != nil || svc2Status != "cancel" {
		t.Fatalf("expected abandon to cancel subsequent M1 service svc-25-a2, got %q err=%v", svc2Status, err)
	}

	// Simulate legacy/stale 'fail' service record whose callback_parameter points to an actually-running job -> retry MUST reject!
	exec(`INSERT INTO deploy_stacks(family,id,payload) VALUES('dp_appmodel_job_t','stale-running-job','{"jobId":"stale-running-job","appId":"main","amId":"m-stale","status":"running"}')`)
	exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter,callback_parameter)
VALUES('svc-25-stale','proj-25-ab',$1,'svc-stale','Model-25-Ab1','main','appDeploy','M1',1,'fail',$2,'{"provider":"appDeploy","appId":"main","jobId":"stale-running-job"}')`, modelAb1, string(pa1))
	if staleRetry := post(engineeringServiceAPI+"/retry?id=svc-25-stale", nil, 200); recSuccess(staleRetry) {
		t.Fatalf("expected retry on stale-fail service with still-running job to be rejected, got %+v", staleRetry)
	}
}

// TestTemplateSameTargetMutualExclusionPostgres verifies Issue 26b:
// Submitting the same template against an overlapping host while an unfinished
// job exists is rejected; submitting against a disjoint host succeeds; once the
// first job finishes, submitting against the original host succeeds again.
func TestTemplateSameTargetMutualExclusionPostgres(t *testing.T) {
	ctx := t.Context()
	s, h := previousProjection(t, Options{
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
