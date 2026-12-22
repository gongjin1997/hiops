package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/lib/pq"

	"hiops/internal/cmdb"
	"hiops/internal/configcenter"

	"hiops/internal/environment"

	"hiops/internal/delivery/wire"

	"hiops/internal/objectstore"
	"hiops/internal/software"
	"hiops/internal/store"
)

const environmentStorageSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `environment_storage (
 environment_id text PRIMARY KEY REFERENCES projects(id), namespace text NOT NULL UNIQUE, schema_version integer NOT NULL);`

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
		DB:                  db,
		options:             s.environmentOptions(id),
		upstreams:           s.upstreams,
		legacyRoot:          s,
		approvalWebhookHTTP: s.approvalWebhookHTTP,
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
	opts.CMDB = cmdb.Options{DisableInstancePermissions: s.options.CMDB.DisableInstancePermissions}
	// Environment-local queue and app identity. Cross-environment integration credentials
	// must be configured explicitly before they are used in another environment.
	opts.ConfigCenter = configcenter.Options{DefaultAppID: id, WorkKey: s.environmentConfigWorkKey(id)}
	opts.ConfigEnvironmentWorkKeys = nil
	credKey := s.options.Delivery.CredentialKey
	opts.Delivery = wire.Options{
		CredentialKey:        credKey,
		VersionSourceDir:     s.options.Delivery.VersionSourceDir,
		ObjectStoreCacheRoot: s.options.Delivery.ObjectStoreCacheRoot,
	}
	opts.Software = software.Options{
		ManualUploadEnabled: func(c context.Context) (bool, bool) {
			return environment.ReadManualUploadEnabled(c, s.DB)
		},
		DeleteObject: func(c context.Context, app, key string) error {
			repo, ok := environment.ResolveSoftwareRepository(c, s.DB, credKey, id)
			if !ok {
				return nil
			}
			repo.ManualUploadFunc = func(cc context.Context) bool {
				enabled, _ := environment.ReadManualUploadEnabled(cc, s.DB)
				return enabled
			}
			return repo.DeleteObject(c, app, key)
		},
	}
	opts.AppDeploy = nil
	return opts
}

func prepareEnvironmentStorage(ctx context.Context, tx *sql.Tx, id string) (string, string, error) {
	var base string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&base); err != nil {
		return "", "", err
	}
	namespace := environmentNamespace(base, id)
	return base, namespace, ensureEnvironmentStorageTx(ctx, tx, id, namespace)
}

func environmentNamespace(base, id string) string {
	return store.EnvSchemaPrefix + store.TokenDigest(base + "\x00" + id)[:32]
}

func upgradeRegisteredEnvironmentStoragesTx(ctx context.Context, tx *sql.Tx) error {
	migrations := SchemaMigrations()
	latest := migrations[len(migrations)-1].Version
	rows, err := tx.QueryContext(ctx, "SELECT environment_id, namespace FROM env_storages WHERE schema_version < $1 ORDER BY environment_id", latest)
	if err != nil {
		return err
	}
	type entry struct{ id, ns string }
	var pending []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.id, &e.ns); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, e)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, e := range pending {
		if err := ensureEnvironmentStorageTx(ctx, tx, e.id, e.ns); err != nil {
			return err
		}
	}
	return nil
}

func environmentStorageVersion(ctx context.Context, tx *sql.Tx, id, namespace string) (int, error) {
	var prior int
	var registered string
	err := tx.QueryRowContext(ctx, "SELECT namespace,schema_version FROM env_storages WHERE environment_id=$1", id).
		Scan(&registered, &prior)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err == nil && registered != namespace {
		return 0, errors.New("环境数据命名空间与登记记录不符")
	}
	return prior, err
}

func ensureEnvironmentStorageTx(ctx context.Context, tx *sql.Tx, id, namespace string) error {
	migrations := SchemaMigrations()
	latest := migrations[len(migrations)-1].Version
	prior, err := environmentStorageVersion(ctx, tx, id, namespace)
	if err != nil || prior == latest {
		return err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "hiops:env-storage:"+namespace); err != nil {
		return err
	}
	prior, err = environmentStorageVersion(ctx, tx, id, namespace)
	if err != nil || prior == latest {
		return err
	}
	if prior > latest {
		return errors.New("环境数据版本高于当前服务支持版本")
	}
	schema := pq.QuoteIdentifier(namespace)
	// Register in the central schema before changing the transaction search path.
	_, err = tx.ExecContext(ctx, `INSERT INTO env_storages(environment_id,namespace,schema_version) VALUES($1,$2,$3)
	 ON CONFLICT(environment_id) DO UPDATE SET schema_version=EXCLUDED.schema_version`, id, namespace, latest)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+schema); err != nil {
		return err
	}
	return store.WithEnvironmentTables(ctx, tx, namespace, func() error {
		for _, m := range migrations {
			if m.Version <= prior || !m.PerEnvironment {
				continue
			}
			if _, err := tx.ExecContext(ctx, m.DDL); err != nil {
				return fmt.Errorf("环境业务存储迁移 %d: %w", m.Version, err)
			}
		}
		return nil
	})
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
			var hasTables bool
			if qErr := tx.QueryRowContext(ctx, `SELECT to_regclass('config_files') IS NOT NULL`).Scan(&hasTables); qErr != nil {
				return qErr
			}
			if !hasTables {
				return nil
			}
			return fn()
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

func (s *Server) cmdbTransferTarget(ctx context.Context, r *http.Request, requested string, copyHosts func(*sql.Tx, string, string) error) error {
	root := s.platformServer()
	actor := r.Header.Get("userid")
	if actor == "" {
		return errors.New("当前账号无权转移主机")
	}
	environment, app := requested, requested
	if requested == root.LegacyProject() || requested == root.LegacyAppID() {
		environment, app = root.LegacyProject(), root.LegacyAppID()
	}
	// Require destination membership (or platform admin) before opening or provisioning its data namespace.
	var isAdmin bool
	var role string
	if err := root.DB.QueryRowContext(ctx, `SELECT u.is_admin, coalesce(m.role,'')
 FROM iam_users u LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active'`, environment, actor).Scan(&isAdmin, &role); err != nil || (!isAdmin && role != "admin") {
		return errors.New("当前账号无权写入目标环境")
	}
	scope, err := root.legacyEnvironment(ctx, environment)
	if err != nil {
		return err
	}
	db := scope.db
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT u.is_admin, coalesce(m.role,'')
 FROM iam_users u LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active' FOR SHARE OF u`, environment, actor).Scan(&isAdmin, &role); err != nil || (!isAdmin && role != "admin") {
		return errors.New("当前账号无权写入目标环境")
	}
	if err := copyHosts(tx, environment, app); err != nil {
		return err
	}
	return tx.Commit()
}
