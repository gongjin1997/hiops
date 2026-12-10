package migration_test

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lib/pq"

	"hiops/examples/migration"
	"hiops/internal/testkit"
)

func apply(t *testing.T, db *sql.DB, target int) []int {
	t.Helper()
	applied, err := migration.Apply(t.Context(), db, migration.History, target)
	if err != nil {
		t.Fatal(err)
	}
	return applied
}

func scalar[T any](t *testing.T, db *sql.DB, query string) T {
	t.Helper()
	var v T
	if err := db.QueryRow(query).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func exec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func TestFreshInstall(t *testing.T) {
	db := testkit.Postgres(t)
	if got := apply(t, db, 0); !reflect.DeepEqual(got, []int{1, 2, 3, 4}) {
		t.Fatalf("applied %v, want 1-4", got)
	}
	if got := apply(t, db, 0); len(got) != 0 {
		t.Fatalf("second run applied %v, want nothing", got)
	}
	if kind := scalar[string](t, db, `SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_events')`); kind != "p" {
		t.Fatalf("audit_events relkind %q, want partitioned", kind)
	}
}

// The upgrade test the audit asks for: build version 2 for real, load data,
// upgrade, then check data, sequence, guard trigger and leftovers.
func TestUpgradeFromVersion2WithData(t *testing.T) {
	db := testkit.Postgres(t)
	if got := apply(t, db, 2); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Fatalf("applied %v, want 1-2", got)
	}
	exec(t, db, `INSERT INTO audit_events (occurred_at, ref, action) VALUES
 ('2026-01-05', 'a', 'login'), ('2026-02-05', 'b', 'deploy'), ('2026-03-05', 'c', 'approve');
INSERT INTO rules VALUES ('jar', '*.jar'), ('tar', '*.tar.gz');
INSERT INTO old_rules VALUES ('jar', '*.war'), ('tar', '*.tar.gz'), ('zip', '*.zip');`)
	maxID := scalar[int64](t, db, `SELECT max(id) FROM audit_events`)

	if got := apply(t, db, 0); !reflect.DeepEqual(got, []int{3, 4}) {
		t.Fatalf("upgrade applied %v, want 3-4", got)
	}
	if refs := scalar[string](t, db, `SELECT string_agg(ref, ',' ORDER BY id) FROM audit_events`); refs != "a,b,c" {
		t.Fatalf("audit rows after upgrade: %q", refs)
	}
	if n := scalar[int](t, db, `SELECT count(*) FROM audit_event_refs`); n != 3 {
		t.Fatalf("audit_event_refs has %d rows, want 3", n)
	}
	exec(t, db, `INSERT INTO audit_events (ref, action) VALUES ('d', 'logout')`)
	if id := scalar[int64](t, db, `SELECT id FROM audit_events WHERE ref='d'`); id <= maxID {
		t.Fatalf("new id %d does not continue after %d: the sequence was lost", id, maxID)
	}
	if _, err := db.Exec(`UPDATE audit_events SET action='edited' WHERE ref='a'`); err == nil || !strings.Contains(err.Error(), "只能追加") {
		t.Fatalf("UPDATE after upgrade = %v, want the guard trigger to refuse", err)
	}
	if rules := scalar[string](t, db, `SELECT string_agg(name || '=' || pattern, ',' ORDER BY name) FROM rules`); rules != "jar=*.jar,tar=*.tar.gz,zip=*.zip" {
		t.Fatalf("merged rules %q", rules)
	}
	var key, reason, pattern string
	if err := db.QueryRow(`SELECT item_key, reason, payload->>'pattern' FROM upgrade_leftovers`).Scan(&key, &reason, &pattern); err != nil {
		t.Fatalf("leftovers: %v (want exactly the conflicting jar rule)", err)
	}
	if key != "jar" || pattern != "*.war" || reason == "" {
		t.Fatalf("leftover %s %q %s, want the discarded jar=*.war", key, reason, pattern)
	}
}

// What TestOriginalDAOStorageAtStartup does today: reset the ledger and
// replay on the current schema. Version 2 then meets a partitioned table.
// Such a replay is not an upgrade test; build the old schema instead.
func TestReplayOnCurrentSchemaIsNotAnUpgradeTest(t *testing.T) {
	db := testkit.Postgres(t)
	apply(t, db, 0)
	exec(t, db, `DELETE FROM schema_migrations WHERE version > 1`)
	_, err := migration.Apply(t.Context(), db, migration.History, 0)
	var pqErr *pq.Error
	// 0A000: a unique index on a partitioned table lacks the partition key.
	if !errors.As(err, &pqErr) || pqErr.Code != "0A000" || !strings.HasPrefix(err.Error(), "v2 ") {
		t.Fatalf("replay = %v, want v2 to fail on the partitioned table", err)
	}
}

func TestAppliedMigrationsCannotChange(t *testing.T) {
	db := testkit.Postgres(t)
	apply(t, db, 0)
	edited := slices.Clone(migration.History)
	edited[1].SQL += "\n-- tweaked"
	if _, err := migration.Apply(t.Context(), db, edited, 0); !errors.Is(err, migration.ErrChanged) {
		t.Fatalf("Apply with an edited migration = %v, want ErrChanged", err)
	}
	disordered := []migration.Migration{migration.History[1], migration.History[0]}
	if _, err := migration.Apply(t.Context(), testkit.Postgres(t), disordered, 0); err == nil {
		t.Fatal("Apply accepted migrations out of order")
	}
}
