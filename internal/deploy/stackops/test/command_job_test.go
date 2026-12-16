package stackops_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/stack"
	"hiops/internal/exec"
	"hiops/internal/ops"
)

const command301 = oldURL + "/commands/restart"
const run301 = command301 + "/run"
const jobs301 = command301 + "/jobs/"
const template301 = `{"templateVersion":"v1","commands":[{"id":"restart-301","commandName":"restart","scriptId":"script-demo","paramMappings":{"zone":"PRIVATE_MARK","port":"${port}"},"timeoutSeconds":60,"execUser":"runner"}]}`

// Stop at the dispatch boundary. The only target rows are synthetic, in
// isolated test tables with neither a worker nor a transport attached.
func jobFixture301(t *testing.T, channel exec.Channel) *fixture {
	return jobFixtureTimeout301(t, channel, 60)
}
func jobFixtureTimeout301(t *testing.T, channel exec.Channel, timeout int) *fixture {
	t.Helper()
	f := setup(t)
	seed(t, f.db, `UPDATE deploy_stack_entries SET payload=payload||'{"port":"8123","runUser":"member"}';
    ALTER TABLE iam_memberships ADD role text DEFAULT 'operator';
    CREATE TABLE config_dictionaries(namespace text,parent_code text,ext_value1 text,value text,code text,order_num int,dic_id int,name text);
    ALTER TABLE ops_jobs ADD job_name text,ADD job_group text,ADD status text,ADD content text,ADD timeout int,ADD apply_type int,ADD last_updated_by text,ADD created_date timestamp,ADD last_updated_date timestamp,ADD start_time timestamp;
    ALTER TABLE ops_basic_jobs ADD payload bytea,ADD size_bytes bigint,ADD digest text,ADD deadline timestamptz;
    ALTER TABLE ops_basic_targets ADD task text,ADD finished_at timestamptz;
    CREATE TABLE ops_job_logs(id text,job_oid text,running_log text,created_date timestamp,created_by text);
    CREATE TABLE ops_tasks(id text,job_oid text,task_type text);
    CREATE TABLE ops_task_hosts(task_oid text,host_name text);
    CREATE TABLE node_basic_salt_ops(target text,app_id text,asset_id text,grant_id text,master_id int,master_revision int,minion_id text,script_digest text,kind text);
    CREATE TABLE node_salt_masters(id int,revision int,endpoint text);
    CREATE TABLE node_salt_minion_bindings(app_id text,asset_id text,grant_id text,master_id int,minion_id text,host_name text,host_ip text);
    CREATE TABLE cmdb_instances(kind text,id text,payload jsonb);`)
	if channel == exec.ChannelSalt {
		seed(t, f.db, `DELETE FROM node_agents WHERE id='node-1';
       INSERT INTO node_salt_masters VALUES(4,9,'https://master.invalid');
       INSERT INTO node_salt_minion_bindings VALUES('app-demo','asset-1','grant',4,'minion','host-1','192.0.2.1');
       INSERT INTO cmdb_instances VALUES('cmdb_host_t','asset-1','{"appid":"app-demo","host_name":"host-1","host_innerip":"192.0.2.1","pip":"4"}')`)
	}
	f.svc.ResolveStackParamMapping = func(doc map[string]any, m map[string]string) map[string]string {
		return stack.ResolveStackParamMappings(doc, m)
	}
	f.svc.DispatchStackTargets = func(ctx context.Context, tx *sql.Tx, env, app, actor, job, kind string, in ops.BasicJobInput, work agentproto.OperationWork, allowSalt bool) ([]exec.Receipt, error) {
		if env != "main" || app != "app-demo" || actor != "operator" || kind != "runscript" || len(in.Servers) != 1 || in.Servers[0].HostName != "host-1" || in.Servers[0].Address != "192.0.2.1" || !allowSalt || work.User != "runner" || work.Timeout != timeout || work.Parameters["zone"] != "PRIVATE_MARK" || work.Parameters["port"] != "8123" {
			return nil, errors.New("unexpected plan")
		}
		f.calls.Add(1)
		target := "target-" + job
		if _, err := tx.ExecContext(ctx, "INSERT INTO ops_tasks VALUES($1,$2,'runscript')", target, job); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO ops_task_hosts VALUES($1,'host-1')", target); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,transport,status)
       VALUES($1,$2,$1,CASE WHEN $3='agent' THEN 'node-1' END,'host-1','192.0.2.1','site','fixture',$3,'queued')`, target, job, string(channel)); err != nil {
			return nil, err
		}
		if channel == exec.ChannelSalt {
			if _, err := tx.ExecContext(ctx, `INSERT INTO node_basic_salt_ops VALUES($1,'app-demo','asset-1','grant',4,9,'minion',$2,'runscript')`, target, work.ScriptDigest); err != nil {
				return nil, err
			}
		}
		return []exec.Receipt{{JobID: job, TargetID: target, HostID: map[exec.Channel]string{exec.ChannelAgent: "node-1", exec.ChannelSalt: "asset-1"}[channel], HostName: "host-1", Address: "192.0.2.1", Channel: channel, Status: "queued", Message: "PRIVATE_MARK", Outputs: map[string]string{"private": "PRIVATE_MARK"}}}, nil
	}
	f.expect(t, "PUT", cfgURL, template301, 200)
	seed(t, f.db, "UPDATE deploy_template_stack_commands SET timeout_seconds=$1", timeout)
	return f
}

func (f *fixture) finish301(t *testing.T, job, status, receipt string) {
	t.Helper()
	seed(t, f.db, "UPDATE ops_basic_targets SET status=$2,receipt=$3::jsonb,finished_at=clock_timestamp() WHERE job=$1", job, status, receipt)
}
func TestStackCommand301ReadPostgres(t *testing.T) {
	for _, channel := range []exec.Channel{exec.ChannelAgent, exec.ChannelSalt} {
		t.Run(string(channel), func(t *testing.T) {
			f := jobFixture301(t, channel)
			ack := f.expect(t, "POST", run301, "{}", 200)
			job := ack["jobId"].(string)
			rec := ack["receipt"].(map[string]any)
			if len(rec) != 5 || rec["channel"] != string(channel) || rec["jobId"] != job || rec["hostName"] != "host-1" || rec["status"] != "queued" {
				t.Fatal("unsafe receipt")
			}
			var ok bool
			if err := f.db.QueryRow(`SELECT o.content='{}' AND j.parameters#>>'{parameters,zone}'='PRIVATE_MARK' AND
        j.parameters#>>'{parameters,port}'='8123' AND j.parameters->>'user'='runner' AND j.payload=convert_to('SYNTHETIC','UTF8')
        AND j.fingerprint LIKE 'stack-cmd-v1/stack-old/'||j.job||'/%'
        FROM ops_jobs o JOIN ops_basic_jobs j ON j.job=o.job_oid WHERE j.job=$1`, job).Scan(&ok); err != nil || !ok {
				t.Fatal("public or private projection", err)
			}
			first := f.read(t, jobs301+job)
			if first["status"] != "queued" || first["targetId"] != rec["targetId"] || first["commandId"] != "restart-301" || first["finishedAt"] != nil {
				t.Fatal("queued view")
			}
			f.finish301(t, job, "success", `{"success":true,"message":"PRIVATE_MARK"}`)
			v := f.read(t, jobs301+job)
			raw, _ := json.Marshal(v)
			if v["status"] != "success" || v["finishedAt"] == nil || v["stackId"] != "stack-old" || v["templateVersion"] != "v1" || v["hostName"] != "host-1" || v["jobId"] != job || v["channel"] != string(channel) || strings.Contains(string(raw), "message") || len(v) != 11 || f.calls.Load() != 1 {
				t.Fatal("terminal view")
			}
		})
	}
	t.Log("evidence command mapping and runner retained for Agent and Salt synthetic targets, public content empty, five receipt keys and matching terminal target, no raw messages")
}

func TestStackCommand301ResultsPostgres(t *testing.T) {
	f := jobFixture301(t, exec.ChannelAgent)
	for _, tc := range []struct{ status, receipt, want string }{
		{"fail", `{"success":false,"message":"PRIVATE_MARK"}`, "fail"},
		{"canceled", `{"success":false,"canceled":true,"message":"PRIVATE_MARK"}`, "canceled"},
		{"success", `{"success":false,"message":"PRIVATE_MARK"}`, "unknown"},
		{"success", `{"message":"PRIVATE_MARK"}`, "unknown"},
	} {
		job := f.expect(t, "POST", run301, "{}", 200)["jobId"].(string)
		f.finish301(t, job, tc.status, tc.receipt)
		got := f.read(t, jobs301+job)
		if got["status"] != tc.want || (got["finishedAt"] == nil) != (tc.want == "unknown") || got["exitCode"] != nil {
			t.Fatal("unsupported terminal facts", tc.want)
		}
	}
	fast := jobFixtureTimeout301(t, exec.ChannelAgent, 1)
	job := fast.expect(t, "POST", run301, "{}", 200)["jobId"].(string)
	limit := time.Now().Add(4 * time.Second)
	for fast.read(t, jobs301+job)["status"] != "timeout" {
		if time.Now().After(limit) {
			t.Fatal("did not expire")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if fast.calls.Load() != 1 || fast.read(t, jobs301+job)["finishedAt"] != nil {
		t.Fatal("reissued command or artificial timestamp")
	}
	t.Log("evidence fail and canceled verified, unsupported receipt unknown, deadline timeout without made-up finish or repeated submission")
}

func TestStackCommand301OwnershipPostgres(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"prior-fingerprint", `UPDATE ops_basic_jobs SET fingerprint='stack-cmd-v1/stack-old/'||job WHERE requester='operator'`},
		{"wrong-app", `UPDATE ops_jobs SET appid='other' WHERE created_by='operator'`},
		{"wrong-target", `UPDATE ops_basic_targets SET node_name='host-2' WHERE id LIKE 'target-%'`},
		{"other-node", `UPDATE ops_basic_targets SET node_id='node-2' WHERE id LIKE 'target-%'`},
		{"another-target", `INSERT INTO ops_basic_targets SELECT * FROM ops_basic_targets WHERE id LIKE 'target-%'`},
		{"moved-task", `UPDATE ops_tasks SET job_oid='another'`},
		{"other-mapping", `UPDATE deploy_template_stack_commands SET param_mappings='{}'`},
		{"renamed", `UPDATE deploy_template_stack_commands SET command_name='other'`},
		{"other-account", `UPDATE deploy_template_stack_commands SET exec_user='other'`},
		{"new-revision", `UPDATE ops_scripts SET registry_revision=8`},
		{"approval-lost", `UPDATE ops_scripts SET script_status='revoked'`},
		{"moved-stack", `UPDATE deploy_stack_entries SET payload=payload||'{"port":"8111"}'`},
		{"other-version", `UPDATE deploy_templates SET payload=payload||'{"version":"v2"}';
           UPDATE deploy_stack_groups SET payload=payload||'{"amVersion":"v2"}';
           UPDATE deploy_template_stack_commands SET template_version='v2'`},
		{"binding-gone", `UPDATE deploy_stack_groups SET payload=payload-'amVersion'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := jobFixture301(t, exec.ChannelAgent)
			id := f.expect(t, "POST", run301, "{}", 200)["jobId"].(string)
			seed(t, f.db, tc.change)
			f.expect(t, "GET", jobs301+id, "", 404)
			if f.calls.Load() != 1 {
				t.Fatal("unexpected resubmission")
			}
		})
	}
	f := jobFixture301(t, exec.ChannelAgent)
	id := f.expect(t, "POST", run301, "{}", 200)["jobId"].(string)
	// A second member with the very same host and port must not match by name.
	seed(t, f.db, `INSERT INTO deploy_stack_entries SELECT 'other',payload||'{"stackId":"other"}' FROM deploy_stack_entries;
      UPDATE deploy_stack_groups SET payload=payload||'{"appStackId":["stack-old","other"]}'`)
	f.expect(t, "GET", strings.Replace(jobs301, "main", "other", 1)+id, "", 403)
	seed(t, f.db, "INSERT INTO iam_memberships(project_id,user_id,level) VALUES('other','operator','read')")
	for _, path := range []string{strings.Replace(jobs301, "stack-old", "other", 1), strings.Replace(jobs301, "main", "other", 1), strings.Replace(jobs301, "restart", "other", 1)} {
		f.expect(t, "GET", path+id, "", 404)
	}
	f.expect(t, "GET", jobs301+"invalid", "", 400)
	f.actor = "reader"
	f.read(t, jobs301+id)
	f.expect(t, "POST", run301, "{}", 403)
	seed(t, f.db, "DELETE FROM iam_memberships WHERE user_id='reader'")
	f.expect(t, "GET", jobs301+id, "", 403)
	f.actor = "operator"
	seed(t, f.db, "UPDATE env_environments SET environment_class='production'")
	f.expect(t, "POST", run301, "{}", 422)
	f.expect(t, "POST", run301, `{"confirmEnvironment":"Main"}{}`, 400)
	f.expect(t, "POST", run301, `{"confirmEnvironment":"Main"}`, 200)
	seed(t, f.db, "UPDATE ops_scripts SET script_status='revoked'")
	f.expect(t, "POST", run301, `{"confirmEnvironment":"Main"}`, 422)
	if f.calls.Load() != 2 {
		t.Fatal("authorization bypass")
	}
	t.Log("evidence other stack on same host, wrong command or environment, empty proof, version, task, authorization, account and approval changes rejected")
}

