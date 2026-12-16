package stackops_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
)

func legacyFixture(t *testing.T, f *fixture) (string, func(string) string, *int) {
	t.Helper()
	group := contract.ResourceNetworkID("model-stack-group-v1", "app-demo", "model", "task")[:32]
	id := contract.ResourceNetworkID("model-stack-host-v1", group, "log")[:32]
	seed(t, f.db, `CREATE TABLE deploy_stack_logs(id text,family text,payload jsonb,PRIMARY KEY(family,id));
        CREATE TABLE deploy_stack_config_works(id text,payload jsonb);
        INSERT INTO deploy_stacks VALUES ('model','dp_appmodel_job_t','{"appId":"app-demo","amId":"tpl-demo","amVersion":"v1","createBy":"operator","taskList":[{"taskId":"task","taskType":"createStack"}]}')`)
	seed(t, f.db, `INSERT INTO deploy_stack_groups VALUES ($1,jsonb_build_object('groupId',$1::text,'appId','app-demo','appModelId','tpl-demo',
        'modelJobId','model','modelTaskId','task','createBy','operator','appStackId',jsonb_build_array('model')))`, group)
	seed(t, f.db, `INSERT INTO deploy_stack_entries VALUES ($1,jsonb_build_object('stackId',$1::text,'appId','app-demo','appModelId','tpl-demo','groupId',$2::text,
        'hostName','host-1','hostIp','192.0.2.1','port','9123','processRule','fixture','modelHostLogId','log','modelGroupId',$2::text,
        'modelJobId','model','modelTaskId','task','createBy','operator',
        'command','[{"type":"script","name":"状态检查","builtin":"stack-status-v1","script":""}]'::jsonb))`, id, group)
	queued := 0
	base := contract.NewService(f.db, nil, nil, contract.StorageSources{ParameterEnvironment: "main", ParameterApp: "app-demo",
		StackCheckRunner: f.svc.RunStackOpsChecks,
		StackStatus: contract.StackStatusBackend{Queue: func(context.Context, *sql.Tx, contract.StackStatusRequest) error {
			queued++
			return contract.IACScriptRejection("controlled stop")
		}},
	})
	mux := http.NewServeMux()
	stack.New(base).RegisterStacks(mux, func(h http.Handler) http.Handler { return h })
	post := func(confirm string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"exceType": "状态检查", "stackId": id, "confirmEnvironment": confirm})
		r := httptest.NewRequest("POST", contract.StackStatusDeployPath, strings.NewReader(string(raw)))
		r.Header.Set("appid", "app-demo")
		r.Header.Set("userid", f.actor)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out contract.Document
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || strings.Contains(w.Body.String(), "PRIVATE_MARK") {
			t.Fatal("unsafe legacy response")
		}
		return out.String("code")
	}
	return stackBase + "stacks/" + id + "/ops", post, &queued
}

func TestBoundStackLegacyPermissionPostgres(t *testing.T) {
	f := setup(t)
	path, post, queued := legacyFixture(t, f)
	f.actor = "reader"
	if post("") != "201" || *queued != 0 {
		t.Fatal("native permission")
	}
	f.actor = "operator"
	seed(t, f.db, "UPDATE env_environments SET environment_class='production'")
	if post("") != "201" || *queued != 0 {
		t.Fatal("native production")
	}
	if post("Main") != "201" || *queued != 1 {
		t.Fatal("native intercept")
	}
	f.save(t)
	f.actor = "reader"
	if post("Main") != "201" || f.calls.Load() != 0 {
		t.Fatal("DB permission")
	}
	f.actor = "operator"
	if post("") != "201" || f.calls.Load() != 0 {
		t.Fatal("DB production")
	}
	if post("Main") != "200" || f.calls.Load() != 4 {
		t.Fatal("DB checks")
	}
	after := f.read(t, path)
	if after["checkSequence"] != float64(1) || len(after["statusCheckResults"].([]any)) != 4 {
		t.Fatal("shared readback")
	}
	f.expect(t, "POST", path+checkSuffix, `{"confirmEnvironment":"Main"}`, 200)
	if f.read(t, path)["checkSequence"] != float64(2) {
		t.Fatal("separate sequences")
	}
	var logs int
	if f.db.QueryRow("SELECT count(*) FROM deploy_stack_logs").Scan(&logs) != nil || logs != 1 {
		t.Fatal("legacy logs")
	}
	t.Log("evidence legacy status branches require dedicated execute grant and production confirmation, native callback stopped, DB checks share original GET and sequence")
}

func TestBoundStackLegacyConflictsPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	seed(t, f.db, `UPDATE deploy_stack_groups SET payload=payload-'amVersion'`)
	if view := f.read(t, oldURL); view["bindingState"] != "unverified" || view["templateVersion"] != "" {
		t.Fatal("followed head")
	}
	f.expect(t, "POST", oldURL+checkSuffix, "{}", 422)
	seed(t, f.db, `UPDATE deploy_stack_groups SET payload=payload||'{"amVersion":"v1","appStackId":[]}'`)
	f.expect(t, "POST", oldURL+checkSuffix, "{}", 404)
	seed(t, f.db, `UPDATE deploy_stack_groups SET payload=payload||'{"appStackId":["stack-old"]}';
        UPDATE deploy_stack_entries SET payload=payload||'{"amVersion":"v2"}'`)
	f.expect(t, "POST", oldURL+checkSuffix, "{}", 404)
	if f.calls.Load() != 0 {
		t.Fatal("ambiguous legacy calls")
	}
	t.Log("evidence unpinned old group does not follow current, wrong version and missing reverse membership denied")
}

func TestBoundStackLegacyHistoricalResultPostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, one, 200)
	seed(t, f.db, `UPDATE deploy_stack_entries SET payload=payload||'{"lastStatusCheckAt":"PRIVATE_MARK","statusCheckResults":[
      {"executor":"node","checkId":"tcp","checkName":"A TCP","checkType":"tcp","targetHost":"host-1","checkedAt":"2026-10-05T08:01:00Z","verdict":"passed","message":"PRIVATE_MARK"}]}'`)
	view := f.read(t, oldURL)
	if view["lastStatusCheckAt"] != "2026-10-05T08:01:00Z" || view["checkState"] != "complete" || view["checkSequence"] != float64(0) {
		t.Fatal("old projection")
	}
	seed(t, f.db, `UPDATE deploy_stack_entries SET payload=jsonb_set(payload,'{statusCheckResults,0,targetHost}','"host-2"')`)
	view = f.read(t, oldURL)
	if view["checkState"] != "unknown" || view["lastStatusCheckAt"] != nil {
		t.Fatal("foreign projection")
	}
	seed(t, f.db, `UPDATE deploy_stack_groups SET payload=payload||'{"projectId":"outside"}'`)
	f.expect(t, "POST", oldURL+checkSuffix, "{}", 404)
	if f.calls.Load() != 0 {
		t.Fatal("legacy group ownership")
	}
	t.Log("evidence legacy pre-sequence result limited to matched facts and check timestamp, other host unknown, other group environment denied")
}
