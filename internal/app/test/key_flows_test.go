package app_test

import (
	"bytes"
	"encoding/json"
	"hiops/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// --- from key_flows_test.go ---
func keyFlowBasePrefix() string {
	return strings.TrimSuffix(testNativeAPI, "/api/v1")
}

func keyFlowRequest(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, headers map[string]string, status int, result any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "https://hiops.invalid"+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s got HTTP %d, want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	if result != nil {
		if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
			t.Fatalf("decode %s %s response: %v (body=%s)", method, path, err, w.Body.String())
		}
	}
	return w
}

func keyFlowClaimAndSucceed(t *testing.T, h http.Handler, nodeID, token string) releaseWork {
	t.Helper()
	headers := map[string]string{
		"X-Node-ID":     nodeID,
		"Authorization": "Bearer " + token,
	}
	var claimed struct {
		Work *releaseWork `json:"work"`
	}
	keyFlowRequest(t, h, "POST", testNativeAPI+"/agent/claim", nil, nil, headers, http.StatusOK, &claimed)
	if claimed.Work == nil {
		t.Fatalf("node %s expected queued release work, got nil", nodeID)
	}
	work := *claimed.Work
	var ack releaseAgentView
	keyFlowRequest(t, h, "POST", testNativeAPI+"/agent/tasks/"+work.TaskID+"/report",
		releaseTaskReport{LeaseToken: work.LeaseToken, Status: "running", Progress: 50, Message: "installing"},
		nil, headers, http.StatusOK, &ack)
	if !ack.Accepted {
		t.Fatalf("running report not accepted for task %s", work.TaskID)
	}
	keyFlowRequest(t, h, "POST", testNativeAPI+"/agent/tasks/"+work.TaskID+"/report",
		releaseTaskReport{LeaseToken: work.LeaseToken, Status: "succeeded", Progress: 100, Message: "installed"},
		nil, headers, http.StatusOK, &ack)
	if !ack.Accepted {
		t.Fatalf("succeeded report not accepted for task %s", work.TaskID)
	}
	return work
}

// 关键流程 1：建工程到验收（创建工程 -> 准备阶段 -> 部署阶段 -> 检查阶段 -> 验收结束）
func TestKeyFlowDeliveryProjectLifecyclePostgres(t *testing.T) {
	_, h := projectionServer(t, Options{LegacyAppID: "keyflow-delivery"})
	admin := loginProjectionUser(t, h, "admin")
	projectAPI := keyFlowBasePrefix() + "/model/api/deploy/project"

	// 1. 建工程
	var created portalInput
	keyFlowRequest(t, h, "POST", projectAPI, portalInput{
		"name":        "关键流程交付工程",
		"version":     "2026.12.01",
		"type":        "deploy",
		"description": "从建工程走到验收的端到端集成校验",
	}, admin, nil, http.StatusOK, &created)
	if created["code"] != "200" {
		t.Fatalf("create project failed: %+v", created)
	}
	projectID, _ := created["data"].(string)
	if projectID == "" {
		t.Fatalf("missing project id: %+v", created)
	}

	// 2. 推进准备阶段、部署阶段、检查阶段
	var prep portalInput
	keyFlowRequest(t, h, "POST", projectAPI+"/progress/preparation", portalInput{
		"id":              projectID,
		"stage":           "prepare",
		"stageStatus":     "ok",
		"stageProperties": portalInput{"paramsReady": true, "templatesChecked": true},
	}, admin, nil, http.StatusOK, &prep)
	if prep["code"] != "200" {
		t.Fatalf("preparation stage failed: %+v", prep)
	}

	var dep portalInput
	keyFlowRequest(t, h, "POST", projectAPI+"/progress/deploy", portalInput{
		"id":              projectID,
		"stage":           "deploy",
		"stageStatus":     "ok",
		"stageProperties": portalInput{"deployedServices": 1},
	}, admin, nil, http.StatusOK, &dep)
	if dep["code"] != "200" {
		t.Fatalf("deploy stage failed: %+v", dep)
	}

	var chk portalInput
	keyFlowRequest(t, h, "POST", projectAPI+"/progress/check", portalInput{
		"id":              projectID,
		"stage":           "check",
		"stageStatus":     "ok",
		"stageProperties": portalInput{"passed": true},
	}, admin, nil, http.StatusOK, &chk)
	if chk["code"] != "200" {
		t.Fatalf("check stage failed: %+v", chk)
	}

	// 3. 验收结束（success）并回读工程终态与进度
	var fin portalInput
	keyFlowRequest(t, h, "POST", projectAPI+"/progress/success?id="+projectID, nil, admin, nil, http.StatusOK, &fin)
	if fin["code"] != "200" {
		t.Fatalf("finish project failed: %+v", fin)
	}

	var progress portalInput
	keyFlowRequest(t, h, "GET", projectAPI+"/progress?id="+projectID, nil, admin, nil, http.StatusOK, &progress)
	if progress["code"] != "200" {
		t.Fatalf("read progress failed: %+v", progress)
	}
	data, _ := progress["data"].(map[string]any)
	dp, _ := data["deployProgress"].(map[string]any)
	if data == nil || data["status"] != "sucess" || data["endTime"] == nil || dp == nil ||
		dp["deployPreparation"] == "" || dp["deployState"] == "" || dp["deployCheck"] == "" {
		t.Fatalf("expected completed project with all stage records, got: %+v", progress)
	}
}

