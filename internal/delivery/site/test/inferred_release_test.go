package site_test

import (
	"net/http"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

// A run of the old engineering module that installed through a release names
// only that release. Its host enters the inventory when the release is what
// the node runs now, not because the run says so.
func TestInferredHostNeedsTheInstalledReleasePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	host := h.Agents[0].Name
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_product_versions(id,product,version,format_version,scope,env_id,manifest_sha256) VALUES('old-version','prior-product','1',1,'env_local',$1,repeat('a',64))`, h.EnvID)
	exec(`INSERT INTO delivery_version_services(id,version_id,service_name,app) VALUES('old-service','old-version','orders','demo')`)
	exec(`INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,requested_by,status,idempotency_key)
 SELECT 'rel',project_id,'orders','demo',environment,'a','orders','1','orders',repeat('b',64),1,'c','x',repeat('c',64),'initial-admin','succeeded','delivery:run:run-log' FROM node_agents WHERE name=$1`, host)
	exec(`INSERT INTO release_tasks(id,release_id,node_id,node_name,status,attempt) SELECT 'task','rel',id,name,'succeeded',1 FROM node_agents WHERE name=$1`, host)
	exec(`INSERT INTO release_installations(node_id,application,environment,release_id,task_id,queue_seq) SELECT n.id,'demo',n.environment,'rel','task',t.queue_seq FROM node_agents n JOIN release_tasks t ON t.node_id=n.id`)
	exec(`INSERT INTO release_receipts(task_id,attempt,receipt_hash) VALUES('task',1,'receipt')`)
	env := h.EnvDB()
	for _, query := range []string{
		`INSERT INTO delivery_projects(id,name,version) VALUES('old-project','旧工程','1')`,
		`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,callback_parameter)
 VALUES('run-log','old-project','tpl','orders','tpl','demo','appDeploy','M1',1,'success','{"releaseId":"rel"}')`,
		`INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor,state) VALUES('run','old-project','key','deploy','M1','initial-admin','success')`,
		`INSERT INTO delivery_engineering_items(run_id,service,position,state,inputs,receipt) VALUES('run','run-log',1,'success','{}','{"releaseId":"rel"}')`,
	} {
		if _, err := env.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	infer := func(inserted, skipped int, when string) {
		t.Helper()
		var got site.BootstrapResult
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/inventory/bootstrap-inferred", map[string]any{"product": "prior-product"}, http.StatusOK, &got)
		if got.Inserted != inserted || got.Skipped != skipped {
			t.Fatalf("%s: %+v, want %d/%d", when, got, inserted, skipped)
		}
	}
	for _, c := range []struct{ when, breakIt, repair string }{
		{"another application", `UPDATE delivery_version_services SET app='other' WHERE id='old-service'`, `UPDATE delivery_version_services SET app='demo' WHERE id='old-service'`},
		{"installed again since", `UPDATE release_installations SET queue_seq=queue_seq+1`, `UPDATE release_installations SET queue_seq=queue_seq-1`},
		{"uncertain result", `UPDATE release_tasks SET result_uncertain=true WHERE id='task'`, `UPDATE release_tasks SET result_uncertain=false WHERE id='task'`},
		{"no receipt for the attempt", `UPDATE release_tasks SET attempt=2 WHERE id='task'`, `UPDATE release_tasks SET attempt=1 WHERE id='task'`},
		{"a release of another run", `UPDATE release_records SET idempotency_key='delivery:other:run-log' WHERE id='rel'`, `UPDATE release_records SET idempotency_key='delivery:run:run-log' WHERE id='rel'`},
	} {
		exec(c.breakIt)
		infer(0, 1, c.when)
		exec(c.repair)
	}
	infer(1, 0, "current installation")
	var target, execution string
	if err := h.DB.QueryRowContext(t.Context(), `SELECT target_key,last_execution_id FROM delivery_live_inventory WHERE env_id=$1 AND service_name='orders'`, h.EnvID).Scan(&target, &execution); err != nil || target != host || execution != "rel" {
		t.Fatal(target, execution, err)
	}
	infer(0, 0, "already there")
}
