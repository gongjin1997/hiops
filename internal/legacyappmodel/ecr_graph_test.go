package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"liveops/internal/legacysystem"
)

const ecrTestEnv = "ecr-env"
const ecrTestApp = "owner"
const ecrTestActor = "trusted-account"

type ecrFlow struct {
	*catalogFlowFixture
	mutex                                    sync.Mutex
	scope                                    ECRScope
	upstream                                 *httptest.Server
	permit, dictionary                       bool
	createMode, queryMode, observedID, proof string
	forcedID                                 string
	creates                                  []document
	polls                                    []string
	attempts                                 map[string]string
}

func newECRFlow(t *testing.T) *ecrFlow {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + CSBStackReceiptSchema + ELBCreateReceiptSchema + legacysystem.DictionarySchema); err != nil {
		t.Fatal(err)
	}
	f := &ecrFlow{catalogFlowFixture: &catalogFlowFixture{runtimeStepFixture: &runtimeStepFixture{t: t}}, permit: true, dictionary: true, queryMode: "creating", attempts: map[string]string{},
		scope: ECRScope{ProjectID: "cloud-fixture", AccountID: "fixed-account", Region: "east", Partition: "zone-a"}}
	f.upstream = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.upstream.Close)
	f.s = service{db: db, credentialKey: strings.Repeat("8a", 32), parameterEnvironment: ecrTestEnv, parameterApp: ecrTestApp}
	f.s.authorizeCSBStack = func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
		return f.permit && actor == ecrTestActor && action != "", nil
	}
	f.s.authorizeDeploymentDictionary = func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
		return f.dictionary && actor == ecrTestActor, nil
	}
	f.register(f.scope)
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider, StorageSources{
		CredentialKey: f.s.credentialKey, ParameterApp: ecrTestApp, ParameterEnvironment: ecrTestEnv, AuthorizeCSBStack: f.s.authorizeCSBStack, AuthorizeDeploymentDictionary: f.s.authorizeDeploymentDictionary,
	})
	f.call = appDeployFixture(t, mux)
	return f
}

func (f *ecrFlow) register(scope ECRScope) {
	f.t.Helper()
	site, err := NewECRProvider(ecrTestEnv, ECRProviderConfig{Endpoint: f.upstream.URL + "/gateway", LocalApp: ecrTestApp, CreateKey: "repo-create", QueryKey: "repo-detail", Authorization: "opaque-fixture-credential", Scopes: []ECRScope{scope}})
	if err != nil {
		f.t.Fatal(err)
	}
	site.client.Transport = f.upstream.Client().Transport
	f.s.provider = (*Provider)(nil).WithECRProvider(site)
}

func (f *ecrFlow) serve(w http.ResponseWriter, r *http.Request) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	if r.URL.Path != "/gateway" || r.Header.Get("appid") != ecrTestApp || r.Header.Get("userid") != ecrTestActor || r.Header.Get("Authorization") != "opaque-fixture-credential" ||
		r.Header.Get("project_id") != f.scope.ProjectID || r.Header.Get("account_id") != f.scope.AccountID {
		f.t.Error("provider lost the admitted application, actor or cloud account")
	}
	w.Header().Set("Content-Type", "application/json")
	var value document
	if err := json.NewDecoder(r.Body).Decode(&value); err != nil {
		f.t.Error("ECR gateway did not receive JSON")
		return
	}
	switch r.Header.Get("appKey") {
	case "repo-create":
		attrs := objectField(objectField(value, "data"), "attributes")
		receipt := "repo-" + attrs.string("repoName")
		if f.forcedID != "" {
			receipt = f.forcedID
		}
		if attrs == nil || !validXACAttempt(r.Header.Get(xacRequestIDHeader)) {
			f.t.Error("missing ECR creation body or attempt")
		}
		f.creates = append(f.creates, attrs)
		f.attempts[receipt] = r.Header.Get(xacRequestIDHeader)
		switch f.createMode {
		case "unknown":
			fmt.Fprint(w, `{"data":{"data":{"attributes":{}}}}`)
			return
		case "denied":
			fmt.Fprint(w, `{"code":"201","msg":"opaque-fixture-credential"}`)
			return
		}
		fmt.Fprintf(w, `{"data":{"data":{"attributes":{"repoId":%q}}}}`, receipt)
	case "repo-detail":
		id := r.Header.Get("repo_id")
		f.polls = append(f.polls, id)
		if len(value) != 0 || id == "" || r.Header.Get(xacRequestIDHeader) != "" {
			f.t.Error("read injected a candidate receipt or did not use the stored ID")
		}
		if f.queryMode == "denied" {
			fmt.Fprint(w, `{"code":"201","msg":"opaque-fixture-credential"}`)
			return
		}
		echo := id
		if f.observedID != "" {
			echo = f.observedID
		}
		attrs := document{"repoId": echo, "repoName": strings.TrimPrefix(id, "repo-"), "status": f.queryMode}
		if f.proof != "" {
			attrs["requestId"] = f.proof
			if f.proof == "use-record" {
				attrs["requestId"] = f.attempts[id]
			}
		}
		_ = json.NewEncoder(w).Encode(document{"data": document{"data": document{"attributes": attrs}}})
	default:
		f.t.Error("unexpected gateway operation")
	}
}

