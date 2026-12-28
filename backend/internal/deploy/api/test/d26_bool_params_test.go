package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type apiErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func readFieldErrors(t *testing.T, resp *http.Response) (int, apiErrorEnvelope) {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	var env apiErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error envelope (%s): %v", string(raw), err)
	}
	return resp.StatusCode, env
}

func hasFieldError(fields []httpx.FieldError, target string) bool {
	for _, f := range fields {
		if f.Field == target && f.Message != "" {
			return true
		}
	}
	return false
}

func TestD26TemplateParamValidationUnitAndJSONDistinction(t *testing.T) {
	// 1. JSON decode + validation distinguishes omitted/null/empty vs explicit false vs true.
	const rawJSON = `[
		{"key":"skipInit","label":"跳过初始化","type":"bool","defaultValue":false,"description":"布尔默认值 false"},
		{"key":"enableTrace","type":"bool","defaultValue":"true"},
		{"key":"unsetFlag","type":"bool"},
		{"key":"nullFlag","type":"bool","defaultValue":null},
		{"key":"emptyFlag","type":"bool","defaultValue":""},
		{"key":"hosts","type":"host","defaultValue":"web-01, web-02"},
		{"key":"plain","type":"string","defaultValue":"hello"}
	]`
	var decoded []deployapi.TemplateParam
	if err := json.Unmarshal([]byte(rawJSON), &decoded); err != nil {
		t.Fatalf("unmarshal valid params: %v", err)
	}
	norm, fieldErrs := deployapi.ValidateAndNormalizeTemplateParams(decoded)
	if len(fieldErrs) != 0 {
		t.Fatalf("unexpected validation errors: %+v", fieldErrs)
	}
	byKey := map[string]deployapi.TemplateParam{}
	for _, p := range norm {
		byKey[p.Key] = p
	}
	if p := byKey["skipInit"]; p.Type != contract.ParamTypeBool || !p.HasDefault() || p.DefaultValue != "false" || p.Description != "布尔默认值 false" {
		t.Fatalf("skipInit mismatch: %+v", p)
	}
	if p := byKey["enableTrace"]; p.Type != contract.ParamTypeBool || !p.HasDefault() || p.DefaultValue != "true" {
		t.Fatalf("enableTrace mismatch: %+v", p)
	}
	for _, unsetKey := range []string{"unsetFlag", "nullFlag", "emptyFlag"} {
		if p := byKey[unsetKey]; p.Type != contract.ParamTypeBool || p.HasDefault() || p.DefaultValue != "" {
			t.Fatalf("%s should be unset, got %+v", unsetKey, p)
		}
	}
	if p := byKey["hosts"]; p.Type != contract.ParamTypeHost || p.DefaultValue != "web-01,web-02" {
		t.Fatalf("hosts mismatch: %+v", p)
	}
	if p := byKey["plain"]; p.Type != contract.ParamTypeString || p.DefaultValue != "hello" {
		t.Fatalf("plain mismatch: %+v", p)
	}

	// Verify single-representation JSON marshaling keeps explicit "false" without echoing defaultBool,
	// while omitting defaultValue completely when unset.
	falseBytes, err := json.Marshal(byKey["skipInit"])
	if err != nil {
		t.Fatal(err)
	}
	var falseMap map[string]any
	_ = json.Unmarshal(falseBytes, &falseMap)
	if falseMap["defaultValue"] != "false" {
		t.Fatalf("explicit false must serialize defaultValue=\"false\", got %s", string(falseBytes))
	}
	if _, hasDefBool := falseMap["defaultBool"]; hasDefBool {
		t.Fatalf("response must not echo defaultBool shadow field, got %s", string(falseBytes))
	}
	unsetBytes, err := json.Marshal(byKey["unsetFlag"])
	if err != nil {
		t.Fatal(err)
	}
	var unsetMap map[string]any
	_ = json.Unmarshal(unsetBytes, &unsetMap)
	if _, ok := unsetMap["defaultValue"]; ok {
		t.Fatalf("unset bool param must omit defaultValue, got %s", string(unsetBytes))
	}
	if _, ok := unsetMap["defaultBool"]; ok {
		t.Fatalf("unset bool param must omit defaultBool, got %s", string(unsetBytes))
	}

	// 2. Reject invalid types, invalid boolean defaults, conflicting defaults, non-string defaults, duplicate keys.
	const badJSON = `[
		{"key":"badType","type":"number"},
		{"key":"badTypeSecret","type":"secret"},
		{"key":"badTypeNum","type":123},
		{"key":"badBoolStr","type":"bool","defaultValue":"yes"},
		{"key":"badBoolOne","type":"bool","defaultValue":"1"},
		{"key":"badBoolZero","type":"bool","defaultValue":0},
		{"key":"conflictBool","type":"bool","defaultValue":"true","defaultBool":false},
		{"key":"conflictEmptyBool","type":"bool","defaultValue":"","defaultBool":false},
		{"key":"strWithBoolDef","type":"string","defaultValue":false},
		{"key":"strWithDefBool","type":"string","defaultBool":false},
		{"key":"hostWithBoolDef","type":"host","defaultValue":true},
		{"key":"dupKey","type":"string"},
		{"key":"dupKey","type":"bool"},
		{"key":"","type":"string"}
	]`
	var bad []deployapi.TemplateParam
	if err := json.Unmarshal([]byte(badJSON), &bad); err != nil {
		t.Fatalf("unmarshal bad params should succeed so validation locates fields: %v", err)
	}
	_, badFields := deployapi.ValidateAndNormalizeTemplateParams(bad)
	for _, wantField := range []string{
		"parameters[0].type",
		"parameters[1].type",
		"parameters[2].type",
		"parameters[3].defaultValue",
		"parameters[4].defaultValue",
		"parameters[5].defaultValue",
		"parameters[6].defaultBool",
		"parameters[7].defaultBool",
		"parameters[8].defaultValue",
		"parameters[9].defaultBool",
		"parameters[10].defaultValue",
		"parameters[12].key",
		"parameters[13].key",
	} {
		if !hasFieldError(badFields, wantField) {
			t.Errorf("expected field error on %q, got %+v", wantField, badFields)
		}
	}
}

