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

	"hiops/internal/artifact"
	"hiops/internal/audit"
	"hiops/internal/environment/library"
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

// Environment 初始化只有 main 的测试现场。
func Environment(t testing.TB) *sql.DB {
	t.Helper()
	db := Platform(t)
	AddEnvironment(t, db, "main")
	return db
}

// AddEnvironment registers an environment on the same database.
func AddEnvironment(t testing.TB, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.Exec("INSERT INTO env_environments(id,name) VALUES($1,$1)", id); err != nil {
		t.Fatal(err)
	}
}

// RequireForeignKeyViolation 尝试写入不匹配的引用并回滚，避免一次意外成功改变下一条用例的数据。
func RequireForeignKeyViolation(t testing.TB, db *sql.DB, query string) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(t.Context(), query)
	var pg *pq.Error
	if !errors.As(err, &pg) || pg.Code != "23503" {
		t.Fatalf("expected foreign key violation for %s, got %v", query, err)
	}
}

// ExecEnv 用同一环境编号 $1 在事务中准备多条测试数据。
func ExecEnv(t testing.TB, db *sql.DB, env string, statements ...string) {
	t.Helper()
	InTx(t, db, func(tx *sql.Tx) error {
		for _, stmt := range statements {
			if _, err := tx.ExecContext(t.Context(), stmt, env); err != nil {
				return err
			}
		}
		return nil
	})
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
	if err := store.Write(t.Context(), db, action); err != nil {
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

// SeedHost 直接在环境的主机台账里登记一台使用中的主机，返回编号。
func SeedHost(t testing.TB, db *sql.DB, env, name, address string) string {
	t.Helper()
	id := store.UID()
	if _, err := db.Exec(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES($1,$2,$3,$4,'active')`, env, id, name, address); err != nil {
		t.Fatal(err)
	}
	return id
}

// SaveVersionFile publishes a real platform file in the same transaction
// as the fixture's reference. The returned ID is for integrity checks.
func SaveVersionFile(t testing.TB, db *sql.DB, version, service, kind, path, content string) string {
	t.Helper()
	owner := artifact.Owner{Actor: "test", Purpose: "product-version"}
	file, err := (artifact.Store{DB: db}).Stage(t.Context(), owner, strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	InTx(t, db, func(tx *sql.Tx) error {
		if _, err := artifact.Publish(t.Context(), tx, owner, file.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(t.Context(), `INSERT INTO delivery_version_files(id,version_id,service_name,kind,rel_path,file_id)
  VALUES($1,$2,$3,$4,$5,$6)`, store.UID(), version, service, kind, path, file.ID)
		return err
	})
	return file.ID
}

// SaveDeliveryFile writes one file to an environment.
func SaveDeliveryFile(t testing.TB, db *sql.DB, env, key, content string) {
	t.Helper()
	file, err := (artifact.Store{DB: db}).Stage(t.Context(), artifact.Owner{Env: env, Actor: "test", Purpose: library.Purpose}, strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	InTx(t, db, func(tx *sql.Tx) error {
		return library.Save(t.Context(), tx, env, "test", key, file.ID)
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

// StateDigest compares all rows, including other environments, before and after a rejected change.
// Table names and optional WHERE clauses are constants supplied by the test.
func StateDigest(t testing.TB, db *sql.DB, tables ...string) string {
	t.Helper()
	var result strings.Builder
	for _, table := range tables {
		var digest string
		if err := db.QueryRowContext(t.Context(), `SELECT md5(coalesce(string_agg(row_to_json(r)::text,',' ORDER BY row_to_json(r)::text),'')) FROM (SELECT * FROM `+table+`) r`).Scan(&digest); err != nil {
			t.Fatal(table, err)
		}
		result.WriteString(digest)
	}
	return result.String()
}
