package hostaction_test

import (
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/deploy/hostaction"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
)

func TestD27InputGuard(t *testing.T) {
	for _, test := range []struct {
		kind, field, value string
		valid              bool
	}{
		{"copyFile", "destPath", "/etc/.", false}, {"deleteFile", "filePath", "/usr//", false},
		{"uncompress", "destPath", "/srv/../data", false}, {"uncompress", "filePath", "relative", false},
		{"sedProfile", "filePath", "/etc", false}, {"updatePermissions", "filePath", "/", false},
		{"copyFile", "destPath", "/" + strings.Repeat("a", 511), true}, {"copyFile", "destPath", "/" + strings.Repeat("a", 512), false},
		{"deleteFile", "filePath", "${dir}/cache", true}, {"copyFile", "destPath", "${bad}", false},
		{"deleteFile", "filePath", "${absent}", false}, {"deleteFile", "filePath", "${nested}", false},
		{"sedProfile", "oldStr", "x\ny", false}, {"sedProfile", "newStr", "", true},
		{"updatePermissions", "mode", "0750", true}, {"updatePermissions", "mode", "777", true}, {"updatePermissions", "mode", "00777", false}, {"updatePermissions", "mode", "0780", false},
		{"updatePermissions", "owner", "root", false}, {"updatePermissions", "owner", "app:root", false}, {"updatePermissions", "owner", "app:group", true},
		{"addGroup", "gid", "0", false}, {"addGroup", "gid", "65535", true}, {"addGroup", "gid", "65536", false}, {"addGroup", "gid", "+42", false},
		{"delUser", "userName", "Root", false}, {"delGroup", "groupName", "root", false}, {"addUser", "userName", "_app", true}, {"addUser", "userName", "2user", false},
		{"updateUser", "userName", strings.Repeat("a", 33), false}, {"addUser", "password", "****", false}, {"addUser", "password", "a\nb", false},
	} {
		var cfg map[string]any
		for _, a := range actions() {
			if a["type"] == test.kind {
				raw, _ := json.Marshal(a["config"])
				if json.Unmarshal(raw, &cfg) != nil {
					t.Fatal("fixture")
				}
			}
		}
		dest := cfg
		if rows, ok := cfg["fileParams"].([]any); ok {
			dest = rows[0].(map[string]any)
		}
		dest[test.field] = test.value
		passed := true
		hostaction.Input(test.kind, cfg, false, func(k string) (string, bool) {
			v, ok := map[string]string{"dir": "/srv", "bad": "/etc", "nested": "${dir}"}[k]
			return v, ok
		}, func(k, msg string) { passed = false })
		if passed != test.valid {
			t.Errorf("%s %s want valid %t", test.kind, test.field, test.valid)
		}
	}
}

func TestD27RegistrationGuard(t *testing.T) {
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, execution.TemplateStepAdapter{})
	for _, a := range hoststep.Definitions() {
		impl, ok := reg.Get(a.Type)
		if !ok || impl.(interface {
			Descriptor() execution.ExecutorDescriptor
		}).Descriptor().Implemented || impl.Validate(t.Context(), json.RawMessage(`{}`)) == nil {
			t.Error("no adapter", a.Type)
		}
		if _, err := impl.ExpandTargets(t.Context(), execution.ExpandRequest{RunInputs: json.RawMessage(`{"hosts":["fallback"]}`)}); err == nil {
			t.Error("fallback", a.Type)
		}
	}
	for _, typ := range []string{"fileOps", "userOps"} {
		if _, ok := reg.Get(typ); ok {
			t.Fatal("aggregate registered")
		}
	}
}

