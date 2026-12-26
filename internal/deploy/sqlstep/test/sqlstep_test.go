package sqlstep_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/deploy/sqlstep"

	_ "github.com/lib/pq"
)

func TestTargetDSNDefaultsToVerifyFullAndWarnsOnWeakSSLMode(t *testing.T) {
	dsn, warnings, err := sqlstep.TargetDSN("jdbc:postgresql://db.example.com:5432/app?currentSchema=svc", "u", "p", "/etc/ssl/ca.pem")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no warnings for default verify-full, got %v", warnings)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("sslmode") != "verify-full" || q.Get("sslrootcert") != "/etc/ssl/ca.pem" || q.Get("search_path") != "svc" {
		t.Fatalf("unexpected DSN query: %s", u.RawQuery)
	}

	// Explicit weaker sslmodes are kept with clear warnings.
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"disable", "明文"},
		{"require", "不校验证书"},
		{"verify-ca", "不校验主机名"},
	} {
		dsn2, warns, err := sqlstep.TargetDSN("postgres://db.example.com:5432/app?sslmode="+tc.mode, "u", "p", "")
		if err != nil {
			t.Fatalf("sslmode=%s unexpected err: %v", tc.mode, err)
		}
		if !strings.Contains(dsn2, "sslmode="+tc.mode) {
			t.Fatalf("expected sslmode=%s preserved in %s", tc.mode, dsn2)
		}
		if len(warns) == 0 || !strings.Contains(warns[0], tc.want) {
			t.Fatalf("expected warning containing %q for sslmode=%s, got %v", tc.want, tc.mode, warns)
		}
	}

	// Risky JDBC properties and unsupported sslmodes are rejected.
	if _, _, err := sqlstep.TargetDSN("jdbc:postgresql://db:5432/app?socketFactory=evil", "u", "p", ""); err == nil {
		t.Fatal("expected risky JDBC property rejected")
	}
	if _, _, err := sqlstep.TargetDSN("postgres://db:5432/app?sslmode=prefer", "u", "p", ""); err == nil {
		t.Fatal("expected unsupported sslmode=prefer rejected")
	}
}

func TestReadKitFileRejectsSymlinkOutsideKitRoot(t *testing.T) {
	kit := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(kit, "sql"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kit, "sql", "v1.sql"), []byte("SELECT 1;"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "outside.sql")
	if err := os.WriteFile(secret, []byte("SELECT 'escaped';"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(kit, "sql", "escape.sql")); err != nil {
		t.Fatal(err)
	}

	got, err := sqlstep.ReadKitFile(kit, "sql/v1.sql", 4<<20)
	if err != nil || string(got) != "SELECT 1;" {
		t.Fatalf("expected regular kit SQL readable, got %q err=%v", string(got), err)
	}
	if _, err := sqlstep.ReadKitFile(kit, "sql/escape.sql", 4<<20); err == nil {
		t.Fatal("expected symlink escaping kitRoot to be rejected")
	}
	if _, err := sqlstep.ReadKitFile(kit, "../outside.sql", 4<<20); err == nil {
		t.Fatal("expected parent traversal path to be rejected")
	}
}

func openIsolatedSchema(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL for isolated PostgreSQL sqlstep tests")
	}
	adminDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("sqlstep_t_%d", time.Now().UnixNano())
	if _, err := adminDB.Exec(`CREATE SCHEMA ` + schema); err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	db.SetMaxOpenConns(6)
	t.Cleanup(func() {
		db.Close()
		_, _ = adminDB.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)
		adminDB.Close()
	})
	return db
}

