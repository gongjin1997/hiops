package observe_test

import (
	"net/http"
	"testing"
	"time"

	"hiops/internal/deploy/flow"
	"hiops/internal/deploy/release"
	"hiops/internal/testkit/sampleproduct"
)

func TestReleaseReceiptAcrossViewsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, _ := u01CreateEnv(t, h, "receipt-status")
	base := "/api/v1/environments/" + env
	const id = "release-order"
	detailURL := base + "/releases/" + id
	u01SeedRelease(t, h.DB, env, id, "running", "", time.Now().UTC())
	u01Exec(t, h.DB, "UPDATE release_records SET started_at=created_at WHERE id=$1", id)
	u01Exec(t, h.DB, "INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('review-node',$1,'node-1','192.0.2.123','synthetic')", env)
	u01Exec(t, h.DB, "INSERT INTO release_tasks(id,release_id,node_id,node_name,status,attempt,result_uncertain,lease_until) VALUES ('test-task',$1,'review-node','node-1','running',1,false,now()+interval '10 minutes')", id)
	check := func(path, want string) {
		t.Helper()
		var page struct{ Items []struct{ ID, Status string } }
		h.API(http.MethodGet, base+path, nil, 200, &page)
		got := ""
		for _, r := range page.Items {
			if r.ID == id {
				got = r.Status
			}
		}
		if got != want {
			t.Errorf("%s: got %q, expected %q", path, got, want)
		}
	}
	for _, step := range []struct {
		raw       string
		uncertain bool
		want      string
	}{
		{"running", false, "running"},
		{"running", true, "unconfirmed"},
		{"queued", true, "unconfirmed"},
		{"failed", true, "failed"},
		{"succeeded", false, "succeeded"},
	} {
		u01Exec(t, h.DB, `UPDATE release_records SET status=$1 WHERE id=$2`, step.raw, id)
		u01Exec(t, h.DB, `UPDATE release_tasks SET status=$1,result_uncertain=$2 WHERE release_id=$3`, step.raw, step.uncertain, id)
		for _, path := range []string{"/deploy/records", "/executions"} {
			check(path, step.want)
			check(path+"?status="+step.want, step.want)
			other := "unconfirmed"
			if other == step.want {
				other = "running"
			}
			check(path+"?status="+other, "")
		}
		check("/deploy/recent-deployments", step.want)
		var detail release.ReleaseRecord
		h.API(http.MethodGet, detailURL, nil, 200, &detail)
		if detail.Status != step.want || len(detail.Nodes) != 1 || detail.Nodes[0].Status != step.raw || detail.Nodes[0].ResultUncertain != step.uncertain {
			t.Fatalf("incorrect presentation for %+v: %s", step, detail.Status)
		}
		if step.want == "unconfirmed" {
			for _, action := range []string{"retry", "rollback"} {
				h.API(http.MethodPost, detailURL+"/"+action, map[string]string{}, 409, nil)
			}
		}
	}
	// In a workflow the child only appears once, under its owning run.
	u01Exec(t, h.DB, `INSERT INTO flow_templates(environment_id,id,name,revision) VALUES($1,'tpl','once',1)`, env)
	u01Exec(t, h.DB, `INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES($1,'tpl',1,'{"name":"once","steps":[{"key":"app","kind":"deploy"}]}')`, env)
	u01Exec(t, h.DB, `INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint)
 VALUES($1,'wf','tpl',1,'initial-admin','running','wf','f')`, env)
	u01Exec(t, h.DB, `UPDATE release_records SET status='running',flow_run_id='wf' WHERE id=$1`, id)
	u01Exec(t, h.DB, `UPDATE release_tasks SET status='running',result_uncertain=true WHERE release_id=$1`, id)
	u01Exec(t, h.DB, `INSERT INTO flow_steps(environment_id,run_id,key,kind,state,release_id)
 VALUES($1,'wf','app','deploy','running',$2)`, env, id)
	check("/executions", "")
	check("/deploy/records", "unconfirmed")
	var run flow.WorkflowRunDetail
	h.API(http.MethodGet, base+"/workflows/runs/wf", nil, 200, &run)
	if run.Run.State != "running" || len(run.Steps) != 1 || run.Steps[0].State != "unconfirmed" {
		t.Fatalf("wrong workflow step %+v", run.Steps)
	}
	var state string
	if err := h.DB.QueryRow(`SELECT state FROM flow_steps WHERE environment_id=$1 AND run_id='wf'`, env).Scan(&state); err != nil || state != "running" {
		t.Fatal("query changed execution state", err, state)
	}
}
