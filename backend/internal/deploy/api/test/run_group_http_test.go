package api_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func seedGroup(t *testing.T, h *sampleproduct.ClusterHarness, name string, members []deployapi.RunGroupMember) string {
	t.Helper()
	id := store.UID()
	raw, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, h.EnvDB(), `WITH g AS (
 INSERT INTO deploy_run_groups(id,app_id,name) VALUES($1,$2,$3) RETURNING id,current_version)
 INSERT INTO deploy_run_group_versions(group_id,version,members,updated_by)
 SELECT id,current_version,$4,'fixture' FROM g`, id, h.EnvServer().LegacyAppID(), name, raw)
	return id
}

func TestRunGroupValidationRejectsWithoutSideEffectsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	var tpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "组合检查", "version": "1.0", "steps": []stepMap{{"type": "startStep", "name": "初始", "key": "one"}}}, 201, &tpl)
	path := base + "/run-groups"
	snapshot := func() string {
		t.Helper()
		return versionState(t, h) + deploymentState(t, db)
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
			if tc.name != "unavailable" {
				before := snapshot()
				badStep(t, h, "POST", path, group, tc.field)
				if before != snapshot() {
					t.Fatal("invalid create changed groups or execution state")
				}
			}
			id := seedGroup(t, h, group.Name, group.Members)
			before := snapshot()
			badStep(t, h, "POST", path+"/"+id+"/execute", stepMap{}, tc.field)
			if before != snapshot() {
				t.Fatal("invalid group launch changed stored data")
			}
		})
	}
}

// TestRunGroupEditVersionsDeletePostgres covers P6-08: a run group can be
// edited in place, saved as a new version, started at any saved version and
// deleted, while stacks already started keep running from their snapshot.
func TestRunGroupGraphAndWriteContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	var tpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "初始化", "steps": []stepMap{{"type": "startStep", "key": "start", "name": "开始"}}}, 201, &tpl)
	members := []stepMap{{"templateId": tpl.ID}, {"templateId": tpl.ID, "key": "api", "dependsOn": []string{"m1"}}}
	var group deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "启动", "members": members}, 201, &group)
	path := base + "/run-groups/" + group.ID
	var graph struct {
		Nodes []struct{ ID string }
		Edges []struct{ From, To string }
	}
	h.API("GET", path+"/graph", nil, 200, &graph)
	if len(graph.Nodes) != 2 || graph.Nodes[0].ID != "m1" || len(graph.Edges) != 1 || graph.Edges[0].From != graph.Nodes[0].ID || graph.Edges[0].To != graph.Nodes[1].ID {
		t.Errorf("graph does not match execution keys: %+v", graph)
	}
	branch := stepMap{"expectedRevision": group.Revision, "version": "v2", "name": "新组", "members": members}
	h.API("PUT", path, branch, 400, nil)
	h.API("POST", base+"/run-groups", branch, 400, nil)
	h.API("POST", path+"/execute", stepMap{"groupVersion": "v1"}, 400, nil)
	h.API("POST", path+"/versions", branch, 201, nil)
}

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
	if got.Revision != rg.Revision || got.Version != "v1" || got.Name != "组" {
		t.Fatalf("get: %+v", got)
	}
	h.API("GET", path+"?version=v9", nil, 404, nil)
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
	firstWrite := func() string {
		t.Helper()
		var stamp string
		if err := db.QueryRow(`SELECT xmin::text FROM deploy_run_group_versions WHERE group_id=$1 AND version='v1'`, rg.ID).Scan(&stamp); err != nil {
			t.Fatal(err)
		}
		return stamp
	}
	original := firstWrite()

	branch := stepMap{"version": "v1", "expectedRevision": edited.Revision, "name": "组A", "members": []stepMap{{"key": "b", "templateId": second.ID}}}
	h.API("POST", path+"/versions", branch, 409, nil)
	branch["version"] = "a/b"
	badStep(t, h, "POST", path+"/versions", branch, "version")
	branch["version"], branch["description"] = "v2", "只留第二个"
	var v2 deployapi.RunGroupRecord
	h.API("POST", path+"/versions", branch, 201, &v2)
	if firstWrite() != original {
		t.Fatal("branch rewrote the previous version")
	}
	if v2.Version != "v2" || len(v2.Members) != 1 || v2.Members[0].TemplateID != second.ID || v2.Revision == edited.Revision {
		t.Fatalf("branch: %+v", v2)
	}
	var old deployapi.RunGroupRecord
	h.API("GET", path+"?version=v1", nil, 200, &old)
	if old.Version != "v1" || len(old.Members) != 2 || old.Description != "改说明" || old.Revision != v2.Revision {
		t.Fatalf("old version: %+v", old)
	}
	var list deployapi.DeployRunGroupList
	h.API("GET", base+"/run-groups", nil, 200, &list)
	if len(list.Items) != 1 || list.Items[0].Version != "v2" || list.Items[0].Revision != v2.Revision || len(list.Items[0].Members) != 1 {
		t.Fatalf("list shows current version: %+v", list.Items)
	}

	badStep(t, h, "POST", path+"/execute", stepMap{"version": "v9"}, "version")
	var stack deployapi.StackRecord
	h.API("POST", path+"/execute", stepMap{"version": "v1", "name": "按旧版本"}, 202, &stack)
	if stack.RunGroupVersion != "v1" || len(stack.Members) != 2 {
		t.Fatalf("execute v1: version=%q members=%d", stack.RunGroupVersion, len(stack.Members))
	}
	var current deployapi.StackRecord
	h.API("POST", path+"/execute", stepMap{"name": "按当前版本"}, 202, &current)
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

	h.API("DELETE", path+"?revision=stale", nil, 409, nil)
	h.API("DELETE", path+"?revision="+v2.Revision, nil, 200, nil)
	h.API("GET", path, nil, 404, nil)
	h.API("GET", path+"/versions", nil, 404, nil)
	h.API("POST", path+"/execute", stepMap{}, 404, nil)
	h.API("DELETE", path, nil, 404, nil)
	var deletedBy string
	var marked bool
	var keptVersions int
	if err := db.QueryRow(`SELECT g.deleted_by,g.deleted_at IS NOT NULL,count(*)
 FROM deploy_run_groups g JOIN deploy_run_group_versions v ON v.group_id=g.id WHERE g.id=$1 GROUP BY g.id`, rg.ID).Scan(&deletedBy, &marked, &keptVersions); err != nil || deletedBy != rg.UpdatedBy || !marked || keptVersions != 2 || firstWrite() != original {
		t.Fatalf("soft delete by=%q marked=%v versions=%d err=%v", deletedBy, marked, keptVersions, err)
	}
	h.API("GET", base+"/run-groups", nil, 200, &list)
	if len(list.Items) != 0 {
		t.Fatalf("deleted group still listed: %+v", list.Items)
	}
	var kept deployapi.StackRecord
	h.API("GET", base+"/stacks/"+stack.ID, nil, 200, &kept)
	if kept.RunGroupID != rg.ID || kept.RunGroupVersion != "v1" {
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

func TestRunGroupVersionSensitiveParameterPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	var tpl deployapi.TemplateRecord
	input := versionInput("start")
	input["parameters"] = []stepMap{{"key": "sharedInput", "type": "string", "sensitive": true}, {"key": "ordinary", "type": "string"}}
	h.API("POST", base+"/templates", input, 201, &tpl)
	// 同一参数仅在一个成员版本标为敏感，整个运行组都不能写入公开参数。
	h.API("POST", base+"/templates/"+tpl.ID+"/versions", stepMap{"version": "two", "expectedRevision": tpl.Revision, "parameters": []stepMap{{"key": "sharedInput", "type": "string"}, {"key": "ordinary", "type": "string"}}}, 201, nil)
	db := h.EnvDB()
	var group deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "历史参数", "members": []stepMap{
		{"key": "a", "templateId": tpl.ID, "templateVersion": "two"},
		{"key": "b", "templateId": tpl.ID, "templateVersion": "one", "dependsOn": []string{"a"}},
	}}, 201, &group)
	var st deployapi.StackRecord
	h.API("POST", base+"/run-groups/"+group.ID+"/execute", stepMap{"parameters": stepMap{"sharedInput": "isolated-marker", "ordinary": "visible"}}, 202, &st)
	var saved bool
	if err := db.QueryRow(`SELECT parameters ? 'sharedInput' FROM deploy_stacks WHERE id=$1`, st.ID).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if saved {
		t.Fatal("protected member value persisted in stack parameters")
	}
	// 读取时也按冻结版本的敏感标记过滤。
	writeFixture(t, db, `UPDATE deploy_stacks SET parameters=jsonb_set(parameters,'{sharedInput}','"old-marker"') WHERE id=$1`, st.ID)
	var detail deployapi.StackRecord
	h.API("GET", base+"/stacks/"+st.ID, nil, 200, &detail)
	for _, record := range []deployapi.StackRecord{st, detail} {
		if _, ok := record.Parameters["sharedInput"]; ok || record.Parameters["ordinary"] != "visible" {
			t.Fatal("sensitive parameter exposed or ordinary parameter lost")
		}
	}
}

func TestStackHistoryProtectsParametersPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	var tpl deployapi.TemplateRecord
	input := versionInput("begin")
	input["parameters"] = []stepMap{{"key": "visible", "type": "string"}, {"key": "privateChoice", "type": "string", "sensitive": true}}
	h.API("POST", base+"/templates", input, 201, &tpl)
	var stack deployapi.StackRecord
	h.API("POST", base+"/stacks", stepMap{"templateId": tpl.ID, "parameters": stepMap{"visible": "keep-value", "privateChoice": "new-marker"}}, 202, &stack)
	if _, ok := stack.Parameters["privateChoice"]; ok {
		t.Fatal("unexpected sensitive field at admission")
	}
	// Verify both projections independently of the write-side filter.
	db := h.EnvDB()
	writeFixture(t, db, `UPDATE deploy_stacks SET parameters=jsonb_set(parameters,'{privateChoice}','"p608-history-only"') WHERE id=$1`, stack.ID)
	list := configHTTP(t, h, "GET", base+"/stacks", nil, 200, nil, nil)
	if bytes.Contains(list, []byte("p608-history-only")) || bytes.Contains(list, []byte("keep-value")) {
		t.Error("list exposed parameters")
	}
	detail := configHTTP(t, h, "GET", base+"/stacks/"+stack.ID, nil, 200, nil, nil)
	if bytes.Contains(detail, []byte("p608-history-only")) || !bytes.Contains(detail, []byte("keep-value")) {
		t.Error("detail must retain only the visible parameter")
	}
	// A missing revision must not fall back to today's declarations.
	writeFixture(t, db, `UPDATE deploy_stacks SET binding=jsonb_set(binding,'{templateRevision}','"missing"') WHERE id=$1`, stack.ID)
	var unavailable deployapi.StackRecord
	h.API("GET", base+"/stacks/"+stack.ID, nil, 200, &unavailable)
	if len(unavailable.Parameters) != 0 {
		t.Fatal("unverified parameter values projected")
	}
	var kept bool
	if err := db.QueryRow(`SELECT parameters->>'privateChoice'='p608-history-only' FROM deploy_stacks WHERE id=$1`, stack.ID).Scan(&kept); err != nil || !kept {
		t.Fatal("historical storage changed")
	}
}
