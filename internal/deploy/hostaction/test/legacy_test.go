package hostaction_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy/contract"
)

func (f *fixture) oldTemplate(id string, product bool, steps ...doc) string {
	f.t.Helper()
	v := doc{"appId": "main", "amName": id, "amVersion": "1.0", "steps": steps}
	if product {
		v["sourceVersionId"] = "product-A"
		v["readOnly"] = true
	}
	raw, _ := json.Marshal(v)
	f.sql("INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2)", id, string(raw))
	return "templates/" + id
}

func oldUser(key string) doc {
	return doc{"stepType": "delUser", "stepName": "旧操作", "key": key, "script": private, "scriptParams": []doc{{"key": "arg", "value": secret}}, "exportParams": []string{"out"}, "userName": "appuser", "execUser": "runner", "hosts": []string{"node-a"}}
}

func expectField(t *testing.T, r map[string]any, field string) {
	t.Helper()
	b, _ := json.Marshal(r)
	if !strings.Contains(string(b), `"field":"`+field+`"`) {
		t.Fatal("missing field", field)
	}
}

func TestW03CustomRemovalPostgres(t *testing.T) {
	f := setup(t, true)
	path := f.oldTemplate("legacy-one", false, oldUser("old-user"), doc{"key": "wait", "stepName": "等待", "stepType": "sleepStep", "sleepSecond": 0})
	original := f.api("original", "GET", path+"/versions/1.0", nil, 200)
	steps := original["steps"].([]any)
	st := steps[0].(map[string]any)
	if st["type"] != "delUser" || st["key"] != "old-user" || st["legacyCustom"] != true || st["config"] != nil || len(st) != 6 {
		t.Fatal("unexpected legacy projection")
	}
	f.api("export", "GET", path+"/export", nil, 200)
	f.api("save-as", "POST", path+"/save-as", doc{"name": "copy"}, 422)
	f.api("import", "POST", "templates/import", doc{"template": original}, 422)
	expectField(t, f.api("denied", "POST", "stacks", doc{"templateId": "legacy-one", "templateVersion": "1.0"}, 422), "steps[0].type")
	f.api("unchanged", "POST", path+"/versions", doc{"baseVersion": "1.0", "version": "2.0", "expectedRevision": original["revision"], "steps": steps}, 422)
	native := doc{"key": "old-user", "name": "旧操作", "type": "delUser", "disable": true, "config": doc{"hosts": []string{"node-a"}, "execUser": "runner", "userName": "appuser"}}
	refuse := doc{"steps": []any{steps[1], native}, "expectedRevision": original["revision"], "baseVersion": "1.0", "baseRevision": original["revision"]}
	expectField(t, f.api("stripped", "PUT", path, refuse, 422), "steps[0].type")
	refuse["removedLegacyStepKeys"] = []string{"old-user"}
	for _, key := range []string{"old-user", "", "step-2", "step-1"} {
		native["key"] = key
		f.api("", "PUT", path, refuse, 422)
	}
	native["key"] = "fresh"
	for _, keys := range [][]string{{}, {"other"}, {"old-user", "old-user"}, {"old-user", "wait"}} {
		refuse["removedLegacyStepKeys"] = keys
		f.api("", "PUT", path, refuse, 422)
	}
	f.count("SELECT count(*) FROM exec_runs", 0)
	f.count("SELECT count(*) FROM ops_jobs", 0)
	if f.api("", "GET", path, nil, 200)["revision"] != original["revision"] {
		t.Fatal("failed edits changed source")
	}
	remove := doc{"baseVersion": "1.0", "expectedRevision": original["revision"], "baseRevision": "stale", "removedLegacyStepKeys": []string{"old-user"}, "steps": []any{steps[1]}, "version": "2.0"}
	f.api("conflict", "POST", path+"/versions", remove, 409)
	remove["baseRevision"] = original["revision"]
	branch := f.api("removed", "POST", path+"/versions", remove, 201)
	if len(branch["steps"].([]any)) != 1 || branch["version"] != "2.0" {
		t.Fatal("explicit deletion failed")
	}
	if f.api("archived", "GET", path+"/versions/1.0", nil, 200)["revision"] != original["revision"] {
		t.Fatal("original lost")
	}
	remove["version"] = "3.0"
	remove["steps"] = []any{doc{"key": "replacement", "name": "重新创建", "type": "startStep"}, steps[1]}
	f.api("", "POST", path+"/versions", remove, 409)
	remove["expectedRevision"] = branch["revision"]
	f.api("replaced", "POST", path+"/versions", remove, 201)
	f.count(`SELECT count(*) FROM deploy_template_versions p CROSS JOIN jsonb_array_elements(p.payload->'versions') v WHERE p.id='legacy-one' AND v->>'amVersion'='1.0' AND v->'steps'->0 ? 'script'`, 1)
	t.Log("evidence custom masked, no implicit save-as/import, marker removal, reorder, disable and key synthesis blocked, explicit branch deletion and replacement retain original")
}

