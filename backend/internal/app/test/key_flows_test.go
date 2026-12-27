package app_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
	keyFlowRequest(t, h, "POST", agentAPIPrefix+"/claim", nil, nil, headers, http.StatusOK, &claimed)
	if claimed.Work == nil {
		t.Fatalf("node %s expected queued release work, got nil", nodeID)
	}
	work := *claimed.Work
	var ack releaseAgentView
	keyFlowRequest(t, h, "POST", agentAPIPrefix+"/tasks/"+work.TaskID+"/report",
		releaseTaskReport{LeaseToken: work.LeaseToken, Status: "running", Progress: 50, Message: "installing"},
		nil, headers, http.StatusOK, &ack)
	if !ack.Accepted {
		t.Fatalf("running report not accepted for task %s", work.TaskID)
	}
	keyFlowRequest(t, h, "POST", agentAPIPrefix+"/tasks/"+work.TaskID+"/report",
		releaseTaskReport{LeaseToken: work.LeaseToken, Status: "succeeded", Progress: 100, Message: "installed"},
		nil, headers, http.StatusOK, &ack)
	if !ack.Accepted {
		t.Fatalf("succeeded report not accepted for task %s", work.TaskID)
	}
	return work
}

// 关键流程 3：发布与回滚（通过 HTTP API 完成 v1 发布 -> v2 发布 -> 回滚到 v1 全流程）
func TestKeyFlowReleaseAndRollbackHTTPPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{LegacyAppID: "keyflow-release"})
	admin := loginProjectionUser(t, h, "admin")

	nodeToken := strings.Repeat("c3", 24)
	if _, err := s.DB.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('kf-n1','main','staging-node-1','staging','192.0.2.51',$1)`, releaseHash([]byte(nodeToken))); err != nil {
		t.Fatal(err)
	}
	mainDB := mainEnvDB(t, s)
	if _, err := mainDB.Exec(`INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('kf-cfg','main','main','staging','staging','app-cfg','release',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := mainDB.Exec(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('kf-cfg',1,'kf-cfg-v1',convert_to('PORT=8080','UTF8'),'utf8')`); err != nil {
		t.Fatal(err)
	}
	for _, ver := range []string{"1.0.0", "2.0.0"} {
		body := []byte("release-payload-" + ver)
		if _, err := mainDB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES($1,'main','main','release','demo-svc',$2,'demo.bin',$3,octet_length($4::bytea),'inline','inline://'||$1,'Release',$4::bytea)`,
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

// 关键流程 4：生产环境直发，只要求确认环境名称
func TestKeyFlowProductionDirectReleasePostgres(t *testing.T) {
	s, h := projectionServer(t, Options{LegacyAppID: "keyflow-change"})
	admin := loginProjectionUser(t, h, "admin")

	const prodEnvName = "变更关键流程生产环境"
	var prodEnv systemEnvironmentView
	keyFlowRequest(t, h, "POST", testSystemEnvironments, map[string]any{
		"name":  prodEnvName,
		"class": "production",
	}, admin, nil, http.StatusCreated, &prodEnv)
	envID := prodEnv.ID

	grantProjectionUser(t, h, admin, envID, "kf-operator", "operator")
	grantProjectionUser(t, h, admin, envID, "kf-reviewer", "admin")
	operator := loginProjectionUser(t, h, "kf-operator")
	reviewer := loginProjectionUser(t, h, "kf-reviewer")

	// 确保 production 目标处于受保护状态并准备两个生产节点、制品与配置
	if _, err := s.DB.Exec(`INSERT INTO env_targets(project_id,slug,name,protected) VALUES($1,'production','生产',true)
ON CONFLICT (project_id,slug) DO UPDATE SET protected=true`, envID); err != nil {
		t.Fatal(err)
	}
	tok1, tok2 := strings.Repeat("d1", 24), strings.Repeat("d2", 24)
	if _, err := s.DB.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES
('kf-prod-1',$1,'prod-node-1','production','192.0.2.61',$2),
('kf-prod-2',$1,'prod-node-2','production','192.0.2.62',$3)`, envID, releaseHash([]byte(tok1)), releaseHash([]byte(tok2))); err != nil {
		t.Fatal(err)
	}
	envDB, err := s.OpenEnvironmentDB(t.Context(), envID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('kf-prod-cfg',$1,$1,'production','production','prod-cfg','release',1)`, envID); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('kf-prod-cfg',1,'kf-prod-cfg-1',convert_to('ENV=prod','UTF8'),'utf8')`); err != nil {
		t.Fatal(err)
	}
	body := []byte("production-binary-v1")
	if _, err := envDB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('kf-prod-art',$1,$1,'release','core-api','1.0.0','core-api',$2,octet_length($3::bytea),'inline','inline://kf-prod-art','Release',$3::bytea)`,
		envID, releaseHash(body), body); err != nil {
		t.Fatal(err)
	}

	// 生产环境可以直接发布，但必须提供与环境名称一致的 confirmEnvironment
	releasesURL := testNativeAPI + "/environments/" + envID + "/releases"
	errCodeOf := func(m map[string]any) string {
		if e, ok := m["error"].(map[string]any); ok {
			if c, ok := e["code"].(string); ok {
				return c
			}
		}
		if c, ok := m["code"].(string); ok {
			return c
		}
		return ""
	}
	var missingConfirmErr map[string]any
	keyFlowRequest(t, h, "POST", releasesURL, releaseInput{
		Name:            "direct-prod-missing-confirm",
		Application:     "core-api",
		Environment:     "production",
		ArtifactID:      "kf-prod-art",
		ConfigVersionID: "kf-prod-cfg-1",
		NodeIDs:         []string{"kf-prod-1"},
	}, operator, map[string]string{"Idempotency-Key": "kf-prod-no-confirm"}, http.StatusUnprocessableEntity, &missingConfirmErr)
	if errCodeOf(missingConfirmErr) != "production_confirm_required" {
		t.Fatalf("expected production_confirm_required without confirmEnvironment, got %+v", missingConfirmErr)
	}

	var wrongConfirmErr map[string]any
	keyFlowRequest(t, h, "POST", releasesURL, releaseInput{
		Name:               "direct-prod-wrong-confirm",
		Application:        "core-api",
		Environment:        "production",
		ArtifactID:         "kf-prod-art",
		ConfigVersionID:    "kf-prod-cfg-1",
		NodeIDs:            []string{"kf-prod-1"},
		ConfirmEnvironment: "错误环境名称",
	}, operator, map[string]string{"Idempotency-Key": "kf-prod-wrong-confirm"}, http.StatusUnprocessableEntity, &wrongConfirmErr)
	if errCodeOf(wrongConfirmErr) != "production_confirm_required" {
		t.Fatalf("expected production_confirm_required with wrong confirmEnvironment, got %+v", wrongConfirmErr)
	}

	// 3. 提供精确的环境名称确认后，操作员可直接对两台生产节点发起发布并执行至 succeeded
	var rel releaseRecord
	keyFlowRequest(t, h, "POST", releasesURL, releaseInput{
		Name:               "direct-prod-confirmed",
		Application:        "core-api",
		Environment:        "production",
		ArtifactID:         "kf-prod-art",
		ConfigVersionID:    "kf-prod-cfg-1",
		NodeIDs:            []string{"kf-prod-1", "kf-prod-2"},
		ConfirmEnvironment: prodEnvName,
	}, operator, map[string]string{"Idempotency-Key": "kf-prod-confirmed"}, http.StatusCreated, &rel)
	if rel.ID == "" {
		t.Fatal("missing confirmed production release id")
	}

	w1 := keyFlowClaimAndSucceed(t, h, "kf-prod-1", tok1)
	w2 := keyFlowClaimAndSucceed(t, h, "kf-prod-2", tok2)
	if w1.ReleaseID != rel.ID || w2.ReleaseID != rel.ID {
		t.Fatalf("unexpected claimed release ids: w1=%s w2=%s want=%s", w1.ReleaseID, w2.ReleaseID, rel.ID)
	}

	var relDetail releaseRecord
	keyFlowRequest(t, h, "GET", releasesURL+"/"+rel.ID, nil, reviewer, nil, http.StatusOK, &relDetail)
	if relDetail.Status != "succeeded" || relDetail.Environment != "production" {
		t.Fatalf("unexpected production release final detail: %+v", relDetail)
	}
}
