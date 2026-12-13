package dbconn_test

import (
	"os"
	"slices"
	"testing"

	"hiops/internal/app"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestD26DatabaseMigration177Postgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("private database required")
	}
	db := testkit.FreshDB(t, dsn)
	ctx := t.Context()
	all := app.SchemaMigrations()
	i := slices.IndexFunc(all, func(m store.Migration) bool { return m.Version == 177 })
	if i < 1 || all[i-1].Version != 176 || all[i].PerEnvironment {
		t.Fatal("unexpected migration sequence")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := store.ApplyMigrations(ctx, tx, all[:i]); err != nil {
		t.Fatal(err)
	}
	var before, after string
	const history = "SELECT string_agg(version||':'||checksum,',' ORDER BY version) FROM store_schema_versions WHERE version<=176"
	if err := tx.QueryRow(history).Scan(&before); err != nil {
		t.Fatal(err)
	}
	var missing bool
	if err := tx.QueryRow("SELECT to_regclass('env_database_connections') IS NULL").Scan(&missing); err != nil || !missing {
		t.Fatal("unexpected table before upgrade")
	}
	if _, err := tx.Exec("INSERT INTO env_environments(id,name) VALUES('before','旧环境')"); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, all[:i+1]); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO env_database_connections(id,env_id,name,dbname,sealed,revision,updated_by) VALUES('a','before','样例','sample','dummy',1,'test')"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(all[i].DDL); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, all[:i+1]); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(history).Scan(&after); err != nil || before != after {
		t.Fatal("historical checksum changed")
	}
	var sum string
	if err := tx.QueryRow("SELECT checksum FROM store_schema_versions WHERE version=177 AND EXISTS(SELECT 1 FROM env_database_connections WHERE env_id='before' AND id='a')").Scan(&sum); err != nil || sum != store.TokenDigest(all[i].DDL) {
		t.Fatal("replay or checksum error", err)
	}
	t.Log("176 to 177, prior records unchanged, replay preserved row, SHA-256", sum)
}
