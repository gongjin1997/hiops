package platform

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/gaiaprovider"
	"liveops/internal/iacprovider"
)

func TestEngineeringGoonLegacyStatusAndResume(t *testing.T) {
	db := environmentTestDB(t)
	var lookups, dispatches atomic.Int32
	var remoteState atomic.Value
	remoteState.Store("running")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reports":
			dispatches.Add(1)
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"id": "go-report"}})
		case "/reports/go-report":
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"state": "1", "totalNum": 4, "totalSuccessNum": 4}})
		case "/status":
			lookups.Add(1)
			var request portalInput
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&request) != nil ||
				r.Header.Get("appid") != "adapter" || r.Header.Get("userid") != "provider-user" || r.Header.Get("Ops-Appid") != "main" {
				t.Error("status request violates legacy contract")
			}
			id, group := portalText(request, "jobId"), request["id"] != nil
			if group {
				id = portalText(request, "id")
				if len(request) != 3 || portalText(request, "pageNum") != "1" || portalText(request, "pageSize") != "10" || r.Header.Get("appKey") != "group-key" {
					t.Error("group status request violates legacy contract")
				}
			} else if len(request) != 1 || r.Header.Get("appKey") != "model-key" {
				t.Error("model status request violates legacy contract")
			}
			status := remoteState.Load().(string)
			if id == "transport" {
				http.Error(w, "unavailable", 503)
				return
			}
			if id == "wrong-id" {
				id = "foreign"
			}
			if group {
				status = "unknown-terminal"
			}
			var items = []portalInput{{"jobId": id, "status": status, "id": id, "private": "synthetic-provider-only"}}
			if id == "missing" {
				items = nil
			}
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": items})
		default:
			t.Errorf("unexpected provider path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	integrations, err := DecodeEngineeringHistory(fmt.Sprintf(`{"main":{"endpoint":%q,"appId":"adapter","userId":"provider-user","modelKey":"model-key","groupKey":"group-key"}}`, provider.URL+"/status"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), db, Options{
		AdminPassword: testEnvironmentPassword, EngineeringHistory: integrations,
		Dialing: gaiaprovider.Reports{CreateURL: provider.URL + "/reports", DetailURL: provider.URL + "/reports/{reportId}"},
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler(nil)
	admin := loginProjectionUser(t, handler, "admin")
	viewer := grantProjectionUser(t, handler, admin, "main", "goon-viewer", "viewer")
	viewerCookie := loginProjectionUser(t, handler, viewer.Username)
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('history','历史回执','1','upgrade');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,deploy_level,batch_id,stage,status,callback_parameter,deploy_result,start_result)
 VALUES
 ('remote-model','history','main','m','appDeploy','M1',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"model"}','{"status":"run"}','{}'),
 ('remote-group','history','main','g','appDeploy','M1',1,'deploy','run','{"appid":"main","templateType":"groupModel","id":"group"}','{"status":"run"}','{}'),
 ('missing','history','main','e','appDeploy','M1',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"missing"}','{"status":"run"}','{}'),
 ('transport','history','main','u','appDeploy','M1',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"transport"}','{"status":"run"}','{}'),
 ('wrong-id','history','main','w','appDeploy','M1',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"wrong-id"}','{"status":"run"}','{}'),
 ('foreign','history','main','f','appDeploy','M1',1,'deploy','run','{"appid":"elsewhere","templateType":"model","jobId":"foreign"}','{"status":"run"}','{}'),
 ('foreign-local','history','main','x','appDeploy','M1',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"foreign-local"}','{"status":"run"}','{}'),
 ('ambiguous','history','main','b','appDeploy','M1',1,'deploy','create','{"appid":"main","templateType":"model","jobId":"ambiguous"}','{"status":"create"}','{}'),
 ('remote-next','history','main','n','appDeploy','M1',1,'deploy','run','{"appid":"main","templateType":"model","jobId":"next"}','{"status":"run"}',
 '{"config":{"testType":"GAIA","appId":"main","reportName":"启动检查","labels":["startup"]}}'),
 ('pending-start','history','main','p','appDeploy','M1',1,'start','create',NULL,'{}',
 '{"config":{"testType":"GAIA","appId":"main","reportName":"历史启动","labels":["startup"]}}');
 INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ('dp_appmodel_job_t','foreign-local','{"appId":"elsewhere","status":"success"}');`)
	if err != nil {
		t.Fatal(err)
	}
	call := func(id, code string, user *http.Cookie, status int) portalInput {
		t.Helper()
		var out portalInput
		rr := identityRequest(t, handler, "POST", engineeringServiceAPI+"/goon?id="+id, nil, user, status, &out)
		if code != "" && portalText(out, "code") != code {
			t.Fatalf("%s: %s", id, rr.Body)
		}
		if strings.Contains(rr.Body.String(), "synthetic-provider-only") {
			t.Fatal("response exposes unchecked provider fields")
		}
		return out
	}
	read := func(id, stage, expected string) {
		t.Helper()
		var a, b string
		if err := db.QueryRow("SELECT stage,status FROM legacy_deploy_service_log WHERE id=$1", id).Scan(&a, &b); err != nil || a != stage || b != expected {
			t.Fatalf("%s got %s/%s wanted %s/%s, %v", id, a, b, stage, expected, err)
		}
	}
	call("remote-model", "", nil, 401)
	call("remote-model", "", viewerCookie, 403)
	call("foreign", "5000", admin, 200)
	call("foreign-local", "5000", admin, 200)
	call("ambiguous", "5000", admin, 200)
	if lookups.Load() != 0 {
		t.Fatal("denied/ambiguous lookups", lookups.Load())
	}
	running := call("remote-model", "200", admin, 200)
	if portalText(mapField(running, "data"), "status") != "run" {
		t.Fatal(running)
	}
	read("remote-model", "deploy", "run")
	remoteState.Store("success")
	completed := call("remote-model", "200", admin, 200)
	if portalText(mapField(completed, "data"), "status") != "success" {
		t.Fatal(completed)
	}
	read("remote-model", "deploy", "success")
	call("remote-model", "200", admin, 200)
	call("remote-group", "200", admin, 200)
	read("remote-group", "deploy", "fail")
	call("missing", "200", admin, 200)
	read("missing", "deploy", "run")
	call("wrong-id", "5000", admin, 200)
	read("wrong-id", "deploy", "run")
	call("transport", "5000", admin, 200)
	read("transport", "deploy", "run")
	call("remote-next", "200", admin, 200)
	read("remote-next", "start", "create")

	var requests sync.WaitGroup
	for i := 0; i < 2; i++ {
		requests.Add(1)
		go func() {
			defer requests.Done()
			req := httptest.NewRequest("POST", engineeringServiceAPI+"/goon?id=pending-start", nil)
			req.AddCookie(admin)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			var out portalInput
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &out) != nil || portalText(out, "code") != "200" {
				t.Errorf("parallel resume %d %s", response.Code, response.Body)
			}
		}()
	}
	requests.Wait()
	if lookups.Load() != 7 {
		t.Fatal(lookups.Load())
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM liveops_engineering_items").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	for i := 0; i < 5; i++ {
		if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE state IN ('watch','waiting')"); err != nil {
			t.Fatal(err)
		}
		if _, err = s.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	read("remote-next", "start", "success")
	read("pending-start", "start", "success")
	read("ambiguous", "deploy", "create")
	if lookups.Load() < 7 || dispatches.Load() != 2 {
		t.Fatal(lookups.Load(), dispatches.Load())
	}
}

func TestEngineeringGoonLegacyIaCContinuation(t *testing.T) {
	db := environmentTestDB(t)
	var fresh atomic.Bool
	var progress atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer local-qa" {
			t.Error("unexpected status protocol")
		}
		id := r.URL.Query().Get("id")
		switch r.URL.Path {
		case "/rest/v1/stack/eaas/info":
			var update int
			if fresh.Load() {
				update = 200
			}
			if id == "equal" {
				update = 100
			}
			json.NewEncoder(w).Encode(portalInput{"data": portalInput{"id": id, "updateTime": update, "status": "FAILED"}})
		case "/rest/console/v1/stack/progress":
			progress.Add(1)
			success := 9
			if id == "below" {
				success = 8
			}
			json.NewEncoder(w).Encode(portalInput{"data": portalInput{"totalNum": 10, "SUCCESS": success}})
		default:
			t.Errorf("unexpected method %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	client, err := iacprovider.New(provider.URL, "local-qa")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, IaCProvider: client})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('old-iac-project','历史资源栈','1','upgrade');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,deploy_level,batch_id,stage,status,callback_parameter,deploy_result,start_result)
 SELECT id,'old-iac-project','main',id,'iac','M1',1,'deploy','run',jsonb_build_object('id',id,'stackPrevUpdateTime',100)::text,'{"status":"run"}',
 '{"config":{"testType":"GAIA","appId":"main","reportName":"启动检查","labels":["startup"]}}'
 FROM unnest(ARRAY['at-threshold','equal','below']) AS id;`)
	if err != nil {
		t.Fatal(err)
	}
	step := func(id, stage, state, percent string) {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id="+id, nil, admin, 200, &out)
		if portalText(out, "code") != "200" {
			t.Fatal(out)
		}
		var actualStage, actualState, actualPercent string
		err := db.QueryRow(`SELECT stage,status,coalesce(deploy_result::jsonb->>'successPercentage','') FROM legacy_deploy_service_log WHERE id=$1`, id).
			Scan(&actualStage, &actualState, &actualPercent)
		if err != nil || actualStage != stage || actualState != state || actualPercent != percent {
			t.Fatalf("%s: %q %q %q %v", id, actualStage, actualState, actualPercent, err)
		}
	}
	step("at-threshold", "deploy", "run", "")
	fresh.Store(true)
	step("equal", "deploy", "run", "")
	step("at-threshold", "start", "create", "90")
	step("below", "deploy", "fail", "80")
	var failedSummary string
	var queued int
	if err = db.QueryRow("SELECT deploy_result::jsonb->>'status' FROM legacy_deploy_service_log WHERE id='at-threshold'").Scan(&failedSummary); err != nil || failedSummary != "fail" {
		t.Fatal(failedSummary, err)
	}
	if err = db.QueryRow("SELECT count(*) FROM liveops_engineering_items").Scan(&queued); err != nil || queued != 1 || progress.Load() != 2 {
		t.Fatal(queued, progress.Load(), err)
	}
}

