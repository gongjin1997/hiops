package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"hiops/internal/testkit"
)

const (
	stackInput = `'{"templateId":"tpl","templateVersion":"one","templateRevision":"revision"}'`
	groupInput = `'{"runGroupId":"group","runGroupVersion":"v1","members":[{"key":"m1","templateId":"tpl","templateVersion":"one","templateRevision":"revision","templateName":"demo"}]}'`
)

func TestRecentDeploymentsCrossPagePostgres(t *testing.T) {
	f := newAPIFixture(t)
	env := f.db
	env.SetMaxOpenConns(1)
	mux, _ := f.routes()
	// 最早入库的堆栈最后才执行，另外两条同微秒，按入库序号确定先后。
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,actor,inputs_json,started_at)
 SELECT 'r'||n,'lab','template',CASE WHEN n=1 THEN 'failed' ELSE 'succeeded' END,
 CASE WHEN n=2 THEN 'group' ELSE 'tpl' END,'op',CASE WHEN n=2 THEN `+groupInput+`::jsonb ELSE `+stackInput+`::jsonb END,
 '2026-01-01 00:00:01+00'::timestamptz - (CASE WHEN n=3 THEN 2 ELSE n END) * interval '1 microsecond'
 FROM generate_series(1,125)n;
 INSERT INTO deploy_stacks(environment_id,id,name,service_name,execution_run_id,template_id,template_version,template_revision,run_group_id,run_group_version,members,created_by,parameters,created_at)
 SELECT 'lab', 's'||n,'staging-'||n,'orders',r.id,coalesce(r.inputs_json->>'templateId',''),coalesce(r.inputs_json->>'templateVersion',''),coalesce(r.inputs_json->>'templateRevision',''),
 coalesce(r.inputs_json->>'runGroupId',''),coalesce(r.inputs_json->>'runGroupVersion',''),coalesce(r.inputs_json->'members','[]'),r.actor,'{"a":"private-stack"}',now()
 FROM generate_series(1,125)n JOIN exec_runs r ON r.id='r'||n ORDER BY n`)
	list := invokeAPI(t, mux, http.MethodGet, "deploy/records", nil, 200)
	if bytes.Contains(list, []byte(`"id":"s1"`)) {
		t.Fatal("fixture must put s1 outside the first stack page")
	}
	data := invokeAPI(t, mux, http.MethodGet, "deploy/recent-deployments", nil, 200)
	var page struct {
		HasDeployments bool
		Items          []struct {
			ID, Name, ServiceName, Kind, Status string
			StartedAt                           time.Time
		}
	}
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, row := range page.Items {
		ids = append(ids, row.ID)
	}
	if !page.HasDeployments || !slices.Equal(ids, []string{"s1", "s3", "s2", "s4", "s5", "s6", "s7", "s8"}) {
		t.Fatalf("wrong recent deployments: %v", ids)
	}
	first := page.Items[0]
	if first.Status != "failed" || first.Kind != "template" || first.ServiceName != "orders" || first.Name != "staging-1" ||
		first.StartedAt.Nanosecond() != 999999000 || page.Items[2].Kind != "run-group" {
		t.Fatalf("lost execution snapshot: %+v", first)
	}
	for _, key := range []string{"private-", "parameters", "inputs", "steps", "targets", "executionRunId", "summary", "createdBy"} {
		if bytes.Contains(data, []byte(key)) {
			t.Errorf("unexpected field %s in overview", key)
		}
	}
	t.Logf("125 stacks: first page %d bytes, recent deployments %d bytes", len(list), len(data))
}

func TestRecentDeploymentsVerifiedRowsPostgres(t *testing.T) {
	f := newAPIFixture(t)
	env := f.db
	env.SetMaxOpenConns(1)
	mux, _ := f.routes()
	const path = "deploy/recent-deployments"
	check := func(has bool, ids ...string) {
		t.Helper()
		data := invokeAPI(t, mux, http.MethodGet, path, nil, 200)
		var page struct {
			EnvID          string
			HasDeployments bool
			Items          []struct{ ID string }
		}
		if err := json.Unmarshal(data, &page); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range page.Items {
			got = append(got, row.ID)
		}
		if page.EnvID != apiEnv || page.HasDeployments != has || page.Items == nil || !slices.Equal(got, ids) {
			t.Fatalf("got env=%s present=%v ids=%v; want %v %v", page.EnvID, page.HasDeployments, got, has, ids)
		}
	}
	check(false)
	invokeAPI(t, mux, http.MethodGet, path+"?limit=100", nil, 400)
	testkit.AddEnvironment(t, f.platform.DB, "other")
	writeFixture(t, f.platform.DB, `INSERT INTO deploy_stacks(environment_id,id,name,execution_run_id,template_id,created_by,created_at)
SELECT 'other', 'foreign-'||n,'foreign','f-'||n,'tpl','op',now() FROM generate_series(1,66)n`)
	check(false)
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,started_at)
 VALUES ('pending','lab','template','tpl',NULL),('other','elsewhere','template','tpl',now()),
 ('job','lab','job','tpl',now()), ('wrong','lab','template','elsewhere',now()),
 ('wrong-actor','lab','template','tpl',now()),('reserved','lab','template','tpl',now()),
 ('zero','lab','template','tpl','0001-01-01'),('wrong-input','lab','template','tpl',now());
 UPDATE exec_runs SET actor='op',inputs_json=`+stackInput+` WHERE id<>'wrong-input';
 INSERT INTO deploy_stacks(environment_id,id,name,execution_run_id,template_id,template_version,template_revision,created_by,created_at)
 SELECT 'lab', CASE WHEN id='reserved' THEN 'new' ELSE id END,id,id,'tpl','one','revision',
 CASE WHEN id='wrong-actor' THEN 'another' ELSE 'op' END,now() FROM exec_runs`)
	check(true)
	// 相同开始时间按环境内堆栈的入库顺序取最近八项。
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,started_at,inputs_json,actor)
 SELECT 'candidate-'||n,CASE WHEN n<=8 THEN 'lab' ELSE 'other' END,'template','tpl','2026-01-02 01:02:03.123456+00',`+stackInput+`,'op'
 FROM generate_series(1,46)n;
 INSERT INTO deploy_stacks(environment_id,id,name,execution_run_id,template_id,template_version,template_revision,created_by,created_at)
 SELECT 'lab', 'row-'||lpad(n::text,2,'0'),'demo','candidate-'||n,'tpl','one','revision','op',now() FROM generate_series(1,46)n ORDER BY n`)
	check(true, "row-08", "row-07", "row-06", "row-05", "row-04", "row-03", "row-02", "row-01")
}
