package legacyappmodel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	ecsWireActor   = "operator"
	ecsWireAttempt = "a23456789abcdef00123456789abcdef"
	ecsWireApp     = "service-app"
)

func ecsWireSiteConfig(t *testing.T, handler http.HandlerFunc) ECSSiteConfig {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return ECSSiteConfig{
		ID: "site-a", Endpoint: server.URL + "/application", CAPEM: string(ca),
		Authorization: "Bearer fixture-authorization", CreateKey: "create-deploy", QueryKey: "check-deploy",
		Region: "region-a", AZ: "az-a", VPC: "vpc-a", Subnet: "subnet-a",
		Account: "cloud-account", Enterprise: "cloud-enterprise", Benefit: "billing-project",
		Images: []string{"fixture-image"}, DefaultImage: "fixture-image",
		Flavors: []string{"fixture-flavor"}, DefaultFlavor: "fixture-flavor",
		RootVolumes: map[string]ECSVolumeLimit{"SSD": {MinGB: 20, MaxGB: 100}}, DefaultRootType: "SSD", DefaultRootSize: 40,
		DataVolumes: map[string]ECSVolumeLimit{"SATA": {MinGB: 10, MaxGB: 200}},
		CloudInit:   "#cloud-config\nmanage_etc_hosts: true\n",
	}
}

func ecsWireRegisteredSite(t *testing.T, config ECSSiteConfig) *ecsRegisteredSite {
	t.Helper()
	provider, err := NewECSProvider("lab", ECSProviderConfig{LocalApp: ecsWireApp, Sites: []ECSSiteConfig{config}})
	if err != nil {
		t.Fatal(err)
	}
	return provider.sites[config.ID]
}

func ecsWirePlan(count int) ECSPlan {
	return ECSPlan{
		SourceName: "requested-stack", Name: "host-", Count: count,
		AdminPass: "fixture-placeholder",
	}
}

func ecsWireJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func ecsWireResult(created, imported map[string]any, total, createdCount, importedCount int) document {
	return document{
		"metadata": document{"status": "SUCCESS"},
		"num":      document{"totalNum": total, "successNum": createdCount, "importNum": importedCount},
		"success":  created, "imported": imported,
	}
}

func ecsWireHost(name, id, ip string) document {
	return document{"name": name, "id": id, "ip": document{"tenant-network": []document{{"addr": ip}}}}
}

