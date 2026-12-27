package stackops_test

import (
	"testing"

	"hiops/internal/deploy/contract"
)

// Results from before check sequences count only for the host and check they name.
func TestLegacyStackKeepsMatchingOldResultsPostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, one, 200)
	seed(t, f.db, `UPDATE deploy_stack_entries SET payload=payload||'{"lastStatusCheckAt":"PRIVATE_MARK","statusCheckResults":[
      {"executor":"node","checkId":"tcp","checkName":"A TCP","checkType":"tcp","targetHost":"host-1","checkedAt":"2026-10-05T08:01:00Z","verdict":"passed","message":"PRIVATE_MARK"}]}'`)
	view := f.read(t, oldURL)
	if view["lastStatusCheckAt"] != "2026-10-05T08:01:00Z" || view["checkState"] != "complete" || view["checkSequence"] != float64(0) {
		t.Fatal("matching result not shown", view)
	}
	seed(t, f.db, `UPDATE deploy_stack_entries SET payload=jsonb_set(payload,'{statusCheckResults,0,targetHost}','"host-2"')`)
	view = f.read(t, oldURL)
	if view["checkState"] != "unknown" || view["lastStatusCheckAt"] != nil {
		t.Fatal("result of another host shown", view)
	}
}

// An old stack belongs to a template only when its group says so. Contradicting
// records are refused before any check starts.
func TestLegacyStackConflictsPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	seed(t, f.db, `UPDATE deploy_stack_groups SET payload=payload-'amVersion'`)
	if view := f.read(t, oldURL); view["bindingState"] != "unverified" || view["templateVersion"] != "" {
		t.Fatal("followed the current template version", view)
	}
	f.expect(t, "POST", oldURL+checkSuffix, "{}", 422)
	for name, change := range map[string]string{
		"missing member":    `{"amVersion":"v1","appStackId":[]}`,
		"twice a member":    `{"amVersion":"v1","appStackId":["stack-old","stack-old"]}`,
		"other template":    `{"amVersion":"v1","appModelId":"outside"}`,
		"other version":     `{"amVersion":"v2"}`,
		"other environment": `{"amVersion":"v1","projectId":"outside"}`,
	} {
		tx, err := f.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		var before string
		if err := tx.QueryRow(`SELECT payload FROM deploy_stack_groups`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		_ = tx.Rollback()
		seed(t, f.db, `UPDATE deploy_stack_groups SET payload=payload||$1::jsonb`, change)
		seed(t, f.db, `UPDATE deploy_stack_entries SET payload=payload||'{"amVersion":"v1"}'`)
		if w := f.send("POST", oldURL+checkSuffix, "{}"); w.Code != 404 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		seed(t, f.db, `UPDATE deploy_stack_groups SET payload=$1::jsonb`, before)
	}
	if f.calls.Load() != 0 {
		t.Fatal("a refused stack was checked")
	}
}

// Stacks made by an old template job must agree with that job, field by field.
func TestLegacyStackOfTemplateJobPostgres(t *testing.T) {
	f := setup(t)
	group := contract.ResourceNetworkID("model-stack-group-v1", "app-demo", "model", "task")[:32]
	id := contract.ResourceNetworkID("model-stack-host-v1", group, "log")[:32]
	seed(t, f.db, `INSERT INTO deploy_stacks VALUES ('model','dp_appmodel_job_t','{"appId":"app-demo","amId":"tpl-demo","amVersion":"v1","createBy":"operator","taskList":[{"taskId":"task","taskType":"createStack"}]}')`)
	seed(t, f.db, `INSERT INTO deploy_stack_groups VALUES ($1,jsonb_build_object('groupId',$1::text,'appId','app-demo','appModelId','tpl-demo',
        'modelJobId','model','modelTaskId','task','createBy','operator','appStackId',jsonb_build_array('model')))`, group)
	seed(t, f.db, `INSERT INTO deploy_stack_entries VALUES ($1,jsonb_build_object('stackId',$1::text,'appId','app-demo','appModelId','tpl-demo','groupId',$2::text,
        'hostName','host-1','hostIp','192.0.2.1','modelHostLogId','log','modelGroupId',$2::text,'modelJobId','model','modelTaskId','task','createBy','operator'))`, id, group)
	url := stackBase + "stacks/" + id + "/ops"
	if view := f.read(t, url); view["templateId"] != "tpl-demo" || view["templateVersion"] != "v1" || view["bindingState"] != "verified" {
		t.Fatal("version of the job not used", view)
	}
	for name, change := range map[string]string{
		"other job version":   `UPDATE deploy_stack_entries SET payload=payload||'{"amVersion":"v2"}' WHERE id='` + id + `'`,
		"other creator":       `UPDATE deploy_stacks SET payload=payload||'{"createBy":"someone"}' WHERE id='model'`,
		"task did not create": `UPDATE deploy_stacks SET payload=payload||'{"taskList":[{"taskId":"task","taskType":"script"}]}' WHERE id='model'`,
		"other group member":  `UPDATE deploy_stack_groups SET payload=payload||'{"appStackId":["other"]}' WHERE id='` + group + `'`,
		"no host log":         `UPDATE deploy_stack_entries SET payload=payload-'modelHostLogId' WHERE id='` + id + `'`,
	} {
		seed(t, f.db, `CREATE TEMP TABLE before AS SELECT 'e' kind,id,payload FROM deploy_stack_entries UNION ALL SELECT 'g',id,payload FROM deploy_stack_groups UNION ALL SELECT 's',id,payload FROM deploy_stacks`)
		seed(t, f.db, change)
		if w := f.send("GET", url, ""); w.Code != 404 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		seed(t, f.db, `UPDATE deploy_stack_entries t SET payload=b.payload FROM before b WHERE b.kind='e' AND b.id=t.id;
        UPDATE deploy_stack_groups t SET payload=b.payload FROM before b WHERE b.kind='g' AND b.id=t.id;
        UPDATE deploy_stacks t SET payload=b.payload FROM before b WHERE b.kind='s' AND b.id=t.id;
        DROP TABLE before`)
	}
	f.read(t, url)
}