func (f *fixture) count(q string, want int) {
	f.t.Helper()
	var n int
	if err := f.db.QueryRow(q).Scan(&n); err != nil || n != want {
		f.t.Fatalf("count got %d want %d %v", n, want, err)
	}
}
func TestD27ValidationPostgres(t *testing.T) {
	f := setup(t, true)
	for _, typ := range []string{"", "unsupported", "fileOps", "userOps", "common"} {
		f.api("", "POST", "templates", doc{"name": "invalid", "steps": []doc{{"name": "bad", "type": typ}}}, 422)
	}
	v := f.api("", "POST", "templates", doc{"name": "draft", "steps": []doc{}}, 201)
	f.api("", "POST", "stacks", doc{"templateId": v["id"]}, 422)
	for _, bad := range []doc{
		{"script": "private"}, {"scriptParams": []doc{}}, {"exportParams": []string{"key"}}, {"v1HostCredential": "opaque"}, {"passwordSet": true}, {"password": "****"}, {"userName": "Root"}, {"execUser": ""}, {"hosts": []string{"a", "a"}},
	} {
		a := actions()[6]
		for k, val := range bad {
			a["config"].(doc)[k] = val
		}
		f.api("", "POST", "templates", doc{"name": "unsafe", "steps": []doc{a}}, 422)
	}
	f.api("", "POST", "components", doc{"name": "component", "code": "x", "steps": actions()[6:7]}, 422)
	a := actions()[6]
	saved := f.api("", "POST", "templates", doc{"name": "user", "version": "v1", "steps": []doc{a}}, 201)
	path := "templates/" + saved["id"].(string)
	for _, field := range []string{"hosts", "userName", "execUser", "key", "passwordSet", "password"} {
		st := f.api("", "GET", path, nil, 200)["steps"].([]any)[0].(map[string]any)
		c := st["config"].(map[string]any)
		switch field {
		case "hosts":
			c[field] = []string{"node-b"}
		case "key":
			st[field] = "changed"
		case "passwordSet":
			delete(c, field)
		default:
			c[field] = "other"
		}
		f.api("", "PUT", path, doc{"steps": []any{st}, "baseVersion": "v1", "expectedRevision": saved["revision"]}, 422)
	}
	f.api("", "POST", "templates/import", doc{"formatVersion": 2, "template": saved}, 422)
	f.api("", "PUT", path, doc{"steps": saved["steps"], "baseVersion": "v1", "expectedRevision": "stale"}, 409)
	if f.api("", "GET", path, nil, 200)["revision"] != saved["revision"] {
		t.Fatal("failed edit changed original")
	}
	f.api("", "PUT", path, doc{"steps": []doc{a}, "baseVersion": "v1", "expectedRevision": saved["revision"]}, 200)
	f.count("SELECT count(*) FROM exec_runs", 0)
	t.Log("evidence zero-step draft cannot execute, unsupported and injected attributes, credential marker changes, component, copy/import and stale save rejected")
}

