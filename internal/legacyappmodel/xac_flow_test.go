package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const xacFlowActor = "trusted-account"

type xacFlowFixture struct {
	*runtimeStepFixture
	spec        xacModelSpec
	status      atomic.Int32
	checks      atomic.Int32
	writes      atomic.Int32
	reads       atomic.Int32
	revoke      atomic.Bool
	missingID   atomic.Bool
	drop        atomic.Bool
	correlation atomic.Value
	proofs      sync.Map
}

func newXACFlowFixture(t *testing.T) *xacFlowFixture {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + CSBStackReceiptSchema + ELBCreateReceiptSchema); err != nil {
		t.Fatal(err)
	}
	f := &xacFlowFixture{runtimeStepFixture: &runtimeStepFixture{t: t}, spec: fixtureXACSpec()}
	f.allowed.Store(true)
	f.status.Store(1)
	f.correlation.Store("")
	upstream := httptest.NewTLSServer(http.HandlerFunc(f.upstream))
	t.Cleanup(upstream.Close)
	reg, err := NewXACProvider("fixture-env", fixtureXACConfig(upstream.URL+"/runtime"), upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	provider := (*Provider)(nil).WithXACProvider(reg)
	permit := func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
		return actor == xacFlowActor && (action == DeployPrefix+"/deployApp" || action == ReconcileXACReceiptPath) && f.allowed.Load(), nil
	}
	key := strings.Repeat("81", 32)
	f.s = service{db: db, provider: provider, credentialKey: key, authorizeCSBStack: permit, parameterEnvironment: "fixture-env", parameterApp: f.spec.App}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider,
		StorageSources{CredentialKey: key, AuthorizeCSBStack: permit, ParameterEnvironment: "fixture-env", ParameterApp: f.spec.App})
	f.call = appDeployFixture(t, mux)
	return f
}

func (f *xacFlowFixture) upstream(w http.ResponseWriter, r *http.Request) {
	verifyXACFixtureHeaders(f.t, r)
	switch r.Header.Get("appKey") {
	case "fixture-validate":
		verifyXACFixtureBody(f.t, r, f.spec, "template")
		f.checks.Add(1)
		if f.revoke.Load() {
			f.allowed.Store(false)
		}
		fmt.Fprint(w, `{"data":{"attributes":{"is_legal":true}}}`)
	case "fixture-create":
		verifyXACFixtureBody(f.t, r, f.spec, "stack")
		id := fmt.Sprintf("accepted-%d", f.writes.Add(1))
		attempt := r.Header.Get(xacRequestIDHeader)
		if !validXACAttempt(attempt) {
			f.t.Error("worker did not send its retained request attempt")
		}
		f.correlation.Store(attempt)
		f.proofs.Store(id, attempt)
		if f.drop.Load() {
			writeXACFixtureReply(f.t, w, "disconnect")
			return
		}
		if f.missingID.Load() {
			fmt.Fprint(w, `{"data":{"attributes":{}}}`)
			return
		}
		fmt.Fprintf(w, `{"data":{"attributes":{"job_id":%q}}}`, id)
	case "fixture-query":
		f.reads.Add(1)
		id := r.Header.Get("jobId")
		if id != "accepted-1" && id != "accepted-2" || r.Header.Get(xacRequestIDHeader) != "" {
			f.t.Errorf("provider used an invalid or public job ID in a query: %q", id)
		}
		msg := `{"@message":"still running"}`
		if f.status.Load() == 3 {
			msg = `{"type":"outputs","outputs":{"result":{"value":{"number":9007199254740993}},"undeclared":{"value":"never-publish"}}}`
		} else if f.status.Load() == 4 {
			msg = `{"@message":"provider failed"}`
		}
		proof, _ := f.proofs.Load(id)
		fmt.Fprintf(w, `{"data":{"data":{"attributes":{"job_id":%q,"stack_name":%q,"request_id":%q,"status":%d,"msg":%q}}}}`, id, f.spec.Stack, proof, f.status.Load(), msg)
	default:
		f.t.Error("unrecognized XAC operation")
	}
}

