package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/gaiaprovider"
)

func TestEngineeringHistoricalStartupObservationException(t *testing.T) {
	db := environmentTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var creates, outages atomic.Int32
	var pending = make(chan string, 2)
	var release = make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/reports/")
		state := portalInput{"state": "1", "totalNum": 2, "totalSuccessNum": 2, "reportId": id}
		switch r.URL.Path {
		case "/reports":
			creates.Add(1)
			var request portalInput
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			state = portalInput{"id": "issued-by-go-" + strings.TrimSuffix(portalText(request, "jobName"), "即时验收报告")}
		case "/reports/restart":
			outages.Add(1)
			fallthrough
		case "/reports/issued-by-go-native", "/reports/issued-by-go-failure", "/reports/paused":
			http.Error(w, "fixture unavailable", 503)
			return
		case "/reports/revoked", "/reports/cancelled":
			select {
			case pending <- id:
			case <-ctx.Done():
				return
			}
			select {
			case <-release:
				http.Error(w, "fixture unavailable", 503)
			case <-ctx.Done():
			}
			return
		case "/reports/normal":
		case "/reports/failure":
			state["totalSuccessNum"] = 1
		case "/reports/missing":
			http.NotFound(w, r)
			return
		case "/reports/missing-foreign":
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(portalInput{"code": 404, "appId": "outside-app"})
			return
		case "/reports/denied":
			http.Error(w, "forbidden", 403)
			return
		case "/reports/unauthenticated":
			http.Error(w, "unauthenticated", 401)
			return
		case "/reports/masked":
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(portalInput{"code": 403})
			return
		case "/reports/invalid":
			state["totalSuccessNum"] = -1
		case "/reports/missing-total":
			state["accountId"], state["tenantId"] = "bound-account", "bound-tenant"
			delete(state, "totalNum")
		case "/reports/missing-success":
			delete(state, "totalSuccessNum")
		case "/reports/missing-state":
			delete(state, "state")
		case "/reports/invalid-number":
			state["totalNum"] = "broken"
		case "/reports/mismatch":
			state["reportId"] = "another-report"
			delete(state, "totalNum")
		case "/reports/different-app":
			state["appId"] = "outside-app"
			delete(state, "state")
		case "/reports/different-account":
			state["accountId"] = "another-account"
			delete(state, "totalNum")
		case "/reports/different-tenant":
			state["tenantId"] = "another-tenant"
			delete(state, "totalSuccessNum")
		case "/reports/wrong-data":
			json.NewEncoder(w).Encode(portalInput{"code": 200, "data": []any{}})
			return
		case "/reports/bad-json":
			w.Write([]byte("not-json"))
			return
		case "/reports/absent":
			json.NewEncoder(w).Encode(portalInput{"code": 200})
			return
		default:
			t.Errorf("unexpected query for %q", id)
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": state})
	}))
	defer func() {
		close(release)
		provider.Close()
	}()
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword, Dialing: gaiaprovider.Reports{
		DetailURL: provider.URL + "/reports/{reportId}",
	}})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler(nil)
	admin := loginProjectionUser(t, handler, "admin")
	operator := grantProjectionUser(t, handler, admin, "main", "history-start-operator", "operator")
	member := loginProjectionUser(t, handler, operator.Username)
	if _, err = db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','safe-check','{"amId":"safe-check","amName":"配置测试","appId":"main","steps":[{"stepType":"startStep","stepName":"检查"}]}')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"restart", "normal", "failure",
		"missing", "absent", "missing-total", "missing-success", "missing-state", "invalid-number",
		"denied", "unauthenticated", "masked", "invalid", "mismatch", "missing-foreign", "different-app",
		"different-account", "different-tenant", "wrong-data", "bad-json", "no-id", "paused", "revoked", "cancelled", "native"} {
		if _, err = db.Exec("INSERT INTO legacy_deploy_project(id,name,version,type) VALUES($1,$1,'1','upgrade')", "p-"+id); err != nil {
			t.Fatal(err)
		}
		document := portalInput{"config": portalInput{"testType": "GAIA", "appId": "main", "accountId": "bound-account", "reportName": id, "interval": 60, "timeout": 600}}
		state := "create"
		if id != "native" {
			state = "run"
			document["call"] = portalInput{"beginTime": time.Now().Add(-3 * time.Second).UnixMilli(), "accrueSuccessPercentage": 25}
			if id != "no-id" {
				document["result"] = portalInput{"jobId": id, "response": portalInput{"tenantId": "bound-tenant"}}
			}
		}
		if _, err = db.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,
 stage,status,start_result,dialing_test) VALUES($1,$2,'main',$1,$1,'appDeploy','M2',1,'start',$3,$4,
 '{"config":{"scriptTestConfig":"require","scriptTest":{"appId":"main","testScriptId":"safe-check"}}}')`,
			id, "p-"+id, state, marshalEngineering(document)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec("INSERT INTO legacy_deploy_schedule(project_id,run_type) VALUES('p-paused','paused/runBatch')"); err != nil {
		t.Fatal(err)
	}
	goon := func(id string, cookie *http.Cookie) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, handler, "POST", engineeringServiceAPI+"/goon?id="+id, nil, cookie, 200, &out)
		return out
	}
	verify := func(id, stageState, recorded string, tests int) {
		t.Helper()
		var actualStageState, actualRecorded string
		var testCount int
		err := db.QueryRow(`SELECT stage||'/'||status,coalesce(start_result::jsonb#>>'{observation,state}',''),
 (SELECT count(*) FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id
 WHERE i.service=l.id AND r.stage='test') FROM legacy_deploy_service_log l WHERE id=$1`, id).Scan(&actualStageState, &actualRecorded, &testCount)
		if err != nil || actualStageState != stageState || actualRecorded != recorded || testCount != tests {
			t.Fatalf("%s got %q %q %d %v", id, actualStageState, actualRecorded, testCount, err)
		}
	}

	if out := goon("restart", admin); !recSuccess(out) || portalText(mapField(out, "data"), "status") != "fail" {
		t.Fatal(out)
	}
	goon("restart", admin)
	verify("restart", "test/create", "skipped", 1)
	var report, status, reason string
	err = db.QueryRow(`SELECT start_result::jsonb#>>'{observation,reportId}',start_result::jsonb#>>'{result,status}',
 start_result::jsonb#>>'{observation,reason}' FROM legacy_deploy_service_log WHERE id='restart'`).Scan(&report, &status, &reason)
	if err != nil || report != "restart" || status != "fail" || !strings.Contains(reason, "503") || outages.Load() != 1 {
		t.Fatal(report, status, reason, outages.Load(), err)
	}
	var schema string
	if err = db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	runHistoricalHandoffWorker(t, ctx, schema)
	verify("restart", "test/success", "skipped", 1)

	if out := goon("normal", admin); !recSuccess(out) {
		t.Fatal(out)
	}
	verify("normal", "test/create", "", 1)
	if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp()+interval '1 day' WHERE service='normal'"); err != nil {
		t.Fatal(err)
	}
	if out := goon("failure", admin); !recSuccess(out) {
		t.Fatal(out)
	}
	verify("failure", "start/create", "", 0)
	for _, fixture := range []struct{ id, reason string }{
		{"missing", "404"}, {"absent", "data"}, {"missing-total", "totalNum"}, {"missing-success", "totalSuccessNum"},
		{"missing-state", "state"}, {"invalid-number", "totalNum"},
	} {
		if out := goon(fixture.id, admin); !recSuccess(out) || portalText(mapField(out, "data"), "status") != "fail" {
			t.Fatal(fixture.id, out)
		}
		goon(fixture.id, admin)
		verify(fixture.id, "test/create", "skipped", 1)
		err = db.QueryRow(`SELECT start_result::jsonb#>>'{observation,reportId}',start_result::jsonb#>>'{result,status}',
 start_result::jsonb#>>'{observation,reason}' FROM legacy_deploy_service_log WHERE id=$1`, fixture.id).Scan(&report, &status, &reason)
		if err != nil || report != fixture.id || status != "fail" || !strings.Contains(reason, fixture.reason) {
			t.Fatal(fixture.id, report, status, reason, err)
		}
		if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp()+interval '1 day' WHERE service=$1", fixture.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"invalid", "denied", "unauthenticated", "masked", "mismatch", "missing-foreign", "different-app",
		"different-account", "different-tenant", "wrong-data", "bad-json", "no-id", "paused"} {
		goon(id, admin)
		verify(id, "start/run", "", 0)
	}
	// Legacy query recovery above needs only the report detail endpoint.
	s.options.Dialing.CreateURL = provider.URL + "/reports"
	if out := goon("native", admin); !recSuccess(out) {
		t.Fatal(out)
	}
	if _, err = s.processEngineering(ctx); err != nil {
		t.Fatal(err)
	}
	if out := goon("native", admin); recSuccess(out) {
		t.Fatal(out)
	}
	verify("native", "start/run", "", 0)
	if creates.Load() != 1 {
		t.Fatal(creates.Load())
	}
	if _, err = db.Exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service='failure'"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.processEngineering(ctx); err != nil {
		t.Fatal(err)
	}
	if out := goon("failure", admin); recSuccess(out) {
		t.Fatal(out)
	}
	verify("failure", "start/run", "", 0)
	if creates.Load() != 2 {
		t.Fatal(creates.Load())
	}

	cancelled := make(chan portalInput, 1)
	revoked := make(chan portalInput, 1)
	request := func(id string, cookie *http.Cookie, result chan<- portalInput) {
		req := httptest.NewRequest("POST", engineeringServiceAPI+"/goon?id="+id, nil).WithContext(ctx)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var out portalInput
		json.Unmarshal(w.Body.Bytes(), &out)
		result <- out
	}
	go request("cancelled", admin, cancelled)
	go request("revoked", member, revoked)
	for i := 0; i < 2; i++ {
		select {
		case <-pending:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if _, err = db.Exec("UPDATE memberships SET role='viewer' WHERE project_id='main' AND user_id=$1", operator.ID); err != nil {
		t.Fatal(err)
	}
	var reply portalInput
	identityRequest(t, handler, "POST", engineeringAPI+"/cancel/single?projectId=p-cancelled&id=cancelled", nil, admin, 200, &reply)
	if !recSuccess(reply) {
		t.Fatal(reply)
	}
	release <- struct{}{}
	release <- struct{}{}
	if out := <-revoked; recSuccess(out) {
		t.Fatal(out)
	}
	if out := <-cancelled; !recSuccess(out) {
		t.Fatal(out)
	}
	verify("cancelled", "start/cancel", "", 0)
	verify("revoked", "start/run", "", 0)
}
