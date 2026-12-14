package api_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type stepMap = map[string]any

func badStep(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, want ...string) {
	t.Helper()
	status, reply := readFieldErrors(t, h.DoRaw(method, path, body, nil))
	if status != 422 || reply.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("%s %s returned %d, want 422 with indexed fields", method, path, status)
	}
	var got []string
	for _, x := range reply.Error.Details.Fields {
		got = append(got, x.Field)
		if strings.Contains(x.Message, "private-fixture") {
			t.Fatal("input echoed in error")
		}
	}
	for _, f := range want {
		if !hasFieldError(reply.Error.Details.Fields, f) {
			t.Fatalf("%s expected %s, got %v", path, f, got)
		}
	}
}

func TestD27StepLibraryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var lib struct {
		Items []struct {
			Type        string
			Available   bool
			InputFields []struct {
				Key, Type, Choice string
				Required          bool
				UnavailableReason string
				RequiredFor       []string
			}
		}
	}
	h.API("GET", "/api/v1/environments/"+h.EnvID+"/deploy/step-types", nil, 200, &lib)
	expected := map[string]string{
		"script":   "scriptId scriptContent scriptType scriptDigest scriptName execUser hosts params",
		"sendFile": "filePath kittingFile targetPath execUser hosts user group mode",
		"sqlTool":  "connectionRef sqlContent sqlFile kittingFile sqlVersion forceExecute replace lockTimeoutSeconds statementTimeoutSeconds",
	}
	remaining := map[string]string{
		"startStep":       "",
		"sleepStep":       "seconds millis",
		"containerDeploy": "serviceName manifestRevisionId namespace replicas spec registryHost rolloutTimeoutSeconds",
	}
	for _, d := range lib.Items {
		want, known := expected[d.Type]
		if !known {
			remWant, ok := remaining[d.Type]
			if !ok || d.InputFields == nil {
				t.Fatalf("unexpected or undeclared step type exposed: %+v", d)
			}
			var names []string
			for _, f := range d.InputFields {
				if f.Type == "" {
					t.Fatal("missing data type")
				}
				names = append(names, f.Key)
			}
			if strings.Join(names, " ") != remWant {
				t.Fatalf("invalid remaining contract %s fields=%v want=%q", d.Type, names, remWant)
			}
			delete(remaining, d.Type)
			continue
		}
		var names, choices, required []string
		for _, f := range d.InputFields {
			if f.Type == "" {
				t.Fatal("missing data type")
			}
			if d.Type == "sendFile" && f.Key == "kittingFile" && f.UnavailableReason == "" {
				t.Fatal("missing kit boundary")
			}
			if f.Key == "sqlVersion" && !slices.Equal(f.RequiredFor, []string{"sqlFile", "kittingFile"}) {
				t.Fatal("missing file version requirement")
			}
			names = append(names, f.Key)
			if f.Choice == "source" {
				choices = append(choices, f.Key)
			}
			if f.Required {
				required = append(required, f.Key)
			}
			if f.Key == "forceExecute" && f.Type != "boolean" || f.Key == "replace" && f.Type != "replacements" {
				t.Fatal("wrong SQL field type")
			}
		}
		t.Logf("%s %s, required=%v, source=%v", d.Type, want, required, choices)
		if d.Available || strings.Join(names, " ") != want || len(choices) < 2 || len(required) == 0 {
			t.Fatalf("invalid contract %s fields=%v required=%v choices=%v", d.Type, names, required, choices)
		}
		delete(expected, d.Type)
	}
	if len(expected) > 0 || len(remaining) > 0 {
		t.Fatal("missing step types", expected, remaining)
	}
	t.Log("three exact field lists available with U02 prerequisites still enforced, unsupported types absent")
}

