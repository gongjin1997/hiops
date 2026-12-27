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

func TestReleaseNodeInstallationEvidencePostgres(t *testing.T) {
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
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), v) != nil {
			t.Fatalf("GET %s status %d want %d", path, w.Code, status)
		}
	}

	_, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,disabled_at)
 SELECT n,'main',n,'staging','192.0.2.1','test-'||n,CASE WHEN n='disabled' THEN now() END
 FROM unnest(ARRAY['restored','unconfirmed','missing','wrong','disabled','old','failed','stale']) n;
 INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,operation,package_format,requested_by)
 SELECT id,'main',id,app,'staging','pkg-'||v,'pkg',v,'file',repeat('a',64),1,'cfg','',repeat('b',64),state,op,'generic-tar','initial-admin'
 FROM (VALUES ('first','app','2','succeeded','deploy'),('back','app','1','failed','rollback'),('else','other','3','succeeded','deploy')) r(id,app,v,state,op);
 INSERT INTO release_tasks(id,release_id,node_id,node_name,status,previous_release_id,result_uncertain) VALUES
 ('before','first','restored','restored','succeeded',NULL,false),
 ('restored','back','restored','restored','succeeded','first',false),
 ('base','first','unconfirmed','unconfirmed','succeeded',NULL,false),
 ('uncertain','back','unconfirmed','unconfirmed','failed',NULL,true),
 ('wrong','else','wrong','wrong','succeeded',NULL,false),
 ('disabled','first','disabled','disabled','succeeded',NULL,false),
 ('old','first','old','old','succeeded',NULL,false),
 ('attempt','back','old','old','failed',NULL,false),
 ('failed','back','failed','failed','failed',NULL,false),
 ('stale','first','stale','stale','succeeded',NULL,false);
 INSERT INTO release_installations(node_id,application,environment,release_id,task_id,queue_seq)
 SELECT node_id,'app','staging',release_id,id,queue_seq+CASE WHEN id='stale' THEN 1 ELSE 0 END
 FROM release_tasks WHERE id IN ('restored','base','wrong','disabled','old','stale')`)
	if err != nil {
		t.Fatal(err)
	}
	env, err := srv.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.Exec(`INSERT INTO cmdb_instances(kind,id,payload) VALUES
 ('cmdb_host_t','m','{"id":"m","go_node_id":"restored","lifecycle_status":"maintenance"}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,retired_at)
 VALUES ('retired','main','retired','staging','192.0.2.3','retired-hash',now()),
 ('pending','main','pending','staging','192.0.2.4','',NULL)`); err != nil {
		t.Fatal(err)
	}
	type node struct {
		ID                   string
		Maintenance          bool
		ReleaseBlockedReason string
		Installation         *struct{ State, Application, ArtifactID, ArtifactVersion, ReleaseID, TaskID, PreviousArtifactID string }
	}
	var out struct{ Items []node }
	checkEligibility := func(n node) {
		t.Helper()
		want := map[string]string{"disabled": "已停用", "retired": "已退役", "pending": "未接入"}[n.ID]
		if n.ReleaseBlockedReason != want || n.Maintenance != (n.ID == "restored") {
			t.Fatalf("bad eligibility for %s, maintenance=%t reason=%q", n.ID, n.Maintenance, n.ReleaseBlockedReason)
		}
	}
	get("nodes?environment=staging", 200, &out)
	if len(out.Items) != 10 {
		t.Fatal("node count", len(out.Items))
	}
	for _, n := range out.Items {
		checkEligibility(n)
		if n.Installation != nil {
			t.Fatal("legacy read changed")
		}
	}
	out.Items = nil
	get("nodes?environment=staging&application=app", 200, &out)
	states := map[string]string{"retired": "unavailable", "pending": "unavailable", "restored": "known", "unconfirmed": "unknown", "missing": "unregistered", "wrong": "unknown", "disabled": "unavailable", "old": "known", "failed": "unknown", "stale": "unknown"}
	for _, n := range out.Items {
		checkEligibility(n)
		x := n.Installation
		if x == nil || x.Application != "app" || x.State != states[n.ID] {
			t.Fatal("unexpected state", n.ID, x)
		}
		if x.State != "known" && (x.ReleaseID != "" || x.TaskID != "" || x.ArtifactID != "" || x.ArtifactVersion != "" || x.PreviousArtifactID != "") {
			t.Fatal("untrusted metadata", n.ID)
		}
		if n.ID == "restored" && (x.ArtifactID != "pkg-1" || x.PreviousArtifactID != "pkg-2" || x.ReleaseID != "back" || x.TaskID != "restored") {
			t.Fatal("rollback not reflected")
		}
		if n.ID == "old" && x.ArtifactID != "pkg-2" {
			t.Fatal("failed task replaced the installation")
		}
		delete(states, n.ID)
	}
	if len(states) != 0 {
		t.Fatal("missing nodes")
	}
	get("nodes?environment=development&application=app", 200, &out)
	if len(out.Items) != 0 {
		t.Fatal("wrong target")
	}
	var failure map[string]any
	get("nodes?application=app&application=other", 400, &failure)

}
