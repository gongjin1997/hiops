package api_test

import (
	"strconv"
	"testing"

	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// The log pane is a live tail. SSE has the opposite paging direction: it
// must still resume with the oldest unseen event, without skipping a page.
func TestStackLogsLatestWindowPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id := configSave(t, h, stepMap{"name": "log-window", "steps": []stepMap{{"type": "startStep", "name": "control"}}})
	st := configStack(t, h, id)
	runID := st.ExecutionRunID
	var initial int64
	if err := h.DB.QueryRow("SELECT coalesce(max(seq),0) FROM exec_events WHERE run_id=$1", runID).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, h.DB, `INSERT INTO exec_events(run_id,environment_id,event_type,status,message)
 SELECT $1,$2,CASE WHEN i=205 THEN 'run.succeeded' ELSE 'target.started' END,
 CASE WHEN i=205 THEN 'succeeded' ELSE 'running' END,i::text
 FROM generate_series(1,205) AS generated(i) ORDER BY generated.i`, runID, h.EnvID)
	writeFixture(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind) VALUES('remote','main','template');
 INSERT INTO exec_events(run_id,environment_id,event_type,message) VALUES('remote','main','target.started','foreign')`)
	var page struct {
		StackID, ExecutionRunID string
		Events                  []execution.Event
	}
	configHTTP(t, h, "GET", configURL(h)+"/stacks/"+st.ID+"/logs", nil, 200, &page, nil)
	if page.StackID != st.ID || page.ExecutionRunID != runID || len(page.Events) != 200 {
		t.Fatalf("wrong stack log window: %d events", len(page.Events))
	}
	check := func(events []execution.Event, first int) {
		t.Helper()
		last := initial
		for i, e := range events {
			if e.Seq <= last || e.EnvID != h.EnvID || e.RunID != runID || e.Message != strconv.Itoa(first+i) {
				t.Fatalf("event %d: seq=%d (after %d) message=%q, want %d", i, e.Seq, last, e.Message, first+i)
			}
			last = e.Seq
		}
	}
	check(page.Events, 6)
	if page.Events[199].EventType != "run.succeeded" {
		t.Fatal("final event missing")
	}
	svc := execution.NewService(execution.Options{DB: h.DB})
	first, err := svc.ListEventsAfter(t.Context(), h.EnvID, runID, initial, 200)
	if err != nil || len(first) != 200 {
		t.Fatalf("resume first page: %d events, %v", len(first), err)
	}
	check(first, 1)
	rest, err := svc.ListEventsAfter(t.Context(), h.EnvID, runID, first[199].Seq, 200)
	if err != nil || len(rest) != 5 {
		t.Fatalf("resume next page: %d events, %v", len(rest), err)
	}
	check(rest, 201)
}
