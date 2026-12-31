package app_test

import (
	"os"
	"sync"
	"testing"
)

func TestFreshInstallStorageAtStartup(t *testing.T) {
	// A cold-start failure must also roll back the schema changes.
	fresh := environmentTestDB(t)
	if _, err := New(t.Context(), fresh, Options{}); err == nil {
		t.Fatal("cold startup without credentials unexpectedly succeeded")
	}
	var clean bool
	if err := fresh.QueryRow("SELECT to_regclass('schema_version') IS NULL").Scan(&clean); err != nil || !clean {
		t.Fatalf("failed startup leaked database changes: %v", err)
	}
	var workers sync.WaitGroup
	var outcomes [2]error
	for i := range outcomes {
		workers.Go(func() {
			_, outcomes[i] = New(t.Context(), fresh, Options{AdminPassword: testEnvironmentPassword, DSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
		})
	}
	workers.Wait()
	for _, err := range outcomes {
		if err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := fresh.QueryRow("SELECT count(*) FROM iam_users WHERE id='initial-admin'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("cold startup initialized administrator %d times: %v", n, err)
	}
	for _, table := range []string{"cmdb_hosts", "cmdb_processes", "cmdb_dynamic_groups", "config_labels", "config_items", "config_master_data", "gateway_upstreams", "gateway_rules", "gateway_calls", "gateway_rate_counters", "config_files"} {
		var count int
		if err := fresh.QueryRow("SELECT count(*) FROM " + table + " WHERE environment_id='main'").Scan(&count); err != nil || count != 0 {
			t.Fatalf("startup of %s created %d business rows: %v", table, count, err)
		}
	}
}

func TestEnvironmentCreationUsesSharedTablesPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	tables := func() string {
		t.Helper()
		var ids string
		if err := s.DB.QueryRowContext(t.Context(), `SELECT string_agg(oid::text,',' ORDER BY oid)
  FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind IN ('r','p')`).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	before := tables()
	for _, name := range []string{"staging-a", "staging-b"} {
		id := createProjectionEnvironment(t, h, admin, name)
		// Filter by the transaction that created this row so parallel tests
		// initializing their own databases cannot affect the assertion.
		var namespaces, relations int
		if err := s.DB.QueryRowContext(t.Context(), `SELECT
   (SELECT count(*) FROM pg_namespace n WHERE n.xmin=e.xmin),
   (SELECT count(*) FROM pg_class c WHERE c.xmin=e.xmin AND c.relkind IN ('r','p'))
  FROM env_environments e WHERE e.id=$1`, id).Scan(&namespaces, &relations); err != nil || namespaces != 0 || relations != 0 || tables() != before {
			t.Fatalf("%s created %d schemas, %d tables: %v", name, namespaces, relations, err)
		}
		identityRequest(t, h, "POST", testNativeAPI+"/environments/"+id+"/master-data", map[string]string{"name": name, "code": "shared"}, admin, 201, nil)
	}
	var count int
	if err := s.DB.QueryRowContext(t.Context(), "SELECT count(DISTINCT environment_id) FROM config_master_data WHERE code='shared'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected rows in two environments in the same table: %d %v", count, err)
	}
}
