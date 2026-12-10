package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/approval"
	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func TestExecutionRecordsAndUnifiedApprovalPoliciesPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{
		Delivery: delivery.Options{CredentialKey: strings.Repeat("49", 32)},
	})
	db := s.DB

	admin := loginProjectionUser(t, h, "admin")
	opUser := grantProjectionUser(t, h, admin, "main", "p409-op", "operator")
	opCookie := loginProjectionUser(t, h, opUser.Username)
	admin2User := grantProjectionUser(t, h, admin, "main", "p409-admin2", "admin")
	admin2Cookie := loginProjectionUser(t, h, admin2User.Username)
	viewer := grantProjectionUser(t, h, admin, "main", "p409-viewer", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)

	doJSON := func(method, path string, body any, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, "https://hiops.local"+path, bytes.NewReader(raw))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// =========================================================================
	// 1. Unified Execution Records View across all 5 execution types (方案 6.7)
	// =========================================================================
	now := time.Now().UTC().Truncate(time.Second)
	tOld := now.Add(-48 * time.Hour)
	tMid := now.Add(-2 * time.Hour)
	tNew := now.Add(-10 * time.Minute)

	// Seed one record in each of the 5 execution tables/domains.
	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	bodyBytes := []byte("exec-view-payload")
	execSQL(`INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES('exec-ops-1','巡检脚本作业','main','runscript','success','{}',60,0,'initial-admin','initial-admin',$1,$1,$1)`, tOld)
	execSQL(`INSERT INTO ops_job_log_t(id,job_oid,running_log,created_date,created_by)
 VALUES('exec-ops-1','exec-ops-1','[{"taskType":"done","message":"ok"}]',$1,'initial-admin')`, tOld)
	execSQL(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload)
 VALUES('dp_appmodel_job_t','exec-stack-1',jsonb_build_object(
  'jobId','exec-stack-1','jobName','支付堆栈部署','amName','pay-template','appId','main',
  'targetEnvironment','staging','status','fail','createBy','initial-admin','createDate',$1::text
 ))`, tMid.Format("2006-01-02 15:04:05"))
	execSQL(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body)
 VALUES('exec-art-1','main','main','release','billing-svc','1.2.3','billing.bin',$1,octet_length($2::bytea),'inline','inline://exec-art-1','Release',$2::bytea)`, releaseHash(bodyBytes), bodyBytes)
	execSQL(`INSERT INTO ` + store.LegacyTablePrefix + `config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version)
 VALUES('exec-cfg-1','main','main','staging','staging','billing.conf','release',1),
       ('exec-cfg-prod','main','main','production','production','billing-prod.conf','release',1)`)
	execSQL(`INSERT INTO ` + store.LegacyTablePrefix + `config_revision(file_id,revision,version_id,contents,content_encoding)
 VALUES('exec-cfg-1',1,'exec-cfgv-1',convert_to('PORT=8080','UTF8'),'utf8'),
       ('exec-cfg-prod',1,'exec-cfgv-prod',convert_to('PORT=8443','UTF8'),'utf8')`)
	execSQL(`INSERT INTO relay_releases(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,operation,requested_by,request_hash,created_at)
 VALUES('exec-rel-1','main','账单灰度发布','billing-svc','staging','exec-art-1','billing-svc','1.2.3','billing.bin',$1,octet_length($2::bytea),'exec-cfgv-1','PORT=8080',$1,'running','deploy','initial-admin','exec-rel-hash',$3)`, releaseHash(bodyBytes), bodyBytes, tNew)
	execSQL(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('exec-proj-1','核心交付工程','2.0.0')`)
	execSQL(`INSERT INTO `+store.LegacyTablePrefix+`engineering_runs(id,project,task_key,stage,level,actor,state,started)
 VALUES('exec-eng-1','exec-proj-1','singleTaskId_exec-svc-1','deploy','M1','initial-admin','fail',$1)`, tNew)
	execSQL(`INSERT INTO flow_templates(project_id,id,name,revision) VALUES('main','exec-flow-tpl','夜间编排',1)`)
	execSQL(`INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('main','exec-flow-tpl',1,'{"name":"夜间编排","steps":[]}'::jsonb)`)
	execSQL(`INSERT INTO flow_runs(project_id,id,template,revision,owner_id,state,intent_key,fingerprint,created_at)
 VALUES('main','exec-flow-1','exec-flow-tpl',1,'initial-admin','succeeded','ik-exec-1','fp-exec-1',$1)`, tNew)

	var allExec struct {
		Items            []ExecutionRecordView  `json:"items"`
		Total            int                    `json:"total"`
		CountsByType     map[string]int         `json:"countsByType"`
		StatusDictionary []ExecutionStatusEntry `json:"statusDictionary"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions", nil, viewerCookie, 200, &allExec)
	if allExec.Total != 5 || len(allExec.StatusDictionary) != 6 {
		t.Fatalf("expected 5 unified execution records across 5 types and 6 statuses, got total=%d counts=%+v", allExec.Total, allExec.CountsByType)
	}
	for _, typ := range []string{ExecTypeOpsJob, ExecTypeDeployStack, ExecTypeRelease, ExecTypeEngineeringRun, ExecTypeWorkflowRun} {
		if allExec.CountsByType[typ] != 1 {
			t.Fatalf("expected count=1 for type %s, got %+v", typ, allExec.CountsByType)
		}
	}

	// Filter by type.
	var byType struct {
		Items []ExecutionRecordView `json:"items"`
		Total int                   `json:"total"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?type=ops_job,release", nil, viewerCookie, 200, &byType)
	if byType.Total != 2 {
		t.Fatalf("expected 2 records for ops_job,release, got %+v", byType)
	}

	// Filter by normalized status=failed (catches both deploy_stack 'fail' and engineering_run 'fail').
	var byStatus struct {
		Items []ExecutionRecordView `json:"items"`
		Total int                   `json:"total"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?status=failed", nil, viewerCookie, 200, &byStatus)
	if byStatus.Total != 2 {
		t.Fatalf("expected 2 failed records across engines, got %+v", byStatus)
	}

	// Filter by time window (excludes 48h-old ops_job).
	var byTime struct {
		Total int `json:"total"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?from="+tMid.Add(-time.Minute).Format(time.RFC3339), nil, viewerCookie, 200, &byTime)
	if byTime.Total != 4 {
		t.Fatalf("expected 4 recent records since tMid, got %d", byTime.Total)
	}

	// Filter by object.
	var byObj struct {
		Items []ExecutionRecordView `json:"items"`
		Total int                   `json:"total"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?object=billing-svc", nil, viewerCookie, 200, &byObj)
	if byObj.Total != 1 || byObj.Items[0].ID != "exec-rel-1" {
		t.Fatalf("expected billing-svc release match, got %+v", byObj)
	}

	// Detail endpoint resolves every single type cleanly.
	for _, probe := range []struct{ typ, id string }{
		{ExecTypeOpsJob, "exec-ops-1"},
		{ExecTypeDeployStack, "exec-stack-1"},
		{ExecTypeRelease, "exec-rel-1"},
		{ExecTypeEngineeringRun, "exec-eng-1"},
		{ExecTypeWorkflowRun, "exec-flow-1"},
	} {
		var det map[string]any
		identityRequest(t, h, "GET", "/api/v1/environments/main/executions/"+probe.typ+"/"+probe.id, nil, viewerCookie, 200, &det)
		if det["id"] != probe.id || det["type"] != probe.typ {
			t.Fatalf("unexpected detail for %s/%s: %+v", probe.typ, probe.id, det)
		}
	}

	// =========================================================================
	// 2. Protected Target Change Policy Across ALL 3 Deploy Paths (方案 6.7)
	// =========================================================================
	execSQL(`INSERT INTO project_environments(project_id,slug,name,protected) VALUES('main','production','生产',true)
 ON CONFLICT(project_id,slug) DO UPDATE SET protected=true`)
	execSQL(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash,last_seen) VALUES
  ('p409-prod-node','main','prod-host-01','production','10.49.0.10',$1,now()),
  ('p409-stg-node','main','stg-host-01','staging','10.49.0.20',$2,now())`,
		releaseHash([]byte("tok-prod-p409")), releaseHash([]byte("tok-stg-p409")))

	// Path 1 (Release): direct release to protected target "production" is rejected.
	relDeny := doJSON("POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "direct-prod-release", "application": "billing-svc", "environment": "production",
		"artifactId": "exec-art-1", "configVersionId": "exec-cfgv-prod", "nodeIds": []string{"p409-prod-node"},
	}, opCookie, nil)
	if relDeny.Code != 403 && relDeny.Code != 409 && relDeny.Code != 400 {
		t.Fatalf("expected direct release to protected target to be denied, got HTTP %d: %s", relDeny.Code, relDeny.Body.String())
	}

	// Create a simple deploy template + a pending change plan for "production".
	saveTplRec := doJSON("POST", deploy.Prefix+"/save", map[string]any{
		"amName": "protected-tpl", "amVersion": "1.0", "amType": "app", "share": "N",
		"steps": []map[string]any{{"stepType": "startStep", "stepName": "继续部署"}},
	}, admin, nil)
	var saveTplOut map[string]any
	_ = json.Unmarshal(saveTplRec.Body.Bytes(), &saveTplOut)
	if saveTplOut["code"] != "200" {
		t.Fatalf("failed to create deploy template: %s", saveTplRec.Body.String())
	}
	tplID := saveTplOut["data"].(string)

	// Create a change plan for production (still submitted/unapproved first).
	var createdChange struct {
		ID string `json:"id"`
	}
	chgRec := doJSON("POST", "/api/v1/environments/main/changes", changeSpec{
		Name:            "生产保护目标变更单",
		Application:     "billing-svc",
		Environment:     "production",
		ArtifactID:      "exec-art-1",
		ConfigVersionID: "exec-cfgv-prod",
		Rationale:       "P4-09 受保护目标变更验收",
		Acceptance:      "部署完成且运行正常",
		Batches:         [][]string{{"p409-prod-node"}},
	}, opCookie, map[string]string{"Idempotency-Key": "p409-chg-1"})
	if chgRec.Code != 201 {
		t.Fatalf("create change plan failed: HTTP %d %s", chgRec.Code, chgRec.Body.String())
	}
	_ = json.Unmarshal(chgRec.Body.Bytes(), &createdChange)

	// Path 2 (Deploy Stack): targeting protected "production" without changePlanId -> rejected; with unapproved changePlanId -> rejected!
	stackDenyNoChange := doJSON("POST", deploy.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "prod-stack-no-change", "amId": tplID, "regions": "global", "timeOut": "60",
		"targetEnvironment": "production",
	}, admin, nil)
	var stackDenyOut map[string]any
	_ = json.Unmarshal(stackDenyNoChange.Body.Bytes(), &stackDenyOut)
	if stackDenyOut["code"] == "200" {
		t.Fatalf("expected deployApp on protected target without change plan to fail: %+v", stackDenyOut)
	}

	stackDenyPending := doJSON("POST", deploy.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "prod-stack-pending-change", "amId": tplID, "regions": "global", "timeOut": "60",
		"targetEnvironment": "production", "changePlanId": createdChange.ID,
	}, admin, nil)
	_ = json.Unmarshal(stackDenyPending.Body.Bytes(), &stackDenyOut)
	if stackDenyOut["code"] == "200" {
		t.Fatalf("expected deployApp with unapproved change plan to fail: %+v", stackDenyOut)
	}

	// Independent approver (admin) approves the change plan -> deployApp now succeeds!
	approveRec := doJSON("POST", "/api/v1/environments/main/changes/"+createdChange.ID+"/actions", map[string]any{
		"action": "approve", "reason": "生产变更审批通过", "revision": 1,
	}, admin, map[string]string{"Idempotency-Key": "p409-chg-approve"})
	if approveRec.Code != 200 {
		t.Fatalf("approve change plan failed: HTTP %d %s", approveRec.Code, approveRec.Body.String())
	}

	stackOK := doJSON("POST", deploy.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "prod-stack-approved", "amId": tplID, "regions": "global", "timeOut": "60",
		"targetEnvironment": "production", "changePlanId": createdChange.ID,
	}, admin, nil)
	var stackOKOut map[string]any
	_ = json.Unmarshal(stackOK.Body.Bytes(), &stackOKOut)
	if stackOKOut["code"] != "200" {
		t.Fatalf("expected deployApp with approved change plan to succeed, got: %s", stackOK.Body.String())
	}

	// Path 3 (Delivery Engineering Service Deploy): template deploy targeting protected "production".
	if _, err := db.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('p409-svc-prod','exec-proj-1',$1,'prod-svc','protected-tpl','main','appDeploy','M1',1,'suspend',$2)`,
		tplID, `{"id":"`+tplID+`","appid":"main","deployMode":"template","targetEnvironment":"production"}`); err != nil {
		t.Fatal(err)
	}
	engDeny := doJSON("POST", engineeringAPI+"/start/deploy/single?projectId=exec-proj-1&deployLevel=M1&id=p409-svc-prod", nil, admin, nil)
	var engDenyOut map[string]any
	_ = json.Unmarshal(engDeny.Body.Bytes(), &engDenyOut)
	if engDenyOut["code"] == "200" {
		t.Fatalf("expected engineering template deploy to protected target without changePlanId to be denied: %+v", engDenyOut)
	}
	engOK := doJSON("POST", engineeringAPI+"/start/deploy/single?projectId=exec-proj-1&deployLevel=M1&id=p409-svc-prod&changePlanId="+createdChange.ID, nil, admin, nil)
	var engOKOut map[string]any
	_ = json.Unmarshal(engOK.Body.Bytes(), &engOKOut)
	if engOKOut["code"] != "200" {
		t.Fatalf("expected engineering template deploy with approved changePlanId to succeed: %s", engOK.Body.String())
	}

	// =========================================================================
	// 3. Delivery Service Deploy Mode ("template" vs "release") (方案 6.7)
	// =========================================================================
	if _, err := db.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('p409-svc-mode','exec-proj-1',$1,'mode-svc','protected-tpl','main','appDeploy','M1',1,'suspend','{"id":"`+tplID+`","appid":"main"}')`, tplID); err != nil {
		t.Fatal(err)
	}
	// Viewer cannot change deploy mode.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "template",
	}, viewerCookie, 403, nil)
	// Missing goRelease for release mode -> 400.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "release",
	}, opCookie, 400, nil)
	// Valid release mode -> 200, persisted with deployMode="release".
	var modeOut map[string]any
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "release",
		"goRelease": map[string]any{
			"name": "delivery-go-release", "application": "billing-svc", "environment": "staging",
			"artifactId": "exec-art-1", "configVersionId": "exec-cfgv-1", "nodeIds": []string{"p409-stg-node"},
		},
	}, opCookie, 200, &modeOut)
	if modeOut["deployMode"] != "release" {
		t.Fatalf("expected deployMode=release, got %+v", modeOut)
	}
	// Run engineering release deploy via queue + worker -> creates real relay_releases row!
	engRelRec := doJSON("POST", engineeringAPI+"/start/deploy/single?projectId=exec-proj-1&deployLevel=M1&id=p409-svc-mode", nil, admin, nil)
	var engRelOut map[string]any
	_ = json.Unmarshal(engRelRec.Body.Bytes(), &engRelOut)
	if engRelOut["code"] != "200" {
		t.Fatalf("engineering release-mode start failed: %s", engRelRec.Body.String())
	}
	// Step worker twice to process pending engineering items (first may be p409-svc-prod, second p409-svc-mode).
	for range 4 {
		worked, err := s.processEngineering(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			break
		}
	}
	var createdRelCount int
	if err := db.QueryRow(`SELECT count(*) FROM relay_releases WHERE name='delivery-go-release' AND project_id='main'`).Scan(&createdRelCount); err != nil || createdRelCount != 1 {
		t.Fatalf("expected engineering release-mode deploy to create relay_releases row, count=%d err=%v", createdRelCount, err)
	}
	// Switch back to template mode cleanly.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/projects/exec-proj-1/services/p409-svc-mode/deploy-mode", map[string]any{
		"deployMode": "template",
	}, opCookie, 200, &modeOut)
	if modeOut["deployMode"] != "template" {
		t.Fatalf("expected deployMode=template, got %+v", modeOut)
	}

	// =========================================================================
	// 4. Unified High-Risk Approval Policies Across ALL 6 Paths (方案 6.7 / 7.3)
	// =========================================================================
	setPolicy := func(op string, enabled bool) {
		t.Helper()
		identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-policies/"+op, map[string]any{
			"enabled": enabled, "ttlHours": 24,
		}, admin, 200, nil)
	}
	requestAndApproveRisk := func(op, resource string) string {
		t.Helper()
		var created map[string]any
		identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{
			"operation": op, "resource": resource, "reason": "P4-09 验收测试审批",
		}, opCookie, 201, &created)
		orderID := created["id"].(string)
		// Independent approver (admin) approves opUser's request.
		identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+orderID+"/decision", map[string]any{
			"action": "approve", "reason": "核验无误，同意放行",
		}, admin, 200, nil)
		return orderID
	}

	// Seed approved script + file in unified software_artifacts + transfer_file + stack for ops/deploy tests.
	const approvedScript = "echo p409-approved-ok"
	execSQL(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,source)
 VALUES('p409-file','main','main','repository','demo.cfg','demo.cfg','main/demo.cfg','S3File')`)
	execSQL(`INSERT INTO ` + store.LegacyTablePrefix + `transfer_file(appid,pathname,contents,sha256,owner_id)
 VALUES('main','/main/demo.cfg',convert_to('cfg=1','UTF8'),sha256(convert_to('cfg=1','UTF8')),'initial-admin')`)
	approvedDigest := releaseHash([]byte(approvedScript))
	execSQL(`INSERT INTO ops_script_t(id,appid,script_name,type,content,sha256,script_status,created_by,created_date,approved_by,approved_at)
 VALUES('p409-script-1','main','p409-ok','shell',$1,$2,'approved','initial-admin',now(),'initial-admin',now())`, approvedScript, approvedDigest)
	execSQL(`INSERT INTO ops_node_script_sync(node_id,project_id,node_name,synced_revision,synced_digests)
 SELECT id, project_id, name, 1, jsonb_build_array($1::text) FROM nodes WHERE project_id='main'`, approvedDigest)

	// Path 4a: file.dispatch (sendfile)
	setPolicy("file.dispatch", true)
	backupFalse := false
	jobMode := 0
	sendPayload := basicJobInput{
		Name: "p409-send", Type: "file", Mode: &jobMode, User: "root", Timeout: 300, AgentTag: 0,
		Servers: []basicServer{{HostName: "stg-host-01", Address: "10.49.0.20"}},
		Parameters: basicParameters{
			Name: "demo.cfg", Destination: "/tmp/demo.cfg", Source: "S3File",
			Package: "p409-file", Mode: "0644", Replace: &backupFalse,
		},
	}
	if rec := doJSON("POST", httpx.LegacyPrefix+"/foundation/api/basicom/sendfile/start", sendPayload, opCookie, nil); rec.Code != 403 {
		t.Fatalf("expected sendfile without approval order to be 403, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	sendOrder := requestAndApproveRisk("file.dispatch", "main")
	if rec := doJSON("POST", httpx.LegacyPrefix+"/foundation/api/basicom/sendfile/start", sendPayload, opCookie, map[string]string{"X-Approval-Order-Id": sendOrder}); rec.Code != 200 {
		t.Fatalf("expected sendfile with approved order to succeed, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	// One-time consumption: reusing the same order must fail with 403.
	if rec := doJSON("POST", httpx.LegacyPrefix+"/foundation/api/basicom/sendfile/start", sendPayload, opCookie, map[string]string{"X-Approval-Order-Id": sendOrder}); rec.Code != 403 {
		t.Fatalf("expected reused sendfile order to be rejected 403, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	setPolicy("file.dispatch", false)

	// Path 4b: file.collect (pushfile)
	setPolicy("file.collect", true)
	collectPayload := basicJobInput{
		Name: "p409-collect", Type: "file", Mode: &jobMode, User: "root", Timeout: 300, AgentTag: 0,
		Servers:    []basicServer{{HostName: "stg-host-01", Address: "10.49.0.20"}},
		Parameters: basicParameters{Path: "/var/log/demo.log"},
	}
	if rec := doJSON("POST", httpx.LegacyPrefix+"/foundation/api/basicom/pushfile/start", collectPayload, opCookie, nil); rec.Code != 403 {
		t.Fatalf("expected pushfile without approval order to be 403, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	collectOrder := requestAndApproveRisk("file.collect", "main")
	if rec := doJSON("POST", httpx.LegacyPrefix+"/foundation/api/basicom/pushfile/start", collectPayload, opCookie, map[string]string{"X-Approval-Order-Id": collectOrder}); rec.Code != 200 {
		t.Fatalf("expected pushfile with approved order to succeed, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	setPolicy("file.collect", false)

	// Path 4c: command.run (runscript)
	setPolicy("command.run", true)
	cmdPayload := basicJobInput{
		Name: "p409-cmd", Type: "script", Mode: &jobMode, User: "root", Timeout: 300, AgentTag: 0,
		Servers:    []basicServer{{HostName: "stg-host-01", Address: "10.49.0.20"}},
		Parameters: basicParameters{ScriptType: "shell", Script: approvedScript},
	}
	if rec := doJSON("POST", httpx.LegacyPrefix+"/foundation/api/basicom/runscript/start", cmdPayload, opCookie, nil); rec.Code != 403 {
		t.Fatalf("expected runscript without approval order to be 403, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	cmdOrder := requestAndApproveRisk("command.run", "main")
	if rec := doJSON("POST", httpx.LegacyPrefix+"/foundation/api/basicom/runscript/start", cmdPayload, opCookie, map[string]string{"X-Approval-Order-Id": cmdOrder}); rec.Code != 200 {
		t.Fatalf("expected runscript with approved order to succeed, got HTTP %d: %s", rec.Code, rec.Body.String())
	}
	setPolicy("command.run", false)

	// Path 4d: template.script (deploy template with script step — independent of command.run!)
	setPolicy("template.script", true)
	scriptTplRec := doJSON("POST", deploy.Prefix+"/save", map[string]any{
		"amName": "p409-script-tpl", "amVersion": "1.0", "amType": "app", "share": "N",
		"steps": []map[string]any{{
			"stepType": "script", "stepName": "执行脚本", "scriptType": "shell",
			"script": approvedScript, "execUser": "root", "hosts": []string{"stg-host-01"},
		}},
	}, admin, nil)
	var scriptTplOut map[string]any
	_ = json.Unmarshal(scriptTplRec.Body.Bytes(), &scriptTplOut)
	if scriptTplOut["code"] != "200" {
		t.Fatalf("failed to create script template: %s", scriptTplRec.Body.String())
	}
	scriptTplID := scriptTplOut["data"].(string)

	tplScriptDeny := doJSON("POST", deploy.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "tpl-script-deny", "amId": scriptTplID, "regions": "global", "timeOut": "60",
	}, opCookie, nil)
	var tplScriptOut map[string]any
	_ = json.Unmarshal(tplScriptDeny.Body.Bytes(), &tplScriptOut)
	if tplScriptOut["code"] == "200" {
		t.Fatalf("expected template script step without template.script approval order to fail: %+v", tplScriptOut)
	}
	tplScriptOrder := requestAndApproveRisk("template.script", "main")
	tplScriptOK := doJSON("POST", deploy.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "tpl-script-ok", "amId": scriptTplID, "regions": "global", "timeOut": "60",
	}, opCookie, map[string]string{"X-Approval-Order-Id": tplScriptOrder})
	_ = json.Unmarshal(tplScriptOK.Body.Bytes(), &tplScriptOut)
	if tplScriptOut["code"] != "200" {
		t.Fatalf("expected template script step with approved template.script order to succeed: %s", tplScriptOK.Body.String())
	}
	setPolicy("template.script", false)

	// Path 4e: stack.command (deploy stack ops command — independent of command.run!)
	setPolicy("stack.command", true)
	identityRequest(t, h, "PUT", "/api/v1/environments/main/deploy/templates/"+scriptTplID+"/stack-ops", map[string]any{
		"commands": []map[string]any{{
			"commandName": "reload-svc", "scriptId": "p409-script-1", "execUser": "root", "timeoutSeconds": 60,
		}},
	}, admin, 200, nil)
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload)
 VALUES('dp_stack_data_t','p409-stack-1',jsonb_build_object(
  'stackId','p409-stack-1','appId','main','appModelId',$1::text,'hostName','stg-host-01','hostIp','10.49.0.20','runUser','root'
 ))`, scriptTplID); err != nil {
		t.Fatal(err)
	}
	stackCmdDeny := doJSON("POST", deploy.StackPrefix+"/deployStack", map[string]any{
		"stackId": "p409-stack-1", "exceType": "reload-svc",
	}, admin2Cookie, nil)
	var stackCmdOut map[string]any
	_ = json.Unmarshal(stackCmdDeny.Body.Bytes(), &stackCmdOut)
	if stackCmdOut["code"] == "200" || !strings.Contains(portalText(stackCmdOut, "msg"), "审批") {
		t.Fatalf("expected stack command without stack.command approval order to be blocked by approval policy: %+v", stackCmdOut)
	}
	var stackOrderCreated map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "stack.command", "resource": "main", "reason": "P4-09 堆栈运维命令审批",
	}, admin2Cookie, 201, &stackOrderCreated)
	stackCmdOrder := stackOrderCreated["id"].(string)
	identityRequest(t, h, "POST", "/api/v1/environments/main/approvals/operation_risk/"+stackCmdOrder+"/decision", map[string]any{
		"action": "approve", "reason": "独立管理员核验放行堆栈命令",
	}, admin, 200, nil)
	stackCmdOK := doJSON("POST", deploy.StackPrefix+"/deployStack", map[string]any{
		"stackId": "p409-stack-1", "exceType": "reload-svc",
	}, admin2Cookie, map[string]string{"X-Approval-Order-Id": stackCmdOrder})
	_ = json.Unmarshal(stackCmdOK.Body.Bytes(), &stackCmdOut)
	if stackCmdOut["code"] != "200" {
		t.Fatalf("expected stack command with approved stack.command order to succeed: %s", stackCmdOK.Body.String())
	}
	setPolicy("stack.command", false)

	// Path 4f: platform.installation.clear
	setPolicy(approval.RiskClearInstallation, true)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	clearReqNoOrder := httptest.NewRequest("POST", "/api/v1/system/installations/clear", nil)
	if err := approval.CheckOperationRisk(clearReqNoOrder, tx, opUser.ID, "main", approval.RiskClearInstallation, "main"); err == nil {
		t.Fatal("expected platform.installation.clear without approval order to fail")
	}
	_ = tx.Rollback()

	clearOrder := requestAndApproveRisk(approval.RiskClearInstallation, "main")
	tx2, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback()
	clearReqWithOrder := httptest.NewRequest("POST", "/api/v1/system/installations/clear", nil)
	clearReqWithOrder.Header.Set("X-Approval-Order-Id", clearOrder)
	if err := approval.CheckOperationRisk(clearReqWithOrder, tx2, opUser.ID, "main", approval.RiskClearInstallation, "main"); err != nil {
		t.Fatalf("expected platform.installation.clear with approved order to succeed: %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	setPolicy(approval.RiskClearInstallation, false)
}
