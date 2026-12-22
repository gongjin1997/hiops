package flow_test

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/app"
	"hiops/internal/flow"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func seedScheduleTemplate(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), `
INSERT INTO env_environments(id,name) VALUES('weekly-test','定时任务测试环境');
INSERT INTO iam_users(id,username,name,password_hash) VALUES('owner','owner','计划所有人','fixture');
INSERT INTO flow_templates(project_id,id,name,revision) VALUES('weekly-test','review','复核',1);
INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('weekly-test','review',1,
 '{"name":"复核","steps":[{"key":"check","kind":"checkpoint","after":[]}]}');`)
	if err != nil {
		t.Fatal(err)
	}
}

func insertSchedule(t *testing.T, db *sql.DB, kind string) error {
	t.Helper()
	_, err := db.ExecContext(t.Context(), `
INSERT INTO flow_schedules(project_id,id,name,owner_id,template_id,revision,bindings,execution_spec,
 kind,timezone,local_start,missed_policy,state,next_run_at,request_key,fingerprint)
VALUES('weekly-test',$1,$1,'owner','review',1,'{}',
 (SELECT spec FROM flow_versions WHERE project_id='weekly-test' AND template='review' AND revision=1),
 $1,'Asia/Tokyo','2032-01-05T00:15','skip','active','2032-01-04 15:15Z','key-'||$1,'hash-'||$1)`, kind)
	return err
}

func requireScheduleViolation(t *testing.T, err error, constraint string) {
	t.Helper()
	var pg *pq.Error
	if !errors.As(err, &pg) || pg.Code != "23514" || pg.Constraint != constraint {
		t.Fatalf("want check violation %s, got %v", constraint, err)
	}
}

// Preserve the rows, their links, the table and trigger identities, and all
// published migration records (including applied_at) across upgrade or replay.
func scheduleSnapshot(t *testing.T, db *sql.DB, through int) string {
	t.Helper()
	var data string
	err := db.QueryRowContext(t.Context(), `SELECT jsonb_build_array(
 'flow_schedules'::regclass::oid,
 (SELECT jsonb_agg(s ORDER BY id) FROM flow_schedules s),
 (SELECT jsonb_agg(o ORDER BY id) FROM flow_schedule_occurrences o),
 (SELECT jsonb_agg(v ORDER BY revision) FROM flow_versions v),
 (SELECT jsonb_agg(f ORDER BY id) FROM flow_templates f),
 (SELECT jsonb_agg(t ORDER BY oid) FROM pg_trigger t WHERE tgrelid='flow_schedules'::regclass AND NOT tgisinternal),
 (SELECT jsonb_agg(m ORDER BY version) FROM store_schema_versions m WHERE version <= $1)
)::text`, through).Scan(&data)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func migrateSchedules(t *testing.T, db *sql.DB) {
	t.Helper()
	if err := app.MigrateSchema(t.Context(), db, "main"); err != nil {
		t.Fatal(err)
	}
	var sum string
	var valid bool
	err := db.QueryRowContext(t.Context(), `SELECT checksum,
 EXISTS (SELECT 1 FROM pg_constraint c JOIN pg_attribute a
 ON a.attrelid=c.conrelid AND c.conkey=ARRAY[a.attnum]
 WHERE c.conrelid='flow_schedules'::regclass AND c.conname='project_schedules_kind_check'
 AND c.contype='c' AND c.convalidated AND a.attname='kind' AND a.attnotnull)
 FROM store_schema_versions WHERE version=175`).Scan(&sum, &valid)
	if err != nil || !valid || sum != store.TokenDigest(flow.WeeklyScheduleSchema) {
		t.Fatalf("v175 kind constraint valid=%t checksum=%q err=%v", valid, sum, err)
	}
	t.Logf("v175 validated kind constraint, recorded checksum %s", sum)
}

func TestMigrationV175FreshInstallPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	migrateSchedules(t, db)
	var retired int
	err := db.QueryRowContext(ctx, `WITH objects AS (
 SELECT relname AS name FROM pg_class WHERE relnamespace=current_schema()::regnamespace
 UNION ALL SELECT proname FROM pg_proc WHERE pronamespace=current_schema()::regnamespace
 UNION ALL SELECT tgname FROM pg_trigger JOIN pg_class ON tgrelid=pg_class.oid
 WHERE NOT tgisinternal AND relnamespace=current_schema()::regnamespace
)
SELECT count(*) FROM objects WHERE name ~ $1 OR name IN ('project_schedules','schedule_occurrences')`,
		"^("+store.BootstrapTablePrefix+"|legacy_|relay_)").Scan(&retired)
	if err != nil || retired != 0 {
		t.Fatalf("retired objects=%d err=%v", retired, err)
	}

	seedScheduleTemplate(t, db)
	for _, kind := range []string{"once", "daily", "weekly"} {
		if err := insertSchedule(t, db, kind); err != nil {
			t.Fatalf("insert %s: %v", kind, err)
		}
	}
	for _, kind := range []string{"monthly", "WEEKLY", ""} {
		requireScheduleViolation(t, insertSchedule(t, db, kind), "project_schedules_kind_check")
	}
	// UPDATE OF blocks even a write of the existing value. Exercise every
	// frozen column separately so a missing column cannot hide behind another.
	for _, col := range []string{"project_id", "id", "name", "owner_id", "template_id", "revision",
		"bindings", "execution_spec", "kind", "timezone", "local_start", "missed_policy", "request_key", "fingerprint"} {
		_, err := db.ExecContext(ctx, "UPDATE flow_schedules SET "+col+"="+col+" WHERE id='weekly'")
		requireScheduleViolation(t, err, "hiops_immutable_revision")
	}
	var writable bool
	err = db.QueryRowContext(ctx, `UPDATE flow_schedules
 SET state='paused',next_run_at='2032-01-11 15:15Z',updated_at=updated_at+interval '1 second'
 WHERE id='weekly' RETURNING state='paused' AND next_run_at='2032-01-11 15:15Z' AND updated_at>created_at`).Scan(&writable)
	if err != nil || !writable {
		t.Fatalf("runtime fields writable=%t err=%v", writable, err)
	}
}

