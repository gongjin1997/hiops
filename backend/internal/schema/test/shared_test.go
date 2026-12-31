package schema_test

import (
	"errors"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/testkit"
)

// 同一个实例只建一次业务表。相同编号、名称和文件路径可以同时用于不同环境。
func TestSharedEnvironmentRowsPostgres(t *testing.T) {
	db := testkit.Platform(t)
	testkit.AddEnvironment(t, db, "left")
	testkit.AddEnvironment(t, db, "right")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	fails := func(code pq.ErrorCode, query string) {
		t.Helper()
		_, err := db.ExecContext(t.Context(), query)
		var pg *pq.Error
		if !errors.As(err, &pg) || pg.Code != code {
			t.Errorf("expected %s, %s: %v", code, query, err)
		}
	}
	for _, env := range []string{"left", "right"} {
		exec("INSERT INTO config_certificates(id,environment_id,name,expires_at) VALUES ($1,$1,'web',now())", env)
		exec("INSERT INTO ops_execution_accounts(id,environment_id,name,username) VALUES ($1,$1,'web','runner')", env)
		exec("INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES ($1,'host','api','10.0.0.1','active')", env)
		exec("INSERT INTO config_labels(environment_id,id,name) VALUES ($1,'red','prod')", env)
		exec("INSERT INTO config_items(environment_id,id,label_id,key,value) VALUES ($1,'1','red','db',$1)", env)
		exec("INSERT INTO delivery_files(environment_id,key,contents,sha256,updated_by) VALUES ($1,'x.sql','a','b','a')", env)
	}
	fails("23503", "INSERT INTO exec_runs(id,environment_id,kind) VALUES ('run','missing','template')")
	exec("INSERT INTO exec_runs(id,environment_id,kind) VALUES ('run','left','template')")
	fails("23503", "INSERT INTO exec_events(environment_id,run_id,event_type) VALUES ('right','run','started')")
	fails("23503", "INSERT INTO exec_target_locks(environment_id,service_name,target_key,run_id) VALUES ('right','api','host','run')")
	exec("INSERT INTO exec_target_locks(environment_id,service_name,target_key,run_id) VALUES ('left','api','host','run')")
	fails("23503", "INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status) VALUES('p','missing','orders','orders','deploy','draft')")
	fails("23503", "INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,product) VALUES('missing','api','host','orders')")
	exec("INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status) VALUES('p','left','orders','orders','deploy','draft')")
	fails("23503", "INSERT INTO delivery_v2_plan_items(id,environment_id,project_id,service_name,target_key,action) VALUES ('i','right','p','api','host','install')")
	fails("23503", "INSERT INTO delivery_v2_events(project_id,environment_id,event_type) VALUES ('p','right','started')")
	fails("23503", "INSERT INTO delivery_v2_step_waivers(id,project_id,environment_id,step_key,reason,actor_id) VALUES ('w','p','right','step','test','actor')")
	fails("23503", "INSERT INTO delivery_acceptance_reports(id,project_id,environment_id,product,scenario,report_digest,snapshot_json) VALUES ('r','p','right','orders','deploy','d','{}')")
	exec("INSERT INTO delivery_v2_events(project_id,environment_id,event_type) VALUES ('p','left','started')")
	fails("23503", "UPDATE delivery_v2_projects SET environment_id='right' WHERE id='p'")
	fails("23502", "INSERT INTO config_labels(id,name) VALUES ('missing','empty')")
	fails("23503", "UPDATE config_certificates SET environment_id='missing' WHERE id='left'")
	fails("23503", "UPDATE ops_execution_accounts SET environment_id='missing' WHERE id='left'")
	fails("23505", "INSERT INTO config_labels(environment_id,id,name) VALUES ('left','other','prod')")
	fails("23503", "INSERT INTO config_labels(environment_id,id,name) VALUES ('missing','red','prod')")
	exec("INSERT INTO config_labels(environment_id,id,name) VALUES ('left','x','west')")
	fails("23503", "UPDATE config_items SET label_id='x' WHERE environment_id='right'")
	exec("DELETE FROM config_items WHERE environment_id='left'")
	exec("DELETE FROM config_labels WHERE environment_id='left'")
	var env, value string
	if err := db.QueryRowContext(t.Context(), "SELECT environment_id,value FROM config_items").Scan(&env, &value); err != nil || env != "right" || value != "right" {
		t.Fatalf("surviving value %q in %q: %v", value, env, err)
	}
}
