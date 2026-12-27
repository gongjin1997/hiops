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
		{"key":"skipInit","label":"跳过初始化","type":"boolean","defaultValue":false,"description":"布尔默认值 false"},
		{"key":"enableTrace","type":"bool","defaultValue":"true"},
		{"key":"unsetFlag","type":"bool"},
		{"key":"nullFlag","type":"bool","defaultValue":null},
		{"key":"emptyFlag","type":"bool","defaultValue":""},
		{"key":"explicitDefBool","type":"bool","defaultBool":false},
		{"key":"hosts","type":"hosts","defaultValue":"web-01, web-02"},
		{"key":"plain","defaultValue":"hello"}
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
	if p := byKey["skipInit"]; p.Type != deployapi.ParamTypeBool || !p.HasDefault() || p.DefaultValue != "false" || p.Description != "布尔默认值 false" {
		t.Fatalf("skipInit mismatch: %+v", p)
	} else if bv, ok := p.DefaultBoolValue(); !ok || bv != false {
		t.Fatalf("skipInit DefaultBoolValue() = (%v, %v), want (false, true)", bv, ok)
	}
	if p := byKey["enableTrace"]; p.Type != deployapi.ParamTypeBool || !p.HasDefault() || p.DefaultValue != "true" {
		t.Fatalf("enableTrace mismatch: %+v", p)
	} else if bv, ok := p.DefaultBoolValue(); !ok || bv != true {
		t.Fatalf("enableTrace DefaultBoolValue() = (%v, %v), want (true, true)", bv, ok)
	}
	for _, unsetKey := range []string{"unsetFlag", "nullFlag", "emptyFlag"} {
		if p := byKey[unsetKey]; p.Type != deployapi.ParamTypeBool || p.HasDefault() || p.DefaultValue != "" {
			t.Fatalf("%s should be unset, got %+v", unsetKey, p)
		} else if _, ok := p.DefaultBoolValue(); ok {
			t.Fatalf("%s DefaultBoolValue() must be unset", unsetKey)
		}
	}
	if p := byKey["explicitDefBool"]; p.Type != deployapi.ParamTypeBool || !p.HasDefault() || p.DefaultValue != "false" {
		t.Fatalf("explicitDefBool mismatch: %+v", p)
	}
	if p := byKey["hosts"]; p.Type != deployapi.ParamTypeHost || p.DefaultValue != "web-01,web-02" {
		t.Fatalf("hosts mismatch: %+v", p)
	}
	if p := byKey["plain"]; p.Type != deployapi.ParamTypeString || p.DefaultValue != "hello" {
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
		{"key":"badBoolOne","type":"boolean","defaultValue":"1"},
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
		"parameters[6].defaultValue",
		"parameters[7].defaultValue",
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

func TestD26TemplateBoolParamsRoundTripLegacyAndStacksPostgres(t *testing.T) {
	ctx := context.Background()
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
			{"key": "skipInit", "label": "跳过初始化", "type": "boolean", "defaultValue": false, "description": "默认 false"},
			{"key": "enableTrace", "label": "启用追踪", "type": "bool", "defaultValue": true},
			{"key": "mustConfirm", "label": "必选开关", "type": "bool", "required": true},
			{"key": "optionalFlag", "label": "可选开关", "type": "bool"},
			{"key": "targetHosts", "label": "目标主机", "type": "hosts", "defaultValue": "app-01,app-02"},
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
	if p := gotParams["skipInit"]; p.Type != deployapi.ParamTypeBool || p.DefaultValue != "false" {
		t.Fatalf("GET skipInit lost explicit false: %+v", p)
	} else if bv, ok := p.DefaultBoolValue(); !ok || bv != false {
		t.Fatalf("GET skipInit DefaultBoolValue() = (%v, %v), want (false, true)", bv, ok)
	}
	if p := gotParams["enableTrace"]; p.Type != deployapi.ParamTypeBool || p.DefaultValue != "true" {
		t.Fatalf("GET enableTrace mismatch: %+v", p)
	}
	if p := gotParams["mustConfirm"]; p.Type != deployapi.ParamTypeBool || !p.Required || p.HasDefault() || p.DefaultValue != "" {
		t.Fatalf("GET mustConfirm should stay unset: %+v", p)
	}
	if p := gotParams["optionalFlag"]; p.Type != deployapi.ParamTypeBool || p.Required || p.HasDefault() || p.DefaultValue != "" {
		t.Fatalf("GET optionalFlag should stay unset: %+v", p)
	}
	if p := gotParams["targetHosts"]; p.Type != deployapi.ParamTypeHost || p.DefaultValue != "app-01,app-02" {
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
	if p := impByKey["skipInit"]; p.Type != deployapi.ParamTypeBool || p.DefaultValue != "false" {
		t.Fatalf("import lost explicit false: %+v", p)
	}
	if p := impByKey["optionalFlag"]; p.Type != deployapi.ParamTypeBool || p.HasDefault() || p.DefaultValue != "" {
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

	// 5. Legacy template round-trip (stepParams + declaredVars in deploy_templates without "parameters").
	envDB, err := h.Server.OpenEnvironmentDB(ctx, h.EnvID)
	if err != nil {
		t.Fatalf("OpenEnvironmentDB: %v", err)
	}
	legacyID := store.UID()
	legacyPayload := `{
		"amName": "legacy-bool-model",
		"amVersion": "2.1.0",
		"descInfo": "旧版部署模板",
		"stepParams": [
			{"name": "nodes", "type": "hosts", "desc": "部署主机"},
			{"name": "appPort", "type": "string", "desc": "服务端口", "value": "8080"},
			{"name": "skipInit", "type": "boolean", "desc": "跳过初始化", "value": false}
		],
		"declaredVars": [
			{"key": "TARGET_ENV", "defaultVal": "staging"},
			{"varName": "skipWarmup", "varType": "boolean", "defaultVal": false, "desc": "跳过预热"},
			{"varName": "dryRun", "varType": "boolean", "desc": "干跑模式（未设默认值）"}
		],
		"steps": [{"key": "s1", "name": "起始", "type": "startStep"}]
	}`
	if _, err := envDB.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, legacyID, legacyPayload); err != nil {
		t.Fatalf("seed legacy template: %v", err)
	}
	var legacyRead deployapi.TemplateRecord
	h.API(http.MethodGet, base+"/templates/"+legacyID, nil, http.StatusOK, &legacyRead)
	if legacyRead.Description != "旧版部署模板" {
		t.Fatalf("expected legacy descInfo fallback, got %q", legacyRead.Description)
	}
	legMap := map[string]deployapi.TemplateParam{}
	for _, p := range legacyRead.Parameters {
		legMap[p.Key] = p
	}
	if len(legMap) != 6 {
		t.Fatalf("expected 6 legacy parameters decoded, got %d: %+v", len(legMap), legacyRead.Parameters)
	}
	if p := legMap["nodes"]; p.Type != deployapi.ParamTypeHost || p.Description != "部署主机" {
		t.Fatalf("legacy hosts param mismatch: %+v", p)
	}
	if p := legMap["appPort"]; p.Type != deployapi.ParamTypeString || p.DefaultValue != "8080" {
		t.Fatalf("legacy string param mismatch: %+v", p)
	}
	if p := legMap["skipInit"]; p.Type != deployapi.ParamTypeBool || p.DefaultValue != "false" {
		t.Fatalf("legacy stepParams bool false mismatch: %+v", p)
	}
	if p := legMap["skipWarmup"]; p.Type != deployapi.ParamTypeBool || p.DefaultValue != "false" || p.Description != "跳过预热" {
		t.Fatalf("legacy declaredVars bool false mismatch: %+v", p)
	}
	if p := legMap["dryRun"]; p.Type != deployapi.ParamTypeBool || p.HasDefault() || p.DefaultValue != "" {
		t.Fatalf("legacy declaredVars unset bool must stay unset, got %+v", p)
	}
	if p := legMap["TARGET_ENV"]; p.Type != deployapi.ParamTypeString || p.DefaultValue != "staging" {
		t.Fatalf("legacy declaredVars string mismatch: %+v", p)
	}

	// Save-as from legacy template must preserve all decoded parameters cleanly.
	var legacyClone deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates/"+legacyID+"/save-as", map[string]any{"name": "legacy-clone"}, http.StatusCreated, &legacyClone)
	var legacyCloneReload deployapi.TemplateRecord
	h.API(http.MethodGet, base+"/templates/"+legacyClone.ID, nil, http.StatusOK, &legacyCloneReload)
	if len(legacyCloneReload.Parameters) != 6 {
		t.Fatalf("save-as clone lost legacy parameters: %+v", legacyCloneReload.Parameters)
	}

	// Direct import of legacy JSON envelope (no "parameters", only stepParams/declaredVars).
	var legacyImported deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates/import", map[string]any{
		"template": json.RawMessage(legacyPayload),
	}, http.StatusCreated, &legacyImported)
	if len(legacyImported.Parameters) != 6 {
		t.Fatalf("legacy import lost parameters: %+v", legacyImported.Parameters)
	}

	// 6. Stack creation: omitted vs explicit false vs invalid boolean values.
	// 6a) Omitting required boolean param without default -> 422 parameters.mustConfirm.
	resp = h.DoRaw(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "missing-required-bool",
		"templateId": created.ID,
		"parameters": map[string]any{},
	}, nil)
	status, errEnv = readFieldErrors(t, resp)
	if status != http.StatusUnprocessableEntity || !hasFieldError(errEnv.Error.Details.Fields, "parameters.mustConfirm") {
		t.Fatalf("omitted required bool: status=%d env=%+v", status, errEnv)
	}

	// 6b) Empty string or null for required boolean param -> still unprovided -> 422.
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

	// 6c) Explicit JSON false satisfies required bool, explicit "false" overrides default true,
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

	// 7. Run-group execution also validates and resolves member boolean parameters.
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
}

