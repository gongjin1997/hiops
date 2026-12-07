package legacyappmodel

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func eksLifecycleInputs() []document {
	inputs := make([]document, 0, len(eksTemplateFields))
	for _, field := range eksTemplateFields {
		value := "one"
		switch field.key {
		case "appid":
			value = "cloud-svc"
		case "accountid":
			value = "fixture-account"
		case "enterpriseid":
			value = "org"
		case "benifitAppid":
			value = ecrTestApp
		case "clusterName":
			value = "named-cluster"
		}
		inputs = append(inputs, document{"key": strings.TrimSuffix(strings.TrimPrefix(field.expression, "${"), "}"), "type": "string", "value": value})
	}
	return inputs
}

type eksLifecycleFixture struct {
	*ecrFlow
	config                            EKSProviderConfig
	status                            string
	created, refuseCreate, refuseRead bool
	writes, reads                     int
}

func newEKSLifecycleFixture(t *testing.T) *eksLifecycleFixture {
	t.Helper()
	f := &eksLifecycleFixture{ecrFlow: newECRFlow(t), status: "1"}
	// Each tick calls the gateway synchronously and returns only after the
	// response has been read and the local receipt transaction has committed.
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mutex.Lock()
		defer f.mutex.Unlock()
		switch r.Header.Get("appKey") {
		case "create":
			f.writes++
			if f.refuseCreate {
				_ = json.NewEncoder(w).Encode(document{"code": "201", "data": nil, "msg": "opaque rejection"})
				return
			}
			f.created = true
			_ = json.NewEncoder(w).Encode(document{"data": document{"attributes": document{"clusterId": "issued-id"}}})
		case "query":
			f.reads++
			if f.created && f.refuseRead {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			list := []any{}
			if f.created {
				list = append(list, document{"attributes": document{"clusterName": "named-cluster", "status": f.status, "clusterId": "issued-id"}})
			}
			_ = json.NewEncoder(w).Encode(document{"data": list})
		default:
			t.Error("unexpected operation")
		}
	}))
	t.Cleanup(s.Close)
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}))
	f.config = EKSProviderConfig{LocalApp: ecrTestApp, Sites: []EKSClusterSiteConfig{{ID: "cluster-route", Match: map[string]string{"appid": "cloud-svc", "accountid": "fixture-account", "enterpriseid": "org", "benifitAppid": ecrTestApp}, Runtime: &EKSRuntimeConfig{Endpoint: s.URL, CAPEM: cert, Authorization: "fixture-authorization", CreateKey: "create", QueryKey: "query"}}}}
	site, err := NewEKSProvider(ecrTestEnv, f.config)
	if err != nil {
		t.Fatal(err)
	}
	f.s.provider = f.s.provider.WithEKSProvider(site)
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.s.db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider, StorageSources{CredentialKey: f.s.credentialKey, ParameterApp: ecrTestApp, ParameterEnvironment: ecrTestEnv, AuthorizeCSBStack: f.s.authorizeCSBStack})
	f.call = appDeployFixture(t, mux)
	return f
}
func (f *eksLifecycleFixture) change(fn func()) { f.mutex.Lock(); defer f.mutex.Unlock(); fn() }
func (f *eksLifecycleFixture) numbers() (int, int) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	return f.writes, f.reads
}
func (f *eksLifecycleFixture) expire(job, task string) {
	tx, err := f.s.lockWrites(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	w, _, err := f.s.readRuntimeWork(f.t.Context(), tx, job, ecrTestApp)
	if err != nil {
		f.t.Fatal(err)
	}
	step := w.stackSteps[task]
	step.Deadline = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	if err = f.s.saveStackStep(f.t.Context(), tx, w, task, step); err != nil {
		f.t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
}
func eksLifecycleSteps(key string) []document {
	return []document{{"stepType": eksStepType, "stepName": "cluster", "outParam": key}, {"stepType": "startStep", "stepName": "tail"}}
}

func TestEKSStopExpiryAndPermissionsPostgres(t *testing.T) {
	for _, scenario := range []string{"stop", "expired-registration", "revoked", "read-refused", "create-rejected"} {
		t.Run(scenario, func(t *testing.T) {
			f := newEKSLifecycleFixture(t)
			f.refuseCreate = scenario == "create-rejected"
			job, task := f.saveRun("eks "+scenario, eksLifecycleSteps("cluster"), eksLifecycleInputs())
			f.until(func() bool { n, _ := f.numbers(); return n == 1 })
			start := f.work(job).pendingAttempt.String
			switch scenario {
			case "stop":
				f.post(DeployPrefix+"/modifyJobStatus", ecrTestApp, document{"jobId": job, "newStatus": "stop"}, "200")
				f.change(func() { f.status = "2" })
				f.until(func() bool {
					return f.count("SELECT count(*) FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1 AND state='success'", job) == 1
				})
				if f.work(job).inputs["cluster"] != nil || f.state(f.task(job, "tail")) == "success" {
					t.Fatal("paused job published or ran its successor")
				}
				f.post(DeployPrefix+"/modifyJobStatus", ecrTestApp, document{"jobId": job, "newStatus": "running"}, "200")
				f.until(func() bool { return f.state(job) == "success" })
				if f.work(job).inputs["cluster"].string("value") != "issued-id" {
					t.Fatal("missing deferred cluster and context")
				}
			case "create-rejected":
				f.until(func() bool { return f.state(job) == "fail" })
				if f.work(job).pendingTask.Valid || f.work(job).inputs["cluster"] != nil || f.count("SELECT count(*) FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1 AND state='rejected'", job) != 1 {
					t.Fatal("explicit create rejection remained an uncertain operation")
				}
			default:
				reg := f.s.provider.eks
				switch scenario {
				case "expired-registration":
					f.expire(job, task)
					f.s.provider = f.s.provider.WithEKSProvider(nil)
				case "revoked":
					f.permit = false
				case "read-refused":
					f.change(func() { f.refuseRead = true })
				}
				f.until(func() bool { return f.state(job) == "fail" })
				if f.work(job).inputs["cluster"] != nil || f.work(job).pendingAttempt.String != start {
					t.Fatal("late observation lost its sealed attempt or exposed a result")
				}
				f.s.provider = f.s.provider.WithEKSProvider(reg)
				f.permit = true
				f.change(func() { f.status = "2"; f.refuseRead = false })
				f.until(func() bool {
					return f.count("SELECT count(*) FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1 AND state='success' AND remote_id='issued-id'", job) == 1
				})
				if f.state(job) != "fail" || f.work(job).inputs["cluster"] != nil || f.state(f.task(job, "tail")) == "success" {
					t.Fatal("late cluster receipt resumed a terminal job")
				}
			}
			if n, _ := f.numbers(); n != 1 {
				t.Fatal("unexpected duplicate cluster create")
			}
		})
	}
}

func TestEKSOriginalGraphEntriesPostgres(t *testing.T) {
	for _, kind := range []string{"group", "inline", "common", "header-collision"} {
		t.Run(kind, func(t *testing.T) {
			f := newEKSLifecycleFixture(t)
			f.status = "2"
			steps := eksLifecycleSteps("output")
			params := eksLifecycleInputs()
			var job, group string
			switch kind {
			case "group":
				model := f.model("cluster group member", steps)
				f.post(GroupPrefix+"/save", ecrTestApp, document{"groupName": "eks group", "groupVersion": "1", "serviceName": "test", "microService": "app", "amMembers": []document{{"amId": model, "aliaName": "member"}}}, "200")
				def := f.post(GroupPrefix+"/query", ecrTestApp, document{"groupName": "eks group"}, "200").objects("data")[0]
				run := objectField(f.post(GroupPrefix+"/deploy", ecrTestApp, document{"groupId": def.string("id"), "timeout": 120, "jobName": "cluster group run", "inputParams": params}, "200"), "data")
				group = run.string("id")
				job = run.objects("groupMembers")[0].string("jobId")
			case "inline":
				raw, _ := json.Marshal(document{"amId": "inline-cluster", "amName": "inline cluster", "amVersion": "1", "amType": "app", "share": "N", "steps": steps})
				input := document{}
				for _, p := range params {
					input[p.string("key")] = p["value"]
				}
				job = objectField(f.post(IACJobPrefix+"/template/deploy", ecrTestApp, document{"kittingVersion": "1", "modelFormat": "json", "model": string(raw), "inputParams": input}, "200"), "data").string("jobId")
			case "common":
				raw, _ := json.Marshal(document{"steps": steps})
				model := f.model("cluster parent", []document{{"stepType": "common", "stepName": "nested", "yamlString": string(raw)}, {"stepType": "startStep", "stepName": "parent tail"}})
				job = f.post(DeployPrefix+"/deployApp", ecrTestApp, document{"amId": model, "jobName": "cluster parent", "regions": "default", "timeOut": 120, "inputParams": params}, "200").string("jobId")
			default:
				job, _ = f.saveRun("header last writer", eksLifecycleSteps(eksHeaderOutput), params)
			}
			f.until(func() bool { return f.state(job) == "success" && (group == "" || f.state(group) == "success") })
			w := f.work(job)
			if w.inputs[eksHeaderOutput].string("value") == "" || kind != "header-collision" && w.inputs["output"].string("value") != "issued-id" {
				t.Fatal("original output not delivered", kind)
			}
			if n, _ := f.numbers(); n != 1 {
				t.Fatal("more than one cluster write", kind)
			}
		})
	}
}