func TestD26OpenAPIDeployTemplateParamSchema(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	tplSchema, ok := doc.Components.Schemas["DeployTemplate"].(map[string]any)
	if !ok {
		t.Fatal("DeployTemplate schema missing from OpenAPI document")
	}
	props, _ := tplSchema["properties"].(map[string]any)
	paramsProp, ok := props["parameters"].(map[string]any)
	if !ok {
		t.Fatalf("DeployTemplate.parameters missing from OpenAPI schema: %+v", props)
	}
	items, _ := paramsProp["items"].(map[string]any)
	if items["$ref"] != "#/components/schemas/TemplateParam" {
		t.Fatalf("DeployTemplate.parameters items ref = %v, want #/components/schemas/TemplateParam", items["$ref"])
	}

	paramSchema, ok := doc.Components.Schemas["TemplateParam"].(map[string]any)
	if !ok {
		t.Fatal("TemplateParam schema missing from OpenAPI document")
	}
	pProps, _ := paramSchema["properties"].(map[string]any)
	typeProp, _ := pProps["type"].(map[string]any)
	enumVals, _ := typeProp["enum"].([]string)
	wantEnum := []string{"string", "host", "bool"}
	if len(enumVals) != len(wantEnum) {
		t.Fatalf("TemplateParam.type enum = %v, want %v", enumVals, wantEnum)
	}
	for i, w := range wantEnum {
		if enumVals[i] != w {
			t.Fatalf("TemplateParam.type enum[%d] = %q, want %q", i, enumVals[i], w)
		}
	}
	if _, hasDefBool := pProps["defaultBool"]; hasDefBool {
		t.Fatalf("TemplateParam schema should use single defaultValue representation without defaultBool: %+v", pProps)
	}
	defValProp, _ := pProps["defaultValue"].(map[string]any)
	if defValProp["type"] != "string" {
		t.Fatalf("TemplateParam.defaultValue type = %v, want string", defValProp["type"])
	}
	descProp, _ := pProps["description"].(map[string]any)
	if descProp["type"] != "string" {
		t.Fatalf("TemplateParam.description type = %v, want string", descProp["type"])
	}
}

