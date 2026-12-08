package app

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hiops/internal/cmdb"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func TestRegisteredNodeInventoryAndCMDBRescanPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is unset")
	}
	db := freshIntegrationDB(t, dsn)
	if _, err := db.Exec(cmdb.Schema + `
CREATE TABLE nodes (
 id text PRIMARY KEY,project_id text NOT NULL,name text NOT NULL,address text,environment text NOT NULL,
 token_hash text NOT NULL,disabled_at timestamptz,last_seen timestamptz);
INSERT INTO legacy_cmdb_documents(kind,id,payload)
 VALUES('cmdb_host_t','asset','{"id":"asset","appid":"asset-app","host_name":"asset-a","host_innerip":"192.0.2.32"}');
`); err != nil {
		t.Fatal(err)
	}
	for _, node := range []struct {
		id, secret string
		disabled   bool
	}{{"registered-node", "fixture-node-secret", false}, {"disabled-node", "fixture-disabled-secret", true}} {
		_, err := db.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash,disabled_at)
 VALUES($1,'asset-env','asset-a','192.0.2.32','staging',$2,CASE WHEN $3 THEN now() END)`,
			node.id, releaseHash([]byte(node.secret)), node.disabled)
		if err != nil {
			t.Fatal(err)
		}
	}

	s := &Server{DB: db, options: Options{LegacyProject: "asset-env", LegacyAppID: "asset-app"}}
	mux := http.NewServeMux()
	s.registerReleases(mux)
	cmdb.Register(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("ops-appid", "asset-app")
			r.Header.Set("userid", "fixture-operator")
			r.SetPathValue("project", "asset-env")
			next.ServeHTTP(w, r)
		})
	})
	inventory := `{"hostname":"asset-a","os":"linux","arch":"arm64","cpuCount":4,"memoryBytes":1048576,
 "processes":["fixture-process"],"accounts":[{"name":"fixture","uid":1200,"gid":1200,"home":"/home/fixture"}]}`
	report := func(node, token, payload string, status int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, httpx.LegacyPrefix+"/api/v1/agent/inventory", strings.NewReader(payload))
		request.Header.Set("X-Node-ID", node)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("inventory report for %s returned %d: %s", node, response.Code, response.Body.String())
		}
	}
	report("registered-node", "incorrect-token", inventory, http.StatusUnauthorized)
	report("disabled-node", "fixture-disabled-secret", inventory, http.StatusUnauthorized)
	report("registered-node", "fixture-node-secret", `{"hostname":"asset-a","os":"linux","arch":"arm64","cpuCount":0}`, http.StatusBadRequest)
	var count int
	if err := db.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind='" + store.LegacyTablePrefix + "node_asset_inventory'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid reports wrote %d records (%v)", count, err)
	}
	var lastSeen sql.NullTime
	if err := db.QueryRow("SELECT last_seen FROM nodes WHERE id='registered-node'").Scan(&lastSeen); err != nil || lastSeen.Valid {
		t.Fatalf("invalid report changed heartbeat: %v (%v)", lastSeen, err)
	}

	report("registered-node", "fixture-node-secret", inventory, http.StatusOK)
	callRescan := func(name string, want int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, cmdb.Prefix+"/host/rescan", strings.NewReader(`["`+name+`"]`))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		var result struct {
			Status int `json:"status"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK || result.Status != want {
			t.Fatalf("asset rescan returned %d %s (%v), want %d", response.Code, response.Body.String(), err, want)
		}
	}
	callRescan("asset-a", 200)

	var arch, memory, application string
	if err := db.QueryRow("SELECT payload->>'uname',payload->>'memory_size',payload->>'appid' FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND id='asset'").
		Scan(&arch, &memory, &application); err != nil || arch != "arm64" || memory != "1048576" || application != "asset-app" {
		t.Fatalf("scanned asset: architecture=%q memory=%q application=%q (%v)", arch, memory, application, err)
	}
	if _, err := db.Exec(`UPDATE nodes SET name='asset-b',address='192.0.2.33' WHERE id='registered-node';
INSERT INTO legacy_cmdb_documents(kind,id,payload)
VALUES('cmdb_host_t','asset-b','{"id":"asset-b","appid":"asset-app","host_name":"asset-b","host_innerip":"192.0.2.33"}')`); err != nil {
		t.Fatal(err)
	}
	callRescan("asset-b", -1)
	report("registered-node", "fixture-node-secret", inventory, http.StatusOK)
	callRescan("asset-b", 200)

}
