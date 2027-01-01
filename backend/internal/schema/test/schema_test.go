package schema_test

import (
	"database/sql"
	"errors"
	"testing"

	"hiops/internal/schema"
	"hiops/internal/testkit"
)

func create(t *testing.T, db *sql.DB) error {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := schema.Create(t.Context(), tx); err != nil {
		return err
	}
	return tx.Commit()
}

func TestCreateOnceAndCheckPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if err := schema.Check(t.Context(), db); !errors.Is(err, schema.ErrEmpty) {
		t.Fatalf("empty database: %v", err)
	}
	for range 2 {
		if err := create(t, db); err != nil {
			t.Fatal(err)
		}
		if err := schema.Check(t.Context(), db); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("UPDATE schema_version SET checksum='other'"); err != nil {
		t.Fatal(err)
	}
	if err := create(t, db); !errors.Is(err, schema.ErrMismatch) {
		t.Fatalf("another structure: %v", err)
	}
	if err := schema.Check(t.Context(), db); !errors.Is(err, schema.ErrMismatch) {
		t.Fatalf("another structure: %v", err)
	}
}

// A database that already holds somebody's tables is refused and left as it was.
func TestCreateRefusesForeignDatabasePostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec("CREATE TABLE somebody(id int)"); err != nil {
		t.Fatal(err)
	}
	if err := create(t, db); !errors.Is(err, schema.ErrMismatch) {
		t.Fatalf("foreign database: %v", err)
	}
	var tables int
	if err := db.QueryRow("SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind='r'").Scan(&tables); err != nil || tables != 1 {
		t.Fatalf("tables=%d err=%v", tables, err)
	}
}

// 组合模板的版本号只在所属环境内有效。
func TestEnvironmentGroupReferencePostgres(t *testing.T) {
	db := testkit.Platform(t)
	for _, env := range []string{"east", "west"} {
		testkit.AddEnvironment(t, db, env)
		testkit.InTx(t, db, func(tx *sql.Tx) error {
			if _, err := tx.Exec(`INSERT INTO deploy_run_groups(environment_id,id,name,current_version,revision) VALUES ($1,'one','one',$1,'r1')`, env); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO deploy_run_group_versions(environment_id,group_id,version,members,updated_at) VALUES($1,'one',$1,'[]',now())`, env)
			return err
		})
	}
	if _, err := db.Exec("UPDATE deploy_run_groups SET current_version='west' WHERE environment_id='east' AND id='one'"); err == nil {
		t.Fatal("accepted a version from a different environment")
	}
}
