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

// Environments keep their rows apart and share the platform tables.
func TestEnvironmentsAreSeparatePostgres(t *testing.T) {
	platform := testkit.Platform(t)
	east, west := testkit.AddEnvironment(t, platform, "east"), testkit.AddEnvironment(t, platform, "west")
	if _, err := east.Exec(`INSERT INTO deploy_run_groups(id,name,current_version,revision) VALUES('one','one','1','r1');
 INSERT INTO deploy_run_group_versions(group_id,version,members,updated_at) VALUES('one','1','[]',now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := east.Exec("UPDATE deploy_run_groups SET current_version='absent' WHERE id='one'"); err == nil {
		t.Fatal("current version must exist")
	}
	for db, want := range map[*sql.DB]int{east: 1, west: 0} {
		var groups, environments int
		if err := db.QueryRow("SELECT (SELECT count(*) FROM deploy_run_groups),(SELECT count(*) FROM env_environments)").Scan(&groups, &environments); err != nil || groups != want || environments != 2 {
			t.Fatalf("groups=%d want %d, environments=%d, err=%v", groups, want, environments, err)
		}
	}
	if err := platform.QueryRow("SELECT count(*) FROM deploy_run_groups").Scan(new(int)); err == nil {
		t.Fatal("platform tables include environment tables")
	}
}
