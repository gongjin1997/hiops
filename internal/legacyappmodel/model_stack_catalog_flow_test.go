package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"liveops/internal/legacysystem"
)

const catalogFixtureActor = "trusted-account"

type catalogFlowFixture struct {
	*runtimeStepFixture
	denied string
}

func newCatalogFlow(t *testing.T) *catalogFlowFixture {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + legacysystem.DictionarySchema); err != nil {
		t.Fatal(err)
	}
	f := &catalogFlowFixture{runtimeStepFixture: &runtimeStepFixture{t: t}}
	grant := func(_ context.Context, _ *sql.Tx, actor, route string, _ bool) (bool, error) {
		return actor == catalogFixtureActor && route != "" && route != f.denied, nil
	}
	sources := StorageSources{
		ParameterEnvironment: "env-catalog", ParameterApp: "owner", AuthorizeCSBStack: grant,
		CredentialKey: strings.Repeat("72", 32),
	}
	f.s = service{db: db, credentialKey: sources.CredentialKey, parameterEnvironment: sources.ParameterEnvironment,
		parameterApp: sources.ParameterApp, authorizeCSBStack: grant}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, sources)
	f.call = appDeployFixture(t, mux)
	return f
}

func catalogModelStep(name string) document {
	return document{"stepName": "登记运维堆栈", "stepType": catalogStepType, "groupId": "user-supplied",
		"groupName": name, "port": "8443", "workPath": "/srv/demo", "logPath": "/logs/demo",
		"runUser": "[userid]", "processRule": "fixture [appid]", "hostInfos": "${nodes}",
		"command": []document{{"name": "说明", "script": "catalog-display-only"}}}
}

func (f *catalogFlowFixture) post(path, app string, body document, code string) document {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.call("POST", path, app, string(raw), code)
}

func (f *catalogFlowFixture) model(name string, steps []document) string {
	f.t.Helper()
	return f.post(Prefix+"/save", "owner", document{
		"amName": name, "amVersion": "v1", "amType": "app", "share": "N", "steps": steps,
	}, "200").string("data")
}

func (f *catalogFlowFixture) submit(model, name string, hosts any, code string) string {
	f.t.Helper()
	source := document{"amId": model, "regions": "default", "timeOut": "600", "jobName": name}
	if hosts != nil {
		source["inputParams"] = []document{{"key": "nodes", "type": "hosts", "value": hosts}}
	}
	return f.post(DeployPrefix+"/deployApp", "owner", source, code).string("jobId")
}

