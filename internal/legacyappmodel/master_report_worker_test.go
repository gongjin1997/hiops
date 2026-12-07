package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testMasterIP = "192.0.2.17"
const testMasterEnterprise = "12345678901234567890123456789012"
const testMasterScript = "registered inert fixture metadata"

func TestDeploymentMasterTemplateFields(t *testing.T) {
	step := document{"stepType": "reportMaster", "masterIp": "${master}", "e4xIp": "${hosts[0][ip]}", "enterprise": testMasterEnterprise, "script": "metadata ${profile}", "stepName": "register"}
	if err := validateStep(step); err != nil {
		t.Fatal(err)
	}
	params, _ := deriveParameters([]document{step})
	found := false
	for _, param := range params {
		found = found || param.string("name") == "profile"
	}
	if !found {
		t.Fatal("script parameter was absent from the saved template declarations")
	}
	invalid := map[string]string{"e4xIp": "256.2.4.1", "enterprise": "short", "script": strings.Repeat("🙂", 2501)}
	for field, value := range invalid {
		original := step[field]
		step[field] = value
		if validateStep(step) == nil {
			t.Error("template accepted invalid", field)
		}
		step[field] = original
	}
	step["script"] = "metadata {Fn::envVal(fixture)}"
	if _, err := deploymentMasterSpec(step); err == nil {
		t.Fatal("deployment accepted an unresolved function in the registered script")
	}
}

func newMasterStepFixture(t *testing.T, gateway http.HandlerFunc) *runtimeStepFixture {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema); err != nil {
		t.Fatal(err)
	}
	remote := httptest.NewTLSServer(gateway)
	t.Cleanup(remote.Close)
	reg, err := NewMasterReportProvider("isolated", MasterReportProviderConfig{
		Endpoint: remote.URL, LocalApp: "owner", SaveKey: "save", QueryKey: "query",
		Targets: []MasterReportInput{{MasterIP: testMasterIP, E4XIP: testMasterIP, Enterprise: testMasterEnterprise, Script: testMasterScript}},
	}, remote.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	f := &runtimeStepFixture{t: t}
	f.allowed.Store(true)
	permit := func(_ context.Context, _ *sql.Tx, actor, action string) (bool, error) {
		return actor == "trusted-account" && action == DeployPrefix+"/deployApp" && f.allowed.Load(), nil
	}
	p := (*Provider)(nil).WithMasterReportProvider(reg)
	key := strings.Repeat("62", 32)
	f.s = service{db: db, provider: p, credentialKey: key, authorizeMasterReport: permit}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, p, StorageSources{
		CredentialKey: key, AuthorizeMasterReport: permit,
		AuthorizeRuntimeWrite: func(context.Context, *sql.Tx, string, string) (bool, error) { return false, nil },
	})
	f.call = appDeployFixture(t, mux)
	return f
}

func (f *runtimeStepFixture) masterJob(name, master, script, expected string) string {
	f.t.Helper()
	template := fmt.Sprintf(`{"amName":%q,"amVersion":"1","share":"N","amType":"app","steps":[{"stepType":"reportMaster","stepName":"register","masterIp":%q,"e4xIp":%q,"enterprise":%q,"script":%q},{"stepType":"startStep","stepName":"tail"}]}`, name, master, testMasterIP, testMasterEnterprise, script)
	id := f.call("POST", Prefix+"/save", "owner", template, "200").string("data")
	return f.call("POST", DeployPrefix+"/deployApp", "owner", fmt.Sprintf(`{"jobName":%q,"regions":"global","timeOut":"180","amId":%q,"inputParams":[{"key":"host","type":"string","value":%q}]}`, name, id, testMasterIP), expected).string("jobId")
}

