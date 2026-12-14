package api_test

import (
	"encoding/json"
	"testing"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func TestRunGroupValidationRejectsWithoutSideEffectsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	var tpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "组合检查", "version": "1.0", "steps": []stepMap{{"type": "startStep", "name": "初始", "key": "one"}}}, 201, &tpl)
	path := base + "/run-groups"
	snapshot := func() string {
		t.Helper()
		var groups string
		if err := db.QueryRow("SELECT coalesce(md5(string_agg(payload::text, '|' ORDER BY id)), '') FROM deploy_run_groups").Scan(&groups); err != nil {
			t.Fatal(err)
		}
		return groups + deploymentState(t, db)
	}
	for _, tc := range []struct {
		name    string
		members []deployapi.RunGroupMember
		field   string
	}{
		{"forward", []deployapi.RunGroupMember{{Key: "a", TemplateID: tpl.ID, DependsOn: []string{"b"}}, {Key: "b", TemplateID: tpl.ID}}, "members[0].dependsOn[0]"},
		{"cycle", []deployapi.RunGroupMember{{Key: "a", TemplateID: tpl.ID, DependsOn: []string{"b"}}, {Key: "b", TemplateID: tpl.ID, DependsOn: []string{"a"}}}, "members[0].dependsOn[0]"},
		{"alias", []deployapi.RunGroupMember{{TemplateID: tpl.ID}, {Key: "m1", TemplateID: tpl.ID}}, "members[1].key"},
		{"missing", []deployapi.RunGroupMember{{Key: "a", TemplateID: tpl.ID, DependsOn: []string{"unknown"}}}, "members[0].dependsOn[0]"},
		{"unavailable", []deployapi.RunGroupMember{{Key: "a", TemplateID: tpl.ID}, {Key: "b", TemplateID: store.UID()}}, "members[1].templateId"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := deployapi.RunGroupRecord{Name: tc.name, Members: tc.members}
			if tc.name != "unavailable" {
				before := snapshot()
				badStep(t, h, "POST", path, group, tc.field)
				if before != snapshot() {
					t.Fatal("invalid create changed groups or execution state")
				}
			}
			id := store.UID()
			raw, err := json.Marshal(group)
			if err != nil {
				t.Fatal(err)
			}
			writeFixture(t, db, "INSERT INTO deploy_run_groups(family,id,payload) VALUES('dp_appgroup_t',$1,$2::jsonb)", id, raw)
			before := snapshot()
			badStep(t, h, "POST", path+"/"+id+"/execute", stepMap{}, tc.field)
			if before != snapshot() {
				t.Fatal("invalid group launch changed stored data")
			}
		})
	}
}