func TestD26TemplateBoolParamsRoundTripAndStacksPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"

	// 1. Reject invalid parameter type & invalid boolean default with 422 field location.
	resp := h.DoRaw(http.MethodPost, base+"/templates", map[string]any{
		"name": "非法参数类型模板",
		"parameters": []map[string]any{
			{"key": "bad", "type": "magic"},
			{"key": "flag", "type": "bool", "defaultValue": "yes"},
		},
		"steps": []map[string]any{{"key": "s1", "name": "准备", "type": "startStep"}},
	}, nil)
	status, errEnv := readFieldErrors(t, resp)
	if status != http.StatusUnprocessableEntity || errEnv.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("expected 422 VALIDATION_FAILED, got status=%d env=%+v", status, errEnv)
	}
	if !hasFieldError(errEnv.Error.Details.Fields, "parameters[0].type") || !hasFieldError(errEnv.Error.Details.Fields, "parameters[1].defaultValue") {
		t.Fatalf("expected field errors on parameters[0].type and parameters[1].defaultValue, got %+v", errEnv.Error.Details.Fields)
	}

	// 2. Create template with boolean (false, true, omitted required, omitted optional), host, and string params.
	var created deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", map[string]any{
		"name":        "d26-bool-tpl",
		"version":     "1.0.0",
		"description": "布尔参数验证模板",
		"parameters": []map[string]any{
			{"key": "skipInit", "label": "跳过初始化", "type": "bool", "defaultValue": false, "description": "默认 false"},
			{"key": "enableTrace", "label": "启用追踪", "type": "bool", "defaultValue": true},
			{"key": "mustConfirm", "label": "必选开关", "type": "bool", "required": true},
			{"key": "optionalFlag", "label": "可选开关", "type": "bool"},
			{"key": "targetHosts", "label": "目标主机", "type": "host", "defaultValue": "app-01,app-02"},
			{"key": "releaseTag", "label": "标签", "type": "string", "defaultValue": "v1"},
		},
		"steps": []map[string]any{
			{"key": "s1", "name": "起始", "type": "startStep"},
		},
	}, http.StatusCreated, &created)

	// Verify GET detail preserves explicit false vs omitted.
	var fetched deployapi.TemplateRecord
	h.API(http.MethodGet, base+"/templates/"+created.ID, nil, http.StatusOK, &fetched)
	gotParams := map[string]deployapi.TemplateParam{}
	for _, p := range fetched.Parameters {
		gotParams[p.Key] = p
	}
	if p := gotParams["skipInit"]; p.Type != contract.ParamTypeBool || p.DefaultValue != "false" {
		t.Fatalf("GET skipInit lost explicit false: %+v", p)
	}
	if p := gotParams["enableTrace"]; p.Type != contract.ParamTypeBool || p.DefaultValue != "true" {
		t.Fatalf("GET enableTrace mismatch: %+v", p)
	}
	if p := gotParams["mustConfirm"]; p.Type != contract.ParamTypeBool || !p.Required || p.HasDefault() || p.DefaultValue != "" {
		t.Fatalf("GET mustConfirm should stay unset: %+v", p)
	}
	if p := gotParams["optionalFlag"]; p.Type != contract.ParamTypeBool || p.Required || p.HasDefault() || p.DefaultValue != "" {
		t.Fatalf("GET optionalFlag should stay unset: %+v", p)
	}
	if p := gotParams["targetHosts"]; p.Type != contract.ParamTypeHost || p.DefaultValue != "app-01,app-02" {
		t.Fatalf("GET targetHosts mismatch: %+v", p)
	}

	// 3. PUT update rejects invalid parameter type with field location.
	resp = h.DoRaw(http.MethodPut, base+"/templates/"+created.ID, map[string]any{
		"name": created.Name,
		"parameters": []map[string]any{
			{"key": "skipInit", "type": "bool", "defaultValue": "invalid"},
		},
		"steps": created.Steps,
	}, nil)
	status, errEnv = readFieldErrors(t, resp)
	if status != http.StatusUnprocessableEntity || !hasFieldError(errEnv.Error.Details.Fields, "parameters[0].defaultValue") {
		t.Fatalf("PUT invalid bool default: status=%d env=%+v", status, errEnv)
	}

	// 4. Export + Import round-trip preserves explicit false vs omitted, and rejects tampered import.
	var exported map[string]any
	h.API(http.MethodGet, base+"/templates/"+created.ID+"/export", nil, http.StatusOK, &exported)
	var imported deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates/import", exported, http.StatusCreated, &imported)
	impByKey := map[string]deployapi.TemplateParam{}
	for _, p := range imported.Parameters {
		impByKey[p.Key] = p
	}
	if p := impByKey["skipInit"]; p.Type != contract.ParamTypeBool || p.DefaultValue != "false" {
		t.Fatalf("import lost explicit false: %+v", p)
	}
	if p := impByKey["optionalFlag"]; p.Type != contract.ParamTypeBool || p.HasDefault() || p.DefaultValue != "" {
		t.Fatalf("import must keep optionalFlag unset: %+v", p)
	}

	resp = h.DoRaw(http.MethodPost, base+"/templates/import", map[string]any{
		"formatVersion": 2,
		"template": map[string]any{
			"name":       "导入非法参数模板",
			"parameters": []map[string]any{{"key": "x", "type": "float"}},
			"steps":      []map[string]any{{"key": "s1", "name": "准备", "type": "startStep"}},
		},
	}, nil)
	status, errEnv = readFieldErrors(t, resp)
	if status != http.StatusUnprocessableEntity || !hasFieldError(errEnv.Error.Details.Fields, "parameters[0].type") {
		t.Fatalf("import invalid param type: status=%d env=%+v", status, errEnv)
	}

	// 5. Stack creation: omitted vs explicit false vs invalid boolean values.
	// 5a) Omitting required boolean param without default -> 422 parameters.mustConfirm.
	resp = h.DoRaw(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "missing-required-bool",
		"templateId": created.ID,
		"parameters": map[string]any{},
	}, nil)
	status, errEnv = readFieldErrors(t, resp)
	if status != http.StatusUnprocessableEntity || !hasFieldError(errEnv.Error.Details.Fields, "parameters.mustConfirm") {
		t.Fatalf("omitted required bool: status=%d env=%+v", status, errEnv)
	}

	// 5b) Empty string or null for required boolean param -> still unprovided -> 422.
	resp = h.DoRaw(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "empty-required-bool",
		"templateId": created.ID,
		"parameters": map[string]any{"mustConfirm": "", "skipInit": "yes"},
	}, nil)
	status, errEnv = readFieldErrors(t, resp)
	if status != http.StatusUnprocessableEntity ||
		!hasFieldError(errEnv.Error.Details.Fields, "parameters.mustConfirm") ||
		!hasFieldError(errEnv.Error.Details.Fields, "parameters.skipInit") {
		t.Fatalf("empty/invalid bool inputs: status=%d env=%+v", status, errEnv)
	}

	// 5c) Explicit JSON false satisfies required bool, explicit "false" overrides default true,
	//     omitted skipInit gets default "false", omitted optionalFlag stays omitted (NOT "false"!).
	var stack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "explicit-false-stack",
		"templateId": created.ID,
		"parameters": map[string]any{
			"mustConfirm": false,
			"enableTrace": "false",
		},
	}, http.StatusAccepted, &stack)
	if stack.Parameters["mustConfirm"] != "false" {
		t.Fatalf("explicit JSON false must be preserved as \"false\", got %+v", stack.Parameters)
	}
	if stack.Parameters["enableTrace"] != "false" {
		t.Fatalf("explicit \"false\" must override default true, got %+v", stack.Parameters)
	}
	if stack.Parameters["skipInit"] != "false" {
		t.Fatalf("omitted skipInit must receive default \"false\", got %+v", stack.Parameters)
	}
	if stack.Parameters["targetHosts"] != "app-01,app-02" || stack.Parameters["releaseTag"] != "v1" {
		t.Fatalf("host/string defaults mismatch: %+v", stack.Parameters)
	}
	if v, exists := stack.Parameters["optionalFlag"]; exists {
		t.Fatalf("omitted optional bool without default must stay omitted (not %q)", v)
	}

	// 6. Run-group execution also validates and resolves member boolean parameters.
	var rg deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", map[string]any{
		"name": "d26-bool-rg",
		"members": []map[string]any{
			{"key": "m1", "templateId": created.ID, "name": "主模板"},
		},
	}, http.StatusCreated, &rg)

	resp = h.DoRaw(http.MethodPost, base+"/run-groups/"+rg.ID+"/execute", map[string]any{
		"name":       "rg-missing-bool",
		"parameters": map[string]any{},
	}, nil)
	status, errEnv = readFieldErrors(t, resp)
	if status != http.StatusUnprocessableEntity || !hasFieldError(errEnv.Error.Details.Fields, "parameters.mustConfirm") {
		t.Fatalf("run-group omitted required bool: status=%d env=%+v", status, errEnv)
	}

	var rgStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/run-groups/"+rg.ID+"/execute", map[string]any{
		"name":       "rg-explicit-false",
		"parameters": map[string]any{"mustConfirm": false},
	}, http.StatusAccepted, &rgStack)
	if rgStack.Parameters["mustConfirm"] != "false" || rgStack.Parameters["skipInit"] != "false" || rgStack.Parameters["enableTrace"] != "true" {
		t.Fatalf("run-group resolved params mismatch: %+v", rgStack.Parameters)
	}
	if _, exists := rgStack.Parameters["optionalFlag"]; exists {
		t.Fatalf("run-group optional unset bool must stay omitted: %+v", rgStack.Parameters)
	}
	// 拼写错误不能在任务中生成未声明参数。
	for _, endpoint := range []string{base + "/stacks", base + "/run-groups/" + rg.ID + "/execute"} {
		req := map[string]any{"parameters": map[string]any{"mustConfirm": false, "mustConfrm": "true"}}
		if endpoint == base+"/stacks" {
			req["templateId"] = created.ID
		}
		resp = h.DoRaw(http.MethodPost, endpoint, req, nil)
		status, errEnv = readFieldErrors(t, resp)
		if status != 422 || !hasFieldError(errEnv.Error.Details.Fields, "parameters.mustConfrm") {
			t.Errorf("%s accepted undeclared parameter: status=%d", endpoint, status)
		}
	}
}

func TestD26TemplateImportCurrentFormatPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	root := "/api/v1/environments/" + h.EnvID + "/deploy/templates"
	db, err := h.Server.OpenEnvironmentDB(ctx, h.EnvID)
	if err != nil {
		t.Fatal(err)
	}

	type M = map[string]any
	cases := []struct {
		title     string
		source    string
		rawList   any
		status    int
		wantField string
		wantVal   string
	}{
		{"canonicalOK", "parameters", []M{{"key": "enabled", "type": "bool", "defaultValue": false}}, http.StatusCreated, "", "false"},
		{"unset", "parameters", []M{{"key": "enabled", "type": "bool"}}, http.StatusCreated, "", "unset"},
		{"textAndHost", "parameters", []M{{"key": "nodes", "type": "host", "defaultValue": []string{"web-01", "web-02"}}, {"key": "note", "type": "string", "defaultValue": "ok"}}, http.StatusCreated, "", "multi"},
		{"canonicalInvalidBool", "parameters", []M{{"key": "enabled", "type": "bool", "defaultValue": "yes"}}, http.StatusUnprocessableEntity, "parameters[0].defaultValue", ""},
		{"canonicalInvalidLabel", "parameters", []M{{"key": "enabled", "type": "bool", "label": []any{"bad"}}}, http.StatusUnprocessableEntity, "parameters[0].label", ""},
		{"invalidNumber", "parameters", []M{{"key": "x", "type": "bool", "defaultValue": 1}}, 422, "parameters[0].defaultValue", ""},
		{"invalidType", "parameters", []M{{"key": "x", "type": M{}}}, 422, "parameters[0].type", ""},
		{"invalidHost", "parameters", []M{{"key": "x", "type": "host", "defaultValue": true}}, 422, "parameters[0].defaultValue", ""},
		{"unknownDefault", "parameters", []M{{"key": "x", "type": "bool", "defaultBool": true}}, 422, "parameters[0].defaultBool", ""},
		{"duplicate", "parameters", []M{{"key": "x", "type": "host"}, {"key": "x", "type": "bool"}}, 422, "parameters[1].key", ""},
	}

	for i, tc := range cases {
		t.Run(tc.title, func(t *testing.T) {
			name := fmt.Sprintf("d26-import-%02d-%s", i, tc.title)
			tpl := M{
				"name":    name,
				tc.source: tc.rawList,
				"steps":   []M{{"key": "s1", "type": "startStep", "name": "准备"}},
			}
			resp := h.DoRaw(http.MethodPost, root+"/import", M{"formatVersion": 2, "template": tpl}, nil)
			var written int
			if qerr := db.QueryRowContext(ctx, "SELECT count(*) FROM deploy_templates WHERE family='dp_appmodel_t' AND payload::jsonb->>'name'=$1", name).Scan(&written); qerr != nil {
				t.Fatal(qerr)
			}
			if tc.status == http.StatusUnprocessableEntity {
				status, errEnv := readFieldErrors(t, resp)
				if status != http.StatusUnprocessableEntity {
					t.Fatalf("status=%d, want 422 (env=%+v)", status, errEnv)
				}
				if written != 0 {
					t.Fatalf("invalid legacy import must not write to DB, wrote %d rows", written)
				}
				if !hasFieldError(errEnv.Error.Details.Fields, tc.wantField) {
					t.Fatalf("expected field error %q, got %+v", tc.wantField, errEnv.Error.Details.Fields)
				}
				return
			}

			defer resp.Body.Close()
			if resp.StatusCode != tc.status {
				raw, _ := io.ReadAll(resp.Body)
				t.Fatalf("status=%d, want %d: %s", resp.StatusCode, tc.status, string(raw))
			}
			if written != 1 {
				t.Fatalf("expected 1 DB row written, got %d", written)
			}
			var ret struct {
				Parameters []map[string]any `json:"parameters"`
			}
			if derr := json.NewDecoder(resp.Body).Decode(&ret); derr != nil {
				t.Fatal(derr)
			}
			switch tc.wantVal {
			case "false":
				if len(ret.Parameters) != 1 || ret.Parameters[0]["type"] != contract.ParamTypeBool || ret.Parameters[0]["defaultValue"] != "false" {
					t.Fatalf("lost explicit false: %+v", ret.Parameters)
				}
				if _, hasDefBool := ret.Parameters[0]["defaultBool"]; hasDefBool {
					t.Fatalf("must not echo defaultBool: %+v", ret.Parameters)
				}
			case "unset":
				if len(ret.Parameters) != 1 || ret.Parameters[0]["type"] != contract.ParamTypeBool || ret.Parameters[0]["defaultValue"] != nil || ret.Parameters[0]["defaultBool"] != nil {
					t.Fatalf("expected unset bool param, got %+v", ret.Parameters)
				}
			case "multi":
				if len(ret.Parameters) != 2 || ret.Parameters[0]["type"] != contract.ParamTypeHost || ret.Parameters[0]["defaultValue"] != "web-01,web-02" || ret.Parameters[1]["type"] != contract.ParamTypeString || ret.Parameters[1]["defaultValue"] != "ok" {
					t.Fatalf("host+text mismatch: %+v", ret.Parameters)
				}
			}
		})
	}

	for _, field := range []string{"stepParams", "declaredVars", "amName", "amVersion", "descInfo"} {
		tpl := M{"name": "unknown-fields", "steps": []M{{"type": "startStep", "name": "准备"}}, field: []M{{"name": "flag"}}}
		h.API(http.MethodPost, root+"/import", M{"formatVersion": 2, "template": tpl}, 400, nil)
	}
	for _, format := range []any{nil, 1, 3, "2"} {
		tpl := M{"name": "unknown-fields", "steps": []M{{"type": "startStep", "name": "准备"}}}
		h.API(http.MethodPost, root+"/import", M{"formatVersion": format, "template": tpl}, 400, nil)
	}
	var written int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM deploy_templates WHERE payload->>'name'='unknown-fields'`).Scan(&written); err != nil || written != 0 {
		t.Fatalf("invalid files inserted %d templates, err %v", written, err)
	}
}

func TestD26TemplateEditorReadModifyDefaultValuePutRoundTripPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	root := "/api/v1/environments/" + h.EnvID + "/deploy/templates"
	type M = map[string]any

	for _, tc := range []struct {
		title   string
		initial any
		next    string
	}{
		{"editorFalseToTrue", "false", "true"},
		{"editorFalseToClear", "false", ""},
		{"editorJSONFalseToTrue", false, "true"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			initParam := M{"key": "enabled", "type": "bool", "defaultValue": tc.initial}
			body := M{
				"name":       "ed-" + tc.title,
				"version":    "1",
				"parameters": []M{initParam},
				"steps":      []M{{"key": "s1", "name": "准备", "type": "startStep"}},
			}
			var saved struct{ ID string }
			h.API(http.MethodPost, root, body, http.StatusCreated, &saved)
			route := root + "/" + saved.ID

			var before, after struct{ Parameters []M }
			h.API(http.MethodGet, route, nil, http.StatusOK, &before)
			if len(before.Parameters) != 1 || before.Parameters[0]["defaultValue"] != "false" {
				t.Fatalf("unexpected initial GET: %+v", before.Parameters)
			}
			if _, echoed := before.Parameters[0]["defaultBool"]; echoed {
				t.Fatalf("GET must not echo defaultBool field: %+v", before.Parameters[0])
			}

			param := before.Parameters[0]
			param["defaultValue"] = tc.next
			body["parameters"] = []M{param}
			h.API(http.MethodPut, route, body, http.StatusOK, nil)

			h.API(http.MethodGet, route, nil, http.StatusOK, &after)
			if len(after.Parameters) != 1 {
				t.Fatalf("missing parameter after PUT: %+v", after.Parameters)
			}
			if _, echoed := after.Parameters[0]["defaultBool"]; echoed {
				t.Fatalf("GET after PUT must not echo defaultBool: %+v", after.Parameters[0])
			}
			gotVal, hasVal := after.Parameters[0]["defaultValue"]
			if tc.next == "" {
				if hasVal {
					t.Fatalf("cleared boolean default must omit defaultValue on GET, got %+v", after.Parameters[0])
				}
			} else if !hasVal || gotVal != tc.next {
				t.Fatalf("updated boolean default = %v (present=%v), want %q", gotVal, hasVal, tc.next)
			}
		})
	}

	// A second default field is never accepted.
	var saved struct{ ID string }
	h.API(http.MethodPost, root, M{
		"name":       "ed-contradiction",
		"version":    "1",
		"parameters": []M{{"key": "enabled", "type": "bool", "defaultValue": false}},
		"steps":      []M{{"key": "s1", "name": "准备", "type": "startStep"}},
	}, http.StatusCreated, &saved)
	for _, badParam := range []M{
		{"key": "enabled", "type": "bool", "defaultValue": "true", "defaultBool": false},
		{"key": "enabled", "type": "bool", "defaultValue": "", "defaultBool": false},
	} {
		resp := h.DoRaw(http.MethodPut, root+"/"+saved.ID, M{
			"name":       "ed-contradiction",
			"version":    "1",
			"parameters": []M{badParam},
			"steps":      []M{{"key": "s1", "name": "准备", "type": "startStep"}},
		}, nil)
		status, errEnv := readFieldErrors(t, resp)
		if status != 422 || !hasFieldError(errEnv.Error.Details.Fields, "parameters[0].defaultBool") {
			t.Fatalf("contradictory PUT %v: status=%d env=%+v", badParam, status, errEnv)
		}
	}
}

func TestD26TemplateSaveAsStrictValidationPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	root := "/api/v1/environments/" + h.EnvID + "/deploy/templates"
	db, err := h.Server.OpenEnvironmentDB(ctx, h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	type M = map[string]any

	// 1. Invalid stored templates MUST be rejected by save-as (422),
	//    leaving row count unchanged and source payload untouched, while GET still stays readable.
	badCases := []struct {
		title     string
		payload   M
		wantField string
	}{
		{
			"storedCanonicalInvalidBool",
			M{"name": "src-bad-canon", "version": "1", "parameters": []M{{"key": "flag", "type": "bool", "defaultValue": "yes"}}, "steps": []M{{"key": "s1", "name": "准备", "type": "startStep"}}},
			"parameters[0].defaultValue",
		},
		{
			"storedCanonicalInvalidType",
			M{"name": "src-bad-type", "version": "1", "parameters": []M{{"key": "flag", "type": "magic"}}, "steps": []M{{"key": "s1", "name": "准备", "type": "startStep"}}},
			"parameters[0].type",
		},
	}

	for _, tc := range badCases {
		t.Run(tc.title, func(t *testing.T) {
			srcID := store.UID()
			rawDoc, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, srcID, rawDoc); err != nil {
				t.Fatal(err)
			}
			var beforeTotal int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM deploy_templates WHERE family='dp_appmodel_t'`).Scan(&beforeTotal); err != nil {
				t.Fatal(err)
			}
			var beforeSrc string
			if err := db.QueryRowContext(ctx, `SELECT payload::text FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, srcID).Scan(&beforeSrc); err != nil {
				t.Fatal(err)
			}

			// Historical GET remains readable.
			h.API(http.MethodGet, root+"/"+srcID, nil, http.StatusOK, nil)

			// Save-as MUST reject with 422 + exact field path, write 0 clones, leave source untouched.
			resp := h.DoRaw(http.MethodPost, root+"/"+srcID+"/save-as", M{"name": "copy-" + tc.title}, nil)
			status, errEnv := readFieldErrors(t, resp)
			if status != http.StatusUnprocessableEntity || !hasFieldError(errEnv.Error.Details.Fields, tc.wantField) {
				t.Fatalf("save-as invalid stored template: status=%d fields=%+v want field %q", status, errEnv.Error.Details.Fields, tc.wantField)
			}
			var afterTotal int
			if err := db.QueryRowContext(ctx, `SELECT count(*) FROM deploy_templates WHERE family='dp_appmodel_t'`).Scan(&afterTotal); err != nil {
				t.Fatal(err)
			}
			if afterTotal != beforeTotal {
				t.Fatalf("save-as rejection must not insert a clone: before=%d after=%d", beforeTotal, afterTotal)
			}
			var afterSrc string
			if err := db.QueryRowContext(ctx, `SELECT payload::text FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, srcID).Scan(&afterSrc); err != nil {
				t.Fatal(err)
			}
			if afterSrc != beforeSrc {
				t.Fatalf("save-as rejection must not modify source payload")
			}
		})
	}

	validSourceID := store.UID()
	validSourceDoc, _ := json.Marshal(M{
		"name":    "valid-saveas",
		"version": "1.0.0",
		"parameters": []M{
			{"key": "flagFalse", "type": "bool", "defaultValue": "false"},
			{"key": "flagUnset", "type": "bool"},
			{"key": "nodes", "type": "host", "defaultValue": "web-01,web-02"},
			{"key": "note", "type": "string", "defaultValue": "hello"},
		},
		"steps": []M{{"key": "s1", "name": "准备", "type": "startStep"}},
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, validSourceID, validSourceDoc); err != nil {
		t.Fatal(err)
	}
	var cloned struct {
		ID         string `json:"id"`
		Parameters []M    `json:"parameters"`
	}
	h.API(http.MethodPost, root+"/"+validSourceID+"/save-as", M{"name": "valid-copy"}, http.StatusCreated, &cloned)
	var reread struct {
		Parameters []M `json:"parameters"`
	}
	h.API(http.MethodGet, root+"/"+cloned.ID, nil, http.StatusOK, &reread)
	if len(reread.Parameters) != 4 {
		t.Fatalf("expected 4 parameters after save-as + GET, got %+v", reread.Parameters)
	}
	if reread.Parameters[0]["key"] != "flagFalse" || reread.Parameters[0]["defaultValue"] != "false" || reread.Parameters[0]["defaultBool"] != nil {
		t.Fatalf("flagFalse mismatch: %+v", reread.Parameters[0])
	}
	if reread.Parameters[1]["key"] != "flagUnset" || reread.Parameters[1]["defaultValue"] != nil || reread.Parameters[1]["defaultBool"] != nil {
		t.Fatalf("flagUnset mismatch: %+v", reread.Parameters[1])
	}
	if reread.Parameters[2]["type"] != contract.ParamTypeHost || reread.Parameters[2]["defaultValue"] != "web-01,web-02" {
		t.Fatalf("nodes mismatch: %+v", reread.Parameters[2])
	}
	if reread.Parameters[3]["type"] != contract.ParamTypeString || reread.Parameters[3]["defaultValue"] != "hello" {
		t.Fatalf("note mismatch: %+v", reread.Parameters[3])
	}
}
