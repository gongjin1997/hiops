package release_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

// TestIdleReleasePollSkipsEnvironmentLockPostgres checks R-01: a node with no queued or
// running release task gets its answer without waiting for the environment's release
// lock, while a node with work still goes through the locked path and gets it.
func TestIdleReleasePollSkipsEnvironmentLockPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{Delivery: wire.Options{CredentialKey: testkit.FileKey}, DSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}

	seedReleaseConfig(t, srv)
	idleToken, busyToken := rand.Text(), rand.Text()
	if _, err = db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES
 ('idle','main','idle','192.0.2.10',$1,now()-interval '40 minutes'),
 ('busy','main','busy','192.0.2.11',$2,now())`, store.SHA256Hex([]byte(idleToken)), store.SHA256Hex([]byte(busyToken))); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,operation,requested_by)
 VALUES ('rel','main','rel','app','pkg-1','pkg','1','file',repeat('a',64),1,'cfg',encode(sha256('x=1'),'hex'),'queued','deploy','initial-admin');
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,attempt,expires_at) VALUES
 ('main','t-busy','rel','busy','busy','queued',0,now()+interval '10 minutes')`); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler(nil))
	defer ts.Close()
	for _, poll := range []struct{ method, path string }{
		{http.MethodPost, agentproto.ReleaseClaimPath},
		{http.MethodPost, agentproto.HeartbeatPath},
		{http.MethodGet, agentproto.ScriptRegistryPath},
		{http.MethodPost, agentproto.OperationPrefix + "claim"},
	} {
		t.Run("nodeStopsPolling"+poll.path, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			req := httptest.NewRequestWithContext(ctx, poll.method, poll.path, nil)
			req.Header.Set("Authorization", "Bearer "+idleToken)
			req.Header.Set("X-Node-ID", "idle")
			cancel()
			rec := httptest.NewRecorder()
			ts.Config.Handler.ServeHTTP(rec, req)
			if rec.Body.Len() != 0 || rec.Code >= 400 {
				t.Fatalf("canceled poll wrote HTTP %d: %s", rec.Code, rec.Body)
			}
		})
	}
	claim := func(ctx context.Context, node, tok string) (int, json.RawMessage, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/agent/v1/claim", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Node-ID", node)
		res, err := ts.Client().Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer res.Body.Close()
		var body struct {
			Work json.RawMessage `json:"work"`
		}
		_ = json.NewDecoder(res.Body).Decode(&body)
		return res.StatusCode, body.Work, nil
	}

	// Hold the environment's release lock, as a slow release change would.
	holder, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.LockReleaseProject(t.Context(), holder, "main"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	code, work, err := claim(ctx, "idle", idleToken)
	cancel()
	if err != nil || code != http.StatusOK || string(work) != "null" {
		t.Fatalf("idle poll should answer without the lock: code=%d work=%s err=%v", code, work, err)
	}
	if code, _, _ := claim(t.Context(), "idle", "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("idle poll with a wrong token: HTTP %d", code)
	}
	var fresh bool
	if err := db.QueryRow(`SELECT last_seen>now()-interval '1 minute' FROM node_agents WHERE id='idle'`).Scan(&fresh); err != nil || !fresh {
		t.Fatalf("idle poll did not mark the node online: %v %v", fresh, err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	code, work, err = claim(t.Context(), "busy", busyToken)
	if err != nil || code != http.StatusOK || string(work) == "null" || len(work) == 0 {
		t.Fatalf("node with a queued task should get it: code=%d work=%s err=%v", code, work, err)
	}
}

// TestIdleClaimListsPendingWorkPostgres checks N-03: an idle claim answer
// lists the other kinds of work queued for the node, so the agent only asks
// for those, and an empty list when nothing waits.
func TestIdleClaimListsPendingWorkPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{Delivery: wire.Options{CredentialKey: testkit.FileKey}, DSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}

	tok, peerTok := rand.Text(), rand.Text()
	if _, err = db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES
 ('n03','main','n03','192.0.2.20',$1,now()),('n03-peer','main','n03-peer','192.0.2.21',$2,now())`,
		store.SHA256Hex([]byte(tok)), store.SHA256Hex([]byte(peerTok))); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler(nil))
	defer ts.Close()
	pending := func() *[]string {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/agent/v1/claim", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Node-ID", "n03")
		res, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var body struct {
			Pending *[]string `json:"pending"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("claim: HTTP %d %v", res.StatusCode, err)
		}
		return body.Pending
	}
	if got := pending(); got == nil || len(*got) != 0 {
		t.Fatalf("nothing queued: pending = %v, want an empty list", got)
	}
	if _, err = db.Exec(`INSERT INTO node_service_operations(id,environment_id,node_id,application,target_name,target_address,target_token_hash,actor,action,status)
 VALUES('op-n03','main','n03','app','n03','192.0.2.20',$1,'initial-admin','reload','queued')`, store.SHA256Hex([]byte(tok))); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO node_peer_probes(id,environment_id,actor,source_node,source_token_hash,source_address,target_node,target_address,target_port,status)
 VALUES('pp-n03','main','initial-admin','n03',$1,'192.0.2.20','n03-peer','192.0.2.21',8443,'queued')`, store.SHA256Hex([]byte(tok))); err != nil {
		t.Fatal(err)
	}
	got := pending()
	if got == nil || len(*got) != 2 || (*got)[0] != "lifecycle" || (*got)[1] != "peer-probes" {
		t.Fatalf("queued lifecycle and probe: pending = %v", got)
	}
	if _, err := srv.DB.Exec(`INSERT INTO ops_jobs(environment_id,id,name,kind,requester,fingerprint,parameters,deadline) VALUES
 ('main','j','job','runscript','initial-admin','test','{}',now()+interval '1 minute'),
 ('main','expired','old','runscript','initial-admin','expired','{}',now()-interval '1 minute');
 INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status) VALUES
 ('main','other','j','n03-peer','n03-peer','192.0.2.21','unused','queued'),
 ('main','stale','expired','n03','n03','192.0.2.20','unused','queued')`); err != nil {
		t.Fatal(err)
	}
	if got := pending(); got == nil || len(*got) != 2 {
		t.Fatalf("unexpected job for another node or expired job: %v", got)
	}
	if _, err := srv.DB.Exec(`INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status)
