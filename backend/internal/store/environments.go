package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

	mu     sync.Mutex
	closed bool
	open   map[string]*sql.DB
}

// NewEnvironments needs the pool on the platform tables and the DSN of the
// same database.
func NewEnvironments(platform *sql.DB, dsn string) *Environments {
	return &Environments{platform: platform, dsn: dsn, open: map[string]*sql.DB{}}
}

// Open returns the pool of one environment. It stays open until Close.
func (e *Environments) Open(ctx context.Context, id string) (*sql.DB, error) {
	if db, err := e.known(id); db != nil || err != nil {
		return db, err
	}
	var namespace, platform string
	err := e.platform.QueryRowContext(ctx, `SELECT namespace,current_schema() FROM env_storages WHERE environment_id=$1`, id).Scan(&namespace, &platform)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("环境 %s 没有登记数据表", id)
	}
	if err != nil {
		return nil, err
	}
	db, err := e.connections.Open(e.dsn, pq.QuoteIdentifier(namespace)+","+pq.QuoteIdentifier(platform))
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errors.Join(sql.ErrConnDone, db.Close())
	}
	// Two callers may have opened it at the same time. The first one wins.
	if first := e.open[id]; first != nil {
		return first, db.Close()
	}
	e.open[id] = db
	return db, nil
}

func (e *Environments) known(id string) (*sql.DB, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, sql.ErrConnDone
	}
	return e.open[id], nil
}

// Close releases every pool. The platform pool stays with its owner.
func (e *Environments) Close() error {
	e.mu.Lock()
	open := e.open
	e.open, e.closed = nil, true
	e.mu.Unlock()
	err := e.connections.Close()
	for _, db := range open {
		err = errors.Join(err, db.Close())
	}
	return err
}