// 关键流程 13：工程的导入导出（建工程与阶段数据 -> 导出 JSON -> 导回新工程并核对）
func TestKeyFlowDeliveryProjectExportImportPostgres(t *testing.T) {
	_, h := projectionServer(t, Options{LegacyAppID: "keyflow-export"})
	admin := loginProjectionUser(t, h, "admin")
	projectAPI := keyFlowBasePrefix() + "/model/api/deploy/project"

	var created portalInput
	keyFlowRequest(t, h, "POST", projectAPI, portalInput{
		"name":        "导入导出样本工程",
		"version":     "3.0.1",
		"type":        "deploy",
		"description": "导出再导入校验",
	}, admin, nil, http.StatusOK, &created)
	srcID, _ := created["data"].(string)
	if created["code"] != "200" || srcID == "" {
		t.Fatalf("create project failed: %+v", created)
	}

	keyFlowRequest(t, h, "POST", projectAPI+"/progress/preparation", portalInput{
		"id":              srcID,
		"stage":           "prepare",
		"stageStatus":     "ok",
		"stageProperties": portalInput{"note": "export-roundtrip"},
	}, admin, nil, http.StatusOK, nil)

	// 导出工程
	var exported portalInput
	keyFlowRequest(t, h, "GET", projectAPI+"/export?id="+srcID, nil, admin, nil, http.StatusOK, &exported)
	if exported["code"] != "200" {
		t.Fatalf("export project failed: %+v", exported)
	}
	payload, _ := exported["data"].(map[string]any)
	if payload == nil || payload["name"] != "导入导出样本工程" || payload["version"] != "3.0.1" {
		t.Fatalf("unexpected export payload: %+v", exported)
	}

	// 导入到新工程名
	payload["name"] = "导入恢复工程"
	var imported portalInput
	keyFlowRequest(t, h, "POST", projectAPI+"/import", payload, admin, nil, http.StatusOK, &imported)
	if imported["code"] != "200" {
		t.Fatalf("import project failed: %+v", imported)
	}

	// 按新工程名查询确认已落库且包含准备阶段数据
	var list portalInput
	keyFlowRequest(t, h, "GET", projectAPI+"?pageNum=1&pageSize=10", nil, admin, nil, http.StatusOK, &list)
	if list["code"] != "200" {
		t.Fatalf("list projects failed: %+v", list)
	}
	listData, _ := list["data"].(map[string]any)
	rows, _ := listData["list"].([]any)
	foundImported := false
	for _, row := range rows {
		m, _ := row.(map[string]any)
		if m["name"] == "导入恢复工程" && m["version"] == "3.0.1" && m["id"] != srcID {
			foundImported = true
			var view portalInput
			keyFlowRequest(t, h, "GET", projectAPI+"/progress?id="+m["id"].(string), nil, admin, nil, http.StatusOK, &view)
			if view["code"] != "200" {
				t.Fatalf("read imported progress failed: %+v", view)
			}
		}
	}
	if !foundImported {
		t.Fatalf("imported project not found in list: %+v", list)
	}
}

