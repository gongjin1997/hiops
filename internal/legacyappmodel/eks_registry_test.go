package legacyappmodel

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func eksRegistryFixture(endpoint, certificate string) EKSProviderConfig {
	return EKSProviderConfig{LocalApp: "lab", Sites: []EKSClusterSiteConfig{{ID: "east", Match: map[string]string{"appid": "cloud-svc", "benifitAppid": "business", "enterpriseid": "org", "accountid": "acct", "regionCode": "region"}, Runtime: &EKSRuntimeConfig{Endpoint: endpoint, Authorization: "Bearer fixture-private", CreateKey: "create", QueryKey: "query", CAPEM: certificate}}}}
}
func TestEKSRegistrySnapshotAndRotation(t *testing.T) {
	base := eksRegistryFixture("https://gateway.invalid/ops", "")
	registered := func(c EKSProviderConfig) *Provider {
		v, err := NewEKSProvider("lab", c)
		if err != nil {
			t.Fatal(err)
		}
		return (*Provider)(nil).WithEKSProvider(v)
	}
	initial := registered(base)
	snap := initial.eksTargets("lab")
	p := eksReceiptFixturePlan()
	if _, err := initial.selectEKSSite("lab", snap, p); err != nil {
		t.Fatal(err)
	}
	if _, err := initial.selectEKSSite("another", snap, p); err == nil {
		t.Fatal("application crossover")
	}
	base.Sites[0].Runtime.Authorization = "Bearer rotated-credential"
	rotated := registered(base)
	if _, err := rotated.selectEKSSite("lab", snap, p); err != nil {
		t.Fatal("rotation changed the registered cluster")
	}
	base.Sites[0].Runtime.Endpoint = "https://rebound.invalid/ops"
	if _, err := registered(base).selectEKSSite("lab", snap, p); err == nil {
		t.Fatal("accepted an endpoint rebound after admission")
	}
	base = eksRegistryFixture("https://gateway.invalid/ops", "")
	extra := base.Sites[0]
	extra.ID = "other"
	base.Sites = append(base.Sites, extra)
	if _, err := NewEKSProvider("lab", base); err == nil {
		t.Fatal("accepted overlapping routes")
	}
	extra.Match = map[string]string{}
	for k, v := range base.Sites[0].Match {
		extra.Match[k] = v
	}
	extra.Match["regionCode"] = "west"
	base.Sites[1] = extra
	added := registered(base)
	if _, err := added.selectEKSSite("lab", snap, p); err != nil {
		t.Fatal("unrelated new registration invalidated previous site")
	}
	p["regionCode"] = "west"
	if _, err := added.selectEKSSite("lab", snap, p); err == nil {
		t.Fatal("new target appeared in old job")
	}
	raw, _ := json.Marshal(map[string]any{"lab": base})
	for _, bad := range []string{strings.Replace(string(raw), `"queryKey":"query"`, `"queryKey":"query","QueryKey":"different"`, 1), strings.Replace(string(raw), `"authorization":`, `"unexpectedField":"fixture-private","authorization":`, 1), "null", string(raw) + " {}"} {
		if _, err := DecodeEKSProviders(bad); err == nil || strings.Contains(err.Error(), "fixture-private") {
			t.Fatal("malformed registration accepted or echoed a credential")
		}
	}
}
func TestEKSRegistryObservesClusterBeforeComponentReceivesTenant(t *testing.T) {
	actor := "applicant"
	plan := eksReceiptFixturePlan()
	state := "pending"
	writes, reads := 0, 0
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("userid") != actor {
			t.Error("wrong actor")
		}
		if r.Header.Get("appKey") == "create" {
			writes++
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"attributes": map[string]string{"clusterId": "cluster-one", "clusterName": "demo"}}})
			return
		}
		reads++
		var rows = []any{}
		if writes > 0 {
			rows = append(rows, map[string]any{"attributes": map[string]string{"clusterId": "cluster-one", "clusterName": "demo", "status": state}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": rows})
	}))
	defer gateway.Close()
	certificate := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}))
	config := eksRegistryFixture(gateway.URL, certificate)
	provider, err := NewEKSProvider("lab", config)
	if err != nil {
		t.Fatal(err)
	}
	scoped := (*Provider)(nil).WithEKSProvider(provider)
	snap := scoped.eksTargets("lab")
	site, err := scoped.selectEKSSite("lab", snap, plan)
	if err != nil {
		t.Fatal(err)
	}
	rec, action, err := site.submit(t.Context(), plan, actor, eksTestAttempt, func(context.Context) (bool, error) { return true, nil })
	if err != nil || action != CSBStackAccepted {
		t.Fatal("could not submit registered cluster", err, action)
	}
	_, r, outputs, err := site.observe(t.Context(), plan, "cluster", actor, eksTestAttempt, rec)
	if err != nil || outputs != nil || r.Outcome != CSBStackWaiting {
		t.Fatal("pending cluster released outputs", r, outputs, err)
	}
	// Persist and reload the receipt, exactly as a worker with no process memory would.
	raw, _ := json.Marshal(rec)
	var saved eksSiteReceipt
	if err = json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := NewEKSProvider("lab", config)
	if err != nil {
		t.Fatal(err)
	}
	current, err := (*Provider)(nil).WithEKSProvider(rebuilt).selectEKSSite("lab", snap, plan)
	if err != nil {
		t.Fatal(err)
	}
	state = "2"
	_, r, outputs, err = current.observe(t.Context(), plan, "cluster", actor, eksTestAttempt, saved)
	if err != nil || r.Outcome != CSBStackSucceeded || outputs["cluster"] != "cluster-one" {
		t.Fatal("verified outputs missing", r, err)
	}
	// The real component provider resolves the EKS handoff using only its registered
	// local target and allowed HIC triple. It cannot derive connection details from status.
	componentConfig := ComponentProviderConfig{LocalApp: "lab", Clusters: []ComponentClusterConfig{{
		ID: "cluster-one", Backend: "runtime", HICApp: "component-hic", CreateKey: "component-create", QueryKey: "component-query",
		ComponentKubeConfig:     ComponentKubeConfig{Endpoint: gateway.URL, Authorization: "component-private"},
		ComponentRuntimeContext: ComponentRuntimeContext{BenefitApp: "default-business", Enterprise: "default-org", Account: "default-account"},
		AllowedContexts:         []ComponentRuntimeContext{{BenefitApp: "business", Enterprise: "org", Account: "acct"}},
	}}}
	components, err := NewComponentProvider("lab", componentConfig)
	if err != nil {
		t.Fatal(err)
	}
	bound := (*Provider)(nil).WithComponentProvider(components)
	target := bound.componentSite("lab", outputs["cluster"])
	if target == nil {
		t.Fatal("missing original successor target")
	}
	model := modelComponentStep{Spec: ComponentSpec{ClusterID: outputs["cluster"], ImageName: "registry.test/app:v1"}}
	err = target.prepare(&model, document{"key": eksHeaderOutput, "type": "string", "value": outputs[eksHeaderOutput]})
	if err != nil || !reflect.DeepEqual(model.Context, componentConfig.Clusters[0].AllowedContexts[0]) {
		t.Fatal("component did not receive original EKS tenant")
	}
	if _, _, out, e := current.observe(t.Context(), plan, "cluster", "other-user", eksTestAttempt, saved); e == nil || out != nil {
		t.Fatal("foreign actor replayed the handoff")
	}
	if writes != 1 || reads != 3 {
		t.Fatal("restarted observation submitted a second creation", writes, reads)
	}
}
