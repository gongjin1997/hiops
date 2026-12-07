package platform

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"time"

	"github.com/lib/pq"
)

const environmentIdleConnections = 8
const environmentIdleTimeout = time.Minute

// environmentConnections holds only released PostgreSQL sessions. Each
// environment's sql.DB manages its own active transactions and concurrency.
// Physical connections are never shared while checked out.
type environmentConnections struct {
	mu       sync.Mutex
	closed   bool
	idle     []*environmentIdleSession
	dialOnce sync.Once
	dial     driver.Connector
	dialErr  error
}

type environmentPostgresConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.QueryerContext
	driver.ExecerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type environmentIdleSession struct {
	conn  environmentPostgresConn
	path  string
	timer *time.Timer
}

type environmentConnector struct {
	pool *environmentConnections
	path string
}

func (p *environmentConnections) open(dsn, path string) (*sql.DB, error) {
	p.dialOnce.Do(func() { p.dial, p.dialErr = pq.NewConnector(dsn) })
	if p.dialErr != nil {
		return nil, errors.New("环境数据库连接格式错误")
	}
	db := sql.OpenDB(environmentConnector{pool: p, path: path})
	db.SetMaxOpenConns(4)
	// One common reserve holds idle physical sessions. The environment DB
	// releases a session as soon as its last user returns it.
	db.SetMaxIdleConns(0)
	return db, nil
}

func (c environmentConnector) Driver() driver.Driver { return c.pool.dial.Driver() }

func (c environmentConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p := c.pool
	old, err := p.checkout(c.path)
	if err != nil {
		return nil, err
	}
	var conn environmentPostgresConn
	if old != nil {
		conn = old.conn
		if old.path == c.path {
			if err := conn.ResetSession(ctx); err == nil {
				return &environmentLease{environmentPostgresConn: conn, pool: p, path: c.path}, nil
			}
		} else if _, err := conn.ExecContext(ctx, "DISCARD ALL", nil); err == nil {
			if err := bindEnvironmentPath(ctx, conn, c.path); err == nil {
				return &environmentLease{environmentPostgresConn: conn, pool: p, path: c.path}, nil
			}
		}
		_ = conn.Close()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	wire, err := p.dial.Connect(ctx)
	if err != nil {
		return nil, err
	}
	conn, ok := wire.(environmentPostgresConn)
	if !ok {
		wire.Close()
		return nil, errors.New("环境数据库驱动缺少连接能力")
	}
	if err := bindEnvironmentPath(ctx, conn, c.path); err != nil {
		conn.Close()
		return nil, err
	}
	return &environmentLease{environmentPostgresConn: conn, pool: p, path: c.path}, nil
}

func bindEnvironmentPath(ctx context.Context, conn environmentPostgresConn, path string) error {
	_, err := conn.ExecContext(ctx, "SELECT pg_catalog.set_config('search_path',$1,false)", []driver.NamedValue{{Ordinal: 1, Value: path}})
	return err
}

type environmentLease struct {
	environmentPostgresConn
	pool *environmentConnections
	path string
}

func (c *environmentLease) Close() error {
	if !c.IsValid() {
		return c.environmentPostgresConn.Close()
	}
	return c.pool.release(c.environmentPostgresConn, c.path)
}

func (p *environmentConnections) checkout(path string) (*environmentIdleSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, sql.ErrConnDone
	}
	last := len(p.idle) - 1
	if last < 0 {
		return nil, nil
	}
	selected := last
	for i := last; i >= 0; i-- {
		if p.idle[i].path == path {
			selected = i
			break
		}
	}
	c := p.remove(selected)
	c.timer.Stop()
	return c, nil
}

func (p *environmentConnections) remove(i int) *environmentIdleSession {
	c := p.idle[i]
	copy(p.idle[i:], p.idle[i+1:])
	last := len(p.idle) - 1
	p.idle[last] = nil
	p.idle = p.idle[:last]
	return c
}

func (p *environmentConnections) release(conn environmentPostgresConn, path string) error {
	p.mu.Lock()
	if p.closed || len(p.idle) >= environmentIdleConnections {
		p.mu.Unlock()
		return conn.Close()
	}
	item := &environmentIdleSession{conn: conn, path: path}
	item.timer = time.AfterFunc(environmentIdleTimeout, func() { p.expire(item) })
	p.idle = append(p.idle, item)
	p.mu.Unlock()
	return nil
}

func (p *environmentConnections) expire(item *environmentIdleSession) {
	p.mu.Lock()
	for i, c := range p.idle {
		if c == item {
			p.remove(i)
			p.mu.Unlock()
			_ = c.conn.Close()
			return
		}
	}
	p.mu.Unlock()
}

func (p *environmentConnections) close() error {
	p.mu.Lock()
	p.closed = true
	idle := p.idle
	p.idle = nil
	p.mu.Unlock()
	var err error
	for _, item := range idle {
		item.timer.Stop()
		err = errors.Join(err, item.conn.Close())
	}
	return err
}
