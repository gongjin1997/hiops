package flow_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/deploy/flow"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

// addScheduleOperator gives the weekly harness a second operator who does not
// own the schedules it creates.
func addScheduleOperator(t *testing.T, db *sql.DB, user string) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO iam_users(id,username,name,password_hash) VALUES($1,$1,$1,'fixture')", user); err != nil {
		t.Fatal(err)
	}
	if err := iam.SetUserEnvLevelTx(ctx, tx, "main", user, perm.LevelOperate); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO iam_sessions(token_hash,user_id,expires_at)
 VALUES($1,$2,clock_timestamp()+interval '1 hour')`, store.TokenDigest("weekly-fixture-"+user), user); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleCancelPostgres(t *testing.T) {
	a := newWeeklyAPI(t)
	ctx := t.Context()
	db := a.server.DB
	addScheduleOperator(t, db, "other")
	var template struct{ ID string }
	a.request(t, "POST", "/workflows/templates", "operator", "", map[string]any{
		"expectedRevision": 0,
		"spec":             flow.FlowTemplateSpec{Name: "取消测试", Steps: []flow.FlowStepSpec{{Key: "check", Kind: "checkpoint"}}},
	}, 201, &template)
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Minute)
	in := flow.FlowScheduleCreateRequest{Name: "每日巡检", TemplateID: template.ID, Revision: 1, Kind: "daily",
		Timezone: "UTC", LocalStart: start.Format(flow.ScheduleLocalLayout), MissedPolicy: "skip"}
	var plan flow.ScheduleRecord
	a.request(t, "POST", "/schedules", "operator", "cancel-create", in, 201, &plan)
	path := "/schedules/" + plan.ID
	// 暂停和恢复都保留下次触发时间。重复提交不能修改时间或多写一条审计。
	for _, tc := range []struct{ action, state string }{{"pause", "paused"}, {"resume", "active"}} {
		endpoint := path + "/" + tc.action
		var first, again flow.ScheduleRecord
		a.request(t, "POST", endpoint, "operator", "", nil, 200, &first)
		a.request(t, "POST", endpoint, "other", "", nil, 403, nil)
		a.request(t, "POST", endpoint, "operator", "", nil, 200, &again)
		if first.State != tc.state || again.State != tc.state || again.NextRunAt == nil || !again.NextRunAt.Equal(start) || !first.UpdatedAt.Equal(again.UpdatedAt) {
			t.Fatalf("%s changed schedule on replay: %+v %+v", tc.action, first, again)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE environment_id='main' AND action=$1 AND resource_id=$2`, "schedule."+tc.action, plan.ID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s audits=%d err=%v", tc.action, count, err)
		}
	}
	// A run started before cancelling keeps its trigger record and run.
	var manual flow.ScheduleOccurrence
	a.request(t, "POST", path+"/runs", "operator", "manual-1", map[string]any{"reason": "上线前手工补跑"}, 201, &manual)
	if manual.WorkflowRunID == "" {
		t.Fatalf("manual run did not start: %+v", manual)
	}
	// R-18: the reason given for a manual run is kept on the started workflow run.
	var triggerReason string
	if err := db.QueryRowContext(ctx, "SELECT reason FROM flow_events WHERE environment_id='main' AND run_id=$1 AND action='trigger'", manual.WorkflowRunID).Scan(&triggerReason); err != nil || triggerReason != "上线前手工补跑" {
		t.Fatalf("manual run reason not saved: %q err=%v", triggerReason, err)
	}

	a.request(t, "POST", path+"/cancel", "viewer", "", nil, 403, nil)
	a.request(t, "POST", path+"/cancel", "other", "", nil, 403, nil)
	a.request(t, "POST", "/schedules/missing/cancel", "operator", "", nil, 404, nil)
	var cancelled flow.ScheduleRecord
	a.request(t, "POST", path+"/cancel", "operator", "", nil, 200, &cancelled)
	if cancelled.ID != plan.ID || cancelled.State != "cancelled" || cancelled.NextRunAt != nil || cancelled.UpdatedAt.Before(plan.UpdatedAt) {
		t.Fatalf("unexpected cancel result: %+v", cancelled)
	}

	var list flow.SchedulePage
	a.request(t, "GET", "/schedules", "viewer", "", nil, 200, &list)
	if list.Total != 0 || len(list.Items) != 0 {
		t.Fatalf("cancelled schedule still listed: %+v", list)
	}
	var detail struct {
		Schedule    flow.ScheduleRecord
		Occurrences []flow.ScheduleOccurrence
	}
	a.request(t, "GET", path, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "cancelled" || detail.Schedule.NextRunAt != nil ||
		len(detail.Occurrences) != 1 || detail.Occurrences[0].ID != manual.ID || detail.Occurrences[0].WorkflowRunID != manual.WorkflowRunID {
		t.Fatalf("cancelled schedule lost its history: %+v", detail)
	}
	var runs int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flow_runs WHERE environment_id='main' AND id=$1", manual.WorkflowRunID).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("started run removed: runs=%d err=%v", runs, err)
	}

	for _, action := range []string{"/pause", "/resume"} {
		a.request(t, "POST", path+action, "operator", "", nil, 409, nil)
	}
	a.request(t, "POST", path+"/runs", "operator", "manual-2", nil, 409, nil)
	// The key of a request made before cancelling still returns its result.
	var again flow.ScheduleOccurrence
	a.request(t, "POST", path+"/runs", "operator", "manual-1", nil, 200, &again)
	if again.ID != manual.ID {
		t.Fatalf("replayed key returned %+v, want %s", again, manual.ID)
	}
	a.request(t, "POST", path+"/runs/"+manual.ID+"/replay", "operator", "", nil, 409, nil)
	a.request(t, "PUT", path+"/notification-binding", "operator", "bind-1",
		map[string]any{"revision": 0, "channelIds": []string{}, "events": []string{}}, 409, nil)
	a.request(t, "GET", path+"/notification-binding", "viewer", "", nil, 200, nil)

	var twice flow.ScheduleRecord
	a.request(t, "POST", path+"/cancel", "operator", "", nil, 200, &twice)
	if twice.State != "cancelled" || !twice.UpdatedAt.Equal(cancelled.UpdatedAt) {
		t.Fatalf("second cancel changed the schedule: %+v / %+v", twice, cancelled)
	}
	if err := a.server.FlowService().ExecuteDueSchedule(ctx, "main", plan.ID, start.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var occurrences, audits int
	err := db.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM flow_schedule_occurrences WHERE environment_id='main' AND schedule_id=$1),
 (SELECT count(*) FROM audit_env_events WHERE environment_id='main' AND action='schedule.cancel' AND resource_id=$1 AND actor_id='operator')`,
		plan.ID).Scan(&occurrences, &audits)
	if err != nil || occurrences != 1 || audits != 1 {
		t.Fatalf("occurrences=%d audits=%d err=%v", occurrences, audits, err)
	}

	// The name is free again; a second live schedule with it is not.
	var reused flow.ScheduleRecord
	a.request(t, "POST", "/schedules", "operator", "cancel-reuse", in, 201, &reused)
	if reused.ID == plan.ID || reused.State != "active" {
		t.Fatalf("name was not reusable: %+v", reused)
	}
	a.request(t, "POST", "/schedules", "operator", "cancel-duplicate", in, 409, nil)
	a.request(t, "GET", "/schedules", "viewer", "", nil, 200, &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != reused.ID {
		t.Fatalf("unexpected list after reuse: %+v", list)
	}
	t.Logf("cancelled %s kept 1 trigger record and run %s; name reused by %s", plan.ID, manual.WorkflowRunID, reused.ID)
}

func TestCancelledScheduleRowsPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Platform(t)
	seedScheduleTemplate(t, db)
	insert := func(id, name, state string, next any) error {
		_, err := db.ExecContext(ctx, `
