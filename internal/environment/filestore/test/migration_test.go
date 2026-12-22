package filestore_test

import (
	"database/sql"
	"slices"
	"testing"

	"hiops/internal/app"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func migration(t *testing.T, upgrade bool) (*sql.Tx, store.Migration) {
	t.Helper()
	db := testkit.Postgres(t)
	all := app.SchemaMigrations()
	i := slices.IndexFunc(all, func(m store.Migration) bool { return m.Version == 178 })
	if i < 1 || all[i-1].Version != 177 || all[i].PerEnvironment {
		t.Fatal("unexpected storage migration sequence")
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if upgrade {
		if err = store.ApplyMigrations(t.Context(), tx, all[:i]); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`INSERT INTO env_environments(id,name) VALUES('fixture','旧环境');
   INSERT INTO env_integrations(scope,kind,enabled,config,secret_enc)
   VALUES ('platform','object_store',true,'{"bucket":"old"}','sample1'),
    ('fixture','object_store',false,'{"bucket":"override"}','sample2'),
    ('fixture','k8s_cluster',true,'{}','sample3');
   CREATE TEMP TABLE old_rows AS SELECT * FROM env_integrations;
   CREATE TEMP TABLE old_versions AS SELECT * FROM store_schema_versions;`); err != nil {
			t.Fatal(err)
		}
	}
	if err = store.ApplyMigrations(t.Context(), tx, all[:i+1]); err != nil {
		t.Fatal(err)
	}
	return tx, all[i]
}

func TestFileStore178FreshPostgres(t *testing.T) {
	tx, m := migration(t, false)
	var clean bool
	err := tx.QueryRow(`SELECT (SELECT checksum FROM store_schema_versions WHERE version=178)=$1
 AND (SELECT count(*)=3 FROM pg_tables WHERE schemaname=current_schema()
 AND tablename IN ('env_file_stores','env_storage_bindings','ops_collection_objects'))
 AND NOT EXISTS(SELECT 1 FROM pg_tables WHERE schemaname=current_schema() AND (starts_with(tablename, 'relay_') OR starts_with(tablename, $2)))`, store.TokenDigest(m.DDL), store.BootstrapTablePrefix).Scan(&clean)
	if err != nil || !clean {
		t.Fatal("fresh installation check failed", err)
	}
}
func TestFileStore178ReplayPostgres(t *testing.T) {
	tx, m := migration(t, false)
	_, err := tx.Exec(`INSERT INTO env_environments(id,name) VALUES ('p','样例');
 INSERT INTO env_integrations(scope,kind) VALUES('entry','named_object_store');
 INSERT INTO env_file_stores(id,env_id,name,revision,scope) VALUES ('s','p','sample',3,'entry');
 INSERT INTO env_storage_bindings VALUES ('p','file_collect',5,'s',3);
 INSERT INTO ops_collection_objects VALUES ('p','job','target','s',3,'collect/'||repeat('a',32),repeat('1',64),now(),NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(m.DDL); err != nil {
		t.Fatal(err)
	}
	if err = store.ApplyMigrations(t.Context(), tx, app.SchemaMigrations()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = tx.QueryRow(`SELECT count(*) FROM env_storage_bindings b JOIN ops_collection_objects o USING(env_id,store_id,store_revision)
 WHERE b.revision=5 AND o.job='job'`).Scan(&n); err != nil || n != 1 {
		t.Fatal("lost reference on replay")
	}
}
func TestFileStore178UpgradePostgres(t *testing.T) {
	tx, _ := migration(t, true)
	var ok bool
	err := tx.QueryRow(`SELECT NOT EXISTS(TABLE old_rows EXCEPT TABLE env_integrations)
 AND NOT EXISTS(TABLE env_integrations EXCEPT TABLE old_rows)
 AND NOT EXISTS(TABLE old_versions EXCEPT TABLE store_schema_versions)
 AND NOT EXISTS(TABLE env_file_stores) AND NOT EXISTS(TABLE env_storage_bindings)
 AND NOT EXISTS(TABLE ops_collection_objects)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("upgrade changed singleton config, checksums, or implicitly selected a backend", err)
	}
	t.Log("v177 singleton, environment override and cluster preserved, zero implicit bindings")
}
