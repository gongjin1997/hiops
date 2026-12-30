// Package testkit holds helpers shared by the tests of several packages.
// Only test files may import it; tools/layoutcheck enforces that.
package testkit

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/delivery/library"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/schema"
	"hiops/internal/store"
)

// DatabaseEnv names the variable that points tests at a PostgreSQL server.
const DatabaseEnv = "HIOPS_TEST_DATABASE_URL"

// Postgres returns a connection pool whose connections all use a schema
// created for this test, dropped when the test ends. It skips the test when
// DatabaseEnv is not set.
func Postgres(t testing.TB) *sql.DB {
	t.Helper()
	return open(t, PostgresDSN(t))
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
	name := "test_" + hex.EncodeToString(random[:])
	if _, err := admin.Exec("CREATE SCHEMA " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := DropEnvironmentSchemas(admin, name); err != nil {
			t.Error(err)
		}
		if _, err := admin.Exec("DROP SCHEMA " + name + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	return withSearchPath(t, dsn, name)
}

// Platform is Postgres with the platform tables in place.
func Platform(t testing.TB) *sql.DB {
	t.Helper()
	db, _ := PlatformDSN(t)
	return db
}

// PlatformDSN is Platform for tests that also open connections of their own.
func PlatformDSN(t testing.TB) (*sql.DB, string) {
	t.Helper()
	dsn := PostgresDSN(t)
	db := open(t, dsn)
	InTx(t, db, func(tx *sql.Tx) error {
		if err := schema.Create(t.Context(), tx); err != nil {
			return err
		}
		return audit.EnsureUpcomingAuditPartitions(t.Context(), tx, time.Now())
	})
	return db, dsn
}

func open(t testing.TB, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// Environment is Platform with one environment, "main". Its connections see
// the tables of that environment and the platform tables, as at run time.
func Environment(t testing.TB) *sql.DB {
	t.Helper()
	return AddEnvironment(t, Platform(t), "main")
}

// AddEnvironment registers the environment id on a Platform database and
// returns a pool on its tables.
func AddEnvironment(t testing.TB, platform *sql.DB, id string) *sql.DB {
	t.Helper()
	var base string
	if err := platform.QueryRow("SELECT current_schema()").Scan(&base); err != nil {
		t.Fatal(err)
	}
	InTx(t, platform, func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO env_environments(id,name) VALUES($1,$1)", id); err != nil {
			return err
		}
		return schema.CreateEnvironment(t.Context(), tx, id)
	})
	return open(t, withSearchPath(t, os.Getenv(DatabaseEnv), store.EnvironmentNamespace(base, id)+","+base))
}

// WaitBlockedWriter waits for a competing request to be blocked by this transaction.
func WaitBlockedWriter(ctx context.Context, tx *sql.Tx, done <-chan struct{}) error {
	for {
		var waiting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			return nil
		}
		select {
		case <-done:
			return sql.ErrNoRows
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// InTx commits a test fixture in one transaction or fails the test.
func InTx(t testing.TB, db *sql.DB, action func(*sql.Tx) error) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := action(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func withSearchPath(t testing.TB, dsn, path string) string {
	t.Helper()
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return dsn + " search_path=" + path
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", path)
	u.RawQuery = q.Encode()
	return u.String()
}

// AddUser adds an active account with a level in one environment.
func AddUser(t testing.TB, db *sql.DB, id, env string, level perm.Level) {
	t.Helper()
	addAccount(t, db, id, false)
	InTx(t, db, func(tx *sql.Tx) error { return iam.SetUserEnvLevelTx(t.Context(), tx, env, id, level) })
}

// AddAdmin adds an active platform administrator.
func AddAdmin(t testing.TB, db *sql.DB, id string) {
	t.Helper()
	addAccount(t, db, id, true)
}

func addAccount(t testing.TB, db *sql.DB, id string, admin bool) {
	t.Helper()
	if _, err := db.Exec("INSERT INTO iam_users(id,username,name,password_hash,is_admin) VALUES($1,$1,$1,'unused',$2)", id, admin); err != nil {
		t.Fatal(err)
	}
}

// DropEnvironmentSchemas drops the environment schemas registered in the
// env_storages table of the test schema name. app.New and every created
// environment add one beside the test schema, so dropping only the test
// schema leaves them behind: the database grows by tens of megabytes per
// test and later tests in it get slower. Call it before dropping schema.
func DropEnvironmentSchemas(admin *sql.DB, name string) error {
	rows, err := admin.Query(`SELECT namespace FROM ` + pq.QuoteIdentifier(name) + `.env_storages`)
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

// SeedHost 直接在环境的主机台账里登记一台使用中的主机，返回编号。
func SeedHost(t testing.TB, db *sql.DB, name, address string) string {
	t.Helper()
	id := store.UID()
	if _, err := db.Exec(`INSERT INTO cmdb_hosts(id,name,address,lifecycle) VALUES($1,$2,$3,'active')`, id, name, address); err != nil {
		t.Fatal(err)
	}
	return id
}

// SaveDeliveryFile puts a file into the delivery library of the environment db belongs to.
func SaveDeliveryFile(t testing.TB, db *sql.DB, key, content string) {
	t.Helper()
	InTx(t, db, func(tx *sql.Tx) error {
		return library.Save(t.Context(), tx, "test", key, strings.NewReader(content), int64(len(content)))
	})
}

// SkipWrite makes the test database skip a write until the returned function runs.
// Use only SQL literals from the test. Predicates restrict the omitted rows.
func SkipWrite(t *testing.T, db *sql.DB, event, table string, predicates ...string) func() {
	t.Helper()
	when := strings.Join(predicates, ") AND (")
	if when != "" {
		when = " WHEN ((" + when + "))"
	}
	if _, err := db.ExecContext(t.Context(), `CREATE FUNCTION skip_test_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER skip_test_write BEFORE `+event+` ON `+table+` FOR EACH ROW`+when+` EXECUTE FUNCTION skip_test_write()`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), `DROP TRIGGER skip_test_write ON `+table+`; DROP FUNCTION skip_test_write()`); err != nil {
			t.Fatal(err)
		}
	}
}
