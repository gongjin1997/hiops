package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/gaiaprovider"
)

func TestEngineeringHistoricalDialingCountsPriorAttempts(t *testing.T) {
	db := environmentTestDB(t)
	var restarts atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data portalInput
		switch r.URL.Path {
		case "/reports":
			restarts.Add(1)
			data = portalInput{"id": "replacement"}
		case "/reports/imported-limit", "/reports/imported-retry", "/reports/replacement":
			data = portalInput{"state": "1", "totalNum": 5, "totalSuccessNum": 4}
		default:
			t.Errorf("unexpected provider path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": data})
	}))
	defer provider.Close()
	server, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword,
		Dialing: gaiaprovider.Reports{CreateURL: provider.URL + "/reports", DetailURL: provider.URL + "/reports/{reportId}"}})
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('hist-test','旧拨测','1','upgrade');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 SELECT id,'hist-test','main',id,id,'appDeploy','M2',1,'test','run',
 jsonb_build_object('retryTime',count,'retryMaxTime',3,'retryIntervalTime',9,
 'config','{"gaiaTestConfig":"require","gaiaTest":{"appId":"main","reportName":"测试"}}'::jsonb,
 'call','{"gaiaTestCall":"run"}'::jsonb,'result',jsonb_build_object('gaiaTest',jsonb_build_object('jobId','imported-'||id)))::text
 FROM (VALUES ('retry',1),('limit',2)) AS fixture(id,count);`)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"retry", "retry", "limit"} {
		var response portalInput
		identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id="+id, nil, admin, 200, &response)
		if !recSuccess(response) {
			t.Fatal(response)
		}
	}
	verify := func(id, status string, attempts int) {
		t.Helper()
		var actualStatus string
		var actualAttempts int
		err := db.QueryRow(`SELECT status,(dialing_test::jsonb->>'retryTime')::int FROM legacy_deploy_service_log WHERE id=$1`, id).
			Scan(&actualStatus, &actualAttempts)
		if err != nil || actualStatus != status || actualAttempts != attempts {
			t.Fatal(id, actualStatus, actualAttempts, err)
		}
	}
	verify("retry", "create", 2)
	verify("limit", "fail", 3)
	var delayed bool
	if err = db.QueryRow(`SELECT due>clock_timestamp()+interval '6 seconds' FROM liveops_engineering_items WHERE service='retry'`).Scan(&delayed); err != nil || !delayed {
		t.Fatal(delayed, err)
	}
	for i := 0; i < 4; i++ {
		if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service='retry'"); err != nil {
			t.Fatal(err)
		}
		if _, err = server.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	verify("retry", "fail", 3)
	if restarts.Load() != 1 {
		t.Fatal(restarts.Load())
	}
}

func TestEngineeringRetryBatchIgnoresProviderForActiveItems(t *testing.T) {
	db := environmentTestDB(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": []portalInput{{"status": "success"}}})
	}))
	defer provider.Close()
	server, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword,
		EngineeringHistory: map[string]EngineeringHistoryConfig{"main": {
			Endpoint: provider.URL, AppID: "gateway", UserID: "user", ModelKey: "model", GroupKey: "group",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('retry-project','重试','1','upgrade');
 INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','target-model','{"amId":"target-model","amName":"登记模板","appId":"main","steps":[{"stepType":"startStep","stepName":"检查"}]}');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,deploy_parameter,callback_parameter,start_result,dialing_test)
 SELECT id,'retry-project','main','target-model',id,'appDeploy','M2',1,stage,status,'{"templateType":"model","appid":"main","id":"target-model","serviceConfig":[]}',
 '{"appid":"main","templateType":"model","jobId":"old-deploy"}',
 '{"config":{"testType":"GAIA"},"result":{"jobId":"old-start"}}',
 '{"config":{"scriptTestConfig":"require"},"retryTime":2,"result":{"scriptTest":{"jobId":"old-test"}}}'
 FROM (VALUES ('active','deploy','run'),('plan','deploy','inplan'),('launch','test','create'),
 ('done','test','success'),('failed','deploy','fail')) AS fixture(id,stage,status);
 UPDATE legacy_deploy_service_log SET begin_time=clock_timestamp() WHERE id='active';`)
	if err != nil {
		t.Fatal(err)
	}
	var response portalInput
	identityRequest(t, h, "POST", engineeringServiceAPI+"/retry?id=active", nil, admin, 200, &response)
	if recSuccess(response) || !strings.Contains(portalText(response, "message"), "不能重试") || calls.Load() != 0 {
		t.Fatal(response, calls.Load())
	}
	identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id=active", nil, admin, 200, &response)
	if !recSuccess(response) || !strings.Contains(portalText(mapField(response, "data"), "message"), "太近") || calls.Load() != 0 {
		t.Fatal(response, calls.Load())
	}
	identityRequest(t, h, "POST", engineeringServiceAPI+"/retry/batch", []string{"done", "active", "missing", "plan", "launch", "failed"}, admin, 200, &response)
	message := portalText(response, "message")
	if recSuccess(response) || !strings.Contains(message, "部署服务id[active]") || !strings.Contains(message, "部署服务id[missing]") ||
		!strings.Contains(message, "部署服务id[plan]") || !strings.Contains(message, "部署服务id[launch]") || calls.Load() != 0 {
		t.Fatal(response, calls.Load())
	}
	var queued int
	err = db.QueryRow(`SELECT count(*) FROM legacy_deploy_service_log WHERE id IN ('done','failed') AND stage='deploy' AND status='create'
 AND start_result::jsonb#>>'{config,testType}'='GAIA' AND NOT(start_result::jsonb ? 'result')
 AND dialing_test::jsonb#>>'{config,scriptTestConfig}'='require' AND NOT (dialing_test::jsonb ? 'result' OR dialing_test::jsonb ? 'retryTime')`).Scan(&queued)
	if err != nil || queued != 2 {
		t.Fatal(queued, err)
	}
	for i := 0; i < 2; i++ {
		if _, err = server.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var completed int
	err = db.QueryRow(`SELECT count(DISTINCT callback_parameter::jsonb->>'jobId') FROM legacy_deploy_service_log
 WHERE id IN ('done','failed') AND stage='deploy' AND status='success' AND callback_parameter::jsonb->>'jobId'<>'old-deploy'`).Scan(&completed)
	if err != nil || completed != 2 {
		t.Fatal(completed, err)
	}
	if _, err = db.Exec("UPDATE legacy_deploy_service_log SET begin_time=clock_timestamp()-interval '7 seconds' WHERE id='active'"); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id=active", nil, admin, 200, &response)
	if !recSuccess(response) || calls.Load() != 1 {
		t.Fatal(response, calls.Load())
	}
}