func (f *xacFlowFixture) requests(name string, seconds int) (string, string, string) {
	f.t.Helper()
	step := document{"stepType": "xacDeploy", "stepName": "deploy XAC", "appid": f.spec.App,
		"env": f.spec.Environment, "stackName": f.spec.Stack, "templateBody": f.spec.Template,
		"inputs": f.spec.Inputs, "outPuts": f.spec.Outputs, "timeOut": seconds}
	encode := func(object document) string {
		raw, err := json.Marshal(object)
		if err != nil {
			f.t.Fatal(err)
		}
		return string(raw)
	}
	id := f.call(http.MethodPost, Prefix+"/save", f.spec.App, encode(document{
		"amName": name, "amVersion": "1", "share": "N", "amType": "app",
		"steps": []document{step, {"stepType": "startStep", "stepName": "tail"}},
	}), "200").string("data")
	job := f.call(http.MethodPost, DeployPrefix+"/deployApp", f.spec.App, encode(document{
		"amId": id, "jobName": name, "regions": "global", "timeOut": 600,
		"inputParams": []document{
			{"key": "result", "type": "string", "value": "old-by-key"},
			{"key": "old-alias", "name": "result", "type": "string", "value": "old-by-name"},
		},
	}), "200").string("jobId")
	return job, f.task(job, "deploy XAC"), f.task(job, "tail")
}

func (f *xacFlowFixture) resetPoll() {
	f.t.Helper()
	if _, err := f.s.db.ExecContext(f.t.Context(), `UPDATE liveops_deployment_doc
SET payload=payload-'controlCheckedAt'-'configCheckAfter'
WHERE payload ? 'controlCheckedAt' OR payload ? 'configCheckAfter'`); err != nil {
		f.t.Fatal(err)
	}
}

func (f *xacFlowFixture) tickUntil(done func() bool) {
	f.t.Helper()
	for range 8 {
		f.resetPoll()
		err := f.s.reconcileLocalControls(f.t.Context(), f.spec.App, func(_ context.Context, actor string) (bool, error) {
			return actor == xacFlowActor && f.allowed.Load(), nil
		})
		if err != nil {
			f.t.Fatal(err)
		}
		if done() {
			return
		}
	}
	f.t.Fatal("XAC worker did not reach the expected persistent state")
}

func (f *xacFlowFixture) work(job string) runtimeWork {
	f.t.Helper()
	tx, err := f.s.db.BeginTx(f.t.Context(), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	work, found, err := f.s.readRuntimeWork(f.t.Context(), tx, job, f.spec.App)
	if err != nil || !found {
		f.t.Fatalf("original private XAC work not found: %v", err)
	}
	return work
}

func (f *xacFlowFixture) setStatus(job, status, code string) {
	f.t.Helper()
	f.call(http.MethodPost, DeployPrefix+"/modifyJobStatus", f.spec.App, fmt.Sprintf(`{"jobId":%q,"newStatus":%q}`, job, status), code)
}

func (f *xacFlowFixture) checkNoOutput(job, tail string) {
	f.t.Helper()
	work := f.work(job)
	state := f.state(tail)
	if len(work.xacOutputs) != 0 || work.inputs["result"].string("value") != "old-by-key" || work.inputs["undeclared"] != nil ||
		state == "running" || state == "success" {
		f.t.Fatalf("XAC output reached downstream without a current authorized receipt: %+v, tail=%s", work.xacOutputs, state)
	}
}

func (f *xacFlowFixture) checkPrivateOutput(job string) {
	f.t.Helper()
	work := f.work(job)
	value, err := json.Marshal(work.inputs["result"]["value"])
	if err != nil || string(value) != `{"number":9007199254740993}` || len(work.xacOutputs) != 1 || work.inputs["undeclared"] != nil ||
		work.inputs["old-alias"] != nil || work.inputs["result"].string("type") != "string" {
		f.t.Fatalf("wrong verified inputs: %s %v %+v", value, err, work.inputs)
	}
	var leaked bool
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE strpos(payload::text,'9007199254740993')>0 OR strpos(payload::text,'never-publish')>0)`).Scan(&leaked); err != nil || leaked {
		f.t.Fatal("private output reached a public model document", err)
	}
}

func TestXACFlowPauseAndPublicSuccessPostgres(t *testing.T) {
	for _, edit := range []string{"success", "disable"} {
		t.Run(edit, func(t *testing.T) {
			f := newXACFlowFixture(t)
			job, task, tail := f.requests("pause-and-wait", 100)
			f.tickUntil(func() bool { return f.writes.Load() == 1 })
			attempt := f.work(job).pendingAttempt.String
			if attempt != f.correlation.Load() || !validXACAttempt(attempt) {
				t.Fatalf("submitted correlation not bound to the private attempt: %q", attempt)
			}
			if edit == "success" {
				_, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload||'{"status":"success"}' WHERE id=$1`, task)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				_, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{execBody}',
