package collect_test

import (
	"database/sql"
	"slices"
	"testing"

	"hiops/internal/app"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func install(t *testing.T, upgrade bool) (*sql.Tx, store.Migration) {
	t.Helper()
	all := app.SchemaMigrations()
	index := slices.IndexFunc(all, func(m store.Migration) bool { return m.Version == 179 })
	if index <= 0 || all[index-1].Version != 178 || all[index].PerEnvironment {
		t.Fatal("directory migration order")
	}
	tx, err := testkit.Postgres(t).BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if upgrade {
		if err = store.ApplyMigrations(t.Context(), tx, all[:index]); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(`INSERT INTO env_environments(id,name) VALUES('sample','原环境');
 INSERT INTO env_integrations(scope,kind) VALUES('sample-store','named_object_store');
 INSERT INTO env_file_stores(id,env_id,name,revision,scope) VALUES ('s','sample','sample',3,'sample-store');
 INSERT INTO env_storage_bindings VALUES ('sample','file_collect',5,'s',3);
 INSERT INTO ops_collection_objects VALUES ('sample','job','target','s',3,'collect/'||repeat('a',32),repeat('1',64),now(),NULL);
 CREATE TEMP TABLE old_versions AS TABLE store_schema_versions;
 CREATE TEMP TABLE old_objects AS TABLE ops_collection_objects;
 CREATE TEMP TABLE old_bindings AS TABLE env_storage_bindings;`)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = store.ApplyMigrations(t.Context(), tx, all[:index+1]); err != nil {
		t.Fatal(err)
	}
	return tx, all[index]
}

func TestDirectory179FreshPostgres(t *testing.T) {
	tx, m := install(t, false)
	var clean bool
	if err := tx.QueryRow(`SELECT (SELECT checksum FROM store_schema_versions WHERE version=179)=$1
 AND NOT EXISTS(TABLE ops_collection_directories)
 AND NOT EXISTS(SELECT 1 FROM pg_tables WHERE schemaname=current_schema() AND (starts_with(tablename, 'relay_') OR starts_with(tablename, $2)))`, store.TokenDigest(m.DDL), store.BootstrapTablePrefix).Scan(&clean); err != nil || !clean {
		t.Fatal("fresh migration", err)
	}
}

func TestDirectory179ReplayPostgres(t *testing.T) {
	tx, m := install(t, false)
	_, err := tx.Exec(`INSERT INTO env_environments(id,name) VALUES ('fixture','样例');
 INSERT INTO ops_collection_directories(id,env_id,name,root_path,revision,created_by,revoked_by,revoked_at)
 VALUES('old','fixture','logs','/tmp/fixture',2,'author','author',now()),
       ('new','fixture','logs','/tmp/fixture',1,'author',NULL,NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(m.DDL); err != nil {
		t.Fatal(err)
	}
	if err = store.ApplyMigrations(t.Context(), tx, app.SchemaMigrations()); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err = tx.QueryRow("SELECT count(*)=2 AND count(*) FILTER(WHERE revoked_at IS NULL AND id='new')=1 FROM ops_collection_directories").Scan(&ok); err != nil || !ok {
		t.Fatal("lost or resurrected grant")
	}
}

func TestDirectory179UpgradePostgres(t *testing.T) {
	tx, _ := install(t, true)
	var ok bool
	if err := tx.QueryRow(`SELECT NOT EXISTS(TABLE old_versions EXCEPT TABLE store_schema_versions)
 AND NOT EXISTS(TABLE old_objects EXCEPT TABLE ops_collection_objects)
 AND NOT EXISTS(TABLE old_bindings EXCEPT TABLE env_storage_bindings)
 AND NOT EXISTS(TABLE ops_collection_directories)`).Scan(&ok); err != nil || !ok {
		t.Fatal("v178 upgrade changed frozen entries, checksums or granted an implicit path", err)
	}
	t.Log("v178 storage binding, frozen location and historical checksums preserved, no implicit grants")
}
