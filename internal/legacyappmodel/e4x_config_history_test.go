package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// Exercise the actual worker and HTTP readback with the stored historical
// fields. No cloud, Salt, node worker or outbound URL is available.
func TestHistoricalE4xConfigReconcilesOwnedReceipts(t *testing.T) {
	ctx := t.Context()
	const order, app = "e4x-order", "owner"
	const cfg, host, edge, master = "config", "declared-edge", "192.0.2.11", "192.0.2.12"
	const phase = "requires-master-registration"
	allowed := func(context.Context, string) (bool, error) { return true, nil }
	blocked := func(context.Context, string) (bool, error) { return false, nil }
	insert := func(t *testing.T, db *sql.DB, family, id string, row document) {
		t.Helper()
		body, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", family, id, body); err != nil {
			t.Fatal(err)
		}
	}
	fixture := func(t *testing.T, db *sql.DB, addr string, variant string) {
		t.Helper()
		logs := []document{
			{"date": "2025-03-12 10:02:03", "type": "testPing_e4x_ec2", "logText": "testPing e4x机器正常!"},
			{"date": "2025-03-12 10:02:08", "type": "modify_e4x_ec2", "logText": "开始替换e4x机器nginx配置成功1!"},
		}
		agentNodes := []document{
			{"instanceId": "edge", "hostName": host, "address": edge, "nodeId": "edge-node", "workId": "edge-work", "phase": "ready"},
			{"instanceId": "master", "hostName": "declared-master", "address": addr, "nodeId": "master-node", "workId": "master-work", "phase": "ready"},
		}
		state, orderPhase, orderState := "success", e4xConfigPhase, "running"
		initPhase := "agent-confirmed"
		variants := []document{
			{"type": "e4x_ec2", "host_name": host, "password": "synthetic-private-fixture"},
			{"type": "master_ec2", "ip_address": addr},
		}
		switch variant {
		case "incomplete":
			logs = logs[:1]
		case "failure":
			state = "fail"
			logs[1]["logText"] = "开始替换e4x机器nginx配置失败!fixture"
		case "timeout":
			state = "timeout"
		case "contradiction":
			logs[1]["logText"] = "开始替换e4x机器nginx配置失败!fixture"
		case "wrong-host":
			variants[0]["host_name"] = "different-edge"
		case "wrong-master":
			variants[1]["ip_address"] = "192.0.2.63"
		case "stale":
			logs[1]["date"] = "2025-03-12 10:01:08"
		case "duplicate":
			logs = append(logs, logs[1])
		case "ambiguous-roles":
			variants = append(variants, variants[1])
		case "agent-unconfirmed":
			initPhase = ""
		case "already-paused":
			orderState = "stop"
		case "provider-unconfirmed":
			state = "running"
		}
		insert(t, db, resourceOrderFamily, order, document{"appId": app, "createBy": "trusted-account",
			"status": orderState, "providerPhase": orderPhase, "executor": environmentResourceExecutor,
			"historicalResourceOrder": true, "execLogs": logs})
		task := func(id, kind, stage, state string, position int, fields document) {
			for k, v := range (document{"appId": app, "executor": environmentResourceExecutor, "opsId": order, "taskType": kind,
				"status": state, "orderBy": position, "providerPhase": stage}) {
				fields[k] = v
			}
			insert(t, db, resourceTaskFamily, id, fields)
		}
		compute := func(id, role, name, ip string) {
			task(id, "createHedsEC2", "provisioned", "success", 1, document{"execBody": document{"modeType": role},
				"resources": []document{{"id": id, "host_name": name, "ip_address": ip, "providerPhase": "ready"}}})
		}
		compute("edge", "e4x", host, edge)
		compute("master", "master", "declared-master", addr)
		task("init", "initEnv", initPhase, "success", 2, document{"agentNodes": agentNodes})
		task(cfg, e4xConfigTask, "", state, 3, document{"macList": variants,
			"startDate": "2025-03-12 10:02:00", "endDate": "2025-03-12 10:02:10"})
		task("report", "reportMaster", "", "create", 4, document{})
		task("deployment", "deployApp", "", "create", 5, document{"execBody": document{"job_id": "linked-job"}})
	}
	read := func(t *testing.T, db *sql.DB, family, id string) document {
		t.Helper()
		var raw []byte
		if err := db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2", family, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		row, err := decodeDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	run := func(db *sql.DB, auth func(context.Context, string) (bool, error)) error {
		return ReconcileEnvironment(ctx, db, "fixture-environment", app, nil, StorageSources{}, auth, nil)
	}
	t.Run("isolated concurrent restart and safe API readback", func(t *testing.T) {
		first, second := modelDB(t), modelDB(t)
		fixture(t, first, master, "")
		fixture(t, second, "192.0.2.21", "wrong-master")
		if err := run(first, blocked); err != nil {
			t.Fatal(err)
		}
		if got := read(t, first, resourceOrderFamily, order).string("providerPhase"); got != e4xConfigPhase {
			t.Fatal(got)
		}
		// Reopening the worker against the same database does not rely on memory.
		if _, err := first.Exec("UPDATE liveops_deployment_doc SET payload=payload-'workerCheckedAt' WHERE id=$1", order); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var errors [2]error
		for i := range errors {
			wg.Add(1)
			go func(index int) { defer wg.Done(); errors[index] = run(first, allowed) }(i)
		}
		wg.Wait()
		for _, err := range errors {
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := run(second, allowed); err != nil {
			t.Fatal(err)
		}
		got := read(t, first, resourceOrderFamily, order)
		if got.string("providerPhase") != phase || got.string("status") != "running" ||
			read(t, first, resourceTaskFamily, cfg).string("providerPhase") != e4xConfigConfirmed {
			t.Fatal(got)
		}
		if row := read(t, first, resourceTaskFamily, "report"); row.string("status") != "create" || row.string("masterDispatch") != "sent" {
			t.Fatal(row)
		}
		if row := read(t, first, resourceTaskFamily, "deployment"); row.string("status") != "create" {
			t.Fatal(row)
		}
		if got := read(t, second, resourceOrderFamily, order).string("providerPhase"); got != e4xConfigPhase {
			t.Fatal(got)
		}
		mux := http.NewServeMux()
		Register(mux, first, func(h http.Handler) http.Handler { return h }, nil)
		call := appDeployFixture(t, mux)
		query := `{"operation":"queryTask","id":"e4x-order"}`
		rows := call("POST", ResourceStackPrefix+"/queryService", app, query, "200").objects("data")
		if len(rows) != 1 || rows[0].string("providerPhase") != phase {
			t.Fatal(rows)
		}
		for _, row := range rows[0].objects("tasks") {
			if row.string("taskType") == e4xConfigTask && rows[0].string("providerPhase") == phase && (row["macList"] != nil || row.string("providerPhase") != e4xConfigConfirmed) {
				t.Fatal("unverified or sensitive configuration readback")
			}
		}
		if strings.Contains(string(mustMarshalE4x(t, rows)), "synthetic-private-fixture") {
			t.Fatal("historical credential exposed")
		}
		if rows := call("POST", ResourceStackPrefix+"/queryService", "foreign", query, "200").objects("data"); len(rows) != 0 {
			t.Fatal("foreign application read order")
		}
		if err := run(first, allowed); err != nil {
			t.Fatal(err)
		}
		if same := read(t, first, resourceOrderFamily, order); string(mustMarshalE4x(t, got)) != string(mustMarshalE4x(t, same)) {
			t.Fatal("duplicate worker rewrote settled receipt")
		}
	})
	for _, variant := range []string{"incomplete", "contradiction", "wrong-host", "wrong-master", "stale", "duplicate", "ambiguous-roles",
		"agent-unconfirmed", "already-paused", "provider-unconfirmed", "failure", "timeout"} {
		t.Run(variant, func(t *testing.T) {
			db := modelDB(t)
			fixture(t, db, master, variant)
			if err := run(db, allowed); err != nil {
				t.Fatal(err)
			}
			got := read(t, db, resourceOrderFamily, order)
			switch variant {
			case "failure":
				if got.string("status") != "fail" || got.string("providerPhase") != "historical-terminal" {
					t.Fatal(got)
				}
			case "timeout":
				if got.string("status") != "timeout" || got.string("providerPhase") != "historical-terminal" {
					t.Fatal(got)
				}
			case "agent-unconfirmed":
				if got.string("providerPhase") != "requires-initialization" {
					t.Fatal(got)
				}
			default:
				if got.string("providerPhase") != e4xConfigPhase {
					t.Fatal(got)
				}
			}
			if got := read(t, db, resourceTaskFamily, "report"); got.string("status") != "create" || got.string("masterDispatch") != "" {
				t.Fatal(got)
			}
		})
	}
}

func mustMarshalE4x(t *testing.T, in any) []byte {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
