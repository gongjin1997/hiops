package flow_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"hiops/internal/deploy/flow"
)

func TestWorkflowRevisionOptionsPostgres(t *testing.T) {
	f := newRefFixture(t)
	f.exec(`INSERT INTO flow_templates(environment_id,id,name,revision)
        VALUES('main','sample','Build_%',205),('main','other','Build-jobs',1),($1,'sample','Elsewhere',1)`, f.other)
	f.exec(`INSERT INTO flow_versions(environment_id,template,revision,spec)
        SELECT environment_id,id,n,jsonb_build_object('name',name,'steps',jsonb_build_array(
          jsonb_build_object('key','stage-'||n,'after','[]'::jsonb,'kind',
            CASE WHEN n%50=0 THEN 'deploy' WHEN n=12 THEN 'delivery_plan' ELSE 'checkpoint' END)))
        FROM flow_templates CROSS JOIN LATERAL generate_series(1,revision) n
        WHERE id IN ('sample','other')`)
	raw := f.request("summary", "GET", flowRoot, nil, 200)
	var list struct {
		Templates []struct {
			ID                                  string
			Revision, StepCount, DeployRevision int
		}
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Templates) != 2 || bytes.Contains(raw, []byte(`"spec"`)) {
		t.Fatalf("want 2 summaries without revision bodies, got %d rows (%d bytes)", len(list.Templates), len(raw))
	}
	for _, row := range list.Templates {
		if row.StepCount != 1 || row.ID == "sample" && (row.Revision != 205 || row.DeployRevision != 200) || row.ID == "other" && (row.Revision != 1 || row.DeployRevision != 0) {
			t.Errorf("bad summary %+v", row)
		}
	}
	t.Logf("overview: 206 revisions, %d rows, %d bytes", len(list.Templates), len(raw))
	const options = flowRoot + "/template-options?"
	read := func(query string) flow.WorkflowRevisionOptions {
		t.Helper()
		var page flow.WorkflowRevisionOptions
		raw := f.request("options", "GET", options+query, nil, 200)
		if err := json.Unmarshal(raw, &page); err != nil || page.Items == nil || bytes.Contains(raw, []byte(`"spec"`)) || bytes.Contains(raw, []byte("stage-")) {
			t.Fatalf("bad summary page %s: %v", raw, err)
		}
		return page
	}
	if got := read("q=V12"); len(got.Items) != 1 || !got.Items[0].HasDeliveryPlan || got.Items[0].ID != "sample:12" {
		t.Fatalf("revision search: %+v", got)
	}
	if got := read("template=sample&deploy=1"); len(got.Items) != 4 || got.Items[0].Revision != 200 || got.Items[3].Revision != 50 || got.NextCursor != "" {
		t.Fatalf("deploy revisions: %+v", got)
	}
	if got := read("template=absent"); len(got.Items) != 0 || got.NextCursor != "" {
		t.Fatalf("missing template: %+v", got)
	}
	const query = "q=bUiLD_%25"
	page := read(query)
	if len(page.Items) != 20 || page.NextCursor == "" {
		t.Fatalf("first page: %+v", page)
	}
	token := url.QueryEscape(page.NextCursor)
	for _, q := range []string{"limit=0", "limit=101", "q=%FF", "q=%00", "q=a&q=b", "limit=1&limit=2", "deploy=0", "pageSize=10", "before=a", "cursor=not-valid", "cursor=" + token, query + "&template=sample&cursor=" + token, query + "&deploy=1&cursor=" + token} {
		f.request(q, "GET", options+q, nil, 400)
	}
	other := "/api/v1/environments/" + f.other + "/workflows"
	const revisionPath = "/templates/sample/revisions/"
	f.request("outside environment", "GET", other+revisionPath+"1", nil, 404)
	f.request("outside options", "GET", other+"/template-options", nil, 404)
	f.exec(`INSERT INTO iam_memberships(environment_id,user_id,level)
             VALUES($1,'initial-admin','operate')`, f.other)
	f.request("another environment", "GET", other+"/template-options?"+query+"&cursor="+token, nil, 400)
	f.exec(`UPDATE flow_templates SET revision=206 WHERE environment_id='main' AND id='sample'`)
	f.exec(`INSERT INTO flow_versions(environment_id,template,revision,spec)
        VALUES('main','sample',206,'{"name":"Build_%","steps":[]}')`)
	want := 205
	for {
		for _, row := range page.Items {
			if row.ID != fmt.Sprintf("sample:%d", want) || row.Template != "sample" || row.Name != "Build_%" || row.Revision != want || row.HasDeliveryPlan != (want == 12) || row.StepCount != 1 {
				t.Fatalf("expected revision %d, got %+v", want, row)
			}
			want--
		}
		if page.NextCursor == "" {
			break
		}
		if len(page.Items) == 0 {
			t.Fatal("empty continuation")
		}
		page = read(query + "&limit=37&cursor=" + url.QueryEscape(page.NextCursor))
	}
	if want != 0 {
		t.Fatalf("missing %d revisions", want)
	}
	if got := read("template=sample&limit=1"); len(got.Items) != 1 || got.Items[0].Revision != 206 || got.Items[0].StepCount != 0 {
		t.Fatalf("latest: %+v", got)
	}
	for _, rev := range []string{"0", "-1", "03", "+1", "1.1", "2147483648"} {
		f.request("invalid revision", "GET", flowRoot+revisionPath+rev, nil, 400)
	}
	f.request("missing revision", "GET", flowRoot+revisionPath+"207", nil, 404)
	f.request("missing template", "GET", flowRoot+"/templates/absent/revisions/1", nil, 404)
	var item flow.WorkflowRevision
	if err := json.Unmarshal(f.request("older revision", "GET", flowRoot+revisionPath+"12", nil, 200), &item); err != nil ||
		item.ID != "sample" || item.Name != "Build_%" || item.Revision != 12 || item.Name != item.Spec.Name ||
		len(item.Spec.Steps) != 1 || item.Spec.Steps[0].Key != "stage-12" || item.Spec.Steps[0].Kind != "delivery_plan" || item.CreatedAt.IsZero() {
		t.Fatalf("bad revision %+v: %v", item, err)
	}
	if err := json.Unmarshal(f.request("other revision", "GET", other+revisionPath+"1", nil, 200), &item); err != nil || item.Name != "Elsewhere" {
		t.Fatalf("independent revision %+v: %v", item, err)
	}
}
