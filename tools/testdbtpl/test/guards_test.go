//go:build testdbtpl

package testdbtpl_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"hiops/internal/app"
	"hiops/internal/outbound"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/tools/testdbtpl"
)

func dbName(t *testing.T, d *testdbtpl.Database) string {
	t.Helper()
	var n string
	must(t, d.DB.QueryRow("SELECT current_database()").Scan(&n))
	return n
}

func exec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query)
	must(t, err)
}

func empty(t *testing.T, p *testdbtpl.Pool) *testdbtpl.Database {
	t.Helper()
	d, err := p.Empty(t.Context())
	must(t, err)
	t.Cleanup(func() { must(t, d.Close()) })
	return d
}

func clone(t *testing.T, p *testdbtpl.Pool) *testdbtpl.Database {
	t.Helper()
	d, err := p.Clone(t.Context())
	must(t, err)
	t.Cleanup(func() { must(t, d.Close()) })
	return d
}

func TestOriginalEmptyHelpers(t *testing.T) {
	p := pool(t)
	d := empty(t, p)
	t.Setenv(testkit.DatabaseEnv, d.DSN)
	// Stale or hostile template settings must not switch these helpers.
	t.Setenv("HIOPS_TEST_TEMPLATE_DB", "not_a_template")
	t.Setenv("CI_TEST_TEMPLATE_DB", "not_a_template")
	db, err := sql.Open("postgres", testkit.PostgresDSN(t))
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	for _, q := range []*sql.DB{db, testkit.Postgres(t), testkit.FreshDB(t, d.DSN)} {
		var fresh bool
		must(t, q.QueryRow(`SELECT current_schema()<>'public' AND to_regclass('store_schema_versions') IS NULL
  AND to_regclass('public.store_schema_versions') IS NULL AND
  NOT EXISTS(SELECT 1 FROM pg_database WHERE NOT datallowconn AND datdba=current_user::regrole)`).Scan(&fresh))
		if !fresh {
			t.Fatal("original helper no longer starts empty")
		}
	}
}

func TestBusinessEnvironmentOnClone(t *testing.T) {
	p := pool(t)
	d := clone(t, p)
	// Only the disposable clone is initialized as an app. No listener or dispatcher.
	t.Cleanup(func() {
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})
	srv, err := app.New(t.Context(), d.DB, app.Options{AdminPassword: store.UID(), EnvironmentDSN: d.DSN})
	must(t, err)
	t.Cleanup(func() { must(t, srv.Close()) })
	env, err := srv.OpenEnvironmentDB(t.Context(), srv.LegacyProject())
	must(t, err)
	var control, business int
	var scope string
	must(t, d.DB.QueryRow("SELECT oid FROM pg_database WHERE datname=current_database()").Scan(&control))
	must(t, env.QueryRow(`SELECT oid,current_schema() FROM pg_database WHERE datname=current_database()
 AND to_regclass('config_items') IS NOT NULL AND to_regclass('env_storages') IS NOT NULL`).Scan(&business, &scope))
	if control != business || !strings.HasPrefix(scope, store.EnvSchemaPrefix) {
		t.Fatal("environment outside control database")
	}
	var schemaVersion int
	must(t, d.DB.QueryRow("SELECT schema_version FROM env_storages WHERE namespace=$1", scope).Scan(&schemaVersion))
	m, err := testdbtpl.CheckManifest(manifest(t))
	must(t, err)
	if schemaVersion != m.Latest {
		t.Fatal("environment version mismatch")
	}
	clean := clone(t, p)
	var pristine bool
	must(t, clean.DB.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM env_storages) AND NOT EXISTS(SELECT 1 FROM iam_users)").Scan(&pristine))
	if !pristine {
		t.Fatal("app bootstrap leaked into the template")
	}
	t.Logf("business=%d environment=%d environment schema version=%d next clone unseeded", control, business, schemaVersion)
}

func TestLockDeadlineAndFailedBuild(t *testing.T) {
	p := pool(t)
	blank := empty(t, p)
	ctl := admin(t, blank)
	c, err := ctl.Conn(t.Context())
	must(t, err)
	defer c.Close()
	const key int64 = 0x54315f50473136
	var acquired bool
	must(t, c.QueryRowContext(t.Context(), "SELECT pg_try_advisory_lock($1)", key).Scan(&acquired))
	if !acquired {
		t.Fatal("test could not acquire the lock")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 230*time.Millisecond)
	defer cancel()
	if _, err = p.Clone(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock deadline: %v", err)
	}
	var unlocked bool
	must(t, c.QueryRowContext(t.Context(), "SELECT pg_advisory_unlock($1)", key).Scan(&unlocked))
	if !unlocked {
		t.Fatal("lost test lock")
	}
	// Cancel while the migration is active, after ownership has been recorded.
	ctx2, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		d, e := p.Clone(ctx2)
		if d != nil {
			e = errors.Join(e, d.Close())
		}
		done <- e
	}()
	var held, pid int
	deadline := time.Now().Add(8 * time.Second)
	for held == 0 && time.Now().Before(deadline) {
		must(t, ctl.QueryRow(`SELECT count(*),coalesce(max(pid),0) FROM pg_locks WHERE locktype='advisory' AND granted AND objsubid=1 AND ((classid::bigint<<32)+objid::bigint)=$1
 AND pid IN (SELECT pid FROM pg_stat_activity WHERE datname='postgres' AND usename=current_user)
 AND EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname LIKE '%\_building' AND usename=current_user AND xact_start IS NOT NULL)`, key).Scan(&held, &pid))
		if held == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	stop()
	if err = <-done; err == nil || held != 1 {
		t.Fatalf("did not cancel a locked build: lock=%d err=%v", held, err)
	}
	var private, locks int
	must(t, ctl.QueryRow(`SELECT (SELECT count(*) FROM pg_database WHERE datdba=current_user::regrole),
 (SELECT count(*) FROM pg_locks WHERE locktype='advisory')`).Scan(&private, &locks))
	if private != 1 || locks != 0 {
		t.Fatalf("cancelled build: owned=%d locks=%d", private, locks)
	}
	d := clone(t, p)
	must(t, d.Close())
	t.Logf("lock timeout, cancellation during ApplySchema, lock PID=%d, remaining locks=%d, clean retry passed", pid, locks)
}