func TestD27CompatibilityPostgres(t *testing.T) {
	f := setup(t, true)
	f.register(actions()[:1])
	old := doc{"stepType": "copyFile", "stepName": "legacy", "hostInfos": "${nodes}", "executeUser": "runner", "fileParams": []doc{{"sourcePath": "${dir}/a", "targetPath": "${dir}/b"}}}
	defs := []doc{{"type": "host", "key": "nodes"}, {"type": "string", "key": "dir"}}
	f.api("", "POST", "templates", doc{"name": "undeclared", "steps": []doc{old}}, 422)
	item := f.api("", "POST", "templates/import", doc{"formatVersion": 2, "template": doc{"name": "example", "version": "1", "steps": []doc{old}, "parameters": defs}}, 201)
	path := "templates/" + item["id"].(string)
	read := f.api("", "GET", path, nil, 200)
	st := read["steps"].([]any)[0].(map[string]any)
	if st["type"] != "copyFile" || st["config"].(map[string]any)["execUser"] != "runner" {
		t.Fatal("legacy read")
	}
	f.api("", "PUT", path, doc{"steps": read["steps"], "expectedRevision": read["revision"]}, 200)
	for _, p := range []string{"/srv/../demo", "relative", "${dir}", "/bad\npath"} {
		f.api("", "POST", "stacks", doc{"templateId": item["id"], "templateVersion": "1", "parameters": doc{"nodes": []string{"node-a", "node-b"}, "dir": p}}, 422)
	}
	old["fileParams"] = []doc{{"srcPath": "/srv/demo/a", "destPath": "/etc/."}}
	res := f.api("", "POST", "templates/import", doc{"formatVersion": 2, "template": doc{"name": "flat", "steps": []doc{old}, "parameters": defs}}, 422)
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), "steps[0].fileParams[0].destPath") {
		t.Fatal("wrong flat path")
	}
	f.count("SELECT count(*) FROM exec_runs", 0)
	f.api("", "POST", "stacks", doc{"templateId": item["id"], "templateVersion": "1", "parameters": doc{"nodes": []string{"node-a", "node-b"}, "dir": "/srv/demo"}}, 202)
	f.count("SELECT count(*) FROM ops_basic_targets WHERE status='queued'", 2)
	// A directly persisted legacy password has no server-bound sealed owner.
	f.sql(`INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','legacy-user',jsonb_build_object('appId','main','amName','legacy-user','amVersion','1','steps',jsonb_build_array(jsonb_build_object('stepType','addUser','stepName','old','execUser','runner','hosts',jsonb_build_array('node-a'),'userName','app','password',$1::text))))`, secret)
	f.api("", "GET", "templates/legacy-user", nil, 200)
	f.api("", "GET", "templates/legacy-user/export", nil, 200)
	f.api("", "POST", "stacks", doc{"templateId": "legacy-user"}, 422)
	t.Log("evidence old flat aliases roundtrip, declared path and host references resolved before admission, old plaintext hidden and cannot run")
}

func TestD27DriftPostgres(t *testing.T) {
	f := setup(t, true)
	list := actions()[:2]
	f.register(list)
	tpl := f.api("", "POST", "templates", doc{"name": "drift", "steps": list}, 201)
	in := doc{"templateId": tpl["id"]}
	for _, pair := range [][2]string{
		{"UPDATE ops_scripts SET execute_user='changed' WHERE script_name='act-0'", "UPDATE ops_scripts SET execute_user='runner' WHERE script_name='act-0'"},
		{"UPDATE ops_scripts SET script_status='revoked' WHERE script_name='act-0'", "UPDATE ops_scripts SET script_status='approved' WHERE script_name='act-0'"},
		{"UPDATE ops_scripts SET registry_revision=9999 WHERE script_name='act-0'", "UPDATE ops_scripts SET registry_revision=2 WHERE script_name='act-0'"},
		{"UPDATE ops_node_script_sync SET synced_digests='[]' WHERE node_name='node-b'", "UPDATE ops_node_script_sync SET synced_digests=(SELECT synced_digests FROM ops_node_script_sync WHERE node_name='node-a')"},
		{"UPDATE node_agents SET disabled_at=now() WHERE name='node-b'", "UPDATE node_agents SET disabled_at=NULL WHERE name='node-b'"},
		{"UPDATE node_agents SET last_seen=now()+interval '10 min' WHERE name='node-b'", "UPDATE node_agents SET last_seen=now() WHERE name='node-b'"},
		{"UPDATE node_agents SET retired_at=now() WHERE name='node-b'", "UPDATE node_agents SET retired_at=NULL WHERE name='node-b'"},
	} {
		f.sql(pair[0])
		f.api("", "POST", "stacks", in, 422)
		f.sql(pair[1])
	}
	f.count("SELECT count(*) FROM exec_runs", 0)
	ack := f.api("", "POST", "stacks", in, 202)
	for _, h := range []string{"node-a", "node-b"} {
		w := f.claim(h)
		if w == nil {
			t.Fatal("first action")
		}
		f.receipt(h, w, true)
	}
	f.sql("UPDATE ops_scripts SET execute_user='changed' WHERE script_name='act-1'")
	for range 3 {
		f.advance(ack["executionRunId"].(string))
	}
	f.count("SELECT count(*) FROM ops_basic_jobs", 2)
	f.count("SELECT count(*) FROM exec_targets WHERE status='failed'", 2)
	t.Log("evidence partial sync, wrong user, revoked, revision ahead, retired or disabled node: no run; second-step account drift rejected without dispatch")
}