func TestD27StepWriteGatesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	db := h.EnvDB()
	var saved deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "origin", "steps": []stepMap{{"type": "startStep", "name": "start"}}}, 201, &saved)
	broken := stepMap{"name": "bad", "steps": []stepMap{
		{"type": "script", "name": "script", "config": stepMap{"scriptContent": "echo sample", "scriptType": "unknown", "hosts": "${absent}", "execUser": "bad user"}},
		{"type": "sendFile", "name": "file", "config": stepMap{"targetPath": "/tmp/../bad", "hosts": []string{"node-1"}, "execUser": "svc"}},
		{"type": "sqlTool", "name": "database", "config": stepMap{"connectionRef": "missing", "sqlFile": "a.sql", "replace": []stepMap{{"key": "x", "value": "v"}, {"key": "x", "value": ""}}}},
		{"type": "sendAPI", "name": "unused"}, {"type": "updateConfig", "name": "unused"},
	}}
	b, _ := json.Marshal(broken)
	original := store.UID()
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, original, b)
	snapshot := func() string {
		var digest string
		if err := db.QueryRow(`SELECT md5(string_agg(id || payload::text,',' ORDER BY id)) FROM deploy_templates`).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		return digest
	}
	before := snapshot()
	for _, tc := range []struct {
		method, url string
		body        any
	}{
		{"POST", "/templates", broken}, {"PUT", "/templates/" + saved.ID, broken}, {"POST", "/templates/import", stepMap{"template": broken}},
		{"POST", "/templates/" + original + "/save-as", stepMap{"name": "copy"}}, {"POST", "/components", broken},
	} {
		badStep(t, h, tc.method, base+tc.url, tc.body, "steps[0].config.scriptType", "steps[0].config.execUser", "steps[1].config.targetPath", "steps[1].config.filePath", "steps[2].config.sqlVersion", "steps[2].config.replace[1].key", "steps[2].config.connectionRef", "steps[3].type", "steps[4].type")
		if snapshot() != before {
			t.Fatal("rejected write changed a row", tc.url)
		}
	}
	for _, tc := range []struct {
		typ   string
		cfg   stepMap
		field string
	}{
		{"script", stepMap{"scriptId": "gone", "scriptContent": "text"}, "scriptId"},
		{"script", stepMap{"scriptContent": "echo node", "hosts": "${noSuchHost}"}, "hosts"},
		{"script", stepMap{"scriptContent": "echo node", "scriptDigest": strings.Repeat("f", 64)}, "scriptDigest"},
		{"script", stepMap{"scriptContent": "hello", "scriptParams": []stepMap{{"key": "ARG", "value": "a"}, {"key": "ARG", "value": "b"}}}, "scriptParams[1].key"},
		{"sendFile", stepMap{"filePath": "file", "kittingFile": "kit", "targetPath": "/tmp/x"}, "filePath"},
		{"sendFile", stepMap{"content": "private-fixture", "targetPath": "/tmp/x"}, "content"},
		{"sendFile", stepMap{"filePath": "file", "targetPath": "relative"}, "targetPath"},
		{"sendFile", stepMap{"filePath": "file", "targetPath": "/"}, "targetPath"},
		{"sendFile", stepMap{"kittingFile": "../file", "targetPath": "/tmp/x"}, "kittingFile"},
		{"sendFile", stepMap{"filePath": "file", "targetPath": "/tmp/x", "mode": 777}, "mode"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "forceExecute": "false"}, "forceExecute"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "forceExecute": true}, "forceExecute"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "lockTimeoutSeconds": -1}, "lockTimeoutSeconds"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "username": "private-fixture"}, "connectionRef"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "replace": []stepMap{{"key": "x", "value": false}}}, "replace[0].value"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "sqlFile": "f"}, "sqlContent"},
	} {
		badStep(t, h, "POST", base+"/templates", stepMap{"name": "invalid", "steps": []stepMap{{"type": tc.typ, "name": tc.typ, "config": tc.cfg}}}, "steps[0].config."+tc.field)
	}
	for _, tc := range []struct {
		row stepMap
		key string
	}{
		{stepMap{"type": "script", "config": true}, "config"},
		{stepMap{"type": "script", "config": stepMap{"script": "a", "scriptContent": "b"}}, "config.script"},
		{stepMap{"stepType": "script", "stepName": "bad", "hostInfos": "${absent}"}, "hostInfos"},
		{stepMap{"stepType": "sendFile", "targetPath": "bad"}, "targetPath"},
		{stepMap{"stepType": "sqlTool", "stepName": "invalid", "password": "private-fixture"}, "connectionRef"},
		{stepMap{"stepType": "script", "type": "sleepStep"}, "type"},
		{stepMap{"type": "startStep", "disable": "false"}, "disable"},
		{stepMap{"type": "startStep", "disabled": true}, "disabled"},
		{stepMap{"type": "startStep", "dependsOn": []string{"missing"}}, "dependsOn[0]"},
		{stepMap{"type": "startStep", "policy": stepMap{"timeoutSeconds": "0"}}, "policy.timeoutSeconds"},
		{stepMap{"type": "startStep", "policy": stepMap{"onFailure": "unknown"}}, "policy.onFailure"},
		{stepMap{"type": "sqlTool", "password": "private-fixture", "config": stepMap{"connectionRef": "n", "sqlContent": "SELECT 1"}}, "password"},
	} {
		badStep(t, h, "POST", base+"/templates", stepMap{"name": "invalid", "steps": []stepMap{tc.row}}, "steps[0]."+tc.key)
	}
	if snapshot() != before {
		t.Fatal("invalid fields were persisted")
	}
	t.Log("five write paths, aggregate error fields, invalid source/type/alias/policy and nested keys all 422, template and component rows unchanged")
}

