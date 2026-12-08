package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"hiops/internal/iacprovider"
	"hiops/internal/store"
)

func TestEngineeringIaCRecoversOnlyCorrelatedDispatch(t *testing.T) {
	db := environmentTestDB(t)
	var writes, reads atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/rest/v1/stack/eaas/info" {
			writes.Add(1)
			http.Error(w, "unexpected deployment invocation", 500)
			return
		}
		id := r.URL.Query().Get("id")
		request := "unrelated-request"
		if id == "actual-stack" {
			request = "good-run/good-service"
		}
		reads.Add(1)
		json.NewEncoder(w).Encode(portalInput{"code": 200, "data": portalInput{"id": id, "requestId": request, "status": "SUCCESS", "updateTime": 102}})
	}))
	defer provider.Close()
	client, err := iacprovider.New(provider.URL, "isolated-fixture")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword, IaCProvider: client})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('dispatch-project','中断工程','1');
 INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,batch_id,stage,status)
 VALUES ('good-service','dispatch-project','main','tpl','iac',1,'deploy','run'),
 ('bad-service','dispatch-project','main','tpl','iac',1,'deploy','run');
 INSERT INTO ` + store.LegacyTablePrefix + `engineering_runs(id,project,task_key,stage,level,actor) VALUES
 ('good-run','dispatch-project','good','deploy','M3','admin'),('bad-run','dispatch-project','bad','deploy','M3','admin');
 INSERT INTO ` + store.LegacyTablePrefix + `engineering_items(run_id,service,position,state,inputs,receipt,due)
 VALUES ('good-run','good-service',1,'dispatch','{}','{"provider":"iac","priorStackId":"actual-stack","previousUpdate":100,"requestId":"good-run/good-service"}',clock_timestamp()-interval '2 seconds'),
 ('bad-run','bad-service',1,'dispatch','{}','{"provider":"iac","priorStackId":"other-stack","previousUpdate":100,"requestId":"bad-run/bad-service"}',clock_timestamp()-interval '1 second');`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		more, err := s.processEngineering(ctx)
		if err != nil || !more {
			t.Fatal(more, err)
		}
	}
	var expected, unexpected string
	var uncertain bool
	err = db.QueryRow(`SELECT (SELECT state FROM `+store.LegacyTablePrefix+`engineering_items WHERE run_id='good-run'),
 (SELECT state FROM `+store.LegacyTablePrefix+`engineering_items WHERE run_id='bad-run'),
 (SELECT (receipt->>'unconfirmed')::boolean FROM `+store.LegacyTablePrefix+`engineering_items WHERE run_id='bad-run')`).Scan(&expected, &unexpected, &uncertain)
	if err != nil || expected != "watch" || unexpected != "fail" || !uncertain || writes.Load() != 0 || reads.Load() != 2 {
		t.Fatal(expected, unexpected, uncertain, writes.Load(), reads.Load(), err)
	}
	if _, err = db.Exec("UPDATE " + store.LegacyTablePrefix + "engineering_items SET due=now() WHERE run_id='good-run'"); err != nil {
		t.Fatal(err)
	}
	more, err := s.processEngineering(ctx)
	if err != nil || !more {
		t.Fatal(more, err)
	}
	err = db.QueryRow("SELECT status FROM legacy_deploy_service_log WHERE id='good-service'").Scan(&expected)
	if err != nil || expected != "success" || reads.Load() != 3 || writes.Load() != 0 {
		t.Fatal(expected, writes.Load(), reads.Load(), err)
	}
}