func TestD26TemplateImportStrictLegacyAndCanonicalFieldsPostgres(t *testing.T) {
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
		{"legacyDeclaredVarsOK", "declaredVars", []M{{"key": "enabled", "varType": "boolean", "defaultVal": false}}, http.StatusCreated, "", "false"},
		{"legacyStepParamsUnset", "stepParams", []M{{"name": "enabled", "type": "boolean"}}, http.StatusCreated, "", "unset"},
		{"legacyTextAndHostOK", "declaredVars", []M{{"key": "nodes", "varType": "hosts", "defaultVal": "web-01, web-02"}, {"key": "note", "varType": "string", "defaultVal": "ok"}}, http.StatusCreated, "", "multi"},
		{"canonicalInvalidBool", "parameters", []M{{"key": "enabled", "type": "bool", "defaultValue": "yes"}}, http.StatusUnprocessableEntity, "parameters[0].defaultValue", ""},
		{"canonicalInvalidLabel", "parameters", []M{{"key": "enabled", "type": "bool", "label": []any{"bad"}}}, http.StatusUnprocessableEntity, "parameters[0].label", ""},
		{"legacyDeclaredVarsInvalidBool", "declaredVars", []M{{"key": "enabled", "varType": "boolean", "defaultVal": "yes"}}, http.StatusUnprocessableEntity, "declaredVars[0].defaultVal", ""},
		{"legacyStepParamsNumericBool", "stepParams", []M{{"name": "enabled", "type": "boolean", "value": 1}}, http.StatusUnprocessableEntity, "stepParams[0].value", ""},
		{"legacyDeclaredVarsTypeArray", "declaredVars", []M{{"key": "enabled", "varType": []any{"boolean"}, "defaultVal": "false"}}, http.StatusUnprocessableEntity, "declaredVars[0].varType", ""},
		{"legacyStepParamsTypeObject", "stepParams", []M{{"name": "enabled", "type": M{"name": "bool"}, "value": false}}, http.StatusUnprocessableEntity, "stepParams[0].type", ""},
		{"legacyDeclaredVarsKeyArray", "declaredVars", []M{{"key": []any{"enabled"}, "varType": "boolean"}}, http.StatusUnprocessableEntity, "declaredVars[0].key", ""},
		{"legacyStepParamsNonArray", "stepParams", M{"name": "enabled", "type": "boolean"}, http.StatusUnprocessableEntity, "stepParams", ""},
		{"legacyDeclaredVarsNonStringDefault", "declaredVars", []M{{"key": "note", "varType": "string", "defaultVal": false}}, http.StatusUnprocessableEntity, "declaredVars[0].defaultVal", ""},
		{"legacyStepParamsInvalidHostDefault", "stepParams", []M{{"name": "nodes", "type": "hosts", "value": true}}, http.StatusUnprocessableEntity, "stepParams[0].value", ""},
	}

	for i, tc := range cases {
		t.Run(tc.title, func(t *testing.T) {
			name := fmt.Sprintf("d26-import-%02d-%s", i, tc.title)
			tpl := M{
				"name":    name,
				tc.source: tc.rawList,
				"steps":   []M{{"key": "s1", "type": "startStep", "name": "准备"}},
			}
			resp := h.DoRaw(http.MethodPost, root+"/import", M{"template": tpl}, nil)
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
				if len(ret.Parameters) != 1 || ret.Parameters[0]["type"] != deployapi.ParamTypeBool || ret.Parameters[0]["defaultValue"] != "false" {
					t.Fatalf("lost explicit false: %+v", ret.Parameters)
				}
				if _, hasDefBool := ret.Parameters[0]["defaultBool"]; hasDefBool {
					t.Fatalf("must not echo defaultBool: %+v", ret.Parameters)
				}
			case "unset":
				if len(ret.Parameters) != 1 || ret.Parameters[0]["type"] != deployapi.ParamTypeBool || ret.Parameters[0]["defaultValue"] != nil || ret.Parameters[0]["defaultBool"] != nil {
					t.Fatalf("expected unset bool param, got %+v", ret.Parameters)
				}
			case "multi":
				if len(ret.Parameters) != 2 || ret.Parameters[0]["type"] != deployapi.ParamTypeHost || ret.Parameters[0]["defaultValue"] != "web-01,web-02" || ret.Parameters[1]["type"] != deployapi.ParamTypeString || ret.Parameters[1]["defaultValue"] != "ok" {
					t.Fatalf("legacy host+text mismatch: %+v", ret.Parameters)
				}
			}
		})
	}

	// Conflicting stepParams vs declaredVars on same key must also reject with 422 and 0 writes.
	conflictName := "d26-import-conflict-types"
	resp := h.DoRaw(http.MethodPost, root+"/import", M{
		"template": M{
			"name":         conflictName,
			"stepParams":   []M{{"name": "flag", "type": "hosts"}},
			"declaredVars": []M{{"key": "flag", "varType": "boolean", "defaultVal": false}},
			"steps":        []M{{"key": "s1", "type": "startStep", "name": "准备"}},
		},
	}, nil)
	status, errEnv := readFieldErrors(t, resp)
	var conflictWritten int
	_ = db.QueryRowContext(ctx, "SELECT count(*) FROM deploy_templates WHERE family='dp_appmodel_t' AND payload::jsonb->>'name'=$1", conflictName).Scan(&conflictWritten)
	if status != http.StatusUnprocessableEntity || conflictWritten != 0 || !hasFieldError(errEnv.Error.Details.Fields, "declaredVars[0].varType") {
		t.Fatalf("conflict import: status=%d written=%d env=%+v", status, conflictWritten, errEnv)
	}
}

