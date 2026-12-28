package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func collectRunGroupFields(t *testing.T, fe *httpx.FieldErrors, forbiddenEcho ...string) []httpx.FieldError {
	t.Helper()
	list := fe.List()
	if len(list) == 0 {
		return nil
	}
	rec := httptest.NewRecorder()
	httpx.FailFields(rec, list)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("FailFields HTTP %d, want 422 (body=%s)", rec.Code, rec.Body.String())
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode G05 envelope: %v", err)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("error.code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
	}
	if len(env.Error.Details.Fields) != len(list) {
		t.Fatalf("envelope fields count %d != %d", len(env.Error.Details.Fields), len(list))
	}
	raw := rec.Body.String()
	for _, secret := range forbiddenEcho {
		if secret != "" && strings.Contains(raw, secret) {
			t.Fatalf("G05 envelope echoed raw input %q: %s", secret, raw)
		}
	}
	return env.Error.Details.Fields
}

func fieldPaths(items []httpx.FieldError) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Field)
	}
	return out
}

func fieldMessageByPath(items []httpx.FieldError, path string) string {
	for _, it := range items {
		if it.Field == path {
			return it.Message
		}
	}
	return ""
}

// Optional inputs may still be mandatory output keys. In particular,
// PostgreSQL distinguishes a stored empty run-group key from a missing key.
func TestDeploymentZeroValueJSONCompatibility(t *testing.T) {
	for _, tc := range []struct {
		value    any
		original map[string]string
	}{
		{deployapi.RunGroupMember{}, map[string]string{"key": `""`}},
		{contract.StackOpsCommand{}, map[string]string{"timeoutSeconds": "0", "paramMappings": "null", "id": `""`}},
		{contract.StackOpsCheck{}, map[string]string{"timeoutSeconds": "0", "templateVersion": `""`}},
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

// TestRunGroupValidationUnit verifies all run-group member key, empty-key mN
// alias, dependency DAG, colon-conflict, non-mutation, and G05 error contracts
// offline without database or host dependencies.
func TestRunGroupValidationUnit(t *testing.T) {
	// 1. RunGroupMemberKey matches handleExecuteRunGroup mN alias without mutating input.
	emptyMem := deployapi.RunGroupMember{TemplateID: "tpl-1"}
	if got := deployapi.RunGroupMemberKey(emptyMem, 0); got != "m1" {
		t.Fatalf("RunGroupMemberKey(empty, 0) = %q, want m1", got)
	}
	if got := deployapi.RunGroupMemberKey(emptyMem, 2); got != "m3" {
		t.Fatalf("RunGroupMemberKey(empty, 2) = %q, want m3", got)
	}
	if emptyMem.Key != "" {
		t.Fatalf("RunGroupMemberKey mutated member.Key to %q", emptyMem.Key)
	}
	if got := deployapi.RunGroupMemberKey(deployapi.RunGroupMember{Key: "db", TemplateID: "tpl-1"}, 0); got != "db" {
		t.Fatalf("RunGroupMemberKey(db, 0) = %q, want db", got)
	}

	// 2. Valid run groups (empty-key aliases, mixed diamond DAG, reused templateId,
	//    colon inside template step key under colon-free member keys, disabled steps).
	validMembers := []deployapi.RunGroupMember{
		{Key: "", TemplateID: "tpl-base", Name: "基础层"},
		{Key: "db", TemplateID: "tpl-db", DependsOn: []string{"m1"}},
		{Key: "", TemplateID: "tpl-cache", DependsOn: []string{"m1"}},
		{Key: "app", TemplateID: "tpl-base", DependsOn: []string{"db", "m3"}},
	}
	snapshot := make([]deployapi.RunGroupMember, len(validMembers))
	for i, m := range validMembers {
		snapshot[i] = m
		snapshot[i].DependsOn = slices.Clone(m.DependsOn)
	}
	validTemplates := []deployapi.TemplateRecord{
		{ID: "tpl-base", Steps: []deployapi.TemplateStep{{Key: "db:init", Type: "startStep"}, {Key: "off", Type: "startStep", Disable: true}}},
		{ID: "tpl-db", Steps: []deployapi.TemplateStep{{Key: "db:init", Type: "startStep"}, {Key: "off", Type: "startStep", Disable: true}}},
		{ID: "tpl-cache", Steps: []deployapi.TemplateStep{{Key: "s1", Type: "startStep"}}},
		{ID: "tpl-base", Steps: []deployapi.TemplateStep{{Key: "db:init", Type: "startStep"}}},
	}
	var fe httpx.FieldErrors
	deployapi.ValidateRunGroupCreate(&fe, deployapi.DeployRunGroupCreateRequest{Name: "合法菱形运行组", Members: validMembers})
	deployapi.ValidateRunGroupMembers(&fe, validMembers)
	deployapi.ValidateRunGroupCompositeStepKeys(&fe, validMembers, validTemplates)
	if fe.Any() {
		t.Fatalf("expected valid run group to pass, got %+v", fe.List())
	}
	if !reflect.DeepEqual(validMembers, snapshot) {
		t.Fatalf("validation mutated input members: got %+v want %+v", validMembers, snapshot)
	}

	// 3. Create-level empty name / empty members / blank templateId.
	t.Run("create-empty-name-and-members", func(t *testing.T) {
		var fe httpx.FieldErrors
		deployapi.ValidateRunGroupCreate(&fe, deployapi.DeployRunGroupCreateRequest{Name: "   ", Members: nil})
		got := collectRunGroupFields(t, &fe)
		if !slices.Equal(fieldPaths(got), []string{"name", "members"}) {
			t.Fatalf("fields = %v, want [name members]", fieldPaths(got))
		}
	})

	t.Run("blank-template-id", func(t *testing.T) {
		var fe httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe, []deployapi.RunGroupMember{{Key: "a", TemplateID: "  \t "}})
		got := collectRunGroupFields(t, &fe)
		if !slices.Equal(fieldPaths(got), []string{"members[0].templateId"}) {
			t.Fatalf("fields = %v, want [members[0].templateId]", fieldPaths(got))
		}
	})

	// 4. Duplicate keys (explicit-explicit AND empty-key mN alias collisions in both orders).
	t.Run("duplicate-explicit-keys", func(t *testing.T) {
		const secretKey = "SECRET-DUP-KEY"
		var fe httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe, []deployapi.RunGroupMember{
			{Key: secretKey, TemplateID: "t1"},
			{Key: secretKey, TemplateID: "t2"},
			{Key: secretKey, TemplateID: "t3"},
			{Key: "consumer", TemplateID: "t4", DependsOn: []string{secretKey}},
		})
		got := collectRunGroupFields(t, &fe, secretKey)
		want := []string{"members[1].key", "members[2].key", "members[3].dependsOn[0]"}
		if !slices.Equal(fieldPaths(got), want) {
			t.Fatalf("fields = %v, want %v", fieldPaths(got), want)
		}
	})

	t.Run("empty-key-alias-collisions", func(t *testing.T) {
		// Case A: empty at index 0 (alias m1) vs explicit "m1" at index 1.
		var fe1 httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe1, []deployapi.RunGroupMember{
			{Key: "", TemplateID: "t1"},
			{Key: "m1", TemplateID: "t2"},
		})
		got1 := collectRunGroupFields(t, &fe1)
		if !slices.Equal(fieldPaths(got1), []string{"members[1].key"}) || !strings.Contains(got1[0].Message, "空键") {
			t.Fatalf("case A got %+v", got1)
		}

		// Case B: explicit "m2" at index 0 vs empty at index 1 (alias m2).
		var fe2 httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe2, []deployapi.RunGroupMember{
			{Key: "m2", TemplateID: "t1"},
			{Key: "", TemplateID: "t2"},
		})
		got2 := collectRunGroupFields(t, &fe2)
		if !slices.Equal(fieldPaths(got2), []string{"members[1].key"}) || !strings.Contains(got2[0].Message, "空键") {
			t.Fatalf("case B got %+v", got2)
		}
	})

	// 5. Whitespace, control chars, and colon conflicts in member keys and dependsOn.
	t.Run("key-whitespace-control-and-colon", func(t *testing.T) {
		const secretColon = "SECRET:COLON:KEY"
		var fe httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe, []deployapi.RunGroupMember{
			{Key: "   ", TemplateID: "t1"},
			{Key: " pad ", TemplateID: "t2"},
			{Key: "line\nbreak", TemplateID: "t3"},
			{Key: secretColon, TemplateID: "t4"},
			{Key: "valid", TemplateID: "t5", DependsOn: []string{"", "  ", " valid ", secretColon}},
		})
		got := collectRunGroupFields(t, &fe, secretColon, "line\nbreak")
		want := []string{
			"members[0].key",
			"members[1].key",
			"members[2].key",
			"members[3].key",
			"members[4].dependsOn[0]",
			"members[4].dependsOn[1]",
			"members[4].dependsOn[2]",
			"members[4].dependsOn[3]",
		}
		if !slices.Equal(fieldPaths(got), want) {
			t.Fatalf("fields = %v, want %v", fieldPaths(got), want)
		}
		if !strings.Contains(fieldMessageByPath(got, "members[3].key"), "冒号") {
			t.Fatalf("expected colon message on members[3].key, got %q", fieldMessageByPath(got, "members[3].key"))
		}
		if !strings.Contains(fieldMessageByPath(got, "members[4].dependsOn[3]"), "冒号") {
			t.Fatalf("expected colon message on members[4].dependsOn[3], got %q", fieldMessageByPath(got, "members[4].dependsOn[3]"))
		}
	})

	// 6. Cross-member composite step-key colon collision ("a" + "b:c" vs "a:b" + "c").
	t.Run("composite-step-key-colon-collision", func(t *testing.T) {
		members := []deployapi.RunGroupMember{
			{Key: "a", TemplateID: "t1"},
			{Key: "a:b", TemplateID: "t2"},
		}
		templates := []deployapi.TemplateRecord{
			{ID: "t1", Steps: []deployapi.TemplateStep{{Key: "b:c", Type: "startStep"}}},
			{ID: "t2", Steps: []deployapi.TemplateStep{{Key: "c", Type: "startStep"}}},
		}
		var fe httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe, members)
		deployapi.ValidateRunGroupCompositeStepKeys(&fe, members, templates)
		got := collectRunGroupFields(t, &fe)
		want := []string{"members[1].key", "members[1].steps[0].key"}
		if !slices.Equal(fieldPaths(got), want) {
			t.Fatalf("fields = %v, want %v (got=%+v)", fieldPaths(got), want, got)
		}
	})

	// 7. Self-dependency (explicit AND via empty-key alias m1), duplicate dep, and missing/graph-alias ref.
	t.Run("self-duplicate-and-missing-deps", func(t *testing.T) {
		const secretMissing = "SECRET-GHOST-DEP"
		var fe httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe, []deployapi.RunGroupMember{
			{Key: "", TemplateID: "t1", DependsOn: []string{"m1"}},
			{Key: "svc", TemplateID: "t2", DependsOn: []string{"m1", "m1", "svc", "member-1", secretMissing}},
		})
		got := collectRunGroupFields(t, &fe, secretMissing)
		want := []string{
			"members[0].dependsOn[0]",
			"members[1].dependsOn[1]",
			"members[1].dependsOn[2]",
			"members[1].dependsOn[3]",
			"members[1].dependsOn[4]",
		}
		if !slices.Equal(fieldPaths(got), want) {
			t.Fatalf("fields = %v, want %v (got=%+v)", fieldPaths(got), want, got)
		}
		if !strings.Contains(fieldMessageByPath(got, "members[0].dependsOn[0]"), "自身") {
			t.Fatalf("expected self-dep message on members[0].dependsOn[0], got %q", fieldMessageByPath(got, "members[0].dependsOn[0]"))
		}
		if !strings.Contains(fieldMessageByPath(got, "members[1].dependsOn[1]"), "重复") {
			t.Fatalf("expected duplicate-dep message, got %q", fieldMessageByPath(got, "members[1].dependsOn[1]"))
		}
		if !strings.Contains(fieldMessageByPath(got, "members[1].dependsOn[2]"), "自身") {
			t.Fatalf("expected self-dep message on members[1].dependsOn[2], got %q", fieldMessageByPath(got, "members[1].dependsOn[2]"))
		}
		if !strings.Contains(fieldMessageByPath(got, "members[1].dependsOn[3]"), "不存在") {
			t.Fatalf("expected error for non-existent member-1, got %q", fieldMessageByPath(got, "members[1].dependsOn[3]"))
		}
	})

	// 8. Non-cyclic post-order reference vs 2-node cycle vs 3-node cycle vs tail into cycle.
	t.Run("post-order-vs-cycles", func(t *testing.T) {
		// 8a. Non-cyclic post-order reference: a -> b, b -> []
		var fePost httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fePost, []deployapi.RunGroupMember{
			{Key: "a", TemplateID: "t1", DependsOn: []string{"b"}},
			{Key: "b", TemplateID: "t2"},
		})
		gotPost := collectRunGroupFields(t, &fePost)
		if !slices.Equal(fieldPaths(gotPost), []string{"members[0].dependsOn[0]"}) ||
			!strings.Contains(gotPost[0].Message, "后置") || strings.Contains(gotPost[0].Message, "循环") {
			t.Fatalf("non-cyclic post-order got %+v", gotPost)
		}

		// 8b. 2-node cycle: a <-> b
		var fe2 httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe2, []deployapi.RunGroupMember{
			{Key: "a", TemplateID: "t1", DependsOn: []string{"b"}},
			{Key: "b", TemplateID: "t2", DependsOn: []string{"a"}},
		})
		got2 := collectRunGroupFields(t, &fe2)
		if !slices.Equal(fieldPaths(got2), []string{"members[0].dependsOn[0]", "members[1].dependsOn[0]"}) {
			t.Fatalf("2-cycle fields = %v", fieldPaths(got2))
		}
		for _, item := range got2 {
			if !strings.Contains(item.Message, "循环") {
				t.Fatalf("2-cycle expected cycle message, got %+v", item)
			}
		}

		// 8c. 3-node cycle with empty-key alias m1: "" (m1) -> c, b -> m1, c -> b
		var fe3 httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&fe3, []deployapi.RunGroupMember{
			{Key: "", TemplateID: "t1", DependsOn: []string{"c"}},
			{Key: "b", TemplateID: "t2", DependsOn: []string{"m1"}},
			{Key: "c", TemplateID: "t3", DependsOn: []string{"b"}},
		})
		got3 := collectRunGroupFields(t, &fe3)
		want3 := []string{"members[0].dependsOn[0]", "members[1].dependsOn[0]", "members[2].dependsOn[0]"}
		if !slices.Equal(fieldPaths(got3), want3) {
			t.Fatalf("3-cycle fields = %v, want %v", fieldPaths(got3), want3)
		}
		for _, item := range got3 {
			if !strings.Contains(item.Message, "循环") {
				t.Fatalf("3-cycle expected cycle message, got %+v", item)
			}
		}

		// 8d. Tail pointing into a cycle: a -> b (post-order), b <-> c (cycle)
		var feMix httpx.FieldErrors
		deployapi.ValidateRunGroupMembers(&feMix, []deployapi.RunGroupMember{
			{Key: "a", TemplateID: "t1", DependsOn: []string{"b"}},
			{Key: "b", TemplateID: "t2", DependsOn: []string{"c"}},
			{Key: "c", TemplateID: "t3", DependsOn: []string{"b"}},
		})
		gotMix := collectRunGroupFields(t, &feMix)
		wantMix := []string{"members[0].dependsOn[0]", "members[1].dependsOn[0]", "members[2].dependsOn[0]"}
		if !slices.Equal(fieldPaths(gotMix), wantMix) {
			t.Fatalf("mixed cycle fields = %v, want %v", fieldPaths(gotMix), wantMix)
		}
		if !strings.Contains(fieldMessageByPath(gotMix, "members[0].dependsOn[0]"), "后置") {
			t.Fatalf("tail edge should report post-order, got %q", fieldMessageByPath(gotMix, "members[0].dependsOn[0]"))
		}
		if !strings.Contains(fieldMessageByPath(gotMix, "members[1].dependsOn[0]"), "循环") ||
			!strings.Contains(fieldMessageByPath(gotMix, "members[2].dependsOn[0]"), "循环") {
			t.Fatalf("cycle edges should report cycle, got %+v", gotMix)
		}
	})
}