INSERT INTO flow_schedules(environment_id,id,name,owner_id,template_id,revision,bindings,execution_spec,
 kind,timezone,local_start,missed_policy,state,next_run_at,request_key,fingerprint)
VALUES('weekly-test',$1,$2,'owner','review',1,'{}',
 (SELECT spec FROM flow_versions WHERE environment_id='weekly-test' AND template='review' AND revision=1),
 'daily','Asia/Tokyo','2032-01-05T00:15','skip',$3,$4,'key-'||$1,'hash-'||$1)`, id, name, state, next)
		return err
	}
	if err := insert("active", "active", "active", "2032-01-04 15:15Z"); err != nil {
		t.Fatal(err)
	}
	requireScheduleViolation(t, insert("future", "future", "cancelled", "2032-01-04 15:15Z"), "flow_schedules_check")
	requireScheduleViolation(t, insert("unknown", "unknown", "deleted", "2032-01-04 15:15Z"), "flow_schedules_state_check")
	var pg *pq.Error
	if err := insert("again", "active", "active", "2032-01-04 15:15Z"); !errors.As(err, &pg) || pg.Code != "23505" || pg.Constraint != "flow_schedules_live_name" {
		t.Fatalf("want live name conflict, got %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE flow_schedules SET state='cancelled',next_run_at=NULL WHERE id='active'"); err != nil {
		t.Fatal(err)
	}
	if err := insert("again", "active", "active", "2032-01-04 15:15Z"); err != nil {
		t.Fatalf("cancelled schedule still holds its name: %v", err)
	}
}
