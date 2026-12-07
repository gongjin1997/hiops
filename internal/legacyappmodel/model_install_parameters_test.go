package legacyappmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestModelInstallPublishesUsableHostParametersPostgres(t *testing.T) {
	f := newModelInstallFlowFixture(t)
	steps := modelInstallFixtureSteps()
	steps[1] = document{"stepType": "installMinion", "stepName": "confirm-second", "masterIp": installFlowMaster,
		"minionHostName": "${verifiedHosts[0][hostName]}", "minionIp": "${verifiedHosts[0][ip]}", "outParam": "nextHosts"}
	job := f.deploy("read verified host", steps, nil)
	f.phase = "minion_reported"
	f.until(func() bool { return f.read(modelJobFamily, job).string("status") == "success" }, "second step did not consume the host output")
	if len(f.targets) != 2 {
		t.Fatalf("next install targets: %d", len(f.targets))
	}
	for _, key := range []string{installFlowKey, "nextHosts"} {
		hosts, err := controlHosts(f.runtime(job).inputs[key])
		if err != nil || len(hosts) != 1 || hosts[0].string("ip") != installFlowIP || hosts[0].string("hostName") != installFlowHost {
			t.Fatalf("output %s: %+v, %v", key, hosts, err)
		}
	}
}

func TestModelInstallRemovesOnlyRetiredCredentialDeclarations(t *testing.T) {
	inner := document{"stepType": "installMinion", "stepName": "node", "masterIp": "192.0.2.20", "minionIp": "192.0.2.21",
		"minionHostName": "${nodeName}", "outParam": "ready", "pwd": "${oldPassword}", "user": "retired-user", "portal": 22}
	raw, err := json.Marshal(document{"steps": []document{inner}})
	if err != nil {
		t.Fatal(err)
	}
	common := document{"stepType": "common", "stepName": "subflow", "yamlString": string(raw)}
	model := document{"stepParams": []any{
		map[string]any{"name": "oldPassword", "type": "string", "desc": "[subflow]步骤使用参数."},
		map[string]any{"name": "nodeName", "type": "string", "desc": "[subflow]步骤使用参数."},
	}}
	if err = normalizeInstallDeclarations(model, []document{common}); err != nil {
		t.Fatal(err)
	}
	clean := common.string("yamlString")
	if strings.Contains(clean, "oldPassword") || strings.Contains(clean, "retired-user") || strings.Contains(clean, "portal") ||
		!strings.Contains(clean, "nodeName") || len(model.objects("stepParams")) != 1 || model.objects("stepParams")[0].string("name") != "nodeName" {
		t.Fatalf("unexpected normalized declarations or common YAML: %+v, %s", model, clean)
	}
	unchanged := common.string("yamlString")
	if err := stripModelInstallCredentials(common); err != nil || unchanged != common.string("yamlString") {
		t.Fatal("reading an already normalized YAML changed its contents", err)
	}
}
