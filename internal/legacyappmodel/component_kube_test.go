package legacyappmodel

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const componentFixtureAttempt = "9e8c84333e8e483db23d9463380d1018"
const componentFixtureOtherAttempt = "a55f3357756140db8bfcc3cd82d1e13e"
const componentFixtureWorkloadUID = "db415252-1c1e-47f6-ace9-f21c727c7911"
const componentFixtureServiceUID = "539368a0-827e-4d7d-b109-453971cd16b6"

func componentKubeFixtureSpec(kind, name string) ComponentSpec {
	return ComponentSpec{ClusterID: "fixture-cluster", Name: name, Type: kind, ImageName: "fixture.local/component/httpd:1",
		ServiceStatus: "enable", Instances: 2, MinReadySeconds: new(int)}
}

func TestComponentKubeManifestValidation(t *testing.T) {
	cfg := ComponentKubeConfig{Endpoint: "https://fixture.test", Namespace: "fixture", Authorization: "Bearer fixture-token",
		ImagePrefixes: []string{"fixture.local/component/"}, ServicePorts: []ComponentPort{{"http", 8080, 8080, ""}},
		ServiceTypes: []string{"ClusterIP", "NodePort", "LoadBalancer"}}
	k, err := newComponentKube(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := componentKubeFixtureSpec("deployment", "fixture-component")
	for _, kind := range []string{"", "ClusterIP", "NodePort", "LoadBalancer", "Headless"} {
		s := spec
		s.ServiceType = &kind
		if err := k.validate(s); err != nil {
			t.Errorf("registered service type %q: %v", kind, err)
		}
	}
	for _, alter := range []func(*ComponentSpec){
		func(s *ComponentSpec) { s.Name = "../other" },
		func(s *ComponentSpec) { s.ImageName = "fixture.local/component-other/httpd:1" },
		func(s *ComponentSpec) { s.ImageName = "https://fixture.local/component/httpd:1" },
		func(s *ComponentSpec) { s.ImageName = "fixture.local/component/../other:1" },
		func(s *ComponentSpec) { s.Instances = 0 },
		func(s *ComponentSpec) { s.CPU = new(0.10001) },
		func(s *ComponentSpec) { s.Memory = new(0) },
		func(s *ComponentSpec) { s.Type, s.MaxUnavailable = "statefulSet", new(2) },
		func(s *ComponentSpec) { s.ServiceType = new("ExternalName") },
	} {
		s := spec
		alter(&s)
		if err := k.validate(s); err == nil {
			t.Fatal("invalid workload, arbitrary image or service accepted")
		}
	}
	withoutPorts := cfg
	withoutPorts.ServicePorts, withoutPorts.ServiceTypes = nil, nil
	headless, err := newComponentKube(withoutPorts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := headless.validate(spec); err != nil || headless.services(spec, componentFixtureAttempt)[0].spec.string("clusterIP") != "None" {
		t.Fatalf("default portless service does not map to the supported headless form: %v", err)
	}
	explicit := spec
	explicit.ServiceType = new("ClusterIP")
	if headless.validate(explicit) == nil {
		t.Fatal("regular ClusterIP without any ports was accepted")
	}

	unrestricted := withoutPorts
	unrestricted.ImagePrefixes = nil
	unrestricted.Namespace = "kube-custom"
	simple, err := newComponentKube(unrestricted, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nginx", "nginx:latest", "library/nginx:1", "registry.example:5000/namespace/app:1", "registry.example/namespace/app@sha256:" + strings.Repeat("7", 64)} {
		s := spec
		s.ImageName = name
		if err := simple.validate(s); err != nil {
			t.Errorf("format-valid image reference %q without an optional registry policy: %v", name, err)
		}
	}
	for _, alter := range []func(*ComponentKubeConfig){
		func(c *ComponentKubeConfig) { c.Endpoint = "http://fixture.test" },
		func(c *ComponentKubeConfig) { c.Endpoint = "https://fixture.test/supplied/path" },
		func(c *ComponentKubeConfig) { c.Endpoint = "https://service:secret@fixture.test" },
		func(c *ComponentKubeConfig) { c.Namespace = "Invalid_Name" },
		func(c *ComponentKubeConfig) { c.ImagePrefixes = []string{"fixture.local/component"} },
		func(c *ComponentKubeConfig) { c.ServicePorts = append(c.ServicePorts, c.ServicePorts[0]) },
		func(c *ComponentKubeConfig) { c.Authorization = "Bearer bad\nvalue" },
	} {
		copy := cfg
		alter(&copy)
		if _, err := newComponentKube(copy, nil); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unbound configuration was accepted or echoed a secret")
		}
	}
}

func TestComponentKubeOriginalNumericAndDescriptionBounds(t *testing.T) {
	k, err := newComponentKube(ComponentKubeConfig{Endpoint: "https://fixture.test", Namespace: "fixture",
		Authorization: "Bearer synthetic-fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := componentKubeFixtureSpec("deployment", "fixture-bounds")
	spec.Description = new(strings.Repeat("😀", 31) + "\r\n")
	spec.CPU = new(10000.001)
	if err := k.validate(spec); err != nil || componentCPUMilli(spec) != 10000001 {
		t.Fatalf("valid original description or CPU rejected: %v", err)
	}
	annotations := k.manifest(k.workload(spec, componentFixtureAttempt), spec, componentFixtureAttempt, nil).
		componentObject("metadata").componentObject("annotations")
	if annotations.string(componentDescription) != *spec.Description {
		t.Fatal("multi-line description was changed")
	}
	spec.Description = new(strings.Repeat("😀", 33))
	if k.validate(spec) == nil {
		t.Fatal("over 64 UTF-16 code units accepted")
	}
	for _, invalid := range []float64{0, -1, 0.0011, 0.10000000001, float64(math.MaxInt64) / 1000} {
		invalidSpec := spec
		invalidSpec.Description, invalidSpec.CPU = nil, &invalid
		if k.validate(invalidSpec) == nil {
			t.Errorf("unrepresentable milli-CPU accepted: %v", invalid)
		}
	}
}

func TestComponentKubeReceiptIdentity(t *testing.T) {
	var mu sync.Mutex
	items := map[string]document{}
	writes := map[string]int{}
	lostWorkload, lostService := true, true
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer synthetic-fixture" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			var obj document
			if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			meta := obj.componentObject("metadata")
			path := r.URL.Path + "/" + meta.string("name")
			writes[path]++
			if items[path] != nil {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if obj.string("kind") == "Service" {
				meta["uid"] = componentFixtureServiceUID
			} else {
				meta["uid"], meta["generation"] = componentFixtureWorkloadUID, 1
			}
			items[path] = obj
			if obj.string("kind") == "Service" && lostService || obj.string("kind") != "Service" && lostWorkload {
				if obj.string("kind") == "Service" {
					lostService = false
				} else {
					lostWorkload = false
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(obj)
			return
		}
		if obj := items[r.URL.Path]; obj != nil {
			_ = json.NewEncoder(w).Encode(obj)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	k, err := newComponentKube(ComponentKubeConfig{Endpoint: server.URL, Namespace: "fixture",
		Authorization: "Bearer synthetic-fixture", CAPEM: ca, ImagePrefixes: []string{"fixture.local/component/"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, spec := t.Context(), componentKubeFixtureSpec("deployment", "fixture-component")
	accept := func(context.Context) (bool, error) { return true, nil }
	no := func(context.Context) (bool, error) { return false, nil }
	result, err := k.submit(ctx, spec, componentFixtureAttempt, no)
	if result.Outcome != CSBStackNotSent || err != nil {
		t.Fatalf("unapproved work: %+v %v", result, err)
	}
	result, err = k.submit(ctx, spec, componentFixtureAttempt, accept)
	if result.Outcome != CSBStackUnknown || err != nil {
		t.Fatalf("lost workload response was not uncertain: %+v %v", result, err)
	}
	if _, found, err := k.recover(ctx, spec, componentFixtureOtherAttempt); err != nil || found {
		t.Fatalf("other workload creator was accepted: %t %v", found, err)
	}
	id, found, err := k.recover(ctx, spec, componentFixtureAttempt)
	if id != componentFixtureWorkloadUID || !found || err != nil {
		t.Fatalf("could not recover exact workload after lost response: %s %t %v", id, found, err)
	}
	workload, service := k.workload(spec, componentFixtureAttempt), k.services(spec, componentFixtureAttempt)[0]
	workloadPath, servicePath := workload.collection+"/"+workload.name, service.collection+"/"+service.name
	result, err = k.observe(ctx, spec, componentFixtureAttempt, id, nil, nil)
	if result.Outcome != CSBStackWaiting || err != nil {
		t.Fatalf("service creation without committed permission: %+v %v", result, err)
	}
	var permits int
	permit := func(_ context.Context, name string) (bool, error) {
		if name != spec.Name {
			t.Errorf("unexpected service permission target %q", name)
		}
		permits++
		return true, nil
	}
	result, err = k.observe(ctx, spec, componentFixtureAttempt, id, nil, permit)
	if result.Outcome != CSBStackUnknown || err != nil || permits != 1 {
		t.Fatalf("lost service response was not uncertain: %+v %v permits=%d", result, err, permits)
	}
	result, err = k.observe(ctx, spec, componentFixtureAttempt, id, nil, permit)
	if result.Outcome != CSBStackWaiting || err != nil || permits != 1 || result.ComponentServices[spec.Name] != componentFixtureServiceUID {
		t.Fatalf("service receipt or pending workload did not resolve by read: %+v %v permits=%d", result, err, permits)
	}
	mu.Lock()
	items[workloadPath]["status"] = document{"observedGeneration": 1, "replicas": 2, "updatedReplicas": 2, "readyReplicas": 2, "availableReplicas": 2}
	mu.Unlock()
	known := result.ComponentServices
	result, err = k.observe(ctx, spec, componentFixtureAttempt, id, known, nil)
	if result.Outcome != CSBStackSucceeded || !result.Terminal || result.Status != "4" || err != nil {
		t.Fatalf("proved workload and service did not complete: %+v %v", result, err)
	}
	mu.Lock()
	items[servicePath].componentObject("metadata")["uid"] = "eabb211a-9bbd-42bb-8f60-fb7aefb1ce8a"
	mu.Unlock()
	result, err = k.observe(ctx, spec, componentFixtureAttempt, id, known, permit)
	if result.Outcome != CSBStackFailed || result.Status != "service-identity-changed" || err != nil || permits != 1 {
		t.Fatalf("a substituted Service was accepted: %+v %v", result, err)
	}
	mu.Lock()
	delete(items, servicePath)
	mu.Unlock()
	result, err = k.observe(ctx, spec, componentFixtureAttempt, id, known, permit)
	if result.Outcome != CSBStackFailed || result.Status != "service-missing" || err != nil || permits != 1 {
		t.Fatalf("a removed Service was recreated: %+v %v", result, err)
	}
	result, err = k.submit(ctx, spec, componentFixtureOtherAttempt, accept)
	if result.Outcome != CSBStackRejected || result.Status != "workload-conflict" || err != nil {
		t.Fatalf("unrelated named workload was adopted: %+v %v", result, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if writes[servicePath] != 1 || writes[workloadPath] != 2 || len(writes) != 2 {
		t.Fatalf("unexpected writes or retries: %v", writes)
	}
}

func TestComponentKubeReceiptsAcceptOmittedDefaultMinReadySeconds(t *testing.T) {
	k, err := newComponentKube(ComponentKubeConfig{Endpoint: "https://fixture.test", Namespace: "fixture",
		Authorization: "Bearer synthetic-fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"deployment", "statefulSet"} {
		for _, seconds := range []int{0, 4} {
			spec := componentKubeFixtureSpec(kind, "fixture-default-ready")
			spec.MinReadySeconds = &seconds
			want := k.manifest(k.workload(spec, componentFixtureAttempt), spec, componentFixtureAttempt, nil)
			raw, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			var found document
			if err := json.Unmarshal(raw, &found); err != nil {
				t.Fatal(err)
			}
			found.componentObject("metadata")["uid"] = componentFixtureWorkloadUID
			delete(found.componentObject("spec"), "minReadySeconds")
			if _, matched := k.match(found, want, componentFixtureWorkloadUID); matched != (seconds == 0) {
				t.Errorf("%s omitted minReadySeconds, requested %d: matched=%t", kind, seconds, matched)
			}
			found.componentObject("spec")["minReadySeconds"] = nil
			if _, matched := k.match(found, want, componentFixtureWorkloadUID); matched {
				t.Errorf("%s accepted explicit null for minReadySeconds requested %d", kind, seconds)
			}
			found.componentObject("spec")["minReadySeconds"] = seconds
			delete(found.componentObject("spec"), "replicas")
			if _, matched := k.match(found, want, componentFixtureWorkloadUID); matched {
				t.Errorf("%s accepted missing replicas", kind)
			}
		}
	}
}

func TestComponentKubeReadinessRequiresCurrentCompleteGeneration(t *testing.T) {
	status := document{"observedGeneration": 2, "replicas": 3, "updatedReplicas": 3, "readyReplicas": 3, "availableReplicas": 3,
		"currentRevision": "controller-1", "updateRevision": "controller-1", "currentReplicas": 3}
	obj := document{"metadata": document{"generation": 2}, "status": status}
	if ok, _ := componentWorkloadReady(obj, "StatefulSet", 3); !ok {
		t.Fatal("current ready StatefulSet was ignored")
	}
	status["updateRevision"] = "controller-2"
	if ok, _ := componentWorkloadReady(obj, "StatefulSet", 3); ok {
		t.Fatal("previous revision was accepted as ready")
	}
	status["observedGeneration"] = 1
	if ok, _ := componentWorkloadReady(obj, "Deployment", 3); ok {
		t.Fatal("old observed generation was accepted")
	}
	status["observedGeneration"] = 2
	status["availableReplicas"] = 2
	if ok, _ := componentWorkloadReady(obj, "Deployment", 3); ok {
		t.Fatal("ready pods below minReady were accepted as available")
	}
	status["conditions"] = []any{document{"type": "Progressing", "reason": "ProgressDeadlineExceeded", "status": "False"}}
	if ok, failed := componentWorkloadReady(obj, "Deployment", 3); ok || !failed {
		t.Fatal("confirmed progress deadline was ignored")
	}
}
