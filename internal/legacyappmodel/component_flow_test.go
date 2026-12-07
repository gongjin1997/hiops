package legacyappmodel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type componentTestSite struct {
	mu                                                  sync.Mutex
	server                                              *httptest.Server
	state, attempt, receipt, name, correlation, cluster string
	missingID                                           bool
	creates, queries                                    int
}

func newComponentFlow(t *testing.T) (*ecrFlow, *componentTestSite) {
	f := newECRFlow(t)
	station := &componentTestSite{state: "0", receipt: "component-run-1", cluster: "fixture-cluster"}
	station.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		station.mu.Lock()
		defer station.mu.Unlock()
		if r.Header.Get("userid") != ecrTestActor || r.Header.Get("appid") != ecrTestApp || r.Header.Get("Authorization") != "component-fixture-secret" {
			t.Error("incorrect component gateway identity")
		}
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		attrs := document{}
		switch r.Header.Get("appKey") {
		case "component-create":
			station.creates++
			station.attempt = r.Header.Get(xacRequestIDHeader)
			station.name = objectField(objectField(body, "data"), "attributes").string("name")
			if !validXACAttempt(station.attempt) || r.Header.Get("clusterId") != station.cluster || r.Header.Get("jobId") != "" {
				t.Error("missing create ownership")
			}
			if !station.missingID {
				attrs["jobId"] = station.receipt
			}
		case "component-detail":
			station.queries++
			if r.Header.Get("jobId") != station.receipt || r.Header.Get("clusterId") != "" || r.Header.Get(xacRequestIDHeader) != "" || len(body) != 0 {
				t.Error("query did not use only the acknowledged remote ID")
			}
			attrs["jobId"], attrs["name"], attrs["clusterId"] = station.receipt, station.name, station.cluster
			if station.correlation == "match" {
				attrs["requestId"] = station.attempt
			} else if station.correlation != "" {
				attrs["requestId"] = station.correlation
			}
			if station.state != "" {
				attrs["status"] = station.state
			}
		default:
			t.Error("unregistered gateway operation")
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200", "data": document{"data": document{"attributes": attrs}}})
	}))
	t.Cleanup(station.server.Close)
	conf := ComponentProviderConfig{LocalApp: ecrTestApp, Clusters: []ComponentClusterConfig{{ID: "fixture-cluster", Backend: "runtime", HICApp: "fixture-agent", CreateKey: "component-create", QueryKey: "component-detail", ComponentRuntimeContext: ComponentRuntimeContext{Enterprise: "org", Account: "fixture-account"}, ComponentKubeConfig: ComponentKubeConfig{Endpoint: station.server.URL, Authorization: "component-fixture-secret"}}}}
	registration, err := NewComponentProvider(ecrTestEnv, conf)
	if err != nil {
		t.Fatal(err)
	}
	registration.clusters["fixture-cluster"].runtime.client.Transport = station.server.Client().Transport
	f.s.provider = f.s.provider.WithComponentProvider(registration)
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.s.db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider, StorageSources{CredentialKey: f.s.credentialKey, ParameterApp: ecrTestApp, ParameterEnvironment: ecrTestEnv, AuthorizeCSBStack: f.s.authorizeCSBStack, AuthorizeDeploymentDictionary: f.s.authorizeDeploymentDictionary})
	f.call = appDeployFixture(t, mux)
	return f, station
}

func componentTestStep() document {
	return document{"stepType": componentStepType, "stepName": "component", "clusterId": "${cluster}", "imageName": "${image}", "name": "fixture-web", "type": "deployment", "instances": "1", "serviceStatus": "enable"}
}
func componentTestInputs() []document {
	return []document{{"key": "cluster", "type": "string", "value": "fixture-cluster"}, {"key": "image", "type": "string", "value": "registry.test/scope/demo:v1"}}
}
func (s *componentTestSite) update(fn func(*componentTestSite)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}
func (s *componentTestSite) count() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.creates, s.queries
}

