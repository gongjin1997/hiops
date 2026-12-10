package deploy_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/configcenter"
	"hiops/internal/keyring"
	"hiops/internal/store"

	"hiops/internal/deploy"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/stack"
)

const stackConfigApp = "owner"
const stackConfigEnv = "config-test"
const stackConfigTarget = "/opt/hiops/files/service/nested/feature.yaml"

type stackConfigFixture struct {
	t                                 *testing.T
	s                                 contract.Service
	call                              func(string, string, string, string, string) contract.Document
	stack, group, model               string
	member                            contract.Document
	allowed, viewContent, rejectLease bool
	result                            contract.ModelFileObservation
}

func newStackConfigFixture(t *testing.T, pin string) *stackConfigFixture {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(configcenter.ConfigSchema + configcenter.ConfigConvergenceEnvSchema + runconfig.RuntimeWorkSchema + configcenter.DictionarySchema + configcenter.UnifiedDictionarySchema + `CREATE TABLE fixture_stack_transfers(job text PRIMARY KEY, lease text NOT NULL, body jsonb NOT NULL, cancelled boolean DEFAULT false)`); err != nil {
		t.Fatal(err)
	}
	f := &stackConfigFixture{t: t, allowed: true, viewContent: true, result: contract.ModelFileObservation{State: "queued"}}
	key := strings.Repeat("17", 32)
	rule := contract.IACFileRule{Environment: stackConfigEnv, App: stackConfigApp, Source: contract.StackConfigSource, User: "fixture", Reference: "file-id", Destination: stackConfigTarget, Mode: "0640", SHA256: pin}
	wire, _ := json.Marshal([]contract.IACFileRule{rule})
	registry, err := contract.ParseIACFileRegistry(string(wire))
	if err != nil {
		t.Fatal(err)
	}
	grant := func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
		return actor == catalogFixtureActor && f.allowed && action != "", nil
	}
	ops := contract.IACAgentOperations{Files: registry, ModelFiles: contract.ModelFileTransport{
		Bind: func(_ context.Context, _ *sql.Tx, env, app, actor, action string, names []string) (map[string]contract.IACNode, error) {
			if !f.allowed || env != stackConfigEnv || app != stackConfigApp || actor != catalogFixtureActor || action != contract.StackStatusDeployPath || !reflect.DeepEqual(names, []string{"managed"}) {
				return nil, nil
			}
			return map[string]contract.IACNode{"managed": {Address: "192.0.2.17", Binding: "fixture-node-identity"}}, nil
		},
		Approve: func(r *http.Request, _ *sql.Tx, env, app, actor string) (string, error) {
			if !f.allowed || r == nil || r.Header.Get("userid") != actor || app != stackConfigApp || env != stackConfigEnv {
				return "", contract.IACScriptRejection("发布未获批准")
			}
			return "fixture-approval", nil
		},
		Queue: func(ctx context.Context, tx *sql.Tx, o contract.ModelFileOrder) (map[string]string, error) {
			body, err := json.Marshal(o)
			if err != nil {
				return nil, err
			}
			lease := contract.UUID()
			if _, err = tx.ExecContext(ctx, "INSERT INTO fixture_stack_transfers(job,lease,body) VALUES($1,$2,$3::jsonb)", o.ID, lease, string(body)); err != nil {
				return nil, err
			}
			if f.rejectLease {
				return map[string]string{}, nil
			}
			return map[string]string{"managed": lease}, nil
		},
		Observe: func(ctx context.Context, tx *sql.Tx, o contract.ModelFileOrder, leases map[string]string) (map[string]contract.ModelFileObservation, error) {
			if !f.allowed || !registry.AdmitsModelFile(o) {
				return nil, contract.IACScriptRejection("配置发布权限或登记已撤销")
			}
			var matched bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM fixture_stack_transfers WHERE job=$1 AND lease=$2 AND NOT cancelled)", o.ID, leases["managed"]).Scan(&matched); err != nil {
				return nil, err
			}
			if !matched {
				return nil, contract.IACScriptRejection("租约不符")
			}
			return map[string]contract.ModelFileObservation{"managed": f.result}, nil
		},
		Cancel: func(ctx context.Context, tx *sql.Tx, o contract.ModelFileOrder) error {
			_, err := tx.ExecContext(ctx, "UPDATE fixture_stack_transfers SET cancelled=true WHERE job=$1", o.ID)
			return err
		},
	}}
	canRead := func(*http.Request, *sql.Tx) (bool, error) { return f.viewContent, nil }
	f.s = contract.Service{DB: db, CredentialKey: key, ParameterEnvironment: stackConfigEnv, ParameterApp: stackConfigApp, IACAgent: ops, AuthorizeStackDeploy: grant, AuthorizeStackConfigText: canRead}
	mux := http.NewServeMux()
	deploy.RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, contract.StorageSources{CredentialKey: key, ParameterEnvironment: stackConfigEnv, ParameterApp: stackConfigApp, IACAgent: ops, AuthorizeStackDeploy: grant, AuthorizeStackConfigText: canRead})
	f.call = appDeployFixture(t, mux)
	if _, err = db.Exec("INSERT INTO "+store.LegacyTablePrefix+"config_file(id,appid,group_name,file_name,current_version) VALUES($1,$2,'Delivery','feature.yaml',0)", rule.Reference, stackConfigApp); err != nil {
		t.Fatal(err)
	}
	f.version(0, "feature: zero\n")
	f.model = f.post(contract.Prefix+"/save", stackConfigApp, contract.Document{"amName": "template", "amVersion": "1", "amType": "app", "share": "N", "steps": []contract.Document{{"stepName": "start", "stepType": "startStep"}}}, "200").String("data")
	f.group = contract.ObjectField(f.post(contract.StackPrefix+"/addGroup", stackConfigApp, contract.Document{"groupName": "catalog", "appModelId": f.model, "appStackId": []string{}}, "200"), "data").String("groupId")
	f.member = contract.Document{"groupId": f.group, "hostIp": "192.0.2.17", "hostName": "managed", "port": "8181", "runUser": "fixture", "workPath": "/opt/hiops/files/service", "processRule": "fixture", "command": []contract.Document{{"name": "publish fixture", "type": "config", "script": "file-id nested/feature.yaml"}}}
	f.stack = f.post(contract.StackPrefix+"/addStack", stackConfigApp, f.member, "200").String("data")
	return f
}
func (f *stackConfigFixture) post(path, app string, body contract.Document, expected string) contract.Document {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.call("POST", path, app, string(raw), expected)
}
func (f *stackConfigFixture) version(revision int, contents string) {
	f.t.Helper()
	sealed, err := keyring.SealCredential(f.s.CredentialKey, "config/file-id", contents)
	if err != nil {
		f.t.Fatal(err)
	}
	tx, err := f.s.DB.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT INTO "+store.LegacyTablePrefix+"config_revision(file_id,revision,contents) VALUES('file-id',$1,$2)", revision, sealed); err != nil {
		f.t.Fatal(err)
	}
	if _, err = tx.Exec("UPDATE "+store.LegacyTablePrefix+"config_file SET current_version=$1 WHERE id='file-id'", revision); err != nil {
		f.t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
}
func (f *stackConfigFixture) deploy(expected string) string {
	f.t.Helper()
	return f.post(contract.StackStatusDeployPath, stackConfigApp, contract.Document{"stackId": f.stack, "exceType": "publish fixture", "pluginType": "go", "hostName": "untrusted", "jobInfo": contract.Document{"script": "untrusted", "currVersion": "V99"}}, expected).String("jobId")
}
func (f *stackConfigFixture) work(id string) stack.StackConfigWork {
	f.t.Helper()
	tx, err := f.s.DB.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	w, err := stack.New(f.s).ReadStackConfigWork(f.t.Context(), tx, stackConfigEnv, stackConfigApp, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return w
}
func (f *stackConfigFixture) canClaim(w stack.StackConfigWork, host, lease string) bool {
	f.t.Helper()
	tx, err := f.s.DB.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	ok, busy, err := stack.StackConfigClaimAllowed(f.t.Context(), tx, w.Order, host, lease, f.s.CredentialKey)
	if err != nil || busy {
		f.t.Fatal("claim check unexpectedly busy or failed", err)
	}
	return ok
}
func (f *stackConfigFixture) logs(id, app string) []contract.Document {
	return f.post(contract.StackPrefix+"/queryStackLog", app, contract.Document{"stackId": f.stack, "stackLogId": id}, "200").Objects("data")
}
func (f *stackConfigFixture) complete(w stack.StackConfigWork) {
	f.t.Helper()
	tx, err := f.s.LockWrites(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	result := agentproto.OperationResult{Success: true, Message: w.Order.Target, SHA256: w.Order.SHA256, FileMode: "0640", FileUser: w.Order.User, OwnerPrimaryGroup: true}
	if err = stack.PublishStackConfigReceipt(f.t.Context(), tx, w.Order, "managed", w.Lease, result, f.s.CredentialKey); err != nil {
		f.t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
}

func TestStackConfigSelectorVersionsAndNativeReceiptPostgres(t *testing.T) {
	f := newStackConfigFixture(t, "")
	query := contract.StackPrefix + "/querAppConfig"
	page := contract.ObjectField(f.post(query, stackConfigApp, contract.Document{"groupName": "Deliv", "fileName": "ature"}, "200"), "data")
	list := page.Objects("list")
	if page.String("total") != "1" || page.String("pageNum") != "1" || len(list) != 1 || list[0].String("confId") != "file-id" || list[0].String("currFileText") != "feature: zero\n" {
		t.Fatal("original picker did not return the owned revision")
	}
	if mixed := contract.ObjectField(f.post(query, stackConfigApp, contract.Document{"queryType": "all", "groupName": "Deliv"}, "200"), "data"); mixed.String("total") != "1" {
		t.Fatal("original file filter should select matching config metadata")
	}
	f.viewContent = false
	list = contract.ObjectField(f.post(query, stackConfigApp, contract.Document{"confId": "file-id"}, "200"), "data").Objects("list")
	if len(list) != 1 || list[0]["currFileText"] != nil {
		t.Fatal("metadata-only caller saw config body")
	}
	if p := contract.ObjectField(f.post(query, "foreign", contract.Document{"groupName": "Delivery"}, "200"), "data"); p.String("total") != "0" {
		t.Fatal("configuration list crossed application")
	}
	f.post(query, stackConfigApp, contract.Document{"pageSize": -1}, "201")
	id := f.deploy("200")
	old := f.work(id)
	invalid := maps.Clone(f.member)
	invalid["id"], invalid["command"] = f.stack, []contract.Document{{"name": "publish fixture", "type": "config", "script": "file-id ../feature.yaml"}}
	f.post(contract.StackPrefix+"/addStack", stackConfigApp, invalid, "201")
	f.version(1, "feature: one\n")
	if !f.canClaim(old, "managed", old.Lease) || f.canClaim(old, "wrong", old.Lease) || f.canClaim(old, "managed", "wrong") {
		t.Fatal("wrong lease isolation after revision update")
	}
	other := old
	other.Order.SHA256 = strings.Repeat("1", 64)
	if f.canClaim(other, "managed", old.Lease) {
		t.Fatal("forged order accepted")
	}
	f.deploy("201")
	// A public status edit cannot consume the admission or mint a parallel one.
	if _, err := f.s.DB.Exec(`UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=payload||'{"status":"success"}'::jsonb WHERE family=$1 AND id=$2`, contract.StackLogFamily, id); err != nil {
		t.Fatal(err)
	}
	f.deploy("201")
	if rows := f.logs(id, stackConfigApp); len(rows) != 1 || rows[0].String("status") != "running" {
		t.Fatal("unverified public success was retained")
	}
	f.complete(old)
	f.complete(old)
	log := f.logs(id, stackConfigApp)[0]
	if log.String("status") != "success" || log.String("configurationVersion") != "0" || log.String("jid") != old.Lease || log.String("sha256") != modelSourceTestDigest("feature: zero\n") || len(log.Objects("execResult")) != 3 || log["ownerPrimaryGroup"] != true {
		t.Fatal("true V0 receipt did not survive replay", log["status"])
	}
	if rows := f.logs(id, "other-app"); len(rows) != 0 {
		t.Fatal("foreign stack log visible")
	}
	later := f.deploy("200")
	next := f.work(later)
	if later == id || next.Order.StackConfig.Revision != 1 || next.Order.SHA256 != modelSourceTestDigest("feature: one\n") || next.Lease == old.Lease {
		t.Fatal("next deployment did not select the new version")
	}
	alias := f.post(contract.StackPrefix+"/queryStackLog", stackConfigApp, contract.Document{"stackId": f.stack, "logId": id}, "200").Objects("data")
	if len(alias) != 1 || alias[0].String("logId") != id {
		t.Fatal("explicit operation-log ID returned another publication")
	}
	var health string
	if err := f.s.DB.QueryRow("SELECT payload->>'runningStatus' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND id=$2", contract.StackDataFamily, f.stack).Scan(&health); err != nil || health != "create" {
		t.Fatal("configuration publication altered service health", health, err)
	}
}

func TestStackConfigMutationRevocationAndAtomicityPostgres(t *testing.T) {
	for _, kind := range []string{"edit and undo", "delete member", "remove source", "revoke actor", "invalid receipt", "timeout", "missing lease", "wrong digest"} {
		t.Run(kind, func(t *testing.T) {
			pin := ""
			if kind == "wrong digest" {
				pin = strings.Repeat("1", 64)
			}
			f := newStackConfigFixture(t, pin)
			f.rejectLease = kind == "missing lease"
			if kind == "missing lease" || kind == "wrong digest" {
				f.deploy("201")
				var count int
				if err := f.s.DB.QueryRow("SELECT (SELECT count(*) FROM fixture_stack_transfers)+(SELECT count(*) FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family IN ($1,$2))", contract.StackConfigWorkFamily, contract.StackLogFamily).Scan(&count); err != nil || count != 0 {
					t.Fatal("failed admission left a target or log", count, err)
				}
				return
			}
			id := f.deploy("200")
			w := f.work(id)
			switch kind {
			case "edit and undo":
				f.member["id"], f.member["workPath"] = f.stack, "/opt/hiops/files/changed"
				f.post(contract.StackPrefix+"/addStack", stackConfigApp, f.member, "200")
				f.member["workPath"] = "/opt/hiops/files/service"
				f.post(contract.StackPrefix+"/addStack", stackConfigApp, f.member, "200")
			case "delete member":
				f.post(contract.StackPrefix+"/delStack", stackConfigApp, contract.Document{"ids": []string{f.stack}}, "200")
			case "remove source":
				if _, err := f.s.DB.Exec("DELETE FROM " + store.LegacyTablePrefix + "config_file WHERE id='file-id'"); err != nil {
					t.Fatal(err)
				}
			case "revoke actor":
				f.allowed = false
			case "invalid receipt":
				f.result = contract.ModelFileObservation{State: "success", Receipt: &contract.ModelFileReceipt{SHA256: w.Order.SHA256, Target: "/different", User: "fixture", Mode: "0640", OwnerPrimaryGroup: true}}
			case "timeout":
				f.result = contract.ModelFileObservation{State: "timeout"}
			}
			if err := stack.New(f.s).ReconcileStackConfigFiles(t.Context(), stackConfigApp); err != nil {
				t.Fatal(err)
			}
			want := "fail"
			if kind == "timeout" {
				want = "timeout"
			}
			if f.canClaim(w, "managed", w.Lease) {
				t.Fatal("closed work still allowed a new file claim")
			}
			out := f.logs(id, stackConfigApp)
			if len(out) != 1 || out[0].String("status") != want || len(out[0].Objects("execResult")) != 3 {
				t.Fatal("original terminal projection lost", out)
			}
			var cancelled bool
			if err := f.s.DB.QueryRow("SELECT cancelled FROM fixture_stack_transfers WHERE job=$1", w.Order.ID).Scan(&cancelled); err != nil || !cancelled {
				t.Fatal("unconfirmed target was not closed", err)
			}
		})
	}
}

func TestStackConfigConcurrentAdmissionPostgres(t *testing.T) {
	f := newStackConfigFixture(t, "")
	started := make(chan struct{})
	codes := make(chan string, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-started
			req, _ := http.NewRequest(http.MethodPost, contract.StackStatusDeployPath, nil)
			req.Header.Set("userid", catalogFixtureActor)
			_, err := stack.New(f.s).DeployStackConfig(req, stackConfigApp, catalogFixtureActor, f.stack, "publish fixture")
			if err == nil {
				codes <- "admitted"
				return
			}
			var business contract.ModelError
			if errors.As(err, &business) {
				codes <- "busy"
				return
			}
			codes <- err.Error()
		}()
	}
	close(started)
	wg.Wait()
	close(codes)
	result := map[string]int{}
	for c := range codes {
		result[c]++
	}
	if result["admitted"] != 1 || result["busy"] != 1 {
		t.Fatal("concurrent requests produced the wrong jobs", result)
	}
}

func TestStackConfigGeneratedMemberPublishesPostgres(t *testing.T) {
	f := newStackConfigFixture(t, "")
	catalog := catalogFlowFixture{runtimeStepFixture: &runtimeStepFixture{t: t, s: f.s, call: f.call}}
	model := catalogModelStep("config-created")
	model["workPath"], model["port"], model["runUser"] = "/opt/hiops/files/service", "8282", "fixture"
	model["command"] = []contract.Document{{"type": "config", "name": "publish fixture", "script": "file-id nested/feature.yaml"}}
	modelID := catalog.model("配置发布模型", []contract.Document{model, {"stepName": "完成登记", "stepType": "startStep"}})
	job := catalog.submit(modelID, "配置发布模型运行", []contract.Document{{"hostName": "managed", "ip": "192.0.2.17"}}, "200")
	if err := catalog.tick(); err != nil || catalog.state(job) != "success" {
		t.Fatalf("catalog graph failed to build a configured member: %v", err)
	}
	groups := catalog.lookupGroup(modelID, stackConfigApp)
	if len(groups) != 1 || groups[0].String("groupName") != "config-created" {
		t.Fatal("template group missing from the original stack list")
	}
	members := catalog.members(groups[0].String("groupId"), stackConfigApp)
	if len(members) != 1 {
		t.Fatalf("template created %d members", len(members))
	}
	member := members[0]
	commands := member.Objects("command")
	if len(commands) != 2 || commands[0].String("type") != "config" || commands[0].String("script") != "file-id nested/feature.yaml" || commands[1].String("builtin") != stack.CatalogStatusBuiltin {
		t.Fatal("typed config and built-in status did not survive model materialization")
	}
	f.stack = member.String("stackId")
	if f.stack == "" || len(f.logs("", stackConfigApp)) != 0 {
		t.Fatal("template materialization lost the member or sent a file before the operator selected an operation")
	}
	logID := f.deploy("200")
	work := f.work(logID)
	if work.Order.StackConfig.GroupID != groups[0].String("groupId") || work.Order.StackConfig.StackID != f.stack || work.Order.Target != stackConfigTarget {
		t.Fatal("operation used a different catalog member")
	}
	f.complete(work)
	logs := f.logs(logID, stackConfigApp)
	if len(logs) != 1 || logs[0].String("status") != "success" || logs[0].String("jid") != work.Lease || logs[0].String("configurationVersion") != "0" {
		t.Fatal("original operation log lost the generated member's delivery receipt")
	}
	pending := f.work(f.deploy("200"))
	f.post(contract.StackPrefix+"/delGroup", stackConfigApp, contract.Document{"ids": []string{groups[0].String("groupId")}}, "200")
	if f.canClaim(pending, "managed", pending.Lease) {
		t.Fatal("a removed model group still authorized its pending transfer")
	}
	if err := stack.New(f.s).ReconcileStackConfigFiles(t.Context(), stackConfigApp); err != nil {
		t.Fatal(err)
	}
	if prior := f.logs(logID, stackConfigApp); len(prior) != 1 || prior[0].String("status") != "success" {
		t.Fatal("removing the group overwrote a prior receipt")
	}
	if current := f.logs(pending.Order.StackConfig.LogID, stackConfigApp); len(current) != 1 || current[0].String("status") != "fail" {
		t.Fatal("removing the group failed to close its pending transfer")
	}
}

func TestStackConfigRegistrationAndTarget(t *testing.T) {
	for _, tc := range []struct{ script, work, expected string }{
		{"id app.conf", "/opt/hiops/files/service/", "/opt/hiops/files/service/app.conf"}, {"id 子目录/文件.yaml  ", "/x", "/x/子目录/文件.yaml"},
		{"id .hidden", "/x", ""}, {"id ../up", "/x", ""}, {"id d/../out", "/x", ""}, {"id /outside", "/x", ""}, {"id d//out", "/x", ""}, {"id  two", "/x", ""}, {"id name", "relative", ""}, {"id name", "//", ""}, {"id name", "/", "/name"},
	} {
		_, target, err := stack.StackConfigSelection(tc.script, tc.work)
		if target != tc.expected || (err != nil) != (tc.expected == "") {
			t.Errorf("%q, %q got %q %v", tc.script, tc.work, target, err)
		}
	}
	rule := contract.IACFileRule{Environment: "env", App: "app", User: "fixture", Reference: "file-id", Source: contract.StackConfigSource, Destination: "/local/files/test.yaml", Mode: "0640"}
	registry := modelSourceTestRegistry(t, rule)
	svc := contract.Service{ParameterEnvironment: "env", IACAgent: contract.IACAgentOperations{Files: registry}}
	if !stack.New(svc).HasStackConfigRule("app", contract.Document{"script": " file-id  ../changed"}) || stack.New(svc).HasStackConfigRule("other", contract.Document{"script": "file-id app.conf"}) {
		t.Fatal("native file selection lost its application scope or deferred a changed config to another connector")
	}
	key := contract.IACFileKey(rule.Environment, rule.App, rule.User, rule.Source, rule.Reference, rule.Destination)
	order := contract.ModelFileOrder{IACFileHandoff: contract.IACFileHandoff{IACAgentBatch: contract.IACAgentBatch{Environment: rule.Environment, App: rule.App}, Target: rule.Destination, User: rule.User, SHA256: strings.Repeat("a", 64), Mode: 0640}, StackConfig: &contract.StackConfigOrigin{ConfigID: rule.Reference}, Registration: key, Binding: rule.Fingerprint()}
	if !registry.AdmitsModelFile(order) {
		t.Fatal("registered versioned configuration not admitted")
	}
	order.StackConfig = nil
	if registry.AdmitsModelFile(order) {
		t.Fatal("ordinary model file accepted a stack registration")
	}
	changes := []func(*contract.IACFileRule){func(r *contract.IACFileRule) { r.LocalFile = "/etc/example" }, func(r *contract.IACFileRule) { r.Bucket = "some-bucket" }, func(r *contract.IACFileRule) { r.SHA256 = "bad" }, func(r *contract.IACFileRule) { r.Signature = &contract.ModelFileSignaturePolicy{} }, func(r *contract.IACFileRule) { r.Destination = "/parent/../file" }}
	for i, change := range changes {
		r := rule
		change(&r)
		raw, _ := json.Marshal([]contract.IACFileRule{r})
		if _, e := contract.ParseIACFileRegistry(string(raw)); e == nil {
			t.Fatal("invalid versioned configuration registration", i)
		}
	}
}
