package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"liveops/internal/legacydelivery"
	"liveops/internal/legacysystem"
)

func TestCreateCloudELBDeploymentFunctionsPostgres(t *testing.T) {
	point, scope := fixtureCloudELB()
	var queryReady, denyAtHandoff, dictionaryAllowed, globalAllowed atomic.Bool
	var writes, queries atomic.Int32
	var seen sync.Map
	dictionaryAllowed.Store(true)
	globalAllowed.Store(true)
	f := newStackFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("appid") != "owner" || r.Header.Get("userid") != "trusted-account" {
			t.Error("lost original authorization context")
		}
		switch r.Header.Get("appKey") {
		case "create":
			var body document
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			id := writes.Add(1)
			seen.Store(id, body)
			fmt.Fprintf(w, `{"data":{"id":"fixture-elb-%d"}}`, id)
		case "query":
			queries.Add(1)
			if !queryReady.Load() {
				fmt.Fprintf(w, `{"metadata":{"id":%q,"appid":"owner","name":"fixture-stack","status":"RUNNING"}}`, r.Header.Get("id"))
				return
			}
			fmt.Fprintf(w, `{"metadata":{"id":%q,"appid":"owner","name":"fixture-stack","status":"SUCCESS"},"num":{"totalNum":6,"successNum":6},"success":{"fixture-elb":{"vip_address":"192.0.2.41"}}}`, r.Header.Get("id"))
		default:
			t.Error("unexpected upstream request")
		}
	}, CSBResourceTarget{StackName: "fixture-stack", Region: "fixture-region", ELB: &scope})
	f.s.parameterEnvironment, f.s.parameterApp = "test-environment", "owner"
	f.s.authorizeDeploymentDictionary = func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
		return actor == "trusted-account" && dictionaryAllowed.Load(), nil
	}
	f.s.authorizeParameterDefaults = func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
		return actor == "trusted-account" && globalAllowed.Load(), nil
	}
	canDeploy := f.s.authorizeCSBStack
	f.s.authorizeCSBStack = func(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
		if stable && denyAtHandoff.Swap(false) {
			globalAllowed.Store(false)
		}
		return canDeploy(ctx, tx, actor, action, stable)
	}
	if _, err := f.s.db.Exec(legacysystem.DictionarySchema + legacydelivery.Schema + legacydelivery.PreparationSchema + `
CREATE TABLE projects(id text PRIMARY KEY,local_deployment_parameters boolean NOT NULL);
INSERT INTO projects VALUES ('test-environment',true);
INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_ext_value1) VALUES
  ('elbName','fixture','IAC_PARAM(elbName)'), ('listenerPort','fixture','443');
INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,appid,parameter_type,version_tag,version_time,last_updated_time)
  VALUES ('fixture-name','elbName','fixture-elb','ALL','global','last',1,now());`); err != nil {
		t.Fatal(err)
	}
	point["description"] = "literal {Fn::unknown(A)}"
	point["stepName"] = "ELB"
	point["relatedEc2"] = "${hosts}"
	point["elbName"] = "${registeredName}"
	point["protocolPort"] = []document{{"listenerPort": "{Fn::envVal(listenerPort)}", "poolPort": "80,81", "monitorPort": "8080"}}
	request := func(name, nameValue, description string) (string, string) {
		t.Helper()
		point["description"] = description
		model := document{"amName": name, "amVersion": "1", "amType": "app", "share": "N",
			"steps": []document{point, {"stepType": "startStep", "stepName": "tail"}}}
		raw, err := json.Marshal(model)
		if err != nil {
			t.Fatal(err)
		}
		id := f.call("POST", Prefix+"/save", "owner", string(raw), "200").string("data")
		raw, err = json.Marshal(document{"amId": id, "jobName": name, "regions": "global", "timeOut": 180,
			"inputParams": []document{
				{"key": "registeredName", "type": "string", "value": nameValue},
				{"key": "hosts", "type": "hosts", "value": []document{{"hostName": "fixture-host", "ip": "192.0.2.15"}}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		job := f.call("POST", DeployPrefix+"/deployApp", "owner", string(raw), "200").string("jobId")
		return job, f.task(job, "tail")
	}
	tick := func() {
		t.Helper()
		if _, e := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'configCheckAfter' WHERE family=$1`, taskFamily); e != nil {
			t.Fatal(e)
		}
		if e := f.tick(); e != nil {
			t.Fatal(e)
		}
	}
	snapshot := func(job string) *CSBStackInput {
		t.Helper()
		tx, e := f.s.db.BeginTx(t.Context(), nil)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback()
		work, found, e := f.s.readRuntimeWork(t.Context(), tx, job, "owner")
		if !found || e != nil {
			t.Fatalf("private work unavailable: %v", e)
		}
		for _, step := range work.stackSteps {
			return step.ELBResolved
		}
		return nil
	}
	description := "literal {Fn::unknown(A)} {Fn::randomEcsPwd()}"
	first, firstTail := request("first", "{Fn::envVal(elbName)}", description)
	tick()
	second, secondTail := request("same stack", "{Fn::envVal(elbName)}", description)
	tick()
	firstInputs, secondInputs := snapshot(first), snapshot(second)
	if firstInputs == nil || secondInputs == nil || writes.Load() != 1 ||
		firstInputs.FunctionReads != (cloudELBFunctionReads{Expanded: true, Dictionary: true, Global: true}) {
		t.Fatal("waiting job did not retain its original private function snapshot")
	}
	firstValue, secondValue := firstInputs.Resource.string("description"), secondInputs.Resource.string("description")
	if firstValue == secondValue || !strings.HasPrefix(secondValue, "literal {Fn::unknown(A)} ") {
		t.Fatal("steps did not independently expand recognized functions and preserve literal unknown syntax")
	}
	ports, _ := cloudELBObjects(secondInputs.Resource["protocolPort"])
	if len(ports) != 1 || ports[0].string("listenerPort") != "443" || secondInputs.Resource.string("elbName") != "fixture-elb" {
		t.Fatal("private request did not apply ordinary, dictionary and global substitutions")
	}
	if _, e := f.s.db.Exec(`UPDATE legacy_deploy_parameter_version SET key_value='another-elb' WHERE id='fixture-name'`); e != nil {
		t.Fatal(e)
	}
	setSecond := func(status string) {
		f.call("POST", DeployPrefix+"/modifyJobStatus", "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":%q}`, second, status), "200")
	}
	setSecond("stop")
	queryReady.Store(true)
	for range 4 {
		tick()
		if f.state(first) == "success" {
			break
		}
	}
	if f.state(first) != "success" || writes.Load() != 1 {
		t.Fatal("first accepted deployment did not finish while the second was paused")
	}
	setSecond("running")
	denyAtHandoff.Store(true)
	tick()
	if writes.Load() != 1 || denyAtHandoff.Load() {
		t.Fatal("function read permission withdrawn at the transaction fence allowed a write")
	}
	for range 2 {
		tick()
	}
	if writes.Load() != 1 || f.state(secondTail) == "success" || snapshot(second).Resource.string("description") != secondValue {
		t.Fatal("revocation released the successor or regenerated the prepared value")
	}
	globalAllowed.Store(true)
	for range 6 {
		tick()
		if f.state(second) == "success" {
			break
		}
	}
	if writes.Load() != 2 || queries.Load() < 2 || f.state(firstTail) != "success" || f.state(secondTail) != "success" {
		t.Fatal("authorized retry did not reuse the original request and advance its successors")
	}
	for index, expected := range map[int32]string{1: firstValue, 2: secondValue} {
		wire, ok := seen.Load(index)
		if !ok {
			t.Fatal("missing remote request")
		}
		rows := objectField(wire.(document), "spec").objects("components")
		if len(rows) != 6 || rows[0].string("name") != "fixture-elb" ||
			objectField(objectField(rows[0], "properties"), "loadbalancer").string("description") != expected {
			t.Fatal("remote request payload differed from its private registered binding")
		}
	}
	for _, probe := range []struct{ name, value, desc string }{
		{"foreign resolved name", "{Fn::envVal(elbName)}", ""},
		{"target credential", "fixture-elb", "{Fn::getToken()}"},
		{"missing dictionary", "{Fn::envVal(notRegistered)}", ""},
	} {
		job, tail := request(probe.name, probe.value, probe.desc)
		tick()
		if f.state(job) != "fail" || f.state(tail) == "success" || snapshot(job) != nil || writes.Load() != 2 {
			t.Fatalf("%s produced an unbound cloud request or opened its successor", probe.name)
		}
	}
	var leaked bool
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE strpos(payload::text,$1)>0 OR strpos(payload::text,$2)>0)`, firstValue, secondValue).Scan(&leaked); err != nil || leaked {
		t.Fatal("resolved private function value appeared in a public document", err)
	}
}
