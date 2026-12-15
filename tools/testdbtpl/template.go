//go:build testdbtpl

package testdbtpl

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/lib/pq"
	"hiops/internal/app"
	"hiops/internal/store"
)

// One cluster is private to one pool. All builders rendezvous in postgres.
const buildLock int64 = 0x54315f50473136

type identity struct {
	name string
	oid  int64
}

func authorize(ctx context.Context, c *sql.Conn) error {
	var ok bool
	err := c.QueryRowContext(ctx, `SELECT current_database()='postgres' AND current_user=$1
  AND current_setting('server_version_num')::int/10000=16
  AND rolcreatedb AND NOT (rolsuper OR rolcreaterole OR rolreplication OR rolbypassrls)
  FROM pg_roles WHERE rolname=current_user`, owner).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("requires a private PG16 server and the dedicated CREATEDB role")
	}
	return nil
}

// lockTemplate uses the same physical session for try, work and checked release.
// A failed unlock cannot return a locked session to the pool (no idle sessions).
func lockTemplate(ctx context.Context, c *sql.Conn, work func() error) (err error) {
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		var acquired bool
		if err = c.QueryRowContext(wait, "SELECT pg_try_advisory_lock($1)", buildLock).Scan(&acquired); err != nil {
			return err
		}
		if acquired {
			break
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("template lock: %w", wait.Err())
		case <-time.After(30 * time.Millisecond):
		}
	}
	defer func() {
		release, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		var unlocked bool
		e := c.QueryRowContext(release, "SELECT pg_advisory_unlock($1)", buildLock).Scan(&unlocked)
		if e == nil && !unlocked {
			e = errors.New("template lock was not held by this session")
		}
		err = errors.Join(err, e)
	}()
	return work()
}

// create records ownership only after CREATE succeeded and the new identity
// was returned. A collision or missing result never authorizes a later DROP.
func create(ctx context.Context, c *sql.Conn, name string, source *identity) (identity, error) {
	stmt := "CREATE DATABASE " + pq.QuoteIdentifier(name)
	if source != nil {
		stmt += " TEMPLATE " + pq.QuoteIdentifier(source.name) + " STRATEGY FILE_COPY"
	}
	if _, err := c.ExecContext(ctx, stmt); err != nil {
		return identity{}, fmt.Errorf("create %s: %w", name, err)
	}
	id := identity{name: name}
	err := c.QueryRowContext(ctx, `SELECT oid FROM pg_database WHERE datname=$1 AND datallowconn
 AND NOT datistemplate AND datdba=current_user::regrole`, name).Scan(&id.oid)
	if err != nil {
		return identity{}, fmt.Errorf("unconfirmed database %s, preserving: %w", name, err)
	}
	return id, nil
}

func (id identity) check(ctx context.Context, c *sql.Conn, allow bool) error {
	var ok bool
	err := c.QueryRowContext(ctx, `SELECT datname=$1 AND datdba=current_user::regrole
 AND NOT datistemplate AND datallowconn=$3 FROM pg_database WHERE oid=$2`, id.name, id.oid, allow).Scan(&ok)
	if err != nil {
		return fmt.Errorf("cannot verify %s: %w", id.name, err)
	}
	if !ok {
		return fmt.Errorf("database identity changed for %s", id.name)
	}
	return nil
}