func TestD27AuthorizationPostgres(t *testing.T) {
	f := setup(t, true)
	list := actions()[6:7]
	f.register(list)
	tpl := f.api("", "POST", "templates", doc{"name": "user", "steps": list}, 201)
	st := f.api("", "POST", "stacks", doc{"templateId": tpl["id"]}, 202)
	host := "node-a"
	work := f.claim(host)
	if work == nil {
		t.Fatal("expected simulated work")
	}
	f.receipt(host, work, true)
	f.sql("UPDATE iam_users SET is_admin=false WHERE id='initial-admin'")
	f.sql("DELETE FROM iam_memberships WHERE user_id='initial-admin'")
	if f.claim("node-b") != nil {
		t.Fatal("revoked actor received work")
	}
	f.advance(st["executionRunId"].(string))
	f.count("SELECT count(*) FROM exec_targets WHERE status='failed'", 1)
	f.count("SELECT count(*) FROM ops_basic_targets WHERE lease_hash IS NOT NULL", 1)
	f.api("", "POST", "stacks", doc{"templateId": tpl["id"]}, 404)
	f.sql("INSERT INTO iam_memberships(environment_id,user_id,role,level) VALUES('main','initial-admin','viewer','read')")
	f.api("", "POST", "stacks", doc{"templateId": tpl["id"]}, 403)
	f.count("SELECT count(*) FROM exec_runs", 1)
	t.Log("evidence original principal revoked after dispatch, second claim denied without lease, no second run")
}

func TestD27ProductionPostgres(t *testing.T) {
	f := setup(t, true)
	list := actions()[:1]
	f.register(list)
	tpl := f.api("", "POST", "templates", doc{"name": "production", "version": "1", "steps": list}, 201)
	group := f.api("", "POST", "run-groups", doc{"name": "group", "members": []doc{{"key": "app", "templateId": tpl["id"], "templateVersion": "1"}}}, 201)
	path := "run-groups/" + group["id"].(string) + "/execute"
	f.sql("UPDATE env_environments SET environment_class='production' WHERE id='main'")
	var name string
	if err := f.db.QueryRow("SELECT name FROM env_environments WHERE id='main'").Scan(&name); err != nil {
		t.Fatal(err)
	}
	f.api("", "POST", "stacks", doc{"templateId": tpl["id"]}, 422)
	f.api("", "POST", path, doc{"confirmEnvironment": "other"}, 422)
	f.count("SELECT count(*) FROM exec_runs", 0)
	st := f.api("", "POST", path, doc{"confirmEnvironment": name}, 202)
	for _, host := range []string{"node-a", "node-b"} {
		work := f.claim(host)
		if work == nil {
			t.Fatal("group action")
		}
		f.receipt(host, work, true)
	}
	f.advance(st["executionRunId"].(string))
	f.count("SELECT count(*) FROM exec_targets WHERE status='succeeded'", 2)
	t.Log("evidence production stack and run group require name, confirmed pinned member dispatched two targets")
}

