package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacysystem"
)

// The real source reader, staging transaction and sealed graph run against
// PostgreSQL. The transport double exposes exact per-host intermediate states.
type modelFileFlow struct {
	*catalogFlowFixture
	targets                    map[string]string
	observed                   map[string]ModelFileObservation
	order                      ModelFileOrder
	queues, approvals, cancels int
	allow                      bool
}

const fileFlowContents = "application settings for two registered test nodes\n"

func newModelFileFlow(t *testing.T) *modelFileFlow {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + legacysystem.DictionarySchema); err != nil {
		t.Fatal(err)
	}
	f := &modelFileFlow{catalogFlowFixture: &catalogFlowFixture{runtimeStepFixture: &runtimeStepFixture{t: t}}, allow: true, observed: map[string]ModelFileObservation{}}
	file := filepath.Join(t.TempDir(), "settings.txt")
	if err := os.WriteFile(file, []byte(fileFlowContents), 0600); err != nil {
		t.Fatal(err)
	}
	rule := IACFileRule{Environment: "training", App: "owner", User: "service", Mode: "0640", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(fileFlowContents))), Source: "local", Reference: "approved.txt", LocalFile: file, Destination: "/config/owner.txt"}
	wire, _ := json.Marshal([]IACFileRule{rule})
	rules, err := ParseIACFileRegistry(string(wire))
	if err != nil {
		t.Fatal(err)
	}
	grant := func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
		return f.allow && actor == catalogFixtureActor && action != "", nil
	}
	callbacks := ModelFileTransport{
		Bind: func(_ context.Context, _ *sql.Tx, env, app, actor, action string, hosts []string) (map[string]IACNode, error) {
			if env != "training" || app != "owner" || actor != catalogFixtureActor {
				return nil, nil
			}
			registered := map[string]IACNode{"one": {Address: "192.0.2.41", Binding: "one-bound"}, "two": {Address: "192.0.2.42", Binding: "two-bound"}}
			nodes := map[string]IACNode{}
			for _, name := range hosts {
				if node, ok := registered[name]; ok {
					nodes[name] = node
				}
			}
			return nodes, nil
		},
		Approve: func(r *http.Request, _ *sql.Tx, _, _, actor string) (string, error) {
			if r == nil || r.Header.Get("userid") != actor {
				return "", IACScriptRejection("fixture missing request")
			}
			f.approvals++
			return "bound-risk-order", nil
		},
		Queue: func(ctx context.Context, tx *sql.Tx, order ModelFileOrder) (map[string]string, error) {
			var actual []byte
			if err := tx.QueryRowContext(ctx, "SELECT string_agg(contents,''::bytea ORDER BY n) FROM pg_temp.liveops_incoming_parts").Scan(&actual); err != nil {
				return nil, err
			}
			if string(actual) != fileFlowContents || order.RiskApproval != "bound-risk-order" {
				t.Fatal("unverified staging or approval")
			}
			f.queues++
			f.order = order
			f.targets = map[string]string{}
			for _, host := range order.Hosts {
				f.targets[host] = uuid()
				f.observed[host] = ModelFileObservation{State: "queued"}
			}
			return maps.Clone(f.targets), nil
		},
		Observe: func(_ context.Context, _ *sql.Tx, order ModelFileOrder, leases map[string]string) (map[string]ModelFileObservation, error) {
			if order.ID != f.order.ID || !maps.Equal(leases, f.targets) {
				return nil, IACScriptRejection("unexpected target or transfer")
			}
			return maps.Clone(f.observed), nil
		},
		Cancel: func(context.Context, *sql.Tx, ModelFileOrder) error { f.cancels++; return nil },
	}
	ops := IACAgentOperations{Authorize: func(context.Context, *sql.Tx, string) (bool, error) { return f.allow, nil }, Files: rules, ModelFiles: callbacks}
	key := strings.Repeat("71", 32)
	dictionary := func(context.Context, *sql.Tx, string) (bool, error) { return f.allow, nil }
	f.s = service{db: db, parameterEnvironment: "training", parameterApp: "owner", credentialKey: key, authorizeCSBStack: grant, iacAgent: ops, authorizeDeploymentDictionary: dictionary}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, StorageSources{ParameterEnvironment: "training", ParameterApp: "owner", CredentialKey: key, AuthorizeCSBStack: grant, IACAgent: ops, AuthorizeDeploymentDictionary: dictionary})
	f.call = appDeployFixture(t, mux)
	return f
}