func TestMigrationV175ReplayPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	migrateSchedules(t, db)
	seedScheduleTemplate(t, db)
	if err := insertSchedule(t, db, "weekly"); err != nil {
		t.Fatal(err)
	}
	before := scheduleSnapshot(t, db, 175)
	// Replay the ALTER as well as the runner, which skips recorded migrations.
	if _, err := db.ExecContext(t.Context(), flow.WeeklyScheduleSchema); err != nil {
		t.Fatal(err)
	}
	migrateSchedules(t, db)
	if scheduleSnapshot(t, db, 175) != before {
		t.Fatal("replay changed data, trigger or migration records")
	}
	requireScheduleViolation(t, insertSchedule(t, db, "monthly"), "project_schedules_kind_check")
}

func TestMigrationV175UpgradeFrom174Postgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	migrations := app.SchemaMigrations()
	last := slices.IndexFunc(migrations, func(m store.Migration) bool { return m.Version == 174 })
	if last < 0 || last+1 >= len(migrations) || migrations[last+1].Version != 175 || migrations[last+1].PerEnvironment {
		t.Fatal("expected control-plane migration 175 after 174")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := store.ApplyMigrations(ctx, tx, migrations[:last+1]); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	seedScheduleTemplate(t, db)
	for _, kind := range []string{"once", "daily"} {
		if err := insertSchedule(t, db, kind); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `
INSERT INTO flow_schedule_occurrences(project_id,id,schedule_id,requested_by,trigger_kind,scheduled_at,skipped_through,state,reason)
SELECT project_id,'history',id,owner_id,'scheduled',next_run_at,next_run_at,'skipped','已跳过'
 FROM flow_schedules WHERE id='daily';
UPDATE flow_schedules SET next_run_at='2032-01-05 15:15Z' WHERE id='daily'`); err != nil {
		t.Fatal(err)
	}
	requireScheduleViolation(t, insertSchedule(t, db, "weekly"), "project_schedules_kind_check")
	t.Log("v174 accepted once and daily, rejected weekly with SQLSTATE 23514")
	before := scheduleSnapshot(t, db, 174)
	// The constraint and the version record must roll back together.
	attempt, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Rollback()
	if err := store.ApplyMigrations(ctx, attempt, migrations[:last+2]); err != nil {
		t.Fatal(err)
	}
	if err := attempt.Rollback(); err != nil {
		t.Fatal(err)
	}
	requireScheduleViolation(t, insertSchedule(t, db, "weekly"), "project_schedules_kind_check")
	if scheduleSnapshot(t, db, 175) != before {
		t.Fatal("rollback did not restore v174")
	}
	migrateSchedules(t, db)
	if scheduleSnapshot(t, db, 174) != before {
		t.Fatal("upgrade changed existing schedules, history, template revisions, trigger or migration records")
	}
	if err := insertSchedule(t, db, "weekly"); err != nil {
		t.Fatal(err)
	}
	requireScheduleViolation(t, insertSchedule(t, db, "monthly"), "project_schedules_kind_check")
	_, err = db.ExecContext(ctx, "UPDATE flow_schedules SET kind='weekly' WHERE id='daily'")
	requireScheduleViolation(t, err, "hiops_immutable_revision")
}
