package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	api "hiops/internal/deploy/api"
	"hiops/internal/testkit"
)

func listStackPage(t *testing.T, handler http.Handler, query string, want ...string) api.DeploymentPage {
	t.Helper()
	data := invokeAPI(t, handler, http.MethodGet, "deploy/records?"+query, nil, 200)
	var page api.DeploymentPage
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(page.Items))
	for _, st := range page.Items {
		ids = append(ids, st.ID)
	}
	if page.Items == nil || !slices.Equal(ids, want) {
		t.Fatalf("%q returned %v (nil=%t), want %v", query, ids, page.Items == nil, want)
	}
	return page
}

func TestStackStatusBeforePaginationPostgres(t *testing.T) {
	f := newAPIFixture(t)
	env := f.db
	env.SetMaxOpenConns(1)
	mux, _ := f.routes()
	// 最新 120 次部署均成功，失败列表必须从第 121 行起填满一页。
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,actor,inputs_json)
 SELECT 'r'||n,'lab','template',CASE WHEN n<=5 THEN 'failed' ELSE 'succeeded' END,
 CASE WHEN n=4 THEN 'group' ELSE 'tpl' END,'op',CASE WHEN n=4 THEN `+groupInput+`::jsonb ELSE `+stackInput+`::jsonb END
 FROM generate_series(1,125)n;
 INSERT INTO deploy_stacks(environment_id,id,name,service_name,execution_run_id,template_id,template_version,template_revision,run_group_id,run_group_version,members,created_by,created_at)
 SELECT 'lab', 's'||n,'staging-'||n,CASE WHEN n=3 THEN 'jobs' ELSE 'ORDERS' END,r.id,
 coalesce(r.inputs_json->>'templateId',''),coalesce(r.inputs_json->>'templateVersion',''),coalesce(r.inputs_json->>'templateRevision',''),
 coalesce(r.inputs_json->>'runGroupId',''),coalesce(r.inputs_json->>'runGroupVersion',''),coalesce(r.inputs_json->'members','[]'),r.actor,now()
 FROM generate_series(1,125)n JOIN exec_runs r ON r.id='r'||n ORDER BY n;
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,status)
 SELECT 'st'||n,'r'||n,'step','script','failed' FROM generate_series(1,5) n;
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status,attempt_count)
 SELECT 't'||n,'r'||n,'st'||n,'host-'||n,'failed',2 FROM generate_series(1,5) n;
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status)
 SELECT 'a'||n||'-'||j,'r'||n,'st'||n,'t'||n,j,'failed'
 FROM generate_series(1,5) n CROSS JOIN generate_series(1,2) j ORDER BY j DESC`)
	more := ""
	for i, want := range [][]string{{"s5", "s4"}, {"s3", "s2"}, {"s1"}} {
		page := listStackPage(t, mux, "limit=2&status=failed&before="+more, want...)
		if (page.NextCursor != "") != (i < 2) || (more != "" && page.NextCursor == more) {
			t.Fatalf("page %d: bad cursor %q", i, page.NextCursor)
		}
		more = page.NextCursor
		for _, st := range page.Items {
			n := st.ID[1:]
			if st.Status != "failed" || st.ExecutionRunID != "r"+n || !st.CanRetry {
				t.Fatalf("stack %s lost its status or retry state", st.ID)
			}
			if (st.MemberCount == 1) != (n == "4") {
				t.Fatalf("unexpected member count %d for %s", st.MemberCount, st.ID)
			}
			var detail api.StackRecord
			raw := invokeAPI(t, mux, "GET", "deploy/stacks/"+st.ID, nil, 200)
			if json.Unmarshal(raw, &detail) != nil || detail.Run == nil || detail.Run.ID != st.ExecutionRunID || len(detail.Run.Steps) != 1 {
				t.Fatal("missing detail", st.ID)
			}
			step := detail.Run.Steps[0]
			if step.ID != "st"+n || len(step.Targets) != 1 || step.Targets[0].ID != "t"+n || len(step.Targets[0].Attempts) != 2 {
				t.Fatalf("wrong details for %s", st.ID)
			}
			for i, a := range step.Targets[0].Attempts {
				if a.RunID != st.ExecutionRunID || a.TargetID != "t"+n || a.AttemptNo != i+1 || a.ID != "a"+n+"-"+strconv.Itoa(i+1) {
					t.Fatalf("misplaced history for %s", st.ID)
				}
			}
		}
	}
	if p := listStackPage(t, mux, "limit=3&status=failed&kind=template&q=orders", "s5", "s2", "s1"); p.NextCursor != "" {
		t.Fatal("unexpected cursor after last match")
	}
	listStackPage(t, mux, "status=failed&kind=run-group&q=StAgInG", "s4")
	listStackPage(t, mux, "status=pending&limit=2")
	listStackPage(t, mux, "limit=2&status=succeeded", "s125", "s124")
	listStackPage(t, mux, "limit=2", "s125", "s124")
	writeFixture(t, env, `UPDATE exec_runs SET status='failed' WHERE id='r124'`)
	listStackPage(t, mux, "limit=2&status=failed", "s124", "s5")
	for _, bad := range []string{"before=1&before=2", "kind=%ff", "cursor=invalid", "status=bogus", "kind=invalid", "limit=0", "limit=bad", "limit=201", "before=-4", "before=bad", "status=failed&status=succeeded", "q=%00", "q=%FF"} {
		invokeAPI(t, mux, http.MethodGet, "deploy/records?"+bad, nil, 400)
	}
	writeFixture(t, env, `UPDATE exec_runs SET inputs_json='{"runGroupId":""}' WHERE id='r4'`)
	listStackPage(t, mux, "status=failed&kind=run-group")
	if group := listStackPage(t, mux, "kind=run-group&status=unavailable", "s4"); group.Items[0].CanRetry {
		t.Fatal("empty execution group matched the stack")
	}
}

func TestStackPageRefillsAfterRejectedRowsPostgres(t *testing.T) {
	f := newAPIFixture(t)
	testkit.AddEnvironment(t, f.platform.DB, "other")
	env := f.db
	env.SetMaxOpenConns(1)
	mux, _ := f.routes()
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,actor,inputs_json)
 SELECT id,env,'template','failed',source,actor,`+stackInput+` FROM (VALUES
 ('good','lab','tpl','op'),('bad','lab','other','op'),('foreign','other','tpl','op'),('wrong-actor','lab','tpl','other')
 ) x(id,env,source,actor);
 INSERT INTO deploy_stacks(environment_id,id,name,execution_run_id,template_id,template_version,template_revision,created_by,created_at)
 SELECT 'lab', 'missing'||i,'selected','absent-'||i,'tpl','one','revision','op',now() FROM generate_series(1,205)i;
 INSERT INTO deploy_stacks(environment_id,id,name,execution_run_id,template_id,template_version,template_revision,created_by,created_at)
 SELECT 'lab', CASE id WHEN 'good' THEN 'valid' ELSE id END,'selected',id,'tpl','one','revision','op',now() FROM exec_runs ORDER BY exec_runs.id`)
	if _, err := env.Exec(`INSERT INTO deploy_stacks(environment_id,id,name,execution_run_id,template_id,created_at) VALUES('lab','duplicate','outside','good','tpl',now())`); err == nil {
		t.Fatal("accepted duplicate execution")
	}
	page := listStackPage(t, mux, "status=failed&q=selected&limit=1", "valid")
	if page.NextCursor != "" || page.Items[0].ExecutionRunID != "good" || page.Items[0].Status != "failed" {
		t.Fatal("unexpected cursor or incomplete live binding")
	}
	if got := listStackPage(t, mux, "q=selected&limit=1", "wrong-actor"); got.NextCursor == "" || got.Items[0].Status != "unavailable" || got.Items[0].CanRetry || got.Items[0].ExecutionRunID != "" {
		t.Fatal("mismatched owner must not expose a run")
	}
	writeFixture(t, env, `UPDATE exec_runs SET inputs_json=inputs_json||'{"runGroupId":null}' WHERE id='good'`)
	listStackPage(t, mux, "status=failed&q=selected&limit=1")
	invokeAPI(t, mux, "GET", "deploy/stacks/valid", nil, 409)
	invokeAPI(t, mux, "GET", "deploy/stacks/valid/logs", nil, 409)
	invokeAPI(t, mux, "POST", "deploy/stacks/valid/actions/retry", "{}", 409)
	if f.count("SELECT count(*) FROM exec_runs WHERE status<>'failed'") != 0 {
		t.Fatal("unexpected transition")
	}
}

