package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// Optional inputs may still be mandatory output keys.
func TestDeploymentZeroValueJSON(t *testing.T) {
	for _, tc := range []struct {
		value    any
		original map[string]string
	}{
		{contract.StackOpsCommand{}, map[string]string{"timeoutSeconds": "0", "paramMappings": "null", "id": `""`}},
		{contract.StackOpsCheck{}, map[string]string{"timeoutSeconds": "0", "id": `""`}},
		{stackparams.CreateInput{}, map[string]string{"parameters": "null", "configLabelIds": "null", "parameterSourceRevision": `""`}},
		{apicall.APICallRuleInput{}, map[string]string{"authType": `""`, "credentials": "{}"}},
	} {
		data, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		for key, want := range tc.original {
			if got := string(fields[key]); got != want {
				t.Errorf("%T.%s: got %q, want %q", tc.value, key, got, want)
			}
		}
	}
}

func TestRunGroupValidationUnit(t *testing.T) {
	type members = []deployapi.RunGroupMember
	for _, tc := range []struct {
		name, group string
		members     members
		want        []string // "field message part"
	}{
		{"diamond", "g", members{{TemplateID: "t"}, {Key: "db", TemplateID: "t", DependsOn: []string{"m1"}}, {TemplateID: "t", DependsOn: []string{"m1"}}, {Key: "app", TemplateID: "t", DependsOn: []string{"db", "m3"}}}, nil},
		{"empty", "  ", nil, []string{"name 名称", "members 至少"}},
		{"no template", "g", members{{Key: "a", TemplateID: " \t "}}, []string{"members[0].templateId 选择"}},
		{"duplicate", "g", members{{Key: "x", TemplateID: "t"}, {Key: "x", TemplateID: "t"}, {Key: "y", TemplateID: "t", DependsOn: []string{"x"}}},
			[]string{"members[1].key 重复", "members[2].dependsOn[0] 多个成员"}},
		{"default key taken", "g", members{{TemplateID: "t"}, {Key: "m1", TemplateID: "t"}}, []string{"members[1].key 重复"}},
		{"later default key taken", "g", members{{Key: "m2", TemplateID: "t"}, {TemplateID: "t"}}, []string{"members[1].key 重复"}},
		{"characters", "g", members{{Key: "   ", TemplateID: "t"}, {Key: " pad ", TemplateID: "t"}, {Key: "line\nbreak", TemplateID: "t"}, {Key: "a:b", TemplateID: "t"},
			{Key: "valid", TemplateID: "t", DependsOn: []string{"", " valid ", "a:b"}}},
			[]string{"members[0].key 不能为空", "members[1].key 空格", "members[2].key 控制字符", "members[3].key 冒号",
				"members[4].dependsOn[0] 不能为空", "members[4].dependsOn[1] 空格", "members[4].dependsOn[2] 冒号"}},
		{"self, repeated, missing", "g", members{{TemplateID: "t", DependsOn: []string{"m1"}}, {Key: "svc", TemplateID: "t", DependsOn: []string{"m1", "m1", "svc", "ghost"}}},
			[]string{"members[0].dependsOn[0] 自身", "members[1].dependsOn[1] 重复", "members[1].dependsOn[2] 自身", "members[1].dependsOn[3] 找不到"}},
		{"later member", "g", members{{Key: "a", TemplateID: "t", DependsOn: []string{"b"}}, {Key: "b", TemplateID: "t", DependsOn: []string{"a"}}}, []string{"members[0].dependsOn[0] 排在前面"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			got := deployapi.ValidateRunGroup(tc.group, tc.members)
			for i, f := range got {
				paths = append(paths, f.Field+" "+f.Message)
				if i < len(tc.want) {
					field, message, _ := strings.Cut(tc.want[i], " ")
					if f.Field != field || !strings.Contains(f.Message, message) {
						t.Errorf("%s: %s, want %s", f.Field, f.Message, tc.want[i])
					}
				}
				for _, m := range tc.members {
					if len(m.Key) > 2 && strings.Contains(f.Message, m.Key) {
						t.Errorf("message repeats the input: %s", f.Message)
					}
				}
			}
			if len(got) != len(tc.want) {
				t.Errorf("fields %q, want %q", paths, tc.want)
			}
		})
	}
	filled := members{{Key: "db"}, {}}
	if deployapi.ValidateRunGroup("g", filled); filled[0].Key != "db" || filled[1].Key != "m2" {
		t.Errorf("keys %q %q", filled[0].Key, filled[1].Key)
	}
}

