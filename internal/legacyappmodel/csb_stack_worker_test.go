package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testStackBody = `{"metadata":{"name":"release-test"},"spec":{"replicas":1}}`
const testStackBodyWithSlot = `{"metadata":{"name":"release-test"},"spec":{"replicas":$${slot}}}`
const testStackActorBody = `{"metadata":{"name":"release-test"},"actor":"[userid]","app":"[appid]"}`
const testStackActorRendered = `{"metadata":{"name":"release-test"},"actor":"trusted-account","app":"owner"}`

func newStackFixture(t *testing.T, handler http.HandlerFunc, resources ...CSBResourceTarget) *runtimeStepFixture {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + CSBStackReceiptSchema); err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	remote := httptest.NewTLSServer(handler)
	t.Cleanup(remote.Close)
	reg, err := NewCSBStackProvider("test-environment", CSBStackProviderConfig{
		Endpoint: remote.URL, LocalApp: "owner", CreateKey: "create", QueryKey: "query", ResourceTargets: resources,
		Targets: []CSBStackTarget{
			{StackName: "release-test", BodyFormat: "json", TemplateSHA256: csbStackHash(testStackActorBody), RenderedSHA256: []string{csbStackHash(testStackActorRendered)}},
			{StackName: "release-test", BodyFormat: "json", TemplateSHA256: csbStackHash(testStackBody),
				Outputs: []CSBStackOutput{{Key: "answer", Value: "service.address"}, {Key: "absent", Value: "service.missing"}}},
			{StackName: "release-test", BodyFormat: "json", TemplateSHA256: csbStackHash(testStackBodyWithSlot), RenderedSHA256: []string{csbStackHash(testStackBody)}},
		},
	}, remote.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	f := &runtimeStepFixture{t: t}
	f.allowed.Store(true)
	check := func(_ context.Context, _ *sql.Tx, actor, action string, stable bool) (bool, error) {
		return actor == "trusted-account" && action == DeployPrefix+"/deployApp" && f.allowed.Load(), nil
	}
	key := strings.Repeat("52", 32)
	p := (*Provider)(nil).WithCSBStackProvider(reg)
	f.s = service{db: db, provider: p, credentialKey: key, authorizeCSBStack: check}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, p, StorageSources{CredentialKey: key, AuthorizeCSBStack: check})
	f.call = appDeployFixture(t, mux)
	return f
}

func TestCSBStackAdmittedActorAndTaskLabel(t *testing.T) {
	var creates atomic.Int32
	f := newStackFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("appKey") == "create" {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != testStackActorRendered || r.Header.Get("userid") != "trusted-account" || r.Header.Get("appid") != "owner" {
				t.Error("submission lost the admitted identity", err)
			}
			creates.Add(1)
			fmt.Fprint(w, `{"data":{"id":"actor-receipt"}}`)
			return
		}
		fmt.Fprint(w, `{"metadata":{"id":"actor-receipt","name":"release-test","appid":"owner","status":"SUCCESS"}}`)
	})
	model := fmt.Sprintf(`{"amName":"actor context","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"deployByCsb","stepName":"[userid]","appid":"[appid]","bodyFormat":"json","deployBody":%q}]}`, testStackActorBody)
	id := f.call("POST", Prefix+"/save", "owner", model, "200").string("data")
	job := f.call("POST", DeployPrefix+"/deployApp", "owner", fmt.Sprintf(`{"amId":%q,"jobName":"actor context","timeOut":"121","regions":"global","inputParams":[]}`, id), "200").string("jobId")
	task := f.task(job, "[userid]")
	var label string
	if err := f.s.db.QueryRow(`SELECT (payload->>'execBody')::jsonb->>'stepName' FROM liveops_deployment_doc WHERE id=$1`, task).Scan(&label); err != nil || label != "trusted-account" {
		t.Fatal("admitted task lost its original label or resolved execution context", err)
	}
	for range 4 {
		f.pollStack()
	}
	if creates.Load() != 1 || f.state(job) != "success" {
		t.Fatal("original stack entry did not finish with the admitted actor")
	}
}