func TestApplyConcurrentSameVersionExecutesStrictlyOnce(t *testing.T) {
	db := openIsolatedSchema(t)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TABLE runs(id serial PRIMARY KEY, tag text NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	step := sqlstep.Step{
		Version: "v1.0.0",
		File:    "v1.sql",
		Script:  `SELECT pg_sleep(0.15); INSERT INTO runs(tag) VALUES('once');`,
	}

	var wg sync.WaitGroup
	outcomes := make([]sqlstep.Outcome, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			o, _, err := sqlstep.Apply(ctx, db, step)
			outcomes[idx], errs[idx] = o, err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d failed: %v", i, err)
		}
	}
	applied, skipped := 0, 0
	for _, o := range outcomes {
		if o == sqlstep.Applied {
			applied++
		} else if o == sqlstep.AlreadyApplied {
			skipped++
		}
	}
	if applied != 1 || skipped != 1 {
		t.Fatalf("expected exactly 1 Applied and 1 AlreadyApplied, got %+v", outcomes)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM runs`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected SQL executed strictly once, got count=%d err=%v", count, err)
	}
}

func TestApplyRespectsLockTimeoutAndStatementTimeout(t *testing.T) {
	db := openIsolatedSchema(t)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TABLE busy_tbl(id int PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}

	// Hold an ACCESS EXCLUSIVE lock on busy_tbl in another transaction.
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.Exec(`LOCK TABLE busy_tbl IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, _, err = sqlstep.Apply(ctx, db, sqlstep.Step{
		Version:     "v2.0.0",
		File:        "alter.sql",
		Script:      `ALTER TABLE busy_tbl ADD COLUMN note text`,
		LockTimeout: 200 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if !errors.Is(err, sqlstep.ErrLockTimeout) {
		t.Fatalf("expected ErrLockTimeout on locked table, got %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("expected fast lock_timeout failure, took %v", elapsed)
	}
	_ = blocker.Rollback()

	// Statement timeout must also cancel slow statements in bounded time.
	_, _, err = sqlstep.Apply(ctx, db, sqlstep.Step{
		Version:          "v2.0.1",
		File:             "slow.sql",
		Script:           `SELECT pg_sleep(5)`,
		StatementTimeout: 200 * time.Millisecond,
	})
	if !errors.Is(err, sqlstep.ErrStatementTimeout) {
		t.Fatalf("expected ErrStatementTimeout on slow statement, got %v", err)
	}
}

func TestRejectTransactionControlAndDotDotFilename(t *testing.T) {
	for _, bad := range []string{
		"BEGIN",
		"  -- comment\nCOMMIT",
		"/* block */ ROLLBACK",
		"START TRANSACTION",
		"SAVEPOINT sp1",
		"RELEASE SAVEPOINT sp1",
		"END",
		"PREPARE TRANSACTION 'tx1'",
	} {
		if err := sqlstep.RejectTransactionControlStatements([]string{"SELECT 1", bad}); !errors.Is(err, sqlstep.ErrTransactionControl) {
			t.Fatalf("expected ErrTransactionControl for %q, got %v", bad, err)
		}
	}
	for _, okStmt := range []string{
		"DO $$ BEGIN PERFORM 1; END $$",
		"CREATE TABLE t_begin_test (id int)",
		"/* leading */ INSERT INTO t VALUES (1)",
	} {
		if err := sqlstep.RejectTransactionControlStatements([]string{okStmt}); err != nil {
			t.Fatalf("unexpected rejection for %q: %v", okStmt, err)
		}
	}

	kit := t.TempDir()
	if err := os.WriteFile(filepath.Join(kit, "v1..2.sql"), []byte("SELECT 1;"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := sqlstep.ReadKitFile(kit, "v1..2.sql", 1024)
	if err != nil || string(data) != "SELECT 1;" {
		t.Fatalf("expected filename v1..2.sql to be allowed, got data=%q err=%v", string(data), err)
	}
	for _, badPath := range []string{"../secret.sql", "sub/../secret.sql", `sub\..\secret.sql`} {
		if _, err := sqlstep.ReadKitFile(kit, badPath, 1024); err == nil {
			t.Fatalf("expected parent traversal path %q to be rejected", badPath)
		}
	}
}
