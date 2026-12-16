package stackops_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const oldDetail = stackBase + "stacks/stack-old"

func TestLegacyDetailReadbackPostgres(t *testing.T) {
	f := setup(t)
	seed(t, f.db, `UPDATE deploy_stack_entries SET payload=payload||'{"workPath":"PRIVATE_MARK","runUser":"PRIVATE_MARK","command":[{"script":"PRIVATE_MARK"}],"runningStatus":"running"}';
       ALTER TABLE deploy_stacks ADD COLUMN seq bigint DEFAULT 1`)
	want := map[string]any{"id": "stack-old", "name": "stack-old", "templateId": "tpl-demo", "templateVersion": "v1", "status": "unknown", "executionRunId": ""}
	checkDetail := func() {
		t.Helper()
		w := f.send("GET", oldDetail, "")
		var got map[string]any
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("wrong legacy detail or exposed fields", w.Code)
		}
	}
	checkDetail() // No checks saved yet.
	f.save(t)
	checkDetail()
	before := f.read(t, oldURL)
	if before["stackId"] != want["id"] || before["templateId"] != want["templateId"] || before["templateVersion"] != want["templateVersion"] || before["bindingState"] != "verified" {
		t.Fatal("ops identity")
	}
	ack := f.expect(t, "POST", oldURL+checkSuffix, request(before), 200)
	for range 2 {
		checkDetail()
		view := f.read(t, oldURL)
		if view["checkSequence"] != float64(1) || !reflect.DeepEqual(view["statusCheckResults"], ack["results"]) || len(view["statusCheckResults"].([]any)) != 4 {
			t.Fatal("old readback")
		}
		for _, item := range view["statusCheckResults"].([]any) {
			row := item.(map[string]any)
			if row["memberId"] != want["id"] || row["targetHost"] != "host-1" || row["checkedAt"] == nil {
				t.Fatal("wrong member or timestamp")
			}
		}
	}
	f.expect(t, "GET", oldDetail+"/logs", "", 404)
	list := f.read(t, stackBase+"stacks")["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["id"] != "stack-new" {
		t.Fatal("legacy leaked into list")
	}
	var runs int
	if err := f.db.QueryRow("SELECT count(*) FROM exec_runs").Scan(&runs); err != nil || runs != 1 || f.calls.Load() != 4 {
		t.Fatal("unexpected run or repeated check", err)
	}
	t.Log("evidence six fields only before and after, ops 4 rows and times on refresh and reopen, GET logs 404, v1 list unchanged and no new runs")
}

func TestLegacyDetailAccessPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	f.actor = ""
	f.expect(t, "GET", oldDetail, "", 401)
	f.actor = "reader"
	f.read(t, oldDetail)
	f.read(t, oldURL)
	f.expect(t, "POST", oldURL+checkSuffix, "{}", 403)
	seed(t, f.db, "DELETE FROM iam_memberships WHERE user_id='reader'")
	for _, path := range []string{oldDetail, oldURL} {
		response := f.expect(t, "GET", path, "", 403)
		if response["id"] != nil || response["templateId"] != nil || response["members"] != nil {
			t.Fatal("revoked reader")
		}
	}
	if f.calls.Load() != 0 {
		t.Fatal("reader dispatched")
	}
	t.Log("evidence viewer reads detail and ops but cannot execute, both reads denied after revocation, no dispatch")
}

