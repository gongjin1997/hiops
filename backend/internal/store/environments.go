package store

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/lib/pq"
)

// Environments opens the database of each environment: a pool whose
// connections see the tables of that environment in front of the platform
// tables. All environments share the idle sessions.
type Environments struct {
	platform    *sql.DB
	dsn         string
	connections EnvironmentConnections

	mu    sync.Mutex
	pools map[string]*environmentPool
}

type environmentPool struct {
	db    *sql.DB
	ready chan struct{}
	err   error
}

// NewEnvironments needs the pool on the platform tables and the DSN of the
// same database.
func NewEnvironments(platform *sql.DB, dsn string) *Environments {
	return &Environments{platform: platform, dsn: dsn, pools: map[string]*environmentPool{}}
}

// Open returns the pool of one environment. It stays open until Close.
func (e *Environments) Open(ctx context.Context, id string) (*sql.DB, error) {
	for {
		e.mu.Lock()
		if e.pools == nil {
			e.mu.Unlock()
			return nil, sql.ErrConnDone
		}
		pool := e.pools[id]
		if pool == nil {
			pool = &environmentPool{ready: make(chan struct{})}
			e.pools[id] = pool
			e.mu.Unlock()
			return e.load(ctx, id, pool)
		}
		if pool.db != nil {
			e.mu.Unlock()
			return pool.db, nil
		}
		e.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-pool.ready:
			// A cancelled first caller does not cancel anyone waiting for this environment.
			if errors.Is(pool.err, context.Canceled) || errors.Is(pool.err, context.DeadlineExceeded) {
				continue
			}
			return pool.db, pool.err
		}
	}
}

// Only the first caller for one environment uses a platform connection.
// The query runs outside the lock so another environment can open immediately.
func (e *Environments) load(ctx context.Context, id string, pool *environmentPool) (*sql.DB, error) {
	var namespace, platform string
	err := e.platform.QueryRowContext(ctx, `SELECT namespace,current_schema() FROM env_storages WHERE environment_id=$1`, id).Scan(&namespace, &platform)
	e.mu.Lock()
	defer e.mu.Unlock()
	defer close(pool.ready)
	switch {
	case e.pools == nil:
		pool.err = sql.ErrConnDone
	case ctx.Err() != nil:
		pool.err = ctx.Err()
	default:
		pool.err = checkNamespace(id, platform, namespace, err)
		if pool.err == nil {
			pool.db, pool.err = e.connections.Open(e.dsn, pq.QuoteIdentifier(namespace)+","+pq.QuoteIdentifier(platform))
		}
	}
	if pool.err != nil {
		delete(e.pools, id)
	}
	return pool.db, pool.err
}

// Close releases every pool. The platform pool stays with its owner.
func (e *Environments) Close() error {
	e.mu.Lock()
	pools := e.pools
	e.pools = nil
	e.mu.Unlock()
	err := e.connections.Close()
	for _, pool := range pools {
		if pool.db != nil {
			err = errors.Join(err, pool.db.Close())
		}
	}
	return err
}