func (f *runtimeStepFixture) stackJob(name string) string {
	f.t.Helper()
	template := fmt.Sprintf(`{"amName":%q,"amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"deployByCsb","stepName":"deploy","bodyFormat":"json","deployBody":%q,"outPuts":[{"key":"answer","value":"service.address"},{"key":"absent","value":"service.missing"}]},{"stepType":"startStep","stepName":"tail"}]}`, name, testStackBody)
	id := f.call("POST", Prefix+"/save", "owner", template, "200").string("data")
	return f.call("POST", DeployPrefix+"/deployApp", "owner", fmt.Sprintf(`{"amId":%q,"jobName":%q,"timeOut":"180","regions":"global","inputParams":[{"key":"absent","type":"string","value":"old"}]}`, id, name), "200").string("jobId")
}

func (f *runtimeStepFixture) pollStack() {
	f.t.Helper()
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'configCheckAfter'
 WHERE family=$1 AND payload->>'taskType'='deployByCsb' AND payload->>'configPhase'<>'preparing'`, taskFamily); err != nil {
		f.t.Fatal(err)
	}
	if err := f.tick(); err != nil {
		f.t.Fatal(err)
	}
}

func TestCSBStackStoppedJobRetainsOwnedOutputs(t *testing.T) {
	var creates, queries atomic.Int32
	f := newStackFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("appKey") {
		case "create":
			creates.Add(1)
			fmt.Fprint(w, `{"data":{"id":"accepted-id"}}`)
		case "query":
			queries.Add(1)
			if r.Header.Get("id") != "accepted-id" {
				t.Error("query used a projected or foreign id")
			}
			fmt.Fprint(w, `{"metadata":{"id":"accepted-id","name":"release-test","appid":"owner","status":"SUCCESS"},
 "success":{"service":{"address":"old-value","missing":"shadowed-resource"}},"imported":{"service":{"address":{"port":9223372036854775807}}}}`)
		}
	})
	job := f.stackJob("confirmed-on-stop")
	task, tail := f.task(job, "deploy"), f.task(job, "tail")
	f.allowed.Store(false)
	f.pollStack()
	if creates.Load() != 0 {
		t.Fatal("lost original grant dispatched a stack")
	}
	f.allowed.Store(true)
	f.pollStack()
	f.call("POST", DeployPrefix+"/modifyJobStatus", "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"stop"}`, job), "200")
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{execBody}',to_jsonb((((payload->>'execBody')::jsonb||'{"thirdJobId":"foreign-id"}')::text))) WHERE id=$1`, task); err != nil {
		t.Fatal(err)
	}
	f.pollStack()
	if creates.Load() != 1 || queries.Load() != 1 || f.state(job) != "stop" || f.state(tail) != "stop" {
		t.Fatal("stopped job progressed or repeated a write")
	}
	tx, err := f.s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	work, found, err := f.s.readRuntimeWork(t.Context(), tx, job, "owner")
	tx.Rollback()
	if err != nil || !found || work.pendingTask.Valid || work.stackSteps[task].Result != "success" {
		t.Fatal("missing durable terminal receipt", err)
	}
	got, err := json.Marshal(work.inputs["answer"]["value"])
	if err != nil || string(got) != `{"port":9223372036854775807}` {
		t.Fatalf("wrong typed output %s %v", got, err)
	}
	if value, present := work.inputs["absent"]["value"]; !present || value != nil {
		t.Fatal("old input survived missing output")
	}
	var leaked bool
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family IN ($1,$2,$3) AND
 (strpos(payload::text,'9223372036854775807')>0 OR strpos(payload::text,'shadowed-resource')>0))`, modelJobFamily, taskFamily, taskLogFamily).Scan(&leaked); err != nil || leaked {
		t.Fatal("private output appeared in public job or log", err)
	}
	f.allowed.Store(false)
	f.call("POST", DeployPrefix+"/modifyJobStatus", "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, job), "201")
	f.allowed.Store(true)
	f.call("POST", DeployPrefix+"/modifyJobStatus", "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, job), "200")
	f.pollStack()
	if creates.Load() != 1 || queries.Load() != 1 || f.state(job) != "success" || f.state(tail) != "success" {
		t.Fatal("resume failed to consume the existing confirmation")
	}
}

func TestCSBStackTimeoutRetainsReservationUntilRemoteEnd(t *testing.T) {
	var creates, queries atomic.Int32
	f := newStackFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("appKey") == "create" {
			n := creates.Add(1)
			fmt.Fprintf(w, `{"data":{"id":"id-%d"}}`, n)
			return
		}
		queries.Add(1)
		fmt.Fprintf(w, `{"metadata":{"id":%q,"appid":"owner","name":"release-test","status":"SUCCESS"}}`, r.Header.Get("id"))
	})
	first := f.stackJob("old-job")
	f.pollStack()
	second := f.stackJob("waiter")
	var timeout string
	if err := f.s.db.QueryRow("SELECT payload->>'timeOut' FROM liveops_deployment_doc WHERE id=$1", f.task(first, "deploy")).Scan(&timeout); err != nil || timeout != "180" {
		t.Fatal("the step did not inherit its accepted deadline", timeout, err)
	}
	// Reproduce a v82-style missing task timeout. It must use the saved job's
	// 180 seconds, even though the installation default is 6,000 seconds.
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=(payload-'timeOut')||jsonb_build_object('startDate',$2::text) WHERE id=$1`, f.task(first, "deploy"), time.Now().Add(-200*time.Second).Format(timeFormat)); err != nil {
		t.Fatal(err)
	}
	f.pollStack()
	if f.state(first) != "fail" || f.state(f.task(first, "deploy")) != "timeout" || creates.Load() != 1 || queries.Load() != 0 || f.state(f.task(second, "tail")) != "create" {
		t.Fatal("local timeout released the upstream reservation", f.state(first), creates.Load(), queries.Load())
	}
	for range 5 {
		f.pollStack()
	}
	if creates.Load() != 2 || queries.Load() != 2 || f.state(second) != "success" || f.state(first) != "fail" || f.state(f.task(first, "tail")) != "create" {
		t.Fatal("late terminal confirmation revived the failed graph or blocked the other job", creates.Load(), queries.Load(), f.state(first), f.state(second))
	}
}

