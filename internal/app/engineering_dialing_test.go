package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"hiops/internal/gaiaprovider"
	"hiops/internal/store"
)

func TestEngineeringDialingRetriesBeforeStartingScript(t *testing.T) {
	db := environmentTestDB(t)
	ctx := context.Background()
	var reports atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data portalInput
		switch r.URL.Path {
		case "/reports":
			data = portalInput{"id": fmt.Sprintf("try-%d", reports.Add(1))}
		case "/reports/try-1":
			data = portalInput{"state": "1", "totalNum": 4, "totalSuccessNum": 3}
		case "/reports/try-2":
			data = portalInput{"state": "1", "totalNum": 4, "totalSuccessNum": 4}
		default:
			t.Errorf("unexpected report path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": data})
	}))
	defer provider.Close()
	options := Options{AdminPassword: testEnvironmentPassword, Dialing: gaiaprovider.Reports{CreateURL: provider.URL + "/reports", DetailURL: provider.URL + "/reports/{reportId}"}}
	s, err := New(ctx, db, options)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('checks','组合检查','1');
 INSERT INTO ` + store.LegacyTablePrefix + `deployment_doc(family,id,payload) VALUES ('dp_appmodel_t','script-check',
 '{"amId":"script-check","amName":"组合后的脚本","appId":"main","steps":[{"stepType":"startStep","stepName":"启动"}]}');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 VALUES('checks-row','checks','main','script-check','组合','appDeploy','M2',1,'deploy','success',
 '{"delay":0,"interval":30,"maxtime":2,"config":{"gaiaTestConfig":"require","gaiaTest":{"appId":"main","reportName":"组合报告"},"scriptTestConfig":"require","scriptTest":{"testScriptId":"script-check"}}}');`)
	work := func(run *Server, want bool) {
		t.Helper()
		if done, err := run.processEngineering(ctx); err != nil || done != want {
			t.Fatal(done, err, want)
		}
	}
	var out portalInput
	identityRequest(t, h, "POST", engineeringAPI+"/start/test/single?projectId=checks&deployLevel=M2&id=checks-row", nil, admin, 200, &out)
	if !recSuccess(out) {
		t.Fatal(out)
	}
	work(s, true)
	// The manual refresh and background worker advance the same persisted state.
	identityRequest(t, h, "POST", engineeringServiceAPI+"/goon?id=checks-row", nil, admin, 200, &out)
	var waiting bool
	var count int
	err = db.QueryRow(`SELECT state='waiting' AND due>clock_timestamp()+interval '20 seconds' AND receipt->>'attempt'='1',
 (SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t')
 FROM `+store.LegacyTablePrefix+`engineering_items WHERE service='checks-row'`).Scan(&waiting, &count)
	if err != nil || !waiting || count != 0 || reports.Load() != 1 {
		t.Fatal(waiting, count, reports.Load(), err)
	}
	restarted, err := New(ctx, db, options)
	if err != nil {
		t.Fatal(err)
	}
	work(restarted, false)
	for range 3 {
		exec(`UPDATE ` + store.LegacyTablePrefix + `engineering_items SET due=clock_timestamp() WHERE service='checks-row'`)
		work(restarted, true)
	}
	var state, report, job string
	err = db.QueryRow(`SELECT status,dialing_test::jsonb#>>'{result,checks,0,reportId}',dialing_test::jsonb#>>'{result,checks,1,jobId}' FROM legacy_deploy_service_log WHERE id='checks-row'`).Scan(&state, &report, &job)
	if err != nil || state != "success" || report != "try-2" || job == "" || reports.Load() != 2 {
		t.Fatal(state, report, job, reports.Load(), err)
	}
}
