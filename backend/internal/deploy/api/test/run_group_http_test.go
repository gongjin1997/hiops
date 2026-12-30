package api_test

import (
	"bytes"
	"reflect"
	"slices"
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
		if err := db.QueryRow("SELECT coalesce(md5(string_agg(g::text, '|' ORDER BY group_id,version)), '') FROM deploy_run_group_versions g").Scan(&groups); err != nil {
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
			group := deployapi.DeployRunGroupCreateRequest{Name: tc.name, Members: tc.members}
			before := snapshot()
			badStep(t, h, "POST", path, group, tc.field)
			if before != snapshot() {
				t.Fatal("invalid create changed groups or execution state")
			}
		})
	}
}

// TestRunGroupEditVersionsDeletePostgres covers P6-08: a run group can be
// edited in place, saved as a new version, started at any saved version and
// deleted, while stacks already started keep running from their snapshot.
func TestRunGroupEditVersionsDeletePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	var first, second deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "版本一", "version": "1.0", "steps": []stepMap{{"type": "startStep", "name": "初始", "key": "one"}}}, 201, &first)
	h.API("POST", base+"/templates", stepMap{"name": "版本二", "version": "2.0", "steps": []stepMap{{"type": "startStep", "name": "初始", "key": "two"}}}, 201, &second)
	var rg deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "组", "members": []stepMap{{"key": "a", "templateId": first.ID}}}, 201, &rg)
	if rg.Version != "v1" || rg.Revision == "" || rg.UpdatedBy == "" || rg.Members[0].TemplateVersion != "1.0" {
		t.Fatalf("create: %+v", rg)
	}
	path := base + "/run-groups/" + rg.ID
	var got deployapi.RunGroupRecord
	h.API("GET", path, nil, 200, &got)
	if got.Deployment == nil || got.Deployment.Revision == "" || len(got.Deployment.Steps) != 1 || got.Deployment.Steps[0].Key != "a:one" {
		t.Fatalf("missing deployment in group detail: %+v", got.Deployment)
	}
	got.Deployment = nil
	if !reflect.DeepEqual(got, rg) || got.UpdatedAt == "" || got.UpdatedBy == "" || got.Version != "v1" || got.Name != "组" {
		t.Fatalf("get: %+v", got)
	}
	h.API("GET", path+"?version=v9", nil, 404, nil)
	for _, q := range []string{"version=v1&version=v9", "version=", "version=%zz", "revision=bad"} {
		h.API("GET", path+"?"+q, nil, 400, nil)
	}
	edit := stepMap{"expectedRevision": rg.Revision, "name": "组A", "description": "改说明", "members": []stepMap{{"key": "a", "templateId": first.ID}, {"key": "b", "templateId": second.ID, "dependsOn": []string{"a"}}}}
	badStep(t, h, "PUT", path, stepMap{"name": "组A", "members": edit["members"]}, "expectedRevision")
	badStep(t, h, "PUT", path, stepMap{"expectedRevision": rg.Revision, "name": "组A", "members": []stepMap{{"key": "a", "templateId": first.ID, "dependsOn": []string{"a"}}}}, "members[0].dependsOn[0]")
	stale := stepMap{"expectedRevision": "stale", "name": "组A", "members": edit["members"]}
	h.API("PUT", path, stale, 409, nil)
	var edited deployapi.RunGroupRecord
	h.API("PUT", path, edit, 200, &edited)
	if edited.Version != "v1" || edited.Revision == rg.Revision || len(edited.Members) != 2 || edited.Members[1].TemplateVersion != "2.0" || edited.Description != "改说明" {
		t.Fatalf("edit: %+v", edited)
	}
	h.API("PUT", path, edit, 409, nil)

	branch := stepMap{"version": "v1", "expectedRevision": edited.Revision, "name": "组A", "members": []stepMap{{"key": "b", "templateId": second.ID}}}
	h.API("POST", path+"/versions", branch, 409, nil)
	branch["version"] = "a/b"
	badStep(t, h, "POST", path+"/versions", branch, "version")
	branch["version"], branch["description"] = "v2", "只留第二个"
	var v2 deployapi.RunGroupRecord
	h.API("POST", path+"/versions", branch, 201, &v2)
	var reread deployapi.RunGroupRecord
	h.API("GET", path, nil, 200, &reread)
	if reread.Deployment == nil || len(reread.Deployment.Members) != 1 || reread.Deployment.Members[0].TemplateID != second.ID {
		t.Fatalf("expected new member: %+v", reread.Deployment)
	}
	reread.Deployment = nil
	if !reflect.DeepEqual(reread, v2) {
		t.Fatal("保存的组合模板与详情不一致")
	}
	if v2.Version != "v2" || len(v2.Members) != 1 || v2.Members[0].TemplateID != second.ID || v2.Revision == edited.Revision {
		t.Fatalf("branch: %+v", v2)
	}
	var old deployapi.RunGroupRecord
	h.API("GET", path+"?version=v1", nil, 200, &old)
	if old.Deployment == nil || old.Deployment.Revision == "" || len(old.Deployment.Members) != 2 || old.Version != "v1" || len(old.Members) != 2 || old.Description != "改说明" || old.Revision != v2.Revision {
		t.Fatalf("old version: %+v", old)
	}
	var list deployapi.DeployRunGroupList
	rawList := configHTTP(t, h, "GET", base+"/run-groups", nil, 200, &list, nil)
	if bytes.Contains(rawList, []byte(`"members":`)) || bytes.Contains(rawList, []byte(`"updatedBy":`)) {
		t.Fatalf("unexpected group summary: %s", rawList)
	}
	if len(list.Items) != 1 || list.Items[0].Version != "v2" || list.Items[0].Revision != v2.Revision || list.Items[0].MemberCount != 1 {
		t.Fatalf("list shows current version: %+v", list.Items)
	}

	before := versionState(t, h)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": rg.ID, "templateVersion": "v9"}, "templateVersion")
	for _, value := range []any{nil, "", " ", false, 2} {
		badStep(t, h, "POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": rg.ID, "templateVersion": value}, "templateVersion")
		badStep(t, h, "POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": rg.ID, "templateRevision": value}, "templateRevision")
	}
	for _, v := range []string{"v1", "v2"} {
		h.API("POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": rg.ID, "templateVersion": v, "templateRevision": edited.Revision}, 409, nil)
	}
	unchangedVersions(t, h, before)
	var stack deployapi.StackRecord
	h.API("POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": rg.ID, "templateVersion": "v1", "templateRevision": old.Deployment.Revision, "name": "按旧版本"}, 202, &stack)
	if stack.RunGroupVersion != "v1" || len(stack.Members) != 2 {
		t.Fatalf("execute v1: version=%q members=%d", stack.RunGroupVersion, len(stack.Members))
	}
	var current deployapi.StackRecord
	h.API("POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": rg.ID, "name": "按当前版本"}, 202, &current)
	if current.RunGroupVersion != "v2" || len(current.Members) != 1 {
		t.Fatalf("execute current: version=%q members=%d", current.RunGroupVersion, len(current.Members))
	}
	var versions deployapi.RunGroupVersionList
	h.API("GET", path+"/versions", nil, 200, &versions)
	if versions.CurrentVersion != "v2" || versions.Revision != v2.Revision || len(versions.Items) != 2 ||
		versions.Items[0].Version != "v2" || !versions.Items[0].Current || versions.Items[0].DeployCount != 1 || versions.Items[0].MemberCount != 1 ||
		versions.Items[1].Version != "v1" || versions.Items[1].Current || versions.Items[1].DeployCount != 1 || versions.Items[1].MemberCount != 2 {
		t.Fatalf("versions: %+v", versions)
	}
	// Each saved run group version still references the template version it pinned.
	var refs struct {
		Items []struct {
			Version   string
			RunGroups []struct{ ID, Name, Version string }
		}
	}
	h.API("GET", base+"/templates/"+first.ID+"/versions", nil, 200, &refs)
	if len(refs.Items) != 1 || len(refs.Items[0].RunGroups) != 1 || refs.Items[0].RunGroups[0].Version != "v1" || refs.Items[0].RunGroups[0].Name != "组A" {
		t.Fatalf("first template references: %+v", refs.Items)
	}
	h.API("GET", base+"/templates/"+second.ID+"/versions", nil, 200, &refs)
	if len(refs.Items) != 1 || len(refs.Items[0].RunGroups) != 2 {
		t.Fatalf("second template references: %+v", refs.Items)
	}

	for _, q := range []string{"revision=" + v2.Revision + "&revision=stale", "revision=", "revision=%zz", "version=v1"} {
		h.API("DELETE", path+"?"+q, nil, 400, nil)
	}
	h.API("DELETE", path+"?revision=stale", nil, 409, nil)
	h.API("DELETE", path+"?revision="+v2.Revision, nil, 200, nil)
	h.API("GET", path, nil, 404, nil)
	h.API("GET", path+"/versions", nil, 404, nil)
	h.API("POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": rg.ID}, 404, nil)
	h.API("DELETE", path, nil, 404, nil)
	// D61: the group and both versions stay, with who removed it; the list no
	// longer shows it.
	var deletedBy string
	var keptVersions int
	if err := db.QueryRow(`SELECT deleted_by,(SELECT count(*) FROM deploy_run_group_versions WHERE group_id=g.id)
 FROM deploy_run_groups g WHERE id=$1 AND deleted_at IS NOT NULL`, rg.ID).Scan(&deletedBy, &keptVersions); err != nil || deletedBy != rg.UpdatedBy || keptVersions != 2 {
		t.Fatalf("soft delete by=%q versions=%d err=%v", deletedBy, keptVersions, err)
	}
	h.API("GET", base+"/run-groups", nil, 200, &list)
	if len(list.Items) != 0 {
		t.Fatalf("deleted group still listed: %+v", list.Items)
	}
	var kept deployapi.StackRecord
	h.API("GET", base+"/stacks/"+stack.ID, nil, 200, &kept)
	if kept.RunGroupID != rg.ID || kept.RunGroupVersion != "v1" || kept.RunGroupName != "组A" {
		t.Fatalf("stack after delete: %+v", kept)
	}
	h.API("GET", base+"/templates/"+second.ID+"/versions", nil, 200, &refs)
	if len(refs.Items[0].RunGroups) != 0 {
		t.Fatalf("deleted group still referenced: %+v", refs.Items)
	}
	var audits []string
	rows, err := db.Query(`SELECT action FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 ORDER BY occurred_at,id`, h.EnvID, rg.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		audits = append(audits, action)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"deploy.rungroup.create", "deploy.rungroup.update", "deploy.rungroup.version", "deploy.rungroup.delete"}; !slices.Equal(audits, want) {
		t.Fatalf("audits=%v want %v", audits, want)
	}
}

