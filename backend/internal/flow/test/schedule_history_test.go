package flow_test

import (
	"testing"
	"time"

	"hiops/internal/flow"
)

// A replacement retains the actual preceding definition, even after a rename.
// A fresh plan with the same name must not inherit the old runs or their overlap guard.
func TestScheduleRevisionsKeepTheirOwnHistoryPostgres(t *testing.T) {
	a := newWeeklyAPI(t)
	var template struct{ ID string }
	a.request(t, "POST", "/workflows/templates", "operator", "", map[string]any{
		"expectedRevision": 0,
		"spec":             flow.FlowTemplateSpec{Name: "计划历史", Steps: []flow.FlowStepSpec{{Key: "review", Kind: "checkpoint"}}},
	}, 201, &template)
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Minute)
	def := flow.FlowScheduleCreateRequest{Name: "原名", TemplateID: template.ID, Revision: 1, Kind: "daily", Timezone: "UTC", LocalStart: start.Format(flow.ScheduleLocalLayout), MissedPolicy: "latest", Bindings: map[string]flow.FlowScheduleBinding{}}
	create := func(key string) flow.ScheduleRecord {
		t.Helper()
		var out flow.ScheduleRecord
		a.request(t, "POST", "/schedules", "operator", key, def, 201, &out)
		return out
	}
	replace := func(id string) flow.ScheduleRecord {
		t.Helper()
		var out flow.ScheduleRecord
		a.request(t, "PUT", "/schedules/"+id, "operator", "", def, 200, &out)
		if id == out.ID || out.ID == "" {
			t.Fatal("replacement must have a fresh id")
		}
		return out
	}
	read := func(id string) flow.ScheduleDetailPage {
		t.Helper()
		var got flow.ScheduleDetailPage
		a.request(t, "GET", "/schedules/"+id, "viewer", "", nil, 200, &got)
		if got.Schedule.ID != id || got.Occurrences == nil {
			t.Fatalf("invalid detail for %q: %+v", id, got)
		}
		return got
	}
	advance := func(row flow.ScheduleRecord) {
		t.Helper()
		if row.NextRunAt == nil {
			t.Fatal("no next trigger")
		}
		if err := a.server.FlowService().ExecuteDueSchedule(t.Context(), "main", row.ID, row.NextRunAt.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	first := create("original")
	var manual flow.ScheduleOccurrence
	a.request(t, "POST", "/schedules/"+first.ID+"/runs", "operator", "original-run", nil, 201, &manual)
	if manual.WorkflowRunID == "" {
		t.Fatal("expected a live run")
	}
	def.Name = "新名"
	def.Kind = "weekly"
	second := replace(first.ID)
	def.LocalStart = start.Add(time.Hour).Format(flow.ScheduleLocalLayout)
	latest := replace(second.ID)
	advance(latest)
	newest := read(latest.ID)
	if newest.PreviousScheduleID != second.ID || len(newest.Occurrences) != 1 || newest.Occurrences[0].State != "skipped" || newest.Occurrences[0].Reason != "上一次运行尚未结束，跳过本次" {
		t.Fatalf("replacement lost the previous plan or started a second run: %+v", newest)
	}
	prior := read(newest.PreviousScheduleID)
	if prior.PreviousScheduleID != first.ID || prior.Schedule.State != "cancelled" || prior.Schedule.LocalStart != second.LocalStart || len(prior.Occurrences) != 0 {
		t.Fatalf("unexpected intermediate plan: %+v", prior)
	}
	old := read(prior.PreviousScheduleID)
	if old.PreviousScheduleID != "" || old.Schedule.State != "cancelled" || old.Schedule.Name != first.Name || old.Schedule.Kind != "daily" || len(old.Occurrences) != 1 || old.Occurrences[0].WorkflowRunID != manual.WorkflowRunID {
		t.Fatalf("lost original history: %+v", old)
	}
	a.request(t, "POST", "/schedules/"+first.ID+"/runs/"+manual.ID+"/replay", "operator", "", nil, 409, nil)
	a.request(t, "POST", "/schedules/"+latest.ID+"/cancel", "operator", "", nil, 200, nil)
	fresh := create("reuse-name")
	advance(fresh)
	only := read(fresh.ID)
	if only.PreviousScheduleID != "" || len(only.Occurrences) != 1 || only.Occurrences[0].State != "started" || only.Occurrences[0].WorkflowRunID == manual.WorkflowRunID {
		t.Fatalf("brand-new schedule inherited another plan: %+v", only)
	}
}
