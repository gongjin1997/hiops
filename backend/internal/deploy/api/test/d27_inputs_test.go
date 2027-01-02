package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/testkit"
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
		"script":   "scriptId scriptDigest execUser hosts params",
		"sendFile": "repositoryFileId repositoryFileSha256 targetPath hosts user group mode",
		"sqlTool":  "connectionRef sqlContent sqlFile sqlVersion forceExecute replace lockTimeoutSeconds statementTimeoutSeconds",
	}
	remaining := map[string]string{
		"updateConfig":    "configs",
		"startStep":       "",
		"sleepStep":       "seconds millis",
		"containerDeploy": "product serviceName manifestRevisionId namespace replicas spec registryHost rolloutTimeoutSeconds",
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
			if f.Key == "sqlVersion" && !slices.Equal(f.RequiredFor, []string{"sqlFile"}) {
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
		if d.Available || strings.Join(names, " ") != want || len(required) == 0 ||
			d.Type == "script" && (len(choices) > 0 || !slices.Equal(required, []string{"scriptId", "execUser", "hosts"})) ||
			d.Type != "script" && len(choices) < 2 {
			t.Fatalf("invalid contract %s fields=%v required=%v choices=%v", d.Type, names, required, choices)
		}
		delete(expected, d.Type)
	}
	if len(expected) > 0 || len(remaining) > 0 {
		t.Fatal("missing step types", expected, remaining)
	}
}

func TestD27StepWriteGatesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	var saved deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "origin", "steps": []stepMap{{"type": "startStep", "name": "start"}}}, 201, &saved)
	broken := stepMap{"name": "bad", "steps": []stepMap{
		{"type": "script", "name": "script", "config": stepMap{"scriptContent": "echo sample", "scriptType": "unknown", "hosts": "${absent}", "execUser": "bad user"}},
		{"type": "sendFile", "name": "file", "config": stepMap{"targetPath": "/tmp/../bad", "hosts": []string{"node-1"}}},
		{"type": "sqlTool", "name": "database", "config": stepMap{"connectionRef": "missing", "sqlFile": "a.sql", "replace": []stepMap{{"key": "x", "value": "v"}, {"key": "x", "value": ""}}}},
		{"type": "sendAPI", "name": "unused"}, {"type": "updateConfig", "name": "unused"},
	}}
	before := versionState(t, h)
	for _, tc := range []struct {
		method, url string
		body        any
	}{
		{"POST", "/templates", broken}, {"PUT", "/templates/" + saved.ID, broken},
		{"POST", "/components", stepMap{"name": "bad", "code": "bad", "steps": broken["steps"]}},
	} {
		badStep(t, h, tc.method, base+tc.url, tc.body, "steps[0].config.scriptType", "steps[0].config.scriptContent", "steps[0].config.scriptId", "steps[0].config.execUser", "steps[1].config.targetPath", "steps[1].config.repositoryFileId", "steps[2].config.sqlVersion", "steps[2].config.replace[1].key", "steps[2].config.connectionRef", "steps[3].type", "steps[4].config.configs")
		unchangedVersions(t, h, before)
	}
	for _, tc := range []struct {
		typ   string
		cfg   stepMap
		field string
	}{
		{"script", stepMap{"scriptId": "gone", "scriptContent": "text"}, "scriptId"},
		{"script", stepMap{"scriptContent": "echo node", "hosts": "${noSuchHost}"}, "hosts"},
		{"script", stepMap{"scriptDigest": strings.Repeat("f", 64)}, "scriptId"},
		{"script", stepMap{"scriptId": "x", "scriptDigest": "bad"}, "scriptDigest"},
		{"script", stepMap{"scriptName": "duplicate"}, "scriptName"},
		{"script", stepMap{"scriptContent": "hello", "scriptParams": []stepMap{{"key": "ARG", "value": "a"}}}, "scriptParams"},
		{"sendFile", stepMap{"targetPath": "/tmp/x"}, "repositoryFileId"},
		{"sendFile", stepMap{"content": "private-fixture", "targetPath": "/tmp/x"}, "content"},
		{"sendFile", stepMap{"targetPath": "relative"}, "targetPath"},
		{"sendFile", stepMap{"targetPath": "/"}, "targetPath"},
		{"sendFile", stepMap{"targetPath": "/tmp/x", "mode": 777}, "mode"},
		{"sendFile", stepMap{"targetPath": "/tmp/x", "execUser": "svc"}, "execUser"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "forceExecute": "false"}, "forceExecute"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "forceExecute": true}, "forceExecute"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "lockTimeoutSeconds": -1}, "lockTimeoutSeconds"},
		{"sqlTool", stepMap{"connectionRef": "n", "sqlContent": "SELECT 1", "username": "private-fixture"}, "username"},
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
		{stepMap{"type": "script", "targetPath": "/tmp/x"}, "targetPath"},
		{stepMap{"type": "startStep", "disable": "false"}, "disable"},
		{stepMap{"type": "startStep", "disabled": true}, "disabled"},
		{stepMap{"type": "startStep", "dependsOn": []string{"missing"}}, "dependsOn[0]"},
		{stepMap{"type": "startStep", "policy": stepMap{"timeoutSeconds": "0"}}, "policy.timeoutSeconds"},
		{stepMap{"type": "startStep", "policy": stepMap{"onFailure": "unknown"}}, "policy.onFailure"},
		{stepMap{"type": "startStep", "policy": stepMap{"timeoutSeconds": 604801}}, "policy.timeoutSeconds"},
		{stepMap{"type": "startStep", "policy": stepMap{"retryCount": -1}}, "policy.retryCount"},
		{stepMap{"type": "startStep", "disable": true, "policy": stepMap{"failureTolerancePercent": 101}}, "policy.failureTolerancePercent"},
		{stepMap{"type": "sqlTool", "password": "private-fixture", "config": stepMap{"connectionRef": "n", "sqlContent": "SELECT 1"}}, "password"},
	} {
		badStep(t, h, "POST", base+"/templates", stepMap{"name": "invalid", "steps": []stepMap{tc.row}}, "steps[0]."+tc.key)
	}
	unchangedVersions(t, h, before)
}

