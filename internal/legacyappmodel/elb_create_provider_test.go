package legacyappmodel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func fixtureELBCreateInput() ELBCreateInput {
	first := ELBCreateListener{Name: "fixture-listener-a", ListenerPort: 443, Protocol: "tcp", TimeOut: 60,
		BackendPort: 8080, Algorithm: "1", SessionStickyType: "1", HealthCheckType: "3", HealthCheckDelay: 4,
		HealthCheckTimeOut: 5, HealthCheckMaxRetries: 2, HealthCheckURL: "/ready", HealthCheckPort: 9000}
	second := first
	second.Name = "fixture-listener-b"
	second.ListenerPort = 444
	second.Algorithm = "4"
	second.HealthCheckTimeOut, second.HealthCheckMaxRetries, second.HealthCheckURL = 0, 0, ""
	return ELBCreateInput{TaskID: "fixture-task", OutParam: "vip", Listeners: []ELBCreateListener{first, second},
		Backends: []ELBCreateBackend{{HostName: "fixture-host-a", IP: "192.0.2.10"}, {HostName: "fixture-host-b", IP: "192.0.2.11"}}}
}

func fixtureELBCreateConfig(endpoint string) ELBCreateProviderConfig {
	return ELBCreateProviderConfig{Endpoint: endpoint, LocalApp: "fixture-local", HICEnvironment: "fixture-env",
		HICRegion: "fixture-hic", IAMEndpoint: endpoint + "/fixture-iam", IAMTokenKey: "synthetic-iam-appkey",
		Scopes: []ELBCreateScopeRegistration{{ELBCreateCloudScope: ELBCreateCloudScope{AppID: "fixture-provider-app",
			ProjectID: "fixture-project", Account: "fixture-account", AccountName: "fixture-account-name",
			Region: "hc_fixture-region", SecurityArea: "fixture-security"}, BackendCIDRs: []string{"192.0.2.0/24"},
			IAM: &ELBCreateIAMConfig{Enterprise: "fixture-iam-enterprise", Project: "fixture-iam-project",
				Account: "fixture-iam-account", Secret: "synthetic-fixture-secret"}}}}
}