// TestRunGroupExecutionPostgres runs groups to the end without any host.
func TestRunGroupExecutionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	createTpl := func(name string, steps []stepMap) deployapi.TemplateRecord {
		t.Helper()
		var rec deployapi.TemplateRecord
		h.API(http.MethodPost, base+"/templates", stepMap{
			"name":    name,
			"version": "1.0.0",
			"steps":   steps,
		}, http.StatusCreated, &rec)
		return rec
	}

	tplA := createTpl("rg-val-base", []stepMap{
		{"key": "s1", "name": "准备", "type": "startStep"},
		{"key": "s2", "name": "就绪", "type": "startStep", "dependsOn": []string{"s1"}},
	})
	tplB := createTpl("rg-val-app", []stepMap{
		{"key": "t1", "name": "发布", "type": "startStep"},
		{"key": "t2", "name": "收尾", "type": "startStep", "dependsOn": []string{"t1"}},
	})
	tplTail := createTpl("rg-val-tail", []stepMap{
		{"key": "c", "name": "单键步骤", "type": "startStep"},
	})

	// A member without a key is m1, and the next one waits for its last step.
	aliasGroupReq := deployapi.DeployRunGroupCreateRequest{
		Name: "成员标识留空",
		Members: []deployapi.RunGroupMember{
			{Key: "", TemplateID: tplA.ID},
			{Key: "b", TemplateID: tplB.ID, DependsOn: []string{"m1"}},
		},
	}
	var createdAlias deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", aliasGroupReq, http.StatusCreated, &createdAlias)

	var aliasStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"templateKind": "group", "templateId": createdAlias.ID, "name": "别名执行"}, http.StatusAccepted, &aliasStack)
	for i := 0; i < 6; i++ {
		_, _ = h.Server.Execution.AdvanceRun(t.Context(), aliasStack.ExecutionRunID)
	}
	aliasRun, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, aliasStack.ExecutionRunID)
	if err != nil || aliasRun.Status != execution.StatusSucceeded || len(aliasRun.Steps) != 4 {
		t.Fatalf("alias run failed: status=%s steps=%d err=%v", aliasRun.Status, len(aliasRun.Steps), err)
	}
	if aliasRun.Steps[0].StepKey != "m1:s1" || aliasRun.Steps[1].StepKey != "m1:s2" ||
		aliasRun.Steps[2].StepKey != "b:t1" || !slices.Equal(aliasRun.Steps[2].DependsOn, []string{"m1:s2"}) {
		t.Fatalf("unexpected alias execution DAG: %+v", aliasRun.Steps)
	}

	diamondReq := deployapi.DeployRunGroupCreateRequest{
		Name: "菱形可执行组合模板",
		Members: []deployapi.RunGroupMember{
			{Key: "", TemplateID: tplA.ID},
			{Key: "db", TemplateID: tplB.ID, DependsOn: []string{"m1"}},
			{Key: "cache", TemplateID: tplB.ID, DependsOn: []string{"m1"}},
			{Key: "app", TemplateID: tplA.ID, DependsOn: []string{"db", "cache"}},
		},
	}
	var createdDiamond deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", diamondReq, http.StatusCreated, &createdDiamond)
	var diamondStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"templateKind": "group", "templateId": createdDiamond.ID, "name": "菱形执行"}, http.StatusAccepted, &diamondStack)
	for i := 0; i < 8; i++ {
		_, _ = h.Server.Execution.AdvanceRun(t.Context(), diamondStack.ExecutionRunID)
	}
	diamondRun, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, diamondStack.ExecutionRunID)
	if err != nil || diamondRun.Status != execution.StatusSucceeded || len(diamondRun.Steps) != 8 {
		t.Fatalf("diamond run failed: status=%s steps=%d err=%v", diamondRun.Status, len(diamondRun.Steps), err)
	}
	if diamondRun.Steps[6].StepKey != "app:s1" || !slices.Equal(diamondRun.Steps[6].DependsOn, []string{"db:t2", "cache:t2"}) {
		t.Fatalf("unexpected diamond join deps: step=%+v", diamondRun.Steps[6])
	}

	// P-05: inside a template, a step with no explicit dependency after two parallel
	// branches waits for both, and a dependent member waits for both open ends.
	tplFan := createTpl("rg-val-fan", []stepMap{
		{"key": "f0", "name": "准备", "type": "startStep"},
		{"key": "fa", "name": "分支甲", "type": "startStep", "dependsOn": []string{"f0"}},
		{"key": "fb", "name": "分支乙", "type": "startStep", "dependsOn": []string{"f0"}},
		{"key": "fj", "name": "汇合", "type": "startStep"},
	})
	tplEnds := createTpl("rg-val-ends", []stepMap{
		{"key": "e0", "name": "准备", "type": "startStep"},
		{"key": "ea", "name": "末端甲", "type": "startStep", "dependsOn": []string{"e0"}},
		{"key": "eb", "name": "末端乙", "type": "startStep", "dependsOn": []string{"e0"}},
	})
	var fanGroup deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", deployapi.DeployRunGroupCreateRequest{Name: "并行分支汇合", Members: []deployapi.RunGroupMember{
		{Key: "fan", TemplateID: tplFan.ID},
		{Key: "ends", TemplateID: tplEnds.ID},
		{Key: "after", TemplateID: tplTail.ID, DependsOn: []string{"ends"}},
	}}, http.StatusCreated, &fanGroup)
	var fanStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"templateKind": "group", "templateId": fanGroup.ID, "name": "并行分支"}, http.StatusAccepted, &fanStack)
	fanRun, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, fanStack.ExecutionRunID)
	if err != nil {
		t.Fatal(err)
	}
	fanDeps := map[string][]string{}
	for _, st := range fanRun.Steps {
		fanDeps[st.StepKey] = st.DependsOn
	}
	if !slices.Equal(fanDeps["fan:fj"], []string{"fan:fa", "fan:fb"}) {
		t.Fatalf("join after parallel branches should wait for both, got %v", fanDeps["fan:fj"])
	}
	if !slices.Equal(fanDeps["after:c"], []string{"ends:ea", "ends:eb"}) {
		t.Fatalf("dependent member should wait for every open end, got %v", fanDeps["after:c"])
	}
	h.API(http.MethodPost, base+"/stacks/"+fanStack.ID+"/actions/cancel", nil, http.StatusOK, nil)

}
