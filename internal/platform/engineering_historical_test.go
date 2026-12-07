package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"liveops/internal/gaiaprovider"
	"liveops/internal/iacprovider"
)

func TestEngineeringGoonReconcilesImportedCallbacks(t *testing.T) {
	db := environmentTestDB(t)
	var probes atomic.Int32
	var scheduledProbes atomic.Int32
	var updated atomic.Int64
	updated.Store(100)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/reports" {
			scheduledProbes.Add(1)
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"id": "next-check"}})
			return
		}
		if r.Method == "POST" && (r.URL.Path == "/reports/old-start" || r.URL.Path == "/reports/old-gaia" || r.URL.Path == "/reports/next-check") {
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"state": "1", "totalNum": 4, "totalSuccessNum": 4}})
			return
		}
		if r.Method == "GET" && r.URL.Path == "/rest/console/v1/stack/progress" && r.URL.Query().Get("id") == "imported-stack" {
			json.NewEncoder(w).Encode(portalInput{"data": portalInput{"totalNum": 10, "SUCCESS": 10}})
			return
		}
		if r.Method != "GET" || r.URL.Path != "/rest/v1/stack/eaas/info" || r.URL.Query().Get("id") != "imported-stack" {
			t.Errorf("unexpected historical IaC query %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		probes.Add(1)
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"status": "SUCCESS", "updateTime": updated.Load()}})
	}))
	defer endpoint.Close()
	client, err := iacprovider.New(endpoint.URL, "isolated-token")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, IaCProvider: client, Dialing: gaiaprovider.Reports{CreateURL: endpoint.URL + "/reports", DetailURL: endpoint.URL + "/reports/{reportId}"}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('imported','旧工程','1');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,batch_id,stage,status,callback_parameter,deploy_result)
 VALUES ('old-iac','imported','main','t1','iac',1,'deploy','run','{"id":"imported-stack","stackPrevUpdateTime":100}','{"status":"run"}'),
 ('old-app','imported','main','t2','appDeploy',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"old-job"}','{"status":"run"}'),
 ('old-group','imported','main','t3','appDeploy',1,'deploy','run','{"appid":"main","templateType":"groupModel","id":"old-group-job"}','{"status":"run"}'),
 ('no-job','imported','main','t4','appDeploy',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"missing"}','{"status":"run"}'),
 ('foreign-callback','imported','main','t5','appDeploy',1,'deploy','run','{"appid":"other-scope","templateType":"model","jobId":"old-job"}','{"status":"run"}');
 INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_job_t','old-job','{"appId":"main","status":"success"}'),
 ('dp_appmodelgroupjob_t','old-group-job','{"appId":"main","status":"fail"}');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,batch_id,stage,status,start_result,dialing_test)
 VALUES ('old-start','imported','main','t6','appDeploy',2,'start','run','{"config":{"testType":"GAIA"},"result":{"jobId":"old-start"}}',NULL),
 ('old-test','imported','main','t7','appDeploy',2,'test','run',NULL,'{"config":{"gaiaTestConfig":"require","scriptTestConfig":"require"},"result":{"gaiaTest":{"jobId":"old-gaia"},"scriptTest":{"jobId":"old-job"}}}'),
 ('incomplete-check','imported','main','t8','appDeploy',2,'test','run',NULL,'{"config":{"gaiaTestConfig":"require","scriptTestConfig":"require"},"result":{"gaiaTest":{"jobId":"old-gaia"}}}');`)
	if err != nil {
		t.Fatal(err)
	}
	call := func(id string) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id="+id, nil, admin, 200, &out)
		return out
	}
	state := func(id, want string) {
		t.Helper()
		var got string
		if err := db.QueryRow("SELECT status FROM legacy_deploy_service_log WHERE id=$1", id).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: state %s want %s (%v)", id, got, want, err)
		}
	}
	call("old-iac")
	state("old-iac", "run")
	updated.Store(101)
	call("old-iac")
	state("old-iac", "success")
	call("old-app")
	state("old-app", "success")
	call("old-group")
	state("old-group", "fail")
	call("no-job")
	state("no-job", "run")
	call("foreign-callback")
	state("foreign-callback", "run")
	call("old-start")
	state("old-start", "success")
	call("old-test")
	state("old-test", "success")
	call("incomplete-check")
	state("incomplete-check", "run")
	if _, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('scheduled-history','旧计划工程','1');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,batch_id,stage,status,callback_parameter)
 VALUES ('schedule-old-app','scheduled-history','main','t9','appDeploy',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"old-job"}');`); err != nil {
		t.Fatal(err)
	}
	var schedule portalInput
	identityRequest(t, h, "POST", engineeringServiceAPI+"/start?projectId=scheduled-history", nil, admin, 200, &schedule)
	identityRequest(t, h, "POST", engineeringServiceAPI+"/schedule", nil, admin, 200, &schedule)
	state("schedule-old-app", "success")
	var runs int
	if err = db.QueryRow("SELECT count(*) FROM liveops_engineering_runs").Scan(&runs); err != nil || runs != 0 || probes.Load() != 2 {
		t.Fatal(runs, probes.Load(), err)
	}
	if _, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('scheduled-m1','部署 M1','1','deploy'),('scheduled-upgrade','升级工程','1','upgrade');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,deploy_level,batch_id,stage,status,callback_parameter,start_result)
 VALUES ('m1-app','scheduled-m1','main','a','appDeploy','M1',1,'deploy','run','{"appid":"main","jobId":"old-job"}',
 '{"config":{"testType":"GAIA","appId":"main","reportName":"启动检查","labels":["startup"]}}'),
 ('upgrade-app','scheduled-upgrade','main','a','appDeploy','M1',1,'deploy','run','{"appid":"main","jobId":"old-job"}',
 '{"config":{"testType":"GAIA","appId":"main","reportName":"启动检查","labels":["startup"]}}');`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"scheduled-m1", "scheduled-upgrade"} {
		identityRequest(t, h, "POST", engineeringServiceAPI+"/start?projectId="+id, nil, admin, 200, &schedule)
	}
	identityRequest(t, h, "POST", engineeringServiceAPI+"/schedule", nil, admin, 200, &schedule)
	state("m1-app", "success")
	state("upgrade-app", "create")
	identityRequest(t, h, "POST", engineeringServiceAPI+"/schedule", nil, admin, 200, &schedule)
	if _, err = db.Exec(`UPDATE liveops_engineering_items SET due=now() WHERE service='upgrade-app'`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", engineeringServiceAPI+"/schedule", nil, admin, 200, &schedule)
	var stage, result string
	err = db.QueryRow(`SELECT stage,start_result::jsonb#>>'{result,checks,0,reportId}' FROM legacy_deploy_service_log WHERE id='upgrade-app'`).Scan(&stage, &result)
	if err != nil || stage != "start" || result != "next-check" || scheduledProbes.Load() != 1 {
		t.Fatal(stage, result, scheduledProbes.Load(), err)
	}
	state("upgrade-app", "success")
}