func TestComponentGraphReceiptAndScopePostgres(t *testing.T) {
	f, station := newComponentFlow(t)
	step := componentTestStep()
	step["outParam"] = "bogus"
	job, task := f.saveRun("component accepted", []document{step, {"stepType": "startStep", "stepName": "tail"}}, componentTestInputs())
	f.until(func() bool { _, q := station.count(); return q > 0 })
	w := f.work(job)
	spec := w.stackSteps[task].Input.Component
	if !validComponentGraph(w, f.public(job)) || spec.Target == "" || spec.Spec.ImageName != "registry.test/scope/demo:v1" || w.inputs["bogus"] != nil {
		t.Fatal("sealed graph, resolved image or nonexistent component output")
	}
	execution, err := readResourceExecution(f.public(task))
	if err != nil || execution.string("jobId") != station.receipt || f.public(task).string("jobId") != job {
		t.Fatal("local and site job identifiers were not preserved separately")
	}
	stable := f.s.provider.component
	f.s.provider = f.s.provider.WithComponentProvider(nil)
	_, before := station.count()
	f.tickOnce()
	if _, q := station.count(); q != before {
		t.Fatal("queried a removed target")
	}
	f.s.provider = f.s.provider.WithComponentProvider(stable)
	station.update(func(s *componentTestSite) { s.state = "4" })
	f.until(func() bool { return f.state(job) == "success" })
	if c, _ := station.count(); c != 1 || f.state(f.task(job, "tail")) != "success" {
		t.Fatal("component restarted or real successor was lost")
	}
	visible, _ := json.Marshal(f.public(task))
	if strings.Contains(string(visible), "component-fixture-secret") || strings.Contains(string(visible), "fixture-account") {
		t.Fatal("private station configuration in task")
	}
}
func TestComponentUnknownReceiptRequiresIndependentProofPostgres(t *testing.T) {
	f, station := newComponentFlow(t)
	station.update(func(s *componentTestSite) { s.missingID = true })
	job, task := f.saveRun("unconfirmed component", []document{componentTestStep(), {"stepType": "startStep", "stepName": "tail"}}, componentTestInputs())
	f.until(func() bool { c, _ := station.count(); return c == 1 })
	for range 2 {
		f.tickOnce()
	}
	if c, q := station.count(); c != 1 || q != 0 {
		t.Fatal("unknown create was replayed")
	}
	query := document{"jobId": job, "taskId": task, "componentJobId": station.receipt}
	f.post(ReconcileComponentReceiptPath, "foreign", query, "201")
	f.post(ReconcileComponentReceiptPath, ecrTestApp, query, "201")
	station.update(func(s *componentTestSite) { s.correlation = "another-attempt" })
	f.post(ReconcileComponentReceiptPath, ecrTestApp, query, "201")
	station.update(func(s *componentTestSite) { s.correlation = "match"; s.state = "4" })
	f.post(ReconcileComponentReceiptPath, ecrTestApp, query, "200")
	f.until(func() bool { return f.state(job) == "success" })
	f.post(ReconcileComponentReceiptPath, ecrTestApp, query, "200")
	if c, _ := station.count(); c != 1 {
		t.Fatal("recovery submitted another create")
	}
	execution, err := readResourceExecution(f.public(task))
	if err != nil || execution.string("jobId") != station.receipt || execution["componentJobId"] != nil {
		t.Fatal("recovery changed the original execBody receipt field")
	}
}
func TestComponentTerminalGrantAndTimeoutPostgres(t *testing.T) {
	for _, mode := range []string{"missing", "5", "6", "revoked", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			f, station := newComponentFlow(t)
			job, task := f.saveRun("component state "+mode, []document{componentTestStep(), {"stepType": "startStep", "stepName": "tail"}}, componentTestInputs())
			f.until(func() bool { c, _ := station.count(); return c == 1 })
			switch mode {
			case "revoked":
				f.permit = false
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
				step.Deadline = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
				if err = f.s.saveStackStep(t.Context(), tx, w, task, step); err != nil {
					t.Fatal(err)
				}
				if err = tx.Commit(); err != nil {
					t.Fatal(err)
				}
			default:
				station.update(func(s *componentTestSite) {
					s.state = mode
					if mode == "missing" {
						s.state = ""
					}
				})
			}
			f.until(func() bool { return f.state(job) == "fail" })
			f.permit = true
			station.update(func(s *componentTestSite) { s.state = "4" })
			if mode == "missing" || mode == "revoked" || mode == "timeout" {
				f.post(ReconcileComponentReceiptPath, ecrTestApp, document{"jobId": job, "taskId": task, "componentJobId": station.receipt}, "200")
			}
			if f.state(job) != "fail" || f.state(f.task(job, "tail")) == "success" {
				t.Fatal("late receipt released the successor")
			}
		})
	}
}
func TestComponentMixedGraphAndEnvironmentAdmissionPostgres(t *testing.T) {
	f, station := newComponentFlow(t)
	invalid := componentTestInputs()
	invalid[0]["value"] = "unregistered-cluster"
	model := f.model("source component", []document{componentTestStep()})
	f.post(DeployPrefix+"/deployApp", ecrTestApp, document{"amId": model, "jobName": "outside", "regions": "default", "inputParams": invalid}, "201")
	if c, _ := station.count(); c != 0 || f.count("SELECT count(*) FROM liveops_appmodel_runtime_work") != 0 {
		t.Fatal("foreign target created work")
	}
	skip := componentTestStep()
	skip["disable"] = true
	skip["stepName"] = "skipped component"
	f.mode("", "ready")
	station.update(func(s *componentTestSite) { s.state = "4" })
	job, _ := f.saveRun("mixed resources", []document{skip, f.step("app", "repository"), componentTestStep(), {"stepType": "startStep", "stepName": "tail"}}, componentTestInputs())
	f.until(func() bool { return f.state(job) == "success" })
	if c, _ := station.count(); c != 1 {
		t.Fatal("disabled component issued a request")
	}
	if c, _ := f.counts(); c != 1 {
		t.Fatal("preceding repository did not run")
	}
}