func (f *ecrFlow) step(name, label string) document {
	return document{"stepType": ecrStepType, "stepName": label, "projectId": f.scope.ProjectID, "accountId": f.scope.AccountID, "repoName": name,
		"hedsRegionCode": f.scope.Region, "hedsPartitionCode": f.scope.Partition, "repoType": "private", "readonly": "false", "outParam": "repository"}
}

func (f *ecrFlow) saveRun(label string, points []document, params []document) (string, string) {
	f.t.Helper()
	model := f.model(label, points)
	body := document{"amId": model, "jobName": label, "regions": "default", "timeOut": "300", "inputParams": params}
	job := f.post(DeployPrefix+"/deployApp", ecrTestApp, body, "200").string("jobId")
	return job, f.task(job, points[0].string("stepName"))
}
func (f *ecrFlow) tickOnce() {
	f.t.Helper()
	if _, err := f.s.db.Exec("UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt'-'configCheckAfter' WHERE payload ? 'controlCheckedAt' OR payload ? 'configCheckAfter'"); err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.reconcileLocalControls(f.t.Context(), ecrTestApp, func(_ context.Context, user string) (bool, error) { return user == ecrTestActor && f.permit, nil }); err != nil {
		f.t.Fatal(err)
	}
}
func (f *ecrFlow) until(done func() bool) {
	f.t.Helper()
	for range 12 {
		if done() {
			return
		}
		f.tickOnce()
	}
	if !done() {
		f.t.Fatal("ECR worker did not reach expected state")
	}
}
func (f *ecrFlow) counts() (int, int) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	return len(f.creates), len(f.polls)
}
func (f *ecrFlow) mode(create, query string) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	f.createMode, f.queryMode = create, query
}
func (f *ecrFlow) work(job string) runtimeWork {
	f.t.Helper()
	tx, err := f.s.db.Begin()
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	w, found, err := f.s.readRuntimeWork(f.t.Context(), tx, job, ecrTestApp)
	if err != nil || !found {
		f.t.Fatal("missing ECR admission", err)
	}
	return w
}
func (f *ecrFlow) public(job string) document {
	f.t.Helper()
	var raw []byte
	if err := f.s.db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE id=$1", job).Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	body, err := decodeDocument(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return body
}

