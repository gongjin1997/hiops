package legacyappmodel

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestXACTemplateReferencesUseTheModelInputMapping(t *testing.T) {
	step := document{"stepType": "xacDeploy", "stepName": "stack", "appid": "demo", "env": "local", "stackName": "${stackLabel}",
		"templateBody": "name = \"${var.site}\"",
		"inputs":       []any{map[string]any{"key": "site", "value": "${city}"}},
		"outPuts":      []any{map[string]any{"key": "endpoint", "value": "${module.example.endpoint}"}}}
	tail := document{"stepType": "syncIacConfigs", "stepName": "after", "configs": []any{map[string]any{"key": "url", "inputParam": "endpoint"}}}
	params, refs := deriveParameters([]document{step, tail})
	var names []string
	for _, p := range params {
		names = append(names, p.string("name"))
	}
	if !slices.Equal(names, []string{"city", "stackLabel"}) || len(refs) != 0 {
		t.Fatalf("parameters %v, referenced models %v", names, refs)
	}
	model := document{"amId": "saved", "steps": []document{step, tail}, "stepParams": []document{
		{"name": "var.site", "type": "string", "desc": "[stack]步骤使用参数."},
		{"name": "city", "type": "string", "desc": "[stack]步骤使用参数."},
		{"name": "stackLabel", "type": "string", "desc": "[stack]步骤使用参数."},
		{"name": "var.site", "type": "string", "desc": "操作人配置", "value": "保留"},
	}}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	archived, err := decodeDocument(raw)
	if err != nil {
		t.Fatal(err)
	}
	normalizeStackDeclarations(archived)
	found := archived.objects("stepParams")
	if len(found) != 3 || found[2].string("value") != "保留" {
		t.Fatal("old model could not recover its declarations", found)
	}
}
