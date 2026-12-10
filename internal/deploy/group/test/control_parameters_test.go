package group_test

import (
	"context"
	"hiops/internal/store"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/deploy/runconfig"
)

func TestControlWaitRetainsGroupDecisionAfterRestart(t *testing.T) {
	db := modelDB(t)
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO ` + store.LegacyTablePrefix + `deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','consumer-model','{"appId":"owner","assAmIds":["source"]}'),
 ('dp_appmodelgroupjob_t','run','{"appId":"owner","jobName":"old-run-name","status":"running","groupMembers":[{"jobId":"consumer"},{"jobId":"producer"}]}'),
 ('dp_appmodel_job_t','consumer','{"appId":"owner","amId":"consumer-model","groupId":"run","createBy":"operator","status":"running","inputParams":[{"key":"source.flag","type":"string","value":"true"}],"taskList":[{"taskType":"sleepStep","taskId":"wait"}]}'),
 ('dp_appmodel_task_t','wait','{"appId":"owner","jobId":"consumer","taskName":"wait","taskType":"sleepStep","status":"create","execBody":{"skip":"${source.flag}","startAmId":"source","startName":"ready"}}'),
 ('dp_appmodel_job_t','producer','{"appId":"owner","amId":"source","groupId":"old-run-name","status":"running","inputParams":[{"key":"flag","type":"string","value":"private-false-value"}],"taskList":[{"taskType":"startStep","taskId":"signal"}]}'),
 ('dp_appmodel_task_t','signal','{"appId":"owner","jobId":"producer","taskName":"ready","taskType":"startStep","status":"create"}'),
 ('dp_appmodel_job_t','unlisted','{"appId":"owner","amId":"source","groupId":"run","inputParams":[{"key":"flag","value":"true"}]}'),
 ('dp_appmodel_job_t','outside','{"appId":"foreign","amId":"source","groupId":"run","inputParams":[{"key":"flag","value":"true"}]}'),
 ('dp_appmodel_job_t','other-run','{"appId":"owner","amId":"source","groupId":"elsewhere","inputParams":[{"key":"flag","value":"true"}]}')`)
	tick := func(wantState string) {
		t.Helper()
		exec(`UPDATE ` + store.LegacyTablePrefix + `deployment_doc SET payload=payload-'controlCheckedAt' WHERE id='consumer'`)
		restarted := group.New(contract.Service{DB: db})
		err := restarted.ReconcileLocalControls(t.Context(), "owner", func(_ context.Context, actor string) (bool, error) {
			return actor == "operator", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var state, decision, own string
		err = db.QueryRow(`SELECT t.payload->>'status',t.payload#>>'{execBody,skip}',j.payload#>>'{inputParams,0,value}'
 FROM `+store.LegacyTablePrefix+`deployment_doc t JOIN `+store.LegacyTablePrefix+`deployment_doc j ON j.id='consumer' AND j.family=$1
 WHERE t.family=$2 AND t.id='wait'`, contract.ModelJobFamily, contract.TaskFamily).Scan(&state, &decision, &own)
		if err != nil || state != wantState || decision != "false" || own != "true" {
			t.Fatalf("status=%q decision=%q own input retained=%v (%v)", state, decision, own == "true", err)
		}
	}
	tick("running")
	exec(`UPDATE ` + store.LegacyTablePrefix + `deployment_doc SET payload=jsonb_set(payload,'{inputParams,0,value}','"true"') WHERE id='producer'`)
	tick("running")
	exec(`UPDATE ` + store.LegacyTablePrefix + `deployment_doc SET payload=jsonb_set(payload,'{status}','"success"') WHERE id='signal'`)
	tick("success")
	var logs int
	err := db.QueryRow(`SELECT jsonb_array_length(payload->'execResult') FROM `+store.LegacyTablePrefix+`deployment_doc
 WHERE family=$1 AND payload->>'taskId'='wait'`, contract.TaskLogFamily).Scan(&logs)
	if err != nil || logs != 2 {
		t.Fatalf("expected one waiting and one terminal log, got %d (%v)", logs, err)
	}
}

func TestControlSkipReferences(t *testing.T) {
	own := map[string]contract.Document{
		"head": {"value": "Tr"}, "tail": {"value": "Ue"}, "src.flag": {"value": false},
		"hosts":     {"type": "hosts", "value": []contract.Document{{"ready": false, "auth": "opaque-credential"}, {"ready": true}}},
		"src.nodes": {"type": "hosts", "value": []contract.Document{{"ready": false}}},
	}
	peers := map[string][]*contract.DeploymentJob{"src": {
		{Inputs: map[string]contract.Document{"flag": {"value": true}, "nodes": {"type": "hosts", "value": `[{"ready":true}]`}}},
	}}
	for _, entry := range []struct {
		expression   string
		expect, fail bool
	}{
		{"${head}${tail}", true, false}, {"${src.flag}", true, false}, {"x${src.flag}", false, false},
		{"${hosts[1][ready]}", true, false}, {"${src.nodes[0][ready]}", true, false},
		{"${src.nodes[1][ready]}", false, false}, {"${src.nodes[0;1][ready]}", false, false},
		{"${src.nodes[8][ready]}", false, true}, {"${missing}", false, true},
		{"${hosts[0][auth]}", false, true},
	} {
		step := contract.Document{"skip": entry.expression}
		actual, err := runconfig.ResolveControlSkip(step, own, []string{"src"}, peers)
		if actual != entry.expect || (err != nil) != entry.fail {
			t.Errorf("%s got %v (%v)", entry.expression, actual, err)
		}
	}
	step := contract.Document{"skip": "${src.flag}"}
	actual, err := runconfig.ResolveControlSkip(step, own, nil, peers)
	if actual || err != nil {
		t.Fatalf("unlisted source replaced supplied input: %v (%v)", actual, err)
	}
}