func (id identity) noSessions(ctx context.Context, c *sql.Conn) error {
	// Close can return shortly before the server removes the backend from its inventory.
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		var count int
		if err := c.QueryRowContext(wait, "SELECT count(*) FROM pg_stat_activity WHERE datid=$1", id.oid).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			return nil
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("template has %d sessions: %w", count, wait.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (p *Pool) verifyTemplate(ctx context.Context, c *sql.Conn, id identity) error {
	if err := id.check(ctx, c, false); err != nil {
		return err
	}
	if err := id.noSessions(ctx, c); err != nil {
		return err
	}
	var ok bool
	if err := c.QueryRowContext(ctx, "SELECT coalesce(shobj_description($1,'pg_database'),'')=$2", id.oid, p.digest).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("frozen template digest mismatch")
	}
	return nil
}

func (p *Pool) initialize(ctx context.Context, id identity) (err error) {
	db, e := sql.Open("postgres", p.dsn(id.name))
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if e = checkConnection(ctx, db, id); e != nil {
		return e
	}
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = app.ApplySchema(ctx, tx); e != nil {
		return fmt.Errorf("ApplySchema: %w", e)
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	return verifyLedger(ctx, db)
}

func (p *Pool) ensureTemplate(ctx context.Context, c *sql.Conn) error {
	return lockTemplate(ctx, c, func() (err error) {
		if id := p.template.Load(); id != nil {
			return p.verifyTemplate(ctx, c, *id)
		}
		final := "t1_" + p.run + "_" + p.digest[:16]
		stage, e := create(ctx, c, final+"_building", nil)
		if e != nil {
			return e
		}
		frozen := false
		defer func() {
			if err != nil {
				err = errors.Join(err, dropOwned(c, stage, !frozen))
			}
		}()
		if err = p.initialize(ctx, stage); err != nil {
			return err
		}
		if err = stage.check(ctx, c, true); err != nil {
			return err
		}
		if err = stage.noSessions(ctx, c); err != nil {
			return err
		}
		name := pq.QuoteIdentifier(stage.name)
		if _, err = c.ExecContext(ctx, "COMMENT ON DATABASE "+name+" IS "+pq.QuoteLiteral(p.digest)); err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, "ALTER DATABASE "+name+" ALLOW_CONNECTIONS false"); err != nil {
			return err
		}
		frozen = true
		if err = p.verifyTemplate(ctx, c, stage); err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, "ALTER DATABASE "+name+" RENAME TO "+pq.QuoteIdentifier(final)); err != nil {
			return err
		}
		stage.name = final
		if err = p.verifyTemplate(ctx, c, stage); err != nil {
			return err
		}
		p.template.Store(&stage)
		return nil
	})
}

func checkConnection(ctx context.Context, db *sql.DB, id identity) error {
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT oid=$1 AND datname=$2 AND datdba=current_user::regrole
 AND NOT datistemplate AND current_user=$3 FROM pg_database WHERE datname=current_database()`, id.oid, id.name, owner).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("unexpected database connection")
	}
	return nil
}

func dropOwned(c *sql.Conn, id identity, allow bool) error {
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if err := authorize(ctx, c); err != nil {
		return err
	}
	if err := id.check(ctx, c, allow); err != nil {
		return fmt.Errorf("preserving unverified database: %w", err)
	}
	_, err := c.ExecContext(ctx, "DROP DATABASE "+pq.QuoteIdentifier(id.name)+" WITH (FORCE)")
	return err
}

func (p *Pool) drop(id identity, allow bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := p.admin.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return dropOwned(c, id, allow)
}

// Database represents one owned test database. Both the business pool and
// EnvironmentConnections must use DSN. Close any auxiliary sessions first.
type Database struct {
	DSN       string
	DB        *sql.DB
	id        identity
	pool      *Pool
	closeOnce sync.Once
}

// Clone is the only opt-in path. It never falls back to an empty database.
func (p *Pool) Clone(ctx context.Context) (*Database, error) { return p.open(ctx, true) }

// Empty provides an uninitialized database for migration and startup controls.
func (p *Pool) Empty(ctx context.Context) (*Database, error) { return p.open(ctx, false) }

func (p *Pool) open(ctx context.Context, useTemplate bool) (*Database, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	p.life.RLock()
	success := false
	defer func() {
		p.life.RUnlock()
		if !success {
			<-p.slots
		}
	}()
	if p.closed {
		return nil, errors.New("pool is closed")
	}
	c, err := p.admin.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err = authorize(ctx, c); err != nil {
		return nil, err
	}
	var source *identity
	if useTemplate {
		if err = p.ensureTemplate(ctx, c); err != nil {
			return nil, err
		}
		source = p.template.Load()
	}
	id, err := create(ctx, c, "db_"+p.run+"_"+store.UID()[:16], source)
	if err != nil {
		return nil, err
	}
	d := &Database{DSN: p.dsn(id.name), id: id, pool: p}
	d.DB, err = sql.Open("postgres", d.DSN)
	if err == nil {
		err = checkConnection(ctx, d.DB, id)
	}
	if err == nil && useTemplate {
		err = verifyLedger(ctx, d.DB)
	}
	if err != nil {
		if d.DB != nil {
			err = errors.Join(err, d.DB.Close())
		}
		return nil, errors.Join(err, dropOwned(c, id, true))
	}
	success = true
	return d, nil
}

// Close releases a lease once. Unidentified replacements are left untouched.
func (d *Database) Close() (err error) {
	d.closeOnce.Do(func() {
		p := d.pool
		p.life.RLock()
		defer p.life.RUnlock()
		defer func() { <-p.slots }()
		err = d.DB.Close()
		if !p.closed {
			err = errors.Join(err, p.drop(d.id, true))
		}
	})
	return err
}
