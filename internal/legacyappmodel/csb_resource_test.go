package legacyappmodel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func fixtureDNSResource() (document, CSBResourceTarget) {
	return document{"stepType": cloudDNSStep, "stepName": "DNS", "sourceName": "dns-stack", "region": "fixture-region",
			"zoneId": "fixture-zone", "recordName": "fixture.example.test", "recordType": "A", "recordDescription": "fixture",
			"records": "192.0.2.12,192.0.2.13;192.0.2.14 "},
		CSBResourceTarget{StackName: "dns-stack", Region: "fixture-region", ImportExisting: "true",
			DNS: &CloudDNSScope{ZoneID: "fixture-zone", ZoneName: "example.test", RecordTypes: []string{"A"}}}
}

func TestCloudDNSApplicationOriginalAndScope(t *testing.T) {
	step, target := fixtureDNSResource()
	scope, err := normalizeCloudDNSScope(*target.DNS)
	if err != nil {
		t.Fatal(err)
	}
	target.DNS = &scope
	actual, err := buildCloudDNSApplication(step, target)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(actual)
	got, err := decodeESImportObject(encoded)
	if err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("testdata/cloud-dns-original.json")
	if err != nil {
		t.Fatal(err)
	}
	want, err := decodeESImportObject(golden)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("DNS application differs from the released consumer", string(encoded), err)
	}
	for key, value := range map[string]string{"zoneId": "another-zone", "recordName": "outside.test", "recordType": "AAAA", "records": "wrong-address"} {
		step, _ := fixtureDNSResource()
		step[key] = value
		if _, err := buildCloudDNSApplication(step, target); err == nil {
			t.Fatal("accepted out-of-scope DNS value", key)
		}
	}
}

func TestCSBResourceApprovalAndCounts(t *testing.T) {
	point, target := fixtureDNSResource()
	connection := CSBStackProviderConfig{Endpoint: "https://gateway.example.test/ops", LocalApp: "app-a", CreateKey: "apply", QueryKey: "detail",
		Targets: []CSBStackTarget{{StackName: "raw", BodyFormat: "json", TemplateSHA256: csbStackHash("raw")}}, Authorization: "fixture-one"}
	before, err := NewCSBStackProvider("env", connection, nil)
	if err != nil {
		t.Fatal(err)
	}
	connection.ResourceTargets = []CSBResourceTarget{target}
	newProvider := func() *CSBStackProvider {
		t.Helper()
		reg, e := NewCSBStackProvider("env", connection, nil)
		if e != nil {
			t.Fatal(e)
		}
		return reg
	}
	after := newProvider()
	if before.scope != after.scope || after.resourceScope == "" || after.scope == after.resourceScope {
		t.Fatal("existing raw work changed owner when enabling DNS")
	}
	connection.Authorization = "fixture-two"
	if newProvider().resourceScope == after.resourceScope {
		t.Fatal("unnamed static authority crossed credential scopes")
	}
	connection.AuthorizationTenant = "stable-tenant"
	named := newProvider()
	connection.Authorization = "fixture-three"
	if newProvider().resourceScope != named.resourceScope {
		t.Fatal("rotation inside a named authority changed the typed binding")
	}
	for _, test := range []struct {
		counts  string
		outcome CSBStackOutcome
	}{
		{`{"totalNum":1,"successNum":1}`, CSBStackSucceeded},
		{`{"totalNum":"1","importNum":"1"}`, CSBStackSucceeded},
		{`{"totalNum":0}`, CSBStackUnknown},
		{`{"totalNum":2,"successNum":2}`, CSBStackUnknown},
		{`{"totalNum":1,"successNum":0,"importNum":0}`, CSBStackUnknown},
		{`{"totalNum":1,"successNum":-1,"importNum":2}`, CSBStackUnknown},
	} {
		reply, err := decodeESImportObject([]byte(`{"metadata":{"status":"SUCCESS"},"success":{},"num":` + test.counts + `}`))
		if err != nil {
			t.Fatal(err)
		}
		result := csbResourceReceipt(point, reply, objectField(reply, "metadata"), 1, "owned")
		if result.Outcome != test.outcome {
			t.Error("incorrect application component count", test.counts, result.Outcome)
		}
	}
}

