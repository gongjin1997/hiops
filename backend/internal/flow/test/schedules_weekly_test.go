package flow_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/flow"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/outbound"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

type weeklyAPI struct {
	server  *app.Server
	handler http.Handler
}

func newWeeklyAPI(t *testing.T) weeklyAPI {
	t.Helper()
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("set " + testkit.DatabaseEnv + " to run PostgreSQL tests")
	}
	// New also creates an environment schema, which FreshDB cleans up.
	db := testkit.FreshDB(t, dsn)
	ctx := t.Context()
	s, err := app.New(ctx, db, app.Options{AdminPassword: store.UID(), EnvironmentDSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.Close()
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for user, level := range map[string]perm.Level{"operator": perm.LevelOperate, "viewer": perm.LevelRead} {
		if _, err := tx.ExecContext(ctx, "INSERT INTO iam_users(id,username,name,password_hash) VALUES($1,$1,$1,'fixture')", user); err != nil {
			t.Fatal(err)
		}
		if err := iam.SetUserEnvLevelTx(ctx, tx, "main", user, level); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO iam_sessions(token_hash,user_id,expires_at)
 VALUES($1,$2,clock_timestamp()+interval '1 hour')`, store.TokenDigest("weekly-fixture-"+user), user); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return weeklyAPI{server: s, handler: s.Handler(nil)}
}

func (a weeklyAPI) request(t *testing.T, method, path, user, key string, body any, status int, out any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/environments/main"+path, &buf)
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "weekly-fixture-" + user})
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	a.handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s as %s returned %d, want %d: %s", method, path, user, w.Code, status, w.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}

func (a weeklyAPI) detail(t *testing.T, id string, next time.Time, count int) []flow.ScheduleOccurrence {
	t.Helper()
	var got struct {
		Schedule    flow.ScheduleRecord
		Occurrences []flow.ScheduleOccurrence
	}
	a.request(t, "GET", "/schedules/"+id, "viewer", "", nil, 200, &got)
	s := got.Schedule
	if s.ID != id || s.Kind != "weekly" || s.Revision != 1 || s.State != "active" ||
		s.NextRunAt == nil || !s.NextRunAt.Equal(next) || len(got.Occurrences) != count {
		t.Fatalf("expected next %s and %d occurrences, got %+v", next, count, got)
	}
	for _, x := range got.Occurrences {
		if x.ScheduleID != id || x.Trigger != "scheduled" || x.ScheduledAt == nil || x.RequestedBy != "operator" {
			t.Fatalf("unexpected trigger: %+v", x)
		}
	}
	return got.Occurrences
}

func TestWeeklySchedulePostgres(t *testing.T) {
	a := newWeeklyAPI(t)
	ctx := t.Context()
	db := a.server.DB
	service := a.server.FlowService()
	save := func(id string, revision int, step string) string {
		t.Helper()
		var got struct {
			ID       string
			Revision int
		}
		a.request(t, "POST", "/workflows/templates", "operator", "", map[string]any{
			"id": id, "expectedRevision": revision,
			"spec": flow.FlowTemplateSpec{Name: "每周复核", Steps: []flow.FlowStepSpec{{Key: step, Kind: "checkpoint"}}},
		}, 201, &got)
		if got.ID == "" || id != "" && got.ID != id || got.Revision != revision+1 {
			t.Fatalf("wrong template revision: %+v", got)
		}
		return got.ID
	}
	template := save("", 0, "original")
	zone, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	// The Saturday before the second Sunday in March is already Sunday in UTC.
	march7 := time.Date(time.Now().UTC().Year()+1, time.March, 7, 23, 15, 0, 0, zone)
	first := march7.AddDate(0, 0, int(time.Saturday-march7.Weekday()))
	next := first.AddDate(0, 0, 7)
	in := flow.FlowScheduleCreateRequest{Name: "每周复核", TemplateID: template, Revision: 1, Kind: "weekly",
		Timezone: zone.String(), LocalStart: first.Format(flow.ScheduleLocalLayout), MissedPolicy: "skip"}
	var created, same flow.ScheduleRecord
	a.request(t, "POST", "/schedules", "viewer", "read-only", in, 403, nil)
	bad := in
	bad.Kind = "monthly"
	a.request(t, "POST", "/schedules", "operator", "unknown", bad, 422, nil)
	a.request(t, "POST", "/schedules", "operator", "same-key", in, 201, &created)
	a.request(t, "POST", "/schedules", "operator", "same-key", in, 200, &same)
	if created.ID == "" || same.ID != created.ID || created.NextRunAt == nil || !created.NextRunAt.Equal(first) {
		t.Fatalf("create or replay did not preserve the first slot: %+v / %+v", created, same)
	}
	changed := in
	changed.LocalStart = first.AddDate(0, 0, 1).Format(flow.ScheduleLocalLayout)
	a.request(t, "POST", "/schedules", "operator", "same-key", changed, 409, nil)
	changed.Name = "另一计划"
	a.request(t, "POST", "/schedules", "operator", "same-key", changed, 409, nil)
	save(template, 1, "revised")
	var list flow.SchedulePage
	a.request(t, "GET", "/schedules", "viewer", "", nil, 200, &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != created.ID || list.Items[0].OwnerID != "operator" || list.Items[0].Kind != "weekly" ||
		list.Items[0].Timezone != in.Timezone || list.Items[0].LocalStart != in.LocalStart || list.Items[0].TemplateID != template || list.Items[0].Revision != 1 {
		t.Fatalf("unexpected list: %+v", list)
	}
	if err := service.ExecuteDueSchedule(ctx, "main", created.ID, first.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	a.detail(t, created.ID, first, 0)
	t.Logf("first local %s %s, first UTC %s", in.LocalStart, in.Timezone, created.NextRunAt.UTC())

	t.Run("concurrent deadline and pinned revision", func(t *testing.T) {
		const workers = 8
		start := make(chan struct{})
		errs := make(chan error, workers)
		for range workers {
			go func() {
				<-start
				errs <- service.ExecuteDueSchedule(ctx, "main", created.ID, first.Add(time.Minute))
			}()
		}
		close(start)
		for range workers {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
		x := a.detail(t, created.ID, next, 1)[0]
		if x.State != "started" || x.WorkflowRunID == "" || !x.ScheduledAt.Equal(first) || x.SkippedThrough != nil {
			t.Fatalf("unexpected first occurrence: %+v", x)
		}
		var runs, pinned int
		err := db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE id=$1 AND template=$2 AND revision=1
 AND execution_spec #>> '{steps,0,key}'='original') FROM flow_runs WHERE environment_id='main'`, x.WorkflowRunID, template).Scan(&runs, &pinned)
		if err != nil || runs != 1 || pinned != 1 {
			t.Fatalf("runs=%d pinned=%d err=%v", runs, pinned, err)
		}
		t.Logf("%d workers, %d run pinned to v1, next local %s (UTC %s)", workers, runs, next, next.UTC())
		_, err = db.ExecContext(ctx, "UPDATE flow_runs SET revision=2 WHERE id=$1", x.WorkflowRunID)
		requireScheduleViolation(t, err, "hiops_immutable_revision")
	})

	for _, policy := range []string{"skip", "latest"} {
		t.Run("missed weeks "+policy, func(t *testing.T) {
			missed := in
			missed.Name, missed.MissedPolicy = "错过多周-"+policy, policy
			var plan flow.ScheduleRecord
			a.request(t, "POST", "/schedules", "operator", policy, missed, 201, &plan)
			last := first.AddDate(0, 0, 21)
			late := last.Add(time.Minute + time.Second)
			// Repeat the same poll after committing the catch-up decision.
			for range 2 {
				if err := service.ExecuteDueSchedule(ctx, "main", plan.ID, late); err != nil {
					t.Fatal(err)
				}
			}
			count, through := 1, last
			if policy == "latest" {
				count, through = 2, first.AddDate(0, 0, 14)
			}
			history := a.detail(t, plan.ID, first.AddDate(0, 0, 28), count)
			var skip, run flow.ScheduleOccurrence
			for _, x := range history {
				switch x.State {
				case "skipped":
					skip = x
				case "started":
					run = x
				default:
					t.Fatalf("unexpected state: %+v", x)
				}
			}
			if skip.State != "skipped" || skip.WorkflowRunID != "" || !skip.ScheduledAt.Equal(first) ||
				skip.SkippedThrough == nil || !skip.SkippedThrough.Equal(through) {
				t.Fatalf("expected one skipped interval through %s, got %+v", through, history)
			}
			if policy == "latest" {
				if run.State != "started" || run.WorkflowRunID == "" || !run.ScheduledAt.Equal(last) || run.SkippedThrough != nil {
					t.Fatalf("expected only the latest slot %s, got %+v", last, run)
				}
			}
			t.Logf("%s skipped through %s, started at %v", policy, skip.SkippedThrough.UTC(), run.ScheduledAt)
		})
	}

	t.Run("registered scheduler", func(t *testing.T) {
		// Insert a past slot separately. API creation requires a future start,
		// and a saved schedule's local start is immutable.
		var due time.Time
		err := db.QueryRowContext(ctx, `WITH slot AS (SELECT date_trunc('minute',clock_timestamp())-interval '2 minutes' AS at)
INSERT INTO flow_schedules(environment_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,
 timezone,local_start,missed_policy,state,next_run_at,fingerprint)
SELECT environment_id,'due','到期任务',owner_id,template_id,revision,bindings,execution_spec,kind,
 'UTC',to_char(slot.at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI'),'latest','active',slot.at,'fixture'
FROM flow_schedules CROSS JOIN slot WHERE environment_id='main' AND id=$1 RETURNING next_run_at`, created.ID).Scan(&due)
		if err != nil {
			t.Fatal(err)
		}
		runner := a.server.SchedulerRunner()
		for _, want := range []bool{true, false} {
			worked, err := runner.ProcessKindOnceForTest(ctx, flow.KindFlowSchedule)
			if err != nil || worked != want {
				t.Fatalf("scheduler worked=%t want=%t err=%v", worked, want, err)
			}
		}
		x := a.detail(t, "due", due.UTC().AddDate(0, 0, 7), 1)[0]
		if x.State != "started" || x.WorkflowRunID == "" || !x.ScheduledAt.Equal(due) {
			t.Fatalf("unexpected scheduled occurrence: %+v", x)
		}
	})
}
