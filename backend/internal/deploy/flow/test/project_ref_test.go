package flow_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/deploy/flow"
	"hiops/internal/httpx"
	"hiops/internal/iam/token"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

const flowRoot = "/api/v1/environments/main/workflows"
const projectPick = "/api/v1/environments/main/delivery/projects?q="

type refMap = map[string]any
type refFixture struct {
	t      *testing.T
	db     *sql.DB
	h      http.Handler
	cookie *http.Cookie
	other  string
	flow   *flow.Service
}

func (f *refFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *refFixture) request(label, method, path string, body any, want int) []byte {
	f.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	if method == "POST" && path == flowRoot+"/runs" {
		r.Header.Set("Idempotency-Key", "run-"+label)
	}
	if f.cookie != nil {
		r.AddCookie(f.cookie)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	raw := w.Body.Bytes()
	if w.Code != want || !json.Valid(raw) {
		f.t.Fatalf("%s got %d want %d", label, w.Code, want)
	}
	if want >= 400 && (bytes.Contains(raw, []byte("PRIVATE_SENTINEL")) || bytes.Contains(raw, []byte("delivery_v2_projects")) || bytes.Contains(raw, []byte("pq:"))) {
		f.t.Fatal("internal text")
	}
	if want == 500 && w.Header().Get(httpx.RequestIDHeader) == "" {
		f.t.Fatal("missing request ID")
	}
	return raw
}
func newRefFixture(t *testing.T) *refFixture {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := testkit.FreshDB(t, dsn)
	const pass = "Isolated-Flow-Test!61"
	srv, err := app.New(t.Context(), db, app.Options{DSN: dsn, AdminPassword: pass})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Envs.Close() })
	f := &refFixture{t: t, db: db, h: srv.Handler(nil), flow: srv.FlowService()}
	r := httptest.NewRequest("POST", "/api/v1/login", bytes.NewBufferString(`{"username":"admin","password":"Isolated-Flow-Test!61"}`))
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("login")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == httpx.SessionCookieName {
			f.cookie = c
		}
	}
	var env struct{ ID string }
	if json.Unmarshal(f.request("", "POST", "/api/v1/system/environments", refMap{"name": "other-project-flow", "class": "staging"}, 201), &env) != nil || env.ID == "" {
		t.Fatal("environment")
	}
	f.other = env.ID
	f.exec(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status)
 VALUES('project-001','main','末项工程-Last_100%','EdgeProduct','rollback','accepted'),
 ('current','main','运行工程','sample-erp','deploy','running'),
 ('stale','main','候选工程','sample-erp','deploy','draft'),
 ('PRIVATE_SENTINEL',$1,'另一环境工程','OtherProduct','deploy','running')`, f.other)
	f.exec(`UPDATE iam_users SET is_admin=false WHERE id='initial-admin';
 DELETE FROM iam_memberships WHERE user_id='initial-admin' AND environment_id<>'main';
 INSERT INTO iam_memberships(environment_id,user_id,level) VALUES('main','initial-admin','operate')
 ON CONFLICT(environment_id,user_id) DO UPDATE SET level='operate'`)
	return f
}

func (f *refFixture) template(name string, count int) string {
	f.t.Helper()
	var steps []refMap
	for i := 1; i <= count; i++ {
		steps = append(steps, refMap{"kind": "wait_acceptance", "key": fmt.Sprintf("wait-%d", i)})
	}
	var saved struct {
		ID       string
		Revision int
	}
	raw := f.request(name, "POST", flowRoot+"/templates", refMap{"spec": refMap{"name": name, "steps": steps}}, 201)
	if json.Unmarshal(raw, &saved) != nil || saved.ID == "" || saved.Revision != 1 {
		f.t.Fatal("creation")
	}
	return saved.ID
}

func refBody(template string, projects ...string) refMap {
	bindings := refMap{}
	for i, p := range projects {
		bindings[fmt.Sprintf("wait-%d", i+1)] = refMap{"deliveryProjectId": p}
	}
	return refMap{"template": template, "revision": 1, "bindings": bindings}
}

func (f *refFixture) counts() [6]int {
	f.t.Helper()
	var v [6]int
	err := f.db.QueryRow(`SELECT (SELECT count(*) FROM flow_templates),(SELECT count(*) FROM flow_versions),
 (SELECT count(*) FROM audit_env_events WHERE action='workflow.version'),(SELECT count(*) FROM flow_runs),
 (SELECT count(*) FROM exec_runs),(SELECT count(*) FROM flow_steps)`).Scan(&v[0], &v[1], &v[2], &v[3], &v[4], &v[5])
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *refFixture) start(label string, in refMap, want int, indexes ...int) []byte {
	f.t.Helper()
	before := f.counts()
	raw := f.request(label, "POST", flowRoot+"/runs", in, want)
	if want != 201 && before != f.counts() {
		f.t.Fatal("a rejected run changed state", label)
	}
	if want == 422 {
		var out struct {
			Error struct {
				Code    string
				Details struct{ Fields []httpx.FieldError }
			}
		}
		if json.Unmarshal(raw, &out) != nil || out.Error.Code != "VALIDATION_FAILED" || len(out.Error.Details.Fields) != len(indexes) {
			f.t.Fatal("field errors", label)
		}
		for j, index := range indexes {
			v := out.Error.Details.Fields[j]
			if v.Field != fmt.Sprintf("bindings.wait-%d.deliveryProjectId", index) || v.Message == "" {
				f.t.Fatal("step location", label)
			}
		}
	}
	return raw
}
func TestWorkflowDeliveryProjectBindingPostgres(t *testing.T) {
	f := newRefFixture(t)
	if !bytes.Contains(f.request("pick", "GET", projectPick+"PROJECT-001", nil, 200), []byte(`"id":"project-001"`)) {
		t.Fatal("selection")
	}
	if !bytes.Contains(f.request("hidden", "GET", projectPick+"PRIVATE_SENTINEL", nil, 200), []byte(`"items":[]`)) {
		t.Fatal("other scope")
	}
	id := f.template("隔离编排", 1)
	revisionPath := flowRoot + "/templates/" + id + "/revisions/1"
	initial := f.request("original", "GET", revisionPath, nil, 200)
	if bytes.Contains(initial, []byte("deliveryProjectId")) || !bytes.Contains(initial, []byte("wait_acceptance")) {
		t.Fatal("template contains a fixed project")
	}
	foreign := f.start("foreign", refBody(id, "PRIVATE_SENTINEL"), 422, 1)
	missing := f.start("missing", refBody(id, "no-such-record"), 422, 1)
	if !bytes.Equal(foreign, missing) {
		t.Fatal("foreign record detectable")
	}
	f.start("empty", refBody(id, " "), 422, 1)
	f.start("unbound", refBody(id), 422, 1)
	f.start("release", refMap{"template": id, "revision": 1, "bindings": refMap{"wait-1": refMap{"artifactId": "a"}}}, 422, 1)
	many := f.template("多个工程", 3)
	f.start("mixed", refBody(many, "current", "PRIVATE_SENTINEL", "missing"), 422, 2, 3)
	f.start("missing2", refBody(many, "current"), 422, 2, 3)
	if !bytes.Contains(f.request("beforeRemoval", "GET", projectPick+"stale", nil, 200), []byte(`"id":"stale"`)) {
		t.Fatal("stale selection")
	}
	f.exec("DELETE FROM delivery_v2_projects WHERE id='stale'")
	f.start("removed", refBody(id, "stale"), 422, 1)
	f.exec("UPDATE delivery_v2_projects SET status='abandoned' WHERE id='current'")
	f.start("abandoned", refBody(id, "current"), 422, 1)
	f.exec("UPDATE delivery_v2_projects SET status='running' WHERE id='current'")
	run := f.start("first", refBody(id, " project-001 "), 201)
	if !bytes.Equal(run, f.start("first", refBody(id, "project-001"), 200)) {
		t.Fatal("idempotency")
	}
	f.start("first", refBody(id, "current"), 409)
	other := f.start("second", refBody(id, "current"), 201)
	f.start("third", refBody(many, "current", "current", "project-001"), 201)
	if !bytes.Equal(initial, f.request("afterRuns", "GET", revisionPath, nil, 200)) {
		t.Fatal("revision changed")
	}
	if v := f.counts(); v != [6]int{2, 2, 2, 3, 0, 5} {
		t.Fatal("run totals", v)
	}
	var snapshots int
	if err := f.db.QueryRow("SELECT count(*) FROM flow_runs WHERE execution_spec IS NOT NULL").Scan(&snapshots); err != nil || snapshots != 0 {
		t.Fatal("copied template for project binding", err)
	}
	f.expectStep(run, "project-001", "succeeded", "已验收")
	f.expectStep(other, "current", "waiting", "等待工程验收")
	for _, c := range []struct{ state, reason string }{
		{"pending_verification", "完成调测"}, {"verify_failed", "调测失败"}, {"stopped", "工程已停止"}, {"pending_acceptance", "工程中验收"},
	} {
		f.exec("UPDATE delivery_v2_projects SET status=$1 WHERE id='current'", c.state)
		f.expectStep(other, "current", "waiting", c.reason)
	}
	drop := f.start("drop", refBody(id, "current"), 201)
	f.exec("UPDATE delivery_v2_projects SET status='abandoned' WHERE id='current'")
	f.expectStep(drop, "current", "failed", "已放弃")
	f.exec("DELETE FROM delivery_v2_projects WHERE id='current'")
	f.expectStep(other, "current", "failed", "已不存在")
}

func (f *refFixture) expectStep(raw []byte, project, state, reason string) {
	f.t.Helper()
	var run struct{ ID string }
	if json.Unmarshal(raw, &run) != nil || run.ID == "" {
		f.t.Fatal("missing run")
	}
	if err := f.flow.AdvanceFlow(f.t.Context(), "main", run.ID); err != nil {
		f.t.Fatal(err)
	}
	var detail flow.WorkflowRunDetail
	data := f.request("run detail", "GET", flowRoot+"/runs/"+run.ID, nil, 200)
	if json.Unmarshal(data, &detail) != nil || len(detail.Steps) != 1 {
		f.t.Fatal("read run")
	}
	s := detail.Steps[0]
	if s.DeliveryProjectID == nil || *s.DeliveryProjectID != project || s.State != state || !strings.Contains(s.Reason, reason) {
		f.t.Fatalf("wanted %s %s %s, got %+v", project, state, reason, s)
	}
}

// Assemble a genuine IAM-authenticated request. Wait for it to contend on
// this transaction's project lock before committing the simulated change.
func (f *refFixture) raceStart(label, mutation, bearer string, body refMap, want int) {
	f.t.Helper()
	ctx := f.t.Context()
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	if err = store.LockReleaseProject(ctx, tx, "main"); err != nil {
		f.t.Fatal(err)
	}
	data, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", flowRoot+"/runs", bytes.NewReader(data)).WithContext(ctx)
	r.Header.Set("Idempotency-Key", store.UID())
	if bearer == "" {
		r.AddCookie(f.cookie)
	} else {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); f.h.ServeHTTP(w, r) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		var waiting bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			f.t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-done:
			f.t.Fatalf("%s missed wait, HTTP %d", label, w.Code)
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			f.t.Fatal("wait for project lock", label)
		}
	}
	if _, err = tx.ExecContext(ctx, mutation); err != nil {
		f.t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		f.t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		f.t.Fatal("start blocked", label)
	}
	if w.Code != want || bytes.Contains(w.Body.Bytes(), []byte("PRIVATE_SENTINEL")) || bearer != "" && bytes.Contains(w.Body.Bytes(), []byte(bearer)) {
		f.t.Fatal(label, w.Code)
	}
	f.t.Log("evidence", label, "waiting writer rechecked after lock, HTTP", w.Code)
}

func TestWorkflowDeliveryProjectAuthorityPostgres(t *testing.T) {
	f := newRefFixture(t)
	id := f.template("编排并发", 1)
	req := refBody(id, "current")
	const downgrade = "UPDATE iam_memberships SET level='read' WHERE environment_id='main' AND user_id='initial-admin'"
	f.raceStart("membership", downgrade, "", req, 403)
	f.start("viewer", req, 403)
	f.exec("UPDATE iam_memberships SET level='operate' WHERE environment_id='main' AND user_id='initial-admin'")
	bearer, prefix, digest, err := token.GenerateOpaqueToken(token.PATTokenPrefix)
	if err != nil {
		t.Fatal("fixture")
	}
	f.exec(`INSERT INTO iam_tokens(id,name,owner_type,owner_id,token_prefix,token_hash,expires_at)
 VALUES ('ref-test','fixture','user','initial-admin',$1,$2,now()+interval '10 min')`, prefix, digest)
	f.raceStart("revoked token", "UPDATE iam_tokens SET revoked_at=now() WHERE id='ref-test'", bearer, req, 401)
	f.raceStart("removed project", "DELETE FROM delivery_v2_projects WHERE id='current'", "", req, 422)
	if f.counts() != [6]int{1, 1, 1, 0, 0, 0} {
		t.Fatal("waiting start wrote data")
	}
	f.exec("ALTER TABLE delivery_v2_projects RENAME TO unavailable_projects")
	f.start("failure", req, 500)
	f.template("定义独立于工程", 1)
	f.exec("ALTER TABLE unavailable_projects RENAME TO delivery_v2_projects")
	req = refBody(id, "project-001")
	f.raceStart("revoked session", "DELETE FROM iam_sessions WHERE user_id='initial-admin'", "", req, 401)
	if v := f.counts(); v != [6]int{2, 2, 2, 0, 0, 0} {
		t.Fatal("final", v)
	}
}
