package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hiops/internal/agent"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/observe"
	"hiops/internal/store"
)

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
		Delivery:       delivery.Options{CredentialKey: strings.Repeat("8b", 32)},
	}
	s, e := New(ctx, db, opts)
	if e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	user := grantProjectionUser(t, h, admin, "main", "delivery-reader", "viewer")
	viewer := loginProjectionUser(t, h, user.Username)
	var created portalInput
	identityRequest(t, h, "POST", deploy.Prefix+"/save", portalInput{"amName": "基础控制", "amVersion": "1", "amType": "app", "share": "N", "steps": []any{portalInput{"stepType": "startStep", "stepName": "继续部署"}}}, admin, 200, &created)
	model, ok := created["data"].(string)
	if !ok || model == "" {
		t.Fatal(created)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('engineering','delivery','1'),('other','second','1')`)
	exec(`INSERT INTO legacy_deploy_service_list(id,service_name,app_id,template_match) VALUES('svc-one','one','main','one'),('svc-two','two','main','two')`)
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
		exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,stage,deploy_parameter,start_result,dialing_test)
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
		ok, e := run.processEngineering(ctx)
		if e != nil || ok != did {
			t.Fatalf("worker got %v %v want %v", ok, e, did)
		}
	}
	const project = "projectId=engineering"
	const batch = "/start/deploy/batch?" + project + "&deployLevel=M2&finishStopIds=one"
	identityRequest(t, h, "POST", engineeringAPI+batch, []string{"one", "two"}, viewer, 403, nil)
	call("POST", batch, []string{"one", "foreign"}, admin, false)
	call("POST", batch, []string{"one", "two"}, admin, true)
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
	e = db.QueryRow(`SELECT (SELECT status FROM legacy_deploy_service_log WHERE id='one'),(SELECT status FROM legacy_deploy_service_log WHERE id='two'),callback_parameter::jsonb->>'jobId' FROM legacy_deploy_service_log WHERE id='one'`).Scan(&first, &second, &receipt)
	if e != nil || first != "success" || second != "create" || receipt == "" {
		t.Fatal("pause did not preserve untouched service", first, second, receipt, e)
	}
	again, e := New(ctx, db, opts)
	if e != nil {
		t.Fatal(e)
	}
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
	if e = db.QueryRow("SELECT status FROM legacy_deploy_service_log WHERE id='iac'").Scan(&iacStatus); e != nil || iacStatus != "fail" {
		t.Fatalf("retired iac deploy must fail closed, got %q (%v)", iacStatus, e)
	}
	// Native self-hosted service checks execute on start & test stages with zero external providers.
	call("POST", "/start/start/single?"+project+"&deployLevel=M2&id=one", nil, admin, true)
	work(again, true)
	if probes.Load() != 1 {
		t.Fatal("missing native platform HTTP start check", probes.Load())
	}
	call("POST", "/start/test/batch?"+project+"&deployLevel=M2", []string{"one", "two"}, admin, true)
	call("POST", "/cancel/batch?"+project, nil, admin, true)
	work(again, false)
	var records int
	if e = db.QueryRow("SELECT count(*) FROM " + store.LegacyTablePrefix + "engineering_runs WHERE ended IS NOT NULL").Scan(&records); e != nil || records != 5 {
		t.Fatal("durable receipts", records, e)
	}
	if e = db.QueryRow("SELECT start_result FROM legacy_deploy_service_log WHERE id='one'").Scan(&receipt); e != nil || !strings.Contains(receipt, "service_check") {
		t.Fatalf("missing start service_check receipt %v %v", receipt, e)
	}
	if data := call("GET", "/taskid/list", nil, viewer, true); fmt.Sprint(data) != "[]" {
		t.Fatal("pending after completion", data)
	}
	call("POST", "/start/start/batch?"+project+"&deployLevel=M2", []string{"one", "two"}, admin, true)
	for range 2 {
		work(again, true)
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
	if e = db.QueryRow("SELECT count(*) FROM " + store.LegacyTablePrefix + "engineering_runs WHERE ended IS NULL").Scan(&running); e != nil || running != 1 {
		t.Fatal("non-atomic test-all", running, e)
	}
	call("POST", "/cancel/single?"+project+"&id=iac", nil, admin, true)
}
func recSuccess(r portalInput) bool { return r["code"] == "200" }

func TestEngineeringSchedulerInstallsBoundArtifactOnNode(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()
	opts := Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")}
	s, e := New(ctx, db, opts)
	if e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	artifact := []byte("verified native engineering artifact\n")
	config := "priority=engineering\n"
	nodeToken := strings.Repeat("25", 32)
	exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES('engineering-node','main','原工程目标','staging','fixture',$1)", releaseHash([]byte(nodeToken)))
	exec("INSERT INTO " + store.LegacyTablePrefix + "config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('eng-key','main','main','staging','staging','Engineering settings','release',1)")
	exec("INSERT INTO "+store.LegacyTablePrefix+"config_revision(file_id,revision,version_id,contents,content_encoding) VALUES('eng-key',1,'eng-config',convert_to($1,'UTF8'),'utf8')", config)
	exec("INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('eng-artifact','main','main','release','engineering','1','payload',$1,octet_length($2::bytea),'inline','inline://eng-artifact','Release',$2::bytea)", releaseHash(artifact), artifact)
	exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES('eng','工程','1')")
	binding := portalInput{"goRelease": portalInput{"name": "rollout", "application": "demo", "environment": "staging", "artifactId": "eng-artifact", "configVersionId": "eng-config", "nodeIds": []string{"engineering-node"}}}
	raw, _ := json.Marshal(binding)
	exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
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
	call("start?projectId=eng", nil, true)
	call("schedule", nil, true)
	call("schedule", nil, true)
	var release string
	if e = db.QueryRow("SELECT callback_parameter::jsonb->>'releaseId' FROM legacy_deploy_service_log WHERE id='service'").Scan(&release); e != nil || release == "" {
		t.Fatal(release, e)
	}
	call("retry?id=service", nil, false)
	var cancelled portalInput
	identityRequest(t, h, "POST", engineeringAPI+"/cancel/batch?projectId=eng", nil, admin, 200, &cancelled)
	if !recSuccess(cancelled) {
		t.Fatal(cancelled)
	}
	var releaseState string
	if e = db.QueryRow("SELECT status FROM relay_releases WHERE id=$1", release).Scan(&releaseState); e != nil || releaseState != "cancelled" {
		t.Fatal("engineering cancel did not reach the native release", releaseState, e)
	}
	call("goon?id=service", nil, true)
	var serviceState string
	if e = db.QueryRow("SELECT status FROM legacy_deploy_service_log WHERE id='service'").Scan(&serviceState); e != nil || serviceState != "cancel" {
		t.Fatal("engineering cancel did not preserve the native receipt", serviceState, e)
	}
	cancelledRelease := release
	call("retry?id=service", nil, true)
	call("schedule", nil, true)
	if e = db.QueryRow("SELECT callback_parameter::jsonb->>'releaseId' FROM legacy_deploy_service_log WHERE id='service'").Scan(&release); e != nil ||
		release == "" || release == cancelledRelease {
		t.Fatal("permitted retry did not create a distinct deployment", release, e)
	}
	if _, err := db.Exec("DELETE FROM legacy_deploy_service_log WHERE id='service'"); err == nil {
		t.Fatal("running engineering evidence was deleted")
	}
	api := httptest.NewServer(h)
	defer api.Close()
	root := t.TempDir()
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
		if e = db.QueryRow("SELECT status FROM relay_releases WHERE id=$1", release).Scan(&state); e != nil {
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
	call("dialingtest?id=service", nil, true)
	call("schedule", nil, true)
	call("dialingstart?id=service", nil, true)
	call("schedule", nil, true)
	call("dialingtest/all?projectId=eng", nil, true)
	call("schedule", nil, true)
	call("retry/batch", []string{"service", "missing-service"}, false)
	var n int
	if e = db.QueryRow("SELECT count(*) FROM " + store.LegacyTablePrefix + "engineering_runs WHERE ended IS NULL").Scan(&n); e != nil || n != 1 {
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
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	if _, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES ('group-eng','原运行组工程','1');
 INSERT INTO ` + store.LegacyTablePrefix + `deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','group-member','{"amId":"group-member","amName":"组内控制步骤","appId":"main","steps":[{"stepType":"startStep","stepName":"开始"}]}'),
 ('dp_appmodelgroup_t','deployment-group','{"id":"deployment-group","groupName":"运行组","appId":"main","amMembers":[{"amId":"group-member","aliaName":"first"}]}');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,deploy_parameter)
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
		if done, err := s.processEngineering(ctx); err != nil || !done {
			t.Fatal(done, err)
		}
		var id, state, child string
		err = db.QueryRow(`SELECT d.id,l.status,d.payload#>>'{groupMembers,0,jobId}' FROM legacy_deploy_service_log l
 JOIN `+store.LegacyTablePrefix+`deployment_doc d ON d.id=l.callback_parameter::jsonb->>'id' AND d.family='dp_appmodelgroupjob_t'
 WHERE l.id='group-row' AND l.callback_parameter::jsonb->>'templateType'='groupModel' AND d.payload->>'appId'='main'`).Scan(&id, &state, &child)
		if err != nil || state != "success" || child == "" || id == first {
			t.Fatal(id, state, child, err)
		}
		first = id
	}
}
