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

func TestRecentDeploymentsCrossPagePostgres(t *testing.T) {
	db := testkit.Platform(t)
	env := testkit.AddEnvironment(t, db, apiEnv)
	env.SetMaxOpenConns(1)
	mux := stackListHandler(db, env)
	// 最早入库的堆栈最后才执行，另外两条同微秒，按入库序号确定先后。
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,inputs_json,started_at)
 SELECT 'r'||n,'lab','template',CASE WHEN n=1 THEN 'failed' ELSE 'succeeded' END,
 CASE WHEN n=2 THEN 'group' ELSE 'tpl' END,
 CASE WHEN n=2 THEN '{"runGroupId":"group"}'::jsonb ELSE '{"templateId":"tpl","data":"private-run"}'::jsonb END,
 '2026-01-01 00:00:01+00'::timestamptz - (CASE WHEN n=3 THEN 2 ELSE n END) * interval '1 microsecond'
 FROM generate_series(1,125) n;
 INSERT INTO deploy_stacks(family,id,payload)
 SELECT 'dp_stack_v1','s'||n,jsonb_build_object(
 'name','staging-'||n,'serviceName','orders','executionRunId','r'||n,'status','pending','appId','test-app',
 'parameters',jsonb_build_object('a','private-stack'),
 CASE WHEN n=2 THEN 'runGroupId' ELSE 'templateId' END, CASE WHEN n=2 THEN 'group' ELSE 'tpl' END)
 FROM generate_series(1,125) n ORDER BY n`)
	list := invokeAPI(t, mux, http.MethodGet, "deploy/stacks", nil, 200)
	if bytes.Contains(list, []byte(`"id":"s1"`)) {
		t.Fatal("fixture must put s1 outside the first stack page")
	}
	data := invokeAPI(t, mux, http.MethodGet, "deploy/recent-deployments", nil, 200)
	var page struct {
		HasStacks bool
		Items     []struct {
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
	if !page.HasStacks || !slices.Equal(ids, []string{"s1", "s3", "s2", "s4", "s5", "s6", "s7", "s8"}) {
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
	db := testkit.Platform(t)
	env := testkit.AddEnvironment(t, db, apiEnv)
	env.SetMaxOpenConns(1)
	mux := stackListHandler(db, env)
	const path = "deploy/recent-deployments"
	check := func(has bool, ids ...string) {
		t.Helper()
		data := invokeAPI(t, mux, http.MethodGet, path, nil, 200)
		var page struct {
			EnvID     string
			HasStacks bool
			Items     []struct{ ID string }
		}
		if err := json.Unmarshal(data, &page); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range page.Items {
			got = append(got, row.ID)
		}
		if page.EnvID != apiEnv || page.HasStacks != has || page.Items == nil || !slices.Equal(got, ids) {
			t.Fatalf("got env=%s present=%v ids=%v; want %v %v", page.EnvID, page.HasStacks, got, has, ids)
		}
	}
	check(false)
	invokeAPI(t, mux, http.MethodGet, path+"?limit=100", nil, 400)
	writeFixture(t, env, `INSERT INTO deploy_stacks(family,id,payload)
 SELECT 'dp_stack_v1','foreign-'||n,'{"appId":"other","name":"foreign"}'
 FROM generate_series(1,66) n`)
	check(false)
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,started_at)
 VALUES ('pending','lab','template','tpl',NULL),('other','elsewhere','template','tpl',now()),
 ('job','lab','job','tpl',now()), ('wrong','lab','template','elsewhere',now()),
 ('shared','lab','template','tpl',now()), ('reserved','lab','template','tpl',now()),
 ('zero','lab','template','tpl','0001-01-01'),('correct','lab','template','tpl',now());
 INSERT INTO deploy_stacks(family,id,payload)
 SELECT 'dp_stack_v1',CASE WHEN id='reserved' THEN 'new' ELSE id END,
 jsonb_build_object('templateId','tpl','executionRunId',id) FROM exec_runs WHERE id<>'correct';
 INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_stack_v1','shared-too','{"executionRunId":"shared","appId":"other"}'),
 ('dp_stack_v1','wrong-doc','{"id":"other","executionRunId":"correct"}')`)
	check(true)
	// 超过两批无效绑定都在同一微秒。游标必须跳过这些记录且不能错过更早的有效行。
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,started_at)
 SELECT 'candidate-'||n,'lab','template','tpl','2026-01-02 01:02:03.123456+00'
 FROM generate_series(1,46) n;
 INSERT INTO deploy_stacks(family,seq,id,payload)
 SELECT 'dp_stack_v1',500,'row-'||lpad(n::text,2,'0'),jsonb_build_object('templateId','tpl','executionRunId','candidate-'||n,
 'appId',CASE WHEN n<=8 THEN 'test-app' ELSE 'foreign' END)
 FROM generate_series(1,46)n ORDER BY n`)
	check(true, "row-08", "row-07", "row-06", "row-05", "row-04", "row-03", "row-02", "row-01")
}
