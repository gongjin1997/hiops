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
	env := u01CreateEnv(t, h, "receipt-status")
	base := "/api/v1/environments/" + env
	const id = "release-order"
	detailURL := base + "/releases/" + id
	u01SeedRelease(t, h.DB, env, id, "running", "", time.Now().UTC())
	u01Exec(t, h.DB, "UPDATE release_records SET started_at=created_at WHERE id=$1", id)
	u01Exec(t, h.DB, "INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('review-node',$1,'node-1','192.0.2.123','synthetic')", env)
	u01Exec(t, h.DB, "INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,attempt,result_uncertain,lease_until) VALUES ($2,'test-task',$1,'review-node','node-1','running',1,false,now()+interval '10 minutes')", id, env)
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

// 同一发布既有可重试节点又有可回滚节点。候选随实际安装更新，历史结果不变。
func TestReleaseOptionsAcrossViewsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db, env := h.DB, h.EnvID
	base := "/api/v1/environments/" + env
	for _, id := range []string{"prior", "part", "newer"} {
		state := map[string]string{"prior": "succeeded", "part": "failed", "newer": "queued"}[id]
		u01SeedRelease(t, db, env, id, state, "", time.Now().UTC())
	}
	u01Exec(t, db, `INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 SELECT n,$1,n,'192.0.2.100','hash' FROM unnest(ARRAY['success','failed','first']) n`, env)
	u01Exec(t, db, `INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status)
 VALUES ($1,'old','prior','success','app1','succeeded')`, env)
	u01Exec(t, db, `INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,previous_release_id)
 VALUES ($1,'installed','part','success','app1','succeeded','prior'),($1,'failure','part','failed','app2','failed',NULL),($1,'first','part','first','app3','succeeded',NULL)`, env)
	u01Exec(t, db, `INSERT INTO release_installations(node_id,application,task_id,queue_seq)
 SELECT node_id,'u01-app',id,queue_seq FROM release_tasks WHERE release_id='part' AND status='succeeded'`)
	type option struct {
		ID                    string
		NodeCount             int
		CanRetry, CanRollback bool
	}
	check := func(retry, rollback bool, why string) {
		t.Helper()
		var page struct{ Items []option }
		h.API(http.MethodGet, base+"/deploy/records?kind=release&q=part", nil, 200, &page)
		var detail struct {
			option
			Nodes []struct{ NodeID, Status, ReleaseBlockedReason, RollbackReleaseID, RollbackVersion string }
		}
		h.API(http.MethodGet, base+"/releases/part", nil, 200, &detail)
		want := option{ID: "part", NodeCount: 3, CanRetry: retry, CanRollback: rollback}
		if len(page.Items) != 1 || page.Items[0] != want || detail.option != want {
			t.Errorf("want %+v, page %+v detail %+v", want, page, detail.option)
		}
		for _, n := range detail.Nodes {
			switch n.NodeID {
			case "success":
				if n.Status != "succeeded" || n.ReleaseBlockedReason != why || rollback && (n.RollbackReleaseID != "prior" || n.RollbackVersion != "1.0.0") {
					t.Errorf("wrong rollback: %+v", n)
				}
			case "first":
				if n.ReleaseBlockedReason != "缺少可回滚的上一版本" {
					t.Errorf("first install: %+v", n)
				}
			case "failed":
				if n.Status != "failed" || (n.ReleaseBlockedReason == "") != retry {
					t.Errorf("wrong retry: %+v", n)
				}
			}
		}
	}
	check(true, true, "")
	u01Exec(t, db, `UPDATE node_agents SET disabled_at=now() WHERE id='failed'`)
	check(false, true, "")
	u01Exec(t, db, `UPDATE release_installations SET queue_seq=queue_seq+10 WHERE node_id='success'`)
	check(false, false, "无法确认这是节点当前安装的版本")
	u01Exec(t, db, `UPDATE release_installations SET queue_seq=queue_seq-10 WHERE node_id='success'`)
	u01Exec(t, db, `UPDATE release_tasks SET result_uncertain=true WHERE id='old'`)
	check(false, false, "缺少可回滚的上一版本")
	u01Exec(t, db, `UPDATE release_tasks SET result_uncertain=false WHERE id='old'`)
	u01Exec(t, db, `UPDATE node_agents SET disabled_at=NULL WHERE id='failed'`)
	u01Exec(t, db, `INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status)
 VALUES ($1,'recent','newer','success','app1','queued'),($1,'other','newer','failed','app2','failed')`, env)
	check(true, false, "节点已有更新的同应用发布")
	u01Exec(t, db, `UPDATE release_tasks SET result_uncertain=true WHERE id='other'`)
	check(false, false, "节点已有更新的同应用发布")
	u01Exec(t, db, `UPDATE release_tasks SET status='succeeded' WHERE id='recent'`)
	check(false, false, "无法确认这是节点当前安装的版本")
}
