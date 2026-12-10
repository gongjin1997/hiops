package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"

	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- from schedules_test.go ---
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
	r := httptest.NewRequest(method, httpx.LegacyPrefix+"/api/v1/environments/main"+path, bytes.NewReader(raw))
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
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := New(ctx, db, Options{AdminPassword: "fixture-password-for-schedule"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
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
			role := "operator"
			roleCode := "env_operator"
			if user == "viewer" {
				role = user
				roleCode = "env_viewer"
			}
			exec(`INSERT INTO iam_users(id,username,name,password_hash) VALUES($1,$1,$1,'fixture')`, user)
			exec(`INSERT INTO iam_memberships(project_id,user_id,role) VALUES('main',$1,$2)`, user, role)
			exec(`INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by) SELECT 'bind-env-main-'||$1,'user',$1,id,'environment','main','','test' FROM iam_roles WHERE code=$2`, user, roleCode)
		}
		exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,$2,clock_timestamp()+interval '1 hour')`, tokenDigest("schedule-fixture-"+user), user)
	}
	for i := 1; i <= 2; i++ {
		suffix := fmt.Sprint(i)
		body := []byte("fixture payload " + suffix)
		envExec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES($1,'main','main','release','package',$2,'fixture',$3,octet_length($4::bytea),'inline','inline://'||$1,'Release',$4::bytea)`, "artifact-"+suffix, suffix, releaseHash(body), body)
		exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES($1,'main',$1,'staging','fixture',$2)`, "node-"+suffix, tokenDigest(suffix))
	}
	envExec(`INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('settings','main','main','staging','staging','options','release',2)`)
	for i := 1; i <= 2; i++ {
		envExec(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('settings',$2,$1,convert_to($3,'UTF8'),'utf8')`, fmt.Sprint("config-", i), i, fmt.Sprint("x=", i))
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
		go func() { defer wg.Done(); errrs <- s.ExecuteDueSchedule(ctx, "main", once.ID, start.Add(time.Second)) }()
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
	if err := s.AdvanceFlow(ctx, "main", first.WorkflowRunID); err != nil {
		t.Fatal(err)
	}
	var actualArtifact, actualConfig, actualNode string
	if err := db.QueryRowContext(ctx, `SELECT r.artifact_id,r.config_version_id,t.node_id FROM flow_steps s JOIN release_records r ON r.id=s.release_id JOIN release_tasks t ON t.release_id=r.id WHERE s.project_id='main' AND s.run_id=$1`, first.WorkflowRunID).Scan(&actualArtifact, &actualConfig, &actualNode); err != nil {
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
	if err := s.ExecuteDueSchedule(ctx, "main", daily.ID, due); err != nil {
		t.Fatal(err)
	}
	a.request("GET", dailyPath, "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 0 || detail.Schedule.State != "paused" {
		t.Fatal("paused plan launched")
	}
	a.request("POST", dailyPath+"/resume", "initial-admin", "", nil, 200, nil)
	if err := s.ExecuteDueSchedule(ctx, "main", daily.ID, due); err != nil {
		t.Fatal(err)
	}
	a.request("GET", dailyPath, "viewer", "", nil, 200, &detail)
	if len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "skipped" || !detail.Occurrences[0].SkippedThrough.Equal(start.AddDate(0, 0, 3)) {
		t.Fatalf("missing coalesced missed history: %+v", detail)
	}

	in.Name, in.MissedPolicy = "revoked", "latest"
	var revoked scheduleRecord
	a.request("POST", "/schedules", "operator-a", "", in, 201, &revoked)
	exec(`DELETE FROM iam_memberships WHERE project_id='main' AND user_id='operator-a'`)
	exec(`DELETE FROM iam_bindings WHERE subject_type='user' AND subject_id='operator-a' AND scope_env_id='main'`)
	if err := s.ExecuteDueSchedule(ctx, "main", revoked.ID, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	revokedPath := "/schedules/" + revoked.ID
	a.request("GET", revokedPath, "viewer", "", nil, 200, &detail)
	if detail.Schedule.State != "paused" || len(detail.Occurrences) != 1 || detail.Occurrences[0].State != "blocked" || detail.Occurrences[0].WorkflowRunID != "" {
		t.Fatalf("permission check was bypassed: %+v", detail)
	}
	blocked := revokedPath + "/runs/" + detail.Occurrences[0].ID + "/replay"
	a.request("POST", blocked, "initial-admin", "", nil, 403, nil)
	exec(`INSERT INTO iam_memberships(project_id,user_id,role) VALUES('main','operator-a','operator')`)
	exec(`INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by) SELECT 'bind-env-main-operator-a-restore','user','operator-a',id,'environment','main','','test' FROM iam_roles WHERE code='env_operator'`)
	exec(`UPDATE env_apps SET restricted=true WHERE project_id='main' AND slug='demo'`)
	a.request("POST", blocked, "initial-admin", "", nil, 403, nil)
	exec(`INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by) SELECT 'bind-app-main-demo-op','user','operator-a',id,'application','main','demo','test' FROM iam_roles WHERE code='env_operator'`)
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
	exec(`CREATE TRIGGER schedule_test_interrupt BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION schedule_test_broken_audit()`)
	if err := s.ExecuteDueSchedule(ctx, "main", atomic.ID, start.Add(time.Second)); err == nil {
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
	exec(`DROP TRIGGER schedule_test_interrupt ON audit_env_events`)
	if err := s.ExecuteDueSchedule(ctx, "main", atomic.ID, start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flow_runs WHERE intent_key LIKE 'schedule:%'`).Scan(&runCount); err != nil || runCount != 4 {
		t.Fatalf("retry did not initiate one run: count=%d err=%v", runCount, err)
	}

	// A frozen historical fixture lets the real polling loop consume a due slot
	// without advancing the wall clock of the test container.
	dueSlot := now.UTC().Add(-2 * time.Minute).Truncate(time.Minute)
	exec(`INSERT INTO flow_schedules(project_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,timezone,local_start,missed_policy,state,next_run_at,fingerprint)
SELECT project_id,'actual-poller','actual poller',owner_id,template_id,revision,bindings,execution_spec,'once','UTC',$2,'latest','active',$3,fingerprint
FROM flow_schedules WHERE project_id='main' AND id=$1`, atomic.ID, dueSlot.Format(scheduleLocalLayout), dueSlot)
	pollCtx, stopPoll := context.WithTimeout(ctx, 5*time.Second)
	defer stopPoll()
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.RunSchedules(pollCtx) }()
	}
	var polled string
	for pollCtx.Err() == nil {
		if err := db.QueryRowContext(pollCtx, `SELECT state FROM flow_schedules WHERE project_id='main' AND id='actual-poller'`).Scan(&polled); err != nil || polled == "completed" {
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

// --- from concurrency_test.go ---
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
	defer s.Close()
	envDB := mainEnvDB(t, s)
	_, e = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('n','main','fixture','staging','local','test')`)
	if e != nil {
		t.Fatal(e)
	}
	_, e = envDB.Exec(`INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES('cfg','main','main','staging','staging','settings','release',1);
 INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('cfg',1,'v1',convert_to('old','UTF8'),'utf8')`)
	if e != nil {
		t.Fatal(e)
	}
	_, e = envDB.Exec("INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('art','main','main','release','software','1','file',$1,octet_length($2::bytea),'inline','inline://art','Release',$2::bytea)", tokenDigest("bytes"), []byte("bytes"))
	if e != nil {
		t.Fatal(e)
	}
	input := releaseInput{Name: "并发验证", Application: "service", Environment: "staging", ArtifactID: "art", ConfigVersionID: "v1", NodeIDs: []string{"n"}}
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
			id, fresh, e := s.CreateReleaseTransaction(ctx, "main", "initial-admin", "same-key", "same-digest", input)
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
	_, _, e = s.CreateReleaseTransaction(ctx, "main", "initial-admin", "same-key", "different", input)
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
		r, _ := http.NewRequest(method, api.URL+httpx.LegacyPrefix+"/api/v1"+p, bytes.NewReader(raw))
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
			code, _ := send("PUT", "/environments/main/configs/cfg", map[string]any{"expectedVersion": 1, "content": string(rune('a' + i))})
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