to_jsonb((((payload->>'execBody')::jsonb||'{"disable":true,"thirdJobId":"foreign-id"}')::text))) WHERE id=$1`, task)
				if err != nil {
					t.Fatal(err)
				}
			}
			f.tickUntil(func() bool { return f.reads.Load() > 0 })
			f.checkNoOutput(job, tail)
			if f.work(job).pendingAttempt.String != attempt || f.state(job) != "running" {
				t.Fatal("public mutation replaced the original pending attempt")
			}
			f.setStatus(job, "stop", "200")
			f.status.Store(3)
			f.tickUntil(func() bool { return f.work(job).stackSteps[task].Result == "success" })
			if len(f.work(job).stackSteps[task].DeferredOutputs) != 1 || f.state(job) != "stop" {
				t.Fatal("receipt was not retained privately while the job was paused")
			}
			f.checkNoOutput(job, tail)
			readCount := f.reads.Load()
			f.setStatus(job, "running", "200")
			f.tickUntil(func() bool { return f.state(job) == "success" })
			f.checkPrivateOutput(job)
			if f.state(tail) != "success" || f.writes.Load() != 1 || f.reads.Load() != readCount {
				t.Fatal("resuming verified output sent or fetched the initial deployment again")
			}
		})
	}
}

func TestXACFlowRevokesBetweenValidationAndSubmissionPostgres(t *testing.T) {
	f := newXACFlowFixture(t)
	job, task, tail := f.requests("withdrawn", 100)
	f.revoke.Store(true)
	f.tickUntil(func() bool { return f.checks.Load() == 2 })
	f.tickUntil(func() bool { return f.state(job) == "fail" })
	if f.writes.Load() != 0 || f.reads.Load() != 0 || f.work(job).pendingTask.Valid || f.work(job).stackSteps[task].Result != "fail" {
		t.Fatal("the original grant was not rechecked just before submission")
	}
	f.checkNoOutput(job, tail)
	f.allowed.Store(true)
	f.setStatus(job, "running", "201")
}

func TestXACFlowFailureAndUnconfirmedDeadlinePostgres(t *testing.T) {
	t.Run("provider failure", func(t *testing.T) {
		f := newXACFlowFixture(t)
		job, _, tail := f.requests("failed", 100)
		f.status.Store(4)
		f.tickUntil(func() bool { return f.state(job) == "fail" })
		if f.writes.Load() != 1 || f.reads.Load() != 1 {
			t.Fatal("provider failure did not complete the same accepted request")
		}
		f.checkNoOutput(job, tail)
	})
	for _, scenario := range []string{"lost response", "no provider ID"} {
		t.Run(scenario, func(t *testing.T) {
			f := newXACFlowFixture(t)
			f.drop.Store(scenario == "lost response")
			f.missingID.Store(scenario == "no provider ID")
			job, task, tail := f.requests("unconfirmed", 100)
			f.tickUntil(func() bool { return f.writes.Load() == 1 })
			old := f.work(job)
			if old.pendingAttempt.String != f.correlation.Load() || !old.pendingTask.Valid {
				t.Fatal("uncertain submission lost its durable attempt")
			}
			second, _, next := f.requests("same stack again", 100)
			f.tickUntil(func() bool { return true })
			f.tickUntil(func() bool { return true })
			if f.writes.Load() != 1 || f.reads.Load() != 0 || f.state(next) != "create" ||
				f.work(job).pendingAttempt != old.pendingAttempt || f.work(second).pendingAttempt.Valid {
				t.Fatal("the same stack retried an unresolved remote write")
			}
			deadline, err := time.Parse(time.RFC3339Nano, old.stackSteps[task].Deadline)
			if err != nil {
				t.Fatal(err)
			}
			f.resetPoll()
			if err := f.s.advanceLocalControl(t.Context(), f.spec.App, job, xacFlowActor, true, deadline.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			work := f.work(job)
			want := "timeout"
			if f.missingID.Load() {
				want = "fail"
			}
			if f.writes.Load() != 1 || f.reads.Load() != 0 || work.stackSteps[task].Result != want ||
				work.pendingAttempt != old.pendingAttempt {
				t.Fatalf("unconfirmed write lost its bound attempt or original terminal result: %q, want %q",
					work.stackSteps[task].Result, want)
			}
			f.checkNoOutput(job, tail)
		})
	}
}