func TestECSWireOriginalApplicationV3(t *testing.T) {
	var created, polled, permitted atomic.Int32
	plan := ecsWirePlan(3)
	dataSize := 20
	plan.DataType, plan.DataSize = "SATA", &dataSize
	names := []string{"host-000", "host-001", "host-002"}
	hosts := map[string]any{}
	for i, name := range names {
		hosts[name] = ecsWireHost(name, fmt.Sprintf("server-%d", i), fmt.Sprintf("10.20.30.%d", 9+i))
	}
	config := ecsWireSiteConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.TLS == nil || r.URL.Path != "/application" || r.URL.RawQuery != "" ||
			r.Header.Get("userid") != ecsWireActor || r.Header.Get("appid") != ecsWireApp ||
			r.Header.Get("authorization") != "Bearer fixture-authorization" || r.Header.Get("X-HIC-Info") != "" ||
			r.Header.Get(xacRequestIDHeader) != "" || r.Header.Get(ecsPlanIDHeader) != "" {
			t.Error("request departed from the registered original TLS route")
		}
		switch r.Header.Get("appKey") {
		case "create-deploy":
			var body document
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error("create body was not JSON")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			created.Add(1)
			spec, _ := body["spec"].(map[string]any)
			rows, _ := spec["components"].([]any)
			meta, _ := body["metadata"].(map[string]any)
			if permitted.Load() != 1 || body["kind"] != "Application" || body["apiVersion"] != "v3" ||
				meta["name"] != plan.SourceName || meta["region"] != "region-a" || meta["importexist"] != "false" ||
				len(rows) != len(names) || r.Header.Get("id") != "" {
				t.Error("create scope, approval or original Application v3 layout changed")
			}
			for i, row := range rows {
				component, _ := row.(map[string]any)
				props, _ := component["properties"].(map[string]any)
				if i >= len(names) || component["name"] != names[i] || component["type"] != "hcs.ec2" ||
					props["availability_zone"] != "az-a" || props["vpcid"] != "vpc-a" || props["power_on"] != true ||
					props["adminPass"] != plan.AdminPass || props["imageRef"] != "fixture-image" || props["flavorRef"] != "fixture-flavor" ||
					props["user_data"] != base64.StdEncoding.EncodeToString([]byte("#cloud-config\nmanage_etc_hosts: true\n")) {
					t.Error("component provisioning properties changed")
				}
				root, _ := props["root_volume"].(map[string]any)
				data, _ := props["data_volumes"].([]any)
				subnet, _ := props["nics"].([]any)
				if !reflect.DeepEqual(root, map[string]any{"volumetype": "SSD", "size": float64(40)}) ||
					!reflect.DeepEqual(data, []any{map[string]any{"volumetype": "SATA", "size": float64(20), "extendparam": map[string]any{}}}) ||
					!reflect.DeepEqual(subnet, []any{map[string]any{"subnet_id": "subnet-a"}}) {
					t.Error("disk or subnet definition changed")
				}
				out, _ := component["output"].(map[string]any)
				for key, path := range map[string]string{"id": "server::id", "name": "server::name", "ip": "server::addresses"} {
					field, _ := out[key].(map[string]any)
					if field["valuePath"] != path {
						t.Error("component output path changed")
					}
				}
			}
			ecsWireJSON(w, document{"code": "200", "data": document{"data": document{"id": "deploy-ack"}}})
		case "check-deploy":
			raw, _ := io.ReadAll(r.Body)
			if r.Header.Get("id") != "deploy-ack" || string(raw) != "{}" {
				t.Error("original query must be scoped to the accepted deployment ID")
			}
			switch polled.Add(1) {
			case 1:
				ecsWireJSON(w, document{"metadata": document{"status": "RUNNING"}})
			case 2:
				ecsWireJSON(w, ecsWireResult(map[string]any{names[0]: hosts[names[0]]}, nil, 3, 3, 0))
			default:
				ecsWireJSON(w, document{"code": 200, "data": ecsWireResult(hosts, nil, 3, 3, 0)})
			}
		default:
			t.Error("unregistered operation")
			w.WriteHeader(http.StatusBadRequest)
		}
	})

	site := ecsWireRegisteredSite(t, config)
	ctx := context.Background()
	notSent, err := site.submit(ctx, plan, ecsWireActor, ecsWireAttempt, func(context.Context) (bool, error) { return false, nil })
	if err != nil || notSent.Outcome != CSBStackNotSent || created.Load() != 0 {
		t.Fatal("denied local dispatch wrote to the station")
	}
	ack, err := site.submit(ctx, plan, ecsWireActor, ecsWireAttempt, func(context.Context) (bool, error) {
		permitted.Add(1)
		return true, nil
	})
	if err != nil || ack.Outcome != CSBStackAccepted || ack.ID != "deploy-ack" {
		t.Fatal("station did not acknowledge the original ECS request")
	}

	// A new registry instance queries with the persisted ID and current authorized site.
	restarted := ecsWireRegisteredSite(t, config)
	if site.binding != restarted.binding || site.scope() != restarted.scope() {
		t.Fatal("unchanged registration changed its durable identity")
	}
	for range 2 {
		receipt, hosts, err := restarted.observe(ctx, plan, ecsWireActor, ecsWireAttempt, ack.ID)
		if err != nil || receipt.Outcome != CSBStackWaiting || len(hosts) != 0 {
			t.Fatal("nonterminal or cached response attached hosts")
		}
	}
	receipt, discovered, err := restarted.observe(ctx, plan, ecsWireActor, ecsWireAttempt, ack.ID)
	if err != nil || receipt.Outcome != CSBStackSucceeded || !receipt.Terminal ||
		!reflect.DeepEqual(discovered, []ECSHost{{ID: "server-0", Name: names[0], IP: "10.20.30.9"}, {ID: "server-1", Name: names[1], IP: "10.20.30.10"}, {ID: "server-2", Name: names[2], IP: "10.20.30.11"}}) {
		t.Fatal("original terminal results did not yield a complete ordered host list")
	}
}