func (f *catalogFlowFixture) count(query string, args ...any) int {
	f.t.Helper()
	var count int
	if err := f.s.db.QueryRow(query, args...).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

func (f *catalogFlowFixture) lookupGroup(model, app string) []document {
	f.t.Helper()
	return f.post(StackPrefix+"/queryGroup", app, document{"appModelId": model, "pageNum": 1, "pageSize": 20}, "200").objects("data")
}

func (f *catalogFlowFixture) members(group, app string) []document {
	f.t.Helper()
	return f.post(StackPrefix+"/queryStack", app, document{"groupId": group, "pageNum": 1, "pageSize": 20}, "200").objects("data")
}

func TestModelCreateStackAdmissionAndLocalAuthorityPostgres(t *testing.T) {
	f := newCatalogFlow(t)
	model := f.model("运维堆栈权限", []document{catalogModelStep("目录-[appid]"), {"stepName": "后继", "stepType": "startStep"}})
	hosts := []document{{"hostName": "one", "ip": "192.0.2.21", "password": "private-host-input"}, {"hostName": "two", "ip": "192.0.2.22"}}
	f.denied = StackPrefix + "/addGroup"
	f.submit(model, "denied", hosts, "201")
	if n := f.count("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1", modelJobFamily); n != 0 {
		t.Fatal("admission denial persisted an unowned job", n)
	}
	f.denied = ""
	job := f.submit(model, "accepted", hosts, "200")
	var task string
	if err := f.s.db.QueryRow("SELECT id FROM liveops_deployment_doc WHERE family=$1 AND payload->>'jobId'=$2 AND payload->>'taskType'=$3", taskFamily, job, catalogStepType).Scan(&task); err != nil {
		t.Fatal(err)
	}
	// A public status or execution body cannot change the private declaration
	// or turn an unexecuted local step into an already successful predecessor.
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload||'{"status":"success","execBody":{"disable":true,"groupName":"foreign"}}' WHERE family=$1 AND id=$2`, taskFamily, task); err != nil {
		t.Fatal(err)
	}
	f.denied = StackPrefix + "/addStack"
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	if f.state(job) == "success" || f.state(task) == "success" || len(f.lookupGroup(model, "owner")) != 0 {
		t.Fatal("revoked catalog writes produced a group or advanced the successor")
	}
	f.denied = ""
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	groups := f.lookupGroup(model, "owner")
	if f.state(job) != "success" || len(groups) != 1 || groups[0].string("groupName") != "目录-owner" || groups[0].string("groupId") == "user-supplied" {
		t.Fatal("catalog origin was not materialized", f.state(job), groups)
	}
	owned := groups[0]["appStackId"].([]any)
	if len(owned) != 1 || owned[0] != job {
		t.Fatal("catalog group lost model job")
	}
	groupID := groups[0].string("groupId")
	if len(f.lookupGroup(model, "other")) != 0 || len(f.members(groupID, "other")) != 0 {
		t.Fatal("catalog visible outside its app")
	}
	members := f.members(groupID, "owner")
	if len(members) != 2 {
		t.Fatal("expected both hosts", members)
	}
	for _, member := range members {
		commands := member.objects("command")
		if len(commands) != 2 || commands[1].string("name") != catalogStatusName || commands[1].string("builtin") != catalogStatusBuiltin {
			t.Fatal("original read did not return one default status action")
		}
		if member.string("runUser") != catalogFixtureActor || member.string("processRule") != "fixture owner" || member.string("port") != "8443" {
			t.Fatal("wrong source context", member)
		}
	}
	if f.count("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1", stackLogFamily) != 0 {
		t.Fatal("creating catalog records executed an operation")
	}
	if f.count(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'taskId'=$2 AND payload->>'status'='success' AND payload ? 'stackId'`, taskLogFamily, task) != 2 {
		t.Fatal("missing per-host successful catalog receipts")
	}
	if f.count(`SELECT count(*) FROM liveops_deployment_doc WHERE family=ANY(ARRAY[$1,$2,$3]) AND
 (strpos(payload::text,'private-host-input')>0 OR strpos(payload::text,'catalog-display-only')>0)`, taskFamily, taskLogFamily, modelJobFamily) != 0 {
		t.Fatal("private host or catalog definition leaked into public task history")
	}
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload||'{"status":"running"}' WHERE id IN ($1,$2)`, job, task); err != nil {
		t.Fatal(err)
	}
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	if f.state(job) != "success" || len(f.members(groupID, "owner")) != 2 || len(f.lookupGroup(model, "owner")) != 1 {
		t.Fatal("replayed task created additional records")
	}
}

func TestModelCreateStackMemberFailureAndDefaultPostgres(t *testing.T) {
	f := newCatalogFlow(t)
	run := func(label string, hosts any) (string, string) {
		step := catalogModelStep(label)
		if hosts == nil {
			delete(step, "hostInfos")
		}
		model := f.model("模型"+label, []document{step, {"stepName": "after", "stepType": "startStep"}})
		job := f.submit(model, label, hosts, "200")
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
		g := f.lookupGroup(model, "owner")
		if len(g) != 1 {
			t.Fatal("missing originating group", g)
		}
		return job, g[0].string("groupId")
	}
	seed, _ := run("seed", []document{{"hostName": "prior", "ip": "192.0.2.31"}})
	if f.state(seed) != "success" {
		t.Fatal("seed record failed")
	}
	job, group := run("partial", `[{"hostName":"duplicate","ip":"192.0.2.31"},{"hostName":"recorded","ip":"192.0.2.32"}]`)
	rows := f.members(group, "owner")
	if f.state(job) != "fail" || len(rows) != 1 || rows[0].string("hostName") != "recorded" {
		t.Fatal("partial per-host results lost", f.state(job), rows)
	}
	if f.count(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'jobId'=$2 AND payload->>'taskType'='startStep' AND payload->>'status'='success'`, taskFamily, job) != 0 {
		t.Fatal("successor bypassed host failure")
	}
	for _, status := range []string{"fail", "success"} {
		if f.count(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'jobId'=$2 AND payload->>'status'=$3`, taskLogFamily, job, status) != 1 {
			t.Fatal("missing distinct member outcome", status)
		}
	}
	job, group = run("defaults", nil)
	rows = f.members(group, "owner")
	if f.state(job) != "success" || len(rows) != 1 || rows[0].string("hostIp") != "default" {
		t.Fatal("missing original default host", f.state(job), rows)
	}
	edited := rows[0]
	edited["runUser"] = "catalog-reader"
	f.post(StackPrefix+"/addStack", "owner", edited, "200")
	restored := f.members(group, "owner")[0]
	if restored.string("hostIp") != "default" || restored.string("runUser") != "catalog-reader" ||
		restored.objects("command")[len(restored.objects("command"))-1].string("builtin") != catalogStatusBuiltin {
		t.Fatal("editing a model member lost its legacy host identity or status descriptor")
	}
	manual := document{"groupId": group, "hostName": "manual", "hostIp": "unregistered-alias", "port": "8444", "command": []document{}}
	f.post(StackPrefix+"/addStack", "owner", manual, "201")
}

func TestModelCreateStackTemplateValidation(t *testing.T) {
	for _, value := range []any{"1", "65535", float64(8080)} {
		step := catalogModelStep("组")
		step["port"] = value
		if err := validateStep(step); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []struct {
		key   string
		value any
	}{
		{"groupId", ""}, {"groupName", " "}, {"port", "0"}, {"port", "65536"}, {"port", "A"}, {"workPath", "relative"}, {"logPath", "/"}, {"command", nil}, {"command", []document{{"script": "label"}}},
	} {
		t.Run(fmt.Sprint(bad.key, bad.value), func(t *testing.T) {
			step := catalogModelStep("组")
			step[bad.key] = bad.value
			if err := validateStep(step); err == nil {
				t.Fatal("invalid template accepted")
			}
		})
	}
	step := catalogModelStep("组")
	step["command"] = []document{}
	if err := validateStep(step); err != nil {
		t.Fatal("empty command metadata list is valid", err)
	}
}

func TestModelCreateStackOriginalEntryPointsPostgres(t *testing.T) {
	for _, entry := range []string{"inline", "group", "common"} {
		t.Run(entry, func(t *testing.T) {
			f := newCatalogFlow(t)
			step := catalogModelStep("目录-" + entry)
			delete(step, "hostInfos")
			steps := []document{step, {"stepType": "startStep", "stepName": "end"}}
			var root, group string
			switch entry {
			case "inline":
				data, err := json.Marshal(document{"amId": "fixture-inline", "amName": "内联登记", "amVersion": "1", "amType": "app", "share": "N", "steps": steps})
				if err != nil {
					t.Fatal(err)
				}
				out := f.post(IACJobPrefix+"/template/deploy", "owner", document{"kittingVersion": "fixture", "modelFormat": "json", "model": string(data), "inputParams": document{}}, "200")
				root = objectField(out, "data").string("jobId")
			case "group":
				model := f.model("原运行组登记", steps)
				f.post(GroupPrefix+"/save", "owner", document{"groupName": "原运维运行组", "groupVersion": "1", "serviceName": "fixture", "microService": "application", "amMembers": []document{{"amId": model, "aliaName": "catalog"}}}, "200")
				definition := f.post(GroupPrefix+"/query", "owner", document{"groupName": "原运维运行组"}, "200").objects("data")[0]
				out := f.post(GroupPrefix+"/deploy", "owner", document{"groupId": definition.string("id"), "jobName": "登记", "timeout": 120}, "200")
				run := objectField(out, "data")
				group = run.string("id")
				if group == "" {
					group = run.string("jobId")
				}
				root = run.objects("groupMembers")[0].string("jobId")
			case "common":
				nested, err := json.Marshal(document{"steps": steps})
				if err != nil {
					t.Fatal(err)
				}
				model := f.model("嵌套登记", []document{{"stepType": "common", "stepName": "nested", "yamlString": string(nested)}, {"stepType": "startStep", "stepName": "after child"}})
				root = f.submit(model, "嵌套", nil, "200")
			}
			if root == "" {
				t.Fatal("missing original job")
			}
			for i := 0; i < 8 && (f.state(root) != "success" || group != "" && f.state(group) != "success"); i++ {
				if err := f.tick(); err != nil {
					t.Fatal(err)
				}
			}
			if f.state(root) != "success" || group != "" && f.state(group) != "success" {
				t.Fatal("graph did not complete", entry, f.state(root))
			}
			var owner, model, groupID string
			if err := f.s.db.QueryRow("SELECT payload->>'modelJobId',payload->>'appModelId',id FROM liveops_deployment_doc WHERE family=$1", stackGroupFamily).Scan(&owner, &model, &groupID); err != nil {
				t.Fatal(err)
			}
			if entry == "common" {
				if n := f.count(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'parentId'=$3`, modelJobFamily, owner, root); n != 1 {
					t.Fatal("group not bound to the actual nested child")
				}
			} else if owner != root {
				t.Fatal("group not bound to originating job")
			}
			groups := f.lookupGroup(model, "owner")
			members := f.members(groupID, "owner")
			if len(groups) != 1 || len(members) != 1 || members[0].string("hostIp") != "default" {
				t.Fatal("catalog readback differs", entry)
			}
		})
	}
}

