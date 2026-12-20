package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/lib/pq"
	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/configcenter"

	"hiops/internal/environment"
	"hiops/internal/httpx"

	"hiops/internal/delivery/wire"
	"hiops/internal/iam/menu"
	"hiops/internal/objectstore"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

const environmentStorageSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `environment_storage (
 environment_id text PRIMARY KEY REFERENCES projects(id), namespace text NOT NULL UNIQUE, schema_version integer NOT NULL);`

type legacyEnvironment struct {
	db         *sql.DB
	server     *Server
	routesOnce sync.Once
	mux        *http.ServeMux
}

func (e *legacyEnvironment) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.routesOnce.Do(func() { e.mux = e.server.newLegacyRoutes() })
	e.mux.ServeHTTP(w, r)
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

// The installed data stays in its original schema. Each additional environment
// has its own business tables, including tables in the release without an owner column.
func (s *Server) serveLegacyEnvironment(w http.ResponseWriter, r *http.Request, installed *http.ServeMux) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.Path == "/healthy" {
		installed.ServeHTTP(w, r)
		return
	}
	_, matchedPattern := installed.Handler(r)
	writeSpec, isReadOnly, policyFound := lookupLegacyWritePolicy(r, matchedPattern)
	if !isReadOnly && !policyFound {
		// Fail closed: unregistered legacy write routes are never allowed to execute (P5-01).
		if _, ok := s.IAMService().Actor(w, r); !ok {
			return
		}
		httpx.FailCode(w, http.StatusForbidden, httpx.ErrCodeForbidden, "该原接口写操作未登记权限，已拒绝", nil)
		return
	}
	if !isReadOnly && (writeSpec.Scope == httpx.ScopePlatform || writeSpec.Scope == httpx.ScopeAuthenticated) {
		// Enforce declared platform/authenticated IAM spec directly (bypassing legacy is_admin shortcuts).
		s.IAMService().AuthorizeMiddleware(writeSpec, func(w http.ResponseWriter, r *http.Request) {
			environment.RemovePageSelector(r)
			installed.ServeHTTP(w, r)
		})(w, r)
		return
	}
	a, ok := s.IAMService().Actor(w, r)
	if !ok {
		return
	}
	if !s.IAMService().EnforcePasswordGate(w, r, a) {
		return
	}
	if isReadOnly && a.IsAdmin && (r.URL.Path == auditpkg.OperationLogPath || r.URL.Path == accountDirectoryPath || strings.HasPrefix(r.URL.Path, upgrade.InstallationAPI+"/")) {
		environment.RemovePageSelector(r)
		installed.ServeHTTP(w, r)
		return
	}
	env, err := s.EnvironmentService().BusinessEnvironment(r, a.ID)
	if errors.Is(err, sql.ErrNoRows) {
		if _, explicit := environment.RequestedBusinessEnvironment(r); explicit {
			httpx.Fail(w, 403, "此页面的环境已不可访问，请重新选择环境")
			return
		}
		if isReadOnly && a.IsAdmin && strings.HasPrefix(r.URL.Path, menu.MenuPrefix) {
			installed.ServeHTTP(w, r)
			return
		}
		if isReadOnly && a.IsAdmin && r.URL.Path == originalSystem+"/login" {
			// The global column editor reads a session profile before opening the menu.
			s.writePortalLogin(w, r, httpx.PortalViewer{ID: a.ID, Username: a.Username, Name: a.Name, Role: "admin"})
			return
		}
		httpx.Fail(w, 403, "账号尚未获得环境授权")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	environment.RemovePageSelector(r)
	// Administrative routes still re-check the member's current rights in their handler.
	scope, err := s.legacyEnvironment(r.Context(), env.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !isReadOnly {
		r.SetPathValue("project", env.ID)
		spec := writeSpec
		spec.EnvParam = "project"
		s.IAMService().AuthorizeMiddleware(spec, func(w http.ResponseWriter, r *http.Request) {
			scope.ServeHTTP(w, r)
		})(w, r)
		return
	}
	scope.ServeHTTP(w, r)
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