// 关键流程 2：模板部署与堆栈（创建本地模板 -> 发起部署生成堆栈 -> 查日志与状态）
func TestKeyFlowTemplateDeployAndStackPostgres(t *testing.T) {
	_, h := projectionServer(t, Options{LegacyAppID: "keyflow-deploy"})
	admin := loginProjectionUser(t, h, "admin")
	appDeployAPI := keyFlowBasePrefix() + "/opsAppDeploy/api"

	var saved portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/appModel/save", portalInput{
		"amName":    "基础本地部署模板",
		"amVersion": "1.0.0",
		"share":     "N",
		"amType":    "app",
		"steps": []portalInput{
			{"stepType": "startStep", "stepName": "ready-check"},
		},
	}, admin, nil, http.StatusOK, &saved)
	modelID, _ := saved["data"].(string)
	if saved["code"] != "200" || modelID == "" {
		t.Fatalf("save template failed: %+v", saved)
	}

	var deployed portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/deploy/deployApp", portalInput{
		"amId":    modelID,
		"jobName": "keyflow-stack-run",
		"timeOut": 120,
		"regions": "default",
	}, admin, nil, http.StatusOK, &deployed)
	jobID, _ := deployed["jobId"].(string)
	if deployed["code"] != "200" || jobID == "" {
		t.Fatalf("deploy template failed: %+v", deployed)
	}

	var logs portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/deploy/queryLogs", portalInput{
		"jobId": jobID,
	}, admin, nil, http.StatusOK, &logs)
	if logs["code"] != "200" {
		t.Fatalf("query stack logs failed: %+v", logs)
	}
}

// 关键流程 11：运行组同步（两个成员模板通过 startStep/sleepStep 跨成员同步执行）
func TestKeyFlowRunGroupSyncPostgres(t *testing.T) {
	_, h := projectionServer(t, Options{LegacyAppID: "keyflow-rungroup"})
	admin := loginProjectionUser(t, h, "admin")
	appDeployAPI := keyFlowBasePrefix() + "/opsAppDeploy/api"

	// 创建发出信号的模板与等待信号的模板
	var sigResp portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/appModel/save", portalInput{
		"amName":    "同步信号源模板",
		"amVersion": "1.0",
		"share":     "N",
		"amType":    "app",
		"steps":     []portalInput{{"stepType": "startStep", "stepName": "sync-ready"}},
	}, admin, nil, http.StatusOK, &sigResp)
	signalerID, _ := sigResp["data"].(string)
	if sigResp["code"] != "200" || signalerID == "" {
		t.Fatalf("save signaler model failed: %+v", sigResp)
	}

	var waitResp portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/appModel/save", portalInput{
		"amName":    "同步等待方模板",
		"amVersion": "1.0",
		"share":     "N",
		"amType":    "app",
		"steps": []portalInput{{
			"stepType":  "sleepStep",
			"stepName":  "await-sync",
			"startAmId": signalerID,
			"startName": "sync-ready",
			"amName":    "同步信号源模板",
		}},
	}, admin, nil, http.StatusOK, &waitResp)
	waiterID, _ := waitResp["data"].(string)
	if waitResp["code"] != "200" || waiterID == "" {
		t.Fatalf("save waiter model failed: %+v", waitResp)
	}

	// 保存运行组并查回 ID
	var saveGrp portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/appModelGroup/save", portalInput{
		"groupName":    "关键流程同步运行组",
		"groupVersion": "1.0",
		"serviceName":  "demo-service",
		"microService": "demo-app",
		"amMembers": []portalInput{
			{"amId": waiterID, "aliaName": "waiter"},
			{"amId": signalerID, "aliaName": "signaler"},
		},
	}, admin, nil, http.StatusOK, &saveGrp)
	if saveGrp["code"] != "200" {
		t.Fatalf("save run group failed: %+v", saveGrp)
	}

	var listGrp portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/appModelGroup/query", portalInput{
		"groupName": "关键流程同步运行组",
	}, admin, nil, http.StatusOK, &listGrp)
	grpRows, _ := listGrp["data"].([]any)
	if listGrp["code"] != "200" || len(grpRows) != 1 {
		t.Fatalf("query run group failed: %+v", listGrp)
	}
	groupID, _ := grpRows[0].(map[string]any)["id"].(string)

	// 部署运行组并校验跨成员同步成功
	var deployGrp portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/appModelGroup/deploy", portalInput{
		"groupId": groupID,
		"jobName": "keyflow-rungroup-sync",
		"timeout": 90,
	}, admin, nil, http.StatusOK, &deployGrp)
	runData, _ := deployGrp["data"].(map[string]any)
	if deployGrp["code"] != "200" || runData == nil || runData["status"] != "success" {
		t.Fatalf("deploy run group failed: %+v", deployGrp)
	}
	runID, _ := runData["id"].(string)

	var stackQuery portalInput
	keyFlowRequest(t, h, "POST", appDeployAPI+"/appModelGroup/jobStack", portalInput{
		"id": runID,
	}, admin, nil, http.StatusOK, &stackQuery)
	stackRows, _ := stackQuery["data"].([]any)
	if stackQuery["code"] != "200" || len(stackRows) != 1 {
		t.Fatalf("query run group stack failed: %+v", stackQuery)
	}
	members, _ := stackRows[0].(map[string]any)["groupMembers"].([]any)
	if len(members) != 2 {
		t.Fatalf("expected 2 synchronized run group members, got: %+v", stackRows[0])
	}
}

