package app_test

import (
	"database/sql"
	"os"
	"testing"

	"hiops/internal/app"
	"hiops/internal/store"
)

// databaseBefore 建一个停在 version 之前那个版本的库：控制库加默认环境自己的库。
func databaseBefore(t *testing.T, version int) (db *sql.DB, envSchema string) {
	t.Helper()
	db = environmentTestDB(t)
	var plan []store.Migration
	for _, m := range app.SchemaMigrations() {
		if m.Version < version {
			plan = append(plan, m)
		}
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var base string
	if err := tx.QueryRow("SELECT current_schema()").Scan(&base); err != nil {
		t.Fatal(err)
	}
	envSchema = store.EnvSchemaPrefix + store.TokenDigest(base + "\x00main")[:32]
	if err := store.ApplyMigrations(t.Context(), tx, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO env_environments(id,name) VALUES('main','默认环境');
 INSERT INTO env_targets(project_id,slug,name,protected) VALUES('main','site','现场',false);
 INSERT INTO iam_users(id,username,name,password_hash,is_admin,account_status) VALUES('initial-admin','admin','平台管理员','x',true,'active')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO env_storages(environment_id,namespace,schema_version) VALUES('main',$1,$2)`, envSchema, version-1); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`CREATE SCHEMA ` + envSchema); err != nil {
		t.Fatal(err)
	}
	if err := store.WithEnvironmentTables(t.Context(), tx, envSchema, func() error {
		for _, m := range plan {
			if m.PerEnvironment {
				if _, err := tx.Exec(m.DDL); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db, envSchema
}

func upgradeDatabase(t *testing.T, db *sql.DB) *app.Server {
	t.Helper()
	s, err := app.New(t.Context(), db, app.Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	return s
}

func queryText(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	var got sql.NullString
	if err := db.QueryRow(query).Scan(&got); err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
	return got.String
}

// 迁移 201：不同地方存着的同一项权限都去掉；只有这一项的令牌保持原样，清空会变成不限范围。
func TestDropSaltSharedRowsPostgres(t *testing.T) {
	db, _ := databaseBefore(t, 201)
	if _, err := db.Exec(`INSERT INTO iam_tokens(id,name,owner_type,owner_id,token_prefix,token_hash,scope_permissions,expires_at) VALUES
 ('t-both','both','user','u','p','h1','["ops.job:run","node.salt:write"]',now()),('t-only','only','user','u','p','h2','["node.salt:write"]',now());
 INSERT INTO upgrade_leftovers(migration,source,item_key,reason,payload,category) VALUES
 (1,'old','file','x','{}','salt_file_move_required'),(1,'old','rule','x','{}','invalid_api_call_rule')`); err != nil {
		t.Fatal(err)
	}
	upgradeDatabase(t, db)
	got := queryText(t, db, `SELECT concat_ws(' ',(SELECT string_agg(scope_permissions::text,' ' ORDER BY id) FROM iam_tokens),
 (SELECT string_agg(category,',') FROM upgrade_leftovers WHERE source='old'))`)
	if want := `["ops.job:run"] ["node.salt:write"] invalid_api_call_rule`; got != want {
		t.Fatalf("rows after migration 201: got %s, want %s", got, want)
	}
}

// 迁移 202、203：没有程序在用的表连数据一起删掉；还有用的内容先搬走，在用的记录一条不少。
func TestDropUnusedTablesPostgres(t *testing.T) {
	db, env := databaseBefore(t, 202)
	if _, err := db.Exec(`
 INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES
  ('n-old','main','old-host','site','192.0.2.1',''),('n-live','main','live-host','site','192.0.2.2','');
 INSERT INTO cmdb_inventory_models(project_id,id,name,fields) VALUES('main','m','主机','[]');
 INSERT INTO cmdb_inventory_groups(project_id,id,tree,name) VALUES('main','b','business','业务'),('main','r','resource','资源');
 INSERT INTO cmdb_inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs,retired_at) VALUES
  ('main','a-old','m','old-host','k1','site','b','r','n-old','{}','2026-01-02T00:00:00Z'),('main','a-live','m','live-host','k2','site','b','r','n-live','{}',NULL);
 INSERT INTO flow_templates(project_id,id,name,revision) VALUES('main','tpl','旧编排',1);
 INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('main','tpl',1,'{"name":"旧编排","steps":[]}');
 INSERT INTO flow_runs(project_id,id,template,revision,owner_id,state,intent_key,fingerprint) VALUES('main','run','tpl',1,'initial-admin','running','k','f');
 INSERT INTO flow_steps(project_id,run_id,key,kind,state) VALUES('main','run','change','change','waiting'),('main','run','later','notify','pending'),('main','run','done','change','succeeded');
 INSERT INTO iam_tokens(id,name,owner_type,owner_id,token_prefix,token_hash,expires_at) VALUES('t-user','u','user','u','p','h1',now()),('t-sa','s','service_account','s','p','h2',now());
 INSERT INTO delivery_live_inventory(env_id,service_name,target_key,source_status) VALUES('main','guess','h1','inferred'),('main','real','h1','verified')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SET search_path TO ` + env + `,public;
 INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,storage_kind,storage_location,source) VALUES
  ('rel','main','main','release','app','1','app.sql','inline','inline://rel','Release'),('kit','main','main','kitting','kit','1','a.sql','object_store','kit/a.sql','Kitting'),
  ('up','main','main','manual_upload','up','1','up.bin','object_store','manual/up.bin','Upload'),('tpl','main','main','template_attachment','tpl','1','t.sh','object_store','tpl/t.sh','Template');
 INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id) VALUES('main','/manual/up.bin','x','h','u'),('main','/kit/a.sql','x','h','u');
 INSERT INTO deploy_stacks(family,id,payload) VALUES('dp_stack_v1','new','{"id":"new"}'),('dp_appmodel_job_t','old','{"jobId":"old"}');
 INSERT INTO deploy_run_groups(family,id,payload) VALUES('dp_appgroup_t','new','{"id":"new"}'),('dp_appmodelgroup_t','old','{"id":"old"}');
 INSERT INTO deploy_stack_entries(id,payload) VALUES('old','{"stackId":"old"}');
 RESET search_path`); err != nil {
		t.Fatal(err)
	}

	envDB := mainEnvDB(t, upgradeDatabase(t, db))
	for query, want := range map[string]string{
		`SELECT string_agg(id||':'||(retired_at IS NOT NULL),' ' ORDER BY id) FROM node_agents`: "n-live:false n-old:true",
		`SELECT string_agg(concat_ws(':',key,state,reason),' ' ORDER BY key) FROM flow_steps`:   "change:failed:变更单已经下线 done:succeeded: later:pending:",
		`SELECT string_agg(id,' ') FROM iam_tokens`:                                             "t-user",
		`SELECT string_agg(service_name,' ') FROM delivery_live_inventory`:                      "real",
		`SELECT string_agg(relname,' ' ORDER BY relname) FROM pg_class WHERE relkind='r' AND relname ~ '^(cmdb_inventory_|release_change_|approval_(polic|notif|risk|webhook)|iam_(role|bind|group|polic|service))'`: "",
	} {
		if got := queryText(t, db, query); got != want {
			t.Errorf("%s\ngot  %q\nwant %q", query, got, want)
		}
	}
	for query, want := range map[string]string{
		`SELECT string_agg(id,' ' ORDER BY id) FROM software_artifacts`:      "kit rel",
		`SELECT string_agg(pathname,' ') FROM software_transfer_files`:       "/kit/a.sql",
		`SELECT string_agg(id,' ') FROM deploy_stacks`:                       "new",
		`SELECT string_agg(id,' ') FROM deploy_run_groups`:                   "new",
		`SELECT coalesce(to_regclass('deploy_stack_entries')::text,'')`:      "",
		`SELECT coalesce(to_regclass('delivery_engineering_runs')::text,'')`: "",
	} {
		if got := queryText(t, envDB, query); got != want {
			t.Errorf("%s\ngot  %q\nwant %q", query, got, want)
		}
	}
}
