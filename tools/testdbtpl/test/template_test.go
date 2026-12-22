//go:build testdbtpl

package testdbtpl_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"hiops/internal/store"
	"hiops/tools/testdbtpl"
)

func manifest(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../../../internal/app/test/testdata/bootstrap_digests.txt")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func pool(t *testing.T) *testdbtpl.Pool {
	t.Helper()
	p, err := testdbtpl.Start(t.Context(), manifest(t))
	must(t, err)
	t.Cleanup(func() { must(t, p.Close()) })
	return p
}

func admin(t *testing.T, d *testdbtpl.Database) *sql.DB {
	t.Helper()
	u, err := url.Parse(d.DSN)
	must(t, err)
	u.Path = "/postgres"
	a, err := sql.Open("postgres", u.String())
	must(t, err)
	t.Cleanup(func() { must(t, a.Close()) })
	return a
}

func TestManifest(t *testing.T) {
	b := manifest(t)
	m, err := testdbtpl.CheckManifest(b)
	must(t, err)
	t.Logf("ledger=%d control=%d deferred=%v latest=%d sha256=%s", m.Entries, m.Control, m.Deferred, m.Latest, m.SHA256)
	if m.Latest < 180 || m.Control+len(m.Deferred) != m.Entries {
		t.Fatal("incomplete migration plan")
	}
	for _, invalid := range [][]byte{nil, b[:len(b)-1], append([]byte("1 a\n"), b...), append(b, []byte("999 dummy\n")...)} {
		if _, err = testdbtpl.CheckManifest(invalid); err == nil {
			t.Fatal("invalid frozen manifest accepted")
		}
	}
}

func TestConcurrentClones(t *testing.T) {
	p := pool(t)
	type result struct {
		d   *testdbtpl.Database
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() { d, err := p.Clone(t.Context()); results <- result{d, err} }()
	}
	first, second := <-results, <-results
	for _, r := range []result{first, second} {
		if r.d != nil {
			t.Cleanup(func() { must(t, r.d.Close()) })
		}
	}
	must(t, first.err)
	must(t, second.err)
	a, b := first.d, second.d
	ctl := admin(t, a)
	var role string
	var pg, templates, locks, clients int
	var safe bool
	must(t, ctl.QueryRow(`SELECT current_user,current_setting('server_version_num')::int,
 (SELECT count(*) FROM pg_database WHERE NOT datallowconn AND NOT datistemplate AND datdba=current_user::regrole),
 (SELECT count(*) FROM pg_locks WHERE locktype='advisory'),
 (SELECT count(*) FROM pg_stat_activity a JOIN pg_database d ON a.datid=d.oid WHERE NOT d.datallowconn),
 rolcreatedb AND NOT rolsuper AND NOT rolcreaterole FROM pg_roles WHERE rolname=current_user`).Scan(&role, &pg, &templates, &locks, &clients, &safe))
	if templates != 1 || locks != 0 || clients != 0 || !safe || pg/10000 != 16 {
		t.Fatal("template state, locks or role invalid")
	}
	t.Logf("server=%d owner=%s createdb=%t frozen=%d sessions=%d locks=%d", pg, role, safe, templates, clients, locks)
	var ids []int
	for i, d := range []*testdbtpl.Database{a, b} {
		var id, n int
		must(t, d.DB.QueryRow(`SELECT oid,(SELECT count(*) FROM iam_users)+(SELECT count(*) FROM env_storages) FROM pg_database WHERE datname=current_database()`).Scan(&id, &n))
		if n != 0 {
			t.Fatal("template contains bootstrap state")
		}
		ids = append(ids, id)
		_, err := d.DB.Exec("CREATE TABLE only_in_clone(n int); CREATE SCHEMA env_probe; CREATE TABLE env_probe.local_value(n int)")
		must(t, err)
		_, err = d.DB.Exec("INSERT INTO only_in_clone VALUES ($1)", i)
		must(t, err)
		var connections store.EnvironmentConnections
		env, err := connections.Open(d.DSN, "env_probe,public")
		must(t, err)
		var envID, v int
		must(t, env.QueryRow(`SELECT oid,(SELECT n FROM only_in_clone) FROM pg_database WHERE datname=current_database() AND current_schema()='env_probe'`).Scan(&envID, &v))
		if envID != id || v != i {
			t.Fatal("environment did not share its control database")
		}
		_, err = env.Exec("INSERT INTO local_value VALUES ($1)", i)
		must(t, err)
		must(t, env.Close())
		must(t, connections.Close())
	}
	if ids[0] == ids[1] {
		t.Fatal("clones share an OID")
	}
	for i, d := range []*testdbtpl.Database{a, b} {
		var n int
		must(t, d.DB.QueryRow("SELECT n FROM env_probe.local_value").Scan(&n))
		if i != n {
			t.Fatal("cross-clone data")
		}
	}
	t.Logf("control/environment OIDs=%v separate FILE_COPY clones", ids)
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := p.Clone(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("third concurrent lease must time out", err)
	}
	must(t, a.Close())
	must(t, b.Close())
	var extra int
	must(t, ctl.QueryRow("SELECT count(*) FROM pg_database WHERE datallowconn AND datdba=current_user::regrole").Scan(&extra))
	if extra != 0 {
		t.Fatalf("%d leftover clones", extra)
	}
}
