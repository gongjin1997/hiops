// Package testkit holds helpers shared by the tests of several packages.
// Only test files may import it; tools/layoutcheck enforces that.
package testkit

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/lib/pq"
)

// DatabaseEnv names the variable that points tests at a PostgreSQL server.
const DatabaseEnv = "HIOPS_TEST_DATABASE_URL"

// Postgres returns a connection pool whose connections all use a schema
// created for this test, dropped when the test ends. It skips the test when
// DatabaseEnv is not set.
func Postgres(t testing.TB) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", PostgresDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// PostgresDSN creates the test's schema like Postgres and returns a DSN
// whose connections use it, for tests that need connections of their own.
func PostgresDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv(DatabaseEnv)
	if dsn == "" {
		t.Skip("set " + DatabaseEnv + " to run PostgreSQL tests")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "test_" + hex.EncodeToString(random[:])
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := DropEnvironmentSchemas(admin, schema); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return dsn + " search_path=" + schema
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// DropEnvironmentSchemas drops the environment schemas registered in the
// env_storages table of the given test schema. app.New and every created
// environment add one beside the test schema, so dropping only the test
// schema leaves them behind: the database grows by tens of megabytes per
// test and later tests in it get slower. Call it before dropping schema.
func DropEnvironmentSchemas(admin *sql.DB, schema string) error {
	rows, err := admin.Query(`SELECT namespace FROM ` + pq.QuoteIdentifier(schema) + `.env_storages`)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && (pqErr.Code == "42P01" || pqErr.Code == "3F000") {
		return nil // the test never created the control tables
	}
	if err != nil {
		return err
	}
	var namespaces []string
	for rows.Next() {
		var ns string
		if err := rows.Scan(&ns); err != nil {
			_ = rows.Close()
			return err
		}
		if strings.HasPrefix(ns, "env_") || strings.Contains(ns, "_env_") {
			namespaces = append(namespaces, ns)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ns := range namespaces {
		if _, err := admin.Exec("DROP SCHEMA IF EXISTS " + pq.QuoteIdentifier(ns) + " CASCADE"); err != nil {
			return err
		}
	}
	return nil
}

// SeedHost registers one host asset straight in an environment's CMDB tables and
// returns its id. extra adds or overrides payload fields such as pip.
func SeedHost(t testing.TB, db *sql.DB, app, name, address string, extra map[string]any) string {
	t.Helper()
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(raw[:])
	payload := map[string]any{
		"id": id, "appid": app, "host_name": name, "host_innerip": address,
		"lifecycle_status": "active", "channel_type": "none", "revision": 1,
	}
	maps.Copy(payload, extra)
	doc, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t',$1,$2)`, id, string(doc)); err != nil {
		t.Fatal(err)
	}
	return id
}
