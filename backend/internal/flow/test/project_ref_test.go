package flow_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"hiops/internal/app"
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
	srv, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: pass})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	f := &refFixture{t: t, db: db, h: srv.Handler(nil)}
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
 INSERT INTO iam_memberships(environment_id,user_id,role,level) VALUES('main','initial-admin','operator','operate')
 ON CONFLICT(environment_id,user_id) DO UPDATE SET level='operate',role='operator'`)
	return f
}

func refBody(name, id string, revision int, projects ...string) refMap {
	steps := []refMap{{"kind": "checkpoint", "key": "start", "after": []string{}}}
	for j, p := range projects {
		steps = append(steps, refMap{"kind": "delivery_plan", "key": fmt.Sprintf("plan-%d", j), "after": []string{"start"}, "deliveryProjectId": p})
	}
	return refMap{"spec": refMap{"name": name, "steps": steps}, "id": id, "expectedRevision": revision}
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

func (f *refFixture) save(label string, in refMap, want int, indexes ...int) []byte {
	f.t.Helper()
	before := f.counts()
	raw := f.request(label, "POST", flowRoot+"/templates", in, want)
	if want != 201 && before != f.counts() {
		f.t.Fatal("a rejected save changed state", label)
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
			if v.Field != fmt.Sprintf("spec.steps[%d].deliveryProjectId", index) || v.Message == "" {
				f.t.Fatal("step location", label)
			}
		}
	}
	return raw
}
func TestWorkflowDeliveryProjectSavePostgres(t *testing.T) {
	f := newRefFixture(t)
	if !bytes.Contains(f.request("pick", "GET", projectPick+"PROJECT-001", nil, 200), []byte(`"id":"project-001"`)) {
		t.Fatal("selection")
	}
	if !bytes.Contains(f.request("hidden", "GET", projectPick+"PRIVATE_SENTINEL", nil, 200), []byte(`"items":[]`)) {
		t.Fatal("other scope")
	}
	const name = "隔离编排"
	foreign := f.save("foreign", refBody(name, "", 0, "PRIVATE_SENTINEL"), 422, 1)
	missing := f.save("missing", refBody(name, "", 0, "no-such-record"), 422, 1)
	if !bytes.Equal(foreign, missing) {
		t.Fatal("foreign record detectable")
	}
	f.save("empty", refBody(name, "", 0, " "), 422, 1)
	f.save("mixed", refBody(name, "", 0, "current", "PRIVATE_SENTINEL", "missing"), 422, 2, 3)
	if v := f.counts(); v != [6]int{} {
		t.Fatal("unexpected initial writes", v)
	}
	var saved struct {
		ID       string
		Revision int
	}
	if json.Unmarshal(f.save("created", refBody(name, "", 0, " project-001 "), 201), &saved) != nil || saved.ID == "" || saved.Revision != 1 {
		t.Fatal("creation")
	}
	initial := f.request("original", "GET", flowRoot, nil, 200)
	if !bytes.Contains(initial, []byte(`"deliveryProjectId":"project-001"`)) {
		t.Fatal("readback")
	}
	if !bytes.Contains(f.request("beforeRemoval", "GET", projectPick+"stale", nil, 200), []byte(`"id":"stale"`)) {
		t.Fatal("stale selection")
	}
	f.exec("DELETE FROM delivery_v2_projects WHERE id='stale'")
	f.save("removed", refBody(name, saved.ID, 1, "stale"), 422, 1)
	f.save("foreignEdit", refBody(name, saved.ID, 1, "PRIVATE_SENTINEL"), 422, 1)
	f.save("conflict", refBody(name, saved.ID, 0, "current"), 409)
	if !bytes.Equal(initial, f.request("afterRejections", "GET", flowRoot, nil, 200)) {
		t.Fatal("edited draft changed")
	}
	raw := f.save("edited", refBody(name, saved.ID, 1, "current", "project-001", "current"), 201)
	var next struct {
		ID       string
		Revision int
	}
	if json.Unmarshal(raw, &next) != nil || next.ID != saved.ID || next.Revision != 2 {
		t.Fatal("revision")
	}
	var result struct {
		Templates []struct {
			ID       string
			Revision int
			Spec     struct {
				Steps []struct{ DeliveryProjectID string }
			}
		}
	}
	if json.Unmarshal(f.request("reopen", "GET", flowRoot, nil, 200), &result) != nil || len(result.Templates) != 2 {
		t.Fatal("reopen")
	}
	for j, revision := range result.Templates {
		if revision.ID != saved.ID || revision.Revision != 2-j {
			t.Fatal("identity")
		}
		ids := []string{"", "current", "project-001", "current"}
		if j == 1 {
			ids = []string{"", "project-001"}
		}
		if len(revision.Spec.Steps) != len(ids) {
			t.Fatal("lost steps")
		}
		for k, p := range ids {
			if revision.Spec.Steps[k].DeliveryProjectID != p {
				t.Fatal("lost original id")
			}
		}
	}
	if v := f.counts(); v != [6]int{1, 2, 2, 0, 0, 0} {
		t.Fatal("save totals", v)
	}
	t.Log("evidence original project-001, mixed steps, removed selection, 422 rows, 409 and unchanged original. Two revisions, no runs")
}

// Assemble a genuine IAM-authenticated request. Wait for it to contend on
// this transaction's project lock before committing the simulated change.
func (f *refFixture) raceSave(label, mutation, bearer string, body refMap, want int) {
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
	r := httptest.NewRequest("POST", flowRoot+"/templates", bytes.NewReader(data)).WithContext(ctx)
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
		f.t.Fatal("save blocked", label)
	}
	if w.Code != want || bytes.Contains(w.Body.Bytes(), []byte("PRIVATE_SENTINEL")) || bearer != "" && bytes.Contains(w.Body.Bytes(), []byte(bearer)) {
		f.t.Fatal(label, w.Code)
	}
	f.t.Log("evidence", label, "waiting writer rechecked after lock, HTTP", w.Code)
}

func TestWorkflowDeliveryProjectAuthorityPostgres(t *testing.T) {
	f := newRefFixture(t)
	req := refBody("编排并发", "", 0, "current")
	const downgrade = "UPDATE iam_memberships SET level='read',role='viewer' WHERE environment_id='main' AND user_id='initial-admin'"
	f.raceSave("membership", downgrade, "", req, 403)
	f.save("viewer", req, 403)
	f.exec("UPDATE iam_memberships SET level='operate',role='operator' WHERE environment_id='main' AND user_id='initial-admin'")
	bearer, prefix, digest, err := token.GenerateOpaqueTokenForTest(token.PATTokenPrefix)
	if err != nil {
		t.Fatal("fixture")
	}
	f.exec(`INSERT INTO iam_tokens(id,name,owner_type,owner_id,token_prefix,token_hash,expires_at)
 VALUES ('ref-test','fixture','user','initial-admin',$1,$2,now()+interval '10 min')`, prefix, digest)
	f.raceSave("revoked token", "UPDATE iam_tokens SET revoked_at=now() WHERE id='ref-test'", bearer, req, 401)
	f.raceSave("removed project", "DELETE FROM delivery_v2_projects WHERE id='current'", "", req, 422)
	if f.counts() != [6]int{} {
		t.Fatal("waiting save wrote data")
	}
	f.exec("ALTER TABLE delivery_v2_projects RENAME TO unavailable_projects")
	f.save("failure", req, 500)
	f.save("checkpoint", refBody("原检查点", "", 0), 201)
	f.exec("ALTER TABLE unavailable_projects RENAME TO delivery_v2_projects")
	f.save("recovered", refBody("编排并发", "", 0, "project-001"), 201)
	f.raceSave("revoked session", "DELETE FROM iam_sessions WHERE user_id='initial-admin'", "", refBody("会话复验", "", 0, "project-001"), 401)
	if v := f.counts(); v != [6]int{2, 2, 2, 0, 0, 0} {
		t.Fatal("final", v)
	}
}
