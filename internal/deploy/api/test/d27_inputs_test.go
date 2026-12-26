package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/software"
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
		"sendFile": "filePath kittingFile repositoryFileId repositoryFileSha256 targetPath execUser hosts user group mode",
		"sqlTool":  "connectionRef sqlContent sqlFile kittingFile sqlVersion forceExecute replace lockTimeoutSeconds statementTimeoutSeconds",
	}
	remaining := map[string]string{
		"startStep":       "",
		"sleepStep":       "seconds millis",
		"containerDeploy": "serviceName manifestRevisionId namespace replicas spec registryHost rolloutTimeoutSeconds",
		// The ten host steps of dd5c4672; their field details are checked by
		// TestD27AllExecutableStepLibraryContractsPostgres.
		"copyFile":          "hosts execUser fileParams",
		"deleteFile":        "hosts execUser fileParams",
		"sedProfile":        "hosts execUser fileParams",
		"uncompress":        "hosts execUser fileParams",
		"updatePermissions": "hosts execUser fileParams",
		"addGroup":          "hosts execUser groupName gid",
		"delGroup":          "hosts execUser groupName",
		"addUser":           "hosts execUser userName password groupName",
		"delUser":           "hosts execUser userName",
		"updateUser":        "hosts execUser userName groupName password",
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
			if d.Type == "sendFile" && strings.HasPrefix(f.Key, "repositoryFile") && (f.Type != "string" || f.Choice != "source" || f.Required) {
				t.Fatal("repository selectors must be optional source strings")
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
	registerOnlineNode(t, h)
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

// Synthetic rows only. SaveFile legitimately leaves size and digest unset.
func seedRepositoryFile(t *testing.T, h *sampleproduct.ClusterHarness, id, source string, body []byte) string {
	t.Helper()
	db := h.EnvDB()
	app := h.EnvServer().LegacyAppID()
	key := "private-marker/" + id
	if source == "ManualUpload" {
		key = "/" + key
	}
	if err := software.NewStore(db).SaveFile(t.Context(), software.File{ID: id, Name: id + ".txt", AppID: app, URL: key, Source: source}); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, db, `INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
 VALUES($1,$2,$3::bytea,sha256($3::bytea),'fixture')`, app, "/"+strings.TrimPrefix(key, "/"), body)
	return agentproto.ScriptContentDigest(string(body))
}

func repositoryConfig(id, digest string) stepMap {
	return stepMap{"repositoryFileId": id, "repositoryFileSha256": digest, "targetPath": "/opt/demo/note.txt", "execUser": "service", "hosts": []string{"demo"}}
}

func repositoryTemplate(cfg stepMap) stepMap {
	return stepMap{"name": "repo-demo", "version": "one", "steps": []stepMap{{"type": "sendFile", "name": "note", "config": cfg}}}
}

func TestRepositoryCandidatesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := configURL(h) + "/software-files/candidates"
	if len(candidatePage(t, h, path).Items) != 0 {
		t.Fatal("unexpected repository rows")
	}
	db := h.EnvDB()
	body := []byte("内容\nprivate-marker")
	sum := seedRepositoryFile(t, h, "repo-1", "local", body)
	seedRepositoryFile(t, h, "repo-2", "ManualUpload", body)
	seedRepositoryFile(t, h, "repo-3", "local", body)
	seedRepositoryFile(t, h, "nul", "local", []byte{1, 0})
	seedRepositoryFile(t, h, "bin", "local", []byte{0xff})
	for _, id := range []string{"wrong-app", "wrong-project", "other-transfer", "wrong-type", "wrong-size", "negative", "no-transfer", "stale", "bad-sha", "inline", "bad-name", "delivery", "unnormalized", "source-unknown", "bad id"} {
		seedRepositoryFile(t, h, id, "local", body)
	}
	writeFixture(t, db, `UPDATE software_artifacts SET digest=upper(md5(convert_to('内容'||chr(10)||'private-marker','UTF8'))),size_bytes=length(convert_to('内容'||chr(10)||'private-marker','UTF8')) WHERE id='repo-2';
 UPDATE software_artifacts SET digest=upper(encode(sha256(convert_to('内容'||chr(10)||'private-marker','UTF8')),'hex')) WHERE id='repo-3';
 UPDATE software_artifacts SET app_id='other' WHERE id='wrong-app';
 UPDATE software_artifacts SET project_id='other' WHERE id='wrong-project';
 UPDATE software_transfer_files SET appid='other' WHERE pathname='/private-marker/other-transfer';
 UPDATE software_artifacts SET artifact_type='kitting' WHERE id='wrong-type';
 UPDATE software_artifacts SET size_bytes=1 WHERE id='wrong-size';
 UPDATE software_artifacts SET size_bytes=-1 WHERE id='negative';
 UPDATE software_artifacts SET storage_location='missing' WHERE id='no-transfer';
 UPDATE software_artifacts SET digest=repeat('a',64) WHERE id='stale';
 UPDATE software_transfer_files SET sha256=sha256('other'::bytea) WHERE pathname='/private-marker/bad-sha';
 UPDATE software_artifacts SET storage_kind='inline' WHERE id='inline';
 UPDATE software_artifacts SET filename='/private-marker/hidden' WHERE id='bad-name';
 UPDATE software_artifacts SET storage_location='/delivery/hidden' WHERE id='delivery';
 UPDATE software_transfer_files SET pathname='/delivery/hidden' WHERE pathname='/private-marker/delivery';
 UPDATE software_artifacts SET storage_location='dir/../key' WHERE id='unnormalized';
 UPDATE software_transfer_files SET pathname='/dir/../key' WHERE pathname='/private-marker/unnormalized';
 UPDATE software_artifacts SET project_id='' WHERE id='source-unknown'`)
	for _, id := range []string{"repo-1", "repo-2"} {
		seedCandidate(t, h, "att-"+id, "legacy.txt", []byte("fixture"))
	}
	first := candidatePage(t, h, path+"?limit=1")
	if len(first.Items) != 1 || first.Items[0].ID != "repo-1" || first.Items[0].SHA256 != sum || first.Items[0].SizeBytes != int64(len(body)) || first.NextCursor == "" {
		t.Fatal("first page or actual digest/size")
	}
	cursor := url.QueryEscape(first.NextCursor)
	next := candidatePage(t, h, path+"?limit=2&cursor="+cursor)
	if len(next.Items) != 2 || next.NextCursor != "" || next.Items[0].ID != "repo-2" || next.Items[1].ID != "repo-3" || next.Items[0].SHA256 != sum || next.Items[1].SHA256 != sum {
		t.Fatal("invalid row, digest or incomplete page")
	}
	if got := candidatePage(t, h, path+"?q=REPO-2.TXT").Items; len(got) != 1 || got[0].Name != "repo-2.txt" {
		t.Fatal("filename query")
	}
	if len(candidatePage(t, h, path+"?q=%25").Items) != 0 {
		t.Fatal("wildcard search")
	}
	att := candidatePage(t, h, candidatePath(h)+"?limit=1")
	for _, bad := range []string{path + "?cursor=" + url.QueryEscape(att.NextCursor), candidatePath(h) + "?cursor=" + cursor, path + "?q=other&cursor=" + cursor, path + "?limit=201", path + "?q=%00", path + "?cursor=bad"} {
		var e httpx.ErrorEnvelope
		configHTTP(t, h, "GET", bad, nil, 400, &e, nil)
		if e.Error.Code != httpx.ErrCodeBadRequest || e.Error.Details["field"] == nil {
			t.Fatal("query field missing")
		}
	}
	t.Log("evidence valid pages 1+2, actual SHA-256, missing catalog metadata, registered MD5 and SHA-256, malformed rows skipped, four safe fields and cross-source cursor 400")
}

func TestRepositorySaveReopenPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h) + "/templates"
	sum := seedRepositoryFile(t, h, "repo-1", "ManualUpload", []byte("private-marker"))
	tpl := repositoryTemplate(repositoryConfig("repo-1", sum))
	var saved deployapi.TemplateRecord
	headers := map[string]string{httpx.IdempotencyKeyHeader: "repo-template-001"}
	raw := configHTTP(t, h, "POST", base, tpl, 201, &saved, headers)
	before := versionState(t, h)
	if !bytes.Equal(raw, configHTTP(t, h, "POST", base, tpl, 201, nil, headers)) {
		t.Fatal("replay mismatch")
	}
	unchangedVersions(t, h, before)
	path := base + "/" + saved.ID
	check := func(row deployapi.TemplateRecord, raw []byte) {
		t.Helper()
		if row.ID == "" || len(row.Steps) != 1 || bytes.Contains(raw, []byte("private-marker")) || bytes.Contains(raw, []byte("storage_location")) {
			t.Fatal("unsafe template")
		}
		cfg := row.Steps[0].Config
		if len(cfg) != 5 || cfg["repositoryFileId"] != "repo-1" || cfg["repositoryFileSha256"] != sum {
			t.Fatal("source binding changed")
		}
	}
	check(saved, raw)
	var edited, branch deployapi.TemplateRecord
	data := configHTTP(t, h, "PUT", path, stepMap{"description": "updated", "expectedRevision": saved.Revision}, 200, &edited, nil)
	check(edited, data)
	data = configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "two", "baseVersion": "one", "expectedRevision": edited.Revision}, 201, &branch, nil)
	check(branch, data)
	for _, ver := range []string{"one", "two"} {
		var row deployapi.TemplateRecord
		data = configHTTP(t, h, "GET", path+"?version="+ver, nil, 200, &row, nil)
		check(row, data)
		if row.ID != saved.ID || row.Version != ver {
			t.Fatal("wrong reopened version")
		}
	}
	for _, endpoint := range []string{path + "/save-as", base + "/import"} {
		var copy deployapi.TemplateRecord
		in := stepMap{"name": "copy"}
		if endpoint == base+"/import" {
			in = stepMap{"template": tpl}
		}
		data = configHTTP(t, h, "POST", endpoint, in, 201, &copy, nil)
		check(copy, data)
		if copy.ID == saved.ID {
			t.Fatal("copy overwrote source")
		}
	}
	before = versionState(t, h)
	configHTTP(t, h, "PUT", path, stepMap{"expectedRevision": saved.Revision}, 409, nil, nil)
	configHTTP(t, h, "POST", path+"/versions", stepMap{"version": "two"}, 409, nil, nil)
	unchangedVersions(t, h, before)
	db := h.EnvDB()
	writeFixture(t, db, `UPDATE software_transfer_files SET contents='replacement'::bytea,sha256=sha256('replacement'::bytea) WHERE pathname='/private-marker/repo-1'`)
	for _, tc := range []struct {
		method, url string
		body        any
	}{
		{"POST", base, tpl}, {"PUT", path, stepMap{"description": "no"}}, {"POST", base + "/import", stepMap{"template": tpl}},
		{"POST", path + "/save-as", stepMap{"name": "no"}}, {"POST", path + "/versions", stepMap{"version": "three"}},
	} {
		badStep(t, h, tc.method, tc.url, tc.body, "steps[0].config.repositoryFileId")
		unchangedVersions(t, h, before)
	}
	var stored bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM deploy_templates WHERE payload::text LIKE '%private-marker%' UNION ALL SELECT 1 FROM deploy_template_versions WHERE payload::text LIKE '%private-marker%')`).Scan(&stored); err != nil || stored {
		t.Fatal("unexpected storage data in template", err)
	}
	t.Log("evidence create, replay, edit, new version, reopen both, save-as and import, conflicts 409, replaced file rejected on five write paths without writes or success audit")
}

func TestRepositorySourceFieldsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	sum := seedRepositoryFile(t, h, "saved", "local", []byte("private-marker"))
	before := versionState(t, h)
	const field = "steps[0].config.repositoryFileId"
	for _, k := range []string{"filePath", "sourcePath", "kittingFile", "content", "storageLocation", "repositoryFileContent"} {
		t.Run(k, func(t *testing.T) {
			cfg := repositoryConfig("saved", sum)
			cfg[k] = ""
			badStep(t, h, "POST", base+"/templates", repositoryTemplate(cfg), field)
		})
	}
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"missingID", "repositoryFileId", nil}, {"missingSHA", "repositoryFileSha256", nil},
		{"space", "repositoryFileId", " saved"}, {"path", "repositoryFileId", "../private-fixture"},
		{"uppercase", "repositoryFileSha256", strings.ToUpper(sum)}, {"short", "repositoryFileSha256", "ab"},
		{"number", "repositoryFileId", 333}, {"wrongType", "repositoryFileSha256", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := repositoryConfig("saved", sum)
			cfg[tc.key] = tc.value
			if tc.value == nil {
				delete(cfg, tc.key)
			}
			badStep(t, h, "POST", base+"/templates", repositoryTemplate(cfg), "steps[0].config."+tc.key)
		})
	}
	good := repositoryConfig("saved", sum)
	tpl := repositoryTemplate(good)
	badStep(t, h, "POST", base+"/components", tpl, field)
	for _, step := range []stepMap{
		{"type": "sendFile", "name": "wrong", "disable": true, "config": repositoryConfig("absent", sum)},
		{"type": "sendFile", "name": "wrong", "disable": true, "config": stepMap{"repositoryFileId": nil, "repositoryFileSha256": sum}},
		{"type": "sendFile", "name": "wrong", "config": good, "sourceComponent": stepMap{"id": "other"}},
		{"type": "sqlTool", "name": "wrong", "disable": true, "config": good},
		{"type": "sendFile", "name": "wrong", "config": repositoryConfig("saved", strings.Repeat("0", 64))},
	} {
		badStep(t, h, "POST", base+"/templates/import", stepMap{"template": stepMap{"name": "invalid", "steps": []stepMap{step}}}, field)
	}
	flat := repositoryConfig("saved", sum)
	flat["stepType"], flat["stepName"] = "sendFile", "flat"
	badStep(t, h, "POST", base+"/templates", stepMap{"name": "raw", "steps": []stepMap{flat}}, "steps[0].repositoryFileId")
	tpl["sourceVersionId"] = "product"
	badStep(t, h, "POST", base+"/templates", tpl, field)
	unchangedVersions(t, h, before)
	t.Log("evidence indexed 422 on incomplete, mixed, invalid or stale pins, disabled and flat inputs, components, product templates, SQL. No documents or execution writes")
}

func TestRepositoryScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	member, role := configUser(t, h)
	base := configURL(h)
	path := base + "/software-files/candidates"
	otherPath := configURL(&other) + "/software-files/candidates"
	sum := seedRepositoryFile(t, h, "double", "local", []byte("private-marker"))
	seedRepositoryFile(t, h, "extra", "local", []byte("ok"))
	otherSum := seedRepositoryFile(t, &other, "double", "local", []byte("not the first file"))
	tpl := repositoryTemplate(repositoryConfig("double", sum))
	first := candidatePage(t, member, path+"?limit=1")
	if len(first.Items) != 1 || first.Items[0].SHA256 != sum || first.NextCursor == "" {
		t.Fatal("operator scope")
	}
	if rows := candidatePage(t, &other, otherPath).Items; len(rows) != 1 || rows[0].SHA256 != otherSum {
		t.Fatal("other environment")
	}
	cursor := url.QueryEscape(first.NextCursor)
	configHTTP(t, h, "GET", path+"?cursor="+cursor, nil, 400, nil, nil)
	adminPage := candidatePage(t, h, path+"?limit=1")
	configHTTP(t, h, "GET", otherPath+"?cursor="+url.QueryEscape(adminPage.NextCursor), nil, 400, nil, nil)
	configHTTP(t, member, "GET", otherPath, nil, 404, nil, nil)
	otherBefore := versionState(t, &other)
	configHTTP(t, member, "POST", configURL(&other)+"/templates", tpl, 404, nil, nil)
	badStep(t, &other, "POST", configURL(&other)+"/templates/import", stepMap{"template": tpl}, "steps[0].config.repositoryFileId")
	unchangedVersions(t, &other, otherBefore)
	id := configSave(t, member, tpl)
	saved := base + "/templates/" + id
	configHTTP(t, h, "PUT", role, stepMap{"level": "read"}, 200, nil, nil)
	before := versionState(t, h)
	configHTTP(t, member, "GET", path+"?cursor="+cursor, nil, 403, nil, nil)
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", base + "/templates", tpl}, {"PUT", saved, tpl}, {"POST", base + "/templates/import", stepMap{"template": tpl}},
		{"POST", saved + "/save-as", stepMap{"name": "no"}}, {"POST", saved + "/versions", stepMap{"version": "next"}},
	} {
		configHTTP(t, member, tc.method, tc.path, tc.body, 403, nil, nil)
	}
	configHTTP(t, h, "DELETE", role, nil, 200, nil, nil)
	configHTTP(t, member, "GET", path, nil, 404, nil, nil)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	configHTTP(t, &guest, "GET", path, nil, 401, nil, nil)
	writeFixture(t, h.EnvDB(), `ALTER TABLE software_transfer_files RENAME TO unavailable_repo_fixture`)
	for _, method := range []string{"GET", "POST"} {
		endpoint, body := path, stepMap(nil)
		if method == "POST" {
			endpoint, body = base+"/templates", tpl
		}
		raw := configHTTP(t, h, method, endpoint, body, 500, nil, nil)
		if !bytes.Contains(raw, []byte("INTERNAL_ERROR")) || bytes.Contains(raw, []byte("software_transfer_files")) || bytes.Contains(raw, []byte("private-marker")) {
			t.Fatal("database error exposed")
		}
	}
	unchangedVersions(t, h, before)
	t.Log("evidence isolated same ID, foreign digest 422, cursor binding 400, operator 200/201, read-only 403 across five writes, revoked or foreign 404, guest 401, sanitized lookup and write 500")
}

func TestRepositoryByteLimitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	app := h.EnvServer().LegacyAppID()
	db := h.EnvDB()
	writeFixture(t, db, `INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
 SELECT $1,'/private-marker/'||id,body,sha256(body),'fixture' FROM
 (SELECT id,convert_to(repeat('a',n),'UTF8') body FROM (VALUES ('allowed',$2::int),('over',$2::int+1),('zero',0)) x(id,n)) data`, app, contract.MaxArchive)
	writeFixture(t, db, `INSERT INTO software_artifacts(id,app_id,project_id,artifact_type,filename,storage_location)
 SELECT ref,$1,$1,'repository',ref||'.txt','private-marker/'||ref FROM unnest(array['allowed','over','zero']) ref`, app)
	page := candidatePage(t, h, configURL(h)+"/software-files/candidates")
	if len(page.Items) != 2 || page.Items[0].ID != "allowed" || page.Items[0].SizeBytes != contract.MaxArchive || page.Items[1].ID != "zero" || page.Items[1].SizeBytes != 0 || page.Items[1].SHA256 != agentproto.ScriptContentDigest("") {
		t.Fatal("wrong actual size boundary")
	}
	configSave(t, h, repositoryTemplate(repositoryConfig("zero", page.Items[1].SHA256)))
	t.Log("evidence verified 0 and 33554432 bytes, 33554433 excluded by actual length")
}

func TestRepositoryCandidatesContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const route = "/environments/{project}/deploy/software-files/candidates"
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	offline, specs := app.CollectOpenAPIWithSpecs()
	n := 0
	for _, spec := range specs {
		if spec.Pattern == route {
			n++
			if spec.Method != "GET" || spec.Permission != "deploy.template:write" || spec.Scope != httpx.ScopeEnvironment || spec.EnvParam != "project" || spec.Request != nil || spec.Response == nil {
				t.Fatal("unexpected repository route")
			}
		}
	}
	if n != 1 {
		t.Fatal("one read route required")
	}
	for _, doc := range []openapi.Document{live, offline} {
		raw, _ := json.Marshal(doc.Paths[route]["get"])
		for _, key := range []string{`"name":"q"`, `"name":"limit"`, `"name":"cursor"`, "#/components/schemas/SoftwareFileCandidates", "ops.record:read", "deploy.template:write"} {
			if !bytes.Contains(raw, []byte(key)) {
				t.Fatal("query, permission or result missing", key)
			}
		}
	}
	for _, key := range []string{"SoftwareFileCandidates", "DistributionFile"} {
		a, _ := json.Marshal(live.Components.Schemas[key])
		b, _ := json.Marshal(offline.Components.Schemas[key])
		if string(a) == "null" || !bytes.Equal(a, b) {
			t.Fatal("schema drift", key)
		}
	}
	props := live.Components.Schemas["DistributionFile"].(stepMap)["properties"].(stepMap)
	if len(props) != 4 || props["sizeBytes"].(stepMap)["type"] != "integer" {
		t.Fatal("unexpected projection")
	}
	t.Log("evidence runtime and offline candidates contract, dual permission description, four-field item")
}

// The source can change while a version edit is queued behind another writer.
func TestRepositoryRechecksAfterLockPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	sum := seedRepositoryFile(t, h, "queued", "local", []byte("original"))
	id := configSave(t, h, repositoryTemplate(repositoryConfig("queued", sum)))
	before := versionState(t, h)
	db := h.EnvDB()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := contract.LockModelWrites(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		res := h.DoRaw("POST", configURL(h)+"/templates/"+id+"/versions", stepMap{"version": "two"}, nil)
		res.Body.Close()
		done <- res.StatusCode
	}()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var waiting bool
		if err := tx.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM pg_locks l JOIN pg_locks b USING(locktype,database,classid,objid,objsubid) WHERE l.locktype='advisory' AND NOT l.granted AND b.granted AND b.pid=pg_backend_pid())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no edit waiting for the model lock")
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err = tx.ExecContext(t.Context(), `UPDATE software_transfer_files SET contents='replacement'::bytea,sha256=sha256('replacement'::bytea) WHERE pathname='/private-marker/queued'`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 422 {
		t.Fatalf("stale edit returned %d", code)
	}
	unchangedVersions(t, h, before)
	t.Log("evidence transfer replaced while version creation blocked on model write lock, stale inherited pin 422, unchanged versions, audit and runs")
}

// TestP608F1ScriptParamsAndLegacyScriptParamsDualNodePostgres verifies F1:
//   - stepContext.script resolves template variables consistently in BOTH config.params and legacy scriptParams
//   - legal values reach BOTH target hiops-agent nodes (actual execution & received env vars)
//   - illegal values, undeclared/malformed/nested/sensitive refs, run-group sibling sensitive overrides,
//     and param_rules mismatches are rejected with 422 before creating any stack or run
//   - literal values, param_rules, and legacy flat scriptParams template round-trips stay intact.
func TestP608F1ScriptParamsAndLegacyScriptParamsDualNodePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	db := h.EnvDB()
	env := "/api/v1/environments/" + h.EnvID
	base := env + "/deploy"

	curUser, err := user.Current()
	if err != nil || curUser.Username == "" {
		t.Fatalf("resolve current user: %v", err)
	}
	execUser := curUser.Username
	outDir := t.TempDir()
	node1, node2 := h.Agents[0].Name, h.Agents[1].Name

	scriptBody := fmt.Sprintf(`set -eu
