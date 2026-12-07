package legacyappmodel

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

const (
	eksCAPITestAttempt  = "719d8f1de7f54e84a802f404d595cd40"
	eksCAPIWrongAttempt = "719d8f1de7f54e84a802f404d595cd41"
	eksCAPITestUID      = "719d8f1d-e7f5-4e84-a802-f404d595cd40"
	eksCAPIWrongUID     = "719d8f1d-e7f5-4e84-a802-f404d595cd41"
)

func eksCAPIExample() (EKSCAPIConfig, EKSPlan) {
	plan := EKSPlan{
		"appid": "test-app", "enterpriseid": "test-enterprise", "accountid": "test-account", "benifitAppid": "test-benefit",
		"category": "k8s", "clusterName": "eks-capi-test", "clusterDesc": "Synthetic test", "clusterType": "test",
		"envCode": "test", "regionCode": "old-region", "azCode": "az-test", "securityAreaCode": "test",
		"isSupportStorage": "yes", "buyNum": "2", "flavor": "test", "bizTypeCode": "test", "rootVolumeType": "test",
		"dataVolumeType": "test", "networkType": "test", "mode": "test", "kubeProxyMode": "test", "cpuManagerPolicy": "test", "createdBy": "fixture-author",
	}
	constants := maps.Clone(map[string]string(plan))
	for _, key := range []string{"clusterName", "clusterDesc", "createdBy", "buyNum", "regionCode", "isSupportStorage"} {
		delete(constants, key)
	}
	return EKSCAPIConfig{
		URL: "https://management.invalid", Namespace: "fixture", ClusterClass: "fixture-class", Version: "v1.32.4",
		BearerToken: "fixture-api-token", PlanConstants: constants, PlanAbsent: []string{"flavorName"}, ControlPlaneReplicas: 1,
		VariableMappings: map[string]EKSCAPIVariable{
			"regionCode":       {Name: "region", Type: "string", Values: map[string]string{"old-region": "new-region"}},
			"isSupportStorage": {Name: "supportsStorage", Type: "boolean", Values: map[string]string{"yes": "true", "no": "false"}},
		},
		StaticVariables: map[string]EKSCAPIStaticVariable{"controlPort": {Type: "integer", Value: "6443"}},
		Workers:         []EKSCAPIWorker{{Name: "workers", Class: "default-worker", ReplicasFromPlan: true, MaxReplicas: 4}},
		PodCIDRs:        []string{"192.168.0.0/16"}, ServiceCIDRs: []string{"10.128.0.0/12"}, ServiceDomain: "cluster.local",
	}, plan
}

func TestEKSCAPIRegistrationCoversOriginalPlan(t *testing.T) {
	for _, names := range [][]string{{"appid", "enterpriseid", "accountid", "benifitAppid"}} {
		for _, name := range names {
			if !eksCAPIPlanFields[name] {
				t.Fatalf("missing original context field %s", name)
			}
		}
	}
	if len(eksCAPIPlanFields) != len(eksPlanWireFields)+4 {
		t.Fatal("Cluster API plan field policy differs from the original DTO")
	}
	for _, key := range eksPlanWireFields {
		if _, ok := eksCAPIPlanFields[key.model]; !ok {
			t.Fatalf("missing original plan field %s", key.model)
		}
	}
	cfg, plan := eksCAPIExample()
	k, err := newEKSCAPI(cfg)
	if err != nil || k.validate(plan) != nil {
		t.Fatalf("valid registration or plan rejected: %v", err)
	}
	before := k.manifest(plan, eksCAPITestAttempt).Metadata.Annotations[eksCAPISpecKey]
	cfg.PlanConstants["azCode"] = "other-zone"
	cfg.VariableMappings["regionCode"].Values["old-region"] = "other-region"
	if after := k.manifest(plan, eksCAPITestAttempt).Metadata.Annotations[eksCAPISpecKey]; k.validate(plan) != nil || before != after {
		t.Fatal("external config mutation changed the admitted target")
	}
	for _, tc := range []struct{ key, value string }{
		{"clusterName", "name/elsewhere"}, {"appid", "other-app"}, {"regionCode", "unknown-region"},
		{"flavorName", ""}, {"buyNum", "5"}, {"buyNum", "02"}, {"endpoint", "https://other.invalid"}, {"createdBy", ""},
	} {
		modified := maps.Clone(plan)
		modified[tc.key] = tc.value
		if k.validate(modified) == nil {
			t.Errorf("accepted an unregistered plan value for %s", tc.key)
		}
	}
	for _, invalid := range []func(*EKSCAPIConfig){
		func(c *EKSCAPIConfig) { delete(c.PlanConstants, "azCode") },
		func(c *EKSCAPIConfig) { c.URL = "http://management.invalid" },
		func(c *EKSCAPIConfig) { c.URL = "https://management.invalid/%2f" },
		func(c *EKSCAPIConfig) { c.URL = "https://management.invalid?destination=bad" },
		func(c *EKSCAPIConfig) { c.BearerToken = "f\r\noo" },
		func(c *EKSCAPIConfig) { c.StaticVariables["region"] = EKSCAPIStaticVariable{"string", "duplicate"} },
		func(c *EKSCAPIConfig) { c.StaticVariables["template"] = EKSCAPIStaticVariable{"object", "{}"} },
		func(c *EKSCAPIConfig) { c.Workers[0].MaxReplicas = 0 },
		func(c *EKSCAPIConfig) { c.PodCIDRs[0] = "192.168.1.0/16" },
	} {
		bad, _ := eksCAPIExample()
		invalid(&bad)
		if _, err := newEKSCAPI(bad); err == nil {
			t.Fatal("invalid registration accepted")
		}
	}
}