func TestEngineeringGoonRunsRecoveredDeploymentThroughTest(t *testing.T) {
	db := environmentTestDB(t)
	var creates atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reports":
			creates.Add(1)
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"id": "startup-pass"}})
		case "/reports/startup-pass":
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"state": "1", "totalNum": 2, "totalSuccessNum": 2}})
		default:
			t.Errorf("unexpected provider path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword,
		Dialing: gaiaprovider.Reports{CreateURL: provider.URL + "/reports", DetailURL: provider.URL + "/reports/{reportId}"}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('complete','全链','1','upgrade');
 INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','deploy-model','{"amId":"deploy-model","amName":"登记部署","appId":"main","steps":[{"stepType":"startStep","stepName":"检查"}]}'),
 ('dp_appmodel_t','test-model','{"amId":"test-model","amName":"登记验证","appId":"main","steps":[{"stepType":"startStep","stepName":"检查"}]}');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,
 deploy_parameter,start_result,dialing_test) VALUES
 ('old-ready','complete','main','deploy-model','登记服务','appDeploy','M2',1,'deploy','create',
 '{"appid":"main","templateType":"model","id":"deploy-model"}',
 '{"config":{"testType":"GAIA","appId":"main","reportName":"启动验收"}}',
 '{"config":{"scriptTestConfig":"require","scriptTest":{"appId":"main","testScriptId":"test-model"}},"result":{"gaiaTest":{},"scriptTest":{}}}');`)
	if err != nil {
		t.Fatal(err)
	}
	var response portalInput
	identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id=old-ready", nil, admin, 200, &response)
	if !recSuccess(response) {
		t.Fatal(response)
	}
	for i := 0; i < 9; i++ {
		if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service='old-ready' AND state IN('waiting','watch')"); err != nil {
			t.Fatal(err)
		}
		if _, err = s.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var state string
	var stages, jobs int
	err = db.QueryRow(`SELECT stage||'/'||status,
 (SELECT count(DISTINCT stage) FROM liveops_engineering_runs WHERE project='complete' AND state='success'),
 (SELECT count(*) FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t')
 FROM legacy_deploy_service_log WHERE id='old-ready'`).Scan(&state, &stages, &jobs)
	if err != nil || state != "test/success" || stages != 3 || jobs != 2 || creates.Load() != 1 {
		t.Fatal(state, stages, jobs, creates.Load(), err)
	}
}

func TestEngineeringGoonProjectRefreshRespectsApplicationPermissions(t *testing.T) {
	db := environmentTestDB(t)
	var lookups atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input portalInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || portalText(input, "jobId") != "allowed-job" {
			t.Errorf("cross-scope receipt query: %v %v", input, err)
		}
		lookups.Add(1)
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": []portalInput{{"jobId": "allowed-job", "status": "success"}}})
	}))
	defer provider.Close()
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EngineeringHistory: map[string]EngineeringHistoryConfig{"main": {
		Endpoint: provider.URL, AppID: "gateway", UserID: "user", ModelKey: "model", GroupKey: "group",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	operator := grantProjectionUser(t, h, admin, "main", "project-runner", "operator")
	session := loginProjectionUser(t, h, operator.Username)
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('source','项目','1','deploy'),('out-of-project','其他项目','1','deploy');
 INSERT INTO project_apps(project_id,slug,name,restricted) VALUES('main','restricted-deploy','应用',true);
 INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','registered','{"amId":"registered","amName":"已登记模型","appId":"main","steps":[{"stepType":"startStep","stepName":"任务"}]}');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,
 deploy_parameter,callback_parameter) VALUES
 ('selected','source','main','registered','选定服务','appDeploy','M1',1,'deploy','success','{}',NULL),
 ('allowed','source','main','registered','已登记回执','appDeploy','M1',1,'deploy','run','{}','{"appid":"main","templateType":"model","jobId":"allowed-job"}'),
 ('pending','source','main','registered','新接续服务','appDeploy','M1',1,'deploy','create','{"appid":"main","templateType":"model","id":"registered"}',NULL),
 ('denied','source','restricted-deploy','registered','受限服务','appDeploy','M1',1,'deploy','run','{}','{"appid":"restricted-deploy","templateType":"model","jobId":"denied"}'),
 ('other','out-of-project','main','registered','其他项目','appDeploy','M1',1,'deploy','run','{}','{"appid":"main","templateType":"model","jobId":"other"}');`)
	if err != nil {
		t.Fatal(err)
	}
	var reply portalInput
	identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id=selected", nil, session, 200, &reply)
	if !recSuccess(reply) {
		t.Fatal(reply)
	}
	for i := 0; i < 4; i++ {
		if _, err = s.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var ok, jobs int
	err = db.QueryRow(`SELECT count(*) FILTER(WHERE (id IN ('allowed','pending') AND status='success') OR (id IN ('denied','other') AND status='run')),
 (SELECT count(*) FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t')
 FROM legacy_deploy_service_log WHERE id IN ('allowed','pending','denied','other')`).Scan(&ok, &jobs)
	if err != nil || ok != 4 || jobs != 1 || lookups.Load() != 1 {
		t.Fatal(ok, jobs, lookups.Load(), err)
	}
}

func TestEngineeringGoonLegacyInvalidStageAndEmptyTest(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('invalid','无配置','1','upgrade');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test) VALUES
 ('bad-stage','invalid','main','registered','坏阶段','appDeploy','M2',1,'unknown','run','{}'),
 ('empty-test','invalid','main','registered','无拨测','appDeploy','M2',1,'test','create','{}');`)
	if err != nil {
		t.Fatal(err)
	}
	var out portalInput
	identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id=bad-stage", nil, admin, 200, &out)
	if !recSuccess(out) || portalText(mapField(out, "data"), "status") != "fail" {
		t.Fatal(out)
	}
	identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id=empty-test", nil, admin, 200, &out)
	if !recSuccess(out) {
		t.Fatal(out)
	}
	if _, err = s.processEngineering(t.Context()); err != nil {
		t.Fatal(err)
	}
	var message, state string
	err = db.QueryRow(`SELECT status,dialing_test::jsonb->>'message' FROM legacy_deploy_service_log WHERE id='empty-test'`).Scan(&state, &message)
	if err != nil || state != "fail" || !strings.Contains(message, "没有配置") {
		t.Fatal(state, message, err)
	}
}