func TestELBCreateOriginalTLSWire(t *testing.T) {
	raw, err := os.ReadFile("testdata/elb-create-original-wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var original []struct {
		Path, Method string
		Info, Body   document
	}
	if err := json.Unmarshal(raw, &original); err != nil {
		t.Fatal(err)
	}
	var wireCount, iamCount, permits atomic.Int32
	responses := []string{
		"{\"data\":{\"loadBalancerId\":\"fixture-lb\",\"attributes\":{\"status\":\"success\"}}}",
		"{\"data\":{\"id\":\"fixture-listener-443\",\"loadBalancerId\":\"fixture-lb\",\"attributes\":{\"resultCode\":2000033}}}",
		"{\"data\":{\"id\":\"fixture-listener-443-group\",\"listenerId\":\"fixture-listener-443\",\"attributes\":{\"resultCode\":\"3000010\"}}}",
		"{\"data\":{\"id\":\"fixture-lb\",\"attributes\":{\"vipList\":[{\"vip\":\"192.0.2.85\"}]}}}",
		"{\"data\":{\"id\":\"fixture-listener-444\",\"attributes\":{\"resultCode\":\"2000033\"}}}",
		"{\"data\":{\"id\":\"fixture-listener-444-group\",\"attributes\":{\"resultCode\":3000010}}}",
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, err := io.ReadAll(req.Body)
		if err != nil || req.Header.Get("Content-Type") != "application/json" {
			t.Error("invalid body or content type")
		}
		if req.URL.Path == "/fixture-iam" {
			iamCount.Add(1)
			var body document
			parseErr := json.Unmarshal(raw, &body)
			data := objectField(body, "data")
			expected := document{"method": "CREATE", "project": "fixture-iam-project", "enterprise": "fixture-iam-enterprise",
				"account": "fixture-iam-account", "secret": "synthetic-fixture-secret"}
			if parseErr != nil || req.Method != http.MethodPost || data.string("type") != "JWT-Token" ||
				req.Header.Get("appKey") != "synthetic-iam-appkey" || req.Header.Get("userid") != "createService" ||
				req.Header.Get("appid") != "fixture-iam-project" || !reflect.DeepEqual(objectField(data, "attributes"), expected) {
				t.Error("IAM request differs from original")
			}
			_, _ = io.WriteString(w, "{\"access_token\":\"synthetic-iam-reply\"}")
			return
		}
		index := int(wireCount.Add(1)) - 1
		if index >= len(original) {
			t.Error("unexpected supplier request")
			w.WriteHeader(http.StatusConflict)
			return
		}
		expect := original[index]
		var hic document
		hicErr := json.Unmarshal([]byte(req.Header.Get("X-HIC-Info")), &hic)
		if req.Method != expect.Method || req.URL.Path != expect.Path || req.URL.RawQuery != "" || hicErr != nil ||
			req.Header.Get("X-HIC-Scope") != "internal" || req.Header.Get("X-HIC-Rtype") != "sync" ||
			req.Header.Get("X-HIC-Env") != "fixture-env" || req.Header.Get("X-HIC-Region") != "fixture-hic" ||
			req.Header.Get("Authorization") != "synthetic-iam-reply" || !reflect.DeepEqual(hic, expect.Info) {
			t.Error("supplier method, path or headers differ from original")
		}
		if req.Method == http.MethodGet {
			if len(raw) != 0 {
				t.Error("VIP GET has an unexpected body")
			}
		} else {
			var body document
			if json.Unmarshal(raw, &body) != nil {
				t.Error("invalid supplier JSON")
			}
			data := objectField(body, "data")
			attrs := objectField(data, "attributes")
			switch data.string("type") {
			case "loadbalancer":
				if !strings.HasPrefix(attrs.string("name"), "elb-") {
					t.Error("invalid load balancer name")
				}
				attrs["name"] = "elb-FIXTURE"
			case "servergroup":
				if !strings.HasPrefix(attrs.string("serverGroupName"), "server-group-") {
					t.Error("invalid group name")
				}
				attrs["serverGroupName"] = "server-group-FIXTURE"
			}
			if !reflect.DeepEqual(body, expect.Body) {
				t.Errorf("supplier JSON differs from original at request %d", index)
			}
		}
		_, _ = io.WriteString(w, responses[index])
	}))
	defer server.Close()
	cfg := fixtureELBCreateConfig(server.URL)
	connector, err := NewELBCreateProvider("env-first", cfg, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithELBCreateProvider(connector)
	binding := p.ELBCreateBinding(cfg.LocalApp)
	scope := cfg.Scopes[0].ELBCreateCloudScope
	in := fixtureELBCreateInput()
	at := ELBCreateProgress{}
	permit := func(context.Context) (bool, error) {
		if iamCount.Load() != wireCount.Load()+1 {
			t.Error("send fence must run after IAM and before supplier")
		}
		permits.Add(1)
		return true, nil
	}
	call := func(op ELBCreateOperation, expectedID, expectedVIP string) {
		t.Helper()
		receipt, err := p.CallELBCreate(context.Background(), cfg.LocalApp, binding, "fixture-actor", scope, in, op, at, permit)
		if err != nil || receipt.Outcome != ELBCreateAccepted || receipt.ID != expectedID || receipt.VIP != expectedVIP {
			t.Fatalf("%s resulted in %+v / %v", op, receipt, err)
		}
	}
	call(ELBCreateLoadBalancer, "fixture-lb", "")
	at.LoadBalancerID = "fixture-lb"
	call(ELBCreateListenerOperation, "fixture-listener-443", "")
	at.ListenerID = "fixture-listener-443"
	call(ELBCreateServerGroup, "fixture-listener-443-group", "")
	call(ELBCreateGetVIP, "fixture-lb", "192.0.2.85")
	at.ListenerIndex, at.ListenerID = 1, ""
	call(ELBCreateListenerOperation, "fixture-listener-444", "")
	at.ListenerID = "fixture-listener-444"
	call(ELBCreateServerGroup, "fixture-listener-444-group", "")
	if wireCount.Load() != 6 || iamCount.Load() != 6 || permits.Load() != 5 {
		t.Fatal("unexpected IAM, supplier or fence count")
	}
}