func TestECSWireOriginalImportPrecedence(t *testing.T) {
	var requestedImport atomic.Bool
	created := map[string]any{"host-000": ecsWireHost("host-000", "created-id", "10.20.0.4")}
	imported := map[string]any{
		"host-000": ecsWireHost("host-000", "stale-id", "10.20.0.3"),
		"host-001": ecsWireHost("host-001", "imported-id", "10.20.0.5"),
	}
	config := ecsWireSiteConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("appKey") == "create-deploy" {
			var body document
			_ = json.NewDecoder(r.Body).Decode(&body)
			meta, _ := body["metadata"].(map[string]any)
			requestedImport.Store(meta["importexist"] == "true")
			ecsWireJSON(w, document{"data": document{"id": "deployment"}})
			return
		}
		ecsWireJSON(w, ecsWireResult(created, imported, 2, 1, 1))
	})
	config.AllowImport, config.ImportActors = true, []string{ecsWireActor}
	site := ecsWireRegisteredSite(t, config)
	plan := ecsWirePlan(2)
	ctx := context.Background()
	allow := func(context.Context) (bool, error) { return true, nil }
	ack, err := site.submit(ctx, plan, ecsWireActor, ecsWireAttempt, allow)
	if err != nil || ack.Outcome != CSBStackAccepted || !requestedImport.Load() {
		t.Fatal("registered import permission was not represented by the original string")
	}
	receipt, hosts, err := site.observe(ctx, plan, ecsWireActor, ecsWireAttempt, ack.ID)
	if err != nil || receipt.Outcome != CSBStackSucceeded || len(hosts) != 2 || hosts[0].ID != "created-id" || hosts[1].ID != "imported-id" {
		t.Fatal("original success bucket did not take precedence over the import bucket")
	}
	ack, err = site.submit(ctx, plan, "other-operator", ecsWireAttempt, allow)
	if err != nil || ack.Outcome != CSBStackAccepted || requestedImport.Load() {
		t.Fatal("unapproved actor acquired import permission")
	}
	receipt, hosts, err = site.observe(ctx, plan, "other-operator", ecsWireAttempt, ack.ID)
	if err != nil || receipt.Outcome != CSBStackUnknown || len(hosts) != 0 {
		t.Fatal("unexpected import escaped the selected site's authorization")
	}
}

