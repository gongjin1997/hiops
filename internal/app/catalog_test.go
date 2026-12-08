package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestCatalogToken(t *testing.T) {
	first, hash, err := catalogToken()
	if err != nil {
		t.Fatal(err)
	}
	second, secondHash, err := catalogToken()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(first))
	if len(first) != 43 || hash != hex.EncodeToString(sum[:]) || first == second || hash == secondHash {
		t.Fatal("credentials must be unique and stored as SHA-256 hex digests")
	}
}

func TestCatalogCredentialResponse(t *testing.T) {
	node := catalogNode{ID: "example-node", Environment: "staging"}
	list, err := json.Marshal(catalogItems[catalogNode]{Items: []catalogNode{node}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(list), "token") || !strings.Contains(string(list), `"lastSeen":null`) {
		t.Fatalf("unexpected list body: %s", list)
	}
	response, err := json.Marshal(catalogNodeCredential{CatalogNode: node, Token: "one-time-example"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(response), `"token":"one-time-example"`) ||
		!strings.Contains(string(response), `"id":"example-node"`) {
		t.Fatalf("credential body does not contain node and token: %s", response)
	}
}

func TestCatalogRouteRegistration(t *testing.T) {
	mux := http.NewServeMux()
	new(Server).registerCatalog(mux)
	for _, route := range []struct{ method, suffix string }{
		{"GET", "/nodes"}, {"POST", "/nodes"},
		{"POST", "/nodes/n/offline"}, {"POST", "/nodes/n/rotate"},
		{"GET", "/configs"}, {"POST", "/configs"},
		{"PUT", "/configs/c"}, {"GET", "/configs/c/versions"},
		{"GET", "/artifacts"}, {"POST", "/artifacts"},
		{"GET", "/artifacts/a/download"},
	} {
		request := httptest.NewRequest(route.method, httpx.LegacyPrefix+"/api/v1/environments/example"+route.suffix, nil)
		if _, pattern := mux.Handler(request); pattern == "" {
			t.Errorf("missing handler for %s %s", route.method, route.suffix)
		}
	}
}

func TestCatalogPostgresConstraints(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_CATALOG_DSN")
	if dsn == "" {
		t.Skip("HIOPS_TEST_CATALOG_DSN is not set")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, statement := range []string{
		"CREATE TABLE projects (id text PRIMARY KEY, name text)",
		"CREATE TABLE nodes (id text PRIMARY KEY, project_id text, name text, environment text, address text, token_hash text, last_seen timestamptz)",
		"CREATE TABLE artifacts (id text PRIMARY KEY, project_id text, name text, version text, filename text, sha256 text, body bytea)",
		"CREATE TABLE config_sets (id text PRIMARY KEY, project_id text, name text, environment text, current_version integer, UNIQUE(project_id,environment,name))",
		"CREATE TABLE config_versions (id text PRIMARY KEY, project_id text, config_id text, name text, version integer, content text, environment text)",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		for _, statement := range strings.Split(catalogSchema, ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO artifacts VALUES ('a','x','same','v1','a.bin','digest',decode('0001ff','hex')),('b','y','same','v1','b.bin','digest',decode('0001ff','hex'))"); err != nil {
		t.Fatal(err)
	}
	var body []byte
	if err := tx.QueryRowContext(ctx, "SELECT body FROM artifacts WHERE project_id=$1 AND id=$2", "x", "a").Scan(&body); err != nil || hex.EncodeToString(body) != "0001ff" {
		t.Fatalf("unexpected artifact bytes %x: %v", body, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO artifacts VALUES ('c','x','same','v1','c.bin','digest',decode('00','hex'))"); !catalogConflict(err) {
		t.Fatalf("expected same-project artifact conflict, got %v", err)
	}
}
