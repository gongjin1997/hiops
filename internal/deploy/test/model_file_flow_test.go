package deploy_test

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

	"hiops/internal/configcenter"
	"hiops/internal/store"

	"hiops/internal/deploy"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
)

// The real source reader, staging transaction and sealed graph run against
// PostgreSQL. The transport double exposes exact per-host intermediate states.
type modelFileFlow struct {
	*catalogFlowFixture
	targets                    map[string]string
	observed                   map[string]contract.ModelFileObservation
	order                      contract.ModelFileOrder
	queues, approvals, cancels int
	allow                      bool
}

const fileFlowContents = "application settings for two registered test nodes\n"

func newModelFileFlow(t *testing.T) *modelFileFlow {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(runconfig.RuntimeWorkSplitSchema + configcenter.DictionarySchema + configcenter.UnifiedDictionarySchema); err != nil {
		t.Fatal(err)
	}
	f := &modelFileFlow{catalogFlowFixture: &catalogFlowFixture{runtimeStepFixture: &runtimeStepFixture{t: t}}, allow: true, observed: map[string]contract.ModelFileObservation{}}
	file := filepath.Join(t.TempDir(), "settings.txt")
	if err := os.WriteFile(file, []byte(fileFlowContents), 0600); err != nil {
		t.Fatal(err)
	}
	rule := contract.IACFileRule{Environment: "training", App: "owner", User: "service", Mode: "0640", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(fileFlowContents))), Source: "local", Reference: "approved.txt", LocalFile: file, Destination: "/config/owner.txt"}
	wire, _ := json.Marshal([]contract.IACFileRule{rule})
	rules, err := contract.ParseIACFileRegistry(string(wire))
	if err != nil {
		t.Fatal(err)
	}
	grant := func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
		return f.allow && actor == catalogFixtureActor && action != "", nil
	}
	callbacks := contract.ModelFileTransport{
		Bind: func(_ context.Context, _ *sql.Tx, env, app, actor, action string, hosts []string) (map[string]contract.IACNode, error) {
			if env != "training" || app != "owner" || actor != catalogFixtureActor {
				return nil, nil
			}
			registered := map[string]contract.IACNode{"one": {Address: "192.0.2.41", Binding: "one-bound"}, "two": {Address: "192.0.2.42", Binding: "two-bound"}}
			nodes := map[string]contract.IACNode{}
			for _, name := range hosts {
				if node, ok := registered[name]; ok {
					nodes[name] = node
				}
			}
			return nodes, nil
		},
		Approve: func(r *http.Request, _ *sql.Tx, _, _, actor string) (string, error) {
			if r == nil || r.Header.Get("userid") != actor {
				return "", contract.IACScriptRejection("fixture missing request")
			}
			f.approvals++
			return "bound-risk-order", nil
		},
		Queue: func(ctx context.Context, tx *sql.Tx, order contract.ModelFileOrder) (map[string]string, error) {
			var actual []byte
			if err := tx.QueryRowContext(ctx, "SELECT string_agg(contents,''::bytea ORDER BY n) FROM pg_temp."+store.LegacyTablePrefix+"incoming_parts").Scan(&actual); err != nil {
				return nil, err
			}
			if string(actual) != fileFlowContents || order.RiskApproval != "bound-risk-order" {
				t.Fatal("unverified staging or approval")
			}
			f.queues++
			f.order = order
			f.targets = map[string]string{}
			for _, host := range order.Hosts {
				f.targets[host] = contract.UUID()
				f.observed[host] = contract.ModelFileObservation{State: "queued"}
			}
			return maps.Clone(f.targets), nil
		},
		Observe: func(_ context.Context, _ *sql.Tx, order contract.ModelFileOrder, leases map[string]string) (map[string]contract.ModelFileObservation, error) {
			if order.ID != f.order.ID || !maps.Equal(leases, f.targets) {
				return nil, contract.IACScriptRejection("unexpected target or transfer")
			}
			return maps.Clone(f.observed), nil
		},
		Cancel: func(context.Context, *sql.Tx, contract.ModelFileOrder) error { f.cancels++; return nil },
	}
	ops := contract.IACAgentOperations{Authorize: func(context.Context, *sql.Tx, string) (bool, error) { return f.allow, nil }, Files: rules, ModelFiles: callbacks}
	key := strings.Repeat("71", 32)
	dictionary := func(context.Context, *sql.Tx, string) (bool, error) { return f.allow, nil }
	f.s = contract.Service{DB: db, ParameterEnvironment: "training", ParameterApp: "owner", CredentialKey: key, AuthorizeStackDeploy: grant, IACAgent: ops, AuthorizeDeploymentDictionary: dictionary}
	mux := http.NewServeMux()
	deploy.RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, contract.StorageSources{ParameterEnvironment: "training", ParameterApp: "owner", CredentialKey: key, AuthorizeStackDeploy: grant, IACAgent: ops, AuthorizeDeploymentDictionary: dictionary})
	f.call = appDeployFixture(t, mux)
	return f
}

