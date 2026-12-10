package deploy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func TestModelInstallPublishesUsableHostParametersPostgres(t *testing.T) {
	f := newModelInstallFlowFixture(t)
	steps := modelInstallFixtureSteps()
	steps[1] = contract.Document{"stepType": "installMinion", "stepName": "confirm-second", "masterIp": installFlowMaster,
		"minionHostName": "${verifiedHosts[0][hostName]}", "minionIp": "${verifiedHosts[0][ip]}", "outParam": "nextHosts"}
	job := f.deploy("read verified host", steps, nil)
	f.phase = "minion_reported"
	f.until(func() bool { return f.read(contract.ModelJobFamily, job).String("status") == "success" }, "second step did not consume the host output")
	if len(f.targets) != 2 {
		t.Fatalf("next install targets: %d", len(f.targets))
	}
	for _, key := range []string{installFlowKey, "nextHosts"} {
		hosts, err := runconfig.ControlHosts(f.runtime(job).Inputs[key])
		if err != nil || len(hosts) != 1 || hosts[0].String("ip") != installFlowIP || hosts[0].String("hostName") != installFlowHost {
			t.Fatalf("output %s: %+v, %v", key, hosts, err)
		}
	}
}

func TestModelInstallRemovesOnlyRetiredCredentialDeclarations(t *testing.T) {
	inner := contract.Document{"stepType": "installMinion", "stepName": "node", "masterIp": "192.0.2.20", "minionIp": "192.0.2.21",
		"minionHostName": "${nodeName}", "outParam": "ready", "pwd": "${oldPassword}", "user": "retired-user", "portal": 22}
	raw, err := json.Marshal(contract.Document{"steps": []contract.Document{inner}})
	if err != nil {
		t.Fatal(err)
	}
	common := contract.Document{"stepType": "common", "stepName": "subflow", "yamlString": string(raw)}
	model := contract.Document{"stepParams": []any{
		map[string]any{"name": "oldPassword", "type": "string", "desc": "[subflow]步骤使用参数."},
		map[string]any{"name": "nodeName", "type": "string", "desc": "[subflow]步骤使用参数."},
	}}
	if err = contract.NormalizeInstallDeclarations(model, []contract.Document{common}); err != nil {
		t.Fatal(err)
	}
	clean := common.String("yamlString")
	if strings.Contains(clean, "oldPassword") || strings.Contains(clean, "retired-user") || strings.Contains(clean, "portal") ||
		!strings.Contains(clean, "nodeName") || len(model.Objects("stepParams")) != 1 || model.Objects("stepParams")[0].String("name") != "nodeName" {
		t.Fatalf("unexpected normalized declarations or common YAML: %+v, %s", model, clean)
	}
	unchanged := common.String("yamlString")
	if err := contract.StripModelInstallCredentials(common); err != nil || unchanged != common.String("yamlString") {
		t.Fatal("reading an already normalized YAML changed its contents", err)
	}
}
