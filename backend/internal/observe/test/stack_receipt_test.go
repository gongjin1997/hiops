package observe_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/ops/executions"
	"hiops/internal/testkit/sampleproduct"
)

func TestStackReceiptRoutesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := u01CreateEnv(t, h, "route")
	other := u01CreateEnv(t, h, "elsewhere")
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
		dest := env
		if id == "foreign" {
			dest = other
		}
		u01Exec(t, h.DB, `INSERT INTO deploy_stacks (environment_id,id,name,template_id,template_version,template_revision,run_group_id,run_group_version,members,execution_run_id,created_by,created_at)
 SELECT $1, 'stack-'||id,name,coalesce(inputs_json->>'templateId',''),coalesce(inputs_json->>'templateVersion',''),coalesce(inputs_json->>'templateRevision',''),
 coalesce(inputs_json->>'runGroupId',''),coalesce(inputs_json->>'runGroupVersion',''),coalesce(inputs_json->'members','[]'::jsonb),id,actor,created_at FROM exec_runs WHERE id=$2`, dest, id)
	}
	u01Exec(t, h.DB, `UPDATE deploy_stacks SET template_revision='other' WHERE execution_run_id='edited'`)
	u01Exec(t, h.DB, `UPDATE deploy_stacks SET created_by='other' WHERE execution_run_id='renamed'`)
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

func TestOwnerControlsExecutionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	base := "/api/v1/environments/" + env + "/executions"
	at := time.Now().UTC()
	for _, tc := range []struct{ id, kind, ref, owner, record string }{
		{"deploy", "delivery_plan", "project", "project", "project"},
		{"verify", "delivery_verify", "project", "project", "project"},
		{"stack-run", "template", "tpl", "stack", "stack"},
		{"invalid", "template", "tpl", "stack", ""},
	} {
		u01SeedExecRun(t, h.DB, env, tc.id, tc.kind, tc.ref, "running", at)
		if tc.id == "stack-run" {
			u01Exec(t, h.DB, `UPDATE exec_runs SET inputs_json='{"templateId":"tpl","templateVersion":"1","templateRevision":"rev"}' WHERE id=$1`, tc.id)
			u01Exec(t, h.DB, `INSERT INTO deploy_stacks(environment_id,id,name,template_id,template_version,template_revision,execution_run_id,created_by,created_at) VALUES($1,'stack','部署环境','tpl','1','rev',$2,'initial-admin',now())`, env, tc.id)
		}
		uri := base + "/" + tc.id
		var receipt struct {
			Owner  *struct{ Kind, ID string }
			Status string
		}
		h.API(http.MethodGet, uri, nil, 200, &receipt)
		if receipt.Owner == nil || receipt.Owner.Kind != tc.owner || receipt.Owner.ID != tc.record {
			t.Errorf("missing or misdirected owner %s: %+v", tc.id, receipt.Owner)
		}
		for _, action := range []string{"cancel", "retry", "reconcile", "confirm-succeeded", "abandon"} {
			var res struct{ Error struct{ Message string } }
			h.API(http.MethodPost, uri+"/actions/"+action, map[string]any{"rationale": "按工程处理"}, 409, &res)
			if !strings.Contains(res.Error.Message, map[string]string{"stack": "堆栈", "project": "交付工程"}[tc.owner]) {
				t.Errorf("%s %s: %s", tc.id, action, res.Error.Message)
			}
		}
		h.API(http.MethodGet, uri, nil, 200, &receipt)
		if receipt.Status != "running" {
			t.Fatalf("action affected %s: %s", tc.id, receipt.Status)
		}
		h.API(http.MethodPost, base, map[string]any{"kind": tc.kind, "sourceRef": tc.ref, "name": "原任务", "steps": []map[string]string{{"stepKey": "one", "executorType": "noop"}}}, 400, nil)
	}
	u01SeedExecRun(t, h.DB, env, "standalone", "template", "", "running", at)
	h.API(http.MethodPost, base+"/standalone/actions/cancel", map[string]any{"rationale": "仅停止独立运行"}, 200, nil)
}