func TestModelStackStatusOperationMetadata(t *testing.T) {
	for _, commands := range [][]document{
		{}, {{"name": "状态检查", "script": "discarded"}}, {{"name": "前置状态检查说明", "script": "unused"}, {"name": "说明", "script": "catalog-metadata"}},
	} {
		result, err := modelStackCommands(commands)
		if err != nil {
			t.Fatal(err)
		}
		last := len(result) - 1
		if last < 0 || result[last].string("name") != catalogStatusName || result[last].string("type") != "script" ||
			result[last].string("builtin") != catalogStatusBuiltin || result[last].string("script") != "" {
			t.Fatal("missing generated status operation", result)
		}
		for _, prior := range result[:last] {
			if strings.Contains(prior.string("name"), catalogStatusName) {
				t.Fatal("duplicate system operation")
			}
		}
		again, err := modelStackCommands(result)
		if err != nil || len(again) != len(result) {
			t.Fatal("repeated edit changed catalog operation count", again, err)
		}
	}
}

func TestModelCreateStackEnvironmentScriptRulePostgres(t *testing.T) {
	f := newCatalogFlow(t)
	if _, err := f.s.db.Exec(`INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_parent_code,dic_ext_value1)
VALUES ('script_risk_patterns','目录仿真规则','0','true'),('fixture_catalog_risk','部署规则','script_risk_patterns','^catalog-display-only$')`); err != nil {
		t.Fatal(err)
	}
	run := func(name string) (string, string) {
		step := catalogModelStep(name)
		delete(step, "hostInfos")
		model := f.model(name, []document{step, {"stepType": "startStep", "stepName": "after"}})
		job := f.submit(model, name, nil, "200")
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
		groups := f.lookupGroup(model, "owner")
		if len(groups) != 1 {
			t.Fatal("missing original group despite per-host check", groups)
		}
		return job, groups[0].string("groupId")
	}
	job, group := run("环境规则启用")
	if f.state(job) != "fail" || len(f.members(group, "owner")) != 0 || f.count(
		`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'jobId'=$2
 AND payload->>'status'='fail' AND strpos(payload::text,'部署规则')>0 AND strpos(payload::text,'catalog-display-only')=0`,
		taskLogFamily, job) != 1 {
		t.Fatal("original member risk check was not enforced")
	}
	if _, err := f.s.db.Exec("UPDATE sys_data_dictionary_t SET dic_ext_value1='false' WHERE dic_code='script_risk_patterns'"); err != nil {
		t.Fatal(err)
	}
	job, group = run("环境规则停用")
	if f.state(job) != "success" || len(f.members(group, "owner")) != 1 {
		t.Fatal("disabled dictionary policy did not take effect")
	}
}
