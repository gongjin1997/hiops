package workflow_test

import (
	"encoding/json"
	"slices"
	"testing"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
)

func TestDeliveryReinstallScopePostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h, pv := f.h, f.versions[2]
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET artifact_digest=$2 WHERE env_id=$1 AND target_key='lab-a'`, h.EnvID, version.ComputeServiceComponentDigests(pv)["lab"].Combined)
	planExec(t, h.DB, `INSERT INTO delivery_site_service_bindings(id,env_id,product,service_name,hosts)
 VALUES('mixed',$1,$2,'lab','["lab-a","lab-c"]')`, h.EnvID, pv.Product)
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	var p workflow.Project
	h.API("POST", base, map[string]any{"name": "指定补丁重装", "product": pv.Product, "scenario": "upgrade", "targetVersionId": pv.ID,
		"selectedServices": []string{"lab"}, "forceReinstallServices": []string{" lab ", "lab"}}, 201, &p)
	path := base + "/" + p.ID
	choices := func(want ...string) {
		t.Helper()
		var got workflow.Project
		h.API("GET", path, nil, 200, &got)
		if !slices.Equal(got.ForceReinstall, want) {
			t.Errorf("saved choices %v want %v", got.ForceReinstall, want)
		}
	}
	plan := func(action string, body map[string]any, forced bool) {
		t.Helper()
		var out workflow.DeliveryPlan
		h.API("POST", path+action, body, 200, &out)
		existing := findPlanItem(t, out.Items, "lab", "lab-a")
		added := findPlanItem(t, out.Items, "lab", "lab-c")
		if added.Reinstall || added.Action != workflow.ActionInstall {
			t.Errorf("new host incorrectly marked for upgrade: action=%s reinstall=%t", added.Action, added.Reinstall)
		}
		if forced {
			choices("lab")
			if existing.Action != workflow.ActionUpgrade || !existing.Reinstall || !slices.Equal(out.ReinstallItems, []string{"lab@lab-a"}) {
				t.Errorf("forced plan: action=%s reinstall=%t targets=%v", existing.Action, existing.Reinstall, out.ReinstallItems)
			}
		} else {
			choices()
			if existing.Action != workflow.ActionSkip || existing.Reinstall || len(out.ReinstallItems) != 0 {
				t.Errorf("stale reinstall: action=%s reinstall=%t targets=%v", existing.Action, existing.Reinstall, out.ReinstallItems)
			}
		}
	}
	choices("lab")
	force := map[string]any{"forceReinstallServices": []string{"lab", " lab "}}
	clear := map[string]any{"forceReinstallServices": []string{}}
	plan("/plan", map[string]any{}, true)
	plan("/plan", clear, false)
	plan("/actions/replan", force, true)
	plan("/actions/replan", map[string]any{}, true)
	plan("/actions/replan", clear, false)
	h.API("PATCH", path, force, 200, nil)
	choices("lab")
	// Removing a service from the selection must not revive its previous
	// forced reinstall if it is selected again later.
	h.API("PATCH", path, map[string]any{"selectedServices": []string{"other"}}, 200, nil)
	choices()
	h.API("PATCH", path, map[string]any{"selectedServices": []string{"lab"}}, 200, nil)
	choices()
	plan("/plan", map[string]any{}, false)
}

func TestDeliveryReinstallValidationPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	p := makeRegressionPlan(t, h, f.versions[2], "重装范围校验", workflow.ScenarioDialingTest, "lab")
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	path := base + "/" + p.ProjectID
	for _, tc := range []struct{ method, path, raw string }{
		{"POST", base, `{"name":"无效重装","scenario":"dialingTest","product":"plan-synthetic","forceReinstallServices":[" "]}`},
		{"PATCH", path, `{"forceReinstallServices":["  "]}`},
		{"PATCH", path, `{"forceReinstallServices":null}`},
		{"PATCH", path, `{"forceReinstallServices":["lab",null]}`},
		{"PATCH", path, `{"forceReinstallServices":"lab"}`},
		{"PATCH", path, `{"forceReinstallServices":[],"ForceReinstallServices":["lab"]}`},
		{"PATCH", path, `{"forceReinstallServices":["outside"]}`},
		{"POST", path + "/plan", `{"forceReinstallServices":["outside"]}`},
		{"POST", path + "/actions/replan", `{"forceReinstallServices":["outside"]}`},
	} {
		before := planState(t, h)
		raw := doWFRequest(t, h, tc.method, tc.path, json.RawMessage(tc.raw), 422)
		assertWFFieldErrors(t, raw, "", "forceReinstallServices")
		if planState(t, h) != before {
			t.Fatal("invalid reinstall choice changed project, plan or audit")
		}
	}
}
