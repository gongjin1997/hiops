package release_test

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/release"
	"hiops/internal/testkit"
)

// TestAgentHeartbeatKeepsNodeOnlinePostgres checks N-02: a heartbeat marks the node online
// and keeps its queued release waiting, without handing the node any work.
func TestAgentHeartbeatKeepsNodeOnlinePostgres(t *testing.T) {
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
	token := rand.Text()
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen) VALUES
 ('busy','main','busy','staging','192.0.2.9',$1,now()-interval '40 minutes')`, release.ReleaseHash([]byte(token))); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,operation,requested_by)
 VALUES ('rel','main','rel','app','staging','pkg-1','pkg','1','file',repeat('a',64),1,'cfg','',repeat('b',64),'queued','deploy','initial-admin');
 INSERT INTO release_tasks(id,release_id,node_id,node_name,status,attempt,expires_at) VALUES
 ('t-busy','rel','busy','busy','queued',0,now()+interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler(nil))
	defer ts.Close()
	heartbeat := func(tok string) int {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+agentproto.HeartbeatPath, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Node-ID", "busy")
		res, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := heartbeat("wrong"); code != http.StatusUnauthorized {
		t.Fatalf("heartbeat with a wrong token: HTTP %d", code)
	}
	if code := heartbeat(token); code != http.StatusNoContent {
		t.Fatalf("heartbeat: HTTP %d", code)
	}
	var fresh, waiting bool
	var status string
	if err := db.QueryRow(`SELECT n.last_seen>now()-interval '1 minute', t.expires_at>now()+interval '30 minutes', t.status
 FROM node_agents n JOIN release_tasks t ON t.node_id=n.id WHERE n.id='busy'`).Scan(&fresh, &waiting, &status); err != nil {
		t.Fatal(err)
	}
	if !fresh || !waiting || status != "queued" {
		t.Fatalf("after heartbeat: online=%v queued release kept waiting=%v status=%s", fresh, waiting, status)
	}
}
