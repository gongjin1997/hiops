package legacyappmodel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestComponentPauseAndServiceRecoveryPostgres(t *testing.T) {
	f := newECRFlow(t)
	var mu sync.Mutex
	objects := map[string]document{}
	writes := map[string]int{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			existing := objects[r.URL.Path]
			if existing == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(existing)
			return
		}
		if r.Method != http.MethodPost {
			t.Error("unexpected mutating method")
			w.WriteHeader(405)
			return
		}
		var object document
		if err := json.NewDecoder(r.Body).Decode(&object); err != nil {
			t.Error(err)
			return
		}
		kind := object.string("kind")
		writes[kind]++
		meta := object.componentObject("metadata")
		path := r.URL.Path + "/" + meta.string("name")
		if objects[path] != nil {
			t.Error("second POST for same object")
			w.WriteHeader(409)
			return
		}
		if kind == "Service" {
			meta["uid"] = componentFixtureServiceUID
		} else {
			meta["uid"], meta["generation"] = componentFixtureWorkloadUID, 1
			object["status"] = document{"observedGeneration": 1, "replicas": 1, "updatedReplicas": 1, "availableReplicas": 1, "readyReplicas": 1}
			// The apps/v1 response omits the default zero even when it appeared in the POST.
			delete(object.componentObject("spec"), "minReadySeconds")
		}
		objects[path] = object
		// The cluster committed the write, but the caller did not receive its result.
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	site, err := NewComponentProvider(ecrTestEnv, ComponentProviderConfig{LocalApp: ecrTestApp, Clusters: []ComponentClusterConfig{{ID: "fixture-cluster", Backend: "kubernetes", ComponentKubeConfig: ComponentKubeConfig{Endpoint: server.URL, Authorization: "fixture", Namespace: "fixture"}}}})
	if err != nil {
		t.Fatal(err)
	}
	site.clusters["fixture-cluster"].kube.client.Transport = server.Client().Transport
	f.s.provider = f.s.provider.WithComponentProvider(site)
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.s.db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider, StorageSources{CredentialKey: f.s.credentialKey, ParameterApp: ecrTestApp, ParameterEnvironment: ecrTestEnv, AuthorizeCSBStack: f.s.authorizeCSBStack})
	f.call = appDeployFixture(t, mux)
	job, task := f.saveRun("kubernetes response recovery", []document{componentTestStep(), {"stepType": "startStep", "stepName": "tail"}}, componentTestInputs())
	for range 7 {
		f.tickOnce()
		if f.count("SELECT count(*) FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1 AND remote_id=$2", job, componentFixtureWorkloadUID) == 1 {
			break
		}
	}
	if f.count("SELECT count(*) FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1 AND state='accepted' AND remote_id=$2", job, componentFixtureWorkloadUID) != 1 {
		t.Fatal("GET did not certify the original workload after its POST result was lost")
	}
	f.post(DeployPrefix+"/modifyJobStatus", ecrTestApp, document{"jobId": job, "newStatus": "stop"}, "200")
	for range 2 {
		f.tickOnce()
	}
	mu.Lock()
	deployed, published := writes["Deployment"], writes["Service"]
	mu.Unlock()
	if deployed != 1 || published != 0 || f.state(f.task(job, "tail")) == "success" {
		t.Fatal("stopping did not fence Service creation", deployed, published)
	}
	f.post(DeployPrefix+"/modifyJobStatus", ecrTestApp, document{"jobId": job, "newStatus": "running"}, "200")
	f.until(func() bool { return f.state(job) == "success" })
	work := f.work(job)
	step := work.stackSteps[task]
	mu.Lock()
	defer mu.Unlock()
	if writes["Deployment"] != 1 || writes["Service"] != 1 || step.ComponentServices["fixture-web"] != componentFixtureServiceUID || !step.ComponentServiceWrites["fixture-web"] || f.state(f.task(job, "tail")) != "success" {
		t.Fatal("lost Service response was not recovered from its actual UID")
	}
}