printf 'MARKER=%%s\nTAG=%%s\nENABLED=%%s\nLIT=%%s\nHOSTS=%%s\nHOST=%%s\n' "$SP608_MARKER" "$TAG" "$ENABLED" "$LITERAL" "$TARGET_LIST" "$HIOPS_HOST" > %q/"$HIOPS_HOST".out
`, outDir)
	paramRules := map[string]string{
		"SP608_MARKER": "^[A-Za-z0-9_-]+$",
		"TAG":          "^env-[a-z0-9_-]+$",
		"ENABLED":      "^(?:true|false)$",
		"LITERAL":      "^[A-Za-z0-9_$-]+$",
		"TARGET_LIST":  "^[A-Za-z0-9._,-]+$",
		"HIOPS_HOST":   "^[A-Za-z0-9._-]+$",
	}
	var reg struct {
		ID     string `json:"id"`
		SHA256 string `json:"sha256"`
	}
	h.API("POST", env+"/ops/scripts", stepMap{
		"scriptName":  "p608-f1-dual",
		"type":        "shell",
		"content":     scriptBody,
		"executeUser": execUser,
		"paramRules":  paramRules,
	}, 201, &reg)
	if reg.ID == "" || reg.SHA256 == "" {
		t.Fatal("missing script registration")
	}

	// Wait for both real hiops-agent nodes to sync the newly registered signed script bundle.
	syncDeadline := time.Now().Add(15 * time.Second)
	for {
		var synced int
		if err := db.QueryRow(`SELECT count(*) FROM ops_node_script_sync WHERE project_id=$1 AND node_name IN ($2,$3) AND synced_digests @> jsonb_build_array($4::text)`,
			h.EnvID, node1, node2, reg.SHA256).Scan(&synced); err == nil && synced == 2 {
			break
		}
		if time.Now().After(syncDeadline) {
			t.Fatal("timed out waiting for both hiops-agent nodes to sync p608-f1-dual script")
		}
		time.Sleep(150 * time.Millisecond)
	}

	declaredParams := []stepMap{
		{"key": "TARGET_HOSTS", "type": "host", "required": true},
		{"key": "SP608_MARKER", "type": "string", "required": true},
		{"key": "ENV_TAG", "type": "string", "defaultValue": "prod"},
		{"key": "FLAG", "type": "bool", "defaultBool": true},
		{"key": "OPT_TEXT", "type": "string", "required": false},
		{"key": "SECRET_VAL", "type": "string", "sensitive": true},
	}

	// 1) Save-time rejections for both config.params and legacy scriptParams.
	for _, mode := range []struct {
		name      string
		makeCfg   func(markerVal, litVal string) stepMap
		wantField string
	}{
		{
			name: "params-map",
			makeCfg: func(markerVal, litVal string) stepMap {
				return stepMap{
					"scriptId": reg.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}",
					"params": map[string]string{
						"SP608_MARKER": markerVal,
						"TAG":          "env-${ENV_TAG}",
						"ENABLED":      "${FLAG}",
						"LITERAL":      litVal,
						"TARGET_LIST":  "${TARGET_HOSTS}",
					},
				}
			},
			wantField: "steps[0].config.params",
		},
		{
			name: "legacy-scriptParams",
			makeCfg: func(markerVal, litVal string) stepMap {
				return stepMap{
					"scriptId": reg.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}",
					"scriptParams": []stepMap{
						{"key": "SP608_MARKER", "value": markerVal},
						{"key": "TAG", "value": "env-${ENV_TAG}"},
						{"key": "ENABLED", "value": "${FLAG}"},
						{"key": "LITERAL", "value": litVal},
						{"key": "TARGET_LIST", "value": "${TARGET_HOSTS}"},
					},
				}
			},
			wantField: "steps[0].config.scriptParams[0].value",
		},
	} {
		t.Run("save-reject/"+mode.name, func(t *testing.T) {
			for _, tc := range []struct {
				label, marker, lit string
			}{
				{"undeclared-var", "${NO_SUCH_VAR}", "keep-literal"},
				{"sensitive-var", "${SECRET_VAL}", "keep-literal"},
				{"malformed-empty-var", "${}", "keep-literal"},
				{"malformed-unclosed-var", "${SP608_MARKER", "keep-literal"},
				{"malformed-space-var", "${bad key}", "keep-literal"},
				{"nested-var", "${a${ENV_TAG}}", "keep-literal"},
				{"deployment-func", "get_attr(a,b)", "keep-literal"},
				{"literal-violates-param-rules", "bad value with space!", "keep-literal"},
			} {
				badStep(t, h, "POST", base+"/templates", stepMap{
					"name":       "f1-bad-" + mode.name + "-" + tc.label,
					"parameters": declaredParams,
					"steps":      []stepMap{{"key": "run", "type": "script", "name": "f1", "config": mode.makeCfg(tc.marker, tc.lit)}},
				}, mode.wantField)
			}
		})
	}

	// Mixing params and scriptParams stays rejected.
	badStep(t, h, "POST", base+"/templates", stepMap{
		"name":       "f1-mixed-formats",
		"parameters": declaredParams,
		"steps": []stepMap{{
			"key": "run", "type": "script", "name": "mixed",
			"config": stepMap{
				"scriptId": reg.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}",
				"params":       map[string]string{"SP608_MARKER": "${SP608_MARKER}"},
				"scriptParams": []stepMap{{"key": "SP608_MARKER", "value": "${SP608_MARKER}"}},
			},
		}},
	}, "steps[0].config.scriptParams")

	// 2) Create BOTH a canonical config.params template AND a legacy flat scriptParams template.
	var modernTpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{
		"name":       "p608-f1-modern-params",
		"parameters": declaredParams,
		"steps": []stepMap{{
			"key": "run", "type": "script", "name": "双节点参数替换-params",
			"config": stepMap{
				"scriptId": reg.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}",
				"params": map[string]string{
					"SP608_MARKER": "${SP608_MARKER}",
					"TAG":          "env-${ENV_TAG}",
					"ENABLED":      "${FLAG}",
					"LITERAL":      "keep-$PLAIN",
					"TARGET_LIST":  "${TARGET_HOSTS}",
				},
			},
		}},
	}, 201, &modernTpl)

	legacyID := store.UID()
	legacyPayload, err := json.Marshal(stepMap{
		"amName": "p608-f1-legacy-scriptParams", "amVersion": "1",
		"stepParams": []stepMap{
			{"name": "TARGET_HOSTS", "type": "hosts", "required": true},
			{"name": "SP608_MARKER", "type": "string", "required": true},
			{"name": "ENV_TAG", "type": "string", "value": "prod"},
			{"name": "FLAG", "type": "boolean", "value": true},
		},
		"steps": []stepMap{{
			"stepName": "双节点参数替换-scriptParams", "stepType": "script", "key": "run",
			"script": scriptBody, "scriptType": "sh", "execUser": execUser, "hostInfos": "${TARGET_HOSTS}",
			"scriptParams": []stepMap{
				{"key": "SP608_MARKER", "value": "${SP608_MARKER}"},
				{"key": "TAG", "value": "env-${ENV_TAG}"},
				{"key": "ENABLED", "value": "${FLAG}"},
				{"key": "LITERAL", "value": "keep-$PLAIN"},
				{"key": "TARGET_LIST", "value": "${TARGET_HOSTS}"},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, legacyID, legacyPayload)

	// Verify legacy template round-trip preserves flat scriptParams shape without mutating placeholders.
	var legacyRead deployapi.TemplateRecord
	h.API("GET", base+"/templates/"+legacyID, nil, 200, &legacyRead)
	h.API("PUT", base+"/templates/"+legacyID, legacyRead, 200, nil)
	var flatPreserved bool
	if err := db.QueryRow(`SELECT payload->'steps'->0->'scriptParams'->0->>'value'='${SP608_MARKER}' AND NOT (payload->'steps'->0 ? 'params') FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, legacyID).Scan(&flatPreserved); err != nil || !flatPreserved {
		t.Fatalf("legacy scriptParams flat shape not preserved: preserved=%v err=%v", flatPreserved, err)
	}

	// 3) Stack-time rejections: illegal values failing param_rules, nested "${...}" runtime injection,
	//    control chars, >2048 bytes, omitted optional var, missing required script param, and run-group sibling sensitive override.
	runsBefore := func() int {
		var n int
		if err := h.DB.QueryRow(`SELECT count(*) FROM exec_runs WHERE env_id=$1`, h.EnvID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}()

	for _, tc := range []struct {
		name      string
		tplID     string
		params    stepMap
		wantField string
	}{
		{"modern-regex-mismatch", modernTpl.ID, stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "bad value!"}, "steps[0].params"},
		{"modern-nested-var-injection", modernTpl.ID, stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "${ENV_TAG}"}, "steps[0].params"},
		{"modern-newline-injection", modernTpl.ID, stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "ok\nline2"}, "steps[0].params"},
		{"modern-too-long", modernTpl.ID, stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": strings.Repeat("a", 2049)}, "steps[0].params"},
		{"legacy-regex-mismatch", legacyID, stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "bad value!"}, "steps[0].scriptParams[0].value"},
		{"legacy-nested-var-injection", legacyID, stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "${ENV_TAG}"}, "steps[0].scriptParams[0].value"},
	} {
		t.Run("stack-reject/"+tc.name, func(t *testing.T) {
			badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": tc.tplID, "parameters": tc.params}, tc.wantField)
		})
	}

	// Optional referenced template param omitted at stack creation -> 422.
	var optTpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{
		"name":       "p608-f1-optional-ref",
		"parameters": declaredParams,
		"steps": []stepMap{{
			"key": "run", "type": "script", "name": "可选变量缺失",
			"config": stepMap{
				"scriptId": reg.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}",
				"params": map[string]string{
					"SP608_MARKER": "${OPT_TEXT}",
					"TAG":          "env-${ENV_TAG}",
					"ENABLED":      "${FLAG}",
					"LITERAL":      "keep-$PLAIN",
					"TARGET_LIST":  "${TARGET_HOSTS}",
				},
			},
		}},
	}, 201, &optTpl)
	badStep(t, h, "POST", base+"/stacks", stepMap{
		"templateId": optTpl.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "unused"},
	}, "steps[0].params")

	// Missing registered required param_rules key at stack creation -> 422 before creating a stack.
	var missingRuleTpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{
		"name":       "p608-f1-missing-rule-key",
		"parameters": declaredParams,
		"steps": []stepMap{{
			"key": "run", "type": "script", "name": "缺必填登记参数",
			"config": stepMap{
				"scriptId": reg.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}",
				"params": map[string]string{"SP608_MARKER": "${SP608_MARKER}"},
			},
		}},
	}, 201, &missingRuleTpl)
	badStep(t, h, "POST", base+"/stacks", stepMap{
		"templateId": missingRuleTpl.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "SP608_OK"},
	}, "steps[0].params")

	// Run-group sibling sensitive declaration MUST block substitution into another member's script params!
	var sensitiveSibling deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{
		"name":       "p608-f1-sensitive-sibling",
		"parameters": []stepMap{{"key": "SP608_MARKER", "type": "string", "sensitive": true}},
		"steps":      []stepMap{{"key": "noop", "type": "startStep", "name": "control"}},
	}, 201, &sensitiveSibling)
	var sensGroup deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{
		"name": "p608-f1-sensitive-group",
		"members": []stepMap{
			{"templateId": sensitiveSibling.ID, "key": "m1"},
			{"templateId": modernTpl.ID, "key": "m2", "dependsOn": []string{"m1"}},
		},
	}, 201, &sensGroup)
	badStep(t, h, "POST", base+"/run-groups/"+sensGroup.ID+"/execute", stepMap{
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "SP608_A1_DUAL_OK"},
	}, "members[1].steps[0].params")

	var runsAfterRejects int
	if err := h.DB.QueryRow(`SELECT count(*) FROM exec_runs WHERE env_id=$1`, h.EnvID).Scan(&runsAfterRejects); err != nil {
		t.Fatal(err)
	}
	if runsAfterRejects != runsBefore {
		t.Fatalf("rejected stack creations created runs: before=%d after=%d", runsBefore, runsAfterRejects)
	}

	// 4) Real dual-node execution for BOTH modern config.params AND legacy scriptParams!
	for _, tc := range []struct {
		name   string
		tplID  string
		marker string
		tag    string
		flag   bool
	}{
		{"modern-params", modernTpl.ID, "SP608_A1_DUAL_OK", "stage1", true},
		{"legacy-scriptParams", legacyID, "SP608_LEGACY_DUAL_OK", "stage2", false},
	} {
		t.Run("dual-node-exec/"+tc.name, func(t *testing.T) {
			for _, n := range []string{node1, node2} {
				_ = os.Remove(filepath.Join(outDir, n+".out"))
			}
			var stack deployapi.StackRecord
			h.API("POST", base+"/stacks", stepMap{
				"templateId": tc.tplID,
				"parameters": stepMap{
					"TARGET_HOSTS": []string{node1, node2},
					"SP608_MARKER": tc.marker,
					"ENV_TAG":      tc.tag,
					"FLAG":         tc.flag,
				},
			}, 202, &stack)
			if stack.ExecutionRunID == "" {
				t.Fatalf("missing executionRunId for %s", tc.name)
			}

			// Verify execution step input received exact expanded params (no raw "${...}").
			run, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
			if err != nil || len(run.Steps) != 1 {
				t.Fatalf("get run failed: err=%v steps=%d", err, len(run.Steps))
			}
			var stepIn struct {
				Hosts  []string          `json:"hosts"`
				Params map[string]string `json:"params"`
			}
			if err := json.Unmarshal(run.Steps[0].Input, &stepIn); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(stepIn.Hosts, []string{node1, node2}) ||
				stepIn.Params["SP608_MARKER"] != tc.marker ||
				stepIn.Params["TAG"] != "env-"+tc.tag ||
				stepIn.Params["ENABLED"] != fmt.Sprintf("%t", tc.flag) ||
				stepIn.Params["LITERAL"] != "keep-$PLAIN" ||
				stepIn.Params["TARGET_LIST"] != node1+","+node2 {
				t.Fatalf("unexpected expanded step input for %s: %+v", tc.name, stepIn)
			}

			// Advance execution kernel until BOTH real hiops-agent nodes execute and report completion.
			deadline := time.Now().Add(20 * time.Second)
			var final deployapi.StackRecord
			for {
				_, _ = h.Server.ExecutionService().AdvanceRun(t.Context(), stack.ExecutionRunID)
				h.API("GET", base+"/stacks/"+stack.ID, nil, 200, &final)
				if final.Status == "succeeded" || final.Status == "failed" || final.Status == "cancelled" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for dual-node stack %s (status=%s)", tc.name, final.Status)
				}
				time.Sleep(150 * time.Millisecond)
			}
			if final.Status != "succeeded" {
				t.Fatalf("stack %s status=%s want succeeded (run=%+v)", tc.name, final.Status, final.Run)
			}

			// Verify actual files written by BOTH real hiops-agent nodes match expected expanded env vars!
			for _, host := range []string{node1, node2} {
				raw, err := os.ReadFile(filepath.Join(outDir, host+".out"))
				if err != nil {
					t.Fatalf("node %s output missing: %v", host, err)
				}
				want := fmt.Sprintf("MARKER=%s\nTAG=env-%s\nENABLED=%t\nLIT=keep-$PLAIN\nHOSTS=%s,%s\nHOST=%s\n",
					tc.marker, tc.tag, tc.flag, node1, node2, host)
				if string(raw) != want {
					t.Fatalf("node %s received wrong params:\ngot:\n%s\nwant:\n%s", host, string(raw), want)
				}
			}
		})
	}
}
