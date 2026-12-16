package model_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
)

func TestAppModelStackUnifiedOpsCommandsAndChecks(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(stack.StackOpsSchema + `
CREATE TABLE IF NOT EXISTS ops_scripts (
 id text PRIMARY KEY,
 appid text NOT NULL,
 script_name text NOT NULL DEFAULT '',
 type text NOT NULL DEFAULT 'shell',
 content text NOT NULL DEFAULT '',
 sha256 text NOT NULL DEFAULT '',
 script_status text DEFAULT 'approved',
 created_date timestamptz DEFAULT now()
);
INSERT INTO ops_scripts(id, appid, script_name, type, content, sha256, script_status) VALUES
 ('scr-restart', 'owner', '重启服务', 'shell', E'#!/bin/sh\necho restart $PORT\n', encode(sha256(convert_to(E'#!/bin/sh\necho restart $PORT\n','UTF8')),'hex'), 'approved'),
 ('scr-revoked', 'owner', '已撤销脚本', 'shell', E'#!/bin/sh\necho revoked\n', encode(sha256(convert_to(E'#!/bin/sh\necho revoked\n','UTF8')),'hex'), 'revoked');`); err != nil {
		t.Fatal(err)
	}

	var queueCount atomic.Int32
	var receivedParams map[string]string
	var lastChannel exec.Channel
	stateMap := map[string]contract.StackCommandStatus{}

	mux := http.NewServeMux()
	registerModelMuxWithSources(mux, db, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", "env")
			h.ServeHTTP(w, r)
		})
	}, nil, nil, contract.StorageSources{
		CheckManagedTargets: func(r *http.Request, hosts []string) (bool, error) {
			return contract.AppID(r) == "owner" && len(hosts) == 1 && (hosts[0] == "agent-host" || hosts[0] == "salt-host"), nil
		},
		StackCommandExec: contract.StackCommandBackend{
			Queue: func(_ context.Context, _ *sql.Tx, req contract.StackCommandRequest) (exec.Receipt, error) {
				queueCount.Add(1)
				if req.ExecUser != "operator" || req.TimeoutSec != 180 || req.ScriptID != "scr-restart" || req.App != "owner" || req.CommandName != "restart" {
					t.Fatal("unexpected stack command identity, account or timeout")
				}
				receivedParams = req.Parameters
				ch := exec.ChannelAgent
				if req.HostName == "salt-host" {
					ch = exec.ChannelSalt
				}
				lastChannel = ch
				stateMap[req.JobID] = contract.StackCommandStatus{
					Status:  "success",
					Channel: ch,
					Message: "unified-exec-ok:" + string(ch),
				}
				return exec.Receipt{
					HostName: req.HostName,
					Address:  req.Address,
					Channel:  ch,
					TargetID: "tgt-" + req.JobID,
					JobID:    req.JobID,
					Status:   "queued",
				}, nil
			},
			State: func(_ context.Context, _ *sql.Tx, jobID, _ string) (contract.StackCommandStatus, error) {
				return stateMap[jobID], nil
			},
		},
		StackCheckRunner: func(_ context.Context, _, _, _, host, _ string, checks []contract.StackOpsCheck) ([]observe.CheckResult, string, error) {
			out := make([]observe.CheckResult, len(checks))
			for i, chk := range checks {
				out[i] = observe.CheckResult{
					CheckName:  chk.Name,
					CheckType:  chk.CheckType,
					Executor:   observe.ExecutorNode,
					TargetHost: host,
					Attempt:    1,
					Verdict:    observe.VerdictPassed,
					Message:    "ok",
				}
			}
			return out, observe.VerdictPassed, nil
		},
	})
	call := appDeployFixture(t, mux)
	body := func(data contract.Document) string {
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	model := call("POST", contract.Prefix+"/save", "owner", body(contract.Document{
		"amName": "模板", "amVersion": "1", "amType": "app", "share": "N",
		"steps": []contract.Document{{"stepType": "startStep", "stepName": "继续"}},
	}), "200").String("data")

	// Save DB-backed template "堆栈运维" commands + service-check-typed status checks.
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Reject revoked script binding.
	if _, err := stack.SaveTemplateStackOpsTx(t.Context(), tx, "owner", model, "1", "actor", []contract.StackOpsCommand{
		{CommandName: "bad", ScriptID: "scr-revoked"},
	}, nil); err == nil {
		t.Fatal("expected revoked script binding to fail")
	}
	saved, err := stack.SaveTemplateStackOpsTx(t.Context(), tx, "owner", model, "1", "actor",
		[]contract.StackOpsCommand{{
			CommandName:    "restart",
			ScriptID:       "scr-restart",
			ParamMappings:  map[string]string{"PORT": "${port}", "MODE": "graceful"},
			TimeoutSeconds: 180,
		}},
		[]contract.StackOpsCheck{{
			Name:           "tcp-port",
			CheckType:      observe.CheckTypeTCP,
			Config:         observe.CheckConfig{Host: "127.0.0.1", Port: 443},
			TimeoutSeconds: 10,
		}},
	)
	if err != nil || len(saved.Commands) != 1 || len(saved.StatusChecks) != 1 {
		t.Fatalf("SaveTemplateStackOpsTx failed: cfg=%+v err=%v", saved, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	group := contract.ObjectField(call("POST", contract.StackPrefix+"/addGroup", "owner", body(contract.Document{
		"groupName": "堆栈", "appModelId": model, "amVersion": "1", "appStackId": []string{},
	}), "200"), "data")

	agentStack := call("POST", contract.StackPrefix+"/addStack", "owner", body(contract.Document{
		"hostName": "agent-host", "hostIp": "192.0.2.8", "port": "443", "runUser": "operator",
		"groupId": group.String("groupId"), "workPath": "/opt" + httpx.LegacyPrefix,
		"command": []contract.Document{{"name": "unregistered", "type": "script", "script": "echo nope"}},
	}), "200").String("data")
	saltStack := call("POST", contract.StackPrefix+"/addStack", "owner", body(contract.Document{
		"hostName": "salt-host", "hostIp": "192.0.2.9", "port": "8443", "runUser": "operator",
		"groupId": group.String("groupId"), "workPath": "/opt" + httpx.LegacyPrefix,
		"command": []contract.Document{},
	}), "200").String("data")

	const route = contract.StackPrefix + "/deployStack"
	var pinned int
	if err := db.QueryRow(`SELECT count(*) FROM deploy_stack_entries e JOIN deploy_stack_groups g ON g.id=e.payload->>'groupId'
       WHERE e.id IN ($1,$2) AND e.payload->>'amVersion'='1' AND g.payload->>'amVersion'='1'
       AND e.payload->>'appModelId'=$3 AND g.payload->>'appModelId'=$3`, agentStack, saltStack, model).Scan(&pinned); err != nil || pinned != 2 {
		t.Fatal("missing stored version", err)
	}
	// Keep an empty-version command present as a negative control.
	if _, err := db.Exec(`INSERT INTO deploy_template_stack_commands(id,app_id,template_id,template_version,command_name,script_id)
      VALUES('empty','owner',$1,'','restart','scr-restart')`, model); err != nil {
		t.Fatal(err)
	}
	deny := func() {
		t.Helper()
		call("POST", route, "owner", body(contract.Document{"stackId": agentStack, "exceType": "restart"}), "201")
		if queueCount.Load() != 0 {
			t.Fatal("unproven version reached the execution channel")
		}
	}
	change := func(query string, id string) {
		t.Helper()
		if _, err := db.Exec(query, id); err != nil {
			t.Fatal(err)
		}
	}
	change(`UPDATE deploy_stack_groups SET payload=payload-'amVersion' WHERE id=$1`, group.String("groupId"))
	change(`UPDATE deploy_stack_entries SET payload=payload-'amVersion' WHERE id=$1`, agentStack)
	deny()
	change(`UPDATE deploy_stack_groups SET payload=payload||'{"amVersion":"1"}' WHERE id=$1`, group.String("groupId"))
	change(`UPDATE deploy_stack_entries SET payload=payload||'{"amVersion":"other"}' WHERE id=$1`, agentStack)
	deny()
	change(`UPDATE deploy_stack_entries SET payload=payload||'{"amVersion":"1"}' WHERE id=$1`, agentStack)
	change(`UPDATE deploy_template_stack_commands SET template_version='2' WHERE template_id=$1 AND template_version='1'`, model)
	deny()
	change(`UPDATE deploy_template_stack_commands SET template_version='1' WHERE template_id=$1 AND template_version='2'`, model)
	// Foreign app or unregistered command rejected cleanly.
	call("POST", route, "outside", body(contract.Document{"stackId": agentStack, "exceType": "restart"}), "201")
	call("POST", route, "owner", body(contract.Document{"stackId": agentStack, "exceType": "unregistered"}), "201")
	if queueCount.Load() != 0 {
		t.Fatal("foreign or unregistered command was queued")
	}

	// Execute DB-configured command on Go Agent stack host.
	agentRun := call("POST", route, "owner", body(contract.Document{"stackId": agentStack, "exceType": "restart"}), "200")
	agentJobID := agentRun.String("jobId")
	if agentJobID == "" || lastChannel != exec.ChannelAgent || receivedParams["PORT"] != "443" || receivedParams["MODE"] != "graceful" {
		t.Fatalf("unexpected agent stack command run: %+v ch=%s params=%+v", agentRun, lastChannel, receivedParams)
	}
	// Querying stack log refreshes terminal receipt from unified backend.
	agentLogs := call("POST", contract.StackPrefix+"/queryStackLog", "owner", body(contract.Document{"stackId": agentStack, "stackLogId": agentJobID}), "200").Objects("data")
	if len(agentLogs) != 1 || agentLogs[0].String("status") != "success" || !strings.Contains(fmtJSON(agentLogs[0]), "unified-exec-ok:agent") {
		t.Fatalf("expected refreshed agent stack log, got %+v", agentLogs)
	}

	// Execute the same DB-configured command on Salt stack host (caller never specifies channel!).
	saltRun := call("POST", route, "owner", body(contract.Document{"stackId": saltStack, "exceType": "restart"}), "200")
	saltJobID := saltRun.String("jobId")
	if saltJobID == "" || lastChannel != exec.ChannelSalt || receivedParams["PORT"] != "8443" {
		t.Fatalf("unexpected salt stack command run: %+v ch=%s params=%+v", saltRun, lastChannel, receivedParams)
	}
	saltLogs := call("POST", contract.StackPrefix+"/queryStackLog", "owner", body(contract.Document{"stackId": saltStack, "stackLogId": saltJobID}), "200").Objects("data")
	if len(saltLogs) != 1 || saltLogs[0].String("status") != "success" || !strings.Contains(fmtJSON(saltLogs[0]), "unified-exec-ok:salt") {
		t.Fatalf("expected refreshed salt stack log, got %+v", saltLogs)
	}
	if queueCount.Load() != 2 {
		t.Fatal("unexpected queue count")
	}
	t.Log("evidence stack group and both members pinned to 1, empty fallback, missing version and conflict denied, both mapped accounts, Agent and Salt synthetic logs preserved")
}

func fmtJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
