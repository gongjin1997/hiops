package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/testkit"
)

const (
	apiEnv     = "lab"
	apiActor   = "sample-operator"
	apiRule    = "rule-id"
	apiBase    = "https://192.0.2.19/allowed"
	testMarker = "PRIVATE_TEST_MARKER"
)

// apiFixture is the deployment API and its execution engine on a database of
// their own, with one operator and one rule for calls. Requests of steps stay in
// the process and are counted.
type apiFixture struct {
	t        *testing.T
	db       *sql.DB
	platform *apicall.Platform
	sends    atomic.Int32
}

func newAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	control := testkit.Platform(t)
	f := &apiFixture{t: t, db: testkit.AddEnvironment(t, control, apiEnv)}
	testkit.AddUser(t, control, apiActor, apiEnv, perm.LevelOperate)
	f.exec(`INSERT INTO env_api_call_rules(id,name,https_prefix,auth_type) VALUES($1,'rule',$2,'none')`, apiRule, apiBase)
	f.platform = &apicall.Platform{DB: control, Key: strings.Repeat("8b", 32),
		Send: func(*http.Request, time.Duration) (*http.Response, error) {
			f.sends.Add(1)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(testMarker))}, nil
		}}
	return f
}

func (f *apiFixture) routes() (*http.ServeMux, *execution.Service) {
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, execution.TemplateStepAdapter{UpdateConfig: func(context.Context, *sql.Tx, execution.DispatchRequest) (execution.ConfigChanges, error) {
		return execution.ConfigChanges{}, errors.New("unrelated executor")
	}})
	reg.MustRegister(f.platform)
	routes := httpx.NewRouteRegistry(nil)
	auth := func(w http.ResponseWriter, r *http.Request, _ perm.Level) (httpx.Actor, bool) {
		if r.PathValue("environment") != apiEnv {
			httpx.Fail(w, 404, "environment")
			return httpx.Actor{}, false
		}
		return httpx.Actor{ID: apiActor, SubjectType: "user"}, true
	}
	control := f.platform.DB
	engine := execution.NewService(execution.Options{DB: control, Registry: reg, Routes: routes, ProjectAuth: auth})
	srv := api.NewService(api.Options{DB: control, CredentialKey: f.platform.Key, ExecutionService: engine, ProjectAuth: auth, Routes: routes,
		OpenEnvDB: func(context.Context, string) (*sql.DB, error) { return f.db, nil }})
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	engine.RegisterRoutes(mux)
	return mux, engine
}

func (f *apiFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *apiFixture) count(query string, args ...any) (n int) {
	f.t.Helper()
	if err := f.db.QueryRow(query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *apiFixture) runs() int { return f.count(`SELECT count(*) FROM exec_runs`) }

// reserved counts the calls that were recorded as sent.
func (f *apiFixture) reserved() int {
	return f.count(`SELECT count(*) FROM exec_targets WHERE external_ref<>''`)
}

func (f *apiFixture) setLevel(level perm.Level) {
	f.exec(`UPDATE iam_memberships SET level=$1`, level.String())
}

// useAuth gives the rule credentials of one kind.
func (f *apiFixture) useAuth(kind string, creds apicall.APICallCredentials) {
	f.t.Helper()
	sealed, err := apicall.SealCredentials(f.platform.Key, apiEnv, apiRule, kind, creds)
	if err != nil {
		f.t.Fatal("seal failed")
	}
	f.exec(`UPDATE env_api_call_rules SET auth_type=$1,credentials_encrypted=$2`, kind, sealed)
}

// changeRule edits the rule without changing what it allows.
func (f *apiFixture) changeRule() {
	f.exec(`UPDATE env_api_call_rules SET updated_at=updated_at+interval '1 second'`)
}

// run reads the newest run.
func (f *apiFixture) run(engine *execution.Service) execution.Run {
	f.t.Helper()
	var id string
	if err := f.db.QueryRow(`SELECT id FROM exec_runs ORDER BY created_at DESC,id DESC LIMIT 1`).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	run, err := engine.GetRun(f.t.Context(), apiEnv, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return run
}

// seedRun stores a run with its steps and targets as they are.
func (f *apiFixture) seedRun(run execution.Run) {
	f.t.Helper()
	f.exec(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,actor,status) VALUES($1,$2,'template','source',$3,$4)`, run.ID, apiEnv, apiActor, run.Status)
	for i, st := range run.Steps {
		if st.Input == nil {
			st.Input = json.RawMessage(`{}`)
		}
		f.exec(`INSERT INTO exec_steps(id,run_id,step_key,executor_type,position,input_json,policy_json,status) VALUES($1,$2,$3,$4,$5,$6,'{"timeoutSeconds":20}',$7)`,
			st.ID, run.ID, st.StepKey, st.ExecutorType, i, string(st.Input), st.Status)
		for _, target := range st.Targets {
			if target.Receipt == nil {
				target.Receipt = json.RawMessage(`{}`)
			}
			f.exec(`INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status,attempt_count,receipt_json) VALUES($1,$2,$3,'external',$4,$5,$6,$7)`,
				target.ID, run.ID, st.ID, target.TargetKey, target.Status, target.AttemptCount, string(target.Receipt))
		}
	}
}