VALUES ('main','ready','j','n03','n03','192.0.2.20',$1,'queued')`, store.SHA256Hex([]byte(tok))); err != nil {
		t.Fatal(err)
	}
	if got := pending(); got == nil || len(*got) != 3 || (*got)[2] != "operations" {
		t.Fatalf("missing operation: %v", got)
	}
	if _, err := srv.DB.Exec("UPDATE ops_job_targets SET status='running' WHERE id='ready'"); err != nil {
		t.Fatal(err)
	}
	if got := pending(); got == nil || len(*got) != 2 {
		t.Fatal("running job still advertised")
	}
}

// TestNodeClaimSkipsTaskNotReadyYetPostgres checks R-12: a queued task that
// waits for its retry time no longer holds back another application's release
// on the same node, while a later release of the same application still waits.
func TestNodeClaimSkipsTaskNotReadyYetPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{Delivery: wire.Options{CredentialKey: testkit.FileKey}, DSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}

	seedReleaseConfig(t, srv)
	token := rand.Text()
	if _, err = db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES
 ('n1','main','n1','192.0.2.20',$1,now())`, store.TokenDigest(token)); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ id, app string }{{"rel-a1", "app-a"}, {"rel-a2", "app-a"}, {"rel-b", "app-b"}} {
		if _, err = db.Exec(`INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,operation,requested_by)
 VALUES ($1,'main',$1,$2,'pkg-1','pkg','1','file',repeat('a',64),1,'cfg',encode(sha256('x=1'),'hex'),'queued','deploy','initial-admin')`, r.id, r.app); err != nil {
			t.Fatal(err)
		}
	}
	// rel-a1 waits for its retry time; rel-a2 is the same application behind it.
	if _, err = db.Exec(`INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,attempt,expires_at,available_at) VALUES
 ('main','t-a1','rel-a1','n1','n1','queued',1,now()+interval '10 minutes',now()+interval '5 minutes')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,attempt,expires_at) VALUES
 ('main','t-a2','rel-a2','n1','n1','queued',0,now()+interval '10 minutes')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,attempt,expires_at) VALUES
 ('main','t-b','rel-b','n1','n1','queued',0,now()+interval '10 minutes')`); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler(nil))
	defer ts.Close()
	claim := func() string {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/agent/v1/claim", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Node-ID", "n1")
		res, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var body struct {
			Work *struct {
				ReleaseID string `json:"releaseId"`
			} `json:"work"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("claim: HTTP %d err=%v", res.StatusCode, err)
		}
		if body.Work == nil {
			return ""
		}
		return body.Work.ReleaseID
	}
	if got := claim(); got != "rel-b" {
		t.Fatalf("R-12: node should take the other application's release, got %q", got)
	}
	// One release task at a time per node: with rel-b running nothing else is handed out.
	if got := claim(); got != "" {
		t.Fatalf("R-12: node already running a task got another one: %q", got)
	}
	if _, err := db.Exec(`UPDATE release_tasks SET status='succeeded' WHERE id='t-b'`); err != nil {
		t.Fatal(err)
	}
	if got := claim(); got != "" {
		t.Fatalf("R-12: rel-a2 must wait behind rel-a1 of the same application, got %q", got)
	}
	if _, err := db.Exec(`UPDATE release_tasks SET available_at=now() WHERE id='t-a1'`); err != nil {
		t.Fatal(err)
	}
	if got := claim(); got != "rel-a1" {
		t.Fatalf("R-12: rel-a1 should be taken once it is ready, got %q", got)
	}
}
