package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/deploy/flow"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/testkit"

	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type scheduleTestHTTP struct {
	t   *testing.T
	ctx context.Context
	mux http.Handler
}

func (a scheduleTestHTTP) request(method, path, user, key string, payload any, status int, result any) {
	a.t.Helper()
	var raw []byte
	if payload != nil {
		raw, _ = json.Marshal(payload)
	}
	r := httptest.NewRequestWithContext(a.ctx, method, httpx.APIV1Prefix+"/environments/main"+path, bytes.NewReader(raw))
	r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "schedule-fixture-" + user})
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
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL for isolated PostgreSQL integration")
	}
	db := freshIntegrationDB(t, dsn)
	s, err := New(t.Context(), db, Options{AdminPassword: "fixture-password-for-schedule"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Envs.Close()
	envDB := mainEnvDB(t, s)
	// 建库和启动服务不占用调度测试的时间。HTTP 操作和直接推进共用同一截止时间。
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	envExec := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{"initial-admin", "operator-a", "operator-b", "viewer"} {
		if user != "initial-admin" {
			level := perm.LevelOperate
			if user == "viewer" {
				level = perm.LevelRead
			}
			exec(`INSERT INTO iam_users(id,username,name,password_hash) VALUES($1,$1,$1,'fixture')`, user)
			setTestEnvLevel(t, db, "main", user, level)
		}
		exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,$2,clock_timestamp()+interval '1 hour')`, tokenDigest("schedule-fixture-"+user), user)
	}
	for i := 1; i <= 2; i++ {
		suffix := fmt.Sprint(i)
		body := []byte("fixture payload " + suffix)
		testkit.SeedArtifact(t, envDB, testkit.Artifact{ID: "artifact-" + suffix, Env: "main", Name: "package", Version: suffix, Filename: "fixture", Content: body})
		exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES($1,'main',$1,'fixture',$2)`, "node-"+suffix, tokenDigest(suffix))
	}
	envExec(`INSERT INTO config_files(id,file_name,current_version) VALUES('settings','options',2)`)
	for i := 1; i <= 2; i++ {
		envExec(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('settings',$2,$1,convert_to($3,'UTF8'),'utf8')`, fmt.Sprint("config-", i), i, fmt.Sprint("x=", i))
	}
	exec(`INSERT INTO flow_templates(environment_id,id,name,revision) VALUES('main','fixture','workflow fixture',2)`)
	spec := flowSpec{Name: "workflow fixture", Steps: []flowNode{{Key: "deploy", Kind: "deploy", After: []string{}, Release: &releaseInput{
		Name: "scheduled deploy", Application: "demo", ArtifactID: "artifact-1", ConfigVersionID: "config-1", NodeIDs: []string{"node-1"},
	}}, {Key: "review", Kind: "checkpoint", After: []string{"deploy"}}}}
	for rev := 1; rev <= 2; rev++ {
		if rev == 2 {
			spec.Steps[0].Release.Application = "revised"
		}
		raw, _ := json.Marshal(spec)
		exec(`INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES('main','fixture',$1,$2)`, rev, string(raw))
	}
	exec(`INSERT INTO flow_templates(environment_id,id,name,revision) VALUES('main','reject','unsafe scheduling',1)`)
	exec(`INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES('main','reject',1,$1)`, `{"name":"unsafe scheduling","steps":[{"key":"change","kind":"change","after":[]}]}`)
	var now time.Time
	if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	start := now.UTC().Add(time.Hour).Truncate(time.Minute)
	artifact, config := "artifact-2", "config-2"
	in := scheduleInput{Name: "once", TemplateID: "fixture", Revision: 1, Kind: "once", Timezone: "UTC", LocalStart: start.Format(scheduleLocalLayout), MissedPolicy: "latest",
		Bindings: map[string]scheduleBinding{"deploy": {ArtifactID: &artifact, ConfigVersionID: &config, NodeIDs: []string{"node-2"}}}}
	a := scheduleTestHTTP{t: t, ctx: ctx, mux: s.Handler(nil)}
	var once, same scheduleRecord
	a.request("POST", "/schedules", "operator-a", "once-key", in, 201, &once)
	a.request("POST", "/schedules", "operator-a", "once-key", in, 200, &same)
	if once.ID == "" || once.ID != same.ID || once.TemplateName != "workflow fixture" || once.NextRunAt == nil || !once.NextRunAt.Equal(start) {
		t.Fatalf("bad create/replay: %+v / %+v", once, same)
	}
	bad := in
	bad.Name, bad.TemplateID = "forbidden", "reject"
	bad.Bindings = nil
	a.request("POST", "/schedules", "operator-a", "", bad, 422, nil)
	bad = in
	bad.Name = "changed"
	a.request("POST", "/schedules", "operator-a", "once-key", bad, 409, nil)
	a.request("POST", "/schedules", "viewer", "", in, 403, nil)
	route := "/schedules/" + once.ID
	a.request("POST", route+"/pause", "operator-b", "", nil, 403, nil)
	var schedules flow.SchedulePage
	a.request("GET", "/schedules", "viewer", "", nil, 200, &schedules)
	if schedules.Total != 1 || len(schedules.Items) != 1 || schedules.Items[0].ID != once.ID || schedules.Items[0].OwnerID != "operator-a" {
		t.Fatalf("wrong listing: %+v", schedules)
	}
	var wg sync.WaitGroup
	errrs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errrs <- s.FlowService().ExecuteDueSchedule(ctx, "main", once.ID, start.Add(time.Second))
		}()
	}
	wg.Wait()
	close(errrs)
	for err := range errrs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var detail flow.ScheduleDetailPage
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
	var started flow.WorkflowRunDetail
	a.request("GET", "/workflows/runs/"+first.WorkflowRunID, "viewer", "", nil, 200, &started)
	if started.Run.Revision != 1 || started.Run.Spec.Steps[0].Release.Application != "demo" || started.Run.Spec.Steps[0].Release.ArtifactID != artifact {
		t.Fatalf("effective input not pinned: %+v", started)
	}
	if err := s.FlowService().AdvanceFlow(ctx, "main", first.WorkflowRunID); err != nil {
		t.Fatal(err)
	}
	var actualArtifact, actualConfig, actualNode string
	if err := db.QueryRowContext(ctx, `SELECT r.artifact_id,r.config_version_id,t.node_id FROM flow_steps s JOIN release_records r ON r.id=s.release_id JOIN release_tasks t ON t.release_id=r.id WHERE s.environment_id='main' AND s.run_id=$1`, first.WorkflowRunID).Scan(&actualArtifact, &actualConfig, &actualNode); err != nil {
		t.Fatal(err)
	}
	if actualArtifact != artifact || actualConfig != config || actualNode != "node-2" {
		t.Fatalf("node release used defaults: %s %s %s", actualArtifact, actualConfig, actualNode)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flow_runs SET execution_spec='{}'::jsonb WHERE environment_id='main' AND id=$1`, first.WorkflowRunID); err == nil {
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
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", daily.ID, due); err != nil {
		t.Fatal(err)
	}
	a.request("GET", dailyPath, "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 0 || detail.Schedule.State != "paused" {
		t.Fatal("paused plan launched")
	}
	a.request("POST", dailyPath+"/resume", "initial-admin", "", nil, 200, nil)
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", daily.ID, due); err != nil {
		t.Fatal(err)
	}
	a.request("GET", dailyPath, "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "skipped" || !detail.Occurrences[0].SkippedThrough.Equal(start.AddDate(0, 0, 3)) {
		t.Fatalf("missing coalesced missed history: %+v", detail)
	}

	in.Name, in.MissedPolicy = "revoked", "latest"
	var revoked scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &revoked)
	setTestEnvLevel(t, db, "main", "operator-a", perm.LevelNone)
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", revoked.ID, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	revokedPath := "/schedules/" + revoked.ID
	a.request("GET", revokedPath, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "paused" || len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "blocked" || detail.Occurrences[0].WorkflowRunID != "" {
		t.Fatalf("permission check was bypassed: %+v", detail)
	}
	blocked := revokedPath + "/runs/" + detail.Occurrences[0].ID + "/replay"
	a.request("POST", blocked, "initial-admin", "", nil, 403, nil)
	setTestEnvLevel(t, db, "main", "operator-a", perm.LevelOperate)
	a.request("POST", blocked, "initial-admin", "", nil, 200, &replay)
	if replay.State != "started" || replay.WorkflowRunID == "" || !strings.Contains(replay.BlockedReason, "不属于") {
		t.Fatalf("missing replay or previous blocker: %+v", replay)
	}
	a.request("POST", blocked, "initial-admin", "", nil, 200, &duplicate)
	if replay.WorkflowRunID != duplicate.WorkflowRunID {
		t.Fatal("replayed blocker produced another run")
	}

	// R-09: while the plan's last run is still going, the next slot is skipped and the
	// plan stays active; a slot blocked by an unusable node does not pause the plan.
	in.Name, in.Kind, in.MissedPolicy = "overlap", "daily", "latest"
	var overlap scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &overlap)
	overlapPath := "/schedules/" + overlap.ID
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", overlap.ID, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", overlap.ID, start.AddDate(0, 0, 1).Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	a.request("GET", overlapPath, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "active" || len(detail.Occurrences) != 2 {
		t.Fatalf("overlapping slot handling: %+v", detail)
	}
	states := map[string]string{}
	for _, o := range detail.Occurrences {
		states[o.State] = o.Reason
	}
	if _, ok := states["started"]; !ok || !strings.Contains(states["skipped"], "上一次运行尚未结束") {
		t.Fatalf("second slot should be skipped while the first run is going: %+v", detail.Occurrences)
	}
	in.Name = "offline"
	var offline scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &offline)
	exec(`UPDATE node_agents SET disabled_at=now() WHERE id='node-2'`)
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", offline.ID, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	a.request("GET", "/schedules/"+offline.ID, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "active" || len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "blocked" {
		t.Fatalf("a node problem should block the slot but keep the plan active: %+v", detail)
	}
	exec(`UPDATE node_agents SET disabled_at=NULL WHERE id='node-2'`)

	// 维护只读期间到点的那一次跳过，计划保持启用，维护结束后照常启动。
	in.Name = "maintenance"
	var maintained scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &maintained)
	exec(`UPDATE env_environments SET maintenance_readonly=true WHERE id='main'`)
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", maintained.ID, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE env_environments SET maintenance_readonly=false WHERE id='main'`)
	a.request("GET", "/schedules/"+maintained.ID, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "active" || len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "skipped" ||
		!strings.Contains(detail.Occurrences[0].Reason, "维护") {
		t.Fatalf("a slot due during maintenance: %+v", detail)
	}
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", maintained.ID, start.AddDate(0, 0, 1).Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	a.request("GET", "/schedules/"+maintained.ID, "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 2 || !slices.ContainsFunc(detail.Occurrences, func(o scheduleOccurrence) bool { return o.State == "started" }) {
		t.Fatalf("the plan did not go on after maintenance: %+v", detail)
	}

	// R-08: a run started by hand can override a deploy step for this run only.
	var manualRun struct{ ID string }
	a.request("POST", "/workflows/runs", "operator-a", "manual-bind", map[string]any{"template": "fixture", "revision": 1,
		"bindings": map[string]any{"deploy": map[string]any{"nodeIds": []string{"node-2"}}}}, 201, &manualRun)
	var manualFlow struct{ Run struct{ Spec flowSpec } }
	a.request("GET", "/workflows/runs/"+manualRun.ID, "viewer", "", nil, 200, &manualFlow)
	if nodes := manualFlow.Run.Spec.Steps[0].Release.NodeIDs; len(nodes) != 1 || nodes[0] != "node-2" {
		t.Fatalf("manual run did not take the bound nodes: %+v", manualFlow.Run.Spec.Steps[0].Release)
	}
	a.request("POST", "/workflows/runs", "operator-a", "manual-bad", map[string]any{"template": "fixture", "revision": 1,
		"bindings": map[string]any{"review": map[string]any{"nodeIds": []string{"node-2"}}}}, 422, nil)

	// R-08: editing a schedule replaces it under the same name; the old one keeps its history.
	edit := in
	edit.Name, edit.MissedPolicy = "overlap", "skip"
	edit.LocalStart = start.Add(-48 * time.Hour).Format(scheduleLocalLayout)
	var edited scheduleRecord
	a.request("PUT", overlapPath, "operator-a", "", edit, 200, &edited)
	if edited.ID == overlap.ID || edited.Name != "overlap" || edited.State != "active" || edited.NextRunAt == nil {
		t.Fatalf("edited schedule: %+v", edited)
	}
	a.request("GET", overlapPath, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "cancelled" || len(detail.Occurrences) != 2 {
		t.Fatalf("old schedule after edit: %+v", detail)
	}
	a.request("PUT", overlapPath, "operator-a", "", edit, 409, nil)

	// The run the old plan started is still going, so the edited plan's first
	// slot is skipped too: the overlap guard follows the plan across edits.
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", edited.ID, *edited.NextRunAt); err != nil {
		t.Fatal(err)
	}
	editedPath := "/schedules/" + edited.ID
	a.request("GET", editedPath, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "active" || len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "skipped" ||
		!strings.Contains(detail.Occurrences[0].Reason, "上一次运行尚未结束") {
		t.Fatalf("edited plan overlapped the old plan's run: %+v", detail)
	}

	// Editing a paused plan keeps it paused, and it does not fire until resumed.
	a.request("POST", editedPath+"/pause", "operator-a", "", nil, 200, nil)
	var editedPaused scheduleRecord
	a.request("PUT", editedPath, "operator-a", "", edit, 200, &editedPaused)
	if editedPaused.ID == edited.ID || editedPaused.State != "paused" || editedPaused.NextRunAt == nil {
		t.Fatalf("editing a paused plan resumed it: %+v", editedPaused)
	}
	pausedPath := "/schedules/" + editedPaused.ID
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", editedPaused.ID, *editedPaused.NextRunAt); err != nil {
		t.Fatal(err)
	}
	a.request("GET", pausedPath, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "paused" || len(detail.Occurrences) != 0 {
		t.Fatalf("paused plan fired after an edit: %+v", detail)
	}
	// After two edits the guard still sees the first plan's run once resumed.
	a.request("POST", pausedPath+"/resume", "operator-a", "", nil, 200, nil)
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", editedPaused.ID, *editedPaused.NextRunAt); err != nil {
		t.Fatal(err)
	}
	a.request("GET", pausedPath, "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "skipped" {
		t.Fatalf("second edit lost the overlap guard: %+v", detail)
	}

	in.Name, in.Kind = "atomic", "once"
	var atomic scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &atomic)
	exec(`CREATE FUNCTION schedule_test_broken_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action='schedule.scheduled.started' THEN RAISE EXCEPTION 'test audit interrupted'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER schedule_test_interrupt BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION schedule_test_broken_audit()`)
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", atomic.ID, start.Add(time.Second)); err == nil {
		t.Fatal("expected audit transaction failure")
	}
	var runCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flow_runs WHERE intent_key LIKE 'schedule:%'`).Scan(&runCount); err != nil || runCount != 5 { // includes the R-09 overlap run and the run after maintenance
		t.Fatalf("partial run committed, count=%d err=%v", runCount, err)
	}
	a.request("GET", "/schedules/"+atomic.ID, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "active" || len(detail.Occurrences) != 0 {
		t.Fatalf("schedule cursor advanced after failed commit: %+v", detail)
	}
	exec(`DROP TRIGGER schedule_test_interrupt ON audit_env_events`)
	if err := s.FlowService().ExecuteDueSchedule(ctx, "main", atomic.ID, start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flow_runs WHERE intent_key LIKE 'schedule:%'`).Scan(&runCount); err != nil || runCount != 6 {
		t.Fatalf("retry did not initiate one run: count=%d err=%v", runCount, err)
	}

	// A frozen historical fixture lets the real polling loop consume a due slot
	// without advancing the wall clock of the test container.
	dueSlot := now.UTC().Add(-2 * time.Minute).Truncate(time.Minute)
	exec(`INSERT INTO flow_schedules(environment_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,timezone,local_start,missed_policy,state,next_run_at,fingerprint)
SELECT environment_id,'actual-poller','actual poller',owner_id,template_id,revision,bindings,execution_spec,'once','UTC',$2,'latest','active',$3,fingerprint
FROM flow_schedules WHERE environment_id='main' AND id=$1`, atomic.ID, dueSlot.Format(scheduleLocalLayout), dueSlot)
	pollCtx, stopPoll := context.WithTimeout(ctx, 5*time.Second)
	defer stopPoll()
	// Two concurrent scheduler handlers race on the same due slot (R-14: the
	// unified scheduler is the only trigger path left).
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for pollCtx.Err() == nil {
				if err := s.FlowService().ExecuteDueSchedule(pollCtx, "main", "actual-poller", time.Time{}); err != nil || pollCtx.Err() != nil {
					return
				}
				var state string
				if db.QueryRowContext(pollCtx, `SELECT state FROM flow_schedules WHERE environment_id='main' AND id='actual-poller'`).Scan(&state) != nil || state == "completed" {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
	}
	var polled string
	for pollCtx.Err() == nil {
		if err := db.QueryRowContext(pollCtx, `SELECT state FROM flow_schedules WHERE environment_id='main' AND id='actual-poller'`).Scan(&polled); err != nil || polled == "completed" {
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

func TestSimultaneousReleaseAndConfigWriters(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, e := New(ctx, db, Options{AdminPassword: "isolation-test-password"})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Envs.Close()
	envDB := mainEnvDB(t, s)
	_, e = db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES('n','main','fixture','local','test')`)
	if e != nil {
		t.Fatal(e)
	}
	_, e = envDB.Exec(`INSERT INTO config_files(id,file_name,current_version) VALUES('cfg','settings',1);
 INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('cfg',1,'v1',convert_to('old','UTF8'),'utf8')`)
	if e != nil {
		t.Fatal(e)
	}
	testkit.SeedArtifact(t, envDB, testkit.Artifact{ID: "art", Env: "main", Name: "software", Version: "1", Filename: "file", Content: []byte("bytes")})
	input := releaseInput{Name: "并发验证", Application: "service", ArtifactID: "art", ConfigVersionID: "v1", NodeIDs: []string{"n"}}
	const n = 16
	start := make(chan struct{})
	type result struct {
		id      string
		created bool
		err     error
	}
	results := make(chan result, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			id, fresh, e := s.ReleaseService().CreateReleaseTransaction(ctx, "main", "initial-admin", "same-key", "same-digest", input)
			results <- result{id, fresh, e}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	unique := map[string]bool{}
	fresh := 0
	for v := range results {
		if v.err != nil {
			t.Fatal(v.err)
		}
		unique[v.id] = true
		if v.created {
			fresh++
		}
	}
	if len(unique) != 1 || fresh != 1 {
		t.Fatalf("releases=%d first acceptances=%d", len(unique), fresh)
	}
	_, _, e = s.ReleaseService().CreateReleaseTransaction(ctx, "main", "initial-admin", "same-key", "different", input)
	var conflict *releaseError
	if !errors.As(e, &conflict) || conflict.Status != 409 {
		t.Fatalf("unexpected replay %v", e)
	}
	api := httptest.NewServer(s.Handler(nil))
	defer api.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	send := func(method, p string, v any) (int, error) {
		raw, _ := json.Marshal(v)
		r, _ := http.NewRequest(method, api.URL+httpx.APIV1Prefix+p, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		attachTestCSRF(client, r)
		resp, e := client.Do(r)
		if e != nil {
			return 0, e
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	if code, e := send("POST", "/login", map[string]string{"username": "admin", "password": "isolation-test-password"}); e != nil || code != 200 {
		t.Fatal(code, e)
	}
	start = make(chan struct{})
	codes := make(chan int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			code, _ := send("PUT", "/environments/main/config-center/files/cfg", map[string]any{"expectedVersion": 1, "content": string(rune('a' + i))})
			codes <- code
		}(i)
	}
	close(start)
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for c := range codes {
		counts[c]++
	}
	if counts[200] != 1 || counts[409] != n-1 {
		t.Fatalf("version arbitration: %v", counts)
	}
	var versions, taskCount int
	if e = envDB.QueryRow("SELECT (SELECT count(*) FROM config_file_revisions WHERE file_id='cfg'),(SELECT count(*) FROM release_tasks)").Scan(&versions, &taskCount); e != nil || versions != 2 || taskCount != 1 {
		t.Fatalf("versions=%d tasks=%d: %v", versions, taskCount, e)
	}
}

// TestZ6ProductionConfirmAcrossAllExecutionEndpointsPostgres verifies 任务书 Z6 across ALL 2.2
// execution endpoints: in a production environment, omitting or mismatching confirmEnvironment
// returns HTTP 422 with code="production_confirm_required"; matching confirmEnvironment == env.Name
// passes the guard; non-production environments do not require confirmEnvironment.
func TestZ6ProductionConfirmAcrossAllExecutionEndpointsPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{
		Delivery: delivwire.Options{CredentialKey: strings.Repeat("66", 32)},
	})
	admin := loginProjectionUser(t, h, "admin")

	createEnv := func(name, class string) string {
		var env struct {
			ID string `json:"id"`
		}
		identityRequest(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
			"name":  name,
			"class": class,
		}, admin, http.StatusCreated, &env)
		if env.ID == "" {
			t.Fatalf("failed to create env %s", name)
		}
		return env.ID
	}
	const prodName = "核心生产环境"
	const stgName = "预发演练环境"
	prodID := createEnv(prodName, "production")
	stgID := createEnv(stgName, "staging")

	// Seed minimal stack records in both env schemas so handleStackAction reaches the Z6 check cleanly.
	for _, eid := range []string{prodID, stgID} {
		envDB, err := s.Envs.Open(t.Context(), eid)
		if err != nil {
			t.Fatalf("open env %s: %v", eid, err)
		}
		if _, err := envDB.Exec(`WITH run AS (
 INSERT INTO exec_runs(id,environment_id,kind,source_ref,actor,status,inputs_json)
 VALUES('run-'||$1::text,$1,'template','tpl-z6','admin','failed',
        '{"templateId":"tpl-z6","templateVersion":"one","templateRevision":"r1"}')
 RETURNING id,actor,source_ref,inputs_json)
 INSERT INTO deploy_stacks(id,name,template_id,template_version,template_revision,execution_run_id,created_by,created_at)
 SELECT 'stk-z6','stk-z6',source_ref,inputs_json->>'templateVersion',inputs_json->>'templateRevision',id,actor,now() FROM run`, eid); err != nil {
			t.Fatal(err)
		}
	}

	type endpointCase struct {
		name      string
		pathFn    func(envID string) string
		baseBody  map[string]any
		headersFn func() map[string]string
	}
	endpoints := []endpointCase{
		{
			name:     "execution.create",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/executions" },
			baseBody: map[string]any{"kind": "template", "name": "执行确认", "steps": []map[string]string{{"stepKey": "start", "executorType": "startStep"}}},
		},
		{
			name:     "execution.retry",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/executions/run-z6/actions/retry" },
			baseBody: map[string]any{"rationale": "确认后重试"},
		},
		{
			name:     "delivery.start",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/delivery/projects/proj-z6/actions/start" },
			baseBody: map[string]any{},
		},
		{
			name:     "delivery.retry",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/delivery/projects/proj-z6/actions/retry" },
			baseBody: map[string]any{},
		},
		{
			name:   "ops.commands",
			pathFn: func(e string) string { return "/api/v1/environments/" + e + "/ops/commands" },
			baseBody: map[string]any{
				"name": "z6-cmd", "hosts": []string{"h1"}, "scriptId": "z6", "scriptName": "z6", "scriptDigest": strings.Repeat("a", 64), "scriptType": "shell",
			},
			headersFn: func() map[string]string { return map[string]string{"Idempotency-Key": "z6-command"} },
		},
		{
			name:   "ops.file-dispatch",
			pathFn: func(e string) string { return "/api/v1/environments/" + e + "/ops/file-dispatch" },
			baseBody: map[string]any{
				"name": "z6-file", "hosts": []string{"h1"}, "path": "/tmp/z6.txt", "content": "ok",
			},
			headersFn: func() map[string]string { return map[string]string{"Idempotency-Key": "z6-file"} },
		},
		{
			name:     "deploy.stacks.create",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/deploy/stacks" },
			baseBody: map[string]any{"name": "z6-stack", "templateId": "tpl-z6"},
		},
		{
			name:     "deploy.stacks.retry",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/deploy/stacks/stk-z6/actions/retry" },
			baseBody: map[string]any{"rationale": "z6-retry"},
		},
		{
			name: "deploy.stackops.run",
			pathFn: func(e string) string {
				return "/api/v1/environments/" + e + "/deploy/stacks/stk-z6/ops/commands/restart/run"
			},
			baseBody: map[string]any{},
		},
		{
			name:   "release.create",
			pathFn: func(e string) string { return "/api/v1/environments/" + e + "/releases" },
			baseBody: map[string]any{
				"name": "z6-rel", "application": "pay-svc",
				"artifactId": "art-z6", "configVersionId": "cfg-z6", "nodeIds": []string{"node-z6"},
			},
		},
		{
			name:     "release.retry",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/releases/rel-z6/retry" },
			baseBody: map[string]any{},
		},
		{
			name:     "release.rollback",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/releases/rel-z6/rollback" },
			baseBody: map[string]any{},
		},
		{
			name:      "flow.runs.create",
			pathFn:    func(e string) string { return "/api/v1/environments/" + e + "/workflows/runs" },
			baseBody:  map[string]any{"template": "ft-z6", "revision": 1},
			headersFn: func() map[string]string { return map[string]string{"Idempotency-Key": "z6-flow-key"} },
		},
		{
			name:     "flow.runs.retry",
			pathFn:   func(e string) string { return "/api/v1/environments/" + e + "/workflows/runs/run-z6/actions/retry" },
			baseBody: map[string]any{"key": "step1", "reason": "生产确认校验测试"},
		},
	}

	call := func(path string, body map[string]any, headers map[string]string) (int, string, string) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(admin)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var parsed struct {
			Error httpx.ErrorBody `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
		return rec.Code, parsed.Error.Code, parsed.Error.Message
	}

	cloneWith := func(base map[string]any, confirm string) map[string]any {
		cp := make(map[string]any, len(base)+1)
		for k, v := range base {
			cp[k] = v
		}
		if confirm != "" {
			cp["confirmEnvironment"] = confirm
		}
		return cp
	}

	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			var hdrs map[string]string
			if ep.headersFn != nil {
				hdrs = ep.headersFn()
			}
			// 1. Production + missing confirmEnvironment -> 422 production_confirm_required
			code, errCode, msg := call(ep.pathFn(prodID), cloneWith(ep.baseBody, ""), hdrs)
			if code != http.StatusUnprocessableEntity || errCode != httpx.ErrCodeProductionConfirmRequired || !strings.Contains(msg, prodName) {
				t.Fatalf("prod missing confirm: got HTTP %d code=%q msg=%q", code, errCode, msg)
			}
			// 2. Production + wrong confirmEnvironment -> 422 production_confirm_required
			code, errCode, msg = call(ep.pathFn(prodID), cloneWith(ep.baseBody, "错误的环境名"), hdrs)
			if code != http.StatusUnprocessableEntity || errCode != httpx.ErrCodeProductionConfirmRequired {
				t.Fatalf("prod wrong confirm: got HTTP %d code=%q msg=%q", code, errCode, msg)
			}
			// 3. Production + exact confirmEnvironment -> passes Z6 guard (NOT production_confirm_required!)
			code, errCode, msg = call(ep.pathFn(prodID), cloneWith(ep.baseBody, prodName), hdrs)
			if errCode == httpx.ErrCodeProductionConfirmRequired {
				t.Fatalf("prod exact confirm should pass Z6 guard, still got %d %q %q", code, errCode, msg)
			}
			// 4. Staging + missing confirmEnvironment -> passes Z6 guard without confirmation!
			code, errCode, msg = call(ep.pathFn(stgID), cloneWith(ep.baseBody, ""), hdrs)
			if errCode == httpx.ErrCodeProductionConfirmRequired {
				t.Fatalf("staging without confirm should pass Z6 guard, got %d %q %q", code, errCode, msg)
			}
		})
	}
}

func TestReleaseDeploymentFiltersPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	c := loginProjectionUser(t, h, "admin")
	_, err := s.DB.Exec(`INSERT INTO env_apps(environment_id,slug,name) VALUES('main','demo','demo'),('main','peer','peer') ON CONFLICT DO NOTHING;
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,requested_by,created_at)
 SELECT 'r-'||i,'main','样例'||i,CASE WHEN i=2 THEN 'peer' ELSE 'demo' END,'item','catalog','1','sample',repeat('a',64),13,'config',repeat('b',64),CASE WHEN i IN (3,5) THEN 'succeeded' ELSE 'failed' END,'initial-admin',now() FROM generate_series(1,5)i;
 INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 SELECT 'list-n'||i,'main','host-'||i,'fixture',lpad(i::text,64,'0') FROM generate_series(1,2)i;
 INSERT INTO release_tasks(id,release_id,node_id,node_name,status,message)
 SELECT 'list-t'||i,'r-4','list-n'||i,'host-'||i,'failed','节点详情只在单条发布中读取' FROM generate_series(1,2)i`)
	if err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/environments/main/deploy/records"
	const filter = "?application=demo&status=failed&limit=1&q="
	type page struct {
		Items []struct {
			ID                                                string
			NodeCount                                         int
			Nodes, Events, ArtifactID, MaxConcurrentDownloads json.RawMessage
		}
		NextCursor string
	}
	get := func(suffix string) page {
		t.Helper()
		var p page
		identityRequest(t, h, "GET", base+suffix, nil, c, 200, &p)
		return p
	}
	q := filter + url.QueryEscape("样例")
	p := get(q)
	if len(p.Items) != 1 || p.Items[0].ID != "r-4" || p.NextCursor == "" {
		t.Fatal("first page")
	}
	last := get(q + "&before=" + url.QueryEscape(p.NextCursor))
	if len(last.Items) != 1 || last.Items[0].ID != "r-1" || last.NextCursor != "" {
		t.Fatal("tail")
	}
	if len(get("?application=peer").Items) != 1 || len(get("?application=missing").Items) != 0 {
		t.Fatal("exact filters")
	}
	row := p.Items[0]
	if row.NodeCount != 2 || last.Items[0].NodeCount != 0 || row.Nodes != nil || row.Events != nil || row.ArtifactID != nil || row.MaxConcurrentDownloads != nil {
		t.Fatalf("want only per-release summary, got %+v", row)
	}
	if full := get(""); len(full.Items) != 5 || full.NextCursor != "" {
		t.Fatalf("unfiltered page: %+v", full)
	}
	var detail releaseRecord
	identityRequest(t, h, "GET", "/api/v1/environments/main/releases/r-4", nil, c, 200, &detail)
	if detail.NodeCount != 2 || len(detail.Nodes) != 2 || detail.Nodes[0].ID != "list-t1" || detail.Nodes[1].ID != "list-t2" || detail.Events == nil || detail.ArtifactID != "item" {
		t.Fatalf("release detail: %+v", detail)
	}
	for _, bad := range []string{"?q=%zz", "?q=%ff", "?q=%00", "?state=failed", "?pageSize=2", "?cursor=last", "?application=a&application=b", "?application=bad%2Fvalue", "?status=failed&status=queued", "?q=x&q=y", "?before=&before=x", "?limit=1&limit=2", "?before=bad", "?limit=201"} {
		identityRequest(t, h, "GET", base+bad, nil, c, 400, nil)
	}
}