func TestECSWireRecoveryAndConfirmedFailure(t *testing.T) {
	type savedRequest struct{ plan, attempt string }
	var persisted atomic.Pointer[savedRequest]
	var writes atomic.Int32
	config := ecsWireSiteConfig(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("appKey") {
		case "create-deploy":
			writes.Add(1)
			persisted.Store(&savedRequest{plan: r.Header.Get(ecsPlanIDHeader), attempt: r.Header.Get(xacRequestIDHeader)})
			w.WriteHeader(http.StatusServiceUnavailable)
		case "recover-deploy":
			request := persisted.Load()
			if request == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			ecsWireJSON(w, document{"metadata": document{
				"id": "recovered-deployment", "appid": ecsWireApp, "name": "requested-stack", "region": "region-a",
				"requestId": request.attempt, "planId": request.plan, "status": "RUNNING",
			}})
		case "check-deploy":
			if r.Header.Get("id") != "recovered-deployment" {
				t.Error("confirmation queried a different ID")
			}
			ecsWireJSON(w, document{"metadata": document{"status": "FAILED"}})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	config.RecoveryKey = "recover-deploy"
	site := ecsWireRegisteredSite(t, config)
	ctx, plan := context.Background(), ecsWirePlan(1)
	ack, err := site.submit(ctx, plan, ecsWireActor, ecsWireAttempt, func(context.Context) (bool, error) { return true, nil })
	if err != nil || ack.Outcome != CSBStackUnknown || ack.ID != "" {
		t.Fatal("ambiguous submission acquired an ID without proof")
	}
	restarted := ecsWireRegisteredSite(t, config)
	receipt, _, err := restarted.observe(ctx, plan, ecsWireActor, ecsWireAttempt, "")
	if err != nil || receipt.Outcome != CSBStackWaiting || receipt.ID != "recovered-deployment" || writes.Load() != 1 {
		t.Fatal("previous submission was not recovered by an independent read")
	}
	const otherAttempt = "b23456789abcdef00123456789abcdef"
	other, _, err := restarted.observe(ctx, plan, ecsWireActor, otherAttempt, "")
	if err != nil || other.Outcome != CSBStackUnknown || other.ID != "" {
		t.Fatal("a mismatched attempt acquired the acknowledged ID")
	}
	confirmed, err := restarted.confirm(ctx, plan, ecsWireActor, ecsWireAttempt, receipt.ID)
	if err != nil || !confirmed {
		t.Fatal("acknowledged failure was not confirmed through the registered operation")
	}
}

func TestECSWireRefusesMalformedOrConflictingReplies(t *testing.T) {
	duplicate := ecsWireResult(map[string]any{
		"host-000": ecsWireHost("host-000", "same-id", "10.20.0.2"),
		"host-001": ecsWireHost("host-001", "same-id", "10.20.0.3"),
	}, nil, 2, 2, 0)
	wrongDeployment := ecsWireResult(map[string]any{"host": ecsWireHost("host", "server-id", "10.20.0.4")}, nil, 1, 1, 0)
	wrongDeployment["metadata"] = document{"status": "SUCCESS", "deployId": "somebody-elses-deployment"}
	empty := ecsWireResult(map[string]any{
		"host": document{"name": "host", "id": "server-id", "ip": document{"tenant-network": []any{}}},
	}, nil, 1, 1, 0)
	partialFailure := ecsWireResult(map[string]any{"host": ecsWireHost("host", "server-id", "10.20.0.4")}, nil, 1, 1, 0)
	partialFailure["metadata"] = document{"status": "FAILED"}
	conflictingStatus := ecsWireResult(map[string]any{"host": ecsWireHost("host", "server-id", "10.20.0.4")}, nil, 1, 1, 0)
	conflictingStatus["fail"] = document{"host": document{"status": "FAILED"}}
	for _, tc := range []struct {
		name     string
		count    int
		reply    any
		outcome  CSBStackOutcome
		httpCode int
	}{
		{"duplicate server", 2, duplicate, CSBStackUnknown, http.StatusOK},
		{"different deployment", 1, wrongDeployment, CSBStackUnknown, http.StatusOK},
		{"empty NIC", 1, empty, CSBStackFailed, http.StatusOK},
		{"partial batch failure", 1, partialFailure, CSBStackFailed, http.StatusOK},
		{"conflicting status buckets", 1, conflictingStatus, CSBStackUnknown, http.StatusOK},
		{"unknown HTTP", 1, nil, CSBStackUnknown, http.StatusServiceUnavailable},
		{"explicit HTTP refusal", 1, nil, CSBStackRejected, http.StatusForbidden},
		{"conflicting JSON keys", 1, json.RawMessage(`{"metadata":{"status":"RUNNING","Status":"SUCCESS"}}`), CSBStackUnknown, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := ecsWireSiteConfig(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.httpCode != http.StatusOK {
					w.WriteHeader(tc.httpCode)
					return
				}
				ecsWireJSON(w, tc.reply)
			})
			site := ecsWireRegisteredSite(t, config)
			plan, ctx := ecsWirePlan(tc.count), context.Background()
			receipt, hosts, err := site.observe(ctx, plan, ecsWireActor, ecsWireAttempt, "deployment")
			if err != nil || receipt.Outcome != tc.outcome || len(hosts) != 0 {
				t.Fatalf("unusable response produced disposition %q", receipt.Outcome)
			}
			if confirmed, err := site.confirm(ctx, plan, ecsWireActor, ecsWireAttempt, "deployment"); err != nil || confirmed {
				t.Fatal("incomplete or conflicting read permitted retry")
			}
		})
	}
}

