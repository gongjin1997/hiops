package app_test

import (
	"errors"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/app"
	"hiops/internal/store"
)

func TestUpgradeCancelStatusMigrationPostgres(t *testing.T) {
	migrations := app.SchemaMigrations()
	i := 0
	for i < len(migrations) && migrations[i].Version < 206 {
		i++
	}
	if i == 0 || i == len(migrations) || migrations[i].Version != 206 || migrations[i].PerEnvironment {
		t.Fatal("missing platform cancellation status migration")
	}
	db := environmentTestDB(t)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = store.ApplyMigrations(ctx, tx, migrations[:i]); err != nil {
		t.Fatal(err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO iam_users(id,username,name,password_hash) VALUES('actor','cancel-test','Cancel','fixture');
INSERT INTO upgrade_records(id,version,schema_version,bundle_digest,binary_digest,requested_by,status,stage,message,finished_at,run_started_at)
SELECT id,'1.0.0.1',205,repeat('a',64),repeat('b',64),'actor','fail','end','same message',now(),started
FROM (VALUES ('abandoned',NULL),('failed',now()),('unknown',NULL)) AS t(id,started);
INSERT INTO upgrade_events(upgrade_id,stage,status,actor,message)
VALUES ('abandoned','end','canceled','actor','same message'),('failed','end','fail','actor','same message');`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = store.ApplyMigrations(ctx, tx, migrations[:i+1]); err != nil {
			t.Fatal(err)
		}
		var got string
		if err = tx.QueryRowContext(ctx, `SELECT string_agg(id||'/'||status,',' ORDER BY id) FROM upgrade_records
WHERE finished_at IS NOT NULL AND message='same message'`).Scan(&got); err != nil || got != "abandoned/canceled,failed/fail,unknown/fail" {
			t.Fatalf("migrated records=%q err=%v", got, err)
		}
	}
	// Invalid transitions must fail due to the intended database constraint.
	for _, set := range []string{"finished_at=NULL", "status='other'", "status='success'", "run_token='stale'", "stage='install'", "run_started_at=now()", "confirmed_by='actor'"} {
		if _, err = tx.ExecContext(ctx, "SAVEPOINT invalid_record"); err != nil {
			t.Fatal(err)
		}
		_, err = tx.ExecContext(ctx, "UPDATE upgrade_records SET "+set+" WHERE id='abandoned'")
		var pgErr *pq.Error
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Fatalf("constraint for %s: %v", set, err)
		}
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT invalid_record"); err != nil {
			t.Fatal(err)
		}
	}
}
