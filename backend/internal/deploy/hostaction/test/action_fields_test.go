package hostaction_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/testkit"
)

func (f *fixture) storedTemplate(id string, steps ...doc) string {
	f.t.Helper()
	v := doc{"name": id, "version": "1.0", "steps": steps}
	raw, _ := json.Marshal(v)
	if err := testkit.SeedTemplate(f.t.Context(), f.db, f.server.LegacyAppID(), id, raw); err != nil {
		f.t.Fatal(err)
	}
	return "templates/" + id
}

func expectField(t *testing.T, r map[string]any, field string) {
	t.Helper()
	b, _ := json.Marshal(r)
	if !strings.Contains(string(b), `"field":"`+field+`"`) {
		t.Fatal("missing field", field)
	}
}

func TestW03ActionFieldsPostgres(t *testing.T) {
	f := setup(t, true)
	for _, cfg := range []doc{
		{"hosts": []string{"node-a"}, "executeUser": "runner", "groupName": "appops"},
		{"hostInfos": []string{"node-a"}, "execUser": "runner", "groupName": "appops"},
		{"hosts": []string{"node-a"}, "execUser": "runner", "groupName": "appops", "script": private},
	} {
		st := doc{"type": "delGroup", "name": "操作", "config": cfg}
		f.api("bad-action", "POST", "templates", doc{"name": "fields", "steps": []doc{st}}, 422)
	}
	flat := doc{"stepType": "delGroup", "stepName": "bad", "hosts": []string{"node-a"}, "execUser": "runner", "groupName": "appops"}
	f.api("flat-import", "POST", "templates/import", doc{"formatVersion": 2, "template": doc{"name": "fields", "steps": []doc{flat}}}, 422)
	f.count("SELECT count(*) FROM deploy_templates", 0)
}

func TestW03MixedTypesPostgres(t *testing.T) {
	f := setup(t, true)
	start := doc{"name": "启动", "type": "startStep", "key": "start"}
	for _, test := range []struct{ id, kind string }{{"blank", ""}, {"removed", "common"}, {"unknown", "unknown-value"}, {"internal", "serviceCheck"}, {"aggregate", "fileOps"}, {"unimplemented", "installMinion"}} {
		off := doc{"key": "bad", "name": "无效类型", "type": test.kind, "disable": true}
		path := f.storedTemplate(test.id, start, off)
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
	off := doc{"type": "copyFile", "name": "未启用", "key": "off", "disable": true}
	last := doc{"type": "sleepStep", "name": "结束", "key": "last", "config": doc{"seconds": 0}, "dependsOn": []string{"off"}}
	f.storedTemplate("skip", start, off, last)
	ok := f.api("skip", "POST", "stacks", doc{"templateId": "skip"}, 202)
	steps := ok["run"].(map[string]any)["steps"].([]any)
	if len(steps) != 2 || steps[1].(map[string]any)["dependsOn"].([]any)[0] != "start" {
		t.Fatal("disabled supported dependency lost")
	}
}

func TestW03LockPostgres(t *testing.T) {
	f := setup(t, true)
	path := f.storedTemplate("race", doc{"type": "startStep", "key": "bound", "name": "启动"})
	v := f.api("", "GET", path, nil, 200)
	edit := doc{"baseVersion": "1.0", "version": "2.0", "baseRevision": "stale", "expectedRevision": v["revision"]}
	f.api("stale-base", "POST", path+"/versions", edit, 409)
	edit["baseRevision"] = v["revision"]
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
		if _, err := tx.Exec(`UPDATE deploy_template_versions SET steps=jsonb_set(steps,'{0,key}','"changed"'),revision=DEFAULT WHERE template_id='race' AND is_current`); err != nil {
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
		rows = append(rows, doc{"name": "操作", "type": a["type"], "key": "action-" + a["type"].(string), "config": doc{"script": private, "password": secret}, "disable": true})
	}
	rows = append(rows, doc{"type": "startStep", "key": "start", "name": "start"})
	path := f.storedTemplate("invalid", rows...)
	projection := f.api("", "GET", path, nil, 200)
	f.api("export", "GET", path+"/export", nil, 200)
	for i, row := range projection["steps"].([]any) {
		st := row.(map[string]any)
		if i < len(rows)-1 && (st["config"] != nil || st["type"] != rows[i]["type"] || st["key"] != rows[i]["key"]) {
			t.Fatal("wrong projection", i)
		}
	}
	f.api("", "POST", "stacks", doc{"templateId": "invalid"}, 422)
	group := f.api("", "POST", "run-groups", doc{"name": "g", "members": []doc{{"templateId": "invalid", "templateVersion": "1.0"}}}, 201)
	expectField(t, f.api("", "POST", "run-groups/"+group["id"].(string)+"/execute", doc{}, 422), "members[0].steps[0].type")
	f.count("SELECT count(*) FROM exec_runs", 0)
	f.count("SELECT count(*) FROM ops_basic_targets", 0)
}
