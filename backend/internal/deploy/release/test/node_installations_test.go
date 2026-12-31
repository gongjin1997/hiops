package release_test

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"

	"github.com/lib/pq"
)

func TestReleaseNodeInstallationEvidencePostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{DSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}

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

	_, err = db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,disabled_at,host_asset_id)
 SELECT n,'main',n,'192.0.2.1','test-'||n,CASE WHEN n='disabled' THEN now() END,CASE WHEN n='restored' THEN 'm' ELSE '' END
 FROM unnest(ARRAY['restored','unconfirmed','missing','wrong','disabled','old','failed','stale']) n;
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,operation,package_format,requested_by)
 SELECT id,'main',id,app,'pkg-'||v,'pkg',v,'file',repeat('a',64),1,'cfg',repeat('b',64),state,op,'generic-tar','initial-admin'
 FROM (VALUES ('first','app','2','succeeded','deploy'),('back','app','1','failed','rollback'),('else','other','3','succeeded','deploy')) r(id,app,v,state,op);
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,previous_release_id,result_uncertain) VALUES
 ('main','before','first','restored','restored','succeeded',NULL,false),
 ('main','restored','back','restored','restored','succeeded','first',false),
 ('main','base','first','unconfirmed','unconfirmed','succeeded',NULL,false),
 ('main','uncertain','back','unconfirmed','unconfirmed','failed',NULL,true),
 ('main','wrong','else','wrong','wrong','succeeded',NULL,false),
 ('main','disabled','first','disabled','disabled','succeeded',NULL,false),
 ('main','old','first','old','old','succeeded',NULL,false),
 ('main','attempt','back','old','old','failed',NULL,false),
 ('main','failed','back','failed','failed','failed',NULL,false),
 ('main','stale','first','stale','stale','succeeded',NULL,false);
 INSERT INTO release_installations(node_id,application,task_id,queue_seq)
 SELECT node_id,'app',id,queue_seq+CASE WHEN id='stale' THEN 1 ELSE 0 END
 FROM release_tasks WHERE id IN ('restored','base','wrong','disabled','old','stale')`)
	if err != nil {
		t.Fatal(err)
	}
	env := srv.DB
	if _, err := env.Exec(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES
 ('main','m','台账名称','192.0.2.1','maintenance'),('main','other','missing','192.0.2.2','active')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,retired_at)
 VALUES ('retired','main','retired','192.0.2.3','retired-hash',now()),
 ('pending','main','pending','192.0.2.4','',NULL)`); err != nil {
		t.Fatal(err)
	}
	type node struct {
		ID, HostID, HostName string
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
	get("nodes", 200, &out)
	if len(out.Items) != 10 {
		t.Fatal("node count", len(out.Items))
	}
	for _, n := range out.Items {
		checkEligibility(n)
		if n.Installation != nil || n.HostID != "" || n.HostName != "" {
			t.Fatal("node list without a selection included installation or host details")
		}
	}
	out.Items = nil
	get("nodes?application=app", 200, &out)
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
	var failure map[string]any
	get("nodes?application=app&application=other", 400, &failure)
	selected := func(id, hostID, name string) {
		t.Helper()
		out.Items = nil
		get("nodes?nodeId="+id, 200, &out)
		if len(out.Items) != 1 || out.Items[0].ID != id || out.Items[0].HostID != hostID || out.Items[0].HostName != name {
			t.Fatalf("节点 %s 应只返回主机 %q %q，实际 %v", id, hostID, name, out.Items)
		}
		checkEligibility(out.Items[0])
	}
	selected("restored", "m", "台账名称")
	selected("missing", "", "") // 同名、同地址不能代替编号关联
	selected("disabled", "", "")
	out.Items = nil
	get("nodes?nodeId=unknown", 200, &out)
	if out.Items == nil || len(out.Items) != 0 {
		t.Fatal(out.Items)
	}
	for _, q := range []string{"nodeId=", "nodeId=a&nodeId=b", "application=app&nodeId=restored", "nodeId=%zz", "application=%zz", "nodeId=+++", "application=app&environment=staging", "projectId=main"} {
		get("nodes?"+q, 400, &failure)
	}
}

func TestReleaseEnvironmentLinksPostgres(t *testing.T) {
	db := testkit.Environment(t)
	testkit.AddEnvironment(t, db, "west")
	_, err := db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 SELECT id,id,'orders','192.0.2.1',id FROM env_environments;
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,requested_by)
 SELECT id,id,'deploy','orders','pkg','orders','1','file',repeat('a',64),1,'cfg',repeat('b',64),'admin'
 FROM env_environments;
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status)
 SELECT id,id,id,id,'orders','succeeded' FROM env_environments;
 INSERT INTO release_installations(node_id,application,task_id,queue_seq)
 SELECT node_id,'orders',id,queue_seq FROM release_tasks`)
	if err != nil {
		t.Fatal(err)
	}
	for name, q := range map[string]string{
		"event": `INSERT INTO release_events(release_id,node_id,kind,status,message)
          VALUES('main','west','task.succeeded','succeeded','done')`,
		"source":       "UPDATE release_records SET source_release_id='west' WHERE id='main'",
		"node":         "UPDATE release_tasks SET node_id='west' WHERE id='main'",
		"release":      "UPDATE release_tasks SET release_id='west' WHERE id='main'",
		"previous":     "UPDATE release_tasks SET previous_release_id='west' WHERE id='main'",
		"rollback":     "UPDATE release_tasks SET expected_task_id='west' WHERE id='main'",
		"installation": "UPDATE release_installations SET task_id='west' WHERE node_id='main'",
		"service": `INSERT INTO node_service_operations(id,environment_id,node_id,application,
          target_name,target_address,target_token_hash,actor,action,status)
          VALUES('op','main','west','orders','orders','192.0.2.1','test','admin','status','queued')`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			_, err = tx.ExecContext(t.Context(), q)
			var pg *pq.Error
			if !errors.As(err, &pg) || pg.Code != "23503" {
				t.Fatalf("expected same-environment reference constraint, got %v", err)
			}
		})
	}
}