func TestD27MixedPostgres(t *testing.T) {
	f := setup(t, true)
	list := actions()[:1]
	f.register(list)
	v := f.api("", "POST", "templates", doc{"name": "mixed", "steps": list}, 201)
	st := f.api("", "POST", "stacks", doc{"templateId": v["id"]}, 202)
	run := st["executionRunId"].(string)
	path := "stacks/" + st["id"].(string)
	work := f.claim("node-a")
	if work == nil {
		t.Fatal("no claim")
	}
	f.receipt("node-a", work, true)
	// No lease or validated receipt exists on B. A state string alone must
	// not become a successful target, even if the message resembles a receipt.
	f.sql(`UPDATE ops_basic_targets SET status='success',finished_at=now(),receipt='{"success":true,"message":"主机操作已完成"}' WHERE node_name='node-b'`)
	f.advance(run)
	checkMixed(t, f.api("", "GET", path, nil, 200))
	f.sql("UPDATE ops_scripts SET execute_user='changed' WHERE script_name='act-0'")
	f.api("", "POST", path+"/actions/retry", doc{"rationale": "check"}, 422)
	f.count("SELECT count(*) FROM ops_basic_targets", 2)
	f.sql("UPDATE ops_scripts SET execute_user='runner' WHERE script_name='act-0'")
	f.api("", "POST", path+"/actions/retry", doc{"rationale": "check"}, 200)
	work = f.claim("node-b")
	if work == nil || f.claim("node-a") != nil {
		t.Fatal("retry target mismatch")
	}
	f.receipt("node-b", work, true)
	f.advance(run)
	f.count("SELECT count(*) FROM exec_runs WHERE status='succeeded'", 1)
	f.count("SELECT count(*) FROM exec_attempts", 3)
	// The old attempt cannot replace the retry or make its result ambiguous.
	f.sql(`UPDATE ops_basic_targets SET status='fail' WHERE node_name='node-b' AND lease_hash IS NULL`)
	if f.api("", "GET", path, nil, 200)["status"] != "succeeded" {
		t.Fatal("old result overwrote retry")
	}
	f.count("SELECT count(*) FROM exec_targets WHERE status='succeeded'", 2)
	t.Log("evidence unleased synthetic success rejected, account drift denies retry, recovery retried only failed target on original run")
}

func TestD27BindingPostgres(t *testing.T) {
	f := setup(t, true)
	list := actions()[6:7]
	f.register(list)
	tpl := f.api("", "POST", "templates", doc{"name": "binding", "steps": list}, 201)
	for i, q := range []string{
		`UPDATE exec_runs SET inputs_json=jsonb_set(inputs_json,'{templateRevision}','"other"') WHERE id=$1`,
		`UPDATE ops_basic_jobs SET parameters=jsonb_set(parameters,'{user}','"other"') WHERE job IN (SELECT job_oid FROM ops_jobs WHERE four_name=$1)`,
		`UPDATE exec_steps SET input_json=jsonb_set(input_json,'{sealed}','"YWJj"') WHERE run_id=$1`,
	} {
		st := f.api("", "POST", "stacks", doc{"templateId": tpl["id"]}, 202)
		run := st["executionRunId"].(string)
		f.sql(q, run)
		for _, host := range []string{"node-a", "node-b"} {
			if f.claim(host) != nil {
				t.Fatal("unbound claim", i)
			}
		}
		f.advance(run)
		f.count("SELECT count(*) FROM ops_basic_targets WHERE lease_hash IS NOT NULL", 0)
		f.count("SELECT count(*) FROM exec_runs WHERE status='failed'", i+1)
	}
	st := f.api("", "POST", "stacks", doc{"templateId": tpl["id"]}, 202)
	run := st["executionRunId"].(string)
	f.sql("UPDATE exec_targets SET status='unconfirmed' WHERE run_id=$1", run)
	if _, err := f.server.ExecutionService().ConfirmSucceeded(t.Context(), "main", run, execution.ResolutionInput{ActorID: "initial-admin", Rationale: "synthetic"}); err == nil {
		t.Fatal("manual success without receipt")
	}
	f.count("SELECT count(*) FROM exec_targets WHERE status='succeeded'", 0)
	t.Log("evidence different version, queued user and changed ciphertext denied, no success without bound receipt")
}