func fileFlowSteps() []document {
	return []document{
		{"stepName": "publish settings", "stepType": "sendFile", "filePath": "approved.txt", "targetPath": "/config/[appid].txt", "execUser": "service", "hostInfos": "${nodes[1,0]}", "kittingFile": "metadata", "timeOut": "120"},
		{"stepName": "after file", "stepType": "startStep"},
	}
}
func fileFlowHosts() []document {
	return []document{{"hostName": "one", "ip": "192.0.2.41", "password": "private fixture property"}, {"hostName": "two", "ip": "192.0.2.42"}}
}
func (f *modelFileFlow) ack(name string) {
	r := ModelFileReceipt{Target: f.order.Target, User: f.order.User, SHA256: f.order.SHA256, Mode: "0640", OwnerPrimaryGroup: true}
	f.observed[name] = ModelFileObservation{State: "success", Receipt: &r}
}
func (f *modelFileFlow) until(match func() bool) {
	f.t.Helper()
	for range 10 {
		if match() {
			return
		}
		if err := f.tick(); err != nil {
			f.t.Fatal(err)
		}
	}
	if !match() {
		f.t.Fatal("file graph did not reach required state", f.queues, f.cancels)
	}
}
func TestModelFileOriginalGraphEntriesPostgres(t *testing.T) {
	for _, kind := range []string{"model", "inline", "group", "common", "app"} {
		t.Run(kind, func(t *testing.T) {
			f := newModelFileFlow(t)
			steps, hosts := fileFlowSteps(), fileFlowHosts()
			var root, group string
			origin := DeployPrefix + "/deployApp"
			switch kind {
			case "model":
				root = f.submit(f.model("file", steps), "file", hosts, "200")
			case "inline":
				origin = IACJobPrefix + "/template/deploy"
				data, _ := json.Marshal(document{"amId": "inline-file", "amName": "inline file", "amVersion": "1", "amType": "app", "share": "N", "steps": steps})
				h, _ := json.Marshal(hosts)
				root = objectField(f.post(origin, "owner", document{"kittingVersion": "fixture", "modelFormat": "json", "model": string(data), "inputParams": document{"nodes": string(h)}}, "200"), "data").string("jobId")
			case "group":
				origin = GroupPrefix + "/deploy"
				model := f.model("group member", steps)
				f.post(GroupPrefix+"/save", "owner", document{"groupName": "files", "groupVersion": "1", "serviceName": "fixture", "microService": "application", "amMembers": []document{{"amId": model, "aliaName": "files"}}}, "200")
				definition := f.post(GroupPrefix+"/query", "owner", document{"groupName": "files"}, "200").objects("data")[0]
				run := objectField(f.post(origin, "owner", document{"groupId": definition.string("id"), "jobName": "group publishes", "timeout": 120, "inputParams": []document{{"key": "nodes", "type": "hosts", "value": hosts}}}, "200"), "data")
				group = run.string("id")
				root = run.objects("groupMembers")[0].string("jobId")
			case "common":
				yaml, _ := json.Marshal(document{"steps": steps})
				root = f.submit(f.model("common graph", []document{{"stepType": "common", "stepName": "nested", "yamlString": string(yaml)}, {"stepType": "startStep", "stepName": "root tail"}}), "nested", hosts, "200")
			case "app":
				child := f.model("child file", steps)
				container := document{"amName": "parent file", "amVersion": "1", "amType": "cluster", "share": "N", "steps": []document{{"stepType": "app", "stepName": "nested", "amType": "app", "amId": child, "stepParams": []document{}}, {"stepType": "startStep", "stepName": "root tail"}}}
				root = f.submit(f.post(Prefix+"/save", "owner", container, "200").string("data"), "child job", hosts, "200")
			}
			f.until(func() bool { return f.queues == 1 })
			task, job := f.order.ModelTask, f.order.ModelJob
			tail := f.task(job, "after file")
			if f.approvals != 1 || f.order.Action != origin || !reflect.DeepEqual(f.order.Hosts, []string{"two", "one"}) || f.state(tail) != "create" {
				t.Fatal("origin, host order or successor", f.order.Action, f.order.Hosts, f.state(tail))
			}
			f.ack("one")
			if err := f.tick(); err != nil {
				t.Fatal(err)
			}
			if f.state(task) == "success" || f.state(tail) != "create" {
				t.Fatal("one receipt released the graph")
			}
			f.ack("two")
			f.until(func() bool { return f.state(root) == "success" })
			if f.queues != 1 || f.state(tail) != "success" || group != "" && f.state(group) != "success" {
				t.Fatal("final graph or retry", kind)
			}
			if f.count("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'taskId'=$2 AND payload->>'status'='success' AND payload->>'fileMode'='0640' AND payload->>'jid'<>''", taskLogFamily, task) != 2 {
				t.Fatal("missing both verified host receipts")
			}
			if f.count("SELECT count(*) FROM liveops_deployment_doc WHERE family IN ($1,$2,$3) AND strpos(payload::text,'private fixture property')>0", modelJobFamily, taskFamily, taskLogFamily) != 0 {
				t.Fatal("private host data escaped step projection")
			}
		})
	}
}

