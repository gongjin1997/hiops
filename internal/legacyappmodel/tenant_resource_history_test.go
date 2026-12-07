package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyobject"
)

func TestAppModelHistoricalTenantOrderReconcilesWithoutNewCompute(t *testing.T) {
	type environment struct {
		name, edgeIP, masterIP string
		db                     *sql.DB
		polls, cmdb, checks    atomic.Int32
		remote                 *httptest.Server
	}
	a := &environment{name: "env-a", edgeIP: "192.0.2.31", masterIP: "192.0.2.32", db: modelDB(t)}
	b := &environment{name: "env-b", edgeIP: "192.0.2.41", masterIP: "192.0.2.42", db: modelDB(t)}
	const order = "same-order"
	const secret = "synthetic-fixture"
	cred := strings.Repeat("13", 32)
	for _, env := range []*environment{a, b} {
		env.remote = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get("appkey")
			if r.URL.Path != "/runtime" || r.Method != "POST" {
				t.Error("invalid runtime request")
				w.WriteHeader(400)
				return
			}
			var response document
			switch key {
			case "token-" + env.name:
				if r.Header.Get("appid") != "provider-"+env.name {
					t.Error("token scope crossed environments")
				}
				response = document{"access_token": "token"}
			case "job-" + env.name:
				if r.Header.Get("jobid") != "pending-edge" || r.Header.Get("appid") != "provider-"+env.name {
					t.Error("lookup changed accepted identity")
				}
				env.polls.Add(1)
				response = document{"data": document{"attributes": document{"status": "3"}}}
			case "detail-" + env.name:
				if r.Header.Get("instance-id") != "edge" || r.Header.Get("appid") != "provider-"+env.name {
					t.Error("detail changed accepted identity")
				}
				response = document{"data": document{"attributes": document{"name": "edge", "ip_address": env.edgeIP, "status": "Running"}}}
			case "master-" + env.name:
				var body document
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.string("masterIp") != env.masterIP || r.Header.Get("appid") != env.name {
					t.Error("Master lookup escaped environment")
				}
				env.checks.Add(1)
				response = document{"list": []document{{"masterIp": env.masterIP, "runningStatus": "ok"}}}
			case "cmdb-" + env.name:
				var body []document
				if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || body[0].string("value") != "edge/"+env.edgeIP || body[1].string("value") != "master/"+env.masterIP ||
					r.Header.Get("appid") != env.name {
					t.Error("CMDB report escaped environment")
				}
				env.cmdb.Add(1)
				response = document{"code": "200", "data": document{"status": "200"}}
			default:
				t.Error("provider received an unconfigured operation")
				w.WriteHeader(400)
				return
			}
			json.NewEncoder(w).Encode(response)
		}))
		defer env.remote.Close()
		mux := http.NewServeMux()
		RegisterWithStorage(mux, env.db, func(h http.Handler) http.Handler { return h }, nil, nil, legacyobject.ObjectStore{}, cred)
		raw, _ := json.Marshal(document{"useCommission": false, "enterprise": "enterprise", "project": "provider-" + env.name, "account": "account", "secret": secret})
		appDeployFixture(t, mux)("POST", CloudAccountPrefix+"/save", env.name, string(raw), "200")
		seed := func(family, id string, row document) {
			t.Helper()
			data, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = env.db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", family, id, data); err != nil {
				t.Fatal(err)
			}
		}
		seed(resourceOrderFamily, order, document{"appId": env.name, "createBy": "trusted-account", "enterpriseId": "enterprise", "projectId": "provider-" + env.name, "account": "account", "status": "running"})
		for i, kind := range []string{"resouce_apply_E4x", "resouce_apply_Master", "intstall_initEnv", "check_InitEnv", "check_Master_Status", "report_CMDB", "service_openSer"} {
			row := document{"opsId": order, "orderBy": i + 1, "taskType": kind, "status": "create"}
			switch i {
			case 0:
				row["status"], row["execBody"] = "running", `{"taskId":"old-edge"}`
			case 1:
				row["status"], row["execBody"] = "success", document{"taskId": "old-master"}
			case 2, 3, 4:
				row["status"] = "success"
			}
			seed(resourceTaskFamily, kind, row)
		}
		seed(ec2TaskFamily, "old-edge", document{"appid": "provider-" + env.name, "enterprise": "enterprise", "account": "account", "status": "running", "userId": "trusted-account", "number": 1,
			"ec2List": []document{{"id": "edge", "job_id": "pending-edge", "host_name": "default", "ip_address": "default"}}})
		seed(ec2TaskFamily, "old-master", document{"appid": "provider-" + env.name, "enterprise": "enterprise", "account": "account", "status": "success", "userId": "trusted-account", "number": 1,
			"ec2List": []document{{"id": "master", "job_id": "confirmed-master", "host_name": "master", "ip_address": env.masterIP, "status": "Running", "password": "old-plaintext-fixture"}}})
	}
	makeProviders := func() map[string]*Provider {
		t.Helper()
		bindings := map[string]tenantRuntimeBinding{}
		for _, env := range []*environment{a, b} {
			bindings[env.name] = tenantRuntimeBinding{Endpoint: env.remote.URL + "/runtime", TokenKey: "token-" + env.name,
				EC2JobKey: "job-" + env.name, EC2DetailKey: "detail-" + env.name, MasterQueryKey: "master-" + env.name, TenantCMDBReportKey: "cmdb-" + env.name}
		}
		raw, _ := json.Marshal(bindings)
		providers, err := DecodeTenantResourceProviders(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		for _, env := range []*environment{a, b} {
			providers[env.name].cloudRuntime.client.Transport = env.remote.Client().Transport
		}
		return providers
	}
	state := func(env *environment, family, id, key string) string {
		t.Helper()
		var value string
		if err := env.db.QueryRow("SELECT coalesce(payload->>$3,'') FROM liveops_deployment_doc WHERE family=$1 AND id=$2", family, id, key).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	advance := func(env *environment, provider *Provider) {
		t.Helper()
		if _, err := env.db.Exec("UPDATE liveops_deployment_doc SET payload=payload-'workerCheckedAt' WHERE family=$1", resourceOrderFamily); err != nil {
			t.Fatal(err)
		}
		sources := StorageSources{CredentialKey: cred, ResourceAgent: func(ctx context.Context, w ResourceAgentWork) (ResourceAgentReceipt, error) {
			if w.AppID != env.name || w.OrderID != order || w.Action != "status" || w.Attempt < 1 ||
				(w.InstanceID != "edge" || w.Address != env.edgeIP) && (w.InstanceID != "master" || w.Address != env.masterIP) {
				t.Error("historical record requested an unscoped node action")
				return ResourceAgentReceipt{Status: "binding-changed"}, nil
			}
			return ResourceAgentReceipt{Status: "succeeded", State: "active", NodeID: env.name + "-" + w.InstanceID,
				WorkID: w.TaskID + "-" + w.InstanceID, HostName: w.HostName, Address: w.Address}, nil
		}}
		check := func(_ context.Context, actor string) (bool, error) { return actor == "trusted-account", nil }
		if err := ReconcileEnvironment(t.Context(), env.db, env.name, env.name, provider, sources, check, nil); err != nil {
			t.Fatal(err)
		}
	}
	providers := makeProviders()
	advance(b, nil)
	if state(b, resourceOrderFamily, order, "executor") != "" || b.polls.Load() != 0 {
		t.Fatal("unregistered environment adopted an external order")
	}
	before := http.NewServeMux()
	Register(before, b.db, func(h http.Handler) http.Handler { return h }, nil)
	beforeCall := appDeployFixture(t, before)
	beforeCall("POST", ResourceStackPrefix+"/modifyStatckStatus", b.name, `{"stackId":"same-order","newStatus":"stop"}`, "200")
	advance(b, providers[b.name])
	if b.polls.Load() != 0 {
		t.Fatal("a paused imported order was adopted")
	}
	beforeCall("POST", ResourceStackPrefix+"/modifyStatckStatus", b.name, `{"stackId":"same-order","newStatus":"running"}`, "200")
	advance(a, providers[a.name])
	if state(a, resourceOrderFamily, order, "providerPhase") != "requires-initialization-check" || a.polls.Load() != 1 {
		t.Fatalf("existing EC2 job was not reconciled: phase=%q polls=%d ec2=%q edgeStep=%q", state(a, resourceOrderFamily, order, "providerPhase"), a.polls.Load(), state(a, ec2TaskFamily, "old-edge", "providerPhase"), state(a, resourceTaskFamily, "resouce_apply_E4x", "providerJobId"))
	}
	mux := http.NewServeMux()
	RegisterWithProvider(mux, a.db, func(h http.Handler) http.Handler { return h }, nil, providers[a.name])
	call := appDeployFixture(t, mux)
	call("POST", ResourceStackPrefix+"/modifyStatckStatus", a.name, `{"stackId":"same-order","newStatus":"stop"}`, "200")
	providers = makeProviders()
	advance(a, providers[a.name])
	if state(a, resourceOrderFamily, order, "status") != "stop" || a.cmdb.Load() != 0 {
		t.Fatal("paused order moved after restart")
	}
	call("POST", ResourceStackPrefix+"/modifyStatckStatus", a.name, `{"stackId":"same-order","newStatus":"running"}`, "200")
	for range 4 {
		advance(a, providers[a.name])
	}
	for range 5 {
		advance(b, providers[b.name])
	}
	for _, env := range []*environment{a, b} {
		if state(env, resourceOrderFamily, order, "status") != "success" || env.polls.Load() != 1 || env.checks.Load() != 1 || env.cmdb.Load() != 1 ||
			state(env, resourceTaskFamily, "service_openSer", "providerPhase") != "reserved-noop" {
			t.Fatalf("%s did not finish from its own receipts: phase=%s polls=%d master=%d cmdb=%d", env.name,
				state(env, resourceOrderFamily, order, "providerPhase"), env.polls.Load(), env.checks.Load(), env.cmdb.Load())
		}
		const fixtureTenant = "fixture-tenant"
		raw, _ := json.Marshal(document{"appId": env.name, "enterpriseId": "enterprise", "projectId": "provider-" + env.name,
			"projectName": "original-project", "account": "account"})
		if _, err := env.db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", tenantFamily, fixtureTenant, raw); err != nil {
			t.Fatal(err)
		}
		api := http.NewServeMux()
		RegisterWithStorage(api, env.db, func(h http.Handler) http.Handler { return h }, nil, providers[env.name], legacyobject.ObjectStore{}, cred)
		replayed := appDeployFixture(t, api)("POST", TenantPrefix+"/createSubTenant", env.name, string(raw), "200")
		if objectField(replayed, "data").string("id") != order {
			t.Fatal("recovery-only subscription did not return the accepted order", replayed)
		}
		if env.polls.Load() != 1 || env.checks.Load() != 1 || env.cmdb.Load() != 1 {
			t.Fatal("resubmitting a completed tenant order contacted an external provider")
		}
		if strings.Contains(state(env, ec2TaskFamily, "old-master", "ec2List"), "old-plaintext-fixture") {
			t.Fatal("old cloud password was retained in instance view")
		}
	}
}