func TestW03MixedTypesPostgres(t *testing.T) {
	f := setup(t, true)
	start := doc{"stepName": "启动", "stepType": "startStep", "key": "start"}
	for _, test := range []struct{ id, kind string }{{"blank", ""}, {"removed", "common"}, {"unknown", "unknown-value"}, {"internal", "serviceCheck"}, {"aggregate", "fileOps"}, {"unimplemented", "installMinion"}} {
		off := doc{"key": "old", "stepName": "旧步骤", "stepType": test.kind, "disable": true}
		path := f.oldTemplate(test.id, false, start, off)
		read := f.api("", "GET", path, nil, 200)
		f.api("", "POST", path+"/versions", doc{"version": "2.0", "steps": read["steps"]}, 422)
		body := doc{"templateId": test.id, "templateVersion": "1.0"}
		expectField(t, f.api(test.id+"-stack", "POST", "stacks", body, 422), "steps[1].type")
		group := f.api("", "POST", "run-groups", doc{"name": test.id, "members": []doc{body}}, 201)
		expectField(t, f.api(test.id+"-group", "POST", "run-groups/"+group["id"].(string)+"/execute", doc{}, 422), "members[0].steps[1].type")
	}
	f.count("SELECT count(*) FROM exec_runs", 0)
	f.count("SELECT count(*) FROM ops_jobs", 0)
	f.api("converted", "POST", "templates/removed/versions", doc{"version": "2.0", "baseVersion": "1.0", "steps": []doc{start}}, 201)
	off := doc{"stepType": "copyFile", "stepName": "未启用", "key": "off", "disable": true}
	last := doc{"stepType": "sleepStep", "stepName": "结束", "key": "last", "sleepSecond": 0, "dependsOn": []string{"off"}}
	f.oldTemplate("skip", false, start, off, last)
	ok := f.api("skip", "POST", "stacks", doc{"templateId": "skip"}, 202)
	steps := ok["run"].(map[string]any)["steps"].([]any)
	if len(steps) != 2 || steps[1].(map[string]any)["dependsOn"].([]any)[0] != "start" {
		t.Fatal("disabled supported dependency lost")
	}
	t.Log("evidence six invalid disabled types each fail stack and group, no runs; explicit common conversion and valid disabled dependency retained")
}

func TestW03IdentityPostgres(t *testing.T) {
	f := setup(t, true)
	for _, id := range []string{"missing", "duplicate", "product", "two"} {
		key := "old-user"
		if id == "missing" {
			key = ""
		}
		old := oldUser(key)
		rows := []doc{old}
		if id == "duplicate" {
			rows = append(rows, oldUser(key))
		}
		if id == "two" {
			rows = append(rows, oldUser("another"))
		}
		path := f.oldTemplate(id, id == "product", rows...)
		v := f.api(id+"-read", "GET", path, nil, 200)
		edit := doc{"steps": []any{}, "removedLegacyStepKeys": []string{"old-user"}, "baseVersion": "1.0", "baseRevision": v["revision"], "expectedRevision": v["revision"]}
		want := 422
		if id == "product" {
			want = 409
		}
		f.api(id+"-put", "PUT", path, edit, want)
		if id == "two" {
			edit["removedLegacyStepKeys"] = []string{"old-user", "another"}
			f.api("two-removed", "PUT", path, edit, 200)
		}
	}
	plain := doc{"stepName": "普通脚本", "stepType": "script", "script": "sample", "scriptParams": []doc{}}
	alias := doc{"stepName": "旧别名", "stepType": "copyFile", "hostInfos": "node-a", "executeUser": "runner", "fileParams": []doc{{"sourcePath": "/srv/a", "targetPath": "/srv/b"}}}
	onlyParams := oldUser("args")
	delete(onlyParams, "script")
	delete(onlyParams, "exportParams")
	onlyExport := oldUser("output")
	delete(onlyExport, "script")
	delete(onlyExport, "scriptParams")
	path := f.oldTemplate("kinds", false, plain, alias, onlyParams, onlyExport)
	for i, v := range f.api("contrast", "GET", path, nil, 200)["steps"].([]any) {
		st := v.(map[string]any)
		if (st["legacyCustom"] == true) != (i >= 2) || (st["config"] == nil) != (i >= 2) {
			t.Fatal("custom classification", i)
		}
	}
	t.Log("evidence keyless, duplicate and partial removal rejected; product immutable, ordinary script and aliases unchanged, parameters and exports protected")
}