func TestModelFileStopOwnershipAndFailurePostgres(t *testing.T) {
	f := newModelFileFlow(t)
	root := f.submit(f.model("pause file", fileFlowSteps()), "pause", fileFlowHosts(), "200")
	f.until(func() bool { return f.queues == 1 })
	task, tail := f.order.ModelTask, f.task(root, "after file")
	check := func(order ModelFileOrder, lease string, observe, want, busy bool) {
		t.Helper()
		tx, err := f.s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		yes, wait, err := ModelFileClaimAllowed(t.Context(), tx, order, "one", lease, nil, f.s.credentialKey, observe)
		if err != nil || yes != want || wait != busy {
			t.Fatalf("claim: got %v/%v, want %v/%v: %v", yes, wait, want, busy, err)
		}
	}
	check(f.order, f.targets["one"], false, true, false)
	check(f.order, f.targets["two"], false, false, false)
	wrong := f.order
	wrong.Target = "/config/other.txt"
	check(wrong, f.targets["one"], false, false, false)
	f.post(DeployPrefix+"/modifyJobStatus", "owner", document{"jobId": root, "newStatus": "stop"}, "200")
	check(f.order, f.targets["one"], false, false, true)
	f.post(DeployPrefix+"/deleteJobs", "owner", document{"jobIds": []string{root}}, "201")
	check(f.order, f.targets["one"], true, true, false)
	f.ack("one")
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	if f.state(tail) != "stop" {
		t.Fatal("stopped graph released successor")
	}
	f.post(DeployPrefix+"/modifyJobStatus", "owner", document{"jobId": root, "newStatus": "running"}, "200")
	check(f.order, f.targets["one"], false, true, false)
	f.observed["two"] = ModelFileObservation{State: "fail"}
	f.until(func() bool { return f.state(root) == "fail" })
	if f.state(task) != "fail" || f.state(tail) == "success" || f.queues != 1 || f.cancels != 1 {
		t.Fatal("partial failure was lost or redelivered", f.queues, f.cancels)
	}
	if f.count("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'taskId'=$2 AND payload->>'hostName'='one' AND payload->>'status'='success'", taskLogFamily, task) != 1 {
		t.Fatal("verified peer receipt lost")
	}
}

func TestModelFilePausedExpiryAndRevocationPostgres(t *testing.T) {
	for _, reason := range []string{"paused expiry", "revoked actor"} {
		t.Run(reason, func(t *testing.T) {
			f := newModelFileFlow(t)
			root := f.submit(f.model("durable file", fileFlowSteps()), "pending", fileFlowHosts(), "200")
			f.until(func() bool { return f.queues == 1 })
			var now = time.Now().Add(10 * time.Second)
			wantJob, wantTask := "fail", "fail"
			if reason == "paused expiry" {
				f.post(DeployPrefix+"/modifyJobStatus", "owner", document{"jobId": root, "newStatus": "stop"}, "200")
				f.ack("one")
				wantJob, wantTask = "stop", "timeout"
				now = f.order.Deadline.Add(time.Second)
			}
			if err := f.s.advanceLocalControl(t.Context(), "owner", root, catalogFixtureActor, reason != "revoked actor", now); err != nil {
				t.Fatal(err)
			}
			if f.cancels != 1 || f.queues != 1 || f.state(root) != wantJob || f.state(f.order.ModelTask) != wantTask || f.state(f.task(root, "after file")) == "success" {
				t.Fatal("revoked/expired delivery did not close", f.cancels, f.state(root), f.state(f.order.ModelTask))
			}
			if reason == "paused expiry" {
				f.post(DeployPrefix+"/modifyJobStatus", "owner", document{"jobId": root, "newStatus": "running"}, "201")
			}
		})
	}
}

func TestModelFileAdmittedDefinitionsAndFunctionsPostgres(t *testing.T) {
	f := newModelFileFlow(t)
	if _, err := f.s.db.Exec(`INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_ext_value1) VALUES('fileName','test source','approved.txt')`); err != nil {
		t.Fatal(err)
	}
	steps := fileFlowSteps()
	steps[0]["filePath"] = "{Fn::envVal(fileName)}"
	root := f.submit(f.model("scoped dictionary", steps), "dictionary", fileFlowHosts(), "200")
	fileID := f.task(root, "publish settings")
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload||'{"status":"success","execBody":{"disable":true}}'::jsonb WHERE family=$1 AND id=$2`, taskFamily, fileID); err != nil {
		t.Fatal(err)
	}
	f.until(func() bool { return f.queues == 1 })
	if !f.order.Dictionary || f.order.Global || f.state(f.task(root, "after file")) != "create" {
		t.Fatal("file function was not bound to its reads or public state released the successor")
	}
	steps[0]["filePath"] = "unknown.toml"
	f.submit(f.model("unregistered file", steps), "not registered", fileFlowHosts(), "201")
	if f.queues != 1 || f.approvals != 1 {
		t.Fatal("unregistered admission created a handoff or consumed approval")
	}
}