func TestCSBStackV82SavedBodySlotsAreCompatible(t *testing.T) {
	f := newStackFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("reading declarations performed upstream I/O") })
	// This is the public v82 shape before the Go template builder understood
	// the difference between a body slot and a job-level reference.
	const id = "v82-stack-template"
	body := testStackBodyWithSlot
	model := map[string]any{"amId": id, "amType": "app", "amVersion": "1", "share": "N", "appId": "owner", "amName": "existing",
		"steps":      []map[string]any{{"stepName": "deploy", "stepType": "deployByCsb", "bodyFormat": "json", "deployBody": body, "inputs": []map[string]string{{"key": "slot", "value": "${actual}"}}}},
		"stepParams": []map[string]string{{"name": "slot", "type": "string", "desc": "[deploy]步骤使用参数."}, {"name": "actual", "type": "string", "desc": "[deploy]步骤使用参数."}, {"name": "manual", "type": "string", "value": "keep", "desc": "authored default"}}}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", modelFamily, id, string(raw)); err != nil {
		t.Fatal(err)
	}
	tx, err := f.s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err := findDocument(t.Context(), tx, modelFamily, id, "amId", "owner", false)
	tx.Rollback()
	params := record.objects("stepParams")
	if err != nil || len(params) != 2 || params[0].string("name") != "actual" || params[1].string("value") != "keep" {
		t.Fatal(params, err)
	}
	job := f.call("POST", DeployPrefix+"/deployApp", "owner", `{"amId":"v82-stack-template","jobName":"v82 saved template","timeOut":"180","regions":"global","inputParams":[{"key":"actual","type":"string","value":"1"}]}`, "200").string("jobId")
	if f.state(job) != "create" || f.state(f.task(job, "deploy")) != "create" {
		t.Fatal("existing template did not admit an owned pending deployment")
	}
}
