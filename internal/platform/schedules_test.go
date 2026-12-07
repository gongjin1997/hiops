package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestScheduleCalendarDST(t *testing.T) {
	if _, err := newScheduleCalendar("once", "America/New_York", "2025-03-09T02:30"); err == nil {
		t.Fatal("accepted a nonexistent civil time")
	}
	calendar, err := newScheduleCalendar("daily", "America/New_York", "2025-03-08T02:30")
	if err != nil {
		t.Fatal(err)
	}
	first := calendar.nextAfter(time.Time{})
	if first.Format(time.RFC3339) != "2025-03-08T07:30:00Z" || calendar.nextAfter(first).Format(time.RFC3339) != "2025-03-10T06:30:00Z" {
		t.Fatal("spring gap was not skipped")
	}
	calendar, err = newScheduleCalendar("daily", "America/New_York", "2025-11-02T01:30")
	if err != nil {
		t.Fatal(err)
	}
	first = calendar.nextAfter(time.Time{})
	if first.Format(time.RFC3339) != "2025-11-02T05:30:00Z" || calendar.nextAfter(first).Format(time.RFC3339) != "2025-11-03T06:30:00Z" {
		t.Fatal("fall overlap was not resolved once at its earliest instant")
	}
	if _, err := newScheduleCalendar("daily", "Local", "2025-11-02T01:30"); err == nil {
		t.Fatal("accepted an environment-dependent clock")
	}
}

func TestScheduleMisfireWindow(t *testing.T) {
	c, err := newScheduleCalendar("daily", "Asia/Tokyo", "2028-01-01T10:00")
	if err != nil {
		t.Fatal(err)
	}
	first := c.nextAfter(time.Time{})
	last := first.AddDate(0, 0, 3)
	for _, tc := range []struct {
		name     string
		now      time.Time
		policy   string
		eligible time.Time
		through  time.Time
	}{
		{"grace inclusive", last.Add(time.Minute), "skip", last, last.AddDate(0, 0, -1)},
		{"all missed", last.Add(time.Minute + time.Second), "skip", time.Time{}, last},
		{"coalesced latest", last.Add(3 * time.Hour), "latest", last, last.AddDate(0, 0, -1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := c.due(first, tc.now, tc.policy)
			if !got.eligible.Equal(tc.eligible) || !got.skippedThrough.Equal(tc.through) || !got.next.Equal(last.AddDate(0, 0, 1)) {
				t.Fatalf("due=%+v", got)
			}
		})
	}
}

type scheduleTestHTTP struct {
	t   *testing.T
	mux http.Handler
}

func (a scheduleTestHTTP) request(method, path, user, key string, payload any, status int, result any) {
	a.t.Helper()
	var raw []byte
	if payload != nil {
		raw, _ = json.Marshal(payload)
	}
	r := httptest.NewRequest(method, "/liveops/api/v1/environments/main"+path, bytes.NewReader(raw))
	r.AddCookie(&http.Cookie{Name: "liveops_session", Value: "schedule-fixture-" + user})
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	a.mux.ServeHTTP(w, r)
	if w.Code != status {
		a.t.Fatalf("%s %s as %s returned %d, want %d: %s", method, path, user, w.Code, status, w.Body.String())
	}
	if result != nil {
		if err := json.Unmarshal(w.Body.Bytes(), result); err != nil {
			a.t.Fatalf("invalid JSON %s: %v", w.Body.String(), err)
		}
	}
}

func TestSchedulePostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL for isolated PostgreSQL integration")
	}
	db := freshIntegrationDB(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := New(ctx, db, Options{AdminPassword: "fixture-password-for-schedule"})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{"initial-admin", "operator-a", "operator-b", "viewer"} {
		if user != "initial-admin" {
			role := "operator"
			if user == "viewer" {
				role = user
			}
			exec(`INSERT INTO users(id,username,name,password_hash) VALUES($1,$1,$1,'fixture')`, user)
			exec(`INSERT INTO memberships(project_id,user_id,role) VALUES('main',$1,$2)`, user, role)
		}
		exec(`INSERT INTO sessions(token_hash,user_id,expires_at) VALUES($1,$2,clock_timestamp()+interval '1 hour')`, tokenDigest("schedule-fixture-"+user), user)
	}
	for i := 1; i <= 2; i++ {
		suffix := fmt.Sprint(i)
		body := []byte("fixture payload " + suffix)
		exec(`INSERT INTO artifacts(id,project_id,name,version,filename,sha256,body) VALUES($1,'main','package',$2,'fixture',$3,$4)`, "artifact-"+suffix, suffix, releaseHash(body), body)
		exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES($1,'main',$1,'staging','fixture',$2)`, "node-"+suffix, tokenDigest(suffix))
	}
	exec(`INSERT INTO config_sets(id,project_id,name,environment,current_version) VALUES('settings','main','options','staging',2)`)
	for i := 1; i <= 2; i++ {
		exec(`INSERT INTO config_versions(id,project_id,config_id,name,version,content,environment) VALUES($1,'main','settings','options',$2,$3,'staging')`, fmt.Sprint("config-", i), i, fmt.Sprint("x=", i))
	}
	exec(`INSERT INTO flow_templates(project_id,id,name,revision) VALUES('main','fixture','workflow fixture',2)`)
	spec := flowSpec{Name: "workflow fixture", Steps: []flowNode{{Key: "deploy", Kind: "deploy", After: []string{}, Release: &releaseInput{
		Name: "scheduled deploy", Application: "demo", Environment: "staging", ArtifactID: "artifact-1", ConfigVersionID: "config-1", NodeIDs: []string{"node-1"},
	}}, {Key: "review", Kind: "checkpoint", After: []string{"deploy"}}}}
	for rev := 1; rev <= 2; rev++ {
		if rev == 2 {
			spec.Steps[0].Release.Application = "revised"
		}
		raw, _ := json.Marshal(spec)
		exec(`INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('main','fixture',$1,$2)`, rev, string(raw))
	}
	exec(`INSERT INTO flow_templates(project_id,id,name,revision) VALUES('main','reject','unsafe scheduling',1)`)
	exec(`INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('main','reject',1,$1)`, `{"name":"unsafe scheduling","steps":[{"key":"change","kind":"change","after":[]}]}`)
	var now time.Time
	if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	start := now.UTC().Add(time.Hour).Truncate(time.Minute)
	artifact, config := "artifact-2", "config-2"
	in := scheduleInput{Name: "once", TemplateID: "fixture", Revision: 1, Kind: "once", Timezone: "UTC", LocalStart: start.Format(scheduleLocalLayout), MissedPolicy: "latest",
		Bindings: map[string]scheduleBinding{"deploy": {ArtifactID: &artifact, ConfigVersionID: &config, NodeIDs: []string{"node-2"}}}}
	a := scheduleTestHTTP{t, s.Handler(nil)}
	var once, same scheduleRecord
	a.request("POST", "/schedules", "operator-a", "once-key", in, 201, &once)
	a.request("POST", "/schedules", "operator-a", "once-key", in, 200, &same)
	if once.ID == "" || once.ID != same.ID || once.TemplateName != "workflow fixture" || once.NextRunAt == nil || !once.NextRunAt.Equal(start) {
		t.Fatalf("bad create/replay: %+v / %+v", once, same)
	}
	bad := in
	bad.Name, bad.TemplateID = "forbidden", "reject"
	bad.Bindings = nil
	a.request("POST", "/schedules", "operator-a", "", bad, 400, nil)
	bad = in
	bad.Name = "changed"
	a.request("POST", "/schedules", "operator-a", "once-key", bad, 409, nil)
	a.request("POST", "/schedules", "viewer", "", in, 403, nil)
	route := "/schedules/" + once.ID
	a.request("POST", route+"/pause", "operator-b", "", nil, 403, nil)
	var schedules []scheduleRecord
	a.request("GET", "/schedules", "viewer", "", nil, 200, &schedules)
	if len(schedules) != 1 || schedules[0].OwnerID != "operator-a" {
		t.Fatalf("wrong listing: %+v", schedules)
	}
	var wg sync.WaitGroup
	errrs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errrs <- s.executeDueSchedule(ctx, "main", once.ID, start.Add(time.Second)) }()
	}
	wg.Wait()
	close(errrs)
	for err := range errrs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var detail struct {
		Schedule    scheduleRecord
		Occurrences []scheduleOccurrence
	}
	a.request("GET", route, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "completed" || detail.Schedule.NextRunAt != nil || len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "started" {
		t.Fatalf("concurrent firing created inconsistent results: %+v", detail)
	}
	first := detail.Occurrences[0]
	var replay scheduleOccurrence
	a.request("POST", route+"/runs/"+first.ID+"/replay", "initial-admin", "", nil, 200, &replay)
	if replay.WorkflowRunID != first.WorkflowRunID {
		t.Fatal("replay cloned the work")
	}
	var flow struct {
		Run struct {
			Spec     flowSpec
			Revision int
		}
	}
	a.request("GET", "/workflows/runs/"+first.WorkflowRunID, "viewer", "", nil, 200, &flow)
	if flow.Run.Revision != 1 || flow.Run.Spec.Steps[0].Release.Application != "demo" || flow.Run.Spec.Steps[0].Release.ArtifactID != artifact {
		t.Fatalf("effective input not pinned: %+v", flow)
	}
	if err := s.advanceFlow(ctx, "main", first.WorkflowRunID); err != nil {
		t.Fatal(err)
	}
	var actualArtifact, actualConfig, actualNode string
	if err := db.QueryRowContext(ctx, `SELECT r.artifact_id,r.config_version_id,t.node_id FROM flow_steps s JOIN relay_releases r ON r.id=s.release_id JOIN relay_release_tasks t ON t.release_id=r.id WHERE s.project_id='main' AND s.run_id=$1`, first.WorkflowRunID).Scan(&actualArtifact, &actualConfig, &actualNode); err != nil {
		t.Fatal(err)
	}
	if actualArtifact != artifact || actualConfig != config || actualNode != "node-2" {
		t.Fatalf("node release used defaults: %s %s %s", actualArtifact, actualConfig, actualNode)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flow_runs SET execution_spec='{}'::jsonb WHERE project_id='main' AND id=$1`, first.WorkflowRunID); err == nil {
		t.Fatal("execution snapshot was mutable")
	}
	var manual, duplicate scheduleOccurrence
	a.request("POST", route+"/runs", "operator-a", "button", nil, 201, &manual)
	a.request("POST", route+"/runs", "operator-a", "button", nil, 200, &duplicate)
	if manual.WorkflowRunID == first.WorkflowRunID || manual.ID != duplicate.ID || manual.ScheduledAt != nil {
		t.Fatalf("bad manual idempotency: %+v / %+v", manual, duplicate)
	}
	a.request("POST", route+"/resume", "initial-admin", "", nil, 409, nil)

	in.Name, in.Kind, in.MissedPolicy = "missed", "daily", "skip"
	var daily scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &daily)
	dailyPath := "/schedules/" + daily.ID
	a.request("POST", dailyPath+"/pause", "operator-a", "", nil, 200, nil)
	due := start.AddDate(0, 0, 3).Add(2 * time.Minute)
	if err := s.executeDueSchedule(ctx, "main", daily.ID, due); err != nil {
		t.Fatal(err)
	}
	a.request("GET", dailyPath, "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 0 || detail.Schedule.State != "paused" {
		t.Fatal("paused plan launched")
	}
	a.request("POST", dailyPath+"/resume", "initial-admin", "", nil, 200, nil)
	if err := s.executeDueSchedule(ctx, "main", daily.ID, due); err != nil {
		t.Fatal(err)
	}
	a.request("GET", dailyPath, "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "skipped" || !detail.Occurrences[0].SkippedThrough.Equal(start.AddDate(0, 0, 3)) {
		t.Fatalf("missing coalesced missed history: %+v", detail)
	}

	in.Name, in.MissedPolicy = "revoked", "latest"
	var revoked scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &revoked)
	exec(`DELETE FROM memberships WHERE project_id='main' AND user_id='operator-a'`)
	if err := s.executeDueSchedule(ctx, "main", revoked.ID, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	revokedPath := "/schedules/" + revoked.ID
	a.request("GET", revokedPath, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "paused" || len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "blocked" || detail.Occurrences[0].WorkflowRunID != "" {
		t.Fatalf("permission check was bypassed: %+v", detail)
	}
	blocked := revokedPath + "/runs/" + detail.Occurrences[0].ID + "/replay"
	a.request("POST", blocked, "initial-admin", "", nil, 403, nil)
	exec(`INSERT INTO memberships(project_id,user_id,role) VALUES('main','operator-a','operator')`)
	exec(`UPDATE project_apps SET restricted=true WHERE project_id='main' AND slug='demo'`)
	a.request("POST", blocked, "initial-admin", "", nil, 403, nil)
	exec(`INSERT INTO app_deploy_grants(project_id,application,user_id) VALUES('main','demo','operator-a')`)
	a.request("POST", blocked, "initial-admin", "", nil, 200, &replay)
	if replay.State != "started" || replay.WorkflowRunID == "" || !strings.Contains(replay.BlockedReason, "不属于") {
		t.Fatalf("missing replay or previous blocker: %+v", replay)
	}
	a.request("POST", blocked, "initial-admin", "", nil, 200, &duplicate)
	if replay.WorkflowRunID != duplicate.WorkflowRunID {
		t.Fatal("replayed blocker produced another run")
	}

	in.Name, in.Kind = "atomic", "once"
	var atomic scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &atomic)
	exec(`CREATE FUNCTION schedule_test_broken_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='schedule.scheduled.started' THEN RAISE EXCEPTION 'test audit interrupted'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER schedule_test_interrupt BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION schedule_test_broken_audit()`)
	if err := s.executeDueSchedule(ctx, "main", atomic.ID, start.Add(time.Second)); err == nil {
		t.Fatal("expected audit transaction failure")
	}
	var runCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flow_runs WHERE intent_key LIKE 'schedule:%'`).Scan(&runCount); err != nil || runCount != 3 {
		t.Fatalf("partial run committed, count=%d err=%v", runCount, err)
	}
	a.request("GET", "/schedules/"+atomic.ID, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "active" || len(detail.Occurrences) != 0 {
		t.Fatalf("schedule cursor advanced after failed commit: %+v", detail)
	}
	exec(`DROP TRIGGER schedule_test_interrupt ON audit_events`)
	if err := s.executeDueSchedule(ctx, "main", atomic.ID, start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flow_runs WHERE intent_key LIKE 'schedule:%'`).Scan(&runCount); err != nil || runCount != 4 {
		t.Fatalf("retry did not initiate one run: count=%d err=%v", runCount, err)
	}

	// A frozen historical fixture lets the real polling loop consume a due slot
	// without advancing the wall clock of the test container.
	dueSlot := now.UTC().Add(-2 * time.Minute).Truncate(time.Minute)
	exec(`INSERT INTO project_schedules(project_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,timezone,local_start,missed_policy,state,next_run_at,fingerprint)
SELECT project_id,'actual-poller','actual poller',owner_id,template_id,revision,bindings,execution_spec,'once','UTC',$2,'latest','active',$3,fingerprint
FROM project_schedules WHERE project_id='main' AND id=$1`, atomic.ID, dueSlot.Format(scheduleLocalLayout), dueSlot)
	pollCtx, stopPoll := context.WithTimeout(ctx, 5*time.Second)
	defer stopPoll()
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.RunSchedules(pollCtx) }()
	}
	var polled string
	for pollCtx.Err() == nil {
		if err := db.QueryRowContext(pollCtx, `SELECT state FROM project_schedules WHERE project_id='main' AND id='actual-poller'`).Scan(&polled); err != nil || polled == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopPoll()
	wg.Wait()
	if polled != "completed" {
		t.Fatalf("real polling loop never handled the due slot: %q", polled)
	}
	a.request("GET", "/schedules/actual-poller", "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 1 || detail.Occurrences[0].WorkflowRunID == "" || !detail.Occurrences[0].ScheduledAt.Equal(dueSlot) {
		t.Fatalf("poll results duplicated or changed their source slot: %+v", detail)
	}
}