func TestD27LegacyTemplateAndExecutionInputsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	registerSaltMaster(t, db)
	registerAvailabilityDatabase(t, h, h.EnvID)
	env := "/api/v1/environments/" + h.EnvID
	base := env + "/deploy"
	const source = "echo sample"
	const contents = "local fixture only"
	h.API("POST", env+"/ops/scripts", stepMap{"scriptName": "local", "type": "shell", "content": source, "executeUser": "service", "paramRules": map[string]string{"FLAVOR": "^[a-z]+$"}}, 201, nil)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := contract.SaveTemplateAttachment(t.Context(), tx, h.EnvID, "approved.txt", "approved.txt", []byte(contents), "sample"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	legacy := stepMap{"amName": "legacy", "amVersion": "3", "stepParams": []stepMap{
		{"name": "nodes", "type": "hosts"}, {"name": "feature", "type": "boolean", "value": false},
	}, "steps": []stepMap{
		{"stepName": "delay", "stepType": "startStep", "key": "before", "policy": stepMap{"startAfterSeconds": 600}},
		{"stepName": "ignore", "stepType": "script", "key": "off", "disable": true, "script": "old", "ext": stepMap{"enabled": false, "id": json.Number("9007199254740993")}},
		{"stepName": "publish settings", "stepType": "sendFile", "key": "file", "filePath": "approved.txt", "targetPath": "/config/[appid].txt", "execUser": "service", "hostInfos": "${nodes[1,0]}", "kittingFile": "metadata", "timeOut": "120", "user": "owner", "group": "ops", "mode": 416, "dependsOn": []string{"off"}},
		{"stepName": "run", "stepType": "script", "key": "script", "script": source, "scriptType": "sh", "execUser": "service", "hostInfos": "${nodes}", "scriptParams": []stepMap{{"key": "FLAVOR", "value": "blue"}}, "timeOut": "60", "policy": stepMap{"onFailure": "continue"}},
		{"stepName": "db", "stepType": "sqlTool", "key": "db", "hostInfos": `[{"hostName":"default","ip":"default"}]`, "connectionRef": "本地测试库", "sqlContent": "SELECT N", "replace": []stepMap{{"key": "N", "value": "1"}}, "forceExecute": false},
	}}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	id := store.UID()
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, id, b)
	var read deployapi.TemplateRecord
	h.API("GET", base+"/templates/"+id, nil, 200, &read)
	if len(read.Steps) != 5 || read.Steps[2].Type != "sendFile" || read.Steps[2].Policy.TimeoutSeconds != 120 || !read.Steps[1].Disable || read.Steps[3].Config["scriptContent"] != source {
		t.Fatal("legacy fields lost on read")
	}
	read.Name = "edit"
	h.API("PUT", base+"/templates/"+id, read, 200, nil)
	var copyTpl deployapi.TemplateRecord
	h.API("POST", base+"/templates/"+id+"/save-as", stepMap{"name": "copy"}, 201, &copyTpl)
	var exported struct {
		Template json.RawMessage `json:"template"`
	}
	h.API("GET", base+"/templates/"+copyTpl.ID+"/export", nil, 200, &exported)
	if !bytes.Contains(exported.Template, []byte("9007199254740993")) {
		t.Fatal("extension precision lost")
	}
	var imported deployapi.TemplateRecord
	h.API("POST", base+"/templates/import", exported, 201, &imported)
	if imported.Version != "3" || len(imported.Steps) != 5 || !imported.Steps[1].Disable || len(imported.Parameters) != 2 {
		t.Fatal("imported template changed")
	}
	var ok bool
	err = db.QueryRow(`SELECT
 payload->'steps'->2->>'stepType'='sendFile' AND NOT (payload->'steps'->2 ?| ARRAY['config','type'])
 AND payload->'steps'->2->>'filePath'='approved.txt' AND payload->'steps'->2->>'kittingFile'='metadata'
 AND payload->'steps'->2->>'hostInfos'='${nodes[1,0]}' AND payload->'steps'->2->>'timeOut'='120'
 AND payload->'steps'->3->'scriptParams'->0->>'key'='FLAVOR' AND payload->'steps'->3->>'script'=$2
 AND payload->'steps'->4 ? 'hostInfos' AND payload->'steps'->1->'ext'->'enabled'='false'::jsonb AND payload->'steps'->4->'forceExecute'='false'::jsonb
 FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, imported.ID, source).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("single flat shape or attributes lost: %v", err)
	}
	var group deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "pair", "members": []stepMap{{"templateId": imported.ID, "key": "m"}}}, 201, &group)
	params := stepMap{"nodes": []string{"one", "two"}}
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": imported.ID, "parameters": stepMap{"nodes": []string{"one"}}}, "steps[2].hostInfos")
	badStep(t, h, "POST", base+"/run-groups/"+group.ID+"/execute", stepMap{}, "members[0].steps[2].hostInfos")
	for _, prefix := range []string{"", "m:"} {
		var stack deployapi.StackRecord
		if prefix == "" {
			h.API("POST", base+"/stacks", stepMap{"templateId": imported.ID, "parameters": params}, 202, &stack)
		} else {
			h.API("POST", base+"/run-groups/"+group.ID+"/execute", stepMap{"parameters": params}, 202, &stack)
		}
		run, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
		if err != nil || len(run.Steps) != 4 || stack.Parameters["feature"] != "false" {
			t.Fatalf("bad execution step count=%d err=%v", len(run.Steps), err)
		}
		if !slices.Equal(run.Steps[1].DependsOn, []string{prefix + "before"}) || run.Steps[1].StepKey != prefix+"file" || run.Steps[2].Policy.OnFailure != "continue" {
			t.Fatal("dependency, disabled step or policy drift")
		}
		var file struct {
			Hosts                                []string
			Path, Content, ExecUser, User, Group string
			Mode, Timeout                        int
		}
		if json.Unmarshal(run.Steps[1].Input, &file) != nil || file.Path != "/config/"+h.EnvID+".txt" || file.Content != contents || file.ExecUser != "service" || file.User != "owner" || file.Group != "ops" || file.Mode != 416 || file.Timeout != 120 || !slices.Equal(file.Hosts, []string{"two", "one"}) {
			t.Fatal("file adapter input or host order changed")
		}
		var script struct {
			Hosts                                 []string
			ScriptType, ScriptDigest, ExecuteUser string
			Timeout                               int
			Params                                map[string]string
		}
		if json.Unmarshal(run.Steps[2].Input, &script) != nil || !slices.Equal(script.Hosts, []string{"one", "two"}) || script.ScriptType != "shell" || script.ScriptDigest != agentproto.ScriptContentDigest(source) || script.Params["FLAVOR"] != "blue" || script.ExecuteUser != "service" || script.Timeout != 60 {
			t.Fatal("script adapter input changed")
		}
		var sql struct {
			ConnectionRef, SQLContent string
			Replace                   []struct{ Key, Value string }
			ForceExecute              *bool
		}
		if json.Unmarshal(run.Steps[3].Input, &sql) != nil || sql.ConnectionRef != "本地测试库" || sql.SQLContent != "SELECT N" || len(sql.Replace) != 1 || sql.Replace[0].Value != "1" || sql.ForceExecute == nil || *sql.ForceExecute || bytes.Contains(run.Steps[3].Input, []byte("hostInfos")) {
			t.Fatal("SQL input changed")
		}
		if len(run.Steps[1].Targets) != 2 || run.Steps[1].Targets[0].TargetKey != "two" || run.Steps[1].Targets[1].TargetKey != "one" {
			t.Fatal("kernel target order mismatch")
		}
		h.API("POST", base+"/stacks/"+stack.ID+"/actions/cancel", nil, 200, nil)
	}
	t.Log("legacy GET -> PUT -> save-as -> export -> import, dual file attributes, exact extension ID and false retained; stack and run-group four enabled steps, hosts [two,one], script parameters, file bytes, timeout, users and SQL verified before dispatch")
}

// Exercise the actual application adapters against local queue tables. The
// synthetic node has no process polling for work and no outbound host calls.
func TestD27RegisteredScriptAndFileDispatchInputsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	base := env + "/deploy"
	db := h.EnvDB()
	writeFixture(t, h.DB, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES('local-d27',$1,'node-1','staging','192.0.2.44',$2,clock_timestamp())`, h.EnvID, store.TokenDigest(store.UID()))
	var reg struct{ ID, SHA256 string }
	h.API("POST", env+"/ops/scripts", stepMap{"scriptName": "d27-script", "type": "shell", "content": "echo sample", "executeUser": "service", "paramRules": map[string]string{"FLAVOR": "^[a-z]+$"}}, 201, &reg)
	if reg.ID == "" || reg.SHA256 == "" {
		t.Fatal("missing script registration")
	}
	var foreign struct{ ID string }
	h.API("POST", "/api/v1/environments/main/ops/scripts", stepMap{"scriptName": "d27-foreign", "type": "shell", "content": "echo other"}, 201, &foreign)
	build := func(typ string, cfg stepMap) stepMap {
		return stepMap{"name": "local-" + store.UID(), "steps": []stepMap{{"key": "step", "type": typ, "name": "dispatch", "config": cfg, "policy": stepMap{"timeoutSeconds": 37}}}}
	}
	script := stepMap{"scriptId": foreign.ID, "execUser": "service", "hosts": []string{"node-1"}, "params": map[string]string{"FLAVOR": "blue"}}
	badStep(t, h, "POST", base+"/templates", build("script", script), "steps[0].config.scriptId")
	script["scriptId"] = reg.ID
	script["execUser"] = "wrong"
	badStep(t, h, "POST", base+"/templates", build("script", script), "steps[0].config.execUser")
	script["execUser"] = "service"
	script["params"] = map[string]string{"DROPPED": "value"}
	badStep(t, h, "POST", base+"/templates", build("script", script), "steps[0].config.params")
	script["params"] = map[string]string{"FLAVOR": "blue"}
	create := func(typ string, cfg stepMap) deployapi.TemplateRecord {
		t.Helper()
		var tpl deployapi.TemplateRecord
		h.API("POST", base+"/templates", build(typ, cfg), 201, &tpl)
		return tpl
	}
	saved := create("script", script)
	if saved.Steps[0].Config["scriptDigest"] != reg.SHA256 || saved.Steps[0].Config["scriptContent"] != nil {
		t.Fatal("selected script must pin metadata only")
	}
	dispatch := func(id, kind string) (agentproto.OperationWork, string) {
		t.Helper()
		var stack deployapi.StackRecord
		h.API("POST", base+"/stacks", stepMap{"templateId": id}, 202, &stack)
		var raw, data []byte
		var work agentproto.OperationWork
		err := db.QueryRow(`SELECT b.parameters,b.payload FROM ops_basic_jobs b JOIN ops_jobs j ON j.job_oid=b.job
   JOIN ops_basic_targets t ON t.job=b.job WHERE j.four_name=$1 AND b.kind=$2 AND t.node_id='local-d27' AND t.status='queued'`, stack.ExecutionRunID, kind).Scan(&raw, &data)
		if err != nil || json.Unmarshal(raw, &work) != nil || work.Timeout != 37 {
			t.Fatalf("adapter %s queue status %s error=%v", kind, stack.Status, err)
		}
		h.API("POST", base+"/stacks/"+stack.ID+"/actions/cancel", nil, 200, nil)
		return work, string(data)
	}
	job, _ := dispatch(saved.ID, "runscript")
	if job.ScriptDigest != reg.SHA256 || job.ScriptType != "shell" || job.User != "service" || job.Parameters["FLAVOR"] != "blue" {
		t.Fatal("registered script adapter values changed")
	}
	writeFixture(t, db, `UPDATE ops_scripts SET sha256=repeat('c',64) WHERE id=$1`, reg.ID)
	before := deploymentState(t, db)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": saved.ID}, "steps[0].scriptDigest")
	if deploymentState(t, db) != before {
		t.Fatal("stale script started execution")
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = contract.SaveTemplateAttachment(t.Context(), tx, h.EnvID, "text-asset", "sample.txt", []byte("sample text"), "fixture"); err != nil {
		t.Fatal(err)
	}
	if err = contract.SaveTemplateAttachment(t.Context(), tx, "foreign", "foreign-asset", "other.txt", []byte("other"), "fixture"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	file := stepMap{"sourcePath": "text-asset", "targetPath": "/tmp/d27.txt", "execUser": "service", "user": "fileowner", "group": "filegroup", "mode": 416, "hosts": []string{"node-1"}}
	fileTpl := create("sendFile", file)
	job, payload := dispatch(fileTpl.ID, "sendfile")
	if job.Path != "/tmp/d27.txt" || payload != "sample text" || job.User != "fileowner" || job.Group != "filegroup" || job.Mode != 416 {
		t.Fatal("file adapter values changed")
	}
	file["sourcePath"] = "foreign-asset"
	foreignTpl := create("sendFile", file)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": foreignTpl.ID}, "steps[0].filePath")
	delete(file, "sourcePath")
	file["kittingFile"] = "db/fixture.sql"
	kit := create("sendFile", file)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": kit.ID}, "steps[0].kittingFile")
	t.Log("actual local queue readback: script ID -> registered digest, account and params; scoped text attachment -> payload, target, owner/group and mode; stale script, foreign source and missing kit context blocked")
}

func TestD27ComponentDisabledAndRoundTripPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	disabled := stepMap{"key": "off", "type": "script", "name": "disabled", "disable": true, "config": stepMap{"scriptContent": "echo sample", "note": "kept"}}
	var tpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "off", "steps": []stepMap{disabled}}, 201, &tpl)
	h.API("PUT", base+"/templates/"+tpl.ID, stepMap{"name": "rename"}, 200, nil)
	var read deployapi.TemplateRecord
	h.API("GET", base+"/templates/"+tpl.ID, nil, 200, &read)
	if len(read.Steps) != 1 || !read.Steps[0].Disable || read.Steps[0].Config["note"] != "kept" {
		t.Fatal("disabled fields lost")
	}
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": tpl.ID}, "steps")
	comp := stepMap{"name": "component", "code": "example-component", "disabled": true, "steps": []stepMap{disabled, {"type": "script", "name": "inline", "config": stepMap{"scriptContent": "echo sample", "execUser": "svc", "hosts": "${nodes}"}}}}
	h.API("POST", base+"/components", comp, 201, nil)
	var list struct{ Items []deployapi.ComponentRecord }
	h.API("GET", base+"/components", nil, 200, &list)
	if len(list.Items) != 1 || !list.Items[0].Disabled || len(list.Items[0].Steps) != 2 || !list.Items[0].Steps[0].Disable || list.Items[0].Steps[1].Config["hosts"] != "${nodes}" {
		t.Fatal("component lost fields")
	}
	badStep(t, h, "POST", base+"/templates", comp, "steps[1].config.hosts")
	t.Log("disabled step survives metadata edit and component read; no all-disabled run; component host placeholders revalidated in template")
}

func TestD27StoredMalformedAndLegacyConnectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy/templates"
	db := h.EnvDB()
	for i, tc := range []struct {
		raw   string
		field string
	}{
		{`{"name":"broken","steps":"bad"}`, "steps"},
		{`{"name":"broken","steps":[{"type":"script","name":"x","config":"lost"}]}`, "steps[0].config"},
		{`{"name":"broken","steps":[{"stepType":"sendFile","stepName":"x","disable":"false"}]}`, "steps[0].disable"},
		{`{"name":"broken","steps":[{"stepType":"sqlTool","stepName":"x","sqlContent":"SELECT 1","password":"private-fixture"}]}`, "steps[0].config.connectionRef"},
	} {
		id := store.UID()
		writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, id, tc.raw)
		badStep(t, h, "POST", base+"/"+id+"/save-as", stepMap{}, tc.field)
		var count int
		if err := db.QueryRow(`SELECT count(*) FROM deploy_templates WHERE family='dp_appmodel_t' AND payload->>'name' LIKE 'broken%'`).Scan(&count); err != nil || count != i+1 {
			t.Fatal("unexpected duplicate")
		}
		if i == 3 {
			for _, s := range []string{"", "/export"} {
				var raw json.RawMessage
				h.API("GET", base+"/"+id+s, nil, 200, &raw)
				if bytes.Contains(raw, []byte("private-fixture")) || bytes.Contains(raw, []byte("password")) {
					t.Fatal("stored credential leaked into template read")
				}
			}
		}
	}
	t.Log("malformed stored structure, config, disable and legacy credentials do not clone; flat secrets absent on GET and export")
}

