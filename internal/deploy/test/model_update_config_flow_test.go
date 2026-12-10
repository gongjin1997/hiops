package deploy_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"hiops/internal/configcenter"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/deploy/runconfig"
)

func newUpdateConfigGraphFixture(t *testing.T) *catalogFlowFixture {
	t.Helper()
	f := newCatalogFlow(t)
	if _, err := f.s.DB.Exec(configcenter.SplitSchema); err != nil {
		t.Fatal(err)
	}
	// Use the application's persisted label and parameter documents so that the
	// real config-center service selects the registered owner and storage type.
	for _, scope := range []struct{ label, id, app string }{{"label-a", "param-a", "owner"}, {"label-b", "param-b", "owner"}, {"label-c", "outside", "other"}} {
		label := contract.Document{"confId": scope.label, "labelName": scope.label, "appId": scope.app, "attribute": "fixture"}
		row := contract.Document{"paramsId": scope.id, "confId": scope.label, "key": "region", "name": "Region", "type": "string", "value": "old", "createdBy": "fixture", "lastUpdatedBy": "fixture", "version": 7}
		for _, d := range []struct {
			table, id string
			value     contract.Document
		}{{"config_labels", scope.label, label}, {"config_items", scope.id, row}} {
			b, _ := json.Marshal(d.value)
			if _, err := f.s.DB.Exec("INSERT INTO "+d.table+" (id,payload) VALUES($1,$2::jsonb)", d.id, string(b)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

func modelUpdateGraphSteps(ids ...string) []contract.Document {
	rows := make([]contract.Document, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, contract.Document{"pid": id, "type": "string", "key": "region", "name": "Region", "value": "${zone}"})
	}
	return []contract.Document{{"stepName": "apply values", "stepType": "updateConfig", "configs": rows}, {"stepName": "after values", "stepType": "startStep"}}
}

func submitModelUpdateGraph(f *catalogFlowFixture, model, name, code string) string {
	return f.post(contract.DeployPrefix+"/deployApp", "owner", contract.Document{"amId": model, "regions": "default", "timeOut": "120", "jobName": name, "inputParams": []contract.Document{{"key": "zone", "type": "string", "value": "test zone"}}}, code).String("jobId")
}

func readModelConfigValue(t *testing.T, db *sql.DB, id string) (string, string) {
	t.Helper()
	var value, changed string
	if err := db.QueryRow("SELECT payload->>'value',coalesce(payload->>'lastUpdatedDate','') FROM config_items WHERE id=$1", id).Scan(&value, &changed); err != nil {
		t.Fatal(err)
	}
	return value, changed
}

func waitForUpdateConfigGraph(t *testing.T, f *catalogFlowFixture, id string) {
	t.Helper()
	for range 24 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
		if contract.TerminalJob(f.state(id)) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("configuration graph did not finish", f.state(id))
}

func TestModelUpdateConfigDeploymentGraphPostgres(t *testing.T) {
	for _, test := range []string{"two labels", "foreign second row", "revoked after admission", "paused job", "missing permission at admission"} {
		t.Run(test, func(t *testing.T) {
			f := newUpdateConfigGraphFixture(t)
			ids := []string{"param-a", "param-b"}
			if test == "foreign second row" {
				ids[1] = "outside"
			}
			model := f.model("config-graph", modelUpdateGraphSteps(ids...))
			if test == "missing permission at admission" {
				f.denied = configcenter.DeploymentConfigUpdatePath
				submitModelUpdateGraph(f, model, "denied", "201")
				if f.count("SELECT count(*) FROM deploy_stacks WHERE family=$1", contract.ModelJobFamily) != 0 {
					t.Fatal("denial created a job")
				}
				return
			}
			root := submitModelUpdateGraph(f, model, "test configuration", "200")
			task, tail := f.task(root, "apply values"), f.task(root, "after values")
			if test == "revoked after admission" {
				f.denied = configcenter.DeploymentConfigUpdatePath
			}
			if test == "paused job" {
				f.post(contract.DeployPrefix+"/modifyJobStatus", "owner", contract.Document{"jobId": root, "newStatus": "stop"}, "200")
				if err := f.tick(); err != nil {
					t.Fatal(err)
				}
				if value, _ := readModelConfigValue(t, f.s.DB, "param-a"); value != "old" || f.state(tail) == "success" {
					t.Fatal("stopped graph changed configuration")
				}
				f.post(contract.DeployPrefix+"/modifyJobStatus", "owner", contract.Document{"jobId": root, "newStatus": "running"}, "200")
			}
			waitForUpdateConfigGraph(t, f, root)
			if test == "foreign second row" || test == "revoked after admission" {
				if f.state(root) != "fail" || f.state(task) != "fail" || f.state(tail) == "success" {
					t.Fatalf("invalid write released successor: %s %s %s", f.state(root), f.state(task), f.state(tail))
				}
				for _, id := range []string{"param-a", "param-b", "outside"} {
					if value, _ := readModelConfigValue(t, f.s.DB, id); value != "old" {
						t.Fatal("failed batch changed a parameter", id)
					}
				}
				return
			}
			if f.state(root) != "success" || f.state(task) != "success" || f.state(tail) != "success" {
				t.Fatalf("configuration and successor failed: %s %s %s", f.state(root), f.state(task), f.state(tail))
			}
			for _, id := range ids {
				v, _ := readModelConfigValue(t, f.s.DB, id)
				if v != "test zone" {
					t.Fatal("resolved input was not written", id)
				}
			}
			// Replace only public projections; a subsequently edited value must not
			// be overwritten by a replay of the already committed private receipt.
			_, err := f.s.DB.Exec("UPDATE config_items SET payload=jsonb_set(payload,'{value}',to_jsonb('post-commit edit'::text)) WHERE id='param-a'")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.s.DB.Exec("UPDATE deploy_stacks SET payload=(payload-'controlCheckedAt')||'{\"status\":\"running\"}'::jsonb WHERE id=$1", root); err != nil {
				t.Fatal(err)
			}
			_, err = f.s.DB.Exec("UPDATE deploy_stack_tasks SET payload=(payload-'controlCheckedAt')||'{\"status\":\"running\"}'::jsonb WHERE id=$1", task)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.tick(); err != nil {
				t.Fatal(err)
			}
			if value, _ := readModelConfigValue(t, f.s.DB, "param-a"); value != "post-commit edit" || f.state(task) != "success" {
				t.Fatal("replay repeated a parameter write or lost its receipt")
			}
			if f.count("SELECT (SELECT count(*) FROM deploy_stacks WHERE family=$1 AND strpos(payload::text,'test zone')>0)+(SELECT count(*) FROM deploy_stack_tasks WHERE family=$2 AND strpos(payload::text,'test zone')>0)+(SELECT count(*) FROM deploy_stack_logs WHERE family=$3 AND strpos(payload::text,'test zone')>0)", contract.ModelJobFamily, contract.TaskFamily, contract.TaskLogFamily) != 0 {
				t.Fatal("resolved parameter appeared in public deployment records")
			}
		})
	}
}

func TestModelUpdateConfigInlineGroupAndNestedPostgres(t *testing.T) {
	for _, kind := range []string{"group", "common", "app"} {
		t.Run(kind, func(t *testing.T) {
			f := newUpdateConfigGraphFixture(t)
			steps := modelUpdateGraphSteps("param-a")
			origin := contract.DeployPrefix + "/deployApp"
			var root, group string
			switch kind {
			case "group":
				origin = contract.GroupPrefix + "/deploy"
				model := f.model("group member", steps)
				f.post(contract.GroupPrefix+"/save", "owner", contract.Document{"groupName": "config group", "groupVersion": "1", "serviceName": "fixture", "microService": "application", "amMembers": []contract.Document{{"amId": model, "aliaName": "config"}}}, "200")
				definition := f.post(contract.GroupPrefix+"/query", "owner", contract.Document{"groupName": "config group"}, "200").Objects("data")[0]
				run := contract.ObjectField(f.post(origin, "owner", contract.Document{"groupId": definition.String("id"), "jobName": "change", "timeout": 120, "inputParams": []contract.Document{{"key": "zone", "type": "string", "value": "group"}}}, "200"), "data")
				group = run.String("id")
				root = run.Objects("groupMembers")[0].String("jobId")
			case "common":
				yaml, _ := json.Marshal(contract.Document{"steps": steps})
				root = submitModelUpdateGraph(f, f.model("common configuration", []contract.Document{{"stepType": "common", "stepName": "wrapper", "yamlString": string(yaml)}, {"stepType": "startStep", "stepName": "parent tail"}}), "nested common", "200")
			case "app":
				child := f.model("child config", steps)
				container := f.post(contract.Prefix+"/save", "owner", contract.Document{"amName": "composite configuration", "amVersion": "1", "amType": "cluster", "share": "N", "steps": []contract.Document{{"stepType": "app", "stepName": "child", "amType": "app", "amId": child, "stepParams": []contract.Document{}}, {"stepType": "startStep", "stepName": "parent tail"}}}, "200").String("data")
				root = submitModelUpdateGraph(f, container, "nested template", "200")
			}
			for range 12 {
				if f.state(root) == "success" {
					break
				}
				if err := f.tick(); err != nil {
					t.Fatal(err)
				}
			}
			want := kind
			if kind == "common" || kind == "app" {
				want = "test zone"
			}
			if v, _ := readModelConfigValue(t, f.s.DB, "param-a"); v != want || f.state(root) != "success" || group != "" && f.state(group) != "success" {
				t.Fatal("entry did not apply its environment value and complete its graph", kind, f.state(root))
			}
			if f.count("SELECT count(*) FROM deploy_runtime_works WHERE action=$1 AND actor=$2 AND app_id='owner'", origin, catalogFixtureActor) < 1 {
				t.Fatal("the original entry was not recorded")
			}
		})
	}
}

func TestModelUpdateConfigRuntimeResolutionPostgres(t *testing.T) {
	f := newUpdateConfigGraphFixture(t)
	if _, err := f.s.DB.Exec(`INSERT INTO config_dictionaries(id,namespace,code,name,ext_value1) VALUES('d_reg','platform','regionCode','Test mapping','west')`); err != nil {
		t.Fatal(err)
	}
	f.s.AuthorizeDeploymentDictionary = func(context.Context, *sql.Tx, string) (bool, error) { return true, nil }
	steps := modelUpdateGraphSteps("param-a", "param-b")
	rows := steps[0]["configs"].([]contract.Document)
	// The template registers inputs from value only. All five DTO strings
	// still participate in the normal and function passes when the job runs.
	rows[0]["pid"], rows[0]["key"], rows[0]["type"], rows[0]["name"] = "${targetId}", "suffix-${decor}", "string", "{Fn::envVal(regionCode)}"
	rows[0]["value"] = "[userid]:[appid]:${zone}"
	rows[1]["value"] = "${fleet[1][ip]}"
	w, _ := json.Marshal(steps)
	var decoded []contract.Document
	if err := json.Unmarshal(w, &decoded); err != nil {
		t.Fatal(err)
	}
	params, _ := contract.DeriveParameters(decoded)
	declared := map[string]string{}
	for _, p := range params {
		declared[p.String("name")] = p.String("type")
	}
	if len(declared) != 2 || declared["zone"] != "string" || declared["fleet"] != "hosts" {
		t.Fatalf("unexpected declared variables: %v", declared)
	}
	model := f.model("runtime inputs", steps)
	inputs := []contract.Document{{"key": "zone", "type": "string", "value": "{Fn::envVal(regionCode)}"}, {"key": "targetId", "type": "string", "value": "param-a"}, {"key": "decor", "type": "string", "value": "legacy-name"}, {"key": "fleet", "type": "hosts", "value": []contract.Document{{"hostName": "first", "ip": "192.0.2.12"}, {"hostName": "second", "ip": "192.0.2.22"}}}}
	run := func() string {
		return f.post(contract.DeployPrefix+"/deployApp", "owner", contract.Document{"amId": model, "regions": "default", "timeOut": "600", "jobName": "resolve inputs", "inputParams": inputs}, "200").String("jobId")
	}
	id := run()
	waitForUpdateConfigGraph(t, f, id)
	if a, _ := readModelConfigValue(t, f.s.DB, "param-a"); a != "[userid]:[appid]:west" || f.state(id) != "success" {
		t.Fatal("nested literal or dictionary expansion changed", a, f.state(id))
	}
	if b, _ := readModelConfigValue(t, f.s.DB, "param-b"); b != "192.0.2.22" {
		t.Fatal("host projection did not choose the second address", b)
	}
	f.s.AuthorizeDeploymentDictionary = func(context.Context, *sql.Tx, string) (bool, error) { return false, nil }
	id = run()
	waitForUpdateConfigGraph(t, f, id)
	if f.state(id) != "fail" || f.state(f.task(id, "after values")) == "success" {
		t.Fatal("revoked dictionary read released successor")
	}
}

func TestModelUpdateConfigContentionExpiryAndRollbackPostgres(t *testing.T) {
	for _, condition := range []string{"contended", "expired", "disable actor", "receipt write failed"} {
		t.Run(condition, func(t *testing.T) {
			f := newUpdateConfigGraphFixture(t)
			model := f.model("config transaction", modelUpdateGraphSteps("param-a", "param-b"))
			id := submitModelUpdateGraph(f, model, "atomic update", "200")
			task := f.task(id, "apply values")
			switch condition {
			case "disable actor":
				if err := group.New(f.s).AdvanceLocalControl(t.Context(), "owner", id, catalogFixtureActor, false, time.Now()); err != nil {
					t.Fatal(err)
				}
				if f.state(task) != "fail" || f.state(id) != "fail" {
					t.Fatal("revoked account did not close originally admitted configuration write")
				}
			case "receipt write failed":
				if _, err := f.s.DB.Exec(`CREATE FUNCTION abort_update_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture lost receipt'; END $$;
CREATE TRIGGER abort_config_receipt BEFORE UPDATE ON deploy_runtime_works FOR EACH ROW EXECUTE FUNCTION abort_update_receipt();`); err != nil {
					t.Fatal(err)
				}
				if err := f.tick(); err != nil {
					t.Fatalf("per-job reconcile failure must be isolated instead of failing the environment poll: %v", err)
				}
				var lastErr string
				var errCount int
				if err := f.s.DB.QueryRow(`SELECT coalesce((payload->>'reconcileErrorCount')::int,0), coalesce(payload->>'reconcileLastError','') FROM deploy_stacks WHERE family=$1 AND id=$2`, contract.ModelJobFamily, id).Scan(&errCount, &lastErr); err != nil {
					t.Fatal(err)
				}
				if errCount != 1 || !strings.Contains(lastErr, "fixture lost receipt") || !strings.Contains(lastErr, id) {
					t.Fatalf("expected isolated job error recorded with job id, got count=%d err=%q", errCount, lastErr)
				}
				if value, _ := readModelConfigValue(t, f.s.DB, "param-a"); value != "old" {
					t.Fatal("config escaped rolled back receipt transaction")
				}
				if _, err := f.s.DB.Exec("DROP TRIGGER abort_config_receipt ON deploy_runtime_works"); err != nil {
					t.Fatal(err)
				}
				if _, err := f.s.DB.Exec(`UPDATE deploy_stacks SET payload=payload-'reconcileNextRetryAt'-'controlCheckedAt' WHERE family=$1 AND id=$2`, contract.ModelJobFamily, id); err != nil {
					t.Fatal(err)
				}
				if err := f.tick(); err != nil || f.state(id) != "success" {
					t.Fatal("recovered write did not release successor", err)
				}
				return
			default:
				locked, err := f.s.DB.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer locked.Rollback()
				ok, err := configcenter.TryLockDeploymentConfigs(t.Context(), locked)
				if err != nil || !ok {
					t.Fatal("test could not reserve the config table", err)
				}
				if err = f.tick(); err != nil {
					t.Fatal(err)
				}
				if f.state(task) != "running" || f.state(f.task(id, "after values")) != "create" {
					t.Fatal("busy writer did not preserve the waiting graph")
				}
				tx, err := f.s.DB.Begin()
				if err != nil {
					t.Fatal(err)
				}
				work, found, err := runconfig.New(f.s).ReadRuntimeWork(t.Context(), tx, id, "owner")
				tx.Rollback()
				if err != nil || !found || work.UpdateConfigSteps[task].Deadline.IsZero() {
					t.Fatal("wait did not record its original deadline", err)
				}
				if err = locked.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
					t.Fatal(err)
				}
				if condition == "contended" {
					if err = f.tick(); err != nil || f.state(id) != "success" {
						t.Fatal("waiting work was not resumed", err)
					}
					return
				}
				if err = group.New(f.s).AdvanceLocalControl(t.Context(), "owner", id, catalogFixtureActor, true, work.UpdateConfigSteps[task].Deadline.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				if f.state(task) != "timeout" || f.state(id) != "fail" {
					t.Fatal("expired write ran", f.state(task), f.state(id))
				}
			}
			for _, pid := range []string{"param-a", "param-b"} {
				if v, _ := readModelConfigValue(t, f.s.DB, pid); v != "old" {
					t.Fatal("terminal branch modified a configuration", condition, pid)
				}
			}
			if f.state(f.task(id, "after values")) == "success" {
				t.Fatal("terminal branch advanced")
			}
		})
	}
}

func TestModelUpdateConfigLaterDeploymentReadsCommittedLabelPostgres(t *testing.T) {
	f := newUpdateConfigGraphFixture(t)
	steps := modelUpdateGraphSteps("param-a", "param-b")
	entries := steps[0]["configs"].([]contract.Document)
	entries[0]["value"] = "updated-region"
	entries[1]["value"] = "${region}"
	model := f.post(contract.Prefix+"/save", "owner", contract.Document{"amName": "use selected label", "amVersion": "1", "amType": "app", "share": "N", "defaultFlageId": "label-a", "steps": steps}, "200").String("data")
	submit := func(name string) string {
		return f.post(contract.DeployPrefix+"/deployApp", "owner", contract.Document{"amId": model, "regions": "label-a", "timeOut": "120", "jobName": name}, "200").String("jobId")
	}
	first := submit("first")
	waitForUpdateConfigGraph(t, f, first)
	a, _ := readModelConfigValue(t, f.s.DB, "param-a")
	b, _ := readModelConfigValue(t, f.s.DB, "param-b")
	if a != "updated-region" || b != "old" || f.state(first) != "success" {
		t.Fatal("a batch did not use its submitted label snapshot", a, b)
	}
	second := submit("second")
	waitForUpdateConfigGraph(t, f, second)
	b, _ = readModelConfigValue(t, f.s.DB, "param-b")
	if b != "updated-region" || f.state(second) != "success" {
		t.Fatal("later deployment did not read the previous committed label", b)
	}
}