func TestCSBResourceJobPublishesOnlyItsCurrentVIP(t *testing.T) {
	elb, scope := fixtureCloudELB()
	dns, dnsTarget := fixtureDNSResource()
	elb["stepName"], elb["relatedEc2"] = "ELB", "${hosts}"
	dns["records"] = "${vip}"
	target := CSBResourceTarget{StackName: "fixture-stack", Region: "fixture-region", ELB: &scope}
	var elbCalls, dnsCalls, detail atomic.Int32
	var pause atomic.Bool
	var f *runtimeStepFixture
	f = newStackFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("userid") != "trusted-account" || r.Header.Get("appid") != "owner" {
			t.Error("incorrect original application or job actor")
		}
		if r.Header.Get("appKey") == "create" {
			var body document
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			name := objectField(body, "metadata").string("name")
			switch name {
			case "fixture-stack":
				elbCalls.Add(1)
				if len(objectField(body, "spec").objects("components")) != 6 {
					t.Error("original ELB components missing")
				}
				fmt.Fprint(w, `{"data":{"id":"owned-elb"}}`)
			case "dns-stack":
				dnsCalls.Add(1)
				rows := objectField(body, "spec").objects("components")
				if len(rows) != 1 || fmt.Sprint(objectField(rows[0], "properties")["records"]) != "[192.0.2.41]" {
					t.Error("DNS did not receive the winning VIP")
				}
				fmt.Fprint(w, `{"data":{"id":"owned-dns"}}`)
			default:
				t.Error("unexpected stack")
			}
			return
		}
		switch id := r.Header.Get("id"); id {
		case "owned-elb":
			n := detail.Add(1)
			count := 6
			if n == 1 {
				count = 5
			}
			if pause.Swap(false) {
				f.allowed.Store(false)
			}
			fmt.Fprintf(w, `{"metadata":{"id":"owned-elb","appid":"owner","name":"fixture-stack","status":"SUCCESS"},"num":{"totalNum":6,"successNum":%d},"success":{"fixture-elb":{"vip_address":"192.0.2.41"}},"imported":{"fixture-elb":{"vip_address":"192.0.2.19"}}}`, count)
		case "owned-dns":
			fmt.Fprint(w, `{"metadata":{"id":"owned-dns","appid":"owner","name":"dns-stack","status":"success"},"num":{"totalNum":1,"importNum":1},"success":{}}`)
		default:
			t.Error("query did not use original accepted ID", id)
		}
	}, target, dnsTarget)
	model := document{"amName": "resource-test", "amVersion": "1", "amType": "app", "share": "N", "steps": []document{elb, dns}}
	raw, _ := json.Marshal(model)
	id := f.call("POST", Prefix+"/save", "owner", string(raw), "200").string("data")
	request := fmt.Sprintf(`{"amId":%q,"jobName":"resource chain","timeOut":"180","regions":"global","inputParams":[{"key":"hosts","type":"hosts","value":[{"hostName":"fixture-host","ip":"192.0.2.15"}]}]}`, id)
	job := f.call("POST", DeployPrefix+"/deployApp", "owner", request, "200").string("jobId")
	advance := func() {
		t.Helper()
		if _, e := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'configCheckAfter' WHERE family=$1 AND payload->>'jobId'=$2`, taskFamily, job); e != nil {
			t.Fatal(e)
		}
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	advance()
	advance()
	if elbCalls.Load() != 1 || detail.Load() != 1 || dnsCalls.Load() != 0 {
		t.Fatal("incomplete components advanced the graph")
	}
	pause.Store(true)
	advance()
	var phase string
	if err := f.s.db.QueryRow(`SELECT state FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1`, job).Scan(&phase); err != nil || phase != "accepted" || dnsCalls.Load() != 0 {
		t.Fatal("revoked read published a terminal result", phase, err)
	}
	f.allowed.Store(true)
	for range 6 {
		advance()
	}
	if f.state(job) != "success" || elbCalls.Load() != 1 || dnsCalls.Load() != 1 || detail.Load() != 3 {
		t.Fatal("unable to resume and deliver VIP exactly once", f.state(job), elbCalls.Load(), dnsCalls.Load(), detail.Load())
	}
	tx, err := f.s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	work, ok, err := f.s.readRuntimeWork(context.Background(), tx, job, "owner")
	tx.Rollback()
	if err != nil || !ok || work.inputs["vip"].string("name") != "vip" || work.inputs["vip"].string("value") != "192.0.2.41" {
		t.Fatal("missing original output alias", err)
	}
	var projected string
	if err := f.s.db.QueryRow(`SELECT payload->>'execBody' FROM liveops_deployment_doc WHERE id=$1`, f.task(job, "ELB")).Scan(&projected); err != nil || !strings.Contains(projected, "owned-elb") || strings.Contains(projected, "thirdJobId") || strings.Contains(projected, "192.0.2.") {
		t.Fatal("public task lost its original deployId or exposed private data", err)
	}
}

func TestResourceHostsKeepOriginalReferencesAndDirectory(t *testing.T) {
	inputs := map[string]document{"backend": {"type": "hosts", "value": []document{
		{"hostName": "one", "ip": "192.0.2.1"}, {"hostName": "two", "ip": "192.0.2.2"}}}}
	v := deploymentFieldValues{own: inputs, related: []string{"other"}, peers: map[string][]*deploymentJob{
		"other": {{inputs: map[string]document{"list": {"type": "hosts", "value": []document{{"hostName": "one", "ip": "192.0.2.3"}, {"ip": "192.0.2.4"}}}}}},
	}}
	rows, err := v.resourceHosts(elbHostToken.FindAllStringSubmatch("${backend[1,0]}${other.list}", -1))
	if err != nil || len(rows) != 2 || rows[0].string("hostName") != "two" || rows[1].string("ip") != "192.0.2.3" {
		t.Fatal("selected/combined host inputs lost their order, deduplication or authority", rows, err)
	}
	if _, err = v.resourceHosts(elbHostToken.FindAllStringSubmatch("${backend[3]}", -1)); err == nil {
		t.Fatal("out-of-bounds host index allowed")
	}
	db := modelDB(t)
	if _, err := db.Exec(`CREATE TABLE nodes(id text PRIMARY KEY, project_id text, name text, address text,disabled_at timestamptz);
 INSERT INTO nodes(id,project_id,name,address) VALUES ('a','alpha','node','192.0.2.10'),('b','beta','node','192.0.2.20'),('c','beta','foreign','192.0.2.21')`); err != nil {
		t.Fatal(err)
	}
	s := service{db: db, parameterEnvironment: "alpha", parameterApp: "app"}
	point := document{"stepType": cloudELBStep, "relatedEc2": []document{{"hostName": "node"}}}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := s.bindResourceNodes(t.Context(), tx, "app", point)
	if err != nil || len(bindings) != 1 || bindings[0].ID != "a" || bindings[0].Address != "192.0.2.10" {
		t.Fatal("wrong environment node bound", bindings, err)
	}
	tx.Rollback()
	if _, err = db.Exec(`UPDATE nodes SET address='192.0.2.11' WHERE id='a'`); err != nil {
		t.Fatal(err)
	}
	tx, err = db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if s.checkResourceNodes(t.Context(), tx, "app", bindings) != errResourceNodeSelection {
		t.Fatal("changed directory allowed at handoff")
	}
	if _, err = s.resourceNodes(t.Context(), tx, "app", []string{"foreign"}, false); err != errResourceNodeSelection {
		t.Fatal("other environment supplied an address", err)
	}
	if _, err = tx.Exec(`INSERT INTO nodes(id,project_id,name,address) VALUES('d','alpha','node','192.0.2.12')`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.resourceNodes(t.Context(), tx, "app", []string{"node"}, false); err != errResourceNodeSelection {
		t.Fatal("ambiguous backend chosen", err)
	}
}

func TestResourceGroupHostInputCompatibility(t *testing.T) {
	for _, group := range []bool{true, false} {
		job := deploymentJob{model: document{"stepParams": []any{map[string]any{"name": "hosts", "type": "hosts"}}},
			job: document{}, inputs: map[string]document{"hosts": {"key": "hosts", "type": "string", "value": `[{"hostName":"n","ip":"192.0.2.7"}]`}}}
		if err := job.applyInputDefaults(group); err != nil {
			t.Fatal("string map did not retain its typed host array", err)
		}
		value, err := controlHosts(job.inputs["hosts"])
		if err != nil || len(value) != 1 || value[0].string("ip") != "192.0.2.7" {
			t.Fatal(value, err)
		}
	}
	model := document{"steps": []any{map[string]any{"stepType": cloudELBStep, "stepName": "ELB", "relatedEc2": "${hosts}"}},
		"stepParams": []any{map[string]any{"name": "hosts", "type": "string", "desc": "[ELB]步骤使用参数."}, map[string]any{"name": "manual", "value": "unchanged", "type": "string"}}}
	normalizeStackDeclarations(model)
	params := model.objects("stepParams")
	if len(params) != 2 || params[0].string("type") != "hosts" || params[1].string("value") != "unchanged" {
		t.Fatal("legacy generated declarations did not upgrade safely", params)
	}
}

func TestResourceApplicationScopedEcho(t *testing.T) {
	metadata := map[string]any{"id": "accepted", "appid": "app", "name": "stack"}
	for _, row := range []map[string]any{{"deployID": "other"}, {"APPID": "other"}, {"StackName": "other"}, {"Results": []any{}}} {
		if csbStackIdentity(nil, row, metadata, "accepted", "app", "stack", false) {
			t.Fatal("accepted contradictory identity from another response field", row)
		}
	}
	elb, _ := fixtureCloudELB()
	reply, err := decodeESImportObject([]byte(`{"metadata":{"status":"SUCCESS"},"num":{"totalNum":2,"successNum":1,"importNum":1},"success":{"fixture-elb":{"vip_address":"192.0.2.41"}},"imported":{"fixture-elb":{"vip_address":"192.0.2.19"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	result := csbResourceReceipt(elb, reply, objectField(reply, "metadata"), 6, "accepted")
	if result.Outcome != CSBStackSucceeded || result.Outputs["vip"] != "192.0.2.41" {
		t.Fatal("the provider's complete total should work for six submitted components", result)
	}
}
