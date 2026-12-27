package app_test

import (
	"database/sql"
	"os"
	"strings"
	"sync"
	"testing"

	"hiops/internal/store"
)

// Every business table lives in the schema of its environment. The control
// schema holds none of them, and nothing keeps a name of the old releases.
func assertStorageSplit(t *testing.T, db *sql.DB, env string) {
	t.Helper()
	names := func(schema string) map[string]bool {
		rows, err := db.Query(`SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=$1 AND c.relkind IN ('r','p') AND NOT c.relispartition`, schema)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			out[name] = true
			if strings.HasPrefix(name, store.BootstrapTablePrefix) || strings.HasPrefix(name, "legacy_") || strings.HasPrefix(name, "relay_") || strings.HasSuffix(name, "_t") {
				t.Errorf("%s keeps the old table name %s", schema, name)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	var base string
	if err := db.QueryRow("SELECT current_schema()").Scan(&base); err != nil {
		t.Fatal(err)
	}
	control, business := names(base), names(env)
	for _, name := range []string{"cmdb_instances", "config_files", "deploy_stacks", "gateway_rules", "ops_jobs", "software_artifacts"} {
		if !business[name] {
			t.Errorf("%s has no table %s", env, name)
		}
	}
	for name := range business {
		if control[name] {
			t.Errorf("control schema holds the environment table %s", name)
		}
	}
}

func TestFreshInstallStorageAtStartup(t *testing.T) {
	// A cold-start failure must also roll back the schema changes.
	fresh := environmentTestDB(t)
	if _, err := New(t.Context(), fresh, Options{}); err == nil {
		t.Fatal("cold startup without credentials unexpectedly succeeded")
	}
	var clean bool
	if err := fresh.QueryRow("SELECT to_regclass('store_schema_versions') IS NULL AND to_regclass('relay_schema_versions') IS NULL").Scan(&clean); err != nil || !clean {
		t.Fatalf("failed startup leaked database changes: %v", err)
	}
	var workers sync.WaitGroup
	var servers [2]*Server
	var outcomes [2]error
	for i := range servers {
		workers.Go(func() {
			servers[i], outcomes[i] = New(t.Context(), fresh, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
		})
	}
	workers.Wait()
	for i, err := range outcomes {
		if err != nil {
			t.Fatal(err)
		}
		srv := servers[i]
		t.Cleanup(func() { closeProjectionScopes(srv) })
	}
	var n int
	if err := fresh.QueryRow("SELECT count(*) FROM iam_users WHERE id='initial-admin'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("cold startup initialized administrator %d times: %v", n, err)
	}
	var freshMainNS string
	if err := fresh.QueryRow("SELECT namespace FROM env_storages WHERE environment_id='main'").Scan(&freshMainNS); err != nil || !strings.HasPrefix(freshMainNS, store.EnvSchemaPrefix) {
		t.Fatalf("fresh install did not register main env schema: %q %v", freshMainNS, err)
	}
	assertStorageSplit(t, fresh, freshMainNS)
	freshMainDB := mainEnvDB(t, servers[0])
	for _, table := range []string{"config_labels", "config_items", "config_master_data", "gateway_upstreams", "gateway_rules", "gateway_calls", "gateway_rate_counters", "config_files"} {
		query := "SELECT count(*) FROM " + table
		if table == "config_master_data" {
			// 资产模型初始化（K01）内置的“空闲分组”不算业务数据。
			query += " WHERE coalesce(payload->>'appId','') <> 'cmdb_system'"
		}
		var count int
		if err := freshMainDB.QueryRow(query).Scan(&count); err != nil || count != 0 {
			t.Fatalf("startup of %s created %d business rows: %v", table, count, err)
		}
	}
	// 启动时为每个环境初始化资产模型（K01）：默认环境已有且只有一个内置“空闲分组”。
	var idleGroups int
	if err := freshMainDB.QueryRow("SELECT count(*) FROM config_master_data WHERE payload->>'appId'='cmdb_system' AND payload->'sourceObj'->>'data'='free_group'").Scan(&idleGroups); err != nil || idleGroups != 1 {
		t.Fatalf("startup seeded %d idle groups in main environment: %v", idleGroups, err)
	}
}