// TestD27ExecutionInputsPostgres checks what a stack and a run group hand to the
// executors: host parameters with positions, script values, files and SQL.
func TestD27ExecutionInputsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	registerOnlineNode(t, h)
	registerAvailabilityDatabase(t, h, h.EnvID)
	env := "/api/v1/environments/" + h.EnvID
	base := env + "/deploy"
	const source = "echo sample"
	const contents = "local fixture only"
	var selected struct{ ID string }
	h.API("POST", env+"/ops/scripts", stepMap{"scriptName": "local", "type": "shell", "uploadId": h.UploadScript(source), "executeUser": "service", "paramRules": map[string]string{"FLAVOR": "^[a-z]+$"}}, 201, &selected)
	for i, user := range []string{"other", ""} {
		h.API("POST", env+"/ops/scripts", stepMap{"scriptName": fmt.Sprintf("alternative-%d", i), "type": "shell", "uploadId": h.UploadScript(source), "executeUser": user}, 201, nil)
	}
	digest := seedRepositoryFile(t, h, "settings", []byte(contents))
	var tpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "inputs", "version": "3", "parameters": []stepMap{
		{"key": "nodes", "type": "host"}, {"key": "feature", "type": "bool", "defaultValue": "false"},
	}, "steps": []stepMap{
		{"name": "delay", "type": "startStep", "key": "before", "policy": stepMap{"startAfterSeconds": 600}},
		{"name": "ignore", "type": "script", "key": "off", "disable": true},
		{"name": "settings", "type": "sendFile", "key": "file", "dependsOn": []string{"off"}, "policy": stepMap{"timeoutSeconds": 120}, "config": stepMap{
			"repositoryFileId": "settings", "repositoryFileSha256": digest, "targetPath": "/config/app.txt", "hosts": "${nodes[1,0]}", "user": "owner", "group": "ops", "mode": 416,
		}},
		{"name": "run", "type": "script", "key": "script", "policy": stepMap{"timeoutSeconds": 60, "onFailure": "continue"}, "config": stepMap{
			"scriptId": selected.ID, "execUser": "service", "hosts": "${nodes}", "params": stepMap{"FLAVOR": "blue"},
		}},
		{"name": "db", "type": "sqlTool", "key": "db", "config": stepMap{
			"connectionRef": "本地测试库", "sqlContent": "SELECT N", "replace": []stepMap{{"key": "N", "value": "1"}}, "forceExecute": false,
		}},
	}}, 201, &tpl)
	var group deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "pair", "members": []stepMap{{"templateId": tpl.ID, "key": "m"}}}, 201, &group)
	params := stepMap{"nodes": []string{"one", "two"}}
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": tpl.ID, "parameters": stepMap{"nodes": []string{"one"}}}, "steps[2].config.hosts")
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": group.ID}, "members[0].steps[2].config.hosts")
	for _, prefix := range []string{"", "m:"} {
		var stack deployapi.StackRecord
		if prefix == "" {
			h.API("POST", base+"/stacks", stepMap{"templateId": tpl.ID, "parameters": params}, 202, &stack)
		} else {
			h.API("POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": group.ID, "parameters": params}, 202, &stack)
		}
		run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
		if err != nil || len(run.Steps) != 4 || stack.Parameters["feature"] != "false" {
			t.Fatalf("bad execution step count=%d err=%v", len(run.Steps), err)
		}
		if !slices.Equal(run.Steps[1].DependsOn, []string{prefix + "before"}) || run.Steps[1].StepKey != prefix+"file" || run.Steps[2].Policy.OnFailure != "continue" {
			t.Fatal("dependency, disabled step or policy drift")
		}
		encoded, err := json.Marshal(run.Steps[1])
		if err != nil || strings.Contains(string(encoded), `"content"`) {
			t.Fatal("文件正文出现在执行详情")
		}
		var file struct {
			Hosts                                  []string
			Path, Content, ExecUser, User, Group   string
			RepositoryFileID, RepositoryFileSHA256 string
			Mode, Timeout                          int
		}
		if json.Unmarshal(run.Steps[1].Input, &file) != nil || file.Path != "/config/app.txt" || file.Content != "" || file.RepositoryFileID != "settings" || file.RepositoryFileSHA256 != digest || file.ExecUser != "" || file.User != "owner" || file.Group != "ops" || file.Mode != 416 || file.Timeout != 120 || !slices.Equal(file.Hosts, []string{"two", "one"}) {
			t.Fatal("file adapter input or host order changed")
		}
		var script struct {
			Hosts                                           []string
			ScriptID, ScriptType, ScriptDigest, ExecuteUser string
			Timeout                                         int
			Params                                          map[string]string
		}
		if json.Unmarshal(run.Steps[2].Input, &script) != nil || !slices.Equal(script.Hosts, []string{"one", "two"}) || selected.ID == "" || script.ScriptID != selected.ID || script.ScriptType != "shell" || script.ScriptDigest != agentproto.ScriptContentDigest(source) || script.Params["FLAVOR"] != "blue" || script.ExecuteUser != "service" || script.Timeout != 60 {
			t.Fatal("script adapter input changed")
		}
		var sql struct {
			ConnectionRef, SQLContent string
			Replace                   []struct{ Key, Value string }
			ForceExecute              *bool
		}
		if json.Unmarshal(run.Steps[3].Input, &sql) != nil || sql.ConnectionRef != "本地测试库" || sql.SQLContent != "SELECT N" || len(sql.Replace) != 1 || sql.Replace[0].Value != "1" || sql.ForceExecute == nil || *sql.ForceExecute {
			t.Fatal("SQL input changed")
		}
		if len(run.Steps[1].Targets) != 2 || run.Steps[1].Targets[0].TargetKey != "two" || run.Steps[1].Targets[1].TargetKey != "one" {
			t.Fatal("kernel target order mismatch")
		}
		h.API("POST", base+"/stacks/"+stack.ID+"/actions/cancel", nil, 200, nil)
	}
}

