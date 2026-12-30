package observe_test

import (
	"net/http"
	"testing"
	"time"

	"hiops/internal/ops/executions"
	"hiops/internal/testkit/sampleproduct"
)

func TestStackReceiptRoutesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, db := u01CreateEnv(t, h, "route")
	_, other := u01CreateEnv(t, h, "elsewhere")
	base := "/api/v1/environments/" + env
	at := time.Now().UTC()
	for i, id := range []string{"single", "edited", "renamed", "foreign", "composed"} {
		source := "template-a"
		inputs := `{"templateId":"template-a","templateVersion":"1","templateRevision":"rev"}`
		if id == "composed" {
			source = "group"
			inputs = `{"runGroupId":"group","runGroupVersion":"2","members":[{"templateId":"template-a","templateVersion":"1","templateRevision":"rev"}]}`
		}
		u01SeedExecRun(t, h.DB, env, id, "template", source, "failed", at.Add(-time.Duration(i)*time.Minute))
		u01Exec(t, h.DB, `UPDATE exec_runs SET inputs_json=$2 WHERE id=$1`, id, inputs)
		dest := db
		if id == "foreign" {
			dest = other
		}
		u01Exec(t, dest, `INSERT INTO deploy_stacks (id,name,template_id,template_version,template_revision,run_group_id,run_group_version,members,execution_run_id,created_by,created_at)
 SELECT 'stack-'||id,name,coalesce(inputs_json->>'templateId',''),coalesce(inputs_json->>'templateVersion',''),coalesce(inputs_json->>'templateRevision',''),
 coalesce(inputs_json->>'runGroupId',''),coalesce(inputs_json->>'runGroupVersion',''),coalesce(inputs_json->'members','[]'::jsonb),id,actor,created_at FROM exec_runs WHERE id=$1`, id)
	}
	u01Exec(t, db, `UPDATE deploy_stacks SET template_revision='other' WHERE execution_run_id='edited'`)
	u01Exec(t, db, `UPDATE deploy_stacks SET created_by='other' WHERE execution_run_id='renamed'`)
	for _, tc := range []struct {
		filter string
		limit  int
	}{
		{"", 5}, {"?type=deploy_stack", 5}, {"?type=deploy_stack&limit=1&offset=4", 1},
	} {
		var page executions.ExecutionRecordPage
		h.API(http.MethodGet, base+"/executions"+tc.filter, nil, 200, &page)
		if page.Total != 5 || page.CountsByType["deploy_stack"] != 5 || len(page.Items) != tc.limit {
			t.Fatalf("bad page %s: %#v", tc.filter, page)
		}
		for _, it := range page.Items {
			want := base + "/executions/" + it.ID
			if it.ID == "single" || it.ID == "composed" {
				want = base + "/deploy/stacks/stack-" + it.ID
			}
			if (it.StackID != "") != (it.ID == "single" || it.ID == "composed") || it.StackID != "" && it.StackID != "stack-"+it.ID {
				t.Errorf("%s unexpected stack %q", it.ID, it.StackID)
			}
			if it.DetailPath != want {
				t.Errorf("%s %s: got %q want %q", tc.filter, it.ID, it.DetailPath, want)
			}
		}
	}
}
