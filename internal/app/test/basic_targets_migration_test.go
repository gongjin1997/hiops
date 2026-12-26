package app_test

import (
	"os"
	"testing"

	"hiops/internal/app"
	"hiops/internal/iam/password"
	"hiops/internal/store"
)

func TestBasicTargetMigrationPreservesNativeRowsPostgres(t *testing.T) {
	db := environmentTestDB(t)
	var upTo93 []store.Migration
	for _, m := range app.SchemaMigrations() {
		if m.Version <= 93 {
			upTo93 = append(upTo93, m)
		}
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(t.Context(), tx, upTo93); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	adminHash, err := password.Hash(testEnvironmentPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO users(id,username,name,password_hash,is_admin,account_status)
 VALUES('initial-admin','admin','平台管理员',$1,true,'active') ON CONFLICT DO NOTHING`, adminHash); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
 INSERT INTO projects(id,name) VALUES('main','默认环境') ON CONFLICT DO NOTHING;
 INSERT INTO memberships(project_id,user_id,role) VALUES('main','initial-admin','admin') ON CONFLICT DO NOTHING;
 DELETE FROM sys_data_dictionary_t WHERE dic_parent_code='filePermission' AND dic_code IN ('0600','0644','0640');
 INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_parent_code,dic_order_num,created_by,last_updated_by)
 VALUES('0640','existing-mode-label','filePermission',65,'initial-admin','initial-admin');
 INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date)
 VALUES('historical-file','历史文件','main','file','running','{}',300,0,'0','initial-admin','initial-admin',clock_timestamp(),clock_timestamp());
 INSERT INTO ` + store.BootstrapTablePrefix + `basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES('historical-file','sendfile','{}','initial-admin','v93',clock_timestamp()+interval '10 minutes');
 INSERT INTO ops_task_t(id,job_oid,task_type,status) VALUES('historical-task','historical-file','file','running');
 INSERT INTO ` + store.BootstrapTablePrefix + `basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,lease_hash,receipt)
 VALUES('historical-target','historical-file','historical-task','known-node','known-host','192.0.2.190','staging','known-hash',1,'running','old-lease','{"message":"keep"}');
 INSERT INTO ` + store.BootstrapTablePrefix + `master_configs(endpoint,address,username,secret,properties,creator,updater)
 VALUES('https://salt.invalid','192.0.2.70','saltuser','old','{}','initial-admin','initial-admin');
 INSERT INTO ` + store.BootstrapTablePrefix + `salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 SELECT 'main','old-asset','old-host','192.0.2.71',id,'old-minion','initial-admin' FROM ` + store.BootstrapTablePrefix + `master_configs;`)
	if err != nil {
		t.Fatal(err)
	}
	upgraded, err := app.New(t.Context(), db, app.Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	defer closeProjectionScopes(upgraded)
	envDB := mainEnvDB(t, upgraded)
	var preserved bool
	err = envDB.QueryRow(`SELECT EXISTS(SELECT 1 FROM ops_basic_targets WHERE id='historical-target'
 AND node_id='known-node' AND credential_hash='known-hash' AND lease_hash='old-lease'
 AND receipt='{"message":"keep"}' AND status='running')`).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("the upgrade changed native identity or in-flight receipt: %t %v", preserved, err)
	}
	// 迁移 200：Salt 的表连同里面的主控和绑定一起删掉，只给 Salt 用的列和字典行也不留。
	var leftovers string
	err = envDB.QueryRow(`SELECT concat_ws(',',
 (SELECT string_agg(c.relname,',') FROM pg_class c WHERE c.relnamespace=current_schema()::regnamespace AND c.relname LIKE '%salt%'),
 (SELECT string_agg(a.attrelid::regclass||'.'||a.attname,',') FROM pg_attribute a JOIN pg_class c ON c.oid=a.attrelid
  WHERE c.relnamespace=current_schema()::regnamespace AND NOT a.attisdropped
  AND (a.attname LIKE '%salt%' OR c.relname='ops_basic_targets' AND a.attname='transport')),
 (SELECT string_agg(code,',') FROM config_dictionaries WHERE config_dictionaries::text ILIKE '%salt%' OR ext_value4='0103'))`).Scan(&leftovers)
	if err != nil || leftovers != "" {
		t.Fatalf("Salt leftovers after the upgrade: %q %v", leftovers, err)
	}
	var modes bool
	err = envDB.QueryRow(`SELECT count(*)=3 AND bool_and(CASE code
 WHEN '0640' THEN name='existing-mode-label' AND order_num=65
 WHEN '0600' THEN name='-rw-------' WHEN '0644' THEN name='-rw-r--r--' END)
 FROM config_dictionaries WHERE namespace='platform' AND parent_code='filePermission' AND code IN ('0600','0640','0644')`).Scan(&modes)
	if err != nil || !modes {
		t.Fatalf("default plain file modes or site override missing after upgrade: %t %v", modes, err)
	}
}

// 迁移 201：不同地方存着的同一项权限都去掉；只有这一项的令牌保持原样，清空会变成不限范围。
func TestDropSaltSharedRowsPostgres(t *testing.T) {
	db := environmentTestDB(t)
	var all []store.Migration
	for _, m := range app.SchemaMigrations() {
		if m.Version < 201 {
			all = append(all, m)
		}
	}
	apply := func(plan []store.Migration) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := store.ApplyMigrations(t.Context(), tx, plan); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	apply(all)
	if _, err := db.Exec(`INSERT INTO iam_roles(id,code,name,scope_type,builtin,description) VALUES('r-ops','ops-custom','运维','environment',false,'');
 INSERT INTO iam_role_permissions(role_id,permission) VALUES('r-ops','node.salt:write'),('r-ops','ops.job:run');
 INSERT INTO iam_policies(id,name,scope_env_id,deny_permissions) VALUES('p-1','限制','main','["node.salt:write","ops.job:run"]');
 INSERT INTO iam_tokens(id,name,owner_type,owner_id,token_prefix,token_hash,scope_permissions,expires_at) VALUES
 ('t-both','both','user','u','p','h1','["ops.job:run","node.salt:write"]',now()),('t-only','only','user','u','p','h2','["node.salt:write"]',now());
 INSERT INTO upgrade_leftovers(migration,source,item_key,reason,payload,category) VALUES
 (1,'old','file','x','{}','salt_file_move_required'),(1,'old','rule','x','{}','invalid_api_call_rule')`); err != nil {
		t.Fatal(err)
	}
	apply(app.SchemaMigrations())
	var got string
	if err := db.QueryRow(`SELECT concat_ws(' ',(SELECT string_agg(permission,',') FROM iam_role_permissions WHERE role_id='r-ops'),
 (SELECT deny_permissions::text FROM iam_policies WHERE id='p-1'),
 (SELECT string_agg(scope_permissions::text,' ' ORDER BY id) FROM iam_tokens),
 (SELECT string_agg(category,',') FROM upgrade_leftovers WHERE source='old'))`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := `ops.job:run ["ops.job:run"] ["ops.job:run"] ["node.salt:write"] invalid_api_call_rule`; got != want {
		t.Fatalf("rows after migration 201: got %s, want %s", got, want)
	}
}