func TestFrozenDigestAndCloneFailure(t *testing.T) {
	p := pool(t)
	d := clone(t, p)
	a := admin(t, d)
	var name, digest string
	must(t, a.QueryRow(`SELECT datname,shobj_description(oid,'pg_database') FROM pg_database
 WHERE datdba=current_user::regrole AND NOT datallowconn AND NOT datistemplate`).Scan(&name, &digest))
	u, err := url.Parse(d.DSN)
	must(t, err)
	u.Path = "/" + name
	frozen, err := sql.Open("postgres", u.String())
	must(t, err)
	if err = frozen.PingContext(t.Context()); err == nil {
		t.Fatal("frozen template accepted a session")
	}
	must(t, frozen.Close())
	quoted := pq.QuoteIdentifier(name)
	exec(t, a, "COMMENT ON DATABASE "+quoted+" IS 'changed'")
	if _, err = p.Clone(t.Context()); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatal("changed metadata was reused", err)
	}
	exec(t, a, "COMMENT ON DATABASE "+quoted+" IS "+pq.QuoteLiteral(digest))
	// Plant a stale ledger only in the private fixture to test post-copy checks.
	exec(t, a, "ALTER DATABASE "+quoted+" ALLOW_CONNECTIONS true")
	mutate, err := sql.Open("postgres", u.String())
	must(t, err)
	exec(t, mutate, "UPDATE store_schema_versions SET checksum='stale' WHERE version=180")
	must(t, mutate.Close())
	exec(t, a, "ALTER DATABASE "+quoted+" ALLOW_CONNECTIONS false")
	if _, err = p.Clone(t.Context()); err == nil || !strings.Contains(err.Error(), "version 180") {
		t.Fatal("invalid cloned ledger accepted", err)
	}
	var extra int
	must(t, a.QueryRow("SELECT count(*) FROM pg_database WHERE datdba=current_user::regrole AND datallowconn").Scan(&extra))
	if extra != 1 {
		t.Fatalf("failed clone leaked a database: %d", extra)
	}
}

func TestReplacementIsNotDropped(t *testing.T) {
	p := pool(t)
	d := clone(t, p)
	a := admin(t, d)
	name := dbName(t, d)
	must(t, d.DB.Close())
	q := pq.QuoteIdentifier(name)
	exec(t, a, "ALTER DATABASE "+q+" RENAME TO original_held")
	exec(t, a, "CREATE DATABASE "+q)
	if err := d.Close(); err == nil || !strings.Contains(err.Error(), "preserving") {
		t.Fatal("replaced database should report identity failure", err)
	}
	var n int
	must(t, a.QueryRow("SELECT count(*) FROM pg_database WHERE datname IN ('original_held',$1)", name).Scan(&n))
	if n != 2 {
		t.Fatal("replacement or original was dropped")
	}
	// Both are untrusted for individual deletion and disappear with this private server.
	t.Log("replaced name and original OID both preserved")
}

func TestPublishCollisionLeavesOriginalAlone(t *testing.T) {
	p := pool(t)
	blank := empty(t, p)
	a := admin(t, blank)
	run := strings.Split(dbName(t, blank), "_")[1]
	m, err := testdbtpl.CheckManifest(manifest(t))
	must(t, err)
	final := "t1_" + run + "_" + m.SHA256[:16]
	exec(t, a, "CREATE DATABASE "+pq.QuoteIdentifier(final))
	var original int
	must(t, a.QueryRow("SELECT oid FROM pg_database WHERE datname=$1", final).Scan(&original))
	if _, err = p.Clone(t.Context()); err == nil {
		t.Fatal("publication collision silently accepted")
	}
	var safe bool
	must(t, a.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname=$1 AND oid=$2 AND datallowconn)
 AND NOT EXISTS(SELECT 1 FROM pg_database WHERE datname=$3)
 AND NOT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory')`, final, original, final+"_building").Scan(&safe))
	if !safe {
		t.Fatal("publication damaged prior object, leaked staging DB or failed to release lock")
	}
	t.Log("publication failed, staging cleared, original OID preserved")
}