func TestComponentOriginalGraphEntriesPostgres(t *testing.T) {
	for _, kind := range []string{"group", "inline", "common", "app"} {
		t.Run(kind, func(t *testing.T) {
			f, station := newComponentFlow(t)
			station.update(func(s *componentTestSite) { s.state = "4" })
			steps := []document{componentTestStep(), {"stepType": "startStep", "stepName": "child tail"}}
			params := componentTestInputs()
			origin := DeployPrefix + "/deployApp"
			var root, group string
			switch kind {
			case "group":
				model := f.model("component member", steps)
				origin = GroupPrefix + "/deploy"
				f.post(GroupPrefix+"/save", ecrTestApp, document{"groupName": "component group", "groupVersion": "1", "serviceName": "test", "microService": "application", "amMembers": []document{{"amId": model, "aliaName": "component"}}}, "200")
				saved := f.post(GroupPrefix+"/query", ecrTestApp, document{"groupName": "component group"}, "200").objects("data")[0]
				run := objectField(f.post(origin, ecrTestApp, document{"groupId": saved.string("id"), "jobName": "component group", "timeout": 120, "inputParams": params}, "200"), "data")
				group = run.string("id")
				root = run.objects("groupMembers")[0].string("jobId")
			case "inline":
				origin = IACJobPrefix + "/template/deploy"
				raw, _ := json.Marshal(document{"amId": "inline-component", "amName": "fixture inline component", "amType": "app", "amVersion": "1", "share": "N", "steps": steps})
				root = objectField(f.post(origin, ecrTestApp, document{"modelFormat": "json", "model": string(raw), "kittingVersion": "1", "inputParams": document{"cluster": "fixture-cluster", "image": "registry.test/test:v1"}}, "200"), "data").string("jobId")
			default:
				var model string
				if kind == "common" {
					nested, _ := json.Marshal(document{"steps": steps})
					model = f.model("component wrapper", []document{{"stepType": "common", "stepName": "nested", "yamlString": string(nested)}, {"stepType": "startStep", "stepName": "parent tail"}})
				} else {
					child := f.model("component child", steps)
					model = f.post(Prefix+"/save", ecrTestApp, document{"amName": "component parent", "amVersion": "1", "amType": "cluster", "share": "N", "steps": []document{{"stepType": "app", "stepName": "nested", "amType": "app", "amId": child, "stepParams": []document{}}, {"stepType": "startStep", "stepName": "parent tail"}}}, "200").string("data")
				}
				root = f.post(origin, ecrTestApp, document{"amId": model, "regions": "default", "timeOut": 120, "jobName": "nested component", "inputParams": params}, "200").string("jobId")
			}
			if root == "" {
				t.Fatal("missing job")
			}
			f.until(func() bool { return f.state(root) == "success" && (group == "" || f.state(group) == "success") })
			if c, q := station.count(); c != 1 || q != 1 {
				t.Fatal("incorrect creation and read counts for original entry", kind, c, q)
			}
			var job string
			if err := f.s.db.QueryRow("SELECT job_id FROM liveops_appmodel_csb_stack_receipt WHERE state='success'").Scan(&job); err != nil {
				t.Fatal(err)
			}
			if f.work(job).action != origin {
				t.Fatal("worker lost originating action")
			}
		})
	}
}