func TestEKSCAPIPermitConflictAndReadOnlyRecovery(t *testing.T) {
	var mu sync.Mutex
	var cluster document
	var posts, gets int
	var firstRequestError error
	cfg, plan := eksCAPIExample()
	collection := "/apis/" + eksCAPIAPIVersion + "/namespaces/fixture/clusters"
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+cfg.BearerToken || r.URL.RawQuery != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == collection:
			posts++
			if cluster != nil {
				w.WriteHeader(http.StatusConflict)
				return
			}
			raw, _ := io.ReadAll(r.Body)
			cluster, firstRequestError = decodeESImportObject(raw)
			if firstRequestError != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			meta := cluster.componentObject("metadata")
			meta["uid"], meta["generation"] = eksCAPITestUID, json.Number("1")
			// The server committed the write but its response was lost.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		case r.Method == http.MethodGet && r.URL.Path == collection+"/"+plan["clusterName"]:
			gets++
			if cluster == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(cluster)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer api.Close()
	cfg.URL = api.URL
	cfg.CAPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}))
	k, err := newEKSCAPI(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if r, err := k.submit(ctx, plan, eksCAPITestAttempt, func(context.Context) (bool, error) { return false, nil }); err != nil || r.Outcome != CSBStackNotSent {
		t.Fatalf("unpermitted submission: %+v %v", r, err)
	}
	permits := 0
	permit := func(context.Context) (bool, error) { permits++; return true, nil }
	if r, err := k.submit(ctx, plan, eksCAPITestAttempt, permit); err != nil || r.Outcome != CSBStackUnknown || firstRequestError != nil {
		t.Fatalf("lost create reply: %+v %v %v", r, err, firstRequestError)
	}
	if uid, ok, err := k.recover(ctx, plan, eksCAPITestAttempt); err != nil || !ok || uid != eksCAPITestUID {
		t.Fatalf("recover %q %t %v", uid, ok, err)
	}
	if r, err := k.submit(ctx, plan, eksCAPIWrongAttempt, permit); err != nil || r.Outcome != CSBStackRejected || !r.Terminal {
		t.Fatalf("duplicate name: %+v %v", r, err)
	}
	if uid, ok, err := k.recover(ctx, plan, eksCAPIWrongAttempt); err != nil || ok || uid != "" {
		t.Fatalf("other attempt recovered existing name: %q %t %v", uid, ok, err)
	}
	mu.Lock()
	meta := cluster.componentObject("metadata")
	meta["generation"] = json.Number("2")
	status := eksCAPITestStatus("2")
	status["observedGeneration"] = json.Number("1")
	cluster["status"] = status
	mu.Unlock()
	check := func(id string, want CSBStackOutcome) {
		t.Helper()
		if r, err := k.observe(ctx, plan, eksCAPITestAttempt, id); err != nil || r.Outcome != want || r.ID != id {
			t.Fatalf("observation %+v %v, want %s", r, err, want)
		}
	}
	check(eksCAPITestUID, CSBStackWaiting)
	mu.Lock()
	status["observedGeneration"] = json.Number("2")
	conditions := status["conditions"].([]any)
	conditions[0].(map[string]any)["observedGeneration"] = json.Number("1")
	mu.Unlock()
	check(eksCAPITestUID, CSBStackWaiting)
	mu.Lock()
	cluster["status"] = eksCAPITestStatus("2")
	mu.Unlock()
	check(eksCAPITestUID, CSBStackSucceeded)
	check(eksCAPIWrongUID, CSBStackFailed)
	mu.Lock()
	cluster.componentObject("spec").componentObject("topology")["version"] = "v1.32.5"
	mu.Unlock()
	check(eksCAPITestUID, CSBStackFailed)
	mu.Lock()
	defer mu.Unlock()
	if permits != 2 || posts != 2 || gets != 7 {
		t.Fatalf("unexpected calls: permits=%d posts=%d gets=%d", permits, posts, gets)
	}
}

func eksCAPITestStatus(generation string) map[string]any {
	conditions := make([]any, 0, 6)
	for _, name := range []string{"Available", "InfrastructureReady", "ControlPlaneAvailable", "WorkersAvailable", "TopologyReconciled", "RemoteConnectionProbe"} {
		conditions = append(conditions, map[string]any{"type": name, "status": "True", "observedGeneration": json.Number(generation)})
	}
	return map[string]any{"observedGeneration": json.Number(generation), "conditions": conditions, "phase": "Provisioned"}
}

func TestEKSCAPIMalformedStatusAndTerminalPhase(t *testing.T) {
	for _, tc := range []struct {
		phase      string
		conditions string
		want       CSBStackOutcome
	}{
		{"Failed", `[]`, CSBStackFailed},
		{"Provisioned", `[]`, CSBStackWaiting},
		{"Provisioned", `[{"type":"Available","status":"True","observedGeneration":1},{"type":"Available","status":"False","observedGeneration":1}]`, CSBStackWaiting},
	} {
		out, err := decodeESImportObject([]byte(fmt.Sprintf(`{"metadata":{"generation":1},"status":{"phase":%q,"observedGeneration":1,"conditions":%s}}`, tc.phase, tc.conditions)))
		if err != nil || eksCAPIClusterOutcome(out) != tc.want {
			t.Fatalf("unexpected observation outcome for %s %s: %v", tc.phase, tc.conditions, err)
		}
	}
}