func fileFlowSteps() []contract.Document {
	return []contract.Document{
		{"stepName": "publish settings", "stepType": "sendFile", "filePath": "approved.txt", "targetPath": "/config/[appid].txt", "execUser": "service", "hostInfos": "${nodes[1,0]}", "kittingFile": "metadata", "timeOut": "120"},
		{"stepName": "after file", "stepType": "startStep"},
	}
}
func fileFlowHosts() []contract.Document {
	return []contract.Document{{"hostName": "one", "ip": "192.0.2.41", "password": "private fixture property"}, {"hostName": "two", "ip": "192.0.2.42"}}
}
func (f *modelFileFlow) ack(name string) {
	r := contract.ModelFileReceipt{Target: f.order.Target, User: f.order.User, SHA256: f.order.SHA256, Mode: "0640", OwnerPrimaryGroup: true}
	f.observed[name] = contract.ModelFileObservation{State: "success", Receipt: &r}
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
	for _, kind := range []string{"model", "group", "common", "app"} {
		t.Run(kind, func(t *testing.T) {
			f := newModelFileFlow(t)
			steps, hosts := fileFlowSteps(), fileFlowHosts()
			var root, group string
			origin := contract.DeployPrefix + "/deployApp"
			switch kind {
			case "model":
				root = f.submit(f.model("file", steps), "file", hosts, "200")
			case "group":
				origin = contract.GroupPrefix + "/deploy"
				model := f.model("group member", steps)
				f.post(contract.GroupPrefix+"/save", "owner", contract.Document{"groupName": "files", "groupVersion": "1", "serviceName": "fixture", "microService": "application", "amMembers": []contract.Document{{"amId": model, "aliaName": "files"}}}, "200")
				definition := f.post(contract.GroupPrefix+"/query", "owner", contract.Document{"groupName": "files"}, "200").Objects("data")[0]
				run := contract.ObjectField(f.post(origin, "owner", contract.Document{"groupId": definition.String("id"), "jobName": "group publishes", "timeout": 120, "inputParams": []contract.Document{{"key": "nodes", "type": "hosts", "value": hosts}}}, "200"), "data")
				group = run.String("id")
				root = run.Objects("groupMembers")[0].String("jobId")
			case "common":
				yaml, _ := json.Marshal(contract.Document{"steps": steps})
				root = f.submit(f.model("common graph", []contract.Document{{"stepType": "common", "stepName": "nested", "yamlString": string(yaml)}, {"stepType": "startStep", "stepName": "root tail"}}), "nested", hosts, "200")
			case "app":
				child := f.model("child file", steps)
				container := contract.Document{"amName": "parent file", "amVersion": "1", "amType": "cluster", "share": "N", "steps": []contract.Document{{"stepType": "app", "stepName": "nested", "amType": "app", "amId": child, "stepParams": []contract.Document{}}, {"stepType": "startStep", "stepName": "root tail"}}}
				root = f.submit(f.post(contract.Prefix+"/save", "owner", container, "200").String("data"), "child job", hosts, "200")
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
			if f.count("SELECT count(*) FROM deploy_stack_logs WHERE family=$1 AND payload->>'taskId'=$2 AND payload->>'status'='success' AND payload->>'fileMode'='0640' AND payload->>'jid'<>''", contract.TaskLogFamily, task) != 2 {
				t.Fatal("missing both verified host receipts")
			}
			if f.count("SELECT (SELECT count(*) FROM deploy_stacks WHERE family=$1 AND strpos(payload::text,'private fixture property')>0)+(SELECT count(*) FROM deploy_stack_tasks WHERE family=$2 AND strpos(payload::text,'private fixture property')>0)+(SELECT count(*) FROM deploy_stack_logs WHERE family=$3 AND strpos(payload::text,'private fixture property')>0)", contract.ModelJobFamily, contract.TaskFamily, contract.TaskLogFamily) != 0 {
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
	check := func(order contract.ModelFileOrder, lease string, observe, want, busy bool) {
		t.Helper()
		tx, err := f.s.DB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		yes, wait, err := modelfile.ModelFileClaimAllowed(t.Context(), tx, order, "one", lease, nil, f.s.CredentialKey, observe)
		if err != nil || yes != want || wait != busy {
			t.Fatalf("claim: got %v/%v, want %v/%v: %v", yes, wait, want, busy, err)
		}
	}
	check(f.order, f.targets["one"], false, true, false)
	check(f.order, f.targets["two"], false, false, false)
	wrong := f.order
	wrong.Target = "/config/other.txt"
	check(wrong, f.targets["one"], false, false, false)
	f.post(contract.DeployPrefix+"/modifyJobStatus", "owner", contract.Document{"jobId": root, "newStatus": "stop"}, "200")
	check(f.order, f.targets["one"], false, false, true)
	f.post(contract.DeployPrefix+"/deleteJobs", "owner", contract.Document{"jobIds": []string{root}}, "201")
	check(f.order, f.targets["one"], true, true, false)
	f.ack("one")
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	if f.state(tail) != "stop" {
		t.Fatal("stopped graph released successor")
	}
	f.post(contract.DeployPrefix+"/modifyJobStatus", "owner", contract.Document{"jobId": root, "newStatus": "running"}, "200")
	check(f.order, f.targets["one"], false, true, false)
	f.observed["two"] = contract.ModelFileObservation{State: "fail"}
	f.until(func() bool { return f.state(root) == "fail" })
	if f.state(task) != "fail" || f.state(tail) == "success" || f.queues != 1 || f.cancels != 1 {
		t.Fatal("partial failure was lost or redelivered", f.queues, f.cancels)
	}
	if f.count("SELECT count(*) FROM deploy_stack_logs WHERE family=$1 AND payload->>'taskId'=$2 AND payload->>'hostName'='one' AND payload->>'status'='success'", contract.TaskLogFamily, task) != 1 {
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
				f.post(contract.DeployPrefix+"/modifyJobStatus", "owner", contract.Document{"jobId": root, "newStatus": "stop"}, "200")
				f.ack("one")
				wantJob, wantTask = "stop", "timeout"
				now = f.order.Deadline.Add(time.Second)
			}
			if err := group.New(f.s).AdvanceLocalControl(t.Context(), "owner", root, catalogFixtureActor, reason != "revoked actor", now); err != nil {
				t.Fatal(err)
			}
			if f.cancels != 1 || f.queues != 1 || f.state(root) != wantJob || f.state(f.order.ModelTask) != wantTask || f.state(f.task(root, "after file")) == "success" {
				t.Fatal("revoked/expired delivery did not close", f.cancels, f.state(root), f.state(f.order.ModelTask))
			}
			if reason == "paused expiry" {
				f.post(contract.DeployPrefix+"/modifyJobStatus", "owner", contract.Document{"jobId": root, "newStatus": "running"}, "201")
			}
		})
	}
}

func TestModelFileAdmittedDefinitionsAndFunctionsPostgres(t *testing.T) {
	f := newModelFileFlow(t)
	if _, err := f.s.DB.Exec(`INSERT INTO config_dictionaries(id,namespace,code,name,ext_value1) VALUES('d_fn','platform','fileName','test source','approved.txt')`); err != nil {
		t.Fatal(err)
	}
	steps := fileFlowSteps()
	steps[0]["filePath"] = "{Fn::envVal(fileName)}"
	root := f.submit(f.model("scoped dictionary", steps), "dictionary", fileFlowHosts(), "200")
	fileID := f.task(root, "publish settings")
	if _, err := f.s.DB.Exec(`UPDATE deploy_stack_tasks SET payload=payload||'{"status":"success","execBody":{"disable":true}}'::jsonb WHERE family=$1 AND id=$2`, contract.TaskFamily, fileID); err != nil {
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
