package store_test

import (
	"os"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

// Replay the published ledger independently of the current initialization DDL.
// This fixture contains no business tables. Any replay of a historical step
// would either create new objects or fail, instead of leaving the ledger intact.
func TestRelease09BaselineAndSubsequentMigrationPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	released, err := os.ReadFile("../../app/test/testdata/migration_digests.txt")
	if err != nil {
		t.Fatal(err)
	}
	if store.TokenDigest(string(released)) != store.Release09LedgerDigest {
		t.Fatal("release manifest changed")
	}
	_, err = db.ExecContext(ctx, `CREATE TABLE store_schema_versions (
 version integer PRIMARY KEY, name text NOT NULL, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO store_schema_versions(version,name,checksum)
 SELECT split_part(line,' ',1)::int, '0.9',split_part(line,' ',2)
 FROM regexp_split_to_table(trim($1::text), E'\n') AS line WHERE line<>''`, string(released)); err != nil {
		t.Fatal(err)
	}
	plan := app.SchemaMigrations()
	for i, m := range plan {
		if m.Version == store.BaselineVersion {
			plan = plan[: i+1 : i+1]
			break
		}
	}
	next := store.Migration{Version: store.BaselineVersion + 1, Name: "probe", DDL: "CREATE TABLE after_baseline(id int); INSERT INTO after_baseline VALUES (1)"}
	plan = append(plan, next)
	for _, tc := range []struct{ name, stmt string }{
		{"missing", "DELETE FROM store_schema_versions WHERE version=27"},
		{"altered", "UPDATE store_schema_versions SET checksum=repeat('0',64) WHERE version=1"},
		{"extra", "INSERT INTO store_schema_versions(version,name,checksum) VALUES (0,'extra',repeat('0',64))"},
		{"hybrid", "UPDATE store_schema_versions SET checksum=$1 WHERE version=27"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, e := db.BeginTx(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer tx.Rollback()
			var args []any
			if tc.name == "hybrid" {
				for _, m := range plan {
					if m.Version == 27 {
						args = append(args, store.TokenDigest(m.DDL))
					}
				}
			}
			if _, e = tx.ExecContext(ctx, tc.stmt, args...); e != nil {
				t.Fatal(e)
			}
			if e = store.ApplyMigrations(ctx, tx, plan); e == nil || !strings.Contains(e.Error(), "基线") {
				t.Fatalf("invalid ledger: %v", e)
			}
			var absent bool
			if e = tx.QueryRowContext(ctx, "SELECT to_regclass('after_baseline') IS NULL").Scan(&absent); e != nil || !absent {
				t.Fatalf("unexpected write: %v", e)
			}
		})
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < 2; i++ {
		if err = store.ApplyMigrations(ctx, tx, plan); err != nil {
			t.Fatal(err)
		}
	}
	var original string
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT string_agg(version::text||' '||checksum||chr(10),'' ORDER BY version),
 (SELECT count(*) FROM after_baseline) FROM store_schema_versions WHERE version <= $1`, store.BaselineVersion).Scan(&original, &count); err != nil {
		t.Fatal(err)
	}
	if count != 1 || original != string(released) {
		t.Fatal("release ledger changed or subsequent migration ran twice")
	}
	plan[len(plan)-1].DDL += ";"
	if err = store.ApplyMigrations(ctx, tx, plan); err == nil || !strings.Contains(err.Error(), "校验") {
		t.Fatalf("changed subsequent DDL: %v", err)
	}
}

func TestCheckUpgradeSourceBeforeWritesPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	if err := store.CheckUpgradeSource(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		"CREATE TABLE users(id text)",
		"CREATE TABLE store_schema_versions(version int PRIMARY KEY)",
		"INSERT INTO store_schema_versions VALUES(172)",
	} {
		if _, err := db.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckUpgradeSource(ctx, db); err == nil || !strings.Contains(err.Error(), "0.9") {
			t.Fatalf("unsupported source: %v", err)
		}
	}
}
