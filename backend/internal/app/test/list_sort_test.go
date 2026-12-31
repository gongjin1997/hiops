package app_test

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"
)

// 页面上能点表头排序的列表：两个方向都要对，没有值的在最后，不认识的字段要拒绝。
func TestListSortPostgres(t *testing.T) {
	s, h, admin, _ := enrollmentFixture(t)
	db := mainEnvDB(t, s)
	exec := func(db *sql.DB, stmt string) {
		t.Helper()
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	exec(db, `INSERT INTO exec_runs(id,environment_id,kind,parent_run_id,name,status,created_at,started_at,finished_at) VALUES
 ('short','main','operation','','乙','succeeded','2026-12-01T10:00:00Z','2026-12-01T10:00:00Z','2026-12-01T10:00:05Z'),
 ('long','main','operation','','甲','failed','2026-12-01T09:00:00Z','2026-12-01T09:00:00Z','2026-12-01T09:30:00Z'),
 ('stuck','main','operation','','丙','running','2026-12-01T08:00:00Z','2026-12-01T08:00:00Z',NULL),
 ('queued','main','operation','','丁','pending','2026-12-01T07:00:00Z',NULL,NULL)`)
	exec(db, `INSERT INTO config_items(id,key,updated_at) VALUES ('a','alpha','2026-12-01T10:00:00Z'),('b','beta','2026-12-02T10:00:00Z')`)
	exec(db, `INSERT INTO cmdb_processes(id,name,port,updated_at) VALUES ('web','web',443,'2026-12-01T10:00:00Z'),('app','app',8080,'2026-12-02T10:00:00Z'),('job','job',0,'2026-12-03T10:00:00Z')`)
	exec(db, `INSERT INTO ops_execution_accounts(id,environment_id,name,username,created_at,updated_at) VALUES
 ('one','main','one','root','2026-12-01T10:00:00Z','2026-12-05T10:00:00Z'),('two','main','two','app','2026-12-02T10:00:00Z','2026-12-02T10:00:00Z')`)
	exec(db, `INSERT INTO deploy_templates(id,current_version) VALUES ('t1','1'),('t2','1');
 INSERT INTO deploy_template_versions(template_id,revision,version,name,parameters,steps,created_at,updated_at) VALUES
 ('t1','r','1','a','[]','[]',now(),'2026-12-05T10:00:00Z'),('t2','r','1','b','[]','[]',now(),'2026-12-02T10:00:00Z')`)
	exec(db, `INSERT INTO deploy_components(id,name,code,steps,updated_at) VALUES ('c1','a','a','[]','2026-12-05T10:00:00Z'),('c2','b','b','[]','2026-12-02T10:00:00Z')`)
	exec(db, `WITH g AS (INSERT INTO deploy_run_groups(id,name,current_version,revision) VALUES ('g1','a','1','r'),('g2','b','1','r'))
 INSERT INTO deploy_run_group_versions(group_id,version,members,updated_at) VALUES ('g1','1','[]','2026-12-05T10:00:00Z'),('g2','1','[]','2026-12-02T10:00:00Z')`)
	exec(s.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,selected_services,force_reinstall_services,created_at) VALUES
 ('p1','main','b','erp','deploy','draft','{}','{}','2026-12-01T10:00:00Z'),('p2','main','a','erp','deploy','draft','{}','{}','2026-12-02T10:00:00Z')`)
	exec(s.DB, `INSERT INTO flow_templates(environment_id,id,name,revision) VALUES('main','f','f',1);
 INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES('main','f',1,'{"steps":[]}');
 INSERT INTO flow_schedules(environment_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,timezone,local_start,missed_policy,state,next_run_at,fingerprint,created_at) VALUES
 ('main','late','a','initial-admin','f',1,'{}','{}','daily','UTC','10:00','skip','active','2026-12-09T10:00:00Z','x','2026-12-03T10:00:00Z'),
 ('main','soon','b','initial-admin','f',1,'{}','{}','daily','UTC','10:00','skip','active','2026-12-08T10:00:00Z','y','2026-12-02T10:00:00Z'),
 ('main','over','c','initial-admin','f',1,'{}','{}','once','UTC','10:00','skip','completed',NULL,'z','2026-12-01T10:00:00Z')`)

	const env = "/api/v1/environments/main/"
	for path, orders := range map[string]map[string]string{
		"executions?limit=2": {
			"":           "short long stuck queued",
			"-duration":  "stuck long short queued",
			"duration":   "short long stuck queued",
			"startedAt":  "queued stuck long short",
			"-startedAt": "short long stuck queued",
			"name":       "queued stuck short long",
		},
		"config-center/items?pageSize=1": {"": "a b", "-key": "b a", "updatedAt": "a b", "-updatedAt": "b a"},
		"cmdb/processes?pageSize=2":      {"": "app job web", "-name": "web job app", "port": "web app job", "-port": "app web job", "-updatedAt": "job app web"},
		"ops/accounts?pageSize=1":        {"": "two one", "name": "one two", "username": "two one", "-updatedAt": "one two"},
		"deploy/templates?pageSize=1":    {"": "t2 t1", "name": "t1 t2", "-updatedAt": "t1 t2", "updatedAt": "t2 t1"},
		"deploy/components?pageSize=1":   {"": "c2 c1", "name": "c1 c2", "-updatedAt": "c1 c2"},
		"deploy/run-groups?pageSize=1":   {"": "g2 g1", "name": "g1 g2", "-updatedAt": "g1 g2"},
		"delivery/projects?pageSize=1":   {"": "p2 p1", "name": "p2 p1", "-name": "p1 p2", "createdAt": "p1 p2"},
		"schedules?pageSize=2":           {"": "late soon over", "nextRunAt": "soon late over", "-nextRunAt": "late soon over", "-name": "over soon late"},
	} {
		for order, want := range orders {
			url, ids := env+path, []string{}
			if order != "" {
				url += "&sort=" + order
			}
			for page, step := 1, 0; ; page++ {
				var got struct {
					Items []struct{ ID string }
					Total int
				}
				at := "&page=" + strconv.Itoa(page)
				if strings.HasPrefix(path, "executions") {
					at = "&offset=" + strconv.Itoa(step)
				}
				identityRequest(t, h, "GET", url+at, nil, admin, 200, &got)
				for _, it := range got.Items {
					ids = append(ids, it.ID)
				}
				step += len(got.Items)
				if len(got.Items) == 0 || step >= got.Total {
					break
				}
			}
			if strings.Join(ids, " ") != want {
				t.Errorf("%s sort=%s: got %v want %s", path, order, ids, want)
			}
		}
		for _, bad := range []string{"id", "-", "name;", "created_at"} {
			identityRequest(t, h, "GET", env+path+"&sort="+strings.ReplaceAll(bad, ";", "%3B"), nil, admin, 400, nil)
		}
	}
}
