package legacyappmodel

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
)

const eksTestAttempt = "a617925246894ab6b54d10a35005b728"

func eksReceiptFixturePlan() EKSPlan {
	return EKSPlan{"appid": "cloud-svc", "benifitAppid": "business", "enterpriseid": "org", "accountid": "acct", "clusterName": "demo", "regionCode": "region"}
}

func TestEKSGatewayNameOwnershipAndOriginalOutputs(t *testing.T) {
	p := eksReceiptFixturePlan()
	actor := "applicant"
	s := &eksRuntimeSite{binding: "registered-site", tenants: map[eksRuntimeTenant]bool{p.runtimeTenant(): true}, authorization: "fixture-private", createKey: "create", queryKey: "detail"}
	ack := eksRuntimeAck{Binding: s.attemptBinding(p, actor, eksTestAttempt), Acknowledged: true}
	raw := func(rows ...any) []byte {
		if rows == nil {
			rows = []any{}
		}
		b, _ := json.Marshal(map[string]any{"code": "200", "data": map[string]any{"data": rows}})
		return b
	}
	one := func(attrs map[string]any) any { return map[string]any{"attributes": attrs} }
	success := map[string]any{"clusterName": "demo", "status": 2, "clusterId": "uid-1"}
	for _, test := range []struct {
		name    string
		payload []byte
		ack     eksRuntimeAck
		want    CSBStackOutcome
	}{
		{"nameless row is skipped", raw(one(map[string]any{"status": "2"}), one(success)), ack, CSBStackSucceeded},
		{"unrelated invalid ID", raw(one(map[string]any{"clusterName": "another", "clusterId": "bad/value"}), one(success)), ack, CSBStackSucceeded},
		{"absent", raw(), ack, CSBStackWaiting}, {"valid", raw(one(success)), ack, CSBStackSucceeded},
		{"duplicate", raw(one(success), one(success)), ack, CSBStackUnknown},
		{"foreign scope", raw(one(map[string]any{"clusterName": "demo", "status": "2", "clusterId": "uid-1", "enterpriseid": "other"})), ack, CSBStackUnknown},
		{"missing ID", raw(one(map[string]any{"clusterName": "demo", "status": "2"})), ack, CSBStackUnknown},
		{"known failed", raw(one(map[string]any{"clusterName": "demo", "status": "4"})), ack, CSBStackFailed},
		{"unrelated", raw(one(map[string]any{"clusterName": "another", "status": "2", "clusterId": "uid-2"})), ack, CSBStackWaiting},
		{"unknown state", raw(one(map[string]any{"clusterName": "demo", "status": "unlisted"})), ack, CSBStackWaiting},
		{"lost acknowledgement", raw(one(success)), eksRuntimeAck{Binding: ack.Binding}, CSBStackUnknown},
		{"independent correlation", raw(one(map[string]any{"clusterName": "demo", "status": "2", "clusterId": "uid-1", "requestId": eksTestAttempt})), eksRuntimeAck{Binding: ack.Binding}, CSBStackSucceeded},
		{"wrong correlation", raw(one(map[string]any{"clusterName": "demo", "status": "2", "clusterId": "uid-1", "requestId": "old"})), ack, CSBStackUnknown},
		{"ack ID changed", raw(one(success)), eksRuntimeAck{Binding: ack.Binding, Acknowledged: true, ExpectedID: "another"}, CSBStackUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			list, valid := decodeEKSClusterList(test.payload, p.runtimeTenant())
			if !valid {
				t.Fatal("did not parse original list")
			}
			result := s.evaluate(list, p, actor, eksTestAttempt, test.ack)
			if result.Outcome != test.want {
				t.Fatalf("outcome=%s, want %s", result.Outcome, test.want)
			}
			out, ok := s.terminalOutputs(p, "cluster", actor, eksTestAttempt, test.ack, result)
			if ok != (test.want == CSBStackSucceeded) {
				t.Fatal("unexpected output availability")
			}
			if ok {
				var h map[string]string
				if out["cluster"] != "uid-1" || json.Unmarshal([]byte(out[eksHeaderOutput]), &h) != nil || !reflect.DeepEqual(h, map[string]string{"enterpriseid": "org", "accountid": "acct", "benifitprojectid": "business"}) {
					t.Fatal("wrong downstream cluster ID or tenant fields", out)
				}
			}
		})
	}
	for _, bad := range []string{`{}`, `{"code":"201","data":{"data":[]}}`, `{"data":null}`, `{"data":{"data":[],"nextToken":"more"}}`, `{"data":[{}]}`, `{"data":[],"links":{"next":"page2"}}`, `{"data":[],"data":[]}`} {
		if _, ok := decodeEKSClusterList([]byte(bad), p.runtimeTenant()); ok {
			t.Fatal("incomplete/ambiguous list treated as empty", bad)
		}
	}
}

