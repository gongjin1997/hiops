package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	api "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func stackListHandler(platform, env *sql.DB) http.Handler {
	routes := httpx.NewRouteRegistry(nil)
	srv := api.NewService(api.Options{
		ControlDB: platform, Routes: routes,
		ExecutionService: execution.NewService(execution.Options{DB: platform}),
		ProjectAuth: func(_ http.ResponseWriter, r *http.Request, _ string) (httpx.Actor, bool) {
			return httpx.Actor{ID: apiActor}, r.PathValue("environment") == apiEnv
		},
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) { return env, apiApp, nil },
	})
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	return mux
}

func listStackPage(t *testing.T, handler http.Handler, query string, want ...string) api.StackPage {
	t.Helper()
	data := invokeAPI(t, handler, http.MethodGet, "deploy/stacks?"+query, nil, 200)
	var page api.StackPage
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

const (
	stackInput = `'{"templateId":"tpl","templateVersion":"one","templateRevision":"revision"}'`
	groupInput = `'{"runGroupId":"group","runGroupVersion":"v1","members":[{"key":"m1","templateId":"tpl","templateVersion":"one","templateRevision":"revision","templateName":"demo"}]}'`
)

func TestStackStatusBeforePaginationPostgres(t *testing.T) {
	db := testkit.Platform(t)
	env := testkit.AddEnvironment(t, db, apiEnv)
	env.SetMaxOpenConns(1)
	mux := stackListHandler(db, env)
	// 最新 120 次部署均成功，失败列表必须从第 121 行起填满一页。
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,actor,inputs_json)
 SELECT 'r'||n,'lab','template',CASE WHEN n<=5 THEN 'failed' ELSE 'succeeded' END,
 CASE WHEN n=4 THEN 'group' ELSE 'tpl' END,'op',CASE WHEN n=4 THEN `+groupInput+`::jsonb ELSE `+stackInput+`::jsonb END
 FROM generate_series(1,125)n;
 INSERT INTO deploy_stacks(id,app_id,name,service_name,execution_run_id,binding,created_by)
 SELECT 's'||n,'test-app','staging-'||n,CASE WHEN n=3 THEN 'jobs' ELSE 'ORDERS' END,r.id,r.inputs_json,r.actor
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
	writeFixture(t, db, `UPDATE exec_runs SET status='failed' WHERE id='r124'`)
	listStackPage(t, mux, "limit=2&status=failed", "s124", "s5")
	for _, bad := range []string{"status=bogus", "kind=invalid", "limit=0", "limit=bad", "limit=201", "before=-4", "before=bad", "status=failed&status=succeeded", "q=%00", "q=%FF"} {
		invokeAPI(t, mux, http.MethodGet, "deploy/stacks?"+bad, nil, 400)
	}
	writeFixture(t, env, `UPDATE exec_runs SET inputs_json='{"runGroupId":""}' WHERE id='r4'`)
	listStackPage(t, mux, "status=failed&kind=run-group")
	if group := listStackPage(t, mux, "kind=run-group&status=unavailable", "s4"); group.Items[0].CanRetry {
		t.Fatal("empty execution group matched the stack")
	}
}

