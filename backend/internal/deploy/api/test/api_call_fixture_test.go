package api_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/deploy/apicall"
	"hiops/internal/execution"
	"hiops/internal/store"
)

// In-process driver for the control and scoped views. It never opens a
// socket. Unexpected SQL fails the test. This checks Go decisions and
// parameter binding, not PostgreSQL syntax, locking or isolation.
const apiEnv = "lab"
const apiApp = "test-app"
const apiActor = "sample-operator"
const apiBase = "https://192.0.2.19/allowed"
const testMarker = "PRIVATE_TEST_MARKER"

type apiTemplateRow struct {
	app, version, revision, name, description, creator, editor string
	params, steps                                              []byte
}

type apiGroupRow struct {
	app, name, version, description, updatedBy string
	members                                    []byte
}

type apiFixture struct {
	t                                                                               *testing.T
	db                                                                              *sql.DB
	platform                                                                        *apicall.Platform
	envName, envClass, ns, level, prefix, ruleApp, ruleID, auth, encrypted, version string
	missing, locked, disabled, revoked, noPolicy, broken, loseCommit                bool
	failCompletedRead                                                               bool
	reserveCount, authReads, detailReads                                            int
	sends                                                                           atomic.Int32
	stacks                                                                          map[string]apiStackRow
	templates                                                                       map[string][]apiTemplateRow
	groups                                                                          map[string]*apiGroupRow
	run                                                                             execution.Run
	events                                                                          []string
}
type apiConn struct {
	*apiFixture
	staged bool
}
type apiRows struct{ data [][]driver.Value }

func (r *apiRows) Columns() []string {
	if len(r.data) == 0 {
		return []string{"empty"}
	}
	return make([]string, len(r.data[0]))
}
func (r *apiRows) Close() error { return nil }
func (r *apiRows) Next(out []driver.Value) error {
	if len(r.data) == 0 {
		return io.EOF
	}
	copy(out, r.data[0])
	r.data = r.data[1:]
	return nil
}
func singleAPI(values ...driver.Value) (driver.Rows, error) {
	return &apiRows{[][]driver.Value{values}}, nil
}
func (f *apiFixture) Driver() driver.Driver { return nil }
func (f *apiFixture) Connect(context.Context) (driver.Conn, error) {
	return &apiConn{apiFixture: f}, nil
}
func (c *apiConn) Close() error                                                 { return nil }
func (c *apiConn) Begin() (driver.Tx, error)                                    { return c, nil }
func (c *apiConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) { return c, nil }
func (c *apiConn) Prepare(string) (driver.Stmt, error)                          { return nil, errors.New("unexpected prepare") }
func (c *apiConn) Rollback() error                                              { c.staged = false; return nil }
func (c *apiConn) Commit() error {
	if c.staged {
		c.staged = false
		c.reserveCount++
		if c.loseCommit {
			return errors.New(testMarker)
		}
	}
	return nil
}

// Both admission inserts pass the run and initial status once for a batch.
// Normalize the single VALUES form to the same column ordering as UNNEST.
func (c *apiConn) insertColumns(args []driver.NamedValue, batch bool) (string, string, []pq.StringArray) {
	columns := make([]pq.StringArray, 0, len(args)-2)
	if !batch {
		for i, arg := range args {
			if i != 1 && i != 8 {
				columns = append(columns, pq.StringArray{fmt.Sprint(arg.Value)})
			}
		}
		return args[1].Value.(string), args[8].Value.(string), columns
	}
	for _, arg := range args[2:] {
		var col pq.StringArray
		if err := col.Scan(arg.Value); err != nil || len(col) == 0 || len(columns) > 0 && len(col) != len(columns[0]) {
			c.t.Fatal("invalid admission array")
		}
		columns = append(columns, col)
	}
	return args[0].Value.(string), args[1].Value.(string), columns
}

type apiStackRow struct {
	app, run, actor, status string
	binding, parameters     []byte
}

func (f *apiFixture) seedStack(id, run, template string) json.RawMessage {
	raw, _ := json.Marshal(apiMap{"templateId": template, "templateVersion": "v1", "templateRevision": "rev-1"})
	f.stacks[id] = apiStackRow{app: apiApp, run: run, actor: apiActor, status: "running", binding: raw, parameters: []byte("{}")}
	return raw
}