func TestLegacyDetailEvidencePostgres(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"wrong-app", `UPDATE deploy_stack_entries SET payload=payload||'{"appId":"outside"}'`},
		{"wrong-env", `UPDATE deploy_stack_entries SET payload=payload||'{"envId":"outside"}'`},
		{"wrong-storage", `UPDATE env_storages SET environment_id='other'`},
		{"member-id", `UPDATE deploy_stack_entries SET payload=payload||'{"stackId":"other"}'`},
		{"template-alias", `UPDATE deploy_stack_entries SET payload=payload||'{"templateId":"other"}'`},
		{"version-alias", `UPDATE deploy_stack_entries SET payload=payload||'{"templateVersion":"v2"}'`},
		{"wrong-group", `UPDATE deploy_stack_groups SET payload=payload||'{"appStackId":["other"]}'`},
		{"no-pin", `UPDATE deploy_stack_groups SET payload=payload-'amVersion'`},
		{"no-version", `UPDATE deploy_templates SET payload=payload||'{"version":"v2"}'`},
		{"same-name", `UPDATE node_agents SET address='192.0.2.99' WHERE id='node-1'`},
		{"ambiguous-agent", `INSERT INTO node_agents SELECT 'another',project_id,name,address,environment,token_hash,NULL,NULL FROM node_agents WHERE id='node-1'`},
		{"retired", `UPDATE node_agents SET retired_at=now() WHERE id='node-1'`},
		{"foreign-v1", `INSERT INTO deploy_stacks VALUES ('stack-old','dp_stack_v1','{"appId":"outside","id":"stack-old"}')`},
		{"mismatched-v1", `INSERT INTO deploy_stacks VALUES ('stack-old','dp_stack_v1','{"appId":"app-demo","id":"other"}')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			seed(t, f.db, tc.change)
			w := f.send("GET", oldDetail, "")
			if w.Code != 404 || strings.Contains(w.Body.String(), "tpl-demo") || strings.Contains(w.Body.String(), "host-1") || f.calls.Load() != 0 {
				t.Fatal("unconfirmed detail", w.Code)
			}
		})
	}
	t.Log("evidence foreign records, missing proof, contradictory ids or pins, unverified and ambiguous nodes refused")
}

func TestLegacyDetailVersionsPostgres(t *testing.T) {
	f := setup(t)
	seed(t, f.db, `INSERT INTO deploy_template_versions VALUES ('tpl-demo','{"appId":"app-demo","latestVersion":"v2","versions":[{"version":"v1"},{"version":"v2"}]}');
        UPDATE deploy_templates SET payload=payload||'{"version":"v2"}'`)
	if f.read(t, oldDetail)["templateVersion"] != "v1" {
		t.Fatal("followed latest")
	}
	// Valid v1 records remain authoritative for the ordinary detail even
	// when the same key exists in the legacy table. Ops refuses collisions.
	seed(t, f.db, `INSERT INTO deploy_stacks VALUES ('stack-old','dp_stack_v1','{"id":"stack-old","appId":"app-demo","name":"primary","executionRunId":"real","status":"pending","templateId":"new-template","templateVersion":"v2"}')`)
	primary := f.read(t, oldDetail)
	if primary["name"] != "primary" || primary["executionRunId"] != "real" || primary["templateVersion"] != "v2" {
		t.Fatal("v1 shadowed")
	}
	f.expect(t, "GET", oldURL, "", 404)
	seed(t, f.db, `UPDATE deploy_stacks SET payload='{"id":"stack-old","appId":"app-demo","runGroupId":"group","executionRunId":"group-run","members":[{"key":"first","templateId":"a"}]}' WHERE id='stack-old';
        ALTER TABLE deploy_stack_entries RENAME TO unavailable`)
	group := f.read(t, oldDetail)
	if group["runGroupId"] != "group" || group["executionRunId"] != "group-run" || group["templateId"] != nil || len(group["members"].([]any)) != 1 {
		t.Fatal("group shadowed")
	}
	t.Log("evidence original historical v1 retained, valid v1 and run group win detail, colliding ops denied")
}

func TestLegacyDetailQueryFailurePostgres(t *testing.T) {
	f := setup(t)
	seed(t, f.db, "ALTER TABLE deploy_stacks RENAME COLUMN payload TO unavailable")
	// A mistaken fallback would now hit the membership denial instead.
	seed(t, f.db, "DELETE FROM iam_memberships")
	w := f.send("GET", oldDetail, "")
	if w.Code != 500 || strings.Contains(w.Body.String(), "payload") || strings.Contains(w.Body.String(), "tpl-demo") {
		t.Fatal("query failure fell through", w.Code)
	}
	t.Log("evidence unexpected v1 database failure is sanitized and never attempts the legacy lookup")
}
