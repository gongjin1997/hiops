package release_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestChangeHistoryScopePostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	session := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'initial-admin',now()+interval '1 hour')`, store.TokenDigest(session)); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil)
	get := func(path string, status int, v any) {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/environments/main/"+path, nil)
		r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("GET %s status %d want %d", path, w.Code, status)
		}
		if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
			t.Fatal(err)
		}
	}
	// Historical references are keyed by release ID alone. One plan contains
	// both a foreign batch and a valid local batch that must keep its index.
	if _, err = db.Exec(`
INSERT INTO env_environments(id,name) VALUES('other','Other');
INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,requested_by)
 SELECT id,project,'batch','orders','production','pkg','pkg','v1','pkg',repeat('a',64),32,
 'cfg','',repeat('b',64),state,'initial-admin'
 FROM (VALUES ('own','main','succeeded'),('foreign','other','failed'),('local','main','cancelled')) AS x(id,project,state);
INSERT INTO release_change_plans(id,project_id,requester,intent_key,fingerprint,spec,state,active_release,created_at)
 SELECT id,'main','initial-admin',id,'test','{"name":"history","application":"orders","environment":"production"}',
 'review',ref,now() FROM (VALUES ('a','foreign'),('b','local')) AS x(id,ref);
INSERT INTO release_change_batches(plan_id,batch,release_id) VALUES('a',0,'foreign'),('a',1,'own'),('b',0,'local');
INSERT INTO release_change_decisions(plan_id,revision,actor,action,reason) VALUES('a',1,'initial-admin','submit','history')`); err != nil {
		t.Fatal(err)
	}
	type plan struct{ ID, ActiveRelease, ActiveStatus string }
	var list []plan
	get("changes", http.StatusOK, &list)
	if len(list) != 2 || list[0] != (plan{ID: "a"}) || list[1] != (plan{ID: "b", ActiveRelease: "local", ActiveStatus: "cancelled"}) {
		t.Fatal("unexpected active release in history list", list)
	}
	type batch struct {
		Index            int
		ReleaseID, State string
	}
	var d struct {
		Plan    plan
		History []struct{ Action string }
		Batches []batch
	}
	get("changes/a", http.StatusOK, &d)
	if d.Plan != list[0] || len(d.History) != 1 || d.History[0].Action != "submit" {
		t.Fatal("local plan or decision lost", d)
	}
	if len(d.Batches) != 1 || d.Batches[0] != (batch{Index: 1, ReleaseID: "own", State: "succeeded"}) {
		t.Fatal("unexpected change history", d)
	}
}