func TestECSProviderRegistrationAndScope(t *testing.T) {
	config := ecsWireSiteConfig(t, func(w http.ResponseWriter, r *http.Request) { t.Error("selection made a network request") })
	second := config
	second.ID, second.Region = "site-b", "region-b"
	wire := ECSProviderConfig{LocalApp: ecsWireApp, Sites: []ECSSiteConfig{config, second}}
	raw, _ := json.Marshal(map[string]ECSProviderConfig{"lab": wire})
	providers, err := DecodeECSProviders(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	p := (&Provider{}).WithECSProvider(providers["lab"])
	admitted := p.ecsTargets(ecsWireApp)
	plan := ecsWirePlan(1)
	if _, err := p.selectECSSite(ecsWireApp, admitted, plan); err == nil {
		t.Fatal("ambiguous site selected without a resource scope")
	}
	plan.Region = "region-a"
	site, err := p.selectECSSite(ecsWireApp, admitted, plan)
	if err != nil || site.id != "site-a" {
		t.Fatal("explicit scope did not resolve to the admitted site")
	}
	plan.ImageRef = "unregistered-image"
	if _, err := p.selectECSSite(ecsWireApp, admitted, plan); err == nil {
		t.Fatal("unregistered image transited the site")
	}
	plan.ImageRef, plan.Count = "", 11
	if _, err := p.selectECSSite(ecsWireApp, admitted, plan); err == nil {
		t.Fatal("host count exceeded the authorized limit")
	}
	if _, err := DecodeECSProviders(strings.Replace(string(raw), "https://", "http://", 1)); err == nil {
		t.Fatal("unencrypted gateway registered")
	}
	if _, err := DecodeECSProviders(`{"lab":{"localApp":"service-app","LocalApp":"not-authorized"}}`); err == nil {
		t.Fatal("ambiguous registration was accepted")
	}
}

func TestECSWireOptionalDiskFields(t *testing.T) {
	cfg := ecsWireSiteConfig(t, func(http.ResponseWriter, *http.Request) { t.Error("template inspection made a remote call") })
	cfg.DefaultRootSize = 0
	site := ecsWireRegisteredSite(t, cfg)
	positive, zero, negative, disallowed := 40, 0, -1, 201
	for _, tc := range []struct {
		name     string
		volume   string
		size     *int
		wantDisk bool
		rejected bool
	}{
		{"no data volume", "", nil, false, false},
		{"size without type", "", &positive, false, false},
		{"type without size", "SATA", nil, false, true},
		{"zero size", "SATA", &zero, false, false},
		{"negative size", "SATA", &negative, false, false},
		{"registered size", "SATA", &positive, true, false},
		{"outside size coverage", "SATA", &disallowed, false, true},
		{"unregistered data type", "other", &positive, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ecsWirePlan(1)
			in.DataType, in.DataSize = tc.volume, tc.size
			plan, err := site.prepare(in)
			if tc.rejected {
				if err == nil {
					t.Fatal("data volume outside the site registration was accepted")
				}
				return
			}
			if err != nil || plan.RootSize != nil {
				t.Fatal("original optional root size was not preserved")
			}
			raw, err := site.applicationBody(plan, false)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Spec struct {
					Components []struct {
						Properties map[string]json.RawMessage `json:"properties"`
					} `json:"components"`
				} `json:"spec"`
			}
			if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Spec.Components) != 1 {
				t.Fatal("optional disk plan did not produce one original component")
			}
			p := wire.Spec.Components[0].Properties
			if string(p["root_volume"]) != `{"volumetype":"SSD"}` || (p["data_volumes"] != nil) != tc.wantDisk {
				t.Fatal("original wire did not omit the optional disk fields")
			}
		})
	}
}