// Exercise the actual application adapters against local queue tables. The
// synthetic node has no process polling for work and no outbound host calls.
func TestD27RegisteredScriptAndFileDispatchInputsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	base := env + "/deploy"
	db := h.DB
	writeFixture(t, h.DB, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen)
 VALUES('local-d27',$1,'node-1','192.0.2.44',$2,clock_timestamp())`, h.EnvID, store.TokenDigest(store.UID()))
	var reg struct{ ID, SHA256 string }
	h.API("POST", env+"/ops/scripts", stepMap{"scriptName": "d27-script", "type": "shell", "uploadId": h.UploadScript("echo sample"), "executeUser": "service", "paramRules": map[string]string{"FLAVOR": "^[a-z]+$"}}, 201, &reg)
	if reg.ID == "" || reg.SHA256 == "" {
		t.Fatal("missing script registration")
	}
	h.API("POST", env+"/ops/scripts", stepMap{"scriptName": "other-account", "type": "shell", "uploadId": h.UploadScript("echo sample"), "executeUser": "another"}, 201, nil)
	var foreign struct{ ID string }
	h.API("POST", "/api/v1/environments/main/ops/scripts", stepMap{"scriptName": "d27-script", "type": "shell", "uploadId": h.UploadScript("echo sample"), "executeUser": "another"}, 409, nil)
	mainEnv := *h
	mainEnv.EnvID = "main"
	h.API("POST", "/api/v1/environments/main/ops/scripts", stepMap{"scriptName": "d27-script", "type": "shell", "uploadId": mainEnv.UploadScript("echo sample"), "executeUser": "another"}, 201, &foreign)
	build := func(typ string, cfg stepMap) stepMap {
		return stepMap{"name": "local-" + store.UID(), "steps": []stepMap{{"key": "step", "type": typ, "name": "dispatch", "config": cfg, "policy": stepMap{"timeoutSeconds": 37}}}}
	}
	exec, ok := h.Server.Execution.Registry.Get("script")
	if !ok {
		t.Fatal("missing script executor")
	}
	_, err := exec.Dispatch(t.Context(), execution.DispatchRequest{EnvID: h.EnvID, TargetKey: "node-1", StepInput: json.RawMessage(`{"scriptContent":"echo only"}`)})
	if err == nil || !strings.Contains(err.Error(), "scriptDigest") {
		t.Fatal("dispatch requires the resolved digest", err)
	}
	script := stepMap{"scriptId": foreign.ID, "execUser": "service", "hosts": []string{"node-1"}, "params": map[string]string{"FLAVOR": "blue"}}
	badStep(t, h, "POST", base+"/templates", build("script", script), "steps[0].config.scriptId")
	script["scriptId"] = reg.ID
	script["execUser"] = "wrong"
	badStep(t, h, "POST", base+"/templates", build("script", script), "steps[0].config.execUser")
	script["execUser"] = "service"
	script["params"] = map[string]string{"HIOPS_HOST": "wrong"}
	badStep(t, h, "POST", base+"/templates", build("script", script), "steps[0].config.params.HIOPS_HOST")
	script["params"] = map[string]string{"DROPPED": "value"}
	badStep(t, h, "POST", base+"/templates", build("script", script), "steps[0].config.params.DROPPED")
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
		err := db.QueryRow(`SELECT b.parameters,f.sha256 FROM ops_jobs b LEFT JOIN artifact_files f ON f.id=b.file_id
   JOIN ops_job_targets t ON t.environment_id=b.environment_id AND t.job=b.id WHERE b.environment_id=$3 AND b.run_id=$1 AND b.kind=$2 AND t.node_id='local-d27' AND t.status='queued'`, stack.ExecutionRunID, kind, h.EnvID).Scan(&raw, &data)
		if err != nil || json.Unmarshal(raw, &work) != nil || work.Timeout != 37 {
			t.Fatalf("adapter %s queue status %s error=%v", kind, stack.Status, err)
		}
		h.API("POST", base+"/stacks/"+stack.ID+"/actions/cancel", nil, 200, nil)
		return work, string(data)
	}
	// 同一账号同一正文也能有不同参数规则，只准使用所选的登记。
	h.API("POST", env+"/ops/scripts", stepMap{"scriptName": "different-rules", "type": "shell", "uploadId": h.UploadScript("echo sample"), "executeUser": "service"}, 201, nil)
	badStep(t, h, "POST", base+"/templates", build("script", stepMap{"scriptContent": "echo sample", "execUser": "service", "hosts": []string{"node-1"}}), "steps[0].config.scriptContent", "steps[0].config.scriptId")
	job, _ := dispatch(saved.ID, "runscript")
	if job.ScriptID != reg.ID || job.ScriptRevision <= 0 || job.ScriptDigest != reg.SHA256 || job.ScriptType != "shell" || job.User != "service" || job.Parameters["FLAVOR"] != "blue" {
		t.Fatal("registered script adapter values changed")
	}
	writeFixture(t, db, `UPDATE ops_scripts SET sha256=repeat('c',64) WHERE id=$1 AND environment_id=$2`, reg.ID, h.EnvID)
	before := deploymentState(t, db)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": saved.ID}, "steps[0].config.scriptDigest")
	if deploymentState(t, db) != before {
		t.Fatal("stale script started execution")
	}
	digest := seedRepositoryFile(t, h, "text-asset", []byte("sample text"))
	file := stepMap{"repositoryFileId": "text-asset", "repositoryFileSha256": digest, "targetPath": "/tmp/d27.txt", "user": "fileowner", "group": "filegroup", "mode": 416, "hosts": []string{"node-1"}}
	fileTpl := create("sendFile", file)
	job, queuedDigest := dispatch(fileTpl.ID, "sendfile")
	if job.Path != "/tmp/d27.txt" || queuedDigest != digest || job.User != "fileowner" || job.Group != "filegroup" || job.Mode != 416 {
		t.Fatal("file adapter values changed")
	}
	// A component keeps the same choice, and its steps still run after they are
	// copied into a template.
	part := stepMap{"name": "part", "code": "part", "steps": []stepMap{{"key": "send", "type": "sendFile", "name": "send", "config": file, "policy": stepMap{"timeoutSeconds": 37}}}}
	var comp deployapi.ComponentRecord
	h.API("POST", base+"/components", part, 201, &comp)
	var expanded deployapi.ComponentExpansion
	h.API("POST", base+"/components/"+comp.ID+"/expand", stepMap{"revision": comp.Revision}, 200, &expanded)
	var fromPart deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "from-part", "steps": expanded.Steps}, 201, &fromPart)
	if fromPart.Steps[0].SourceComponent == nil {
		t.Fatal("component origin lost")
	}
	if job, queuedDigest = dispatch(fromPart.ID, "sendfile"); job.Path != "/tmp/d27.txt" || queuedDigest != digest {
		t.Fatal("component file step changed")
	}
	// 没有执行账号或属主仍可下发。0000 和留空必须传给节点不同的权限。
	delete(file, "user")
	delete(file, "group")
	for _, tc := range []struct {
		specified bool
		want      uint32
	}{{false, 0600}, {true, 0}} {
		delete(file, "mode")
		if tc.specified {
			file["mode"] = tc.want
		}
		job, _ := dispatch(create("sendFile", file).ID, "sendfile")
		if job.Mode != tc.want || job.User != "" || job.Group != "" {
			t.Fatalf("mode=%04o want %04o", job.Mode, tc.want)
		}
	}
	file["repositoryFileSha256"] = strings.Repeat("0", 64)
	part["code"], part["name"] = "stale", "stale"
	badStep(t, h, "POST", base+"/components", part, "steps[0].config.repositoryFileId")
}

func TestD27ComponentDisabledAndRoundTripPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	// Disabled drafts may be incomplete, but their supplied parameters still have to be representable.
	for i, params := range []any{nil, stepMap{"ARG": nil}, stepMap{"LANG": "value"}, stepMap{"ARG": true}} {
		bad := stepMap{"type": "script", "disable": true, "config": stepMap{"params": params}}
		badStep(t, h, "POST", base+"/templates", stepMap{"name": fmt.Sprintf("off-%d", i), "steps": []stepMap{bad}}, "steps[0].config.params")
	}
	var reg struct{ ID string }
	h.API("POST", "/api/v1/environments/"+h.EnvID+"/ops/scripts", stepMap{"scriptName": "sample", "type": "shell", "uploadId": h.UploadScript("echo sample")}, 201, &reg)
	disabled := stepMap{"key": "off", "type": "script", "name": "disabled", "disable": true, "config": stepMap{"scriptId": reg.ID}}
	var tpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{"name": "off", "steps": []stepMap{disabled}}, 201, &tpl)
	h.API("PUT", base+"/templates/"+tpl.ID, stepMap{"name": "rename"}, 200, nil)
	var read deployapi.TemplateRecord
	h.API("GET", base+"/templates/"+tpl.ID, nil, 200, &read)
	if len(read.Steps) != 1 || !read.Steps[0].Disable || read.Steps[0].Config["scriptId"] != reg.ID {
		t.Fatal("disabled fields lost")
	}
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": tpl.ID}, "steps")
	comp := stepMap{"name": "component", "code": "example-component", "disabled": true, "steps": []stepMap{disabled, {"type": "script", "name": "selected", "config": stepMap{"scriptId": reg.ID, "execUser": "svc", "hosts": "${nodes}"}}}}
	h.API("POST", base+"/components", comp, 201, nil)
	var list struct{ Items []deployapi.ComponentRecord }
	h.API("GET", base+"/components", nil, 200, &list)
	if len(list.Items) != 1 || !list.Items[0].Disabled || len(list.Items[0].Steps) != 2 || !list.Items[0].Steps[0].Disable || list.Items[0].Steps[1].Config["hosts"] != "${nodes}" {
		t.Fatal("component lost fields")
	}
	badStep(t, h, "POST", base+"/templates", stepMap{"name": comp["name"], "steps": comp["steps"]}, "steps[1].config.hosts")
}

func TestTemplatePreviewCrossEnvironmentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const root = "/api/v1/environments/"
	source, target := root+h.EnvID, root+"main"
	register := func(env, user string) string {
		t.Helper()
		var reg struct{ ID string }
		h.API("POST", root+env+"/ops/scripts", stepMap{"scriptName": "setup-db", "type": "shell", "uploadId": h.UploadScriptTo(env, "echo setup"), "executeUser": user}, 201, &reg)
		return reg.ID
	}
	original, local := register(h.EnvID, "installer"), register("main", "other")
	cfg := stepMap{"scriptId": original, "execUser": "installer", "hosts": []string{"db-1"}}
	var tpl deployapi.TemplateRecord
	h.API("POST", source+"/deploy/templates", stepMap{"name": "database", "steps": []stepMap{{"type": "script", "name": "setup", "config": cfg}}}, 201, &tpl)
	var file json.RawMessage
	h.API("GET", source+"/deploy/templates/"+tpl.ID+"/export", nil, 200, &file)
	var draft deployapi.TemplatePreview
	before := versionState(t, h)
	dest := target + "/deploy/templates"
	h.API("POST", dest+"/preview", file, 200, &draft)
	if len(draft.Issues) != 1 || draft.Issues[0].Field != "steps[0].config.scriptId" || len(draft.Template.Steps) != 1 || draft.Template.Steps[0].Config["scriptId"] != original {
		t.Fatalf("expected unresolved source script, got %+v", draft)
	}
	badStep(t, h, "POST", dest, draft.Template, "steps[0].config.scriptId")
	c := draft.Template.Steps[0].Config
	c["scriptId"] = local
	badStep(t, h, "POST", dest, draft.Template, "steps[0].config.execUser")
	unchangedVersions(t, h, before)
	c["execUser"] = "other"
	var saved deployapi.TemplateRecord
	h.API("POST", dest, draft.Template, 201, &saved)
	if saved.ID == tpl.ID || saved.Steps[0].Config["scriptId"] != local || saved.Steps[0].Config["scriptDigest"] != tpl.Steps[0].Config["scriptDigest"] {
		t.Fatal("explicit target selection lost")
	}
}

// The graph, stack and every group member use the keys that saving filled in.
func TestD27DefaultStepKeysPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	first := stepMap{"type": "startStep", "name": "hold", "policy": stepMap{"startAfterSeconds": 600}}
	skip := stepMap{"type": "startStep", "name": "skip", "disable": true, "dependsOn": []string{"step-1"}}
	last := stepMap{"type": "startStep", "name": "next", "key": "s1", "dependsOn": []string{"step-2"}}
	doc := stepMap{"name": "default keys", "steps": []stepMap{first, skip, last}}
	var saved deployapi.TemplateRecord
	h.API("POST", base+"/templates", previewTemplate(t, h, stepMap{"formatVersion": 1, "template": doc}), 201, &saved)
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
	var group deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "scoped keys", "members": []stepMap{
		{"key": "a", "templateId": saved.ID}, {"key": "b", "templateId": saved.ID, "dependsOn": []string{"a"}},
	}}, 201, &group)
	runGroup := base + "/stacks"
	check := func(url string, body stepMap, keys []string) {
		t.Helper()
		var stack deployapi.StackRecord
		h.API("POST", url, body, 202, &stack)
		run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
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
	check(base+"/stacks", stepMap{"templateId": saved.ID}, []string{"step-1", "s1"})
	check(runGroup, stepMap{"templateKind": "group", "templateId": group.ID}, []string{"a:step-1", "a:s1", "b:step-1", "b:s1"})
	// A user key equal to a generated key is a duplicate.
	last["key"] = "step-1"
	last["dependsOn"] = []string{"missing"}
	badStep(t, h, "POST", base+"/templates", doc, "steps[2].key", "steps[2].dependsOn[0]")
}

// With a directory the content is stored on disk, as large uploads are.
func seedRepositoryFile(t *testing.T, h *sampleproduct.ClusterHarness, id string, body []byte) string {
	t.Helper()
	return testkit.SeedArtifact(t, h.DB, testkit.Artifact{ID: id, Env: h.EnvID, Filename: id + ".txt", Content: body})
}

func candidatePage(t *testing.T, h *sampleproduct.ClusterHarness, path string) software.SoftwareFileCandidates {
	t.Helper()
	r := h.DoRaw("GET", path, nil, nil)
	defer r.Body.Close()
	raw, err := io.ReadAll(r.Body)
	if r.StatusCode != 200 || err != nil || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("list status %d", r.StatusCode)
	}
	for _, marker := range []string{"private-marker", "storageLocation", "metadata", "createdBy", "body", "projectId", "appId"} {
		if bytes.Contains(raw, []byte(marker)) {
			t.Fatal("unexpected file data", marker)
		}
	}
	var out software.SoftwareFileCandidates
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&out) != nil || out.Items == nil {
		t.Fatal("missing items or unexpected response fields")
	}
	if out.NextCursor == "" && bytes.Contains(raw, []byte("nextCursor")) {
		t.Fatal("dangling last cursor")
	}
	return out
}

func repositoryConfig(id, digest string) stepMap {
	return stepMap{"repositoryFileId": id, "repositoryFileSha256": digest, "targetPath": "/opt/demo/note.txt", "hosts": []string{"demo"}}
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
	db := h.DB
	body := []byte("内容\nprivate-marker")
	sum := seedRepositoryFile(t, h, "repo-1", body)
	seedRepositoryFile(t, h, "repo-2", body)
	long := seedRepositoryFile(t, h, "repo-3", []byte("a"+strings.Repeat("字", 40000)))
	seedRepositoryFile(t, h, "nul", []byte{1, 0})
	seedRepositoryFile(t, h, "package", append([]byte("PK\x03\x04\x00"), body...))
	seedRepositoryFile(t, h, "latin", []byte{0xff})
	seedRepositoryFile(t, h, "bad id", body)
	testkit.SeedArtifact(t, db, testkit.Artifact{ID: "other-env", Env: "main", Content: body})
	seedRepositoryFile(t, h, "bad/name", body)
	rows := candidatePage(t, h, path).Items
	var names []string
	for _, row := range rows {
		names = append(names, row.ID)
	}
	if !slices.Equal(names, []string{"latin", "nul", "package", "repo-1", "repo-2", "repo-3"}) {
		t.Fatalf("unexpected file list %v", names)
	}
	first := candidatePage(t, h, path+"?q=repo&limit=1")
	if len(first.Items) != 1 || first.Items[0].ID != "repo-1" || first.Items[0].Software != "repo-1" || first.Items[0].Version != "1.0" ||
		first.Items[0].SHA256 != sum || first.Items[0].SizeBytes != int64(len(body)) || first.NextCursor == "" {
		t.Fatal("first page, digest or size")
	}
	cursor := url.QueryEscape(first.NextCursor)
	next := candidatePage(t, h, path+"?q=repo&limit=2&cursor="+cursor)
	if len(next.Items) != 2 || next.NextCursor != "" || next.Items[0].ID != "repo-2" || next.Items[1].ID != "repo-3" || next.Items[0].SHA256 != sum || next.Items[1].SHA256 != long {
		t.Fatal("invalid row, digest or incomplete page")
	}
	if got := candidatePage(t, h, path+"?q=REPO-2.TXT").Items; len(got) != 1 || got[0].Name != "repo-2.txt" {
		t.Fatal("filename query")
	}
	if len(candidatePage(t, h, path+"?q=%25").Items) != 0 {
		t.Fatal("wildcard search")
	}
	dispatch := "/api/v1/environments/" + h.EnvID + "/ops/file-dispatch/repository-files"
	var ops software.SoftwareFileCandidates
	configHTTP(t, h, "GET", dispatch+"?q=repo&limit=1", nil, 200, &ops, nil)
	if len(ops.Items) != 1 || ops.Items[0] != first.Items[0] || ops.NextCursor == "" || ops.NextCursor == first.NextCursor {
		t.Fatal("两个入口应返回相同文件，游标按入口隔离")
	}
	configHTTP(t, h, "GET", dispatch+"?q=repo&cursor="+cursor, nil, 400, nil, nil)
	for _, bad := range []string{"?q=other&cursor=" + cursor, "?limit=201", "?q=%00", "?cursor=bad",
		"?q=repo&cursor=" + url.QueryEscape(ops.NextCursor), "?before=" + cursor, "?cursor=+", "?pageSize=1", "?page=2", "?unknown=1"} {
		var e httpx.ErrorEnvelope
		configHTTP(t, h, "GET", path+bad, nil, 400, &e, nil)
		if e.Error.Code != httpx.ErrCodeBadRequest || e.Error.Details["field"] == nil {
			t.Fatal("query field missing")
		}
	}
}

func TestRepositorySaveReopenPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h) + "/templates"
	sum := seedRepositoryFile(t, h, "repo-1", []byte("private-marker"))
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
		if len(cfg) != 4 || cfg["execUser"] != nil || cfg["repositoryFileId"] != "repo-1" || cfg["repositoryFileSha256"] != sum {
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
	for _, endpoint := range []string{path + "/save-as", base} {
		var copy deployapi.TemplateRecord
		var in any = stepMap{"name": "copy"}
		if endpoint == base {
			in = previewTemplate(t, h, stepMap{"formatVersion": 1, "template": tpl})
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
	writeFixture(t, h.DB, `UPDATE artifact_files SET sha256=repeat('b',64) WHERE id=(SELECT file_id FROM software_artifacts WHERE id='repo-1')`)
	for _, tc := range []struct {
		method, url string
		body        any
	}{
		{"POST", base, tpl}, {"PUT", path, stepMap{"description": "no"}},
		{"POST", path + "/save-as", stepMap{"name": "no"}}, {"POST", path + "/versions", stepMap{"version": "three"}},
	} {
		badStep(t, h, tc.method, tc.url, tc.body, "steps[0].config.repositoryFileId")
		unchangedVersions(t, h, before)
	}
	var stored bool
	if err := h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM deploy_template_versions v WHERE v::text LIKE '%private-marker%')`).Scan(&stored); err != nil || stored {
		t.Fatal("unexpected storage data in template", err)
	}
}

func TestRepositorySourceFieldsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	sum := seedRepositoryFile(t, h, "saved", []byte("private-marker"))
	before := versionState(t, h)
	const field = "steps[0].config.repositoryFileId"
	for _, k := range []string{"filePath", "kittingFile", "content", "storageLocation", "repositoryFileContent"} {
		t.Run(k, func(t *testing.T) {
			cfg := repositoryConfig("saved", sum)
			cfg[k] = ""
			badStep(t, h, "POST", base+"/templates", repositoryTemplate(cfg), "steps[0].config."+k)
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
	for _, step := range []stepMap{
		{"type": "sendFile", "name": "wrong", "disable": true, "config": repositoryConfig("absent", sum)},
		{"type": "sendFile", "name": "wrong", "disable": true, "config": stepMap{"repositoryFileId": nil, "repositoryFileSha256": sum}},
		{"type": "sqlTool", "name": "wrong", "disable": true, "config": good},
		{"type": "sendFile", "name": "wrong", "config": repositoryConfig("saved", strings.Repeat("0", 64))},
	} {
		badStep(t, h, "POST", base+"/templates", stepMap{"name": "invalid", "steps": []stepMap{step}}, field)
	}
	unchangedVersions(t, h, before)

}

func TestRepositoryScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	member, role := configUser(t, h)
	base := configURL(h)
	path := base + "/software-files/candidates"
	otherPath := configURL(&other) + "/software-files/candidates"
	sum := seedRepositoryFile(t, h, "double", []byte("private-marker"))
	seedRepositoryFile(t, h, "extra", []byte("ok"))
	otherSum := seedRepositoryFile(t, &other, "double", []byte("not the first file"))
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
	var preview deployapi.TemplatePreview
	other.API("POST", configURL(&other)+"/templates/preview", stepMap{"formatVersion": 1, "template": tpl}, 200, &preview)
	if len(preview.Issues) != 1 || preview.Issues[0].Field != "steps[0].config.repositoryFileId" {
		t.Fatal("expected missing repository file", preview.Issues)
	}
	badStep(t, &other, "POST", configURL(&other)+"/templates", preview.Template, "steps[0].config.repositoryFileId")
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
		{"POST", base + "/templates", tpl}, {"PUT", saved, tpl},
		{"POST", saved + "/save-as", stepMap{"name": "no"}}, {"POST", saved + "/versions", stepMap{"version": "next"}},
	} {
		configHTTP(t, member, tc.method, tc.path, tc.body, 403, nil, nil)
	}
	configHTTP(t, h, "DELETE", role, nil, 200, nil, nil)
	configHTTP(t, member, "GET", path, nil, 404, nil, nil)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	configHTTP(t, &guest, "GET", path, nil, 401, nil, nil)
	writeFixture(t, h.DB, `ALTER TABLE software_artifacts RENAME TO unavailable_repo_fixture`)
	for _, method := range []string{"GET", "POST"} {
		endpoint, body := path, stepMap(nil)
		if method == "POST" {
			endpoint, body = base+"/templates", tpl
		}
		raw := configHTTP(t, h, method, endpoint, body, 500, nil, nil)
		if !bytes.Contains(raw, []byte("INTERNAL_ERROR")) || bytes.Contains(raw, []byte("software_artifacts")) || bytes.Contains(raw, []byte("private-marker")) {
			t.Fatal("database error exposed")
		}
	}
	unchangedVersions(t, h, before)
}

func TestRepositoryLargeBinaryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	body := bytes.Repeat([]byte{0xff}, (32<<20)+1)
	sum := seedRepositoryFile(t, h, "allowed", body)
	page := candidatePage(t, h, configURL(h)+"/software-files/candidates")
	if len(page.Items) != 1 || page.Items[0].ID != "allowed" || page.Items[0].SizeBytes != int64(len(body)) {
		t.Fatal("large binary unavailable")
	}
	configSave(t, h, repositoryTemplate(repositoryConfig("allowed", sum)))
}

func TestRepositoryCandidatesContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const route = "/environments/{environment}/deploy/software-files/candidates"
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	offline, specs := app.CollectOpenAPIWithSpecs()
	n := 0
	for _, spec := range specs {
		if spec.Pattern == route {
			n++
			if spec.Method != "GET" || spec.Permission != "deploy.template:write" || spec.Scope != httpx.ScopeEnvironment || spec.Request != nil || spec.Response == nil {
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
	if len(props) != 7 || props["sizeBytes"].(stepMap)["type"] != "integer" || props["platform"] == nil {
		t.Fatal("unexpected projection")
	}
}

// The stored file can change while a version edit is queued behind another writer.
func TestRepositoryRechecksAfterLockPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	sum := seedRepositoryFile(t, h, "queued", []byte("original"))
	id := configSave(t, h, repositoryTemplate(repositoryConfig("queued", sum)))
	before := versionState(t, h)
	db := h.DB
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := contract.LockModelWrites(t.Context(), tx, h.EnvID); err != nil {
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
	if _, err = tx.Exec(`UPDATE artifact_files SET sha256=repeat('a',64) WHERE id=(SELECT file_id FROM software_artifacts WHERE id='queued')`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 422 {
		t.Fatalf("stale edit returned %d", code)
	}
	unchangedVersions(t, h, before)
}

// TestScriptParamsDualNodePostgres verifies the values of script parameters:
//   - config.params may refer to declared template parameters
//   - legal values reach BOTH target hiops-agent nodes (actual execution & received env vars)
//   - illegal values, undeclared/malformed/nested/sensitive refs, run-group sibling sensitive overrides,
//     and param_rules mismatches are rejected with 422 before creating any stack or run
//   - literal values stay intact.
func TestScriptParamsDualNodePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	db := h.DB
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
printf 'MARKER=%%s\nTAG=%%s\nENABLED=%%s\nLIT=%%s\nHOSTS=%%s\nHOST=%%s\nOPTION=%%s\n' "$SP608_MARKER" "$TAG" "$ENABLED" "$LITERAL" "$TARGET_LIST" "$HIOPS_HOST" "$OPTION" > %q/"$HIOPS_HOST".out
`, outDir)
	paramRules := map[string]string{
		"SP608_MARKER": "^[A-Za-z0-9_-]+$",
		"TAG":          "^env-[a-z0-9_-]+$",
		"ENABLED":      "^(?:true|false)$",
		"LITERAL":      "^[A-Za-z0-9_$-]+$",
		"TARGET_LIST":  "^[A-Za-z0-9._,-]+$",
		"HIOPS_HOST":   "^[A-Za-z0-9._-]+$",
		"OPTION":       ".*",
	}
	var reg struct {
		ID     string `json:"id"`
		SHA256 string `json:"sha256"`
	}
	h.API("POST", env+"/ops/scripts", stepMap{
		"scriptName":  "dual",
		"type":        "shell",
		"uploadId":    h.UploadScript(scriptBody),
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
		if err := db.QueryRow(`SELECT count(*) FROM ops_node_script_sync WHERE environment_id=$1 AND node_name IN ($2,$3) AND synced_digests @> jsonb_build_array($4::text)`,
			h.EnvID, node1, node2, reg.SHA256).Scan(&synced); err == nil && synced == 2 {
			break
		}
		if time.Now().After(syncDeadline) {
			t.Fatal("timed out waiting for both hiops-agent nodes to sync dual script")
		}
		time.Sleep(150 * time.Millisecond)
	}

	declaredParams := []stepMap{
		{"key": "TARGET_HOSTS", "type": "host", "required": true},
		{"key": "SP608_MARKER", "type": "string", "required": true},
		{"key": "ENV_TAG", "type": "string", "defaultValue": "prod"},
		{"key": "FLAG", "type": "bool", "defaultValue": "true"},
		{"key": "OPT_TEXT", "type": "string", "required": false},
		{"key": "SECRET_VAL", "type": "string", "sensitive": true},
	}

	params := func(marker, literal string) map[string]string {
		return map[string]string{"SP608_MARKER": marker, "TAG": "env-${ENV_TAG}", "ENABLED": "${FLAG}", "LITERAL": literal, "TARGET_LIST": "${TARGET_HOSTS}", "OPTION": "${OPT_TEXT}"}
	}
	template := func(name string, values map[string]string) stepMap {
		return stepMap{"name": name, "parameters": declaredParams, "steps": []stepMap{{
			"key": "run", "type": "script", "name": "双节点参数替换",
			"config": stepMap{"scriptId": reg.ID, "execUser": execUser, "hosts": "${TARGET_HOSTS}", "params": values},
		}}}
	}

	// 1) Rejections when a template is saved.
	for name, marker := range map[string]string{
		"undeclared-var":               "${NO_SUCH_VAR}",
		"sensitive-var":                "${SECRET_VAL}",
		"malformed-empty-var":          "${}",
		"malformed-unclosed-var":       "${SP608_MARKER",
		"malformed-space-var":          "${bad key}",
		"nested-var":                   "${a${ENV_TAG}}",
		"deployment-func":              "get_attr(a,b)",
		"literal-violates-param-rules": "bad value with space!",
	} {
		t.Run("save-reject/"+name, func(t *testing.T) {
			badStep(t, h, "POST", base+"/templates", template("bad-"+name, params(marker, "keep-literal")), "steps[0].config.params.SP608_MARKER")
		})
	}

	// 2) A template whose values refer to its parameters.
	var tpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", template("script-params", params("${SP608_MARKER}", "keep-$PLAIN")), 201, &tpl)

	// 3) Stack-time rejections: illegal values failing param_rules, nested "${...}" runtime injection,
	//    control chars, >2048 bytes, omitted optional var, missing required script param, and run-group sibling sensitive override.
	runsBefore := func() int {
		var n int
		if err := h.DB.QueryRow(`SELECT count(*) FROM exec_runs WHERE environment_id=$1`, h.EnvID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}()

	for _, tc := range []struct {
		name   string
		params stepMap
	}{
		{"regex-mismatch", stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "bad value!"}},
		{"nested-var-injection", stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "${ENV_TAG}"}},
		{"newline-injection", stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "ok\nline2"}},
		{"too-long", stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": strings.Repeat("a", 2049)}},
	} {
		t.Run("stack-reject/"+tc.name, func(t *testing.T) {
			badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": tpl.ID, "parameters": tc.params}, "steps[0].config.params.SP608_MARKER")
		})
	}

	// Optional referenced template param omitted at stack creation -> 422.
	var optTpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", template("optional-ref", params("${OPT_TEXT}", "keep-$PLAIN")), 201, &optTpl)
	badStep(t, h, "POST", base+"/stacks", stepMap{
		"templateId": optTpl.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "unused"},
	}, "steps[0].config.params.SP608_MARKER")

	// Missing registered required param_rules key at stack creation -> 422 before creating a stack.
	var missingRuleTpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", template("missing-rule-key", map[string]string{"SP608_MARKER": "${SP608_MARKER}"}), 201, &missingRuleTpl)
	badStep(t, h, "POST", base+"/stacks", stepMap{
		"templateId": missingRuleTpl.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "SP608_OK"},
	}, "steps[0].config.params.TAG", "steps[0].config.params.ENABLED", "steps[0].config.params.LITERAL", "steps[0].config.params.TARGET_LIST")

	// Run-group sibling sensitive declaration MUST block substitution into another member's script params!
	var sensitiveSibling deployapi.TemplateRecord
	h.API("POST", base+"/templates", stepMap{
		"name":       "sensitive-sibling",
		"parameters": []stepMap{{"key": "SP608_MARKER", "type": "string", "sensitive": true}},
		"steps":      []stepMap{{"key": "noop", "type": "startStep", "name": "control"}},
	}, 201, &sensitiveSibling)
	var sensGroup deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{
		"name": "sensitive-group",
		"members": []stepMap{
			{"templateId": sensitiveSibling.ID, "key": "m1"},
			{"templateId": tpl.ID, "key": "m2", "dependsOn": []string{"m1"}},
		},
	}, 201, &sensGroup)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateKind": "group", "templateId": sensGroup.ID,
		"parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "SP608_A1_DUAL_OK"},
	}, "members[1].steps[0].config.params.SP608_MARKER")

	var runsAfterRejects int
	if err := h.DB.QueryRow(`SELECT count(*) FROM exec_runs WHERE environment_id=$1`, h.EnvID).Scan(&runsAfterRejects); err != nil {
		t.Fatal(err)
	}
	if runsAfterRejects != runsBefore {
		t.Fatalf("rejected stack creations created runs: before=%d after=%d", runsBefore, runsAfterRejects)
	}

	partial := params("${SP608_MARKER}", "keep-literal")
	partial["OPTION"] = "path-${OPT_TEXT}"
	var partialTpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", template("partial-optional", partial), 201, &partialTpl)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": partialTpl.ID, "parameters": stepMap{"TARGET_HOSTS": []string{node1, node2}, "SP608_MARKER": "ok"}}, "steps[0].config.params.OPTION")

	// 4) Both nodes run the script with the values.
	for _, tc := range []struct {
		name   string
		marker string
		tag    string
		flag   bool
		option string
	}{
		{"first", "SP608_A1_DUAL_OK", "stage1", true, ""},
		{"second", "SP608_B2_DUAL_OK", "stage2", false, "custom"},
	} {
		t.Run("dual-node-exec/"+tc.name, func(t *testing.T) {
			for _, n := range []string{node1, node2} {
				_ = os.Remove(filepath.Join(outDir, n+".out"))
			}
			var stack deployapi.StackRecord
			h.API("POST", base+"/stacks", stepMap{
				"templateId": tpl.ID,
				"parameters": stepMap{
					"TARGET_HOSTS": []string{node1, node2},
					"SP608_MARKER": tc.marker,
					"ENV_TAG":      tc.tag,
					"FLAG":         tc.flag,
					"OPT_TEXT":     tc.option,
				},
			}, 202, &stack)
			if stack.ExecutionRunID == "" {
				t.Fatalf("missing executionRunId for %s", tc.name)
			}

			// Verify execution step input received exact expanded params (no raw "${...}").
			run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, stack.ExecutionRunID)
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
				stepIn.Params["OPTION"] != tc.option ||
				stepIn.Params["ENABLED"] != fmt.Sprintf("%t", tc.flag) ||
				stepIn.Params["LITERAL"] != "keep-$PLAIN" ||
				stepIn.Params["TARGET_LIST"] != node1+","+node2 {
				t.Fatalf("unexpected expanded step input for %s: %+v", tc.name, stepIn)
			}

			// Advance execution kernel until BOTH real hiops-agent nodes execute and report completion.
			deadline := time.Now().Add(20 * time.Second)
			var final deployapi.StackRecord
			for {
				_, _ = h.Server.Execution.AdvanceRun(t.Context(), stack.ExecutionRunID)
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
				want := fmt.Sprintf("MARKER=%s\nTAG=env-%s\nENABLED=%t\nLIT=keep-$PLAIN\nHOSTS=%s,%s\nHOST=%s\nOPTION=%s\n",
					tc.marker, tc.tag, tc.flag, node1, node2, host, tc.option)
				if string(raw) != want {
					t.Fatalf("node %s received wrong params:\ngot:\n%s\nwant:\n%s", host, string(raw), want)
				}
			}
		})
	}
}
