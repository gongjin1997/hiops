package notification_test

import (
	"database/sql"
	"slices"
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

func TestNotificationMigrationUpgradePostgres(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	migrations := app.SchemaMigrations()
	// Seed the database immediately before notifications, even after later migrations are added.
	idx := slices.IndexFunc(migrations, func(m store.Migration) bool { return m.Version == 176 })
	if idx < 1 || migrations[idx].PerEnvironment {
		t.Fatal("expected control-plane migration 176 with a predecessor")
	}
	prev := migrations[idx-1].Version
	if prev != 174 && prev != 175 {
		t.Fatalf("unexpected migration %d before 176", prev)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = store.ApplyMigrations(ctx, tx, migrations[:idx]); err != nil {
		t.Fatal(err)
	}
	_, err = tx.ExecContext(ctx, `
 INSERT INTO env_environments(id,name) VALUES('migration','升级测试');
 INSERT INTO iam_users(id,username,name,password_hash) VALUES('owner','owner','所有人','fixture');
 INSERT INTO observe_checks(id,project_id,scope_type,name,check_type,executor) VALUES('check','migration','periodic','旧检查','http','platform');
 INSERT INTO observe_incidents(project_id,kind,source_id,name) VALUES('migration','service_check','check','既有告警');
 INSERT INTO flow_templates(project_id,id,name,revision) VALUES('migration','plan','计划',1);
 INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('migration','plan',1,'{"name":"计划","steps":[{"key":"review","kind":"checkpoint","after":[]}]}');
 INSERT INTO flow_schedules(project_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,timezone,local_start,missed_policy,state,next_run_at,fingerprint)
 SELECT 'migration','s','计划','owner','plan',1,'{}',spec,'daily','UTC','2032-01-01T01:00','skip','active','2032-01-01 01:00Z','fixture' FROM flow_versions WHERE project_id='migration';
 INSERT INTO approval_notification_channels(id,project_id,kind,name,enabled,secret_enc) VALUES('archived','migration','webhook','历史渠道',true,decode('aa','hex'));
 INSERT INTO approval_webhook_deliveries(id,project_id,channel_id,approval_type,approval_id,event,target_url,last_error,status)
 VALUES('history','migration','archived','change','a','created','redacted','fixture-history','failed');`)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		var digest string
		err := db.QueryRowContext(ctx, `SELECT md5(
 (SELECT string_agg(row_to_json(v)::text,',' ORDER BY version) FROM store_schema_versions v WHERE version<176)||
 (SELECT row_to_json(c)::text FROM approval_notification_channels c WHERE id='archived')||
 (SELECT row_to_json(d)::text FROM approval_webhook_deliveries d WHERE id='history')||
 (SELECT row_to_json(i)::text FROM observe_incidents i WHERE project_id='migration')||
 (SELECT row_to_json(s)::text FROM flow_schedules s WHERE project_id='migration'))`).Scan(&digest)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	before := snapshot()
	require176(t, db)
	if before != snapshot() {
		t.Fatal("upgrade modified historical rows or checksums")
	}
	var n int
	if err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM notification_channels)+(SELECT count(*) FROM notification_deliveries)`).Scan(&n); err != nil || n != 0 {
		t.Fatal("historical data imported")
	}
	t.Logf("control-plane upgrade from %d through 176. Migration checksums, frozen schedule, incident and both archived rows unchanged, zero imports", prev)
}

func TestNotificationRetiredTablesAbsentPostgres(t *testing.T) {
	f := newFixture(t)
	f.exec(`ALTER TABLE approval_notification_channels RENAME TO archived_channels;
 ALTER TABLE approval_webhook_deliveries RENAME TO archived_deliveries`)
	require176(t, f.s.DB)
	f.status("unconfigured")
	c := f.create("新渠道", "task")
	id := f.submit(c, "one")
	f.drain(notification.KindWebhook, 1)
	f.result(id, "succeeded")
	f.status("configured_tested")
}
