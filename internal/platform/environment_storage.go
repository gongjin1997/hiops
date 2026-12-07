package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/lib/pq"
	"liveops/internal/gaiaprovider"
	"liveops/internal/legacyagent"
	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacysoftware"
	"liveops/internal/legacysystem"
)

const environmentStorageSchema = `CREATE TABLE liveops_environment_storage (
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
	if len(r.Header.Values("Authorization")) != 0 {
		_, pattern := installed.Handler(r)
		if pattern == "POST "+legacyappmodel.OrderPath || pattern == "POST "+legacyappmodel.ResourceStackPrefix+"/v2.0/createService" ||
			pattern == "POST "+legacyappmodel.CSBOrderPath {
			s.serveSubscriptionCredential(w, r, installed)
			return
		}
	}
	if r.URL.Path == "/healthy" {
		installed.ServeHTTP(w, r)
		return
	}
	a, ok := s.actor(w, r)
	if !ok {
		return
	}
	if a.IsAdmin && (r.URL.Path == legacysystem.OperationLogPath || r.URL.Path == accountDirectoryPath || strings.HasPrefix(r.URL.Path, installationAPI+"/")) {
		removePageSelector(r)
		installed.ServeHTTP(w, r)
		return
	}
	env, err := s.businessEnvironment(r, a.ID)
	if errors.Is(err, sql.ErrNoRows) {
		if _, explicit := requestedBusinessEnvironment(r); explicit {
			fail(w, 403, "此页面的环境已不可访问，请重新选择环境")
			return
		}
		if a.IsAdmin && strings.HasPrefix(r.URL.Path, legacysystem.MenuPrefix) {
			installed.ServeHTTP(w, r)
			return
		}
		if a.IsAdmin && r.URL.Path == originalSystem+"/login" {
			// The global column editor reads a session profile before opening the menu.
			s.writePortalLogin(w, r, legacysystem.Viewer{ID: a.ID, Username: a.Username, Name: a.Name, Role: "admin"})
			return
		}
		fail(w, 403, "账号尚未获得环境授权")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if !s.enforceBusinessPolicy(w, r, env, a.ID) {
		return
	}
	removePageSelector(r)
	// Administrative routes still re-check the member's current rights in their handler.
	if env.ID == s.legacyProject() {
		installed.ServeHTTP(w, r)
		return
	}
	scope, err := s.legacyEnvironment(r.Context(), env.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	scope.ServeHTTP(w, r)
}

// Published subscription operations and native subscribed CSB orders accept a
// service identity bound to their own operation.
// The scoped business handler independently checks the operation and service.
func (s *Server) serveSubscriptionCredential(w http.ResponseWriter, r *http.Request, installed *http.ServeMux) {
	env, app, actor, ok := s.options.AppDeploy.SubscriptionPrincipal(r)
	if !ok {
		fail(w, 401, "订购服务凭据无效")
		return
	}
	if id, explicit := requestedBusinessEnvironment(r); explicit && id != env {
		fail(w, 403, "订购服务与页面所在环境不一致")
		return
	}
	installedEnvironment := env == s.legacyProject()
	expectedApp := env
	if installedEnvironment {
		expectedApp = s.legacyAppID()
	}
	if app != expectedApp {
		fail(w, 403, "订购服务未绑定当前环境应用")
		return
	}
	var exists bool
	if err := s.DB.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM projects WHERE id=$1)", env).Scan(&exists); err != nil {
		internalError(w, err)
		return
	}
	if !exists {
		fail(w, 403, "订购服务未绑定当前环境")
		return
	}
	if !s.enforceBusinessPolicy(w, r, environmentView{ID: env, Role: "operator"}, actor) {
		return
	}
	removePageSelector(r)
	if installedEnvironment {
		installed.ServeHTTP(w, r)
		return
	}
	scope, err := s.legacyEnvironment(r.Context(), env)
	if err != nil {
		internalError(w, err)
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
	err := s.environmentConnections.close()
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
	db, err := s.environmentConnections.open(s.options.EnvironmentDSN, path)
	if err != nil {
		return nil, err
	}
	child := &Server{DB: db, options: s.environmentOptions(id), upstreams: s.upstreams, legacyRoot: s}
	child.bindDeliveryLibrary()
	return &legacyEnvironment{db: db, server: child}, nil
}

// Bind external capabilities only to the additional environment that owns them.
func (s *Server) environmentOptions(id string) Options {
	opts := s.options
	opts.LegacyProject = id
	opts.LegacyAppID = id
	opts.IaCProvider = opts.IaCProviders[id]
	opts.IaCProviders = nil
	opts.Dialing = gaiaprovider.Reports{}
	// Inherit policy, then bind external readers using the exact environment ID.
	opts.CMDB = legacycmdb.Options{DisableInstancePermissions: s.options.CMDB.DisableInstancePermissions}
	if provider := opts.CMDBGaiaProviders[id]; provider.Available() {
		opts.CMDB.HostIntelligence = provider.Lookup
	}
	opts.CMDBGaiaProviders = nil
	opts.EngineeringHistory = nil
	if history, configured := s.options.EngineeringHistory[id]; configured {
		opts.EngineeringHistory = map[string]EngineeringHistoryConfig{id: history}
	}
	// Environment-local queue and app identity. Cross-environment integration credentials
	// must be configured explicitly before they are used in another environment.
	opts.ConfigCenter = legacyconfigcenter.Options{DefaultAppID: id, WorkKey: s.environmentConfigWorkKey(id)}
	opts.ConfigEnvironmentWorkKeys = nil
	opts.Delivery = legacydelivery.Options{CredentialKey: s.options.Delivery.CredentialKey}
	opts.Software = legacysoftware.Options{}
	opts.AppDeploy = s.options.AppDeploy.SubscriptionIngressFor(id, opts.LegacyAppID)
	opts.AppDeploy = opts.AppDeploy.WithIACPackageScope(s.options.AppDeploy, id, opts.LegacyAppID)
	opts.AppDeploy = opts.AppDeploy.WithIACScriptScope(s.options.AppDeploy, id, opts.LegacyAppID)
	opts.AppDeploy = opts.AppDeploy.WithTenantResourceProvider(opts.TenantResourceProviders[id]).WithCSBOrderReader(opts.CSBOrderReaders[id])
	opts.AppDeploy = opts.AppDeploy.WithRuntimeGlobalParameterProvider(opts.RuntimeGlobalParameterProviders[id]).WithMasterReportProvider(opts.MasterReportProviders[id])
	opts.AppDeploy = opts.AppDeploy.WithCSBStackProvider(opts.CSBStackProviders[id]).WithELBCreateProvider(opts.ELBCreateProviders[id])
	opts.AppDeploy = opts.AppDeploy.WithXACProvider(opts.XACProviders[id])
	opts.AppDeploy = opts.AppDeploy.WithECSProvider(opts.ECSProviders[id])
	opts.AppDeploy = opts.AppDeploy.WithEKSProvider(opts.EKSProviders[id])
	opts.AppDeploy = opts.AppDeploy.WithComponentProvider(opts.ComponentProviders[id])
	opts.AppDeploy = opts.AppDeploy.WithECRProvider(opts.ECRProviders[id])
	opts.AppDeploy = opts.AppDeploy.WithModelEC2Provider(id, opts.LegacyAppID, opts.ModelEC2Providers[id], false)
	opts.AppDeploy = opts.AppDeploy.WithACLProvider(opts.ACLProviders[id]).WithDNSBindProvider(opts.DNSBindProviders[id]).WithGaussOpProvider(opts.GaussOpProviders[id]).WithCSBDisabled(opts.DisableCSB)
	opts.MasterReportProviders = nil
	opts.AppDeploy = opts.AppDeploy.WithHistoricalDNSReader(opts.HistoricalDNSReaders[id])
	opts.AppDeploy = opts.AppDeploy.WithHistoricalGaussReader(opts.HistoricalGaussReaders[id])
	opts.HistoricalDNSReaders = nil
	opts.HistoricalGaussReaders = nil
	opts.CSBStackProviders = nil
	opts.XACProviders = nil
	opts.ECSProviders = nil
	opts.EKSProviders = nil
	opts.ComponentProviders = nil
	opts.ECRProviders = nil
	opts.ELBCreateProviders = nil
	opts.ModelEC2Providers = nil
	opts.ACLProviders = nil
	opts.DNSBindProviders = nil
	opts.GaussOpProviders = nil
	opts.HeartbeatProviders = nil
	opts.RuntimeGlobalParameterProviders = nil
	opts.CSBOrderReaders = nil
	opts.TenantResourceProviders = nil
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
	return "liveops_env_" + tokenDigest(base + "\x00" + id)[:32]
}

func environmentStorageVersion(ctx context.Context, tx *sql.Tx, id, namespace string) (int, error) {
	var prior int
	var registered string
	err := tx.QueryRowContext(ctx, "SELECT namespace,schema_version FROM liveops_environment_storage WHERE environment_id=$1", id).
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
	migrations := schemaMigrations()
	latest := migrations[len(migrations)-1].version
	prior, err := environmentStorageVersion(ctx, tx, id, namespace)
	if err != nil || prior == latest {
		return err
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "liveops:env-storage:"+namespace); err != nil {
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
	_, err = tx.ExecContext(ctx, `INSERT INTO liveops_environment_storage(environment_id,namespace,schema_version) VALUES($1,$2,$3)
	 ON CONFLICT(environment_id) DO UPDATE SET schema_version=EXCLUDED.schema_version`, id, namespace, latest)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS "+schema); err != nil {
		return err
	}
	return withEnvironmentTables(ctx, tx, namespace, func() error {
		for _, m := range migrations {
			if m.version <= prior {
				continue
			}
			ddl := m.ddl
			if m.version == nodeRoleLifecycleSchemaVersion {
				// Only the original site receipt uses the environment's directory tables.
				ddl = legacyagent.RoleRuntimeSchema
			} else if !m.perEnvironment {
				continue
			}
			if _, err := tx.ExecContext(ctx, ddl); err != nil {
				return fmt.Errorf("环境业务存储迁移 %d: %w", m.version, err)
			}
		}
		return nil
	})
}

// Restrict unqualified legacy SQL to the requested namespace during the write,
// then restore the caller's path before it writes any more central tables.
func withEnvironmentTables(ctx context.Context, tx *sql.Tx, namespace string, action func() error) error {
	var prior string
	if err := tx.QueryRowContext(ctx, "SHOW search_path").Scan(&prior); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO "+pq.QuoteIdentifier(namespace)+",pg_catalog"); err != nil {
		return err
	}
	err := action()
	_, restoreErr := tx.ExecContext(ctx, "SELECT pg_catalog.set_config('search_path',$1,true)", prior)
	if err != nil {
		return err
	}
	return restoreErr
}

func (s *Server) cmdbTransferTarget(ctx context.Context, r *http.Request, requested string, copyHosts func(*sql.Tx, string, string) error) error {
	root := s.platformServer()
	actor := r.Header.Get("userid")
	if actor == "" {
		return errors.New("当前账号无权转移主机")
	}
	environment, app := requested, requested
	if requested == root.legacyProject() || requested == root.legacyAppID() {
		environment, app = root.legacyProject(), root.legacyAppID()
	}
	// Require destination membership before opening or provisioning its data namespace.
	var role string
	if err := root.DB.QueryRowContext(ctx, `SELECT m.role FROM memberships m JOIN users u ON u.id=m.user_id
WHERE m.project_id=$1 AND m.user_id=$2 AND u.account_status='active'`, environment, actor).Scan(&role); err != nil || role != "admin" {
		return errors.New("当前账号无权写入目标环境")
	}
	db := root.DB
	if environment != root.legacyProject() {
		scope, err := root.legacyEnvironment(ctx, environment)
		if err != nil {
			return err
		}
		db = scope.db
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `SELECT m.role FROM memberships m JOIN users u ON u.id=m.user_id
WHERE m.project_id=$1 AND m.user_id=$2 AND u.account_status='active' FOR SHARE OF m,u`, environment, actor).Scan(&role); err != nil || role != "admin" {
		return errors.New("当前账号无权写入目标环境")
	}
	if err := copyHosts(tx, environment, app); err != nil {
		return err
	}
	return tx.Commit()
}
