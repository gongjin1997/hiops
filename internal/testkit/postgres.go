// Package testkit holds helpers shared by the tests of several packages.
// Only test files may import it; tools/layoutcheck enforces that.
package testkit

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"

	_ "github.com/lib/pq"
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