func (c *apiConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	arg := func(i int) any { return args[i-1].Value }
	has := func(s string) bool { return strings.Contains(q, s) }
	now := time.Now()
	none := &apiRows{}
	r := &c.run
	str := func(i int) string { return arg(i).(string) }
	switch {
	case has("FROM iam_users"):
		if c.disabled || arg(1) != apiActor {
			return none, nil
		}
		return singleAPI(false)
	case has("FROM iam_memberships"):
		if arg(1) != apiEnv || arg(2) != apiActor {
			return none, nil
		}
		return singleAPI(c.level)
	case has("FROM iam_tokens"):
		if c.revoked || arg(2) != apiActor {
			return none, nil
		}
		if has("token_hash=") {
			return singleAPI("token-id")
		}
		return singleAPI(arg(1) == "token-id")
	case has("FROM env_environments"):
		if arg(1) != apiEnv {
			return none, nil
		}
		return singleAPI(c.envName, c.envClass)
	case has("FROM env_storages"):
		if arg(1) != apiEnv {
			return none, nil
		}
		return singleAPI("control", c.ns)
	case has("FROM system_settings"):
		if c.noPolicy {
			return nil, errors.New(testMarker)
		}
		return none, nil
	case has("SHOW search_path"):
		return singleAPI("control")
	case has("to_regclass('env_api_call_rules')"):
		return singleAPI(!c.missing)
	case has("SELECT id, app_id, name"):
		if arg(1) != apiApp || c.missing {
			return none, nil
		}
		return singleAPI(c.ruleID, c.ruleApp, "rule", c.prefix, c.auth, c.encrypted != "", apiActor, now, apiActor, now)
	case has("SELECT updated_at,encode"):
		if arg(1) != apiApp || arg(2) != c.ruleID || arg(3) != c.prefix || arg(4) != c.auth || arg(5) != (c.encrypted != "") {
			return none, nil
		}
		return singleAPI(time.Unix(7, 0), c.version)
	case has("SELECT auth_type, credentials_encrypted"):
		if arg(1) != apiApp || arg(2) != c.ruleID {
			return none, nil
		}
		c.authReads++
		if c.broken {
			return singleAPI(c.auth, "broken")
		}
		return singleAPI(c.auth, c.encrypted)
	case has("UPDATE exec_targets t SET external_ref"):
		if c.reserveCount != 0 || c.staged || arg(6) != "platform" || arg(7) != apiEnv || arg(8) != apiActor || arg(12) != execution.KindTemplate {
			return none, nil
		}
		if !has("NOT EXISTS") || !has("a.idempotency_key") || !has("t.attempt_count") || !has("s.input_json") || !has("t.deadline") {
			c.t.Error("incomplete reservation")
		}
		c.staged = true
		if len(c.run.Steps) != 0 {
			c.run.Steps[0].Targets[0].ExternalRef = arg(1).(string)
		}
		return singleAPI("attempt-id")
	case has("node_agents"):
		return singleAPI(false, false)
	case has("FROM ops_scripts"):
		return singleAPI(false)
	case has("env_database_connections"):
		return none, nil
	case has("FROM config_items"):
		return singleAPI(true)
	case has("SELECT EXISTS(SELECT FROM deploy_template_versions"):
		for _, v := range c.templates[str(1)] {
			if v.version == str(2) {
				return singleAPI(true)
			}
		}
		return singleAPI(false)
	case has("FROM deploy_templates t JOIN deploy_template_versions"):
		id := str(2)
		versions := c.templates[id]
		for i := len(versions) - 1; i >= 0; i-- {
			v := versions[i]
			if has("SELECT v.parameters FROM deploy_templates") {
				if v.app == str(1) && v.version == str(3) && v.revision == str(4) {
					return singleAPI(v.params)
				}
				continue
			}
			if v.app != str(1) || has("v.version=$3") && v.version != str(3) || has("v.revision=$3") && v.revision != str(3) || has("v.version=$4") && v.version != str(4) {
				continue
			}
			return singleAPI(id, v.app, "", v.version, v.revision, v.name, v.description, v.params, v.steps, v.creator, v.editor, now)
		}
		return none, nil
	case has("FROM deploy_run_groups t JOIN deploy_run_group_versions"):
		id := str(2)
		g := c.groups[id]
		if g == nil || g.app != str(1) || str(3) != "" && str(3) != g.version {
			return none, nil
		}
		return singleAPI(id, g.name, store.TokenDigest(id), g.version, g.description, g.members, g.updatedBy, now)
	case has("SELECT name,current_version,revision FROM deploy_run_groups"):
		id := str(1)
		g := c.groups[id]
		if g == nil || g.app != str(2) {
			return none, nil
		}
		return singleAPI(g.name, g.version, store.TokenDigest(id))
	case has("FROM deploy_stacks d WHERE d.app_id=$1"):
		id := "stack"
		if has("AND d.id=$2") {
			id = str(2)
		} else if arg(2).(int64) > 0 {
			return none, nil
		}
		if id == "stack-read-error" {
			return nil, errors.New(testMarker)
		}
		b, ok := c.stacks[id]
		if !ok || b.app != str(1) {
			return none, nil
		}
		return singleAPI(int64(1), id, b.run, "fixture", "", b.status, b.binding, "", "", b.parameters, b.actor, now)
	case has("FROM exec_events WHERE run_id="):
		if arg(1) == "events-read-error" {
			return nil, errors.New(testMarker)
		}
		if arg(1) != r.ID || arg(2) != r.EnvID {
			return none, nil
		}
		rows := &apiRows{}
		for i, ev := range c.events {
			rows.data = append(rows.data, []driver.Value{int64(i + 1), r.ID, r.EnvID, "step", "target", ev, r.Status, "事件消息", []byte("{}"), now})
		}
		return rows, nil
	case has("event_type='target.cancel_requested'"):
		return singleAPI(false)
	case has("SELECT t.status,t.max_attempts,r.status FROM exec_targets t"):
		if len(r.Steps) == 0 {
			return none, nil
		}
		target := r.Steps[0].Targets[0]
		if target.ID != arg(1) || int64(target.AttemptCount) != arg(2) || target.ExternalRef != arg(3) {
			return none, nil
		}
		return singleAPI(target.Status, int64(target.MaxAttempts), r.Status)
	case has("SELECT t.status, t.external_ref, r.status, t.deadline, r.deadline"):
		for _, step := range r.Steps {
			for _, target := range step.Targets {
				if target.ID == arg(1) && int64(target.AttemptCount) == arg(2) && r.ID == arg(3) && step.ID == arg(4) {
					return singleAPI(target.Status, target.ExternalRef, r.Status, nil, nil)
				}
			}
		}
		return none, nil
	case has("SELECT status, external_ref FROM exec_targets WHERE id=$1 AND attempt_count=$2"):
		if len(r.Steps) == 0 {
			return none, nil
		}
		target := r.Steps[0].Targets[0]
		if target.ID != arg(1) || int64(target.AttemptCount) != arg(2) {
			return none, nil
		}
		return singleAPI(target.Status, target.ExternalRef)
	case has("SELECT id FROM exec_runs WHERE environment_id=$1 AND idempotency_key IN ($2,$3) LIMIT 1"):
		if arg(1) == r.EnvID && (arg(2) == r.IdempotencyKey || arg(3) == r.IdempotencyKey) {
			return singleAPI(r.ID)
		}
		return none, nil
	case has("SELECT id FROM exec_runs WHERE environment_id=$1 AND idempotency_key=$2"):
		if arg(1) == r.EnvID && arg(2) == r.IdempotencyKey {
			return singleAPI(r.ID)
		}
		return none, nil
	case has("WITH released AS (") && has("DELETE FROM exec_target_locks"):
		// API steps have no instance locks. Still require the correct owner.
		return singleAPI(arg(1) == r.ID)
	case has("SELECT environment_id FROM exec_runs"):
		return singleAPI(r.EnvID)
	// Both admission and retry return the same columns as a later read.
	case has("RETURNING ") && (has("INSERT INTO exec_runs(") || has("UPDATE exec_runs SET status=$2,error_count=0")):
		if has("INSERT INTO exec_runs(") {
			*r = execution.Run{ID: str(1), EnvID: str(2), Kind: str(3), Name: str(4), ServiceName: str(5), SourceRef: str(6), Actor: str(8), ActorType: str(9), Status: str(10),
				Inputs: arg(12).([]byte), IdempotencyKey: str(13), CreatedAt: now, UpdatedAt: now}
		} else {
			if r.ID != str(1) || r.EnvID != str(4) || r.Status != str(5) {
				return none, nil
			}
			r.Status, r.UpdatedAt = str(2), arg(3).(time.Time)
		}
		fallthrough
	case has("FROM exec_runs WHERE id="):
		id := arg(1)
		if has("WHERE id=ANY($1)") {
			var ids pq.StringArray
			if err := ids.Scan(id); err != nil || len(ids) != 1 {
				c.t.Fatal("unexpected run ID page")
			}
			id = ids[0]
		}
		if id == "read-error" || c.failCompletedRead && r.Status == execution.StatusSucceeded {
			return nil, errors.New(testMarker)
		}
		if id != r.ID || has("AND environment_id=$2") && arg(2) != r.EnvID {
			return none, nil
		}
		inputs := []byte(r.Inputs)
		if len(inputs) == 0 {
			inputs = []byte("{}")
		}
		return singleAPI(r.ID, r.EnvID, r.Kind, r.Name, r.ServiceName, r.SourceRef, "", r.Actor, r.ActorType, r.Status, []byte("{}"), inputs, []byte("{}"), "", int64(0), "", r.IdempotencyKey, nil, r.CreatedAt, nil, nil, r.UpdatedAt)
	case has("INSERT INTO exec_steps(") && has("RETURNING "):
		runID, status, cols := c.insertColumns(args, has("unnest("))
		if len(cols) != 7 || runID != r.ID {
			c.t.Fatal("unexpected step binding")
		}
		for i, id := range cols[0] {
			step := execution.Step{ID: id, RunID: runID, StepKey: cols[1][i], Name: cols[2][i], ExecutorType: cols[3][i], Status: status, Position: i, Input: []byte(cols[5][i]), UpdatedAt: now}
			if json.Unmarshal([]byte(cols[6][i]), &step.Policy) != nil || json.Unmarshal([]byte(cols[4][i]), &step.DependsOn) != nil {
				c.t.Fatal("step policy or dependencies not encoded")
			}
			r.Steps = append(r.Steps, step)
		}
		fallthrough
	case has("FROM exec_steps WHERE run_id="):
		c.detailReads++
		rows := &apiRows{}
		for _, s := range r.Steps {
			policy, _ := json.Marshal(s.Policy)
			deps, _ := json.Marshal(s.DependsOn)
			rows.data = append(rows.data, []driver.Value{s.ID, r.ID, s.StepKey, s.Name, s.ExecutorType, int64(s.Position), deps, []byte(s.Input), policy, s.Status, []byte("{}"), "", nil, nil, s.UpdatedAt})
		}
		return rows, nil
	// Match history before its nested target lookup.
	case has("FROM exec_attempts WHERE run_id="):
		c.detailReads++
		return none, nil
	case has("INSERT INTO exec_targets(") && has("RETURNING "):
		runID, status, cols := c.insertColumns(args, has("unnest("))
		if len(cols) != 8 || runID != r.ID {
			c.t.Fatal("unexpected target binding")
		}
		steps := make(map[string]*execution.Step, len(r.Steps))
		for i := range r.Steps {
			steps[r.Steps[i].ID] = &r.Steps[i]
		}
		for i, id := range cols[0] {
			step := steps[cols[1][i]]
			batch, e1 := strconv.Atoi(cols[5][i])
			ordinal, e2 := strconv.Atoi(cols[6][i])
			limit, e3 := strconv.Atoi(cols[7][i])
			if step == nil || e1 != nil || e2 != nil || e3 != nil {
				c.t.Fatal("invalid target or rollout settings")
			}
			step.Targets = append(step.Targets, execution.Target{ID: id, RunID: runID, StepID: step.ID, TargetKind: cols[2][i], TargetKey: cols[3][i],
				ServiceName: cols[4][i], Status: status, BatchIndex: batch, Ordinal: ordinal, MaxAttempts: limit, UpdatedAt: now})
		}
		fallthrough
	case has("FROM exec_targets WHERE run_id="):
		c.detailReads++
		rows := &apiRows{}
		for _, s := range r.Steps {
			for _, t := range s.Targets {
				rows.data = append(rows.data, []driver.Value{t.ID, r.ID, s.ID, t.TargetKind, t.TargetKey, t.ServiceName, int64(t.BatchIndex), int64(t.Ordinal), t.Status, int64(t.AttemptCount), int64(max(1, t.MaxAttempts)), t.ExternalRef, []byte(t.Receipt), []byte(t.Output), "", nil, now.Add(time.Minute), nil, nil, t.UpdatedAt})
			}
		}
		return rows, nil
	default:
		c.t.Errorf("unhandled synthetic read %.52s", q)
		return nil, errors.New("unexpected statement")
	}
}
func (c *apiConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	arg := func(i int) any { return args[i-1].Value }
	str := func(i int) string { return arg(i).(string) }
	has := func(s string) bool { return strings.Contains(q, s) }
	r := &c.run
	switch {
	case has("INSERT INTO deploy_templates("), has("UPDATE deploy_template_versions SET is_current"):
	case has("INSERT INTO deploy_template_versions"):
		id := str(1)
		c.templates[id] = append(c.templates[id], apiTemplateRow{app: apiApp, version: str(2), revision: store.TokenDigest(store.UID()), name: str(3), description: str(4), params: arg(5).([]byte), steps: arg(6).([]byte), creator: str(7), editor: str(8)})
	case has("INSERT INTO deploy_run_groups("):
		c.groups[str(1)] = &apiGroupRow{app: str(2), name: str(3), version: str(4)}
	case has("INSERT INTO deploy_run_group_versions("):
		g := c.groups[str(1)]
		g.description, g.members, g.updatedBy = str(3), arg(4).([]byte), str(5)
	case has("INSERT INTO deploy_stacks"):
		c.stacks[str(1)] = apiStackRow{app: str(2), run: str(3), status: str(6), actor: str(12), binding: arg(7).([]byte), parameters: arg(10).([]byte)}
	case has("UPDATE exec_runs SET error_count=0"):
		// P-09: a clean pass resets the consecutive internal-error count; the
		// synthetic run never records errors, so there is nothing to reset.
	case has("UPDATE exec_runs SET status=$4") && has("INSERT INTO exec_events"):
		if r.ID != str(1) || r.EnvID != str(2) || r.Status != str(3) {
			return driver.RowsAffected(0), nil
		}
		r.Status = str(4)
		c.events = append(c.events, str(7))
	case has("UPDATE exec_runs SET status=$2,due="):
		if r.ID != str(1) || r.Status != str(5) {
			return driver.RowsAffected(0), nil
		}
		r.Status = str(2)
	case has("UPDATE exec_steps SET status=$4") && has("INSERT INTO exec_events"):
		for i, st := range r.Steps {
			if st.ID == str(1) && r.ID == str(2) && st.Status == str(3) && r.EnvID == str(7) {
				r.Steps[i].Status = str(4)
				c.events = append(c.events, str(8))
				return driver.RowsAffected(1), nil
			}
		}
		return driver.RowsAffected(0), nil
	case has("UPDATE exec_steps SET status=$2,") && has("WHERE id=$1 AND run_id=$4"):
		for i, st := range r.Steps {
			if st.ID == str(1) && r.ID == str(4) {
				r.Steps[i].Status = str(2)
				return driver.RowsAffected(1), nil
			}
		}
		return driver.RowsAffected(0), nil
	case has("UPDATE exec_targets"):
		for i, s := range r.Steps {
			for j, old := range s.Targets {
				if old.ID != str(1) {
					continue
				}
				t := &r.Steps[i].Targets[j]
				if has("SET status=$2") {
					t.Status = str(2)
				}
				if has("attempt_count=$3") {
					t.AttemptCount = int(arg(3).(int64))
				}
				if has("receipt_json=$4") || has("receipt_json=COALESCE($4::jsonb,receipt_json)") {
					if str(3) != "" || !has("CASE WHEN $3<>''") {
						t.ExternalRef = str(3)
					}
					if receipt, ok := arg(4).([]byte); ok {
						t.Receipt = receipt
					}
					if len(args) >= 5 {
						if b, ok := arg(5).([]byte); ok {
							t.Output = b
						}
					}
				}
			}
		}
	case has("INSERT INTO exec_events"):
		c.events = append(c.events, str(7))
	case has("pg_advisory_xact_lock"), has("SET LOCAL search_path"), has("set_config('search_path"), has("exec_attempts"), has("audit_"):
	default:
		c.t.Errorf("unhandled synthetic write %.52s", q)
		return nil, errors.New("unexpected statement")
	}
	return driver.RowsAffected(1), nil
}

func newAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	f := &apiFixture{t: t, envName: "lab-name", envClass: "staging", ns: store.EnvSchemaPrefix + store.TokenDigest("control\x00" + apiEnv)[:32], level: "operate", prefix: apiBase, ruleApp: apiApp, ruleID: "rule-id", auth: apicall.AuthTypeNone, version: "first", stacks: map[string]apiStackRow{}}
	f.templates = map[string][]apiTemplateRow{}
	f.groups = map[string]*apiGroupRow{}
	f.db = sql.OpenDB(f)
	f.db.SetMaxOpenConns(1)
	t.Cleanup(func() { f.db.Close() })
	f.platform = &apicall.Platform{DB: f.db, Key: strings.Repeat("8b", 32), MainEnv: apiEnv, MainApp: apiApp,
		Send: func(_ *http.Request, _ time.Duration) (*http.Response, error) {
			f.sends.Add(1)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(testMarker))}, nil
		}}
	return f
}
