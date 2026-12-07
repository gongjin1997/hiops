package legacyappmodel

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func fixtureCloudELB() (document, CloudELBScope) {
	step := document{
		"stepType": "createCloudELB", "sourceName": "fixture-stack", "elbName": "fixture-elb",
		"region": "fixture-region", "vpcId": "fixture-vpc", "subnetId": "fixture-backend", "vipSubnetId": "fixture-vip",
		"protocol": "TCP", "lbAlgorithm": "ROUND_ROBIN", "description": "fixture", "delay": 5, "maxRetries": 3,
		"timeout": 4, "type": "TCP", "outParam": "vip",
		"protocolPort": []document{{"listenerPort": "443", "poolPort": "80,81", "monitorPort": "8080"}},
		"relatedEc2":   []document{{"hostName": "fixture-host", "ip": "192.0.2.15"}},
	}
	return step, CloudELBScope{
		ELBName: "fixture-elb", VPCID: "fixture-vpc", SubnetID: "fixture-backend",
		VIPSubnetID: "fixture-vip", BackendCIDRs: []string{"192.0.2.0/24"},
	}
}

func TestCloudELBApplicationOriginalJava8(t *testing.T) {
	step, scope := fixtureCloudELB()
	body, count, err := buildCloudELBApplication(step, "fixture-stack", "fixture-region", "true", scope)
	if err != nil || count != 6 {
		t.Fatalf("rendered %d components: %v", count, err)
	}
	got, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/cloud-elb-original.json")
	if err != nil {
		t.Fatal(err)
	}
	want, err := decodeESImportObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := decodeESImportObject(got)
	if err != nil || !reflect.DeepEqual(parsed, want) {
		t.Fatalf("Go and original Java gateway request differ\nGo: %s\nJava: %s", got, raw)
	}
}

func TestCloudELBApplicationRejectsForeignOrAmbiguousInputs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(document, *CloudELBScope)
	}{
		{"different region", func(step document, _ *CloudELBScope) { step["region"] = "other" }},
		{"different VPC by legacy spelling", func(step document, _ *CloudELBScope) { step["vpcid"] = "other" }},
		{"different subnet", func(step document, _ *CloudELBScope) { step["vipSubnetId"] = "other" }},
		{"other load balancer", func(step document, _ *CloudELBScope) { step["elbName"] = "other" }},
		{"other backend range", func(_ document, scope *CloudELBScope) { scope.BackendCIDRs = []string{"198.51.100.0/24"} }},
		{"no approval for backends", func(_ document, scope *CloudELBScope) { scope.BackendCIDRs = nil }},
		{"unbounded range", func(_ document, scope *CloudELBScope) { scope.BackendCIDRs = []string{"0.0.0.0/0"} }},
		{"unexpanded host reference", func(step document, _ *CloudELBScope) { step["relatedEc2"] = "$" + "{hosts}" }},
		{"duplicate hosts", func(step document, _ *CloudELBScope) {
			hosts := step["relatedEc2"].([]document)
			step["relatedEc2"] = []document{hosts[0], hosts[0]}
		}},
		{"same numeric listener", func(step document, _ *CloudELBScope) {
			step["protocolPort"] = []document{{"listenerPort": "80", "poolPort": "80"}, {"listenerPort": "080", "poolPort": "80"}}
		}},
		{"same numeric backend port", func(step document, _ *CloudELBScope) {
			step["protocolPort"] = []document{{"listenerPort": 80, "poolPort": "80,080"}}
		}},
		{"port too high", func(step document, _ *CloudELBScope) {
			step["protocolPort"] = []document{{"listenerPort": 80, "poolPort": "65536"}}
		}},
		{"description non-scalar", func(step document, _ *CloudELBScope) { step["description"] = document{} }},
		{"health path as destination", func(step document, _ *CloudELBScope) { step["urlPath"] = "//invalid.invalid/probe" }},
		{"scope type injection", func(_ document, scope *CloudELBScope) { scope.ComponentTypes.Member = "https://invalid.invalid" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step, scope := fixtureCloudELB()
			tc.change(step, &scope)
			if _, _, err := buildCloudELBApplication(step, "fixture-stack", "fixture-region", "true", scope); err == nil {
				t.Fatal("unexpectedly rendered an unapproved or ambiguous provider request")
			}
		})
	}
	step, scope := fixtureCloudELB()
	step["relatedEc2"], scope.BackendCIDRs = []document{}, nil
	if _, count, err := buildCloudELBApplication(step, "fixture-stack", "fixture-region", "true", scope); err != nil || count != 4 {
		t.Fatalf("explicit empty backend list produced %d components: %v", count, err)
	}
}

func TestCloudELBOutputOriginalStringAndOwnership(t *testing.T) {
	step, _ := fixtureCloudELB()
	for _, tc := range []struct {
		name  string
		body  string
		value string
		ok    bool
	}{
		{"created overrides import", `{"success":{"fixture-elb":{"id":"one","vip_address":"192.0.2.41"}},"imported":{"fixture-elb":{"id":"one","vip_address":"192.0.2.40"}}}`, "192.0.2.41", true},
		{"imported with empty success", `{"success":{},"imported":{"fixture-elb":{"vip_address":"192.0.2.40"}}}`, "192.0.2.40", true},
		{"numeric coerced to string", `{"success":{"fixture-elb":{"vip_address":42}}}`, "42", true},
		{"boolean coerced to string", `{"success":{"fixture-elb":{"vip_address":false}}}`, "false", true},
		{"empty owned resource row has no output", `{"success":{"fixture-elb":{}}}`, "", true},
		{"explicit empty has no output", `{"success":{"fixture-elb":{"vip_address":""}}}`, "", true},
		{"absent VIP has no output", `{"success":{"fixture-elb":{"id":"one"}}}`, "", true},
		{"foreign name", `{"success":{"fixture-elb":{"name":"foreign","vip_address":"192.0.2.40"}}}`, "", false},
		{"conflicting remote lb IDs", `{"success":{"fixture-elb":{"id":"one","vip_address":"192.0.2.41"}},"imported":{"fixture-elb":{"id":"two","vip_address":"192.0.2.40"}}}`, "", false},
		{"missing row", `{"success":{"foreign":{"vip_address":"192.0.2.40"}}}`, "", false},
		{"nonobject row", `{"success":{"fixture-elb":["192.0.2.40"]}}`, "", false},
		{"malformed bucket", `{"success":[],"imported":{"fixture-elb":{"vip_address":"192.0.2.40"}}}`, "", false},
		{"control character", `{"success":{"fixture-elb":{"vip_address":"bad\nvalue"}}}`, "", false},
		{"long value", `{"success":{"fixture-elb":{"vip_address":"` + strings.Repeat("a", 257) + `"}}}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply, err := decodeESImportObject([]byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			out, ok := cloudELBOutputs(step, reply)
			if ok != tc.ok || ok && tc.value == "" && len(out) != 0 || ok && tc.value != "" && out["vip"] != tc.value {
				t.Fatalf("unexpected output acceptance %t, value %v", ok, out)
			}
		})
	}
}