// TestD26TemplateEditorReadModifyDefaultValuePutRoundTripPostgres verifies the
// existing TemplateEditorPage flow (GET -> keep row fields -> change only defaultValue -> PUT -> GET)
// works losslessly for boolean parameters without dual-field drift, while still
// rejecting genuinely contradictory defaultValue + defaultBool inputs.
func TestD26TemplateEditorReadModifyDefaultValuePutRoundTripPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	root := "/api/v1/environments/" + h.EnvID + "/deploy/templates"
	type M = map[string]any

	for _, tc := range []struct {
		title    string
		initial  any
		next     string
		omitBool bool
	}{
		{"editorFalseToTrue", "false", "true", false},
		{"editorFalseToClear", "false", "", false},
		{"editorJSONFalseToTrue", false, "true", false},
		{"editorStandaloneDefBoolToClear", nil, "", false},
		{"textOnlySetTrue", "false", "true", true},
		{"textOnlyClear", "false", "", true},
	} {
		t.Run(tc.title, func(t *testing.T) {
			initParam := M{"key": "enabled", "type": "bool"}
			if tc.initial == nil {
				initParam["defaultBool"] = false
			} else {
				initParam["defaultValue"] = tc.initial
			}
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
			if tc.omitBool {
				delete(param, "defaultBool")
			}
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

	// Genuine contradiction on PUT (explicit defaultValue + conflicting defaultBool) MUST still return 422.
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
		if status != http.StatusUnprocessableEntity || !hasFieldError(errEnv.Error.Details.Fields, "parameters[0].defaultValue") {
			t.Fatalf("contradictory PUT %v: status=%d env=%+v", badParam, status, errEnv)
		}
	}
}

// TestD26TemplateSaveAsStrictValidationPostgres verifies handleSaveAsTemplate
// validates raw stored parameter declarations (canonical parameters and legacy
// stepParams/declaredVars) before creating a clone, rejecting invalid stored
// values with 422 field-level errors without inserting a copy or mutating source,
// while allowing valid explicit false and unset boolean templates to save-as cleanly.
func TestD26TemplateSaveAsStrictValidationPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	root := "/api/v1/environments/" + h.EnvID + "/deploy/templates"
	db, err := h.Server.OpenEnvironmentDB(ctx, h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	type M = map[string]any

	// 1. Invalid stored templates (canonical and legacy) MUST be rejected by save-as (422),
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
		{
			"storedLegacyDeclaredVarsInvalidBool",
			M{"amName": "src-bad-dv", "amVersion": "1", "declaredVars": []M{{"varName": "flag", "varType": "boolean", "defaultVal": "yes"}}, "steps": []M{{"key": "s1", "name": "准备", "type": "startStep"}}},
			"declaredVars[0].defaultVal",
		},
		{
			"storedLegacyDeclaredVarsTypeArray",
			M{"amName": "src-bad-dv-arr", "amVersion": "1", "declaredVars": []M{{"key": "flag", "varType": []any{"boolean"}, "defaultVal": false}}, "steps": []M{{"key": "s1", "name": "准备", "type": "startStep"}}},
			"declaredVars[0].varType",
		},
		{
			"storedLegacyStepParamsNumericBool",
			M{"amName": "src-bad-sp", "amVersion": "1", "stepParams": []M{{"name": "flag", "type": "boolean", "value": 1}}, "steps": []M{{"key": "s1", "name": "准备", "type": "startStep"}}},
			"stepParams[0].value",
		},
		{
			"storedLegacyStepParamsTypeObject",
			M{"amName": "src-bad-sp-obj", "amVersion": "1", "stepParams": []M{{"name": "flag", "type": M{"name": "bool"}, "value": false}}, "steps": []M{{"key": "s1", "name": "准备", "type": "startStep"}}},
			"stepParams[0].type",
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

	// 2. Valid stored legacy template (explicit false + unset bool + hosts + string) saves-as cleanly
	//    and reads back with single lossless defaultValue representation (no defaultBool echoed).
	validLegacyID := store.UID()
	validLegacyDoc, _ := json.Marshal(M{
		"amName":    "valid-legacy-saveas",
		"amVersion": "1.0.0",
		"declaredVars": []M{
			{"varName": "flagFalse", "varType": "boolean", "defaultVal": false},
			{"varName": "flagUnset", "varType": "boolean"},
			{"varName": "nodes", "varType": "hosts", "defaultVal": "web-01,web-02"},
			{"varName": "note", "varType": "string", "defaultVal": "hello"},
		},
		"steps": []M{{"key": "s1", "name": "准备", "type": "startStep"}},
	})
	if _, err := db.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, validLegacyID, validLegacyDoc); err != nil {
		t.Fatal(err)
	}
	var cloned struct {
		ID         string `json:"id"`
		Parameters []M    `json:"parameters"`
	}
	h.API(http.MethodPost, root+"/"+validLegacyID+"/save-as", M{"name": "valid-legacy-copy"}, http.StatusCreated, &cloned)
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
	if reread.Parameters[2]["type"] != deployapi.ParamTypeHost || reread.Parameters[2]["defaultValue"] != "web-01,web-02" {
		t.Fatalf("nodes mismatch: %+v", reread.Parameters[2])
	}
	if reread.Parameters[3]["type"] != deployapi.ParamTypeString || reread.Parameters[3]["defaultValue"] != "hello" {
		t.Fatalf("note mismatch: %+v", reread.Parameters[3])
	}
}

// TestD26MergedLegacySameKeyDefaultValidationPostgres verifies that when
// stepParams and declaredVars declare the same key and declaredVars omits
// varType (inheriting boolean/host from stepParams) or upgrades string->boolean,
// both import and save-as validate source defaults against the final merged
// type, report exact original field paths on 422 with zero new rows, and
// preserve export -> re-import round-trip for valid merged declarations.
func TestD26MergedLegacySameKeyDefaultValidationPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	root := "/api/v1/environments/" + h.EnvID + "/deploy/templates"
	db, err := h.Server.OpenEnvironmentDB(ctx, h.EnvID)
	if err != nil {
		t.Fatal(err)
	}
	type M = map[string]any

	for _, mode := range []string{"import", "save-as"} {
		for _, tc := range []struct {
			title     string
			stepParam M
			declVar   M
			wantOK    bool
			wantType  string
			wantVal   string
			wantField string
		}{
			{"inheritedBoolStrFalse", M{"name": "flag", "type": "boolean"}, M{"key": "flag", "defaultVal": "false"}, true, "bool", "false", ""},
			{"inheritedBoolJSONFalse", M{"name": "flag", "type": "boolean"}, M{"key": "flag", "defaultVal": false}, true, "bool", "false", ""},
			{"inheritedBoolUnset", M{"name": "flag", "type": "boolean"}, M{"key": "flag"}, true, "bool", "", ""},
			{"explicitBoolInvalid", M{"name": "flag", "type": "boolean"}, M{"key": "flag", "varType": "boolean", "defaultVal": "yes"}, false, "", "", "declaredVars[0].defaultVal"},
			{"inheritedBoolInvalid", M{"name": "flag", "type": "boolean"}, M{"key": "flag", "defaultVal": "yes"}, false, "", "", "declaredVars[0].defaultVal"},
			{"inheritedHostValid", M{"name": "nodes", "type": "hosts"}, M{"key": "nodes", "defaultVal": "web-01, web-02"}, true, "host", "web-01,web-02", ""},
			{"inheritedHostInvalid", M{"name": "nodes", "type": "hosts"}, M{"key": "nodes", "defaultVal": "web-01,,bad"}, false, "", "", "declaredVars[0].defaultVal"},
			{"upgradedBoolStepDefaultInvalid", M{"name": "flag", "type": "string", "value": "yes"}, M{"key": "flag", "varType": "boolean", "defaultVal": false}, false, "", "", "stepParams[0].value"},
		} {
			t.Run(mode+"/"+tc.title, func(t *testing.T) {
				name := "d26-merged-" + mode + "-" + tc.title
				data := M{
					"name":         name,
					"stepParams":   []M{tc.stepParam},
					"declaredVars": []M{tc.declVar},
					"steps":        []M{{"key": "s1", "name": "准备", "type": "startStep"}},
				}
				var resp *http.Response
				var srcID string
				var rawSrc []byte
				if mode == "import" {
					resp = h.DoRaw(http.MethodPost, root+"/import", M{"template": data}, nil)
				} else {
					srcID = store.UID()
					data["name"] = "source-" + name
					var merr error
					rawSrc, merr = json.Marshal(data)
					if merr != nil {
						t.Fatal(merr)
					}
					if _, eerr := db.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, srcID, rawSrc); eerr != nil {
						t.Fatal(eerr)
					}
					resp = h.DoRaw(http.MethodPost, root+"/"+srcID+"/save-as", M{"name": name}, nil)
					var same bool
					if serr := db.QueryRowContext(ctx, `SELECT payload::jsonb=$2::jsonb FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, srcID, string(rawSrc)).Scan(&same); serr != nil || !same {
						t.Fatalf("save-as mutated source template: same=%v err=%v", same, serr)
					}
				}

				var written int
				if qerr := db.QueryRowContext(ctx, `SELECT count(*) FROM deploy_templates WHERE family='dp_appmodel_t' AND payload::jsonb->>'name'=$1`, name).Scan(&written); qerr != nil {
					t.Fatal(qerr)
				}

				if !tc.wantOK {
					status, errEnv := readFieldErrors(t, resp)
					if status != http.StatusUnprocessableEntity || written != 0 || !hasFieldError(errEnv.Error.Details.Fields, tc.wantField) {
						t.Fatalf("status=%d written=%d fields=%+v, want 422 written=0 field=%q", status, written, errEnv.Error.Details.Fields, tc.wantField)
					}
					return
				}

				defer resp.Body.Close()
				if resp.StatusCode != http.StatusCreated || written != 1 {
					raw, _ := io.ReadAll(resp.Body)
					t.Fatalf("status=%d written=%d body=%s, want 201 written=1", resp.StatusCode, written, string(raw))
				}
				var created struct {
					ID         string `json:"id"`
					Parameters []M    `json:"parameters"`
				}
				if derr := json.NewDecoder(resp.Body).Decode(&created); derr != nil {
					t.Fatal(derr)
				}
				if len(created.Parameters) != 1 || created.Parameters[0]["type"] != tc.wantType {
					t.Fatalf("merged parameters mismatch: %+v", created.Parameters)
				}
				if _, echoed := created.Parameters[0]["defaultBool"]; echoed {
					t.Fatalf("must not echo defaultBool: %+v", created.Parameters[0])
				}
				gotVal, exists := created.Parameters[0]["defaultValue"]
				if (tc.wantVal == "" && exists) || (tc.wantVal != "" && gotVal != tc.wantVal) {
					t.Fatalf("defaultValue = %v (exists=%v), want %q", gotVal, exists, tc.wantVal)
				}

				// Export -> change name -> re-import MUST round-trip cleanly with 201.
				var exported M
				h.API(http.MethodGet, root+"/"+created.ID+"/export", nil, http.StatusOK, &exported)
				exported["template"].(M)["name"] = "again-" + name
				var reimported struct {
					Parameters []M `json:"parameters"`
				}
				h.API(http.MethodPost, root+"/import", exported, http.StatusCreated, &reimported)
				if len(reimported.Parameters) != 1 || reimported.Parameters[0]["type"] != tc.wantType {
					t.Fatalf("re-import mismatch: %+v", reimported.Parameters)
				}
			})
		}
	}
}
