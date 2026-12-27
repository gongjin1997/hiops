package flow_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/app"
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

func migrateSchedules(t *testing.T, db *sql.DB) {
	t.Helper()
	if err := app.MigrateSchema(t.Context(), db, "main"); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleRowsPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	migrateSchedules(t, db)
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
	err := db.QueryRowContext(ctx, `UPDATE flow_schedules
 SET state='paused',next_run_at='2032-01-11 15:15Z',updated_at=updated_at+interval '1 second'
 WHERE id='weekly' RETURNING state='paused' AND next_run_at='2032-01-11 15:15Z' AND updated_at>created_at`).Scan(&writable)
	if err != nil || !writable {
		t.Fatalf("runtime fields writable=%t err=%v", writable, err)
	}
}
