package legacyappmodel

import (
	"context"
	"testing"
)

func TestControlWaitRetainsGroupDecisionAfterRestart(t *testing.T) {
	db := modelDB(t)
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','consumer-model','{"appId":"owner","assAmIds":["source"]}'),
 ('dp_appmodelgroupjob_t','run','{"appId":"owner","jobName":"old-run-name","status":"running","groupMembers":[{"jobId":"consumer"},{"jobId":"producer"},{"jobId":"pending"}]}'),
 ('dp_appmodel_job_t','consumer','{"appId":"owner","amId":"consumer-model","groupId":"run","createBy":"operator","status":"running","inputParams":[{"key":"source.flag","type":"string","value":"true"}],"taskList":[{"taskType":"sleepStep","taskId":"wait"}]}'),
 ('dp_appmodel_task_t','wait','{"appId":"owner","jobId":"consumer","taskName":"wait","taskType":"sleepStep","status":"create","execBody":{"skip":"${source.flag}","startAmId":"source","startName":"ready"}}'),
 ('dp_appmodel_job_t','producer','{"appId":"owner","amId":"source","groupId":"old-run-name","status":"running","inputParams":[{"key":"flag","type":"string","value":"private-false-value"}],"taskList":[{"taskType":"startStep","taskId":"signal"}]}'),
 ('dp_appmodel_task_t','signal','{"appId":"owner","jobId":"producer","taskName":"ready","taskType":"startStep","status":"create"}'),
 ('dp_appmodel_job_t','unlisted','{"appId":"owner","amId":"source","groupId":"run","inputParams":[{"key":"flag","value":"true"}]}'),
 ('dp_appmodel_job_t','pending','{"appId":"owner","amId":"source","groupId":"old-run-name","esImportState":"pending-review","inputParams":[{"key":"flag","value":"true"}]}'),
 ('dp_appmodel_job_t','outside','{"appId":"foreign","amId":"source","groupId":"run","inputParams":[{"key":"flag","value":"true"}]}'),
 ('dp_appmodel_job_t','other-run','{"appId":"owner","amId":"source","groupId":"elsewhere","inputParams":[{"key":"flag","value":"true"}]}')`)
	tick := func(wantState string) {
		t.Helper()
		exec(`UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt' WHERE id='consumer'`)
		restarted := service{db: db}
		err := restarted.reconcileLocalControls(t.Context(), "owner", func(_ context.Context, actor string) (bool, error) {
			return actor == "operator", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var state, decision, own string
		err = db.QueryRow(`SELECT t.payload->>'status',t.payload#>>'{execBody,skip}',j.payload#>>'{inputParams,0,value}'
 FROM liveops_deployment_doc t JOIN liveops_deployment_doc j ON j.id='consumer' AND j.family=$1
 WHERE t.family=$2 AND t.id='wait'`, modelJobFamily, taskFamily).Scan(&state, &decision, &own)
		if err != nil || state != wantState || decision != "false" || own != "true" {
			t.Fatalf("status=%q decision=%q own input retained=%v (%v)", state, decision, own == "true", err)
		}
	}
	tick("running")
	exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{inputParams,0,value}','"true"') WHERE id='producer'`)
	tick("running")
	exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{status}','"success"') WHERE id='signal'`)
	tick("success")
	var logs int
	err := db.QueryRow(`SELECT jsonb_array_length(payload->'execResult') FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'taskId'='wait'`, taskLogFamily).Scan(&logs)
	if err != nil || logs != 2 {
		t.Fatalf("expected one waiting and one terminal log, got %d (%v)", logs, err)
	}
}

func TestControlSkipReferences(t *testing.T) {
	own := map[string]document{
		"head": {"value": "Tr"}, "tail": {"value": "Ue"}, "src.flag": {"value": false},
		"hosts":     {"type": "hosts", "value": []document{{"ready": false, "auth": "opaque-credential"}, {"ready": true}}},
		"src.nodes": {"type": "hosts", "value": []document{{"ready": false}}},
	}
	peers := map[string][]*deploymentJob{"src": {
		{inputs: map[string]document{"flag": {"value": true}, "nodes": {"type": "hosts", "value": `[{"ready":true}]`}}},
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
		step := document{"skip": entry.expression}
		actual, err := resolveControlSkip(step, own, []string{"src"}, peers)
		if actual != entry.expect || (err != nil) != entry.fail {
			t.Errorf("%s got %v (%v)", entry.expression, actual, err)
		}
	}
	step := document{"skip": "${src.flag}"}
	actual, err := resolveControlSkip(step, own, nil, peers)
	if actual || err != nil {
		t.Fatalf("unlisted source replaced supplied input: %v (%v)", actual, err)
	}
}