func TestAppModelHistoricalTenantCMDBKeepsUnconfirmedAndLateReceipts(t *testing.T) {
	db := modelDB(t)
	seed := func(family, id string, row document) {
		t.Helper()
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", family, id, raw); err != nil {
			t.Fatal(err)
		}
	}
	const app = "owner"
	for _, status := range []string{"late", "uncertain"} {
		order := document{"appId": app, "executor": tenantResourceExecutor, "status": "stop", "pausedPhase": "requires-cmdb-report",
			"providerPhase": "requires-cmdb-report", "stopScope": "scheduler", "createBy": "trusted-account"}
		seed(resourceOrderFamily, status, order)
		for i, kind := range []string{"resouce_apply_E4x", "resouce_apply_Master", "intstall_initEnv", "check_InitEnv", "check_Master_Status", "report_CMDB", "service_openSer"} {
			row := document{"appId": app, "opsId": status, "executor": tenantResourceExecutor, "orderBy": i + 1, "taskType": kind, "status": "success"}
			switch kind {
			case "report_CMDB":
				row["status"], row["stopScope"], row["pausedStatus"], row["cmdbAttempt"] = "stop", "scheduler", "running", status+"-attempt"
			case "service_openSer":
				row["status"], row["stopScope"], row["pausedStatus"] = "stop", "scheduler", "create"
			}
			seed(resourceTaskFamily, status+"-"+kind, row)
		}
	}
	s := service{db: db}
	for _, scenario := range []struct {
		order   string
		success bool
	}{{"late", true}, {"uncertain", false}} {
		work := &tenantCMDBWork{app: app, order: scenario.order, task: scenario.order + "-report_CMDB", attempt: scenario.order + "-attempt"}
		if err := s.finishTenantCMDBReport(t.Context(), work, scenario.success, scenario.success); err != nil {
			t.Fatal(err)
		}
		if err := s.finishTenantCMDBReport(t.Context(), work, !scenario.success, true); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	Register(mux, db, func(next http.Handler) http.Handler { return next }, nil)
	call := appDeployFixture(t, mux)
	for _, order := range []string{"late", "uncertain"} {
		call("POST", ResourceStackPrefix+"/modifyStatckStatus", app, `{"stackId":"`+order+`","newStatus":"running"}`, "200")
		if err := s.finishReservedTenantServices(t.Context(), app, order); err != nil {
			t.Fatal(err)
		}
	}
	var report, phase, status string
	for _, scenario := range []struct{ order, report, phase, status string }{
		{"late", "success", "finished", "success"},
		{"uncertain", "running", "requires-cmdb-report", "running"},
	} {
		if err := db.QueryRow(`SELECT o.payload->>'status',o.payload->>'providerPhase',t.payload->>'status'
 FROM liveops_deployment_doc o CROSS JOIN liveops_deployment_doc t WHERE o.family=$1 AND o.id=$2 AND t.family=$3 AND t.id=$4`,
			resourceOrderFamily, scenario.order, resourceTaskFamily, scenario.order+"-report_CMDB").Scan(&status, &phase, &report); err != nil ||
			status != scenario.status || phase != scenario.phase || report != scenario.report {
			t.Fatalf("%s: %s/%s/%s %v", scenario.order, status, phase, report, err)
		}
		if scenario.order == "uncertain" {
			if work, err := s.claimTenantCMDBReport(t.Context(), app, scenario.order); err == nil && work != nil {
				t.Fatal("an unconfirmed provider write was replayed")
			}
		}
	}
}

