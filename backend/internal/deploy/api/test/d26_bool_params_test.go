package api_test

import (
	"encoding/json"
	"hiops/internal/deploy/contract"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/httpx"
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

func TestTemplateParamValidation(t *testing.T) {
	var valid []contract.TemplateParam
	if err := json.Unmarshal([]byte(`[
		{"key":" skipInit ","label":" 跳过初始化 ","type":"bool","defaultValue":"false","description":"说明","required":true,"sensitive":true},
		{"key":"unset","type":"bool"},
		{"key":"empty","type":"bool","defaultValue":""},
		{"key":"hosts","type":"host","defaultValue":"web-01, web-02"},
		{"key":"plain","type":"string","defaultValue":" hello "}
	]`), &valid); err != nil {
		t.Fatal(err)
	}
	got, fields := contract.ValidateAndNormalizeTemplateParams(valid)
	if len(fields) != 0 {
		t.Fatalf("valid parameters refused: %+v", fields)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"key":"skipInit","label":"跳过初始化","type":"bool","defaultValue":"false","description":"说明","required":true,"sensitive":true},` +
		`{"key":"unset","type":"bool"},{"key":"empty","type":"bool"},{"key":"hosts","type":"host","defaultValue":"web-01,web-02"},` +
		`{"key":"plain","type":"string","defaultValue":" hello "}]`; string(raw) != want {
		t.Fatalf("parameters\n%s\nwant\n%s", raw, want)
	}

	for _, tc := range []struct{ param, field string }{
		{`{"key":"a","type":"number"}`, "type"},
		{`{"key":"a","type":"boolean"}`, "type"},
		{`{"key":"a"}`, "type"},
		{`{"key":"a","type":123}`, "type"},
		{`{"key":"a","type":"bool","defaultValue":"yes"}`, "defaultValue"},
		{`{"key":"a","type":"bool","defaultValue":false}`, "defaultValue"},
		{`{"key":"a","type":"string","defaultValue":false}`, "defaultValue"},
		{`{"key":"a","type":"host","defaultValue":true}`, "defaultValue"},
		{`{"key":"a","type":"string","label":["bad"]}`, "label"},
		{`{"key":"a","type":"string","required":"yes"}`, "required"},
		{`{"key":"a","type":"string","isSecret":true}`, "isSecret"},
		{`{"key":"a","type":"string","sensitive":true,"sensitive":false}`, "sensitive"},
		{`{"key":"a","type":"string","sensitive":null}`, "sensitive"},
		{`{"key":"dup","type":"bool"}`, "key"},
		{`{"key":"","type":"string"}`, "key"},
		{`{"key":"with space","type":"string"}`, "key"},
		{`{"key":["a"],"type":"string"}`, "key"},
	} {
		var params []contract.TemplateParam
		if err := json.Unmarshal([]byte(`[{"key":"dup","type":"string"},`+tc.param+`]`), &params); err != nil {
			t.Fatalf("%s must reach validation: %v", tc.param, err)
		}
		if _, fields := contract.ValidateAndNormalizeTemplateParams(params); len(fields) != 1 || !hasFieldError(fields, "parameters[1]."+tc.field) {
			t.Errorf("%s: %+v, want %s", tc.param, fields, tc.field)
		}
	}
}

func TestTemplateParamSchema(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	raw, err := json.Marshal(doc.Components.Schemas["TemplateParam"])
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Required   []string
		Properties map[string]struct {
			Type string
			Enum []string
		}
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if p := schema.Properties; !slices.Equal(p["type"].Enum, []string{"string", "host", "bool"}) || p["defaultValue"].Type != "string" || p["description"].Type != "string" || !slices.Contains(schema.Required, "type") {
		t.Fatalf("contract.TemplateParam schema: %s", raw)
	}
}

// TestTemplateParamsPostgres follows typed parameters from the template through
// its copies to the stacks and run groups that take their values.
func TestTemplateParamsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	steps := []stepMap{{"key": "s1", "name": "起始", "type": "startStep"}}
	templates := base + "/templates"
	bad := stepMap{"name": "bad", "steps": steps, "parameters": []stepMap{{"key": "x", "type": "float"}, {"key": "flag", "type": "bool", "defaultValue": "yes"}}}
	input := stepMap{"name": "typed", "version": "1.0.0", "steps": steps, "parameters": []stepMap{
		{"key": "skipInit", "label": "跳过初始化", "type": "bool", "defaultValue": "false", "description": "默认 false"},
		{"key": "enableTrace", "type": "bool", "defaultValue": "true"},
		{"key": "mustConfirm", "type": "bool", "required": true},
		{"key": "optionalFlag", "type": "bool"},
		{"key": "targetHosts", "type": "host", "defaultValue": "app-01,app-02"},
		{"key": "releaseTag", "type": "string", "defaultValue": "v1"},
	}}
	var created, fetched, copied, imported deployapi.TemplateRecord
	h.API("POST", templates, input, 201, &created)
	path := templates + "/" + created.ID
	h.API("GET", path, nil, 200, &fetched)
	h.API("POST", path+"/save-as", stepMap{"name": "copy"}, 201, &copied)
	var file json.RawMessage
	h.API("GET", path+"/export", nil, 200, &file)
	h.API("POST", templates, previewTemplate(t, h, file), 201, &imported)
	for _, tpl := range []deployapi.TemplateRecord{fetched, copied, imported} {
		if len(tpl.Parameters) != 6 || !reflect.DeepEqual(tpl.Parameters, created.Parameters) {
			t.Fatalf("parameters changed: %+v, want %+v", tpl.Parameters, created.Parameters)
		}
	}
	before := versionState(t, h)
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", templates, bad}, {"PUT", path, bad}, {"POST", templates + "/preview", stepMap{"formatVersion": 1, "template": bad}},
	} {
		status, issues := readFieldErrors(t, h.DoRaw(tc.method, tc.path, tc.body, nil))
		if status != 422 || issues.Error.Code != httpx.ErrCodeValidationFailed || !hasFieldError(issues.Error.Details.Fields, "parameters[0].type") || !hasFieldError(issues.Error.Details.Fields, "parameters[1].defaultValue") {
			t.Fatalf("%s %s: %d %+v", tc.method, tc.path, status, issues)
		}
	}
	unchangedVersions(t, h, before)

	var group deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "typed", "members": []stepMap{{"templateId": created.ID}}}, 201, &group)
	for name, start := range map[string]struct {
		path string
		body stepMap
	}{
		"template": {base + "/stacks", stepMap{"templateId": created.ID}},
		"group":    {base + "/stacks", stepMap{"templateKind": "group", "templateId": group.ID}},
	} {
		for _, tc := range []struct {
			values stepMap
			fields []string
		}{
			{stepMap{}, []string{"mustConfirm"}},
			{stepMap{"mustConfirm": "", "skipInit": "yes"}, []string{"mustConfirm", "skipInit"}},
			{stepMap{"mustConfirm": true, "undeclared": "x"}, []string{"undeclared"}},
		} {
			start.body["parameters"] = tc.values
			status, issues := readFieldErrors(t, h.DoRaw("POST", start.path, start.body, nil))
			for _, f := range tc.fields {
				if status != 422 || !hasFieldError(issues.Error.Details.Fields, "parameters."+f) {
					t.Fatalf("%s %v: %d %+v", name, tc.values, status, issues)
				}
			}
		}
		// An omitted value takes the default; false is a value.
		start.body["parameters"] = stepMap{"mustConfirm": false, "enableTrace": "false"}
		var stack deployapi.StackRecord
		h.API("POST", start.path, start.body, 202, &stack)
		if want := map[string]string{"mustConfirm": "false", "enableTrace": "false", "skipInit": "false", "targetHosts": "app-01,app-02", "releaseTag": "v1"}; !maps.Equal(stack.Parameters, want) {
			t.Fatalf("%s: parameters %v, want %v", name, stack.Parameters, want)
		}
	}
}
