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
 VALUES('historical-target','historical-file','historical-task','known-node','known-host','192.0.2.190','staging','known-hash',1,'running','old-lease','{"message":"keep"}');`)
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
 AND transport='agent' AND node_id='known-node' AND credential_hash='known-hash' AND lease_hash='old-lease'
 AND receipt='{"message":"keep"}' AND status='running') AND NOT EXISTS(SELECT 1 FROM node_basic_salt_targets)`).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("v94 changed native identity or in-flight receipt: %t %v", preserved, err)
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
