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

type runtimeStepFixture struct {
	t       *testing.T
	s       service
	call    func(string, string, string, string, string) document
	allowed atomic.Bool
}

func newRuntimeStepFixture(t *testing.T, upstream http.Handler) *runtimeStepFixture {
	t.Helper()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema); err != nil {
		t.Fatal(err)
	}
	remote := httptest.NewTLSServer(upstream)
	t.Cleanup(remote.Close)
	provider, err := NewRuntimeGlobalParameterProvider("isolated", RuntimeGlobalParameterConfig{
		Endpoint: remote.URL + "/runtime", Method: "POST", QueryMethod: "GET", LocalApp: "owner",
		TargetApp: "external-owner", ProviderApp: "site-owner", SetKey: "write-fixture", QueryKey: "read-fixture",
	}, remote.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	f := &runtimeStepFixture{t: t}
	f.allowed.Store(true)
	permit := func(_ context.Context, _ *sql.Tx, actor, action string) (bool, error) {
		return actor == "trusted-account" && f.allowed.Load() && (action == DeployPrefix+"/deployApp" || action == GroupPrefix+"/deploy"), nil
	}
	var p *Provider
	p = p.WithRuntimeGlobalParameterProvider(provider)
	key := strings.Repeat("61", 32)
	f.s = service{db: db, provider: p, credentialKey: key, authorizeRuntimeWrite: permit}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, p, StorageSources{CredentialKey: key, AuthorizeRuntimeWrite: permit})
	f.call = appDeployFixture(t, mux)
	return f
}

func (f *runtimeStepFixture) submit(name string, configs string) string {
	f.t.Helper()
	template := fmt.Sprintf(`{"amName":%q,"amVersion":"1","share":"N","amType":"app","steps":[{"stepType":"syncIacConfigs","stepName":"write","configs":%s},{"stepType":"startStep","stepName":"tail"}]}`, name, configs)
	id := f.call("POST", Prefix+"/save", "owner", template, "200").string("data")
	return f.call("POST", DeployPrefix+"/deployApp", "owner", fmt.Sprintf(`{"jobName":%q,"regions":"global","timeOut":"180","amId":%q,"inputParams":[{"key":"flag","type":"string","value":"private-input-for-runtime"}]}`, name, id), "200").string("jobId")
}

func (f *runtimeStepFixture) tick() error {
	ctx := f.t.Context()
	if _, err := f.s.db.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt' WHERE payload ? 'controlCheckedAt'`); err != nil {
		return err
	}
	return f.s.reconcileLocalControls(ctx, "owner", func(context.Context, string) (bool, error) { return true, nil })
}
func (f *runtimeStepFixture) state(id string) string {
	f.t.Helper()
	var v string
	if err := f.s.db.QueryRow("SELECT payload->>'status' FROM liveops_deployment_doc WHERE id=$1", id).Scan(&v); err != nil {
		f.t.Fatal(err)
	}
	return v
}
func (f *runtimeStepFixture) task(job, name string) string {
	f.t.Helper()
	var id string
	if err := f.s.db.QueryRow("SELECT id FROM liveops_deployment_doc WHERE family=$1 AND payload->>'jobId'=$2 AND payload->>'taskName'=$3", taskFamily, job, name).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func TestRuntimeConfigWritesSurviveStopAndResume(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var keys []string
	f := newRuntimeStepFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input document
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&input) != nil || input.string("value") != "private-input-for-runtime" {
			t.Error("invalid Runtime write")
			w.WriteHeader(400)
			return
		}
		key := input.string("key")
		mu.Lock()
		keys = append(keys, key)
		mu.Unlock()
		if key == "first" {
			select {
			case <-started:
				t.Error("first write was replayed")
			default:
				close(started)
			}
			select {
			case <-release:
			case <-time.After(10 * time.Second):
				t.Error("local stop blocked behind a network call")
			}
		}
		_, _ = w.Write([]byte(`{"data":"success"}`))
	}))
	job := f.submit("stop-resume", `[{"key":"first","inputParam":"flag"},{"key":"second","inputParam":"flag"}]`)
	task, tail := f.task(job, "write"), f.task(job, "tail")
	f.allowed.Store(false)
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
		t.Fatal("revoked action dispatched")
	default:
	}
	f.allowed.Store(true)
	done := make(chan error, 1)
	go func() { done <- f.tick() }()
	select {
	case <-started:
	case <-time.After(6 * time.Second):
		t.Fatal("worker did not start the write")
	}
	var attempt, binding string
	if err := f.s.db.QueryRow("SELECT pending_attempt,binding FROM liveops_appmodel_runtime_work WHERE job_id=$1 AND pending_task=$2 AND pending_item=0", job, task).Scan(&attempt, &binding); err != nil {
		t.Fatal(err)
	}
	var leaked bool
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family IN ($1,$2,$3) AND strpos(payload::text,'private-input-for-runtime')>0)
 OR EXISTS(SELECT 1 FROM liveops_appmodel_runtime_work WHERE position(convert_to('private-input-for-runtime','UTF8') in pending_request)>0)`, modelJobFamily, taskFamily, taskLogFamily).Scan(&leaked); err != nil || leaked {
		t.Fatal("in-flight attempt exposed private input", err)
	}
	// While the external call is open another worker can inspect the job and
	// an authenticated user can stop it. Neither may issue a second write.
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	path := DeployPrefix + "/modifyJobStatus"
	f.call("POST", path, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"success"}`, job), "201")
	f.call("POST", path, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"stop"}`, job), "200")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.state(job) != "stop" || f.state(tail) != "stop" {
		t.Fatal("late acknowledgement revived a stopped graph")
	}
	var next int
	if err := f.s.db.QueryRow("SELECT (payload->>'configNext')::int FROM liveops_deployment_doc WHERE id=$1", task).Scan(&next); err != nil || next != 1 {
		t.Fatal("lost accepted item on stop", next, err)
	}
	late := deploymentStepCall{app: "owner", job: job, actor: "trusted-account", binding: binding, task: task, item: 0, attempt: attempt, request: RuntimeGlobalParameter{Key: "first"}}
	if err := f.s.finishRuntimeConfig(t.Context(), late, RuntimeWriteRejected, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.call("POST", path, "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"running"}`, job), "200")
	for range 3 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	actual := strings.Join(keys, ",")
	mu.Unlock()
	if actual != "first,second" || f.state(job) != "success" || f.state(tail) != "success" {
		t.Fatal("resume did not continue at the pending item", actual, f.state(job))
	}
}

func TestRuntimeConfigStopsAfterMissingSource(t *testing.T) {
	var writes atomic.Int32
	f := newRuntimeStepFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.string("key") != "first" {
			t.Error("unexpected write after missing source")
		}
		writes.Add(1)
		_, _ = w.Write([]byte(`{"data":"success"}`))
	}))
	job := f.submit("missing", `[{"key":"first","inputParam":"flag"},{"key":"missing","inputParam":"absent"},{"key":"last","inputParam":"flag"}]`)
	for range 4 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	if writes.Load() != 1 || f.state(job) != "fail" || f.state(f.task(job, "tail")) != "create" {
		t.Fatal("item failure crossed the business boundary", writes.Load(), f.state(job))
	}
	var index int
	if err := f.s.db.QueryRow("SELECT (payload->>'configNext')::int FROM liveops_deployment_doc WHERE id=$1", f.task(job, "write")).Scan(&index); err != nil || index != 1 {
		t.Fatal(index, err)
	}
}