func TestStackListActionSummaryPostgres(t *testing.T) {
	f := newAPIFixture(t)
	env := f.db
	env.SetMaxOpenConns(1)
	mux, _ := f.routes()
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,actor,inputs_json)
 SELECT id,'lab','template',st,'tpl','op',`+stackInput+` FROM (VALUES
 ('failed','failed'),('cancelled','cancelled'),('warning','succeeded_with_warnings'),('manual','manual_intervention'),
 ('unresolved','failed'),('active','running'),('empty','failed'),('done','succeeded')) e(id,st);
 INSERT INTO deploy_stacks(environment_id,id,name,execution_run_id,template_id,template_version,template_revision,created_by,parameters,created_at)
 SELECT 'lab', id,'stack-'||id,id,'tpl','one','revision','op','{"test":"private-parameter"}',now() FROM exec_runs;
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,status,input_json)
 SELECT id,id,'step','script',CASE WHEN id IN ('active','unresolved') THEN 'failed' ELSE status END,
 jsonb_build_object('script',repeat('unused-input',4000)) FROM exec_runs WHERE id<>'empty';
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status,attempt_count)
 SELECT id,id,id,'host',CASE WHEN id='manual' THEN 'failed' ELSE status END,1 FROM exec_steps;
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,output_json)
 SELECT id,id,id,id,1,status,jsonb_build_object('log',repeat('long-receipt',4000)) FROM exec_targets;
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES('other','unresolved','other','script','succeeded');
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status) VALUES('other','unresolved','other','other','unconfirmed')`)
	raw := invokeAPI(t, mux, "GET", "deploy/records", nil, 200)
	t.Logf("8 stacks, 7 execution histories: %d bytes", len(raw))
	var page struct {
		Items []struct {
			ID, Status                           string
			CanRetry                             *bool
			CanReconcile, CanAbandon, CanConfirm *bool
			Run, Parameters, Members             json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 8 {
		t.Fatal("missing stack rows", err)
	}
	for _, row := range page.Items {
		want := row.ID == "failed" || row.ID == "cancelled" || row.ID == "warning" || row.ID == "manual"
		if row.Run != nil || row.Parameters != nil || row.Members != nil || row.CanReconcile != nil || row.CanAbandon != nil || row.CanConfirm != nil {
			t.Errorf("%s: list projected execution detail or parameters", row.ID)
		}
		var detail struct{ CanRetry *bool }
		rawDetail := invokeAPI(t, mux, "GET", "deploy/stacks/"+row.ID, nil, 200)
		if json.Unmarshal(rawDetail, &detail) != nil || detail.CanRetry == nil || *detail.CanRetry != want {
			t.Errorf("%s: detail retry eligibility, want %t", row.ID, want)
		}
		if row.CanRetry == nil || *row.CanRetry != want {
			t.Errorf("%s retry eligibility, want %t", row.ID, want)
		}
	}
	writeFixture(t, env, `UPDATE exec_targets SET status='pending',attempt_count=0 WHERE run_id='manual'`)
	var unsent api.StackRecord
	dataPending := invokeAPI(t, mux, "GET", "deploy/stacks/manual", nil, 200)
	if err := json.Unmarshal(dataPending, &unsent); err != nil || !unsent.CanRetry || unsent.CanReconcile || unsent.CanConfirm || !unsent.CanAbandon {
		t.Fatalf("unsent target: retry=%v, actions=%+v, err=%v", unsent.CanRetry, unsent.ResolutionOptions, err)
	}
	writeFixture(t, env, `UPDATE exec_targets SET status='manual_intervention' WHERE run_id='manual'`)
	var one struct{ Items []struct{ CanRetry bool } }
	data := invokeAPI(t, mux, "GET", "deploy/records?status=manual_intervention", nil, 200)
	if json.Unmarshal(data, &one) != nil || len(one.Items) != 1 || one.Items[0].CanRetry {
		t.Fatal("unresolved manual target must prevent retry")
	}
	for _, executor := range []string{"script", "copyFile"} {
		if executor == "copyFile" {
			writeFixture(t, env, `UPDATE exec_steps SET executor_type='copyFile' WHERE run_id='manual'`)
		}
		var manual api.StackRecord
		raw := invokeAPI(t, mux, "GET", "deploy/stacks/manual", nil, 200)
		if err := json.Unmarshal(raw, &manual); err != nil || manual.CanRetry || manual.CanReconcile || !manual.CanAbandon || manual.CanConfirm != (executor == "script") {
			t.Fatalf("%s: invalid manual actions %+v, error %v", executor, manual.ResolutionOptions, err)
		}
	}
}

func TestDeploymentRecordSourcesAndScopePostgres(t *testing.T) {
	f := newAPIFixture(t)
	testkit.AddEnvironment(t, f.platform.DB, "other")
	mux, _ := f.routes()
	writeFixture(t, f.db, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,actor,inputs_json)
 VALUES('run','lab','template','failed','tpl','op',`+stackInput+`::jsonb);
 INSERT INTO deploy_stacks(environment_id,id,name,service_name,execution_run_id,template_id,template_name,template_version,template_revision,created_by,created_at)
 SELECT 'lab', 'same','deploy','orders',id,'tpl','orders tpl',inputs_json->>'templateVersion',inputs_json->>'templateRevision','op','2026-01-01' FROM exec_runs WHERE id='run';
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,requested_by,created_at)
 SELECT id,env,'release','billing','file','agent archive','v1','agent','sha',1,'rev',repeat('a',64),'failed','op',created FROM (VALUES
 ('same','lab','2026-01-01'::timestamptz),('z','lab','2026-01-01'),('newest','lab','2026-01-02'),('hidden','other','2026-01-03')
 ) t(id,env,created);
 INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('failed-node','lab','app1','192.0.2.1','init');
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status) VALUES ('lab','retry','same','failed-node','app1','failed')`)
	// 同页同号时只有发布有节点，空发布仍可列出。
	mixed := listStackPage(t, mux, "", "newest", "same", "z", "same")
	for i, count := range []int{0, 0, 0, 1} {
		row := mixed.Items[i]
		if row.CanRetry != (count > 0) || row.CanRollback || row.NodeCount != count {
			t.Fatalf("部署操作或节点数混入其他记录 %+v", row)
		}
	}
	next := ""
	for _, want := range []struct{ id, kind string }{{"newest", "release"}, {"same", "template"}, {"z", "release"}, {"same", "release"}} {
		page := listStackPage(t, mux, "limit=1&status=failed&before="+next, want.id)
		row := page.Items[0]
		if row.Kind != want.kind || row.EnvID != apiEnv || row.CreatedBy != "op" || row.Status != "failed" {
			t.Fatalf("部署记录混淆来源 %+v", row)
		}
		if row.Kind == "release" && (row.Application != "billing" || row.SourceVersion != "v1" || row.ConfigVersionID != "rev" || row.ExecutionRunID != "") {
			t.Fatalf("发布索引错误 %+v", row)
		}
		next = page.NextCursor
		if next != "" {
			invokeAPI(t, mux, "GET", "deploy/records?status=succeeded&before="+next, nil, 400)
		}
	}
	if next != "" {
		t.Fatal("最后一条记录仍有游标")
	}
	listStackPage(t, mux, "kind=release&application=billing&q=ARCHIVE", "newest", "z", "same")
	listStackPage(t, mux, "serviceName=orders", "same")
	listStackPage(t, mux, "application=orders")
	writeFixture(t, f.db, `UPDATE release_records SET started_at='2026-01-02' WHERE id IN ('same','hidden');
 UPDATE exec_runs SET started_at='2026-01-01' WHERE id='run'`)
	recent := invokeAPI(t, mux, "GET", "deploy/recent-deployments", nil, 200)
	var home api.RecentDeployments
	if err := json.Unmarshal(recent, &home); err != nil || !home.HasDeployments || len(home.Items) != 2 || home.Items[0].Kind != "release" || home.Items[0].ID != "same" || home.Items[0].ServiceName != "billing" || home.Items[1].Kind != "template" {
		t.Fatalf("首页只列本环境已开始的发布与堆栈 %+v %v", home, err)
	}
	for _, q := range []string{"kind=release&serviceName=foo", "application=--", "application=a&serviceName=b", "kind=template&application=foo"} {
		invokeAPI(t, mux, "GET", "deploy/records?"+q, nil, 400)
	}
}
