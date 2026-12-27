package notification_test

import (
	"database/sql"
	"testing"

	"hiops/internal/app"
	"hiops/internal/notification"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func require176(t *testing.T, db *sql.DB) {
	t.Helper()
	if err := app.MigrateSchema(t.Context(), db, "main"); err != nil {
		t.Fatal(err)
	}
	var sum string
	var tables, triggers, old int
	err := db.QueryRowContext(t.Context(), `SELECT checksum,
 (SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind='r'
 AND relname IN ('notification_channels','notification_bindings','notification_run_targets','notification_deliveries')),
 (SELECT count(*) FROM pg_trigger t JOIN pg_class c ON t.tgrelid=c.oid WHERE c.relnamespace=current_schema()::regnamespace
 AND NOT tgisinternal AND tgenabled='O' AND tgname IN ('notification_incident','notification_run_start','notification_task')),
 (SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relname ~ $1)
 FROM store_schema_versions WHERE version=176`, "^("+store.BootstrapTablePrefix+"|legacy_|relay_)").Scan(&sum, &tables, &triggers, &old)
	if err != nil || sum != store.TokenDigest(notification.Schema) || tables != 4 || triggers != 3 || old != 0 {
		t.Fatalf("migration 176 tables=%d triggers=%d retired=%d err=%v", tables, triggers, old, err)
	}
}

func TestNotificationMigrationFreshPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	require176(t, db)
	enabled, status, _, at, err := notification.IntegrationState(t.Context(), db)
	if err != nil || enabled != 0 || status != "untested" || at != nil {
		t.Fatalf("empty state %d %s err=%v", enabled, status, err)
	}
}

func TestNotificationMigrationReplayPostgres(t *testing.T) {
	f := newFixture(t)
	c := f.create("重放", "alert")
	path, _ := f.check()
	f.bind(path, c.ID, []string{"triggered"}, "operator")
	f.call("POST", path+"/run", "operator", "", nil, 200, nil)
	id := f.submit(c, "test")
	f.exec(notification.Schema)
	require176(t, f.s.DB)
	f.count(`SELECT count(*) FROM notification_bindings WHERE revision=1`, 1)
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='pending'`, 2)
	f.drain(notification.KindWebhook, 2)
	f.result(id, "succeeded")
	f.exec(notification.Schema)
	f.drain(notification.KindWebhook, 0)
	f.count(`SELECT count(*) FROM notification_deliveries WHERE status='succeeded'`, 2)
}