// 关键流程 3：发布与回滚（通过 HTTP API 完成 v1 发布 -> v2 发布 -> 回滚到 v1 全流程）
func TestKeyFlowReleaseAndRollbackHTTPPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{LegacyAppID: "keyflow-release"})
	admin := loginProjectionUser(t, h, "admin")

	nodeToken := strings.Repeat("c3", 24)
	if _, err := s.DB.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES('kf-n1','main','staging-node-1','staging','192.0.2.51',$1)`, releaseHash([]byte(nodeToken))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('kf-cfg','main','main','staging','staging','app-cfg','release',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `config_revision(file_id,revision,version_id,contents,content_encoding) VALUES('kf-cfg',1,'kf-cfg-v1',convert_to('PORT=8080','UTF8'),'utf8')`); err != nil {
		t.Fatal(err)
	}
	for _, ver := range []string{"1.0.0", "2.0.0"} {
		body := []byte("release-payload-" + ver)
		if _, err := s.DB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES($1,'main','main','release','demo-svc',$2,'demo.bin',$3,octet_length($4::bytea),'inline','inline://'||$1,'Release',$4::bytea)`,
			"kf-art-"+ver, ver, releaseHash(body), body); err != nil {
			t.Fatal(err)
		}
	}

	releasesURL := testNativeAPI + "/environments/main/releases"

	// 发布 v1.0.0
	var r1 releaseRecord
	keyFlowRequest(t, h, "POST", releasesURL, releaseInput{
		Name:            "publish-v1",
		Application:     "demo-svc",
		Environment:     "staging",
		ArtifactID:      "kf-art-1.0.0",
		ConfigVersionID: "kf-cfg-v1",
		NodeIDs:         []string{"kf-n1"},
	}, admin, map[string]string{"Idempotency-Key": "kf-rel-v1"}, http.StatusCreated, &r1)
	w1 := keyFlowClaimAndSucceed(t, h, "kf-n1", nodeToken)
	if w1.ReleaseID != r1.ID {
		t.Fatalf("expected work for %s, got %s", r1.ID, w1.ReleaseID)
	}

	// 发布 v2.0.0
	var r2 releaseRecord
	keyFlowRequest(t, h, "POST", releasesURL, releaseInput{
		Name:            "publish-v2",
		Application:     "demo-svc",
		Environment:     "staging",
		ArtifactID:      "kf-art-2.0.0",
		ConfigVersionID: "kf-cfg-v1",
		NodeIDs:         []string{"kf-n1"},
	}, admin, map[string]string{"Idempotency-Key": "kf-rel-v2"}, http.StatusCreated, &r2)
	w2 := keyFlowClaimAndSucceed(t, h, "kf-n1", nodeToken)
	if w2.ReleaseID != r2.ID {
		t.Fatalf("expected work for %s, got %s", r2.ID, w2.ReleaseID)
	}

	// 过时版本 r1 不允许作为当前版本回滚（409），应针对当前生效发布 r2 发起回滚回到 1.0.0
	keyFlowRequest(t, h, "POST", releasesURL+"/"+r1.ID+"/rollback", nil, admin, map[string]string{"Idempotency-Key": "kf-rel-rb-stale"}, http.StatusConflict, nil)

	var rb releaseRecord
	keyFlowRequest(t, h, "POST", releasesURL+"/"+r2.ID+"/rollback", nil, admin, map[string]string{"Idempotency-Key": "kf-rel-rb"}, http.StatusCreated, &rb)
	if rb.Operation != "rollback" || rb.ArtifactID != "kf-art-1.0.0" || rb.ArtifactVersion != "1.0.0" || rb.SourceReleaseID != r2.ID {
		t.Fatalf("unexpected rollback record: %+v", rb)
	}
	wRB := keyFlowClaimAndSucceed(t, h, "kf-n1", nodeToken)
	if wRB.ReleaseID != rb.ID {
		t.Fatalf("expected rollback work %s, got %s", rb.ID, wRB.ReleaseID)
	}

	// 查询回滚发布详情确认终态为 succeeded 且目标版本为 1.0.0
	var detail releaseRecord
	keyFlowRequest(t, h, "GET", releasesURL+"/"+rb.ID, nil, admin, nil, http.StatusOK, &detail)
	if detail.Status != "succeeded" || detail.Operation != "rollback" || detail.ArtifactVersion != "1.0.0" {
		t.Fatalf("unexpected final rollback detail: %+v", detail)
	}
}