// The graph, stack and every group member must use the same local key space,
// including for historical rows which never persisted a generated key.
func TestD27DefaultStepKeysPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	first := stepMap{"stepType": "startStep", "stepName": "hold", "policy": stepMap{"startAfterSeconds": 600}}
	skip := stepMap{"stepType": "startStep", "stepName": "skip", "disable": true, "dependsOn": []string{"step-1"}}
	last := stepMap{"stepType": "startStep", "stepName": "next", "key": "s1", "dependsOn": []string{"step-2"}}
	doc := stepMap{"amName": "default keys", "steps": []stepMap{first, skip, last}}
	var saved deployapi.TemplateRecord
	h.API("POST", base+"/templates/import", stepMap{"template": doc}, 201, &saved)
	var reopened deployapi.TemplateRecord
	h.API("GET", base+"/templates/"+saved.ID, nil, 200, &reopened)
	want := []string{"step-1", "step-2", "s1"}
	for _, tpl := range []deployapi.TemplateRecord{saved, reopened} {
		if len(tpl.Steps) != len(want) {
			t.Fatal("unexpected saved steps")
		}
		for i, k := range want {
			if tpl.Steps[i].Key != k {
				t.Fatalf("step %d saved as %q, want %q", i, tpl.Steps[i].Key, k)
			}
		}
	}
	historical := store.UID()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, historical, raw)
	for _, id := range []string{saved.ID, historical} {
		var graph struct {
			Nodes []struct{ ID string }
			Edges []struct{ From, To string }
		}
		h.API("GET", base+"/templates/"+id+"/graph", nil, 200, &graph)
		if len(graph.Nodes) != 3 || len(graph.Edges) != 2 {
			t.Fatal("missing graph nodes or edges")
		}
		for i, k := range want {
			if graph.Nodes[i].ID != k || i > 0 && (graph.Edges[i-1].From != want[i-1] || graph.Edges[i-1].To != k) {
				t.Fatalf("graph mismatch at %d", i)
			}
		}
	}
	var group deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "scoped keys", "members": []stepMap{
		{"key": "a", "templateId": saved.ID}, {"key": "b", "templateId": historical, "dependsOn": []string{"a"}},
	}}, 201, &group)
	runGroup := base + "/run-groups/" + group.ID + "/execute"
	check := func(url string, body stepMap, keys []string) {
		t.Helper()
		var stack deployapi.StackRecord
		h.API("POST", url, body, 202, &stack)
		run, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
		if err != nil || len(run.Steps) != len(keys) {
			t.Fatalf("execution steps=%d err=%v", len(run.Steps), err)
		}
		for i, k := range keys {
			s := run.Steps[i]
			var deps []string
			if i > 0 {
				deps = []string{keys[i-1]}
			}
			if s.StepKey != k || !slices.Equal(s.DependsOn, deps) {
				t.Fatalf("got key=%q deps=%v, want %q %v", s.StepKey, s.DependsOn, k, deps)
			}
		}
		h.API("POST", base+"/stacks/"+stack.ID+"/actions/cancel", nil, 200, nil)
	}
	check(base+"/stacks", stepMap{"templateId": historical}, []string{"step-1", "s1"})
	check(runGroup, stepMap{}, []string{"a:step-1", "a:s1", "b:step-1", "b:s1"})
	// A user key equal to the generated key really is a duplicate. Old bad
	// data must still be diagnosed relative to its original member and step.
	last["key"] = "step-1"
	last["dependsOn"] = []string{"missing"}
	badStep(t, h, "POST", base+"/templates/import", stepMap{"template": doc}, "steps[2].key", "steps[2].dependsOn[0]")
	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, db, `UPDATE deploy_templates SET payload=$1::jsonb WHERE family='dp_appmodel_t' AND id=$2`, raw, historical)
	before := deploymentState(t, db)
	badStep(t, h, "POST", runGroup, stepMap{}, "members[1].steps[2].key", "members[1].steps[2].dependsOn[0]")
	if deploymentState(t, db) != before {
		t.Fatal("invalid member created execution state")
	}
	t.Log("stored and historical graph [step-1 step-2 s1], disabled step-2 bridged, stack [step-1 s1], group [a:step-1 a:s1 b:step-1 b:s1], duplicate and missing dependency rejected at original indices")
}
