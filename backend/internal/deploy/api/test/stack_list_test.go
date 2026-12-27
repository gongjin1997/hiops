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

func TestStackStatusBeforePaginationPostgres(t *testing.T) {
	db := testkit.Platform(t)
	env := testkit.AddEnvironment(t, db, apiEnv)
	env.SetMaxOpenConns(1)
	mux := stackListHandler(db, env)
	// The newest 120 stored snapshots are all pending, even after execution has finished.
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref,inputs_json)
 SELECT 'r'||n,'lab','template',CASE WHEN n<=5 THEN 'failed' ELSE 'succeeded' END,
 CASE WHEN n=4 THEN 'group' ELSE 'tpl' END,
 CASE WHEN n=4 THEN '{"runGroupId":"group"}'::jsonb ELSE '{"templateId":"tpl"}'::jsonb END
 FROM generate_series(1,125) n;
 INSERT INTO deploy_stacks(family,id,payload)
 SELECT 'dp_stack_v1','s'||n,jsonb_build_object(
 'name','staging-'||n,'serviceName',CASE WHEN n=3 THEN 'jobs' ELSE 'ORDERS' END,
 'executionRunId','r'||n,'status','pending','appId','test-app',
 CASE WHEN n=4 THEN 'runGroupId' ELSE 'templateId' END, CASE WHEN n=4 THEN 'group' ELSE 'tpl' END)
 FROM generate_series(1,125) n ORDER BY n;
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
			if st.Status != "failed" || st.Run == nil || st.Run.ID != "r"+n || st.Run.Status != st.Status || len(st.Run.Steps) != 1 {
				t.Fatalf("stack %s lost its current run", st.ID)
			}
			step := st.Run.Steps[0]
			if step.ID != "st"+n || len(step.Targets) != 1 || step.Targets[0].ID != "t"+n || len(step.Targets[0].Attempts) != 2 {
				t.Fatalf("wrong details for %s", st.ID)
			}
			for i, a := range step.Targets[0].Attempts {
				if a.RunID != st.Run.ID || a.TargetID != "t"+n || a.AttemptNo != i+1 || a.ID != "a"+n+"-"+strconv.Itoa(i+1) {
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
	if group := listStackPage(t, mux, "kind=run-group", "s4"); group.Items[0].Run != nil {
		t.Fatal("empty execution group matched the stack")
	}
}

func TestStackPageRefillsAfterRejectedRowsPostgres(t *testing.T) {
	db := testkit.Platform(t)
	env := testkit.AddEnvironment(t, db, apiEnv)
	mux := stackListHandler(db, env)
	writeFixture(t, env, `INSERT INTO exec_runs(id,environment_id,kind,status,source_ref)
 VALUES ('good','lab','template','failed','tpl'),('bad','lab','template','failed','other'),
 ('foreign','other','template','failed','tpl'),('shared','lab','template','failed','tpl');
 INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_stack_v1','valid','{"templateId":"tpl","name":"selected","executionRunId":"good","status":"pending"}'),
 ('dp_stack_v1','foreign','{"templateId":"tpl","name":"selected","executionRunId":"foreign","status":"pending"}'),
 ('dp_stack_v1','bad','{"templateId":"tpl","name":"selected","executionRunId":"bad","status":"pending"}'),
 ('dp_stack_v1','duplicate','{"templateId":"tpl","name":"selected","executionRunId":"shared","status":"pending"}'),
 ('dp_stack_v1','outside-filter','{"templateId":"tpl","name":"outside","executionRunId":"shared","status":"pending"}');
 INSERT INTO deploy_stacks(family,id,payload)
 SELECT 'dp_stack_v1','rejected'||i,'{"appId":"outside","name":"selected","status":"failed"}'
 FROM generate_series(1,205)i`)
	page := listStackPage(t, mux, "status=failed&q=selected&limit=1", "valid")
	if page.NextCursor != "" || page.Items[0].Run == nil || page.Items[0].Run.ID != "good" {
		t.Fatal("unexpected cursor or incomplete live binding")
	}
	if got := listStackPage(t, mux, "q=selected&limit=1", "duplicate"); got.NextCursor == "" || got.Items[0].Run != nil {
		t.Fatal("shared run not screened across search scopes")
	}
}
