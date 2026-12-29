package flow_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"hiops/internal/flow"
)

func TestWorkflowTemplateHistoryPostgres(t *testing.T) {
	f := newRefFixture(t)
	f.exec(`INSERT INTO flow_templates(environment_id,id,name,revision)
      VALUES('main','hot','频繁',1),('main','cold','偶尔',2),('main','empty','未启动',1),($1,'hot','频繁',1)`, f.other)
	f.exec(`INSERT INTO flow_versions(environment_id,template,revision,spec)
      SELECT environment_id,id,n,jsonb_build_object('name',name,'steps','[]'::jsonb)
      FROM flow_templates CROSS JOIN LATERAL generate_series(1,revision) n
      WHERE id IN ('hot','cold','empty')`)
	const insert = `INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint,created_at) `
	f.exec(insert + `SELECT 'main','run-'||lpad(n::text,3,'0'),'hot',1,'initial-admin','succeeded','intent-'||n,'fp','2026-05-01T10:00:00.123456Z'
         FROM generate_series(1,305) n`)
	f.exec(insert+`VALUES
    ('main','old-revision','cold',1,'initial-admin','failed','old','fp','2026-05-01T09:00:00Z'),
    ($1,'other','hot',1,'initial-admin','failed','other','fp','2026-05-01T11:00:00Z')`, f.other)
	var overview struct{ LatestRuns []flow.WorkflowRunItem }
	if err := json.Unmarshal(f.request("overview", "GET", flowRoot, nil, 200), &overview); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, row := range overview.LatestRuns {
		if got[row.Template] != "" || row.Owner == "" {
			t.Fatalf("invalid summary: %+v", row)
		}
		got[row.Template] = row.ID
	}
	if got["hot"] != "run-305" || got["cold"] != "old-revision" || got["empty"] != "" {
		t.Fatalf("per-template summary %v", got)
	}
	path := func(id string) string { return flowRoot + "/templates/" + id + "/runs" }
	read := func(template, before string) flow.WorkflowRunPage {
		t.Helper()
		var page flow.WorkflowRunPage
		raw := f.request("history", "GET", path(template)+"?limit=37&before="+url.QueryEscape(before), nil, 200)
		if err := json.Unmarshal(raw, &page); err != nil || page.Items == nil || len(page.Items) > 37 {
			t.Fatalf("page %+v: %v", page, err)
		}
		return page
	}
	if page := read("empty", ""); len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatalf("empty: %+v", page)
	}
	if page := read("cold", ""); len(page.Items) != 1 || page.Items[0].Revision != 1 || page.NextCursor != "" {
		t.Fatalf("cold: %+v", page)
	}
	page := read("hot", "")
	if len(page.Items) != 37 || page.NextCursor == "" {
		t.Fatalf("first page: %+v", page)
	}
	f.request("another template", "GET", path("cold")+"?before="+url.QueryEscape(page.NextCursor), nil, 400)
	other := "/api/v1/environments/" + f.other + "/workflows/templates/hot/runs"
	f.request("outside membership", "GET", other, nil, 404)
	f.exec(`INSERT INTO iam_memberships(environment_id,user_id,level)
	    VALUES($1,'initial-admin','operate')`, f.other)
	f.request("another environment", "GET", other+"?before="+url.QueryEscape(page.NextCursor), nil, 400)
	var otherPage flow.WorkflowRunPage
	if err := json.Unmarshal(f.request("independent history", "GET", other, nil, 200), &otherPage); err != nil ||
		len(otherPage.Items) != 1 || otherPage.Items[0].ID != "other" || otherPage.NextCursor != "" {
		t.Fatalf("independent history: %+v: %v", otherPage, err)
	}
	for _, q := range []string{"limit=0", "limit=101", "before=invalid", "before=&before=x", "limit=1&limit=2", "cursor=x", "q=ignored", "before=%zz"} {
		f.request(q, "GET", path("hot")+"?"+q, nil, 400)
	}
	f.exec(insert + `VALUES('main','new','hot',1,'initial-admin','running','new','fp','2026-05-01T11:00:00Z')`)
	count := 0
	for {
		if len(page.Items) == 0 {
			t.Fatalf("premature empty page after %d", count)
		}
		for _, row := range page.Items {
			if row.ID != fmt.Sprintf("run-%03d", 305-count) || row.Template != "hot" || row.Owner == "" {
				t.Fatalf("position %d: %+v", count, row)
			}
			count++
		}
		if page.NextCursor == "" {
			break
		}
		page = read("hot", page.NextCursor)
	}
	if count != 305 {
		t.Fatalf("read %d of 305 runs", count)
	}
	if rows := read("hot", "").Items; len(rows) == 0 || rows[0].ID != "new" {
		t.Fatalf("new first page: %+v", rows)
	}
}

func TestWorkflowRunSnapshotPostgres(t *testing.T) {
	f := newRefFixture(t)
	f.exec(`INSERT INTO flow_templates(environment_id,id,name,revision) VALUES ('main','flow','sample',1);
 INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES
 ('main','flow',1,'{"name":"sample","steps":[{"key":"plan","kind":"checkpoint","after":[]}]}');
 INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint,execution_spec) VALUES
 ('main','plain','flow',1,'initial-admin','running','a','a',NULL),
 ('main','bound','flow',1,'initial-admin','running','b','b','{"name":"sample","steps":[{"key":"install","kind":"deploy","after":[],"release":{"nodeIds":["bound-host"]}}]}'),
 ('main','broken','flow',1,'initial-admin','running','c','c','[]');
 INSERT INTO flow_steps(environment_id,run_id,key,kind,state) VALUES ('main','plain','plan','checkpoint','pending');
 INSERT INTO flow_events(environment_id,run_id,step,action,actor,reason) VALUES ('main','plain','plan','start','initial-admin','started')`)
	path := flowRoot + "/runs/"
	f.request("bad spec", "GET", path+"broken", nil, 500)
	f.request("absent", "GET", path+"absent", nil, 404)
	var plain, bound flow.WorkflowRunDetail
	if err := json.Unmarshal(f.request("plain", "GET", path+"plain", nil, 200), &plain); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(f.request("bound", "GET", path+"bound", nil, 200), &bound); err != nil {
		t.Fatal(err)
	}
	if plain.Run.ID != "plain" || len(plain.Steps) != 1 || plain.Steps[0].StartedAt != nil || plain.Steps[0].Key != "plan" || len(plain.Run.Spec.Steps) != 1 || plain.Run.Spec.Steps[0].Key != "plan" || len(plain.Events) != 1 || plain.Events[0].Reason != "started" {
		t.Fatal("incomplete run details")
	}
	if len(bound.Run.Spec.Steps) != 1 || bound.Steps == nil || bound.Events == nil {
		t.Fatal("invalid empty timeline")
	}
	rel := bound.Run.Spec.Steps[0].Release
	if rel == nil || len(rel.NodeIDs) != 1 || rel.NodeIDs[0] != "bound-host" {
		t.Fatal("missing execution override")
	}
}
