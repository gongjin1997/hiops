package legacysystem

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"liveops/internal/legacycmdb"
	"liveops/internal/legacyobject"
)

func TestRefreshMasterInventoryPostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	ctx := t.Context()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("master_refresh_it_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := address.Query()
	query.Set("search_path", schema)
	address.RawQuery = query.Encode()
	db, err := sql.Open("postgres", address.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(MasterConfigSchema); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int64
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var received map[string]string
		if r.Method != http.MethodPost || r.URL.Path != "/login" ||
			r.Header.Get("requstIp") != "192.0.2.14" || json.NewDecoder(r.Body).Decode(&received) != nil ||
			received["username"] != "fixture-user" || received["password"] != "fixture-password" || received["eauth"] != "pam" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer remote.Close()
	key := strings.Repeat("a5", 32)
	sealed, err := legacyobject.SealCredential(key, "master/fixture-env/1", "fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO liveops_master_configs
		(endpoint,address,username,secret,properties,creator,updater,state)
		VALUES($1,'192.0.2.14','fixture-user',$2,'{}','test','test','source'),
		($1,'192.0.2.15','another-user','unreadable','{}','test','test','fail')`, remote.URL, sealed); err != nil {
		t.Fatal(err)
	}
	if err := RefreshMasterInventory(ctx, db, "foreign-env", key); err == nil || requests.Load() != 0 {
		t.Fatalf("foreign environment accessed credential, error=%v calls=%d", err, requests.Load())
	}
	mux := http.NewServeMux()
	legacycmdb.Register(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if legacycmdb.RequiresAdmin(r) && r.Header.Get("Fixture-Role") != "admin" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			r.SetPathValue("project", "fixture-env")
			next.ServeHTTP(w, r)
		})
	}, legacycmdb.Options{RefreshMasters: func(ctx context.Context, scope string) error {
		return RefreshMasterInventory(ctx, db, scope, key)
	}})
	check := func(method, role string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, legacycmdb.Prefix+"/saltmaster/refresh", nil)
		request.Header.Set("Fixture-Role", role)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s status %d, expected %d", method, role, response.Code, status)
		}
		return response
	}
	check(http.MethodGet, "operator", http.StatusForbidden)
	check(http.MethodHead, "admin", http.StatusOK)
	if requests.Load() != 0 {
		t.Fatalf("unexpected probe via restricted or metadata-only request: %d", requests.Load())
	}
	response := check(http.MethodGet, "admin", http.StatusOK)
	if !strings.Contains(response.Body.String(), `"status":200`) || strings.Contains(response.Body.String(), "fixture-password") {
		t.Fatalf("legacy master refresh response %q", response.Body.String())
	}
	var state string
	var stored []byte
	if err := db.QueryRow("SELECT state,secret FROM liveops_master_configs WHERE id=1").Scan(&state, &stored); err != nil ||
		requests.Load() != 0 || state != "source" || !bytes.Equal(stored, sealed) || bytes.Contains(stored, []byte("fixture-password")) {
		t.Fatalf("CMDB refresh must only read its source directory, state=%q calls=%d error=%v", state, requests.Load(), err)
	}
	manager := Service{db: db, configKey: key}
	_, err = manager.masterOperation(httptest.NewRequest("POST", MasterConfigPath+"/scanMaster", nil),
		Viewer{ID: "admin", Role: "admin", Environment: "fixture-env"}, jsonMap{"id": "1"}, "/scanMaster")
	if err != nil || requests.Load() != 1 {
		t.Fatalf("explicit system health check failed, calls=%d error=%v", requests.Load(), err)
	}
	if err := db.QueryRow("SELECT state FROM liveops_master_configs WHERE id=1").Scan(&state); err != nil || state != "ok" {
		t.Fatal(state, err)
	}
	if err := RefreshMasterInventory(ctx, db, "foreign-env", key); err != nil || requests.Load() != 1 {
		t.Fatalf("non-source records should not be opened, calls=%d error=%v", requests.Load(), err)
	}
}
