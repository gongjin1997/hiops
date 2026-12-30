package flow_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"hiops/internal/deploy/flow"
)

func TestSchedulePagesPostgres(t *testing.T) {
	f := newRefFixture(t)
	const base = "/api/v1/environments/main/schedules"
	f.exec(`INSERT INTO flow_templates(environment_id,id,name,revision) VALUES
 ('main','periodic','Template_%',1),($1,'periodic','Template_%',1)`, f.other)
	f.exec(`INSERT INTO flow_versions(environment_id,template,revision,spec)
 SELECT environment_id,id,1,'{}' FROM flow_templates WHERE id='periodic'`)
	f.exec(`INSERT INTO flow_schedules(environment_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,timezone,local_start,missed_policy,state,next_run_at,fingerprint,created_at)
 SELECT e,'sch-'||lpad(n::text,3,'0'),CASE WHEN n=1 THEN '归档_%' ELSE '任务'||n::text END,
  'initial-admin','periodic',1,'{}','{}','weekly','UTC','2099-07-04T00:01','skip',
  CASE WHEN n=0 THEN 'cancelled' ELSE 'active' END,
  CASE WHEN n=0 THEN NULL ELSE now()+interval '3 years' END,'fp','2026-05-01T10:00:00Z'
 FROM (VALUES('main'::text),($1)) AS environments(e)
 CROSS JOIN generate_series(0,307) n WHERE e='main' OR n=307`, f.other)
	f.exec(`INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint)
 VALUES ('main','work','periodic',1,'initial-admin','failed','wk','fp'),
 ($1,'work','periodic',1,'initial-admin','succeeded','wk','fp')`, f.other)
	f.exec(`INSERT INTO flow_schedule_occurrences(environment_id,id,schedule_id,requested_by,trigger_kind,request_key,state,reason,created_at)
 SELECT 'main','record-'||lpad(n::text,3,'0'),'sch-307','initial-admin','manual','old-'||n,'blocked','blocked','2026-05-01T12:00:00.000123Z'
 FROM generate_series(1,205) n`)
	f.exec(`INSERT INTO flow_schedule_occurrences(environment_id,id,schedule_id,requested_by,trigger_kind,request_key,state,workflow_run_id,reason,created_at)
 VALUES ('main','z-last','sch-307','initial-admin','manual','latest','started','work','','2026-05-01T12:00:00.000123Z'),
 ('main','blocked','sch-306','initial-admin','manual','blocked','blocked',NULL,'blocked','2026-05-01T12:00:02Z'),
 ($1,'other-row','sch-307','initial-admin','manual','other','started','work','','2026-05-01T12:02:00Z')`, f.other)
	read := func(query string) flow.SchedulePage {
		t.Helper()
		var p flow.SchedulePage
		if err := json.Unmarshal(f.request("page", "GET", base+"?"+query, nil, 200), &p); err != nil || p.Items == nil {
			t.Fatalf("page %q %v", query, err)
		}
		return p
	}
	for _, q := range []string{"page=1&page=2", "q=t&q=ignored", "q=%zz", "limit=1", "before=other"} {
		f.request("invalid list", "GET", base+"?"+q, nil, 400)
	}
	first := read("pageSize=3")
	if first.Total != 307 || len(first.Items) != 3 || first.Items[0].ID != "sch-307" {
		t.Fatalf("first: %+v", first)
	}
	hit := first.Items[0].Latest
	if hit == nil || hit.ID != "z-last" || hit.State != "started" || hit.RunState != "failed" || hit.WorkflowRunID != "work" {
		t.Fatalf("last run %+v", hit)
	}
	if blocked := first.Items[1].Latest; blocked == nil || blocked.State != "blocked" || blocked.RunState != "" || first.Items[2].Latest != nil {
		t.Fatalf("blocked/empty %+v", first.Items[1:])
	}
	last := read("q=template_%25&page=16&pageSize=20")
	if last.Total != 307 || len(last.Items) != 7 || last.Items[6].ID != "sch-001" {
		t.Fatalf("last: %+v", last)
	}
	match := read("q=" + url.QueryEscape("归档_%"))
	if match.Total != 1 || len(match.Items) != 1 || match.Items[0].ID != "sch-001" {
		t.Fatalf("match %+v", match)
	}
	if p := read("page=100"); p.Total != 307 || len(p.Items) != 0 {
		t.Fatalf("empty %+v", p)
	}
	// A completed or cancelled schedule has no next run. Empty collections
	// and explicit null times must agree with the published response types.
	var empty struct {
		Schedule struct {
			Next     json.RawMessage `json:"nextRunAt"`
			Bindings json.RawMessage `json:"bindings"`
		}
		Occurrences json.RawMessage
	}
	if err := json.Unmarshal(f.request("cancelled", "GET", base+"/sch-000", nil, 200), &empty); err != nil || string(empty.Schedule.Next) != "null" || string(empty.Schedule.Bindings) != "{}" || string(empty.Occurrences) != "[]" {
		t.Fatalf("unexpected cancelled detail fields: %+v %v", empty, err)
	}
	var manual struct {
		Occurrences []struct{ ScheduledAt json.RawMessage }
	}
	if err := json.Unmarshal(f.request("manual", "GET", base+"/sch-306", nil, 200), &manual); err != nil || len(manual.Occurrences) != 1 || string(manual.Occurrences[0].ScheduledAt) != "null" {
		t.Fatalf("manual occurrence did not return a null planned time: %+v %v", manual, err)
	}
	var cursor string
	total := 0
	for {
		var detail flow.ScheduleDetailPage
		if err := json.Unmarshal(f.request("details", "GET", base+"/sch-307?limit=40&before="+url.QueryEscape(cursor), nil, 200), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.Schedule.ID != "sch-307" || len(detail.Occurrences) == 0 || len(detail.Occurrences) > 40 {
			t.Fatalf("details %+v", detail)
		}
		for _, o := range detail.Occurrences {
			if total == 0 {
				if o.ID != "z-last" || o.RunState != "failed" {
					t.Fatalf("first occurrence: %+v", o)
				}
			} else if o.ID != fmt.Sprintf("record-%03d", 206-total) || o.RunState != "" {
				t.Fatalf("occurrence %d: %+v", total, o)
			}
			total++
		}
		if detail.NextCursor == "" {
			break
		}
		if cursor == "" {
			f.request("another schedule", "GET", base+"/sch-306?before="+url.QueryEscape(detail.NextCursor), nil, 400)
			f.request("another kind", "GET", flowRoot+"/templates/periodic/runs?before="+url.QueryEscape(detail.NextCursor), nil, 400)
		}
		cursor = detail.NextCursor
	}
	if total != 206 {
		t.Fatalf("read %d of 206 occurrences", total)
	}
}