// 关键流程 4：受保护目标变更全流程（直发被拒 -> 提交 -> 自批被拒 -> 独立审批 -> 分批放行与核对 -> 自验收被拒 -> 独立验收）
func TestKeyFlowProtectedTargetChangeLifecyclePostgres(t *testing.T) {
	s, h := projectionServer(t, Options{LegacyAppID: "keyflow-change"})
	admin := loginProjectionUser(t, h, "admin")

	envID := createProjectionEnvironment(t, h, admin, "变更关键流程环境")
	grantProjectionUser(t, h, admin, envID, "kf-operator", "operator")
	grantProjectionUser(t, h, admin, envID, "kf-reviewer", "admin")
	operator := loginProjectionUser(t, h, "kf-operator")
	reviewer := loginProjectionUser(t, h, "kf-reviewer")

	// 确保 production 目标处于受保护状态并准备两个生产节点、制品与配置
	if _, err := s.DB.Exec(`INSERT INTO project_environments(project_id,slug,name,protected) VALUES($1,'production','生产',true)
ON CONFLICT (project_id,slug) DO UPDATE SET protected=true`, envID); err != nil {
		t.Fatal(err)
	}
	tok1, tok2 := strings.Repeat("d1", 24), strings.Repeat("d2", 24)
	if _, err := s.DB.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES
('kf-prod-1',$1,'prod-node-1','production','192.0.2.61',$2),
('kf-prod-2',$1,'prod-node-2','production','192.0.2.62',$3)`, envID, releaseHash([]byte(tok1)), releaseHash([]byte(tok2))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO `+store.LegacyTablePrefix+`config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('kf-prod-cfg',$1,$1,'production','production','prod-cfg','release',1)`, envID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `config_revision(file_id,revision,version_id,contents,content_encoding) VALUES('kf-prod-cfg',1,'kf-prod-cfg-1',convert_to('ENV=prod','UTF8'),'utf8')`); err != nil {
		t.Fatal(err)
	}
	body := []byte("production-binary-v1")
	if _, err := s.DB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('kf-prod-art',$1,$1,'release','core-api','1.0.0','core-api',$2,octet_length($3::bytea),'inline','inline://kf-prod-art','Release',$3::bytea)`,
		envID, releaseHash(body), body); err != nil {
		t.Fatal(err)
	}

	// 1. 直接向受保护目标发起发布必须被拒绝
	releasesURL := testNativeAPI + "/environments/" + envID + "/releases"
	keyFlowRequest(t, h, "POST", releasesURL, releaseInput{
		Name:            "direct-prod-attempt",
		Application:     "core-api",
		Environment:     "production",
		ArtifactID:      "kf-prod-art",
		ConfigVersionID: "kf-prod-cfg-1",
		NodeIDs:         []string{"kf-prod-1"},
	}, operator, map[string]string{"Idempotency-Key": "kf-direct-prod"}, http.StatusConflict, nil)

	// 2. 管理员兼提交人测试职责分离：由 admin 提交两批次变更单
	changesURL := testNativeAPI + "/environments/" + envID + "/changes"
	var created struct {
		ID string `json:"id"`
	}
	keyFlowRequest(t, h, "POST", changesURL, changeSpec{
		Name:            "核心接口生产分批发布",
		Application:     "core-api",
		Environment:     "production",
		ArtifactID:      "kf-prod-art",
		ConfigVersionID: "kf-prod-cfg-1",
		Rationale:       "升级核心接口修复性能问题",
		Acceptance:      "两批节点均安装成功且健康检查正常",
		Batches:         [][]string{{"kf-prod-1"}, {"kf-prod-2"}},
	}, admin, map[string]string{"Idempotency-Key": "kf-chg-submit"}, http.StatusCreated, &created)
	if created.ID == "" {
		t.Fatal("missing change plan id")
	}
	actURL := changesURL + "/" + created.ID + "/actions"

	// 3. 申请人不能自己审批（403）
	keyFlowRequest(t, h, "POST", actURL, map[string]any{
		"action": "approve", "reason": "尝试自批", "revision": 1,
	}, admin, map[string]string{"Idempotency-Key": "kf-chg-self-approve"}, http.StatusForbidden, nil)

	// 4. 独立管理员批准
	var plan changePlan
	keyFlowRequest(t, h, "POST", actURL, map[string]any{
		"action": "approve", "reason": "方案完整同意分批执行", "revision": 1,
	}, reviewer, map[string]string{"Idempotency-Key": "kf-chg-approve"}, http.StatusOK, &plan)
	if plan.State != "approved" || plan.Revision != 2 {
		t.Fatalf("expected approved rev 2, got %+v", plan)
	}

	// 5. 操作员放行第一批 -> 节点 1 执行成功 -> 核对进入 paused
	keyFlowRequest(t, h, "POST", actURL, map[string]any{
		"action": "start", "reason": "放行第一批灰度节点", "revision": 2,
	}, operator, map[string]string{"Idempotency-Key": "kf-chg-b1-start"}, http.StatusOK, &plan)
	if plan.State != "running" || plan.Next != 1 {
		t.Fatalf("expected running batch 1, got %+v", plan)
	}
	keyFlowClaimAndSucceed(t, h, "kf-prod-1", tok1)
	keyFlowRequest(t, h, "POST", actURL, map[string]any{
		"action": "check", "reason": "核对第一批结果", "revision": 3,
	}, operator, map[string]string{"Idempotency-Key": "kf-chg-b1-check"}, http.StatusOK, &plan)
	if plan.State != "paused" || plan.Revision != 4 {
		t.Fatalf("expected paused rev 4, got %+v", plan)
	}

	// 6. 操作员放行第二批 -> 节点 2 执行成功 -> 核对进入 review
	keyFlowRequest(t, h, "POST", actURL, map[string]any{
		"action": "start", "reason": "放行第二批全量节点", "revision": 4,
	}, operator, map[string]string{"Idempotency-Key": "kf-chg-b2-start"}, http.StatusOK, &plan)
	keyFlowClaimAndSucceed(t, h, "kf-prod-2", tok2)
	keyFlowRequest(t, h, "POST", actURL, map[string]any{
		"action": "check", "reason": "核对第二批结果", "revision": 5,
	}, operator, map[string]string{"Idempotency-Key": "kf-chg-b2-check"}, http.StatusOK, &plan)
	if plan.State != "review" || plan.Revision != 6 {
		t.Fatalf("expected review rev 6, got %+v", plan)
	}

	// 7. 申请人不能自己验收（403）
	keyFlowRequest(t, h, "POST", actURL, map[string]any{
		"action": "accept", "reason": "尝试自验收", "revision": 6,
	}, admin, map[string]string{"Idempotency-Key": "kf-chg-self-accept"}, http.StatusForbidden, nil)

	// 8. 独立管理员验收签收并核对详情
	keyFlowRequest(t, h, "POST", actURL, map[string]any{
		"action": "accept", "reason": "两批均成功符合验收标准", "revision": 6,
	}, reviewer, map[string]string{"Idempotency-Key": "kf-chg-accept"}, http.StatusOK, &plan)
	if plan.State != "accepted" || plan.Revision != 7 {
		t.Fatalf("expected accepted rev 7, got %+v", plan)
	}

	var detail struct {
		Plan    changePlan       `json:"plan"`
		History []changeDecision `json:"history"`
		Batches []changeBatch    `json:"batches"`
	}
	keyFlowRequest(t, h, "GET", changesURL+"/"+created.ID, nil, reviewer, nil, http.StatusOK, &detail)
	if detail.Plan.State != "accepted" || len(detail.Batches) != 2 || len(detail.History) != 7 {
		t.Fatalf("unexpected change detail: state=%s batches=%d history=%d", detail.Plan.State, len(detail.Batches), len(detail.History))
	}
}