func TestStackCommand301TargetRollbackPostgres(t *testing.T) {
	f := jobFixture301(t, exec.ChannelAgent)
	prior := f.svc.DispatchStackTargets
	f.svc.DispatchStackTargets = func(ctx context.Context, tx *sql.Tx, env, app, actor, job, kind string, in ops.BasicJobInput, work agentproto.OperationWork, allowSalt bool) ([]exec.Receipt, error) {
		rows, err := prior(ctx, tx, env, app, actor, job, kind, in, work, allowSalt)
		if err == nil {
			rows[0].TargetID = "different"
		}
		return rows, err
	}
	f.expect(t, "POST", run301, "{}", 409)
	var pending int
	if err := f.db.QueryRow(`SELECT (SELECT count(*) FROM ops_jobs WHERE created_by='operator')+
      (SELECT count(*) FROM ops_basic_jobs WHERE requester='operator')+
      (SELECT count(*) FROM ops_basic_targets WHERE id LIKE 'target-%')+
      (SELECT count(*) FROM ops_job_logs)`).Scan(&pending); err != nil || pending != 0 {
		t.Fatal("unowned admission survived rollback", err)
	}
	t.Log("evidence mismatched target acknowledgement 409 with all synthetic command inserts rolled back")
}

func TestStackCommand301SaltOnlyPostgres(t *testing.T) {
	f := jobFixture301(t, exec.ChannelSalt)
	f.expect(t, "PUT", cfgURL, strings.TrimSuffix(template301, "}")+","+strings.TrimPrefix(one, "{"), 200)
	v := f.read(t, oldURL)
	target := v["commandTarget"].(map[string]any)
	if v["commandExecutionAvailable"] != true || len(target) != 3 || target["channel"] != "salt" || target["memberId"] != "stack-old" || target["hostName"] != "host-1" ||
		v["bindingState"] != "unverified" || len(v["members"].([]any)) != 0 || v["checkBinding"] != nil {
		t.Fatal("Salt target confused with check membership")
	}
	d := f.read(t, oldDetail)
	if len(d) != 6 || d["executionRunId"] != "" || d["templateVersion"] != "v1" {
		t.Fatal("invented run")
	}
	f.expect(t, "POST", oldURL+checkSuffix, "{}", 409)
	if f.calls.Load() != 0 {
		t.Fatal("check dispatched")
	}
	job := f.expect(t, "POST", run301, "{}", 200)["jobId"].(string)
	f.actor = "reader"
	if f.read(t, oldURL)["commandExecutionAvailable"] != false {
		t.Fatal("viewer granted entry")
	}
	f.expect(t, "GET", oldDetail, "", 404)
	f.expect(t, "POST", run301, "{}", 403)
	f.actor = "operator"
	seed(t, f.db, "UPDATE node_salt_minion_bindings SET grant_id='new'")
	f.expect(t, "GET", jobs301+job, "", 404)
	for _, tc := range []struct{ name, change string }{
		{"retired", `UPDATE cmdb_instances SET payload=payload||'{"lifecycle_status":"retired"}'`},
		{"agent-conflict", `INSERT INTO node_agents VALUES('conflict','main','HOST-1','192.0.2.31','site','fixture',NULL,NULL)`},
		{"ambiguity", `INSERT INTO cmdb_instances SELECT kind,'other',payload FROM cmdb_instances`},
		{"master", `UPDATE cmdb_instances SET payload=payload||'{"pip":"44"}'`},
		{"endpoint", `UPDATE node_salt_masters SET endpoint='https://master.invalid/?bad'`},
		{"grant", `DELETE FROM node_salt_minion_bindings`},
		{"registration", `UPDATE ops_scripts SET script_status='revoked'`},
		{"missing-version", `UPDATE deploy_stack_groups SET payload=payload-'amVersion'`},
		{"moved", `UPDATE node_salt_minion_bindings SET host_ip='192.0.2.2'`},
		{"maintenance", `UPDATE env_environments SET maintenance_readonly=true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := jobFixture301(t, exec.ChannelSalt)
			seed(t, g.db, tc.change)
			v := g.read(t, oldURL)
			if v["commandTarget"] != nil || v["commandExecutionAvailable"] != false || v["checkBinding"] != nil {
				t.Fatal("unproven Salt member")
			}
			g.expect(t, "GET", oldDetail, "", 404)
		})
	}
	t.Log("evidence Salt-only command entry, no Agent or check binding, check 409, read-only and displaced, ambiguous, revoked or retired targets denied")
}