func TestEKSGatewayPreflightOneWriteAndReadOnlyRecovery(t *testing.T) {
	p := eksReceiptFixturePlan()
	actor := "operator"
	var mu sync.Mutex
	var rows []any
	creates, queries := 0, 0
	drop := false
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != "POST" || r.URL.Path != "/gateway" || r.Header.Get("userid") != actor || r.Header.Get("appid") != "local" || r.Header.Get("authorization") != "fixture-private" {
			t.Error("wrong site/actor identity")
		}
		h := map[string]string{}
		if json.Unmarshal([]byte(r.Header.Get("X-HIC-Info")), &h) != nil || !reflect.DeepEqual(h, p.runtimeTenant().hic(true)) {
			t.Error("wrong HIC tenant")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid body")
		}
		switch r.Header.Get("appKey") {
		case "query":
			queries++
			if len(body) != 0 || r.Header.Get(xacRequestIDHeader) != "" {
				t.Error("list query disclosed attempt or supplied a selector")
			}
			reply := rows
			if reply == nil {
				reply = []any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": reply})
		case "create":
			creates++
			if r.Header.Get(xacRequestIDHeader) != eksTestAttempt || body["data"].(map[string]any)["type"] != "cluster" {
				t.Error("unbound create")
			}
			rows = []any{map[string]any{"attributes": map[string]any{"clusterId": "uid-1", "clusterName": "demo", "status": "2", "requestId": eksTestAttempt}}}
			if drop {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200", "data": map[string]any{"data": map[string]any{"attributes": map[string]string{"clusterName": "demo", "clusterId": "uid-1"}}}})
		default:
			t.Error("unknown operation")
		}
	}))
	defer gateway.Close()
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw}))
	s, err := newEKSRuntimeSite(eksRuntimeRegistration{Environment: "lab", LocalApp: "local", Endpoint: gateway.URL + "/gateway", Authorization: "fixture-private", CreateKey: "create", QueryKey: "query", CAPEM: cert, Tenants: []eksRuntimeTenant{p.runtimeTenant()}})
	if err != nil {
		t.Fatal(err)
	}
	permits := 0
	permit := func(context.Context) (bool, error) { permits++; return true, nil }
	if _, out, e := s.submit(t.Context(), p, actor, eksTestAttempt, func(context.Context) (bool, error) { return false, nil }); e != nil || out != CSBStackNotSent {
		t.Fatal("unapproved write")
	}
	mu.Lock()
	drop = true
	mu.Unlock()
	ack, out, e := s.submit(t.Context(), p, actor, eksTestAttempt, permit)
	if e != nil || out != CSBStackUnknown || ack.Acknowledged || ack.Binding == "" {
		t.Fatal("did not retain lost-ack attempt", out, e)
	}
	a := s.observe(t.Context(), p, actor, eksTestAttempt, ack)
	if a.Outcome != CSBStackSucceeded || a.ID != "uid-1" {
		t.Fatal("lost acknowledgement did not recover the attested UID")
	}
	if _, out, e = s.submit(t.Context(), p, actor, eksTestAttempt, permit); e == nil || out != CSBStackRejected {
		t.Fatal("pre-existing cluster accepted")
	}
	if a = s.observe(t.Context(), p, "new-actor", eksTestAttempt, ack); a.Outcome != CSBStackNotSent {
		t.Fatal("new owner accepted")
	}
	mu.Lock()
	defer mu.Unlock()
	if creates != 1 || queries != 4 || permits != 1 {
		t.Fatal("unexpected network activity", creates, queries, permits)
	}
}

func TestEKSGatewayDoesNotExposeCredentialAsClusterID(t *testing.T) {
	plan := eksReceiptFixturePlan()
	site := &eksRuntimeSite{binding: "site", authorization: "Bearer fixture", createKey: "create", queryKey: "read", tenants: map[eksRuntimeTenant]bool{plan.runtimeTenant(): true}}
	ack := eksRuntimeAck{Binding: site.attemptBinding(plan, "local-actor", eksTestAttempt), Acknowledged: true}
	for _, id := range []string{"fixture", "fixture-cluster", "normal-cluster"} {
		list := eksRuntimeClusterList{rows: []eksClusterRow{{id: id, name: plan["clusterName"], status: "2", scoped: true}}}
		got := site.evaluate(list, plan, "local-actor", eksTestAttempt, ack)
		outputs, allowed := site.terminalOutputs(plan, "cluster", "local-actor", eksTestAttempt, ack, got)
		if id == "normal-cluster" {
			if !allowed || outputs["cluster"] != id {
				t.Fatal("ordinary cluster ID not published")
			}
		} else if allowed || len(outputs) != 0 || got.Outcome == CSBStackSucceeded {
			t.Fatal("credential-bearing identifier reached a downstream field")
		}
	}
}

func TestEKSOriginalHeaderOutputNameCollision(t *testing.T) {
	p := eksReceiptFixturePlan()
	site := &eksRuntimeSite{binding: "registered-site", tenants: map[eksRuntimeTenant]bool{p.runtimeTenant(): true}, authorization: "private-token", createKey: "create", queryKey: "read"}
	a := eksRuntimeAck{Acknowledged: true, Binding: site.attemptBinding(p, "actor", eksTestAttempt)}
	out, ok := site.terminalOutputs(p, eksHeaderOutput, "actor", eksTestAttempt, a, CSBStackReceipt{Outcome: CSBStackSucceeded, Terminal: true, Status: "2", ID: "test-id"})
	var h map[string]string
	if !ok || len(out) != 1 || json.Unmarshal([]byte(out[eksHeaderOutput]), &h) != nil || h["accountid"] != "acct" {
		t.Fatal("original second write must retain the HIC header")
	}
}
