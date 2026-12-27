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

func TestInventoryInferenceScopePostgres(t *testing.T) {
	h := historicStack(t)
	ctx, svc, env := t.Context(), h.Server.SiteService(), h.EnvDB()
	change := func(q string) {
		t.Helper()
		if _, err := env.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	bootstrap := func(label string, inserted, skipped int) {
		t.Helper()
		got, err := svc.BootstrapInferredInventory(ctx, h.EnvID, "app", "actor", "actor", "user")
		rows, readErr := site.ListInventoryInstances(ctx, svc.DB, h.EnvID, "app", "")
		if err != nil || got.Inserted != inserted || got.Skipped != skipped || len(rows) != inserted || readErr != nil {
			t.Errorf("%s: got=%+v stored=%d err=%v read=%v want=%d/%d", label, got, len(rows), err, readErr, inserted, skipped)
		}
		for _, r := range rows {
			if r.ServiceName != "orders" || r.VersionID != "v1" || r.Version != "1" || r.LastExecutionID != "stack" || r.SourceStatus != site.LedgerSourceInferred || (r.TargetKey != "node-1" && r.TargetKey != "node-2") {
				t.Errorf("%s: incorrect source for %s", label, r.TargetKey)
			}
		}
		if _, err := h.DB.ExecContext(ctx, "DELETE FROM delivery_live_inventory WHERE env_id=$1", h.EnvID); err != nil {
			t.Fatal(err)
		}
	}
	change("UPDATE delivery_projects SET version='missing'")
	bootstrap("unknown version", 0, 1)
	change("UPDATE delivery_projects SET version='1'; UPDATE deploy_stacks SET family='deleted'")
	bootstrap("removed stack", 0, 1)
	change(`UPDATE deploy_stacks SET family='dp_appmodel_job_t',payload='{"targetHosts":["node-1",7]}'`)
	bootstrap("partially decodable receipt", 0, 1)
	change(`UPDATE deploy_stacks SET payload='{"appId":"other","targetHosts":["node-1"]}'`)
	bootstrap("another application", 0, 1)
	change(`UPDATE deploy_stacks SET payload='{"serviceName":"other","targetHosts":["node-1"]}'`)
	bootstrap("another service", 0, 1)
	change(`UPDATE deploy_stacks SET payload='{"appId":"demo","serviceName":"orders","targetHosts":[" node-2 ","node-1","node-1"," "]}' ;
 INSERT INTO deploy_stacks(family,id,payload) VALUES('another','stack','{"targetHosts":["unrelated"]}')`)
	bootstrap("scoped stack", 2, 0)
	// A large volume of successful logs from an unrelated product must not
	// hide this service's latest receipt.
	change(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,callback_parameter,end_time)
 SELECT 'other-'||n,'history','tpl','elsewhere','tpl','demo','appDeploy','M1',1,'success','{}',now()
 FROM generate_series(1,2100) n`)
	bootstrap("service beyond unrelated history", 2, 0)
	change(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,callback_parameter,end_time)
 VALUES('new','history','tpl',' orders ','tpl','demo','appDeploy','M1',1,'sucess','{"jobId":"stack","releaseId":"other"}',now()+interval '1 minute')`)
	bootstrap("ambiguous latest receipt does not revive older stack", 0, 1)
}

func TestInventoryInferenceBatchPostgres(t *testing.T) {
	h := historicStack(t)
	ctx, svc := t.Context(), h.Server.SiteService()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_version_services(id,version_id,service_name,app) VALUES('svc-2','v1','payments','demo')`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnvDB().ExecContext(ctx, `INSERT INTO deploy_stacks(family,id,payload)
 VALUES('dp_appmodel_job_t','stack-2','{"targetHosts":["node-1","node-3"]}');
 INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,callback_parameter)
 VALUES('other','history','tpl','payments','tpl','demo','appDeploy','M1',1,'success','{"jobId":"stack-2"}')`); err != nil {
		t.Fatal(err)
	}
	verified := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "app", ServiceName: "orders", TargetKey: "node-1", Version: "2", VersionID: "v2", LastExecutionID: "current"}
	if err := svc.RecordExecutionSuccess(ctx, verified); err != nil {
		t.Fatal(err)
	}
	bootstrap := func() (site.BootstrapResult, error) {
		return svc.BootstrapInferredInventory(ctx, h.EnvID, "app", "actor", "actor", "user")
	}
	t.Run("dropped instance", func(t *testing.T) {
		suppressSiteWrite(t, h.DB, "INSERT", "delivery_live_inventory", "NEW.target_key='node-2'")
		got, err := bootstrap()
		rows, readErr := site.ListInventoryInstances(ctx, svc.DB, h.EnvID, "app", "")
		if err == nil || got.Inserted != 0 || readErr != nil || len(rows) != 1 {
			t.Errorf("partial inference got=%+v err=%v rows=%d read=%v", got, err, len(rows), readErr)
		}
	})
	for _, want := range []int{3, 0} {
		got, err := bootstrap()
		if err != nil || got.Inserted != want || got.Skipped != 0 {
			t.Errorf("inference=%+v err=%v want=%d", got, err, want)
		}
	}
	rows, err := site.ListInventoryInstances(ctx, svc.DB, h.EnvID, "app", "")
	if err != nil || len(rows) != 4 {
		t.Fatalf("inventory=%d err=%v", len(rows), err)
	}
	for _, row := range rows {
		switch {
		case row.ServiceName == "payments":
			if row.LastExecutionID != "stack-2" || row.VersionID != "v1" {
				t.Error("wrong payment source")
			}
		case row.TargetKey == "node-1":
			if row.LastExecutionID != "current" || row.VersionID != "v2" || row.SourceStatus != site.LedgerSourceVerified {
				t.Error("inference replaced verified instance")
			}
		case row.LastExecutionID != "stack" || row.VersionID != "v1":
			t.Error("wrong order source")
		}
	}
}