func TestW03LockPostgres(t *testing.T) {
	f := setup(t, true)
	path := f.oldTemplate("race", false, oldUser("bound"))
	v := f.api("", "GET", path, nil, 200)
	edit := doc{"steps": []any{}, "removedLegacyStepKeys": []string{"bound"}, "baseVersion": "1.0", "version": "2.0", "baseRevision": v["revision"], "expectedRevision": v["revision"]}
	tx, err := (contract.Service{DB: f.db}).LockWrites(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var pid int
	if err := tx.QueryRow("SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(edit)
	r := httptest.NewRequest("POST", "https://test.invalid"+base+path+"/versions", bytes.NewReader(raw))
	r.AddCookie(f.cookie)
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); f.h.ServeHTTP(recorder, r) }()
	var waiting bool
	until := time.Now().Add(4 * time.Second)
	for !waiting && time.Now().Before(until) {
		if err := f.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))", pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if !waiting {
			time.Sleep(time.Millisecond * 10)
		}
	}
	if waiting {
		if _, err := tx.Exec(`UPDATE deploy_templates SET payload=jsonb_set(payload,'{steps,0,key}','"changed"') WHERE id='race' AND family='dp_appmodel_t'`); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	<-done
	if !waiting || recorder.Code != 409 {
		t.Fatal("source identity not checked under lock", waiting, recorder.Code)
	}
	clean(t, recorder.Body.Bytes())
	f.api("", "GET", path+"/versions/2.0", nil, 404)
	f.count("SELECT count(*) FROM exec_runs", 0)
	t.Log("evidence concurrent source key change after preflight and before model lock returned 409, no new version")
}

func TestW03CatalogPostgres(t *testing.T) {
	f := setup(t, true)
	var rows []doc
	for _, a := range actions() {
		rows = append(rows, doc{"stepName": "旧操作", "stepType": a["type"], "key": "old-" + a["type"].(string), "script": private, "password": secret, "disable": true})
	}
	rows = append(rows, doc{"stepType": "startStep", "key": "start", "stepName": "start"})
	path := f.oldTemplate("all-custom", false, rows...)
	projection := f.api("", "GET", path, nil, 200)
	for i, row := range projection["steps"].([]any) {
		st := row.(map[string]any)
		if i < 10 && (st["legacyCustom"] != true || st["config"] != nil || st["type"] != rows[i]["stepType"] || st["key"] != rows[i]["key"]) {
			t.Fatal("wrong projection", i)
		}
	}
	f.api("", "POST", "stacks", doc{"templateId": "all-custom"}, 422)
	group := f.api("", "POST", "run-groups", doc{"name": "g", "members": []doc{{"templateId": "all-custom", "templateVersion": "1.0"}}}, 201)
	expectField(t, f.api("", "POST", "run-groups/"+group["id"].(string)+"/execute", doc{}, 422), "members[0].steps[0].type")
	f.count("SELECT count(*) FROM exec_runs", 0)
	f.count("SELECT count(*) FROM ops_basic_targets", 0)
	// The legacy component fallback must not expose a hidden operation as raw source.
	raw, _ := json.Marshal(doc{"name": "legacy-component", "appId": "main", "steps": []doc{{"stepType": "copyFile", "script": private}}})
	f.sql("INSERT INTO deploy_templates(family,id,payload) VALUES('dp_component_t','legacy-component',$1)", string(raw))
	comp := f.api("", "GET", "components/legacy-component", nil, 200)
	if comp["readOnly"] != true || comp["insertable"] != false || comp["legacySource"].(map[string]any)["redacted"] != true {
		t.Fatal("legacy component source")
	}
	t.Log("evidence all ten stored custom actions read only even when disabled, no run or transport target")
}
