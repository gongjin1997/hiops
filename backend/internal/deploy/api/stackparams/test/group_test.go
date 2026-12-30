package stackparams_test

import (
	"bytes"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/testkit/sampleproduct"
	"slices"
	"testing"
)

func createGroup(t *testing.T, h *sampleproduct.ClusterHarness, templates ...selection) string {
	t.Helper()
	members := make([]obj, 0, len(templates))
	for i, tpl := range templates {
		m := obj{"key": string('a' + rune(i)), "templateId": tpl.TemplateID, "templateVersion": tpl.TemplateVersion}
		if i > 0 {
			m["dependsOn"] = []string{"a"}
		}
		members = append(members, m)
	}
	var saved deployapi.RunGroupRecord
	call(t, h, "POST", base(h)+"/run-groups", obj{"name": "环境准备", "members": members}, 201, &saved, nil)
	return saved.ID
}
func groupDefinition(t *testing.T, h *sampleproduct.ClusterHarness, id string) (deployapi.RunGroupRecord, selection) {
	t.Helper()
	var detail deployapi.RunGroupRecord
	call(t, h, "GET", base(h)+"/run-groups/"+id+"?version=v1", nil, 200, &detail, nil)
	if detail.Deployment == nil || detail.Deployment.Revision == "" || detail.Version != "v1" {
		t.Fatal("missing deployment")
	}
	return detail, selection{TemplateKind: stackparams.Group, TemplateID: id, TemplateVersion: detail.Version, TemplateRevision: detail.Deployment.Revision, ConfigLabelIDs: []string{}, ManualKeys: []string{}}
}

func TestGroupParameterSourcesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	tpl := ordinary(t, h)
	id := createGroup(t, h, tpl, tpl)
	group, in := groupDefinition(t, h, id)
	d := group.Deployment
	if len(d.Steps) != 2 || d.Steps[1].Key != "b:s" || !slices.Equal(d.Steps[1].DependsOn, []string{"a:s"}) || len(d.Parameters) != 5 || !slices.Equal(d.ParameterMembers["region"], []string{"a", "b"}) || len(d.Issues) > 0 {
		t.Fatal("unexpected group dependencies or parameter members")
	}
	envValue(t, h, "region", "east", false)
	p := read(t, h, in)
	expect(t, p, "region", "environment", "east")
	before := count(t, h)
	envValue(t, h, "region", "west", false)
	call(t, h, "POST", stacks(h), submit(in, p, nil), 409, nil, nil)
	if count(t, h) != before {
		t.Fatal("stale configuration accepted")
	}
	p = read(t, h, in)
	expect(t, p, "region", "environment", "west")
	var stack deployapi.StackRecord
	raw := call(t, h, "POST", stacks(h), submit(in, p, nil), 202, &stack, nil)
	if bytes.Contains(raw, []byte("west")) || stack.RunGroupID != id || len(stack.Members) != 2 || len(stack.Run.Steps) != 2 || !slices.Equal(stack.Run.Steps[1].DependsOn, d.Steps[1].DependsOn) {
		t.Fatal("group snapshot differs from preview or exposes configuration")
	}

	// 编辑相同版本的成员，无需保存组合也会使部署修订失效。
	update := obj{"expectedRevision": tpl.TemplateRevision, "name": "fixture", "steps": []obj{{"key": "changed", "name": "new", "type": "startStep"}}, "parameters": []obj{{"key": "region", "type": "string", "required": true}}}
	call(t, h, "PUT", base(h)+"/templates/"+tpl.TemplateID, update, 200, nil, nil)
	before = count(t, h)
	call(t, h, "POST", endpoint(h), in, 409, nil, nil)
	call(t, h, "POST", stacks(h), submit(in, p, nil), 409, nil, nil)
	call(t, h, "POST", stacks(h), obj{"templateKind": "group", "templateId": id, "templateVersion": "v1", "templateRevision": in.TemplateRevision, "parameters": obj{"region": "custom"}}, 409, nil, nil)
	if count(t, h) != before {
		t.Fatal("member edit not detected")
	}
	current, next := groupDefinition(t, h, id)
	if current.Revision != group.Revision || next.TemplateRevision == in.TemplateRevision || current.Deployment.Steps[0].Key != "a:changed" {
		t.Fatal("bad revision after editing member")
	}
	p = read(t, h, next)
	expect(t, p, "region", "environment", "west")
	call(t, h, "POST", stacks(h), submit(next, p, nil), 202, nil, nil)
}

func TestGroupParameterConflictsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	left := seed(t, h, []obj{{"key": "port", "type": "string", "defaultValue": "80"}, {"key": "credential", "type": "string", "defaultValue": "not-for-display"}, {"key": "flag", "type": "bool", "defaultValue": "false"}})
	right := seed(t, h, []obj{{"key": "port", "type": "string", "defaultValue": "81"}, {"key": "credential", "type": "string", "sensitive": true, "required": true}, {"key": "flag", "type": "bool", "required": true}})
	for _, seq := range [][]selection{{left, right, left}, {right, left}} {
		id := createGroup(t, h, seq...)
		group, in := groupDefinition(t, h, id)
		params := group.Deployment.Parameters
		if len(params) != 3 || params[0].DefaultValue != "" || !params[0].Required || !params[1].Sensitive || !params[1].Required || params[1].DefaultValue != "" || params[2].DefaultValue != "false" || !params[2].Required {
			t.Fatal("merge depends on member order")
		}
		body := obj{"templateKind": "group", "templateId": id, "templateVersion": "v1", "templateRevision": in.TemplateRevision}
		call(t, h, "POST", stacks(h), body, 422, nil, nil)
		body["parameters"] = obj{"port": "85", "credential": "private-marker"}
		call(t, h, "POST", stacks(h), body, 202, nil, nil)
	}
	mismatch := seed(t, h, []obj{{"key": "port", "type": "bool"}})
	id := createGroup(t, h, left, mismatch)
	group, in := groupDefinition(t, h, id)
	if len(group.Deployment.Issues) == 0 {
		t.Fatal("missing type conflict")
	}
	call(t, h, "POST", endpoint(h), in, 422, nil, nil)
	call(t, h, "POST", stacks(h), obj{"templateKind": "group", "templateId": id}, 422, nil, nil)
}