func TestECRGraphOriginalTypesAndActualSuccessorPostgres(t *testing.T) {
	f := newECRFlow(t)
	first := f.step("web-${suffix}", "open first")
	first["readonly"] = "${ro}"
	first["repoDesc"] = "internal: ${private}"
	second := f.step("more", "open second")
	second["repoDesc"] = "${repository}"
	second["outParam"] = "nextRepo"
	job, task := f.saveRun("confirmed repository", []document{first, second, {"stepType": "startStep", "stepName": "finish"}}, []document{{"key": "suffix", "type": "string", "value": "api"}, {"key": "ro", "type": "string", "value": "1"}, {"key": "private", "type": "string", "value": "never-publish-description"}, {"key": "old-alias", "name": "repository", "type": "string", "value": "preexisting"}})
	repo := ecrOutput{RepoID: "repo-web-api", RepoName: "web-api"}
	f.until(func() bool { n, _ := f.counts(); return n == 1 })
	w := f.work(job)
	if !repo.matches(w.inputs["repository"]) || w.inputs["old-alias"] != nil || w.stackSteps[task].RepoID != repo.RepoID {
		t.Fatal("original output or private repo ID not retained at acknowledgement")
	}
	shown := f.public(job).objects("inputParams")
	var saw bool
	for _, p := range shown {
		if p.string("key") == "repository" {
			saw = repo.matches(p) && p.string("name") == "repository"
		}
	}
	if !saw {
		t.Fatal("public job does not contain the typed repository receipt")
	}
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload||'{"status":"success"}' WHERE id=$1`, task); err != nil {
		t.Fatal(err)
	}
	f.mutex.Lock()
	f.observedID = "another-tenant"
	f.queryMode = "ready"
	f.mutex.Unlock()
	f.tickOnce()
	if n, _ := f.counts(); n != 1 || f.state(job) == "success" {
		t.Fatal("contradictory site receipt advanced a successor")
	}
	f.mutex.Lock()
	f.observedID = ""
	f.queryMode = "creating"
	f.mutex.Unlock()
	f.tickOnce()
	if n, _ := f.counts(); n != 1 || f.state(task) != "running" {
		t.Fatal("pending repository accepted a forged success")
	}
	f.mode("", "ready")
	f.until(func() bool { return f.state(job) == "success" })
	f.mutex.Lock()
	defer f.mutex.Unlock()
	if len(f.creates) != 2 || f.creates[0]["readonly"] != true || f.creates[0].string("repoName") != repo.RepoName {
		t.Fatal("wrong create body or duplicate submission")
	}
	var output ecrOutput
	if err := json.Unmarshal([]byte(f.creates[1].string("repoDesc")), &output); err != nil || output != repo {
		t.Fatal("next real request lost structured output", err)
	}
	var leaked bool
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family IN ($1,$2,$3) AND (strpos(payload::text,'never-publish-description')>0 OR strpos(payload::text,'opaque-fixture-credential')>0))`, modelJobFamily, taskFamily, taskLogFamily).Scan(&leaked); err != nil || leaked {
		t.Fatal("secret reached public history", err)
	}
}

func TestECRUnconfirmedRecoveryOnlyFromRecordedRequestPostgres(t *testing.T) {
	f := newECRFlow(t)
	f.mode("unknown", "ready")
	job, task := f.saveRun("ambiguous", []document{f.step("one", "creation"), {"stepType": "startStep", "stepName": "next"}}, nil)
	f.until(func() bool { n, _ := f.counts(); return n == 1 })
	f.tickOnce()
	req := document{"jobId": job, "taskId": task, "repoId": "repo-one"}
	f.post(ReconcileECRReceiptPath, "other", req, "201")
	f.post(ReconcileECRReceiptPath, ecrTestApp, req, "201")
	f.mutex.Lock()
	f.proof = "wrong"
	f.mutex.Unlock()
	f.post(ReconcileECRReceiptPath, ecrTestApp, req, "201")
	if n, _ := f.counts(); n != 1 || f.work(job).ecrOutputs["repository"].RepoID != "" {
		t.Fatal("unconfirmed create was repeated or published")
	}
	f.mutex.Lock()
	f.proof = "use-record"
	f.mutex.Unlock()
	f.post(ReconcileECRReceiptPath, ecrTestApp, req, "200")
	f.until(func() bool { return f.state(job) == "success" })
	result := f.post(ReconcileECRReceiptPath, ecrTestApp, req, "200")
	if n, _ := f.counts(); n != 1 || objectField(result, "data").string("repoId") != "repo-one" {
		t.Fatal("idempotent recovery returned a different resource")
	}
}

