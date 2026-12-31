package sqlstep_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/deploy/sqlstep"

	_ "github.com/lib/pq"
)

func TestTargetDSNDefaultsToVerifyFullAndKeepsTheChosenSSLMode(t *testing.T) {
	dsn, err := sqlstep.TargetDSN("jdbc:postgresql://db.example.com:5432/app?currentSchema=svc", "u", "p")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("sslmode") != "verify-full" || q.Get("search_path") != "svc" {
		t.Fatalf("unexpected DSN query: %s", u.RawQuery)
	}
	for _, mode := range []string{"disable", "require", "verify-ca", "verify-full"} {
		dsn, err := sqlstep.TargetDSN("postgres://db.example.com:5432/app?sslmode="+mode, "u", "p")
		if err != nil || !strings.Contains(dsn, "sslmode="+mode) {
			t.Fatalf("sslmode=%s: %s (%v)", mode, dsn, err)
		}
	}

	// Risky JDBC properties and unsupported sslmodes are rejected.
	for _, raw := range []string{"jdbc:postgresql://db:5432/app?socketFactory=evil", "postgres://db:5432/app?sslmode=prefer"} {
		if _, err := sqlstep.TargetDSN(raw, "u", "p"); err == nil {
			t.Fatalf("accepted %s", raw)
		}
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
	outcomes := make([]sqlstep.Result, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			o, err := sqlstep.Apply(ctx, db, sqlstep.Scope{Environment: "lab"}, step)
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
		if !o.Skipped {
			applied++
		} else {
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
	_, err = sqlstep.Apply(ctx, db, sqlstep.Scope{Environment: "lab"}, sqlstep.Step{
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
	_, err = sqlstep.Apply(ctx, db, sqlstep.Scope{Environment: "lab"}, sqlstep.Step{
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
		if err := sqlstep.ValidateScript("SELECT 1;" + bad); !errors.Is(err, sqlstep.ErrTransactionControl) {
			t.Fatalf("expected ErrTransactionControl for %q, got %v", bad, err)
		}
	}
	for _, okStmt := range []string{
		"DO $$ BEGIN PERFORM 1; END $$",
		"CREATE TABLE t_begin_test (id int)",
		"/* leading */ INSERT INTO t VALUES (1)",
	} {
		if err := sqlstep.ValidateScript(okStmt); err != nil {
			t.Fatalf("unexpected rejection for %q: %v", okStmt, err)
		}
	}

	if sqlstep.HasParentPathSegment("v1..2.sql") {
		t.Fatal("dots within a filename are not a parent segment")
	}
	for _, path := range []string{"../secret.sql", "sub/../secret.sql", `sub\..\secret.sql`} {
		if !sqlstep.HasParentPathSegment(path) {
			t.Fatalf("missing parent path: %s", path)
		}
	}
}

// One physical database, two environments, two products and two services.
func TestProductSQLVersionScopePostgres(t *testing.T) {
	db := openIsolatedSchema(t)
	ctx := t.Context()
	if _, err := db.Exec(`CREATE TABLE audit_rows(tag text)`); err != nil {
		t.Fatal(err)
	}
	owners := []sqlstep.Scope{
		{Environment: "lab", Product: "erp", Service: "orders"},
		{Environment: "lab", Product: "crm", Service: "orders"},
		{Environment: "lab", Product: "erp", Service: "users"},
		{Environment: "prod", Product: "erp", Service: "orders"},
		{Environment: "lab"},
	}
	v1 := sqlstep.Step{Version: "1.0", Script: `INSERT INTO audit_rows VALUES ('all')`}
	v2 := sqlstep.Step{Version: "2.0", Script: `INSERT INTO audit_rows VALUES ('one'); SET LOCAL search_path TO pg_catalog`}
	var from, keep sqlstep.AppliedVersion
	for _, owner := range owners {
		first, err := sqlstep.Apply(ctx, db, owner, v1)
		if err != nil || first.Skipped || first.RowsAffected != 1 {
			t.Fatalf("first %+v: %+v %v", owner, first, err)
		}
		again, err := sqlstep.Apply(ctx, db, owner, v1)
		if err != nil || !again.Skipped || again.Digest != first.Digest {
			t.Fatalf("repeat: %+v %v", again, err)
		}
		keep = sqlstep.AppliedVersion{Version: v1.Version, Digest: first.Digest}
		update, err := sqlstep.Apply(ctx, db, owner, v2)
		if err != nil || update.Skipped || update.Statements != 2 {
			t.Fatalf("update: %+v %v", update, err)
		}
		from = sqlstep.AppliedVersion{Version: v2.Version, Digest: update.Digest}
	}
	check := func(rows, versions int) {
		t.Helper()
		var gotRows, gotVersions int
		if err := db.QueryRow(`SELECT count(*),(SELECT count(*) FROM hiops_sql_versions WHERE sql_version='2.0')
 FROM audit_rows`).Scan(&gotRows, &gotVersions); err != nil || gotRows != rows || gotVersions != versions {
			t.Fatalf("rows=%d v2=%d %v", gotRows, gotVersions, err)
		}
	}
	check(10, 5)
	owner := owners[0]
	if _, err := sqlstep.Apply(ctx, db, owner, sqlstep.Step{Version: "1.0", Script: "SELECT 1"}); !errors.Is(err, sqlstep.ErrDigestChanged) {
		t.Fatal(err)
	}
	bad := []sqlstep.Undo{{From: from, Script: `DELETE FROM audit_rows; COMMIT`}}
	if _, err := sqlstep.Rollback(ctx, db, owner, bad, keep); !errors.Is(err, sqlstep.ErrTransactionControl) {
		t.Fatal(err)
	}
	check(10, 5)
	undo := []sqlstep.Undo{{From: from, Script: `INSERT INTO audit_rows VALUES ('rollback')`}}
	if _, err := sqlstep.Rollback(ctx, db, owner, undo, keep); err != nil {
		t.Fatal(err)
	}
	check(11, 4)
	for _, other := range owners[1:] {
		if r, err := sqlstep.Apply(ctx, db, other, v2); err != nil || !r.Skipped {
			t.Fatalf("unrelated version was removed: %+v %+v %v", other, r, err)
		}
	}
	if r, err := sqlstep.Apply(ctx, db, owner, v2); err != nil || r.Skipped {
		t.Fatalf("upgrade after rollback: %+v %v", r, err)
	}
	check(12, 5)
}