// One member may declare a parameter sensitive and another not. Then the value
// is kept out of the group stack.
func TestRunGroupSensitiveParameterPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	var plain, private deployapi.TemplateRecord
	input := versionInput("start")
	input["parameters"] = []stepMap{{"key": "shared", "type": "string"}, {"key": "ordinary", "type": "string"}}
	h.API("POST", base+"/templates", input, 201, &plain)
	input["parameters"] = []stepMap{{"key": "shared", "type": "string", "sensitive": true}}
	h.API("POST", base+"/templates", input, 201, &private)
	var group deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "两种声明", "members": []stepMap{
		{"templateId": plain.ID}, {"templateId": private.ID, "dependsOn": []string{"m1"}},
	}}, 201, &group)
	if group.Members[0].Key != "m1" || group.Members[1].Key != "m2" {
		t.Fatalf("member keys: %+v", group.Members)
	}
	var st, detail deployapi.StackRecord
	h.API("POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": group.ID, "parameters": stepMap{"shared": "isolated-marker", "ordinary": "visible"}}, 202, &st)
	h.API("GET", base+"/stacks/"+st.ID, nil, 200, &detail)
	for _, record := range []deployapi.StackRecord{st, detail} {
		if _, ok := record.Parameters["shared"]; ok || record.Parameters["ordinary"] != "visible" {
			t.Fatalf("parameters: %v", record.Parameters)
		}
	}
	var saved bool
	if err := h.EnvDB().QueryRow(`SELECT row_to_json(s)::text LIKE '%isolated-marker%' FROM deploy_stacks s WHERE id=$1`, st.ID).Scan(&saved); err != nil || saved {
		t.Fatalf("sensitive value saved: %v %v", saved, err)
	}
}

func TestStackKeepsSensitiveParametersOutPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	var tpl deployapi.TemplateRecord
	input := versionInput("begin")
	input["parameters"] = []stepMap{{"key": "visible", "type": "string"}, {"key": "privateChoice", "type": "string", "sensitive": true}}
	h.API("POST", base+"/templates", input, 201, &tpl)
	var stack deployapi.StackRecord
	h.API("POST", base+"/stacks", stepMap{"templateId": tpl.ID, "parameters": stepMap{"visible": "keep-value", "privateChoice": "new-marker"}}, 202, &stack)
	for _, path := range []string{"/records", "/stacks/" + stack.ID} {
		body := configHTTP(t, h, "GET", base+path, nil, 200, nil, nil)
		wantPublic := path != "/records"
		if bytes.Contains(body, []byte("new-marker")) || bytes.Contains(body, []byte("keep-value")) != wantPublic {
			t.Errorf("%s: %s", path, body)
		}
	}
	var saved bool
	if err := h.EnvDB().QueryRow(`SELECT row_to_json(s)::text LIKE '%new-marker%' FROM deploy_stacks s WHERE id=$1`, stack.ID).Scan(&saved); err != nil || saved {
		t.Fatalf("sensitive value saved: %v %v", saved, err)
	}
}
