package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacyagent"
	"liveops/internal/legacycmdb"
	"liveops/internal/nodeagent"
)

func TestLegacyNodeLifecycleReadsNativeAgentHeartbeat(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	db := freshIntegrationDB(t, dsn)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := applySchema(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	const password = "fixture-only-node-secret"
	if _, err := db.ExecContext(ctx, `INSERT INTO projects(id,name) VALUES('native-fixture','本环境') ON CONFLICT DO NOTHING;
 INSERT INTO ap_agent_t(app_id,host_name,host_ip,state) VALUES('native-app','fixture-node','192.0.2.71',1);
 INSERT INTO ap_master_t(app_id,host_name,host_ip,state) VALUES('native-app','fixture-node','192.0.2.71',1);
 INSERT INTO ap_router_t(app_id,host_name,host_ip,state) VALUES('native-app','fixture-node','192.0.2.71',1);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES('fixture-node','native-fixture','fixture-node','staging','192.0.2.71',$1)`, releaseHash([]byte(password))); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIVEOPS_AGENT_REPORT_INVENTORY", "1")
	t.Setenv("LIVEOPS_AGENT_LIFECYCLE_URL", "")
	t.Setenv("LIVEOPS_AGENT_LIFECYCLE_TOKEN", "")
	platform := &Server{DB: db, options: Options{LegacyProject: "native-fixture", LegacyAppID: "native-app"}}
	mux := http.NewServeMux()
	platform.registerReleases(mux)
	scope := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", "native-fixture")
			r.Header.Set("ops-appid", "native-app")
			r.Header.Set("userid", "fixture-admin")
			next.ServeHTTP(w, r)
		})
	}
	legacyagent.Register(mux, db, scope)
	legacycmdb.Register(mux, db, scope)
	server := httptest.NewServer(mux)
	defer server.Close()
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	agentRoot := t.TempDir()
	servicesFile := filepath.Join(t.TempDir(), "services.json")
	policy := `{"services":[{"application":"native-app","environment":"staging","unit":"fixture-application.service","healthURL":"http://127.0.0.1:4567/health"}]}`
	if err := os.WriteFile(servicesFile, []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(agentRoot, "native-app", "staging")
	revision := filepath.Join(prefix, "versions", "task-1")
	if err := os.MkdirAll(revision, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"payload": "fixture-file-metadata", "config": "fixture-secret-content", "manifest.json": "{}"} {
		if err := os.WriteFile(filepath.Join(revision, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("versions/task-1", filepath.Join(prefix, "current")); err != nil {
		t.Fatal(err)
	}

	go func() {
		agentDone <- nodeagent.Run(agentCtx, nodeagent.Options{
			ServerURL: server.URL, NodeID: "fixture-node", Token: password,
			Root: agentRoot, ServicesFile: servicesFile, PollInterval: 15 * time.Millisecond,
		})
	}()
	defer func() {
		stopAgent()
		select {
		case err := <-agentDone:
			if err != nil {
				t.Errorf("stop isolated Go agent: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("isolated Go agent did not stop")
		}
	}()
	wait := time.NewTicker(15 * time.Millisecond)
	defer wait.Stop()
	for {
		var heartbeat sql.NullTime
		if err := db.QueryRowContext(ctx, "SELECT last_seen FROM nodes WHERE id='fixture-node'").Scan(&heartbeat); err != nil {
			t.Fatal(err)
		}
		if heartbeat.Valid {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("isolated Go node did not record a heartbeat")
		case <-wait.C:
		}
	}
	var artifactBytes, configBytes int
	var managedState string
	if err := db.QueryRowContext(ctx, `SELECT payload#>>'{snapshot,managedFiles,0,status}',
 (payload#>>'{snapshot,managedFiles,0,artifactBytes}')::int,(payload#>>'{snapshot,managedFiles,0,configurationBytes}')::int
 FROM legacy_cmdb_documents WHERE kind='liveops_node_asset_inventory' AND id='fixture-node'`).
		Scan(&managedState, &artifactBytes, &configBytes); err != nil || managedState != "present" ||
		artifactBytes != len("fixture-file-metadata") || configBytes != len("fixture-secret-content") {
		t.Fatalf("actual agent managed file metadata: %s %d %d (%v)", managedState, artifactBytes, configBytes, err)
	}
	var inventory string
	if err := db.QueryRowContext(ctx, `SELECT payload::text FROM legacy_cmdb_documents WHERE kind='liveops_node_asset_inventory' AND id='fixture-node'`).Scan(&inventory); err != nil || strings.Contains(inventory, "fixture-secret-content") || strings.Contains(inventory, agentRoot) {
		t.Fatalf("registered node snapshot metadata leaked source contents or path: %v", err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('cmdb_host_t','fixture-cmdb-host',
 '{"id":"fixture-cmdb-host","appid":"native-app","host_name":"fixture-node","host_innerip":"192.0.2.71"}')`); err != nil {
		t.Fatal(err)
	}
	initialization := httptest.NewRecorder()
	mux.ServeHTTP(initialization, httptest.NewRequest(http.MethodGet, "/liveops/cmdb/api/init", nil))
	var cmdbResult struct{ Status, Ret int }
	if err = json.Unmarshal(initialization.Body.Bytes(), &cmdbResult); err != nil || initialization.Code != http.StatusOK || cmdbResult.Status != 200 || cmdbResult.Ret != 0 {
		t.Fatalf("CMDB native initialization: HTTP %d %s (%v)", initialization.Code, initialization.Body.String(), err)
	}
	var observed, cores int
	err = db.QueryRowContext(ctx, `SELECT (flag.payload->>'native_inventory_hosts')::int,(host.payload->>'cpu')::int
 FROM legacy_cmdb_documents flag,legacy_cmdb_documents host WHERE flag.kind='cmdb_margation_flag_t'
 AND flag.payload->>'appid'='native-app' AND host.id='fixture-cmdb-host'`).Scan(&observed, &cores)
	if err != nil || observed != 1 || cores < 1 {
		t.Fatalf("CMDB init actual Go Agent receipt: %d hosts, %d cores (%v)", observed, cores, err)
	}
	// This fixture runs an Agent, and never installs a Master or Router on the host.
	for _, item := range []struct {
		kind, action, table string
		expected            int
	}{
		{"agent", "scan", "ap_agent_t", 0}, {"master", "scan", "ap_master_t", 1}, {"router", "scan", "ap_router_t", 1},
		{"agent", "refresh", "ap_agent_t", 0}, {"router", "refresh", "ap_router_t", 1},
	} {
		if _, err := db.ExecContext(ctx, "UPDATE "+item.table+" SET state=1 WHERE app_id='native-app'"); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/liveops/foundation/api/"+item.kind+"/"+item.action, strings.NewReader("{}"))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		var body struct{ Code string }
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusOK || body.Code != "200" {
			t.Fatalf("%s/%s: HTTP %d %s (%v)", item.kind, item.action, response.Code, response.Body.String(), err)
		}
		var state int
		if err := db.QueryRowContext(ctx, "SELECT state FROM "+item.table+" WHERE app_id='native-app'").Scan(&state); err != nil || state != item.expected {
			t.Fatalf("%s/%s state: %d want %d (%v)", item.kind, item.action, state, item.expected, err)
		}
	}
}
