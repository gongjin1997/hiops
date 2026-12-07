package legacyappmodel

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestEKSScheduledOriginalClusterAndComponentPostgres(t *testing.T) {
	f, component := newComponentFlow(t)
	component.update(func(c *componentTestSite) { c.state = "4"; c.cluster = "new-uid-from-provider" })
	var mu sync.Mutex
	state := "1"
	created := false
	writes, queries := 0, 0
	station := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("userid") != ecrTestActor || r.Header.Get("appid") != ecrTestApp {
			t.Error("unexpected identity")
		}
		switch r.Header.Get("appKey") {
		case "create":
			writes++
			created = true
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"attributes": map[string]string{"clusterId": "new-uid-from-provider", "clusterName": "fixture-cluster-name"}}})
		case "query":
			queries++
			rows := []any{}
			if created {
				rows = append(rows, map[string]any{"attributes": map[string]string{"clusterName": "fixture-cluster-name", "clusterId": "new-uid-from-provider", "status": state}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": rows})
		default:
			t.Error("unexpected operation")
		}
	}))
	defer station.Close()
	conf := EKSProviderConfig{LocalApp: ecrTestApp, Sites: []EKSClusterSiteConfig{{ID: "registered", ComponentTarget: "fixture-cluster", Match: map[string]string{"appid": "cloud-svc", "enterpriseid": "org", "accountid": "fixture-account", "benifitAppid": ecrTestApp}, Runtime: &EKSRuntimeConfig{Endpoint: station.URL, Authorization: "Bearer isolated-eks-transport-credential", CreateKey: "create", QueryKey: "query", CAPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: station.Certificate().Raw}))}}}}
	p, err := NewEKSProvider(ecrTestEnv, conf)
	if err != nil {
		t.Fatal(err)
	}
	f.s.provider = f.s.provider.WithEKSProvider(p)
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.s.db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider, StorageSources{CredentialKey: f.s.credentialKey, ParameterApp: ecrTestApp, ParameterEnvironment: ecrTestEnv, AuthorizeCSBStack: f.s.authorizeCSBStack})
	f.call = appDeployFixture(t, mux)
	step := document{"stepType": "createEKS", "stepName": "request cluster", "outParam": "clusterResult"}
	successor := componentTestStep()
	successor["clusterId"] = "${clusterResult}"
	input := []document{{"key": "image", "type": "string", "value": "registry.test/apps/demo:v1"}}
	for _, field := range eksTemplateFields {
		key := field.expression[2 : len(field.expression)-1]
		v := "value"
		switch field.key {
		case "appid":
			v = "cloud-svc"
		case "accountid":
			v = "fixture-account"
		case "enterpriseid":
			v = "org"
		case "benifitAppid":
			v = ecrTestApp
		case "clusterName":
			v = "fixture-cluster-name"
		}
		input = append(input, document{"key": key, "type": "string", "value": v})
	}
	// A typed future UID cannot grant component access before the actual cluster succeeds.
	independent := f.model("later component", []document{componentTestStep()})
	submit := func(id, header, expected string) string {
		pars := componentTestInputs()
		pars[0]["value"] = id
		if header != "" {
			pars = append(pars, document{"key": eksHeaderOutput, "type": "string", "value": header})
		}
		return f.post(DeployPrefix+"/deployApp", ecrTestApp, document{"amId": independent, "regions": "default", "timeOut": "120", "jobName": "reuse", "inputParams": pars}, expected).string("jobId")
	}
	submit("new-uid-from-provider", "", "201")
	// A fully supplied, unregistered HIC tuple is refused in the admission transaction.
	outside := make([]document, 0, len(input))
	for _, x := range input {
		copy := document{}
		for k, v := range x {
			copy[k] = v
		}
		if x.string("key") == "accountid" {
			copy["value"] = "unregistered"
		}
		outside = append(outside, copy)
	}
	model := f.model("registration refusal", []document{step})
	f.post(DeployPrefix+"/deployApp", ecrTestApp, document{"amId": model, "regions": "default", "timeOut": "120", "jobName": "outside", "inputParams": outside}, "201")
	if f.count("SELECT count(*) FROM liveops_appmodel_runtime_work") != 0 {
		t.Fatal("unregistered cluster generated a private job")
	}
	job, task := f.saveRun("建群接组件", []document{step, successor, {"stepType": "startStep", "stepName": "tail"}}, input)

	waitForEKS := func(phase string, done func() bool) {
		t.Helper()
		for i := 0; i < 16; i++ {
			if done() {
				return
			}
			f.tickOnce()
		}
		if !done() {
			mu.Lock()
			clusterWrites, clusterQueries := writes, queries
			mu.Unlock()
			componentWrites, _ := component.count()
			t.Fatalf("%s: job %s step %s, cluster writes=%d queries=%d component writes=%d", phase, f.state(job), f.state(task), clusterWrites, clusterQueries, componentWrites)
		}
	}
	waitForEKS("first observation", func() bool { mu.Lock(); defer mu.Unlock(); return queries >= 2 })
	if f.work(job).inputs["clusterResult"] != nil {
		t.Fatal("pending releases cluster output")
	}
	if c, _ := component.count(); c != 0 {
		t.Fatal("component started before cluster ready")
	}
	prior := f.work(job).pendingAttempt.String
	p, err = NewEKSProvider(ecrTestEnv, conf)
	if err != nil {
		t.Fatal(err)
	}
	f.s.provider = f.s.provider.WithEKSProvider(p)
	mu.Lock()
	state = "2"
	mu.Unlock()
	waitForEKS("successful successor", func() bool { return f.state(job) == "success" })
	w := f.work(job)
	if w.inputs["clusterResult"].string("value") != "new-uid-from-provider" || w.inputs[eksHeaderOutput].string("value") == "" || w.stackSteps[task].Result != "success" || f.state(f.task(job, "tail")) != "success" {
		t.Fatal("cluster graph lost authoritative outputs", f.state(job))
	}
	observed := map[string]string{}
	for _, p := range f.public(job).objects("inputParams") {
		if p.string("key") == "clusterResult" || p.string("key") == eksHeaderOutput {
			observed[p.string("key")] = p.string("value")
		}
	}
	if observed["clusterResult"] != "new-uid-from-provider" || observed[eksHeaderOutput] == "" {
		t.Fatal("original job query did not return both published fields")
	}
	if c, _ := component.count(); c != 1 || prior == "" {
		t.Fatal("first handoff did not create exactly one component")
	}
	submit("made-up", "", "201")
	submit("new-uid-from-provider", `{"benifitprojectid":"owner","accountid":"another","enterpriseid":"org"}`, "201")
	// The registration and receipt survive pruning of a completed model job.
	if _, err := f.s.db.Exec("DELETE FROM liveops_appmodel_runtime_work WHERE job_id=$1", job); err != nil {
		t.Fatal(err)
	}
	component.update(func(c *componentTestSite) { c.receipt = "another-component-operation" })
	another := submit("new-uid-from-provider", "", "200")
	waitForEKS("reuse of verified UID", func() bool { return f.state(another) == "success" })
	// Rebinding the issuing scope cannot transfer a previously issued UID.
	conf.Sites[0].ID = "new-registration"
	newRegistry, err := NewEKSProvider(ecrTestEnv, conf)
	if err != nil {
		t.Fatal(err)
	}
	f.s.provider = f.s.provider.WithEKSProvider(newRegistry)
	mux = http.NewServeMux()
	RegisterWithStorageSources(mux, f.s.db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider, StorageSources{CredentialKey: f.s.credentialKey, ParameterApp: ecrTestApp, ParameterEnvironment: ecrTestEnv, AuthorizeCSBStack: f.s.authorizeCSBStack})
	f.call = appDeployFixture(t, mux)
	submit("new-uid-from-provider", "", "201")
	mu.Lock()
	defer mu.Unlock()
	if c, _ := component.count(); writes != 1 || c != 2 {
		t.Fatal("wrong number of cluster or component writes", writes, c)
	}
}
