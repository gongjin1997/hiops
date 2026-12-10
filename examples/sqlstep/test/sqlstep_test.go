package sqlstep_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/examples/sqlstep"
	"hiops/internal/testkit"
)

func TestTargetDSN(t *testing.T) {
	dsn, warnings, err := sqlstep.TargetDSN("jdbc:postgresql://db.example:5432/orders", "app", "p@ss", "/etc/hiops/target-ca.pem")
	if err != nil || len(warnings) != 0 {
		t.Fatalf("TargetDSN = %v, %v", warnings, err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("sslmode") != "verify-full" || q.Get("sslrootcert") != "/etc/hiops/target-ca.pem" || u.User.Username() != "app" {
		t.Fatalf("dsn %s: want verify-full with the CA file and the step's account", dsn)
	}
	for mode, warn := range map[string]bool{"verify-full": false, "verify-ca": true, "require": true, "disable": true} {
		_, warnings, err := sqlstep.TargetDSN("postgres://db.example/orders?sslmode="+mode, "", "", "")
		if err != nil || (len(warnings) > 0) != warn {
			t.Errorf("sslmode=%s: warnings %v, err %v; want warning=%v", mode, warnings, err, warn)
		}
	}
	for _, raw := range []string{"mysql://db/x", "postgres://db.example/orders?sslmode=prefer", "postgres:///nohost"} {
		if _, _, err := sqlstep.TargetDSN(raw, "", "", ""); err == nil {
			t.Errorf("TargetDSN(%q) succeeded", raw)
		}
	}
}

func count(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestConcurrentRunsExecuteOnce(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(`CREATE TABLE runs (n int)`); err != nil {
		t.Fatal(err)
	}
	step := sqlstep.Step{Version: "1.0.0", File: "001.sql", Script: `INSERT INTO runs VALUES (1); SELECT pg_sleep(0.3);`}
	var wg sync.WaitGroup
	outcomes := make([]sqlstep.Outcome, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() { outcomes[i], errs[i] = sqlstep.Apply(t.Context(), db, step) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if outcomes[0]+outcomes[1] != sqlstep.Applied+sqlstep.AlreadyApplied {
		t.Fatalf("outcomes = %v, want one Applied and one AlreadyApplied", outcomes)
	}
	if n := count(t, db, `SELECT count(*) FROM runs`); n != 1 {
		t.Fatalf("script ran %d times, want once", n)
	}
}

func TestDigestChangeNeedsForce(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	first := sqlstep.Step{Version: "2.0.0", File: "002.sql", Script: `CREATE TABLE t2 (id int);`}
	if out, err := sqlstep.Apply(ctx, db, first); err != nil || out != sqlstep.Applied {
		t.Fatalf("first run = %v, %v", out, err)
	}
	changed := first
	changed.Script = `CREATE TABLE IF NOT EXISTS t2 (id int); ALTER TABLE t2 ADD COLUMN name text;`
	if _, err := sqlstep.Apply(ctx, db, changed); !errors.Is(err, sqlstep.ErrDigestChanged) {
		t.Fatalf("changed script = %v, want ErrDigestChanged", err)
	}
	changed.Force = true
	if out, err := sqlstep.Apply(ctx, db, changed); err != nil || out != sqlstep.Applied {
		t.Fatalf("forced run = %v, %v", out, err)
	}
	var kind string
	if err := db.QueryRow(`SELECT execute_type FROM hiops_sql_versions WHERE sql_version='2.0.0'`).Scan(&kind); err != nil || kind != "force" {
		t.Fatalf("recorded execute_type = %q, %v; want force", kind, err)
	}
}

func TestLockedTableFailsInBoundedTime(t *testing.T) {
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE orders (id int)`); err != nil {
		t.Fatal(err)
	}
	holder, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if _, err := holder.Exec(`LOCK TABLE orders IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, err = sqlstep.Apply(t.Context(), db, sqlstep.Step{
		Version: "3.0.0", File: "003.sql", Script: `ALTER TABLE orders ADD COLUMN note text;`,
		LockTimeout: 300 * time.Millisecond,
	})
	if !errors.Is(err, sqlstep.ErrLockTimeout) {
		t.Fatalf("Apply on a locked table = %v, want ErrLockTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("failed after %v, want about the lock timeout", elapsed)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	// The whole step rolled back, the version table with it.
	if n := count(t, db, `SELECT count(*) FROM pg_class WHERE relname='hiops_sql_versions' AND relnamespace=current_schema()::regnamespace`); n != 0 {
		t.Fatal("a failed step left its version table behind")
	}

	_, err = sqlstep.Apply(context.Background(), db, sqlstep.Step{
		Version: "3.0.1", File: "004.sql", Script: `SELECT pg_sleep(5);`, StatementTimeout: 300 * time.Millisecond,
	})
	if !errors.Is(err, sqlstep.ErrStatementTimeout) {
		t.Fatalf("slow statement = %v, want ErrStatementTimeout", err)
	}
}

func TestPendingOldVersionTableIsRenamed(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	if _, err := db.Exec(`CREATE TABLE old_versions (sql_version text PRIMARY KEY, file_name text NOT NULL DEFAULT '',
 shasum text NOT NULL DEFAULT '', execute_type text NOT NULL DEFAULT '', execute_date text NOT NULL DEFAULT '');
INSERT INTO old_versions (sql_version, shasum) VALUES ('0.9.0', encode(sha256('SELECT 1;'), 'hex'))`); err != nil {
		t.Fatal(err)
	}
	step := sqlstep.Step{Version: "0.9.0", File: "000.sql", Script: `SELECT 1;`, PendingRenames: []string{"absent_versions", "old_versions"}}
	if out, err := sqlstep.Apply(ctx, db, step); err != nil || out != sqlstep.AlreadyApplied {
		t.Fatalf("Apply = %v, %v; want the history of the old table honoured", out, err)
	}
	if n := count(t, db, `SELECT count(*) FROM pg_class WHERE relname='old_versions' AND relnamespace=current_schema()::regnamespace`); n != 0 {
		t.Fatal("old version table still there")
	}
	if n := count(t, db, `SELECT count(*) FROM hiops_sql_versions`); n != 1 {
		t.Fatalf("renamed table has %d rows, want 1", n)
	}
	if _, err := sqlstep.Apply(ctx, db, sqlstep.Step{Version: "x", Script: "SELECT 1", VersionTable: "v; DROP TABLE runs"}); err == nil {
		t.Fatal("an unsafe table name was accepted")
	}
}

func TestReadScriptStaysInTheKit(t *testing.T) {
	kit := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.sql")
	if err := os.WriteFile(outside, []byte("SELECT 'outside';"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(kit, "sql"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kit, "sql", "001.sql"), []byte("SELECT 1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(kit, "sql", "link.sql")); err != nil {
		t.Fatal(err)
	}
	if data, err := sqlstep.ReadScript(kit, "sql/001.sql"); err != nil || string(data) != "SELECT 1;" {
		t.Fatalf("ReadScript = %q, %v", data, err)
	}
	for _, name := range []string{"sql/link.sql", "../" + filepath.Base(filepath.Dir(outside)) + "/secret.sql", "sql"} {
		if _, err := sqlstep.ReadScript(kit, name); err == nil {
			t.Errorf("ReadScript(%q) succeeded", name)
		}
	}
	big := strings.Repeat("-", sqlstep.MaxScriptBytes+1)
	if err := os.WriteFile(filepath.Join(kit, "sql", "big.sql"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlstep.ReadScript(kit, "sql/big.sql"); err == nil {
		t.Error("oversized script accepted")
	}
}
