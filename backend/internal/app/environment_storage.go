package app

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/definition"
	"hiops/internal/configcenter"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
	"hiops/internal/schema"
	"hiops/internal/store"
)

type legacyEnvironment struct {
	db     *sql.DB
	server *Server
}

// The platform owns identities, node receipts and installation-wide settings.
// Business documents are read from the current server's environment database.
func (s *Server) platformServer() *Server {
	if s.legacyRoot != nil {
		return s.legacyRoot
	}
	return s
}

type environmentOpen struct {
	done  chan struct{}
	scope *legacyEnvironment
	err   error
}

func (s *Server) legacyEnvironment(ctx context.Context, id string) (*legacyEnvironment, error) {
	for ctx.Err() == nil {
		s.scopeMu.Lock()
		if s.scopesClosed {
			s.scopeMu.Unlock()
			return nil, sql.ErrConnDone
		}
		if scope := s.scopes[id]; scope != nil {
			s.scopeMu.Unlock()
			return scope, nil
		}
		if opening := s.openingScopes[id]; opening != nil {
			s.scopeMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-opening.done:
			}
			// A different caller owned the initialization and may have left.
			if errors.Is(opening.err, context.Canceled) || errors.Is(opening.err, context.DeadlineExceeded) {
				continue
			}
			return opening.scope, opening.err
		}
		if s.openingScopes == nil {
			s.openingScopes = make(map[string]*environmentOpen)
		}
		opening := &environmentOpen{done: make(chan struct{})}
		s.openingScopes[id] = opening
		s.scopeMu.Unlock()
		opening.scope, opening.err = s.openLegacyEnvironment(ctx, id)
		if opening.err != nil && ctx.Err() != nil {
			opening.err = ctx.Err()
		}
		s.scopeMu.Lock()
		if s.scopesClosed && opening.err == nil {
			rejected := opening.scope
			s.scopeMu.Unlock()
			_ = rejected.db.Close()
			s.scopeMu.Lock()
			opening.scope, opening.err = nil, sql.ErrConnDone
		}
		if opening.err == nil {
			if s.scopes == nil {
				s.scopes = make(map[string]*legacyEnvironment)
			}
			s.scopes[id] = opening.scope
		}
		delete(s.openingScopes, id)
		close(opening.done)
		s.scopeMu.Unlock()
		return opening.scope, opening.err
	}
	return nil, ctx.Err()
}

// Close releases the environment pools opened by this server. The caller
// retains ownership of the database supplied to New.
func (s *Server) Close() error {
	s.scopeMu.Lock()
	s.scopesClosed = true
	scopes := s.scopes
	s.scopes = nil
	pending := make([]*environmentOpen, 0, len(s.openingScopes))
	for _, open := range s.openingScopes {
		pending = append(pending, open)
	}
	s.scopeMu.Unlock()
	err := s.environmentConnections.Close()
	for _, scope := range scopes {
		err = errors.Join(err, scope.db.Close())
	}
	for _, open := range pending {
		<-open.done
	}
	return err
}