func TestEngineeringGoonResumesImportedScriptAfterGaia(t *testing.T) {
	db := environmentTestDB(t)
	var details, creates atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/reports/legacy-gaia":
			details.Add(1)
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"state": "1", "totalNum": 2, "totalSuccessNum": 2}})
		case "/reports":
			creates.Add(1)
			t.Error("historical script continuation ran Gaia a second time")
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected provider path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	s, err := New(t.Context(), db, Options{
		AdminPassword: testEnvironmentPassword,
		Dialing:       gaiaprovider.Reports{CreateURL: provider.URL + "/reports", DetailURL: provider.URL + "/reports/{reportId}"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('old-qa','历史拨测','1','upgrade');
 INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','local-test','{"amId":"local-test","amName":"已登记测试","appId":"main","steps":[{"stepType":"startStep","stepName":"开始"}]}');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 VALUES ('old-gaia-passed','old-qa','main','m','样例服务','appDeploy','M1',1,'test','run',
 '{"config":{"gaiaTestConfig":"require","scriptTestConfig":"require","scriptTest":{"testScriptId":"local-test","appId":"main"}},"call":{"gaiaTestCall":"run"},"result":{"gaiaTest":{"jobId":"legacy-gaia"}}}'),
 ('ambiguous-script','old-qa','main','z','样例服务','appDeploy','M1',2,'test','run',
 '{"config":{"gaiaTestConfig":"require","scriptTestConfig":"require","scriptTest":{"testScriptId":"local-test","appId":"main"}},"call":{"gaiaTestCall":"finish","scriptTestCall":"run"},"result":{"gaiaTest":{"jobId":"legacy-gaia"}}}');`)
	if err != nil {
		t.Fatal(err)
	}
	call := func(id string) {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id="+id, nil, admin, 200, &out)
		if portalText(out, "code") != "200" {
			t.Fatal(out)
		}
	}
	call("ambiguous-script")
	call("old-gaia-passed")
	call("old-gaia-passed")
	for i := 0; i < 3; i++ {
		if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE state IN ('watch','waiting')"); err != nil {
			t.Fatal(err)
		}
		if _, err = s.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	call("old-gaia-passed")
	var state, report, job string
	err = db.QueryRow(`SELECT l.status,i.receipt#>>'{confirmedChecks,0,reportId}',i.receipt#>>'{checks,0,jobId}'
 FROM legacy_deploy_service_log l JOIN liveops_engineering_items i ON i.service=l.id
 JOIN liveops_deployment_doc d ON d.family='dp_appmodel_job_t' AND d.id=i.receipt#>>'{checks,0,jobId}'
 WHERE l.id='old-gaia-passed'`).Scan(&state, &report, &job)
	if err != nil || state != "success" || report != "legacy-gaia" || job == "" {
		t.Fatal(state, report, job, err)
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM liveops_engineering_items").Scan(&count); err != nil || count != 1 || details.Load() != 1 || creates.Load() != 0 {
		t.Fatal(count, details.Load(), creates.Load(), err)
	}
}

func TestEngineeringGoonRetainsHistoricalStartupProgress(t *testing.T) {
	db := environmentTestDB(t)
	var creates atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data portalInput
		switch r.URL.Path {
		case "/reports":
			creates.Add(1)
			data = portalInput{"id": "new-report"}
		case "/reports/partial":
			data = portalInput{"state": "1", "totalNum": 4, "totalSuccessNum": 2}
		case "/reports/new-report":
			data = portalInput{"state": "1", "totalNum": 4, "totalSuccessNum": 4}
		case "/reports/timed-out":
			data = portalInput{"state": "0", "totalNum": 4, "totalSuccessNum": 1}
		case "/reports/empty":
			data = portalInput{"state": "1", "totalNum": 0, "totalSuccessNum": 0}
		default:
			t.Errorf("unexpected provider path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": data})
	}))
	defer provider.Close()
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword,
		Dialing: gaiaprovider.Reports{CreateURL: provider.URL + "/reports", DetailURL: provider.URL + "/reports/{reportId}"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	if _, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('startup-qa','历史启动恢复','1','upgrade')`); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		id        string
		age, best int64
	}{{"partial", 5, 25}, {"timed-out", 300, 75}, {"empty", 5, 0}} {
		document := portalInput{
			"config": portalInput{"testType": "GAIA", "appId": "main", "reportName": "启动检查", "labels": []string{"selected"},
				"delay": 10, "interval": 23, "timeout": 60},
			"call":   portalInput{"beginTime": time.Now().Add(-time.Duration(fixture.age) * time.Second).UnixMilli(), "callTime": 2, "accrueSuccessPercentage": fixture.best},
			"result": portalInput{"jobId": fixture.id},
		}
		_, err = db.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,start_result,dialing_test)
 VALUES ($1,'startup-qa','main',$1,'启动服务','appDeploy','M1',1,'start','run',$2,
 '{"config":{"scriptTestConfig":"require","scriptTest":{"appId":"main","testScriptId":"post-start"}}}')`, fixture.id, marshalEngineering(document))
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(id, stage, state, summaryState, best string) {
		t.Helper()
		var gotStage, gotState, gotSummary, gotBest string
		err := db.QueryRow(`SELECT stage,status,start_result::jsonb#>>'{status}',start_result::jsonb#>>'{call,accrueSuccessPercentage}'
 FROM legacy_deploy_service_log WHERE id=$1`, id).Scan(&gotStage, &gotState, &gotSummary, &gotBest)
		if err != nil || gotStage != stage || gotState != state || gotSummary != summaryState || gotBest != best {
			t.Fatalf("%s got %q %q %q %q %v", id, gotStage, gotState, gotSummary, gotBest, err)
		}
	}
	call := func(id string) {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id="+id, nil, admin, 200, &out)
		if portalText(out, "code") != "200" {
			t.Fatal(out)
		}
	}
	call("partial")
	check("partial", "start", "create", "create", "50")
	var waiting bool
	if err = db.QueryRow("SELECT due>clock_timestamp()+interval '20s' FROM liveops_engineering_items WHERE service='partial'").Scan(&waiting); err != nil || !waiting {
		t.Fatal(waiting, err)
	}
	call("partial")
	for i := 0; i < 2; i++ {
		if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service='partial'"); err != nil {
			t.Fatal(err)
		}
		if _, err = s.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check("partial", "test", "create", "success", "100")
	call("timed-out")
	check("timed-out", "test", "create", "fail", "75")
	call("empty")
	check("empty", "test", "create", "fail", "0")
	if creates.Load() != 1 {
		t.Fatal(creates.Load())
	}
}