func TestAppModelHistoricalEnvironmentDeploymentRequiresOwnedJob(t *testing.T) {
	db := modelDB(t)
	const app, order = "owned", "env-order"
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ($1,$2,'{"appId":"owned","executor":"cloud-environment","historicalResourceOrder":true,"status":"running","providerPhase":"requires-environment-deployment"}'),
 ($3,'init','{"appId":"owned","opsId":"env-order","executor":"cloud-environment","taskType":"initEnv","status":"success","providerPhase":"agent-confirmed"}'),
 ($3,'master','{"appId":"owned","opsId":"env-order","executor":"cloud-environment","taskType":"reportMaster","status":"success","providerPhase":"master-confirmed"}'),
 ($3,'deploy','{"appId":"owned","opsId":"env-order","executor":"cloud-environment","taskType":"deployApp","status":"running","execBody":{"appModuleId":"app-model","job_id":"old-job"}}'),
 ($4,'old-job','{"appId":"outside","opsId":"env-order","amId":"app-model","status":"success"}')`, resourceOrderFamily, order, resourceTaskFamily, modelJobFamily); err != nil {
		t.Fatal(err)
	}
	read := func(family, id string) string {
		t.Helper()
		var state string
		if err := db.QueryRow("SELECT payload->>'status' FROM liveops_deployment_doc WHERE family=$1 AND id=$2", family, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	for _, fixture := range []struct{ app, order, job, expect string }{
		{"outside", "env-order", "success", "running"},
		{"owned", "outside-order", "success", "running"},
		{"owned", "env-order", "running", "running"},
		{"owned", "env-order", "success", "success"},
	} {
		if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload || jsonb_build_object(
 'appId',$2::text,'opsId',$3::text,'status',$4::text) WHERE family=$1 AND id='old-job'`,
			modelJobFamily, fixture.app, fixture.order, fixture.job); err != nil {
			t.Fatal(err)
		}
		worker := service{db: db}
		if err := worker.refreshEnvironmentDeployments(t.Context(), app, order); err != nil {
			t.Fatal(err)
		}
		if read(resourceOrderFamily, order) != fixture.expect || read(resourceTaskFamily, "deploy") != fixture.expect {
			t.Fatalf("imported environment deployment: expected %q", fixture.expect)
		}
	}
	var jobCount int
	if err := db.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1", modelJobFamily).Scan(&jobCount); err != nil || jobCount != 1 {
		t.Fatal("existing deployment created another job", jobCount, err)
	}
}