// Advance only the status polling clock. Leave an active pre-send lease intact.
func (f *runtimeStepFixture) pollMaster(task string) {
	f.t.Helper()
	_, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'configCheckAfter'
 WHERE family=$1 AND id=$2 AND payload->>'configPhase' IN ('reported','unconfirmed')`, taskFamily, task)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.tick(); err != nil {
		f.t.Fatal(err)
	}
}

func TestDeploymentMasterWaitsForHealthyReceiptAndResumes(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var saves, queries atomic.Int32
	var healthy atomic.Bool
	f := newMasterStepFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("appKey") == "save" {
			if saves.Add(1) != 1 {
				t.Error("repeated save")
			} else {
				close(started)
			}
			var data MasterReportInput
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.MasterIP != testMasterIP {
				t.Error("upstream received an unresolved target")
			}
			select {
			case <-release:
			case <-time.After(10 * time.Second):
				t.Error("stop blocked on upstream I/O")
			}
			fmt.Fprint(w, `{"code":"200"}`)
			return
		}
		queries.Add(1)
		status := "starting"
		if healthy.Load() {
			status = " o k "
		}
		fmt.Fprintf(w, `{"masterIp":%q,"runningStatus":%q}`, testMasterIP, status)
	})
	f.masterJob("wrong-script", testMasterIP, "unregistered fixture", "201")
	f.allowed.Store(false)
	f.masterJob("not-authorized", testMasterIP, testMasterScript, "201")
	f.allowed.Store(true)
	job := f.masterJob("scoped-master", "${host}", testMasterScript, "200")
	task, tail := f.task(job, "register"), f.task(job, "tail")
	// A legacy projection can have a misleading display cursor. Only the
	// private receipt from the actual provider may release the successor.
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload||'{"configPhase":"verified","configNext":1}'::jsonb WHERE id=$1`, task); err != nil {
		t.Fatal(err)
	}
	f.allowed.Store(false)
	f.pollMaster(task)
	if saves.Load() != 0 || f.state(tail) != "create" {
		t.Fatal("revoked admission released a step")
	}
	f.allowed.Store(true)
	done := make(chan error, 1)
	go func() { done <- f.tick() }()
	select {
	case <-started:
	case <-time.After(6 * time.Second):
		t.Fatal("master save did not start")
	}
	path := DeployPrefix + "/modifyJobStatus"
	f.call("POST", path, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"stop"}`, job), "200")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.pollMaster(task)
	if f.state(job) != "stop" || f.state(tail) != "stop" || queries.Load() != 1 {
		t.Fatal("stopped graph failed to observe the saved but unhealthy Master")
	}
	var stage string
	if err := f.s.db.QueryRow(`SELECT (payload->>'execBody')::jsonb->>'bussinessType' FROM liveops_deployment_doc WHERE id=$1`, task).Scan(&stage); err != nil || stage != "master_reported" {
		t.Fatal("missing intermediate save receipt", stage, err)
	}
	healthy.Store(true)
	f.pollMaster(task)
	var pending, leaked bool
	if err := f.s.db.QueryRow(`SELECT pending_task IS NOT NULL FROM liveops_appmodel_runtime_work WHERE job_id=$1`, job).Scan(&pending); err != nil || pending {
		t.Fatal("confirmed stopped job retained an in-flight request", err)
	}
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family IN ($1,$2,$3) AND strpos(payload::text,$4)>0)`, modelJobFamily, taskFamily, taskLogFamily, testMasterScript).Scan(&leaked); err != nil || leaked {
		t.Fatal("public task contained registered script", err)
	}
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'configPhase'-'configNext' WHERE id=$1`, task); err != nil {
		t.Fatal(err)
	}
	f.allowed.Store(false)
	f.call("POST", path, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, job), "201")
	f.allowed.Store(true)
	f.call("POST", path, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, job), "200")
	f.pollMaster(task)
	if f.state(job) != "success" || f.state(tail) != "success" || saves.Load() != 1 || queries.Load() != 2 {
		t.Fatalf("wrong resumed state %s/%s, saves=%d queries=%d", f.state(job), f.state(tail), saves.Load(), queries.Load())
	}
}

func TestDeploymentMasterAmbiguousSaveRequiresMatchingRegistration(t *testing.T) {
	var saves, queries atomic.Int32
	var complete atomic.Bool
	f := newMasterStepFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("appKey") {
		case "save":
			saves.Add(1)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		case "query":
			queries.Add(1)
			row := document{"masterIp": testMasterIP, "runningStatus": "ok"}
			if complete.Load() {
				row["enterprise"], row["masterApi"], row["minionScript"] = testMasterEnterprise, "http://"+testMasterIP+":8000", testMasterScript
				row["sendFileUrl"] = "http://" + testMasterIP + ":10064/liveops/opsFile/api/fileManager/upLoadFile"
			}
			json.NewEncoder(w).Encode(row)
		}
	})
	job := f.masterJob("ambiguous-master", testMasterIP, testMasterScript, "200")
	task, tail := f.task(job, "register"), f.task(job, "tail")
	for range 3 {
		f.pollMaster(task)
	}
	if f.state(task) != "running" || f.state(tail) != "create" || saves.Load() != 1 || queries.Load() != 2 {
		t.Fatal("a weak read accepted or replayed an ambiguous save")
	}
	complete.Store(true)
	f.pollMaster(task)
	f.pollMaster(task)
	if f.state(job) != "success" || f.state(tail) != "success" || saves.Load() != 1 || queries.Load() != 3 {
		t.Fatal("strong readback failed to release the downstream step", f.state(job), saves.Load(), queries.Load())
	}
}