func TestELBCreateTLSOwnershipRejectionAndLostReceipt(t *testing.T) {
	var mode, writes, iam atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/fixture-iam" {
			iam.Add(1)
			_, _ = io.WriteString(w, "{\"access_token\":\"synthetic-iam-token\"}")
			return
		}
		writes.Add(1)
		switch mode.Load() {
		case 0:
			hijack := w.(http.Hijacker)
			conn, _, err := hijack.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		case 1:
			w.WriteHeader(http.StatusForbidden)
		case 2:
			w.Header().Set("Location", "/unregistered")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case 3:
			_, _ = io.WriteString(w, "{\"data\":{\"id\":\"other-owned-id\",\"loadBalancerId\":\"fixture-lb\",\"attributes\":{\"status\":\"success\"}}}")
		case 4:
			_, _ = io.WriteString(w, "{\"data\":{\"appId\":\"other-app\",\"loadBalancerId\":\"fixture-lb\",\"attributes\":{\"status\":\"success\"}}}")
		}
	}))
	defer server.Close()
	cfg := fixtureELBCreateConfig(server.URL)
	connector, err := NewELBCreateProvider("env-first", cfg, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	p := (&Provider{}).WithELBCreateProvider(connector)
	binding := p.ELBCreateBinding(cfg.LocalApp)
	scope := cfg.Scopes[0].ELBCreateCloudScope
	in := fixtureELBCreateInput()
	const actor = "fixture-actor"
	at := ELBCreateProgress{}
	permit := func(context.Context) (bool, error) { return true, nil }
	for _, tc := range []struct {
		name, app, route string
		scope            ELBCreateCloudScope
		backends         []ELBCreateBackend
	}{
		{"other local application", "other-local", binding, scope, in.Backends},
		{"wrong physical binding", cfg.LocalApp, "other-binding", scope, in.Backends},
		{"foreign cloud project", cfg.LocalApp, binding, ELBCreateCloudScope{ProjectID: "other-project"}, in.Backends},
		{"address outside registered range", cfg.LocalApp, binding, scope, []ELBCreateBackend{{HostName: "fixture-host", IP: "198.51.100.2"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := in
			value.Backends = tc.backends
			reply, err := p.CallELBCreate(context.Background(), tc.app, tc.route, actor, tc.scope, value, ELBCreateLoadBalancer, at, permit)
			if reply.Outcome != ELBCreateNotSent || err == nil || writes.Load() != 0 || iam.Load() != 0 {
				t.Fatal("mismatched scope or unsafe input reached the supplier")
			}
		})
	}
	reply, err := p.CallELBCreate(context.Background(), cfg.LocalApp, binding, actor, scope, in, ELBCreateLoadBalancer, at,
		func(context.Context) (bool, error) { return false, nil })
	if err != nil || reply.Outcome != ELBCreateNotSent || writes.Load() != 0 || iam.Load() != 1 {
		t.Fatal("revoked permission after IAM allowed a write")
	}
	for i, outcome := range []ELBCreateOutcome{ELBCreateUnknown, ELBCreateRejected, ELBCreateUnknown, ELBCreateUnknown, ELBCreateUnknown} {
		mode.Store(int32(i))
		reply, err = p.CallELBCreate(context.Background(), cfg.LocalApp, binding, actor, scope, in, ELBCreateLoadBalancer, at, permit)
		if err != nil || reply.Outcome != outcome || writes.Load() != int32(i+1) {
			t.Fatalf("case %d = %+v / %v, writes %d", i, reply, err, writes.Load())
		}
	}
}

func TestELBCreateVIPAndReceiptRules(t *testing.T) {
	scope := fixtureELBCreateConfig("").Scopes[0].ELBCreateCloudScope
	at := ELBCreateProgress{LoadBalancerID: "fixture-lb"}
	for _, tc := range []struct {
		name, raw string
		status    int
		outcome   ELBCreateOutcome
		vip       string
	}{
		{"no VIP list", "{\"data\":{\"attributes\":{}}}", 200, ELBCreateWaiting, ""},
		{"empty first VIP", "{\"data\":{\"attributes\":{\"vipList\":[{},{\"vip\":\"192.0.2.2\"}]}}}", 200, ELBCreateWaiting, ""},
		{"numeric original conversion", "{\"data\":{\"id\":\"fixture-lb\",\"attributes\":{\"vipList\":[{\"vip\":786}]}}}", 200, ELBCreateAccepted, "786"},
		{"contradictory body", "{\"error\":{\"detail\":\"bad\"},\"data\":{\"attributes\":{\"vipList\":[{\"vip\":\"192.0.2.2\"}]}}}", 200, ELBCreateUnknown, ""},
		{"foreign id", "{\"data\":{\"id\":\"other-lb\",\"attributes\":{\"vipList\":[{\"vip\":\"192.0.2.2\"}]}}}", 200, ELBCreateUnknown, ""},
		{"object first VIP", "{\"data\":{\"attributes\":{\"vipList\":[{\"vip\":{\"ignored\":\"err\"}}]}}}", 200, ELBCreateUnknown, ""},
		{"remote explicit refusal", "", 403, ELBCreateRejected, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var obj document
			_ = json.Unmarshal([]byte(tc.raw), &obj)
			got := interpretELBCreateReply(tc.status, obj, scope, ELBCreateGetVIP, at)
			if got.Outcome != tc.outcome || got.VIP != tc.vip {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestELBCreateValidationAndStableBindings(t *testing.T) {
	env := "fixture-env"
	cfg := fixtureELBCreateConfig("https://fixed.example.test")
	p, err := NewELBCreateProvider(env, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	registered := cfg.Scopes[0].ELBCreateCloudScope
	receiptScope := (&Provider{}).WithELBCreateProvider(p).ELBCreateReceiptScope(cfg.LocalApp, registered)
	cfg.Scopes[0].IAM.Secret = "rotated-synthetic-secret"
	cfg.Scopes[0].BackendCIDRs = append(cfg.Scopes[0].BackendCIDRs, "192.0.2.10/24")
	rotated, err := NewELBCreateProvider(env, cfg, nil)
	if err != nil || rotated.binding != p.binding {
		t.Fatal("normalization or secret rotation changed binding")
	}
	cfg.Scopes[0].BackendCIDRs = []string{"192.0.2.0/25"}
	changed, err := NewELBCreateProvider(env, cfg, nil)
	if err != nil || changed.binding == p.binding || receiptScope != (&Provider{}).WithELBCreateProvider(changed).ELBCreateReceiptScope(cfg.LocalApp, registered) {
		t.Fatal("scope policy change should affect binding, not remote ID namespace")
	}
	other, err := NewELBCreateProvider("different-local-environment", cfg, nil)
	if err != nil || other.binding == changed.binding {
		t.Fatal("a source binding must include environment identity")
	}
	rows := []document{{"name": "listener-one", "listenerPort": "$" + "{bindPort}", "protocol": "tcp",
		"algorithm": "1", "sessionStickyType": "1", "backendPort": "8080", "healthCheckUrl": "$" + "{health.path}"}}
	step := document{"relatedEc2": "$" + "{earlier.nodes[1,0]}$" + "{local}", "listeners": rows, "outParam": "lbVip"}
	if err := validateELBCreateStep(step); err != nil {
		t.Fatal(err)
	}
	if _, err := parseELBCreateListeners(rows); err == nil {
		t.Fatal("unresolved input passed execution validation")
	}
	rows[0]["listenerPort"], rows[0]["healthCheckUrl"] = "443", "/health"
	if _, err := parseELBCreateListeners(rows); err != nil {
		t.Fatal(err)
	}
	for value, key := range map[string]string{"65536": "listenerPort", "http://unregistered.example": "healthCheckUrl", "59": "timeOut"} {
		original := rows[0][key]
		rows[0][key] = value
		if _, err := parseELBCreateListeners(rows); err == nil {
			t.Fatalf("unsafe %s passed", key)
		}
		rows[0][key] = original
	}
	if parsed, err := parseELBCreateListeners(append(rows, document{"name": "listener-two", "listenerPort": "443",
		"protocol": "tcp", "algorithm": "4", "sessionStickyType": "1", "backendPort": "8080"})); err != nil || len(parsed) != 2 {
		t.Fatal("distinct names using one port must share the first remote listener", err)
	}
}