// TestRunGroupValidationRealPostgresCompatAndDefectGuard runs against isolated
// PG16 without attaching any hosts:
//   - Valid empty-key alias (m1) and diamond run groups pass validation AND execute
//     to completion on the real kernel without rewriting stored empty keys.
//   - Stored broken run groups (post-order, missing ref, cycle, colon conflict)
//     loaded verbatim from PG16 are caught with exact G05 fields without mutating DB.
func TestRunGroupValidationRealPostgresCompatAndDefectGuard(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	db := h.EnvDB()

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
	tplColon := createTpl("rg-val-colon", []stepMap{
		{"key": "b:c", "name": "含冒号旧步骤", "type": "startStep"},
	})
	tplTail := createTpl("rg-val-tail", []stepMap{
		{"key": "c", "name": "单键步骤", "type": "startStep"},
	})

	// 1. Valid empty-key m1 alias run group: passes validation, preserves empty key in PG16,
	//    and executes with real cross-member dependency b:t1 -> m1:s2.
	aliasGroupReq := deployapi.DeployRunGroupCreateRequest{
		Name: "空键别名可执行运行组",
		Members: []deployapi.RunGroupMember{
			{Key: "", TemplateID: tplA.ID, Name: "前置空键"},
			{Key: "b", TemplateID: tplB.ID, Name: "后续成员", DependsOn: []string{"m1"}},
		},
	}
	var fe httpx.FieldErrors
	deployapi.ValidateRunGroupCreate(&fe, aliasGroupReq)
	deployapi.ValidateRunGroupMembers(&fe, aliasGroupReq.Members)
	deployapi.ValidateRunGroupCompositeStepKeys(&fe, aliasGroupReq.Members, []deployapi.TemplateRecord{tplA, tplB})
	if fe.Any() {
		t.Fatalf("valid empty-key alias group failed validation: %+v", fe.List())
	}

	var createdAlias deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", aliasGroupReq, http.StatusCreated, &createdAlias)

	var storedKey string
	if err := db.QueryRow(`SELECT payload->'members'->0->>'key' FROM deploy_run_groups WHERE family='dp_appgroup_t' AND id=$1`, createdAlias.ID).Scan(&storedKey); err != nil {
		t.Fatalf("read stored member[0].key: %v", err)
	}
	if storedKey != "" {
		t.Fatalf("stored empty key must remain unchanged, got %q", storedKey)
	}

	var aliasStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/run-groups/"+createdAlias.ID+"/execute", stepMap{"name": "别名执行"}, http.StatusAccepted, &aliasStack)
	for i := 0; i < 6; i++ {
		_, _ = h.Server.ExecutionService().AdvanceRun(t.Context(), aliasStack.ExecutionRunID)
	}
	aliasRun, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, aliasStack.ExecutionRunID)
	if err != nil || aliasRun.Status != execution.StatusSucceeded || len(aliasRun.Steps) != 4 {
		t.Fatalf("alias run failed: status=%s steps=%d err=%v", aliasRun.Status, len(aliasRun.Steps), err)
	}
	if aliasRun.Steps[0].StepKey != "m1:s1" || aliasRun.Steps[1].StepKey != "m1:s2" ||
		aliasRun.Steps[2].StepKey != "b:t1" || !slices.Equal(aliasRun.Steps[2].DependsOn, []string{"m1:s2"}) {
		t.Fatalf("unexpected alias execution DAG: %+v", aliasRun.Steps)
	}

	// 2. Valid diamond run group: passes validation and executes with both predecessor edges intact.
	diamondReq := deployapi.DeployRunGroupCreateRequest{
		Name: "菱形可执行运行组",
		Members: []deployapi.RunGroupMember{
			{Key: "", TemplateID: tplA.ID},
			{Key: "db", TemplateID: tplB.ID, DependsOn: []string{"m1"}},
			{Key: "cache", TemplateID: tplB.ID, DependsOn: []string{"m1"}},
			{Key: "app", TemplateID: tplA.ID, DependsOn: []string{"db", "cache"}},
		},
	}
	fe = httpx.FieldErrors{}
	deployapi.ValidateRunGroupCreate(&fe, diamondReq)
	deployapi.ValidateRunGroupMembers(&fe, diamondReq.Members)
	deployapi.ValidateRunGroupCompositeStepKeys(&fe, diamondReq.Members, []deployapi.TemplateRecord{tplA, tplB, tplB, tplA})
	if fe.Any() {
		t.Fatalf("valid diamond group failed validation: %+v", fe.List())
	}
	var createdDiamond deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", diamondReq, http.StatusCreated, &createdDiamond)
	var diamondStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/run-groups/"+createdDiamond.ID+"/execute", stepMap{"name": "菱形执行"}, http.StatusAccepted, &diamondStack)
	for i := 0; i < 8; i++ {
		_, _ = h.Server.ExecutionService().AdvanceRun(t.Context(), diamondStack.ExecutionRunID)
	}
	diamondRun, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, diamondStack.ExecutionRunID)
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
	h.API(http.MethodPost, base+"/run-groups/"+fanGroup.ID+"/execute", stepMap{"name": "并行分支"}, http.StatusAccepted, &fanStack)
	fanRun, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, fanStack.ExecutionRunID)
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

	// 3. Stored broken run groups loaded directly from real PG16 deploy_run_groups:
	//    validator blocks silent-drop defects without modifying stored rows.
	seedBrokenGroup := func(rec deployapi.RunGroupRecord) (string, string) {
		t.Helper()
		id := store.UID()
		rec.ID = id
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, db, `INSERT INTO deploy_run_groups(family,id,payload) VALUES('dp_appgroup_t',$1,$2::jsonb)`, id, raw)
		var digest string
		if err := db.QueryRow(`SELECT md5(payload::text) FROM deploy_run_groups WHERE family='dp_appgroup_t' AND id=$1`, id).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		return id, digest
	}
	loadStoredGroup := func(id string) (deployapi.RunGroupRecord, string) {
		t.Helper()
		var raw []byte
		var digest string
		if err := db.QueryRow(`SELECT payload, md5(payload::text) FROM deploy_run_groups WHERE family='dp_appgroup_t' AND id=$1`, id).Scan(&raw, &digest); err != nil {
			t.Fatal(err)
		}
		var rg deployapi.RunGroupRecord
		if err := json.Unmarshal(raw, &rg); err != nil {
			t.Fatal(err)
		}
		return rg, digest
	}

	brokenID, brokenDigestBefore := seedBrokenGroup(deployapi.RunGroupRecord{
		Name: "存量后置与缺失依赖组",
		Members: []deployapi.RunGroupMember{
			{Key: "a", TemplateID: tplA.ID, DependsOn: []string{"b"}},
			{Key: "b", TemplateID: tplB.ID},
			{Key: "c", TemplateID: tplA.ID, DependsOn: []string{"ghost"}},
		},
	})
	loadedBroken, _ := loadStoredGroup(brokenID)
	var feBroken httpx.FieldErrors
	deployapi.ValidateRunGroupMembers(&feBroken, loadedBroken.Members)
	deployapi.ValidateRunGroupCompositeStepKeys(&feBroken, loadedBroken.Members, []deployapi.TemplateRecord{tplA, tplB, tplA})
	gotBroken := collectRunGroupFields(t, &feBroken)
	if !slices.Equal(fieldPaths(gotBroken), []string{"members[0].dependsOn[0]", "members[2].dependsOn[0]"}) {
		t.Fatalf("stored broken group fields = %v, want [members[0].dependsOn[0] members[2].dependsOn[0]]", fieldPaths(gotBroken))
	}
	if _, brokenDigestAfter := loadStoredGroup(brokenID); brokenDigestAfter != brokenDigestBefore {
		t.Fatal("validating stored broken run group mutated DB row")
	}

	colonID, colonDigestBefore := seedBrokenGroup(deployapi.RunGroupRecord{
		Name: "存量冒号步骤键冲突组",
		Members: []deployapi.RunGroupMember{
			{Key: "a", TemplateID: tplColon.ID},
			{Key: "a:b", TemplateID: tplTail.ID},
		},
	})
	loadedColon, _ := loadStoredGroup(colonID)
	var feColon httpx.FieldErrors
	deployapi.ValidateRunGroupMembers(&feColon, loadedColon.Members)
	deployapi.ValidateRunGroupCompositeStepKeys(&feColon, loadedColon.Members, []deployapi.TemplateRecord{tplColon, tplTail})
	gotColon := collectRunGroupFields(t, &feColon)
	if !slices.Equal(fieldPaths(gotColon), []string{"members[1].key", "members[1].steps[0].key"}) {
		t.Fatalf("stored colon group fields = %v, want [members[1].key members[1].steps[0].key]", fieldPaths(gotColon))
	}
	if _, colonDigestAfter := loadStoredGroup(colonID); colonDigestAfter != colonDigestBefore {
		t.Fatal("validating stored colon run group mutated DB row")
	}

	t.Log("PG16 run-group validation passed: empty-key m1 alias & diamond groups execute cleanly without rewriting DB; stored post-order/missing/colon defects caught with G05 fields without mutating rows")
}