// PostgreSQL still serializes schema creation by namespace between processes.
// In this process only the opener uses a database connection or builds handlers.
func (s *Server) openLegacyEnvironment(ctx context.Context, id string) (*legacyEnvironment, error) {
	if s.options.EnvironmentDSN == "" {
		return nil, errors.New("环境数据连接未设置")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	base, namespace, err := prepareEnvironmentStorage(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	path := pq.QuoteIdentifier(namespace) + "," + pq.QuoteIdentifier(base)
	db, err := s.environmentConnections.Open(s.options.EnvironmentDSN, path)
	if err != nil {
		return nil, err
	}
	child := &Server{
		DB:         db,
		options:    s.environmentOptions(id),
		legacyRoot: s,
	}
	child.bindDeliveryLibrary()
	return &legacyEnvironment{db: db, server: child}, nil
}

// installedServer resolves the scoped *Server for the installed environment when
// a per-environment operation is invoked directly on the root control-plane Server.
func (s *Server) installedServer(ctx context.Context) (*Server, error) {
	if s.legacyRoot != nil || s.options.EnvironmentDSN == "" {
		return s, nil
	}
	scope, err := s.legacyEnvironment(ctx, s.LegacyProject())
	if err != nil {
		return nil, err
	}
	return scope.server, nil
}

// Bind external capabilities only to the environment that owns them.
func (s *Server) environmentOptions(id string) Options {
	if id == s.LegacyProject() {
		opts := s.options
		opts.LegacyProject = id
		if s.autoBoundDelivery {
			opts.Delivery.Storage = objectstore.ObjectStore{}
			opts.Delivery.VersionSourceBucket = ""
		}
		return opts
	}
	opts := s.options
	opts.LegacyProject = id
	opts.LegacyAppID = id
	// Environment-local queue and app identity. Cross-environment integration credentials
	// must be configured explicitly before they are used in another environment.
	opts.ConfigCenter = configcenter.Options{WorkKey: s.environmentConfigWorkKey(id)}
	opts.ConfigEnvironmentWorkKeys = nil
	credKey := s.options.Delivery.CredentialKey
	opts.Delivery = wire.Options{
		CredentialKey:    credKey,
		VersionSourceDir: s.options.Delivery.VersionSourceDir,
	}
	return opts
}

func prepareEnvironmentStorage(ctx context.Context, tx *sql.Tx, id string) (string, string, error) {
	var base string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&base); err != nil {
		return "", "", err
	}
	namespace := store.EnvironmentNamespace(base, id)
	return base, namespace, ensureEnvironmentStorageTx(ctx, tx, id, namespace)
}

// ensureEnvironmentStorageTx creates the tables of one environment the first
// time it is used. The registry row and the tables appear together.
func ensureEnvironmentStorageTx(ctx context.Context, tx *sql.Tx, id, namespace string) error {
	if found, err := environmentRegistered(ctx, tx, id, namespace); err != nil || found {
		return err
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "hiops:env-storage:"+namespace); err != nil {
		return err
	}
	if found, err := environmentRegistered(ctx, tx, id, namespace); err != nil || found {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO env_storages(environment_id,namespace) VALUES($1,$2)", id, namespace); err != nil {
		return err
	}
	if err := schema.CreateEnvironment(ctx, tx, namespace); err != nil {
		return err
	}
	return store.WithEnvironmentScope(ctx, tx, namespace, func() error {
		if err := catalog.SeedIdleMasterDataGroup(ctx, tx); err != nil {
			return err
		}
		return definition.SeedModels(ctx, tx)
	})
}

func environmentRegistered(ctx context.Context, tx *sql.Tx, id, namespace string) (bool, error) {
	var registered string
	err := tx.QueryRowContext(ctx, "SELECT namespace FROM env_storages WHERE environment_id=$1", id).Scan(&registered)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil && registered != namespace {
		return false, errors.New("环境数据命名空间与登记记录不符")
	}
	return err == nil, err
}

func (s *Server) roleEnvironmentSQL(ctx context.Context, tx *sql.Tx, project string, fn func() error) error {
	root := s.platformServer()
	if project == "" {
		project = root.LegacyProject()
	}
	var namespace string
	if err := tx.QueryRowContext(ctx, "SELECT namespace FROM env_storages WHERE environment_id=$1", project).Scan(&namespace); err != nil {
		return err
	}
	return store.WithEnvironmentScope(ctx, tx, namespace, fn)
}

func (s *Server) withEnvTablesTx(ctx context.Context, tx *sql.Tx, project string, createIfMissing bool, fn func() error) error {
	root := s.platformServer()
	if project == "" {
		project = root.LegacyProject()
	}
	var namespace string
	err := tx.QueryRowContext(ctx, "SELECT namespace FROM env_storages WHERE environment_id=$1", project).Scan(&namespace)
	if errors.Is(err, sql.ErrNoRows) {
		if !createIfMissing {
			return nil
		}
		_, namespace, err = prepareEnvironmentStorage(ctx, tx, project)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return store.WithEnvironmentScope(ctx, tx, namespace, fn)
}