func TestStackPageRefillsAfterRejectedRowsPostgres(t *testing.T) {
	db := testkit.Platform(t)
	env := testkit.AddEnvironment(t, db, apiEnv)
	mux := stackListHandler(db, env)
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,actor,inputs_json)
 SELECT id,env,'template','failed',source,actor,`+stackInput+` FROM (VALUES
 ('good','lab','tpl','op'),('bad','lab','other','op'),('foreign','other','tpl','op'),('wrong-actor','lab','tpl','other')
 ) x(id,env,source,actor);
 INSERT INTO deploy_stacks(id,app_id,name,execution_run_id,binding,created_by)
 SELECT CASE id WHEN 'good' THEN 'valid' ELSE id END,'test-app','selected',id,inputs_json,'op' FROM exec_runs ORDER BY exec_runs.id;
 INSERT INTO deploy_stacks(id,app_id,name,execution_run_id,binding,created_by)
 SELECT 'rejected'||i,'outside','selected','other-'||i,`+stackInput+`,'op' FROM generate_series(1,205)i`)
	if _, err := env.Exec(`INSERT INTO deploy_stacks(id,app_id,name,execution_run_id,binding,created_by)
 VALUES ('duplicate','another','outside','good',` + stackInput + `,'op')`); err == nil {
		t.Fatal("accepted duplicate execution in another app")
	}
	page := listStackPage(t, mux, "status=failed&q=selected&limit=1", "valid")
	if page.NextCursor != "" || page.Items[0].ExecutionRunID != "good" || page.Items[0].Status != "failed" {
		t.Fatal("unexpected cursor or incomplete live binding")
	}
	if got := listStackPage(t, mux, "q=selected&limit=1", "wrong-actor"); got.NextCursor == "" || got.Items[0].Status != "unavailable" || got.Items[0].CanRetry {
		t.Fatal("mismatched owner must not expose a run")
	}
	writeFixture(t, env, `UPDATE exec_runs SET inputs_json=inputs_json||'{"runGroupId":null}' WHERE id='good'`)
	listStackPage(t, mux, "status=failed&q=selected&limit=1")
	var st api.StackRecord
	raw := invokeAPI(t, mux, "GET", "deploy/stacks/valid", nil, 200)
	if json.Unmarshal(raw, &st) != nil || st.Run != nil || st.Status != "unavailable" {
		t.Fatal("detail must use the same complete binding as the list filter")
	}
}

func TestStackListActionSummaryPostgres(t *testing.T) {
	db := testkit.Platform(t)
	env := testkit.AddEnvironment(t, db, apiEnv)
	env.SetMaxOpenConns(1)
	mux := stackListHandler(db, env)
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,actor,inputs_json)
 SELECT id,'lab','template',st,'tpl','op',`+stackInput+` FROM (VALUES
 ('failed','failed'),('cancelled','cancelled'),('warning','succeeded_with_warnings'),('manual','manual_intervention'),
 ('unresolved','failed'),('active','running'),('empty','failed'),('done','succeeded')) e(id,st);
 INSERT INTO deploy_stacks(id,app_id,name,execution_run_id,binding,created_by,parameters)
 SELECT id,'test-app','stack-'||id,id,inputs_json,'op','{"test":"private-parameter"}' FROM exec_runs;
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,status,input_json)
 SELECT id,id,'step','script',CASE WHEN id IN ('active','unresolved') THEN 'failed' ELSE status END,
 jsonb_build_object('script',repeat('unused-input',4000)) FROM exec_runs WHERE id<>'empty';
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status,attempt_count)
 SELECT id,id,id,'host',CASE WHEN id='manual' THEN 'failed' ELSE status END,1 FROM exec_steps;
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status,output_json)
 SELECT id,id,id,id,1,status,jsonb_build_object('log',repeat('long-receipt',4000)) FROM exec_targets;
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,status) VALUES('other','unresolved','other','script','succeeded');
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status) VALUES('other','unresolved','other','other','unconfirmed')`)
	raw := invokeAPI(t, mux, "GET", "deploy/stacks", nil, 200)
	t.Logf("8 stacks, 7 execution histories: %d bytes", len(raw))
	var page struct {
		Items []struct {
			ID, Status      string
			CanRetry        *bool
			Run, Parameters json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 8 {
		t.Fatal("missing stack rows", err)
	}
	for _, row := range page.Items {
		want := row.ID == "failed" || row.ID == "cancelled" || row.ID == "warning" || row.ID == "manual"
		if row.Run != nil || row.Parameters != nil {
			t.Errorf("%s: list projected execution detail or parameters", row.ID)
		}
		if row.CanRetry == nil || *row.CanRetry != want {
			t.Errorf("%s retry eligibility, want %t", row.ID, want)
		}
	}
	writeFixture(t, db, `UPDATE exec_targets SET status='manual_intervention' WHERE run_id='manual'`)
	var one struct{ Items []struct{ CanRetry bool } }
	data := invokeAPI(t, mux, "GET", "deploy/stacks?status=manual_intervention", nil, 200)
	if json.Unmarshal(data, &one) != nil || len(one.Items) != 1 || one.Items[0].CanRetry {
		t.Fatal("unresolved manual target must prevent retry")
	}
}