func TestECRMutationAndDeferredOutputPostgres(t *testing.T) {
	for _, cond := range []string{"pause", "removed scope", "lost deployment grant", "read refused", "createError", "reject create", "timeout"} {
		t.Run(cond, func(t *testing.T) {
			f := newECRFlow(t)
			if cond == "reject create" {
				f.mode("denied", "creating")
			}
			job, task := f.saveRun(cond, []document{f.step("one", "repo"), {"stepType": "startStep", "stepName": "after"}}, nil)
			f.until(func() bool { n, _ := f.counts(); return n == 1 })
			switch cond {
			case "pause":
				f.post(DeployPrefix+"/modifyJobStatus", ecrTestApp, document{"jobId": job, "newStatus": "stop"}, "200")
				f.mode("", "ready")
				f.until(func() bool { return f.work(job).stackSteps[task].Result == "success" })
				if f.state(job) != "stop" || f.state(f.task(job, "after")) == "success" {
					t.Fatal("paused graph released downstream")
				}
				f.post(DeployPrefix+"/modifyJobStatus", ecrTestApp, document{"jobId": job, "newStatus": "running"}, "200")
				f.until(func() bool { return f.state(job) == "success" })
			case "removed scope":
				_, before := f.counts()
				other := f.scope
				other.Region = "west"
				f.register(other)
				f.tickOnce()
				if n, q := f.counts(); n != 1 || q != before || f.work(job).stackSteps[task].RepoID != "repo-one" {
					t.Fatal("removed exact scope lost ID or performed network access")
				}
				f.register(f.scope)
				f.mode("", "ready")
				f.until(func() bool { return f.state(job) == "success" })
			case "lost deployment grant":
				_, before := f.counts()
				f.permit = false
				f.tickOnce()
				if _, q := f.counts(); q != before || f.state(job) != "fail" {
					t.Fatal("revoked actor polled or remained executable")
				}
				f.permit = true
				f.mode("", "ready")
				f.tickOnce()
				if f.state(job) != "fail" || f.state(f.task(job, "after")) == "success" {
					t.Fatal("late receipt revived revoked job")
				}
			case "read refused", "createError", "reject create":
				if cond == "read refused" {
					f.mode("", "denied")
				} else if cond == "createError" {
					f.mode("", "createError")
				}
				f.until(func() bool { return f.state(job) == "fail" })
				if f.state(f.task(job, "after")) == "success" {
					t.Fatal("refused or failed repository advanced graph")
				}
				if cond == "read refused" {
					f.mode("", "ready")
					response := f.post(ReconcileECRReceiptPath, ecrTestApp, document{"jobId": job, "taskId": task, "repoId": "repo-one"}, "200")
					if objectField(response, "data").string("receiptState") != "success" || f.state(job) != "fail" {
						t.Fatal("known repository required a new correlation or revived a failed graph")
					}
				}
			case "timeout":
				tx, err := f.s.lockWrites(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				w, _, err := f.s.readRuntimeWork(t.Context(), tx, job, ecrTestApp)
				if err != nil {
					t.Fatal(err)
				}
				step := w.stackSteps[task]
				step.Deadline = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
				if err = f.s.saveStackStep(t.Context(), tx, w, task, step); err != nil {
					t.Fatal(err)
				}
				if err = tx.Commit(); err != nil {
					t.Fatal(err)
				}
				f.until(func() bool { return f.state(job) == "fail" })
				if f.state(task) != "timeout" {
					t.Fatal("deadline lost")
				}
			}
			if n, _ := f.counts(); n != 1 {
				t.Fatal("lifecycle change repeated the modifying request")
			}
		})
	}
}

func TestECRPersistentRepositoryIdentityPostgres(t *testing.T) {
	f := newECRFlow(t)
	f.mode("", "creating")
	run := func(label, repo string) (string, string) {
		return f.saveRun(label, []document{f.step(repo, "open"), {"stepType": "startStep", "stepName": "tail"}}, nil)
	}
	first, _ := run("initial", "shared")
	f.until(func() bool { n, _ := f.counts(); return n == 1 })
	next, _ := run("ensure same repository", "shared")
	f.tickOnce()
	if n, _ := f.counts(); n != 1 || f.state(next) == "success" {
		t.Fatal("second graph bypassed an in-flight creation for the same repository")
	}
	f.mode("", "ready")
	f.until(func() bool { return f.state(first) == "success" && f.state(next) == "success" })
	if a, b := f.work(first).ecrOutputs["repository"], f.work(next).ecrOutputs["repository"]; a != b || a.RepoID != "repo-shared" {
		t.Fatal("a permanent repository ID did not survive a separate authorized job")
	}
	f.mutex.Lock()
	f.forcedID = "repo-shared"
	f.mutex.Unlock()
	conflicting, task := run("wrong physical repository", "alien")
	f.until(func() bool { n, _ := f.counts(); return n == 3 })
	f.tickOnce()
	if f.work(conflicting).ecrOutputs["repository"].RepoID != "" || f.state(task) != "running" || f.state(f.task(conflicting, "tail")) == "success" {
		t.Fatal("reused physical ID reached another repository")
	}
}

func TestECRScopeAdmissionAndDictionaryRecheckPostgres(t *testing.T) {
	f := newECRFlow(t)
	step := f.step("demo", "create")
	step["hedsRegionCode"] = "west"
	model := f.model("outside", []document{step})
	f.post(DeployPrefix+"/deployApp", ecrTestApp, document{"amId": model, "jobName": "outside", "regions": "default", "timeOut": 55}, "201")
	if n := f.count("SELECT count(*) FROM liveops_appmodel_runtime_work"); n != 0 {
		t.Fatal("invalid static scope created work")
	}
	if _, err := f.s.db.Exec("INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_ext_value1) VALUES('ecr_private','fixture','dictionary-value')"); err != nil {
		t.Fatal(err)
	}
	step = f.step("config", "create")
	step["repoDesc"] = "{Fn::envVal(ecr_private)}"
	job, task := f.saveRun("from dictionary", []document{step, {"stepType": "startStep", "stepName": "tail"}}, nil)
	f.until(func() bool { n, _ := f.counts(); return n == 1 })
	before := f.work(job)
	if before.stackSteps[task].Input.ECR.Repository.RepoDesc != "dictionary-value" || !before.stackSteps[task].Input.FunctionReads.Dictionary {
		t.Fatal("expanded input or permission evidence missing")
	}
	f.dictionary = false
	_, q := f.counts()
	f.tickOnce()
	if _, reads := f.counts(); reads != q {
		t.Fatal("update to source permissions was bypassed by a pending poll")
	}
	f.dictionary = true
	f.mode("", "ready")
	f.until(func() bool { return f.state(job) == "success" })
}

func TestECRDisabledGraphAndOriginalBoolean(t *testing.T) {
	for _, value := range []string{"1", "Y", "y", "T", "TrUe"} {
		if got, err := ecrReadOnly(value); err != nil || !got {
			t.Fatalf("original true %q: %v", value, err)
		}
	}
	for _, value := range []string{"", "0", "N", "F", "f", "null", "NULL", "FaLsE"} {
		if got, err := ecrReadOnly(value); err != nil || got {
			t.Fatalf("original false %q: %v", value, err)
		}
	}
	for _, value := range []string{"n", "t", "NuLl", " true ", "yes", "2"} {
		if _, err := ecrReadOnly(value); err == nil {
			t.Fatalf("invalid original boolean accepted %q", value)
		}
	}
	f := newECRFlow(t)
	disabled := f.step("skip", "skip")
	disabled["disable"] = true
	disabled["projectId"] = "absent-cloud"
	xac := document{"stepType": "xacDeploy", "stepName": "skipped XAC", "disable": true, "stackName": "test-stack", "templateBody": "{}", "appid": ecrTestApp, "env": "fixture"}
	f.mode("", "ready")
	job, _ := f.saveRun("different disabled resource", []document{disabled, xac, f.step("real", "real")}, nil)
	f.until(func() bool { return f.state(job) == "success" })
	if n, q := f.counts(); n != 1 || q != 1 {
		t.Fatal("disabled resource triggered an external call", n, q)
	}
}

func TestECROptionalFieldsOnTheWirePostgres(t *testing.T) {
	f := newECRFlow(t)
	f.mode("", "ready")
	a, b := f.step("omitted", "first"), f.step("explicit", "next")
	delete(a, "repoType")
	delete(a, "repoDesc")
	delete(a, "readonly")
	b["repoType"], b["repoDesc"] = "", ""
	job, _ := f.saveRun("source presence", []document{a, b}, nil)
	f.until(func() bool { return f.state(job) == "success" })
	f.mutex.Lock()
	defer f.mutex.Unlock()
	if len(f.creates) != 2 || f.creates[0]["readonly"] != false {
		t.Fatal("wrong default read-only flag or create count")
	}
	for _, field := range []string{"repoType", "repoDesc"} {
		if _, sent := f.creates[0][field]; sent {
			t.Fatalf("omitted %s was sent", field)
		}
		if v, present := f.creates[1][field]; !present || v != "" {
			t.Fatalf("explicitly empty %s did not reach the site", field)
		}
	}
}
