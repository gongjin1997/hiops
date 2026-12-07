package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
	"liveops/internal/gaiaprovider"
	"liveops/internal/legacycmdb"
	"liveops/internal/nodeagent"
)

func TestCMDBTransferTargetsAuthorizedEnvironmentPostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	source := freshIntegrationDB(t, dsn)
	var sourceSchema string
	if err := source.QueryRow("SELECT current_schema()").Scan(&sourceSchema); err != nil {
		t.Fatal(err)
	}
	targetSchema := "cmdb_transfer_" + uid()
	if _, err := source.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(targetSchema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := source.Exec("DROP SCHEMA " + pq.QuoteIdentifier(targetSchema) + " CASCADE"); err != nil {
			t.Errorf("drop transfer test schema: %v", err)
		}
	})
	searchPath := pq.QuoteIdentifier(targetSchema) + "," + pq.QuoteIdentifier(sourceSchema)
	targetDSN := dsn + " search_path='" + searchPath + "'"
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		values := u.Query()
		values.Set("search_path", searchPath)
		u.RawQuery = values.Encode()
		targetDSN = u.String()
	}
	target, err := sql.Open("postgres", targetDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { target.Close() })
	if _, err := source.Exec(legacycmdb.Schema + `
CREATE TABLE memberships (project_id text NOT NULL,user_id text NOT NULL,role text NOT NULL,
 PRIMARY KEY(project_id,user_id));
INSERT INTO memberships VALUES ('destination','transfer-admin','admin'),('destination','transfer-viewer','viewer'),
 ('destination','transfer-disabled','admin');
CREATE TABLE users (id text PRIMARY KEY,account_status text NOT NULL);
INSERT INTO users VALUES ('transfer-admin','active'),('transfer-viewer','active'),('transfer-disabled','disabled');
CREATE TABLE nodes (id text PRIMARY KEY,project_id text NOT NULL,name text NOT NULL,address text,environment text NOT NULL,
 token_hash text NOT NULL,disabled_at timestamptz,last_seen timestamptz);
INSERT INTO legacy_cmdb_documents(kind,id,payload)
 VALUES('cmdb_host_t','source-host','{"id":"source-host","appid":"source-app","host_name":"asset-a","host_innerip":"192.0.2.28"}');`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO nodes (id,project_id,name,address,environment,token_hash)
 VALUES('target-node','destination','asset-a','192.0.2.28','staging',$1)`, releaseHash([]byte("fixture-target-secret"))); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Exec(legacycmdb.Schema); err != nil {
		t.Fatal(err)
	}

	root := &Server{DB: source, options: Options{LegacyProject: "installed", LegacyAppID: "source-app"},
		scopes: map[string]*legacyEnvironment{"destination": {db: target}}}
	var perceptions atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]string
		err := json.NewDecoder(r.Body).Decode(&request)
		if err != nil || request["hostname"] != "asset-a" || r.Header.Get("appid") != "destination" ||
			r.Header.Get("userid") != "transfer-admin" || r.Header.Get("appKey") != "fixture-key" {
			t.Error("Gaia received a host or identity outside the authorized destination")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		perceptions.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{"code": "200", "data": map[string]any{"data": []map[string]any{
			{"hostname": "asset-a", "host_ip": "192.0.2.28", "cpu_core": "12"},
		}}})
	}))
	defer provider.Close()
	hostReader := gaiaprovider.HostReader{URL: provider.URL, AppKey: "fixture-key", HWID: "fixture-id", HWKey: "fixture-hw-key"}
	mux := http.NewServeMux()
	legacycmdb.Register(mux, source, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("ops-appid", "source-app")
			next.ServeHTTP(w, r)
		})
	}, legacycmdb.Options{TransferTarget: root.cmdbTransferTarget, HostIntelligence: hostReader.Lookup})
	call := func(user, environment string, want int) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"appids": []string{environment},
			"hosts": []map[string]string{{"hostName": "asset-a", "hostInnerip": "192.0.2.28"}}})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, legacycmdb.Prefix+"/transferhost", strings.NewReader(string(body)))
		req.Header.Set("userid", user)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		var payload struct {
			Status int `json:"status"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || response.Code != http.StatusOK || payload.Status != want {
			t.Fatalf("%s %s returned %d %s, expected application status %d (%v)", user, environment, response.Code, response.Body.String(), want, err)
		}
	}
	assertRows := func(db *sql.DB, app string, want int) {
		t.Helper()
		var count int
		err := db.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'appid'=$1 AND payload->>'host_name'='asset-a'", app).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("host rows for %s: %d (%v), expected %d", app, count, err, want)
		}
	}
	call("transfer-viewer", "destination", -1)
	call("transfer-disabled", "destination", -1)
	call("transfer-admin", "other", -1)
	assertRows(target, "destination", 0)
	call("transfer-admin", "destination", 200)
	var perceivedCPU string
	if err := target.QueryRow(`SELECT payload->>'cpu' FROM legacy_cmdb_documents
 WHERE kind='cmdb_host_t' AND payload->>'appid'='destination'`).Scan(&perceivedCPU); err != nil ||
		perceivedCPU != "12" || perceptions.Load() != 1 {
		t.Fatal("approved Gaia transfer perception was not written", perceivedCPU, perceptions.Load(), err)
	}
	if _, err := target.Exec(`UPDATE legacy_cmdb_documents SET payload=payload||'{"group_id":"kept"}'::jsonb WHERE kind='cmdb_host_t';
 INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES
 ('cmdb_host_t','different-address','{"id":"different-address","appid":"destination","host_name":"asset-a","host_innerip":"192.0.2.29"}'),
 ('cmdb_host_t','different-app','{"id":"different-app","appid":"other","host_name":"asset-a","host_innerip":"192.0.2.28"}');`); err != nil {
		t.Fatal(err)
	}
	var arch, group string
	readAsset := func() {
		t.Helper()
		if err := target.QueryRow(`SELECT coalesce(payload->>'uname',''),payload->>'group_id'
 FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'appid'='destination' AND payload->>'host_innerip'='192.0.2.28'`).Scan(&arch, &group); err != nil {
			t.Fatal(err)
		}
	}
	readAsset()
	if arch != "" || group != "kept" {
		t.Fatal(arch, group)
	}
	t.Setenv("LIVEOPS_AGENT_REPORT_INVENTORY", "1")
	agentMux := http.NewServeMux()
	receipt := make(chan struct{}, 1)
	agentMux.HandleFunc("POST /liveops/api/v1/agent/inventory", func(w http.ResponseWriter, r *http.Request) {
		root.recordReleaseAgentInventory(w, r)
		receipt <- struct{}{}
	})
	agentMux.HandleFunc("POST /liveops/api/v1/agent/claim", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"work": nil})
	})
	server := httptest.NewServer(agentMux)
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	agentState := t.TempDir()
	go func() {
		done <- nodeagent.Run(ctx, nodeagent.Options{ServerURL: server.URL, NodeID: "target-node",
			Token: "fixture-target-secret", Root: agentState, PollInterval: 100 * time.Millisecond})
	}()
	select {
	case <-receipt:
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	case err := <-done:
		cancel()
		t.Fatalf("agent stopped before local asset receipt: %v", err)
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		t.Fatal("no request from the running Go Agent")
	}
	readAsset()
	var providerStatus string
	if err := target.QueryRow(`SELECT payload->>'agent_status' FROM legacy_cmdb_documents
 WHERE kind='cmdb_host_t' AND payload->>'appid'='destination' AND payload->>'host_innerip'='192.0.2.28'`).Scan(&providerStatus); err != nil ||
		providerStatus != "true" || arch != runtime.GOARCH || group != "kept" {
		t.Fatal(providerStatus, arch, group, err)
	}
	var unrelated int
	if err := target.QueryRow(`SELECT count(*) FROM legacy_cmdb_documents WHERE id IN ('different-address','different-app') AND jsonb_exists(payload,'uname')`).Scan(&unrelated); err != nil || unrelated != 0 {
		t.Fatal(unrelated, err)
	}
	if _, err := target.Exec(`DELETE FROM legacy_cmdb_documents WHERE id IN ('different-address','different-app')`); err != nil {
		t.Fatal(err)
	}

	assertRows(target, "destination", 1)
	assertRows(source, "destination", 0)
	assertRows(source, "source-app", 1)
	call("transfer-admin", "destination", -1)
	if _, err := source.Exec("UPDATE memberships SET role='viewer' WHERE project_id='destination' AND user_id='transfer-admin'"); err != nil {
		t.Fatal(err)
	}
	call("transfer-admin", "destination", -1)
	assertRows(target, "destination", 1)
	if perceptions.Load() != 1 {
		t.Fatal("duplicate or unauthorized transfers triggered a provider lookup")
	}
}
