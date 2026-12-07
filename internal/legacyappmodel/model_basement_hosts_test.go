package legacyappmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestModelBasementRemovesLegacyLoginsOnSavePostgres(t *testing.T) {
	f := newModelInstallFlowFixture(t)
	hosts := []document{
		{"hostName": "fixture-a", "ip": "192.0.2.10", "pwd": "${discardOnly}", "note": "保留", "desc": "已有"},
		{"hostName": "fixture-b", "ip": "192.0.2.11", "pwd": "fixture-legacy-value"},
	}
	wire, err := json.Marshal(hosts)
	if err != nil {
		t.Fatal(err)
	}
	step := document{"stepType": "installBasement", "stepName": "agents", "type": "agent", "agentHosts": string(wire),
		"pwd": "fixture-form-value", "user": "fixture-retired-user", "sshPort": 22}
	id := f.save("基础组件兼容输入", []document{step})
	model := f.read(modelFamily, id)
	data, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	for _, retired := range []string{"discardOnly", "fixture-retired-user", "fixture-legacy-value", "fixture-form-value", "sshPort"} {
		if strings.Contains(string(data), retired) {
			t.Fatalf("retired field %q persisted", retired)
		}
	}
	var actual []document
	if json.Unmarshal([]byte(model.objects("steps")[0].string("agentHosts")), &actual) != nil || len(actual) != 2 || actual[0].string("note") != "保留" ||
		actual[0].string("desc") != "已有" || actual[1].string("hostName") != "fixture-b" || actual[1]["desc"] != nil {
		t.Fatal("saved host metadata or order changed", actual)
	}
	if len(model.objects("stepParams")) != 0 {
		t.Fatal("generated a declaration for a removed login", model["stepParams"])
	}
}

func TestModelBasementCommonYAMLAndProjectedHostInput(t *testing.T) {
	step := document{"stepType": "common", "stepName": "子流程", "yamlString": "steps:\n- stepType: installBasement\n  type: agent\n  agentHosts:\n  - hostName: a\n    ip: 192.0.2.8\n    pwd: old-fixture\n    note: kept\n"}
	if err := stripModelInstallCredentials(step); err != nil {
		t.Fatal(err)
	}
	raw := step.string("yamlString")
	if strings.Contains(raw, "old-fixture") || !strings.Contains(raw, "kept") {
		t.Fatal("nested host fields", raw)
	}
	projected := document{"agentHosts": "${nodes}"}
	changed, err := cleanBasementAgentHosts(projected, nil)
	if err != nil || changed || projected.string("agentHosts") != "${nodes}" {
		t.Fatal("lost dynamic source", changed, err)
	}
	broken := document{"agentHosts": "[{\"pwd\":\"old-fixture\"}"}
	if _, err := cleanBasementAgentHosts(broken, nil); err == nil {
		t.Fatal("accepted malformed host data")
	}
	broken["stepType"], broken["stepName"] = "installBasement", "old"
	if err := normalizeInstallDeclarations(document{}, []document{broken}); err != nil || broken["agentHosts"] != nil {
		t.Fatal("an unreadable historical host list blocked the model catalog or exposed its contents", err)
	}
}
