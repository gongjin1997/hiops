package app

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/saltscan"
	"hiops/internal/configcenter"
	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/wire"
	"hiops/internal/delivery/workflow"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/model"
	"hiops/internal/deploy/modelfile"
	depstack "hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/deploy/transport"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/flow"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/password"
	"hiops/internal/iam/perm"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/node/saltapi"
	"hiops/internal/node/saltjob"
	"hiops/internal/notification"
	"hiops/internal/objectstore"
	"hiops/internal/observe"
	"hiops/internal/openapi"
	"hiops/internal/ops"
	"hiops/internal/ops/executions"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/outbound"
	"hiops/internal/release"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

type Options struct {
	EnrollmentAgentBinary     string
	SoftwarePackageRoot       string
	SoftwareStageDir          string
	Maintenance               environment.MaintenanceOptions
	Upgrade                   upgrade.Source
	EnvironmentDSN            string
	CMDB                      cmdb.Options
	Software                  software.Options
	SoftwareRepository        *objectstore.Repository
	Delivery                  wire.Options
	ConfigCenter              configcenter.Options
	ConfigEnvironmentWorkKeys map[string]string
	SM4WorkKey                []byte
	EncryptUseSM4             bool
	AuditSigner               *auditpkg.AuditSigner
	IACFileRules              contract.IACFileRegistry
	IACScriptRules            contract.IACScriptRegistry
	StackStatusRules          []stackops.StackStatusRegistration
	AppDeploy                 *contract.Provider
	LegacyProject             string
	LegacyAppID               string
	Upstreams                 string
	AdminPassword             string
	SecureCookie              bool
	StrictCSRF                bool
	ApprovalWebhookHTTP       *approval.WebhookHTTPConfig
	GatewayUpstreamTLS        *tls.Config
}

type Server struct {
	saltState              saltjob.SaltState
	legacyRoot             *Server
	autoBoundDelivery      bool
	scopeMu                sync.Mutex
	scopesClosed           bool
	scopes                 map[string]*legacyEnvironment
	openingScopes          map[string]*environmentOpen
	environmentConnections store.EnvironmentConnections
	upstreams              map[string]*url.URL
	DB                     *sql.DB
	options                Options
	iamSvc                 *iam.Service
	execSvc                *execution.Service
	verSvc                 *version.Service
	siteSvc                *site.Service
	wfSvc                  *workflow.Service
	routesOnce             sync.Once
	routes                 *httpx.RouteRegistry
	handlerOnce            sync.Once
	handler                http.Handler
	approvalWebhookHTTP    *approval.WebhookHTTPConfig
	stageArtifactDownloads atomic.Int64
}

// StageArtifactDownloadCount returns the total number of product-version stage artifact
// downloads served to Go Agents (used for B02 idempotent retry verification).
func (s *Server) StageArtifactDownloadCount() int64 {
	if s == nil {
		return 0
	}
	return s.platformServer().stageArtifactDownloads.Load()
}

// ResetStageArtifactDownloadCount resets the stage artifact download counter.
func (s *Server) ResetStageArtifactDownloadCount() {
	if s == nil {
		return
	}
	s.platformServer().stageArtifactDownloads.Store(0)
}

const (
	legacyAPIV1Prefix    = httpx.LegacyPrefix + "/api/v1"
	legacyAgentPrefix    = httpx.LegacyPrefix + "/api/v1/agent"
	accountDirectoryPath = originalSystem + "/usermanager"
)

func (options *Options) ConfigureConfigEnvironmentWorkKeys(raw string) error {
	keys, err := environment.ParseConfigEnvironmentWorkKeys(raw)
	if err != nil {
		return err
	}
	if keys != nil {
		options.ConfigEnvironmentWorkKeys = keys
	}
	return options.bindInstalledConfigWorkKey()
}

func (options *Options) bindInstalledConfigWorkKey() error {
	return environment.BindInstalledConfigWorkKey(options.LegacyProject, defaultInstalledEnvironment, &options.ConfigCenter.WorkKey, options.ConfigEnvironmentWorkKeys)
}

func (s *Server) environmentConfigWorkKey(id string) string {
	root := s.platformServer()
	return environment.ConfigWorkKeyForEnvironment(root.LegacyProject(), id, root.options.ConfigCenter.WorkKey, root.options.ConfigEnvironmentWorkKeys)
}

func (s *Server) scanCMDBSaltHosts(ctx context.Context, project, app, actor string, names []string) ([]collect.SaltHostObservation, error) {
	root := s.platformServer()
	scanner := saltscan.Scanner{
		RootDB:            root.DB,
		CredentialKey:     root.options.Delivery.CredentialKey,
		ValidSaltSelector: node.ValidSaltSelector,
		OpenTargetScope: func(ctx context.Context, project string) (saltscan.TargetScope, error) {
			targetSrv := root
			if root.options.EnvironmentDSN != "" || project != root.LegacyProject() {
				scope, err := root.legacyEnvironment(ctx, project)
				if err != nil {
					return saltscan.TargetScope{}, err
				}
				targetSrv = scope.server
			}
			targetNode := targetSrv.NodeService()
			return saltscan.TargetScope{
				AppID:          targetSrv.LegacyAppID(),
				AgentControlDB: targetSrv.agentControlDB(),
				WithSaltTables: targetNode.WithSaltFileTables,
				Backend:        targetNode.RegisteredSalt(),
			}, nil
		},
	}
	raw, err := scanner.ScanHosts(ctx, project, app, actor, names)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	out := make([]collect.SaltHostObservation, len(raw))
	for i, o := range raw {
		out[i] = collect.SaltHostObservation{
			AssetID:     o.AssetID,
			HostName:    o.HostName,
			HostIP:      o.HostIP,
			MinionID:    o.MinionID,
			MasterID:    o.MasterID,
			MasterIP:    o.MasterIP,
			Online:      o.Online,
			OSInfo:      o.OSInfo,
			Uname:       o.Uname,
			Arch:        o.Arch,
			CPU:         o.CPU,
			MemoryBytes: o.MemoryBytes,
			DiskGB:      o.DiskGB,
		}
	}
	return out, nil
}

func New(ctx context.Context, db *sql.DB, options Options) (*Server, error) {
	if err := options.bindInstalledConfigWorkKey(); err != nil {
		return nil, err
	}
	installed := options.LegacyProject
	if installed == "" {
		installed = defaultInstalledEnvironment
	}
	options.Delivery.ParameterImportSourceID = wire.ParameterImportSourceID(options.Delivery.VersionSourceDir, options.Delivery.ParameterImportSourceID)
	if options.AuditSigner != nil {
		auditpkg.SetActiveAuditSigner(options.AuditSigner)
	}
	// Keep each server bound to its own cache root, including the default.
	if strings.TrimSpace(options.Delivery.ObjectStoreCacheRoot) == "" {
		options.Delivery.ObjectStoreCacheRoot = wire.ObjectStoreCacheRootFromStageDir(options.SoftwareStageDir)
	}
	if strings.TrimSpace(options.SoftwareStageDir) != "" {
		software.SetStagingDirectory(options.SoftwareStageDir)
	}
	outbound.SetDefaultCache(environment.DBOutboundCache(db))
	outbound.SetOutboundPolicyProvider(func(c context.Context) outbound.OutboundPolicy {
		return environment.ReadOutboundPolicy(c, db)
	})
	if options.Software.ManualUploadEnabled == nil {
		options.Software.ManualUploadEnabled = func(c context.Context) (bool, bool) {
			return environment.ReadManualUploadEnabled(c, db)
		}
	}
	if options.Software.DeleteObject == nil {
		credKey := options.Delivery.CredentialKey
		envID := installed
		staticRepo := options.SoftwareRepository
		options.Software.DeleteObject = func(c context.Context, app, key string) error {
			if staticRepo != nil {
				repo := *staticRepo
				repo.ManualUploadFunc = func(cc context.Context) bool {
					enabled, _ := environment.ReadManualUploadEnabled(cc, db)
					return enabled
				}
				return repo.DeleteObject(c, app, key)
			}
			repo, ok := environment.ResolveSoftwareRepository(c, db, credKey, envID)
			if !ok {
				return nil
			}
			repo.ManualUploadFunc = func(cc context.Context) bool {
				enabled, _ := environment.ReadManualUploadEnabled(cc, db)
				return enabled
			}
			return repo.DeleteObject(c, app, key)
		}
	}
	s := &Server{DB: db, options: options, approvalWebhookHTTP: options.ApprovalWebhookHTTP}
	iamSvc, err := iam.NewService(db, options.SecureCookie, legacyAPIV1Prefix, originalSystem, s.LegacyProject, s.LegacyAppID)
	if err != nil {
		return nil, err
	}
	iamSvc.CredentialKey = options.Delivery.CredentialKey
	iamSvc.StrictCSRF = options.StrictCSRF
	iamSvc.ExternalURL = func(c context.Context) string {
		return environment.ReadExternalURL(c, db)
	}
	s.iamSvc = iamSvc
	s.bindDeliveryLibrary()
	s.upstreams, err = gateway.ParseUpstreams(options.Upstreams)
	if err != nil {
		return nil, err
	}
	startupPlatformEndpoints := map[string][]string{}
	if ep := strings.TrimSpace(options.Delivery.Storage.Endpoint); ep != "" {
		startupPlatformEndpoints["object_store"] = append(startupPlatformEndpoints["object_store"], ep)
	}
	if options.SoftwareRepository != nil {
		if ep := strings.TrimSpace(options.SoftwareRepository.Store.Endpoint); ep != "" {
			startupPlatformEndpoints["object_store"] = append(startupPlatformEndpoints["object_store"], ep)
		}
	}
	if ep := strings.TrimSpace(options.Delivery.KittingRegistryURL); ep != "" {
		startupPlatformEndpoints["oci_registry"] = append(startupPlatformEndpoints["oci_registry"], ep)
	}
	for _, u := range s.upstreams {
		if u != nil {
			startupPlatformEndpoints["gateway_upstream"] = append(startupPlatformEndpoints["gateway_upstream"], u.String())
		}
	}
	outbound.SetPlatformRegisteredProvider(func(c context.Context, purpose string) []string {
		return environment.PlatformRegisteredEndpoints(c, db, purpose, startupPlatformEndpoints)
	})
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901648)"); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "SELECT set_config('hiops.installed_environment',$1,true)", installed); err != nil {
		return nil, err
	}
	if err = ApplySchema(ctx, tx); err != nil {
		return nil, fmt.Errorf("初始化数据库结构失败：%w", err)
	}
	if err = iam.SeedBuiltinRolesTx(ctx, tx); err != nil {
		return nil, fmt.Errorf("初始化内置身份角色失败：%w", err)
	}
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM iam_users WHERE is_admin)").Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		if !iam.ValidPassword(options.AdminPassword) {
			return nil, errors.New("首次启动请通过 HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE 配置管理员口令（12 至 72 字节）")
		}
		hash, err := password.Hash(options.AdminPassword)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO iam_users(id,username,name,password_hash,is_admin) VALUES ('initial-admin','admin','平台管理员',$1,true)", hash); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO env_environments(id,name) VALUES ('main','默认环境')"); err != nil {
			return nil, err
		}
		if err = iam.SyncLegacyPlatformAdminBindingTx(ctx, tx, "initial-admin", true, "system"); err != nil {
			return nil, fmt.Errorf("绑定初始平台管理员失败：%w", err)
		}
		if err = iam.SyncLegacyMembershipBindingTx(ctx, tx, "main", "initial-admin", "admin", "system"); err != nil {
			return nil, fmt.Errorf("绑定初始环境管理员失败：%w", err)
		}
		if err = auditpkg.Record(ctx, tx, "main", "initial-admin", "environment.create", "默认环境"); err != nil {
			return nil, err
		}
	}
	if err = upgradeRegisteredEnvironmentStoragesTx(ctx, tx); err != nil {
		return nil, fmt.Errorf("升级环境存储失败：%w", err)
	}
	var hasInstalledEnv bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)", installed).Scan(&hasInstalledEnv); err != nil {
		return nil, err
	}
	if hasInstalledEnv {
		_, instNS, err := prepareEnvironmentStorage(ctx, tx, installed)
		if err != nil {
			return nil, fmt.Errorf("准备已有环境存储失败：%w", err)
		}
		if err = store.WithEnvironmentScope(ctx, tx, instNS, func() error {
			if _, err := observe.MigrateLegacyServiceChecksTx(ctx, tx, installed, "system"); err != nil {
				return fmt.Errorf("迁移旧服务检查失败：%w", err)
			}
			if _, err := model.MigrateComponentTemplatesTx(ctx, tx); err != nil {
				return fmt.Errorf("迁移组件模板失败：%w", err)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if err = s.backfillEnvironmentAssetCatalogsTx(ctx, tx); err != nil {
		return nil, fmt.Errorf("初始化环境资产目录失败：%w", err)
	}
	if err = s.backfillBundledVersionTemplatesTx(ctx, tx); err != nil {
		return nil, fmt.Errorf("同步产品版本自带模板失败：%w", err)
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if err = auditpkg.InitAuditStorage(ctx, db); err != nil {
		return nil, fmt.Errorf("初始化审计分区失败：%w", err)
	}
	environment.SyncRuntimeSettingsFromDB(ctx, db)
	if cleaned, cerr := s.ProductVersionService().CleanupStaleImports(ctx); cerr != nil {
		slog.Warn("cleanup stale product version imports failed", "error", cerr)
	} else if cleaned > 0 {
		slog.Info("cleaned up stale importing product versions on startup", "count", cleaned)
	}
	return s, nil
}

func (s *Server) bindDeliveryLibrary() {
	o := &s.options.Delivery
	st := o.Storage
	// An explicitly injected test object store must report its own errors.
	if st.IsNative() || st.Endpoint != "" || st.DefaultBucket != "" || st.AccessKey != "" || st.SecretKey != "" {
		return
	}
	root := s.platformServer()
	envID := s.LegacyProject()
	credKey := root.options.Delivery.CredentialKey
	if credKey == "" {
		credKey = o.CredentialKey
	}
	resolver := func(ctx context.Context, tx *sql.Tx) (objectstore.ObjectStore, bool) {
		if tx != nil && s.DB == root.DB {
			return environment.ResolveObjectStore(ctx, tx, credKey, envID)
		}
		return environment.ResolveObjectStore(ctx, root.DB, credKey, envID)
	}
	if o.VersionSourceDir != "" || o.VersionSourceBucket != "" || o.TemplateTargetDir != "" || o.TemplateTargetBucket != "" {
		o.Storage = (objectstore.ObjectStore{}).WithResolver(resolver)
		return
	}
	s.autoBoundDelivery = true
	o.Storage = objectstore.Native(s.DB, s.LegacyAppID()).WithResolver(resolver)
	o.VersionSourceBucket = o.Storage.DefaultBucket
}

func (s *Server) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.routes, legacyAPIV1Prefix, spec, h)
}

// RegisteredAPIRoutes returns the server's declared /api/v1 routes.
func (s *Server) RegisteredAPIRoutes() []httpx.RouteSpec {
	if s.routes == nil {
		return nil
	}
	return s.routes.Specs()
}

// RegisteredLegacyRoutes returns all declared legacy routes registered with IAM authorization.
func (s *Server) RegisteredLegacyRoutes() []httpx.RouteSpec {
	if s.routes == nil {
		return nil
	}
	return s.routes.LegacySpecs()
}

func (s *Server) legacyRouteRegistry() *httpx.RouteRegistry {
	s.routesOnce.Do(func() {
		root := s.platformServer()
		authSvc := root.IAMService().WithScope(root.DB, s.options.SecureCookie, s.LegacyProject, s.LegacyAppID)
		s.routes = httpx.NewRouteRegistry(legacyAPIV1Prefix, authSvc.AuthorizeMiddleware)
	})
	return s.routes
}

// Startup recovery may create the version service before the HTTP mux.
// All cached services must capture the same registry that the mux will use.
func (s *Server) initAPIRoutes(iamSvc *iam.Service) {
	s.routesOnce.Do(func() {
		s.routes = httpx.NewRouteRegistry(legacyAPIV1Prefix, iamSvc.AuthorizeMiddleware)
	})
}

func (s *Server) agentControlDB() *sql.DB { return s.platformServer().DB }

func (s *Server) NodeService() *node.Service {
	root := s.platformServer()
	var rootNode *node.Service
	if root != s {
		rootNode = root.NodeService()
	}
	tr := s.DeployTransport()
	return &node.Service{
		DB:                      s.DB,
		RootDB:                  root.DB,
		Root:                    rootNode,
		IAM:                     s.IAMService(),
		Release:                 s.ReleaseService(),
		Routes:                  s.routes,
		SaltState:               &s.saltState,
		LegacyAPIV1Prefix:       legacyAPIV1Prefix,
		LegacyAgentPrefix:       legacyAgentPrefix,
		EnrollmentAgentBinary:   s.options.EnrollmentAgentBinary,
		CredentialKey:           s.options.Delivery.CredentialKey,
		FoundationSendFileRoute: ops.FoundationSendFileRoute,
		LegacyProject:           s.LegacyProject,
		LegacyAppID:             s.LegacyAppID,
		OpenScopedDB: func(ctx context.Context, env string) (*sql.DB, error) {
			scoped, err := root.legacyEnvironment(ctx, env)
			if err != nil {
				return nil, err
			}
			return scoped.db, nil
		},
		RoleEnvironmentSQL:       s.roleEnvironmentSQL,
		LegacyAccess:             s.legacyAccess,
		RecordLegacyAudit:        s.recordLegacyAudit,
		AuthorizeIACRoute:        tr.AuthorizeIACRoute,
		IsIACInstallProvision:    transport.IsIACInstallProvision,
		AuthorizeIACInstallClaim: tr.AuthorizeIACInstallClaim,
		CheckBasicScriptRules:    ops.CheckBasicScriptRules,
	}
}

func (s *Server) OpsService() *ops.Service {
	root := s.platformServer()
	credKey := root.options.Delivery.CredentialKey
	if credKey == "" {
		credKey = s.options.Delivery.CredentialKey
	}
	tr := s.DeployTransport()
	return &ops.Service{
		DB:                s.DB,
		RootDB:            root.DB,
		Node:              s.NodeService(),
		Storage:           s.options.Delivery.Storage,
		CredentialKey:     credKey,
		LegacyAgentPrefix: legacyAgentPrefix,
		LegacyProject:     s.LegacyProject,
		LegacyAppID:       s.LegacyAppID,
		LegacyAccess:      s.legacyAccess,
		OpenScopedEnv: func(ctx context.Context, env string) (*sql.DB, string, error) {
			scoped, err := root.legacyEnvironment(ctx, env)
			if err != nil {
				return nil, "", err
			}
			return scoped.db, scoped.server.LegacyAppID(), nil
		},
		AuthorizeIACRoute:     tr.AuthorizeIACRoute,
		AuthorizeIACComponent: tr.AuthorizeIACComponent,
		AllowModelFileHandoff: tr.AllowModelFileHandoff,
		AllowStackStatus:      s.StackOpsService().AllowStackStatus,
		SendModelFile:         tr.SendModelFile,
		SendStageArtifact:     root.sendKernelStageArtifact,
		ModelFileCredentialKey: func(project string) string {
			if project == s.LegacyProject() {
				return s.options.Delivery.CredentialKey
			}
			return s.environmentOptions(project).Delivery.CredentialKey
		},
	}
}

func (s *Server) processSaltFileJob(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.NodeService().ProcessSaltFiles(ctx)
}

func (s *Server) processOriginalSaltOp(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.NodeService().ProcessOriginalSaltOps(ctx)
}

func (s *Server) claimSaltFile(ctx context.Context) (saltjob.SaltFileWork, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return saltjob.SaltFileWork{}, err
	}
	return target.NodeService().ClaimSaltFile(ctx)
}

func (s *Server) currentSaltFileAuthority(ctx context.Context, w saltjob.SaltFileWork) (node.RegisteredSaltFile, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return node.RegisteredSaltFile{}, err
	}
	return target.NodeService().CurrentSaltFileAuthority(ctx, w)
}

func (s *Server) runSaltFileWork(ctx context.Context, w saltjob.SaltFileWork) node.SaltFileOutcome {
	target, err := s.installedServer(ctx)
	if err != nil {
		return s.NodeService().RunSaltFileWork(ctx, w)
	}
	return target.NodeService().RunSaltFileWork(ctx, w)
}

func (s *Server) finishSaltFile(ctx context.Context, w saltjob.SaltFileWork, out node.SaltFileOutcome) error {
	target, err := s.installedServer(ctx)
	if err != nil {
		return err
	}
	return target.NodeService().FinishSaltFile(ctx, w, out)
}

func (s *Server) finishSaltBackup(ctx context.Context, asset, version, claim, state string) error {
	target, err := s.installedServer(ctx)
	if err != nil {
		return err
	}
	return target.NodeService().FinishSaltBackup(ctx, asset, version, claim, state)
}

func (s *Server) processFoundationSaltJob(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.OpsService().ProcessFoundationSalt(ctx)
}

func (s *Server) ProcessFoundationSaltOp(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.OpsService().ProcessFoundationSaltOp(ctx)
}

func (s *Server) claimFoundationSalt(ctx context.Context) (ops.FoundationSaltWork, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return ops.FoundationSaltWork{}, err
	}
	return target.OpsService().ClaimFoundationSalt(ctx)
}

func (s *Server) foundationSaltDelivery(ctx context.Context, w ops.FoundationSaltWork) error {
	target, err := s.installedServer(ctx)
	if err != nil {
		return err
	}
	return target.OpsService().FoundationSaltDelivery(ctx, w)
}

func (s *Server) ExpireBasicJobs(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.OpsService().ExpireBasicJob(ctx)
}

func (s *Server) EnvironmentService() *environment.Service {
	root := s.platformServer()
	return &environment.Service{
		DB:                s.DB,
		RootDB:            root.DB,
		IAM:               s.IAMService(),
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		EnvironmentDSN:    s.options.EnvironmentDSN,
		Delivery:          s.options.Delivery,
		Maintenance:       s.options.Maintenance,
		ConfigWorkKeyLen:  len(s.options.ConfigCenter.WorkKey),
		IsRoot:            s.legacyRoot == nil,
		LegacyProject:     s.LegacyProject,
		LegacyAppID:       s.LegacyAppID,
		RootLegacyProject: func() string { return root.LegacyProject() },
		RootDeliveryOptions: func() wire.Options {
			return root.options.Delivery
		},
		OpenScopedDelivery: func(ctx context.Context, env string) (*sql.DB, string, wire.Options, error) {
			scoped, err := root.legacyEnvironment(ctx, env)
			if err != nil {
				return nil, "", wire.Options{}, err
			}
			return scoped.server.DB, scoped.server.LegacyAppID(), scoped.server.options.Delivery, nil
		},
		WithEnvTables: s.withEnvTablesTx,
		OnCreated: []func(ctx context.Context, tx *sql.Tx, envID string) error{
			func(ctx context.Context, tx *sql.Tx, envID string) error {
				if _, err := root.seedEnvironmentAssetCatalogTx(ctx, tx, envID); err != nil {
					return err
				}
				return root.syncReadyVersionTemplatesToEnvTx(ctx, tx, envID, "", "system")
			},
		},
	}
}

func (s *Server) seedEnvironmentAssetCatalogTx(ctx context.Context, tx *sql.Tx, envID string) (bool, error) {
	root := s.platformServer()
	appID := envID
	if envID == root.LegacyProject() {
		appID = root.LegacyAppID()
	}
	var seeded bool
	err := root.withEnvTablesTx(ctx, tx, envID, true, func() error {
		var seedErr error
		seeded, seedErr = cmdb.SeedAssetCatalog(ctx, tx, envID, appID, "system")
		return seedErr
	})
	return seeded, err
}

func (s *Server) backfillEnvironmentAssetCatalogsTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM env_environments ORDER BY id`)
	if err != nil {
		return err
	}
	var envIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		envIDs = append(envIDs, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, envID := range envIDs {
		seeded, err := s.seedEnvironmentAssetCatalogTx(ctx, tx, envID)
		if err != nil {
			return fmt.Errorf("环境 %s 出错：%w", envID, err)
		}
		if seeded {
			slog.Info("initialized environment asset catalog", "environment", envID)
		}
	}
	return nil
}

func (s *Server) IAMService() *iam.Service {
	if s.legacyRoot == nil && s.iamSvc != nil {
		return s.iamSvc
	}
	if root := s.platformServer(); root != nil && root.iamSvc != nil {
		return root.iamSvc.WithScope(s.DB, s.options.SecureCookie, s.LegacyProject, s.LegacyAppID)
	}
	svc, _ := iam.NewService(s.DB, s.options.SecureCookie, legacyAPIV1Prefix, originalSystem, s.LegacyProject, s.LegacyAppID)
	return svc
}

func (s *Server) EngineeringService() *engineering.Service {
	root := s.platformServer()
	iamSvc := s.IAMService()
	tr := s.DeployTransport()
	return &engineering.Service{
		DB:                s.DB,
		RootDB:            root.DB,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Delivery: engineering.DeliveryConfig{
			CredentialKey:        s.options.Delivery.CredentialKey,
			TemplateTargetDir:    s.options.Delivery.TemplateTargetDir,
			TemplateTargetBucket: s.options.Delivery.TemplateTargetBucket,
			VersionSourceDir:     s.options.Delivery.VersionSourceDir,
			VersionSourceBucket:  s.options.Delivery.VersionSourceBucket,
			Storage:              s.options.Delivery.Storage,
			ResolveDeliveryStorage: func(ctx context.Context) (wire.DeliveryStorageSettings, bool) {
				return environment.ResolveDeliveryStorage(ctx, root.DB, s.LegacyProject())
			},
		},
		AppDeploy:      s.options.AppDeploy,
		IACScriptRules: root.options.IACScriptRules,
		LegacyProject:  s.LegacyProject,
		LegacyAppID:    s.LegacyAppID,
		LegacyAccess:   s.legacyAccess,
		ProjectAuth:    iamSvc.Project,
		OpenEnvDB: func(ctx context.Context, project string) (*sql.DB, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return nil, nil, err
			}
			return scoped.DB, cleanup, nil
		},
		ObserveService:                      s.ObserveService,
		OpsService:                          s.OpsService,
		IACAgentBackend:                     s.IACAgentBackend,
		IACInstallMinionBackend:             s.IACInstallMinionBackend,
		ApproveModelFile:                    tr.ApproveModelFile,
		ModelFileRiskAllowed:                transport.ModelFileRiskAllowed,
		QueueIACBasicJob:                    transport.QueueIACBasicJob,
		TryStackStatusWriteLock:             ops.TryStackStatusWriteLock,
		ReserveRelease:                      s.ReleaseService().ReserveRelease,
		AuthorizeDeploymentAction:           s.authorizeDeploymentAction,
		AuthorizeRuntimeGlobalWrite:         s.authorizeRuntimeGlobalWrite,
		AuthorizeParameterDefaults:          s.authorizeParameterDefaults,
		AuthorizeDeploymentDictionary:       s.authorizeDeploymentDictionary,
		AuthorizeProtectedParameterDefaults: s.authorizeProtectedParameterDefaults,
		ReadTemplateValues:                  parameter.ReadTemplateValues,
		ReadTemplateApplicationValues:       parameter.ReadTemplateApplicationValues,
		ResolveTemplateServiceParameters:    parameter.ResolveTemplateServiceParameters,
		CaptureTemplateServiceParameters:    parameter.CaptureTemplateServiceParameters,
	}
}

func (s *Server) ProcessEngineering(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.EngineeringService().ProcessEngineering(ctx)
}

func (s *Server) ProcessEngineeringCheck(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.EngineeringService().ProcessEngineeringCheck(ctx)
}

func (s *Server) ProcessEngineeringTemplates(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.EngineeringService().ProcessEngineeringTemplates(ctx)
}

func (s *Server) runNodeServiceCheck(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
	target, cleanup, err := s.openStackOpsScope(ctx, project)
	if err != nil {
		return observe.CheckRun{}, err
	}
	defer cleanup()
	return target.EngineeringService().RunNodeServiceCheck(ctx, project, actor, def, targetHosts, triggerType, triggerRef)
}

func (s *Server) openStackOpsScope(ctx context.Context, project string) (*Server, func(), error) {
	root := s.platformServer()
	if project == "" {
		project = root.LegacyProject()
	}
	if root.options.EnvironmentDSN == "" && project == root.LegacyProject() {
		return root, func() {}, nil
	}
	scoped, err := root.legacyEnvironment(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	return scoped.server, func() {}, nil
}

func (s *Server) auditPlatformEvent(ctx context.Context, project, actor, action, target string) error {
	return auditpkg.RecordEnvSimple(ctx, s.platformServer().DB, project, actor, action, target)
}

func (s *Server) DeployTransport() *transport.Service {
	root := s.platformServer()
	scriptRules := make([]contract.IACScriptRule, 0, len(root.options.IACScriptRules))
	for _, r := range root.options.IACScriptRules {
		scriptRules = append(scriptRules, r)
	}
	return &transport.Service{
		DB:                s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		ScriptRules:       scriptRules,
		AdmitsFile:        root.options.IACFileRules.AdmitsModelFile,
		LegacyProject:     s.LegacyProject,
		LegacyAppID:       s.LegacyAppID,
		RootLegacyProject: root.LegacyProject,
		RootLegacyAppID:   root.LegacyAppID,
		OpsService:        s.OpsService,
		BasicAgentTx: func(r *http.Request) (*sql.Tx, ops.BasicNodeIdentity, error) {
			return s.OpsService().BasicAgentTx(r)
		},
		QueueNodeProvisionTx: func(ctx context.Context, tx *sql.Tx, project, actor, nodeID, action, targetVersion, explicitID string) (string, error) {
			return s.NodeService().QueueNodeProvisionTx(ctx, tx, project, actor, nodeID, action, targetVersion, explicitID)
		},
		ScopeForEnvironment: func(env string) *transport.Service {
			if s.LegacyProject() == env {
				return s.DeployTransport()
			}
			return (&Server{DB: s.DB, options: s.environmentOptions(env), legacyRoot: root}).DeployTransport()
		},
		AuthorizeDeploymentAction:           s.authorizeDeploymentAction,
		AuthorizeParameterDefaults:          s.authorizeParameterDefaults,
		AuthorizeDeploymentDictionary:       s.authorizeDeploymentDictionary,
		AuthorizeProtectedParameterDefaults: s.authorizeProtectedParameterDefaults,
		StackConfigClaimAllowed:             depstack.StackConfigClaimAllowed,
		ModelFileClaimAllowed: func(ctx context.Context, tx *sql.Tx, env string, order contract.ModelFileOrder, host, target, credentialKey string, observation bool) (bool, bool, error) {
			provider := s.options.AppDeploy
			if env != s.LegacyProject() {
				provider = s.environmentOptions(env).AppDeploy
			}
			return modelfile.ModelFileClaimAllowed(ctx, tx, order, host, target, provider, credentialKey, observation)
		},
		ModelInstallClaimAllowed: func(ctx context.Context, tx *sql.Tx, project, app, actor, action, modelJob, modelTask, targetID string) (bool, bool, error) {
			provider := root.options.AppDeploy
			if project != root.LegacyProject() {
				provider = root.environmentOptions(project).AppDeploy
			}
			return install.ModelInstallClaimAllowed(ctx, tx, app, actor, action, modelJob, modelTask, targetID, provider)
		},
	}
}

func (s *Server) IACAgentBackend() contract.IACAgentOperations {
	t := s.DeployTransport()
	return contract.IACAgentOperations{
		Authorize:    t.AuthorizeIACComponent,
		Files:        s.options.IACFileRules,
		ModelFiles:   t.ModelFileTransport(),
		ModelScripts: t.ModelScriptTransport(),
		Scripts:      s.options.IACScriptRules,
		Nodes:        t.NativeIACNodes,
		SaltNodes:    t.SaltIACNodes,
	}
}

func (s *Server) IACInstallMinionBackend() contract.IACInstallMinionBackend {
	return s.DeployTransport().IACInstallMinionBackend()
}

func (s *Server) StackOpsService() *stackops.Service {
	root := s.platformServer()
	return &stackops.Service{
		DB:                s.DB,
		RootDB:            root.DB,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		StackStatusRules:  root.options.StackStatusRules,
		LegacyProject:     s.LegacyProject,
		LegacyAppID:       s.LegacyAppID,
		ProjectAuth:       s.IAMService().Project,
		OpenEnvScope: func(ctx context.Context, project string) (stackops.EnvScope, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return stackops.EnvScope{}, nil, err
			}
			return stackops.EnvScope{
				DB:      scoped.DB,
				AppID:   scoped.LegacyAppID(),
				Service: scoped.StackOpsService(),
			}, cleanup, nil
		},
		ScopeForEnv: func(env string) *stackops.Service {
			if s.LegacyProject() == env {
				return s.StackOpsService()
			}
			return (&Server{options: s.environmentOptions(env), legacyRoot: root}).StackOpsService()
		},
		OpsService:             s.OpsService,
		AuthorizeIACRoute:      s.DeployTransport().AuthorizeIACRoute,
		QueueIACBasicJob:       transport.QueueIACBasicJob,
		RunNodeServiceCheck:    s.runNodeServiceCheck,
		AuditPlatformEvent:     s.auditPlatformEvent,
		SelectMemberSteps:      deployapi.StackOpsMemberSteps,
		ReadStackSharedParams:  deployapi.StackOpsSharedParams,
		GetTemplateStackOpsTx:  depstack.GetTemplateStackOpsTx,
		SaveTemplateStackOpsTx: depstack.SaveTemplateStackOpsTx,
		ResolveStackOpsForStack: func(ctx context.Context, tx *sql.Tx, app, stackID string) (map[string]any, contract.StackOpsConfig, error) {
			doc, cfg, err := depstack.ResolveStackOpsForStackTx(ctx, tx, app, stackID)
			return map[string]any(doc), cfg, err
		},
		ResolveStackParamMapping: func(stack map[string]any, mappings map[string]string) map[string]string {
			return depstack.ResolveStackParamMappings(stack, mappings)
		},
		UpdateStackCheckResultTx: depstack.UpdateStackCheckResultTx,
		ReadStackStatusTarget:    depstack.ReadStackStatusTarget,
		IsStackStatusRejection:   depstack.IsStackStatusRejection,
		RecordExternalChange:     root.SiteService().RecordExternalChangeIfTracked,
	}
}

func (s *Server) runStackOpsChecks(ctx context.Context, app, actor, stackID, hostName, address string, checks []contract.StackOpsCheck) ([]observe.CheckResult, string, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return nil, "", err
	}
	return target.StackOpsService().RunStackOpsChecks(ctx, app, actor, stackID, hostName, address, checks)
}

func (s *Server) ReleaseService() *release.Service {
	return &release.Service{
		DB:                  s.DB,
		LegacyAPIV1Prefix:   legacyAPIV1Prefix,
		LegacyAgentPrefix:   legacyAgentPrefix,
		Routes:              s.routes,
		SoftwarePackageRoot: s.options.SoftwarePackageRoot,
		CredentialKey:       s.options.Delivery.CredentialKey,
		WithEnvTables:       s.withEnvTablesTx,
		ProjectAuth:         s.IAMService().Project,
		RecordAgentInventory: func(w http.ResponseWriter, r *http.Request) {
			s.NodeService().RecordReleaseAgentInventory(w, r)
		},
		NodeBusyCheck: func(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
			inFlight, err := node.NodeLifecycleInFlight(ctx, tx, nodeID)
			if err != nil || inFlight {
				return inFlight, err
			}
			return enroll.ProvisionInFlight(ctx, tx, nodeID)
		},
		RequireHosts: func(ctx context.Context, tx *sql.Tx, envID string, hosts []string) error {
			return node.RequireHostsInEnvironment(ctx, tx, envID, hosts)
		},
		OpenObjectStoreArtifact: s.platformServer().openObjectStoreArtifact,
	}
}

func (s *Server) FlowService() *flow.Service {
	return &flow.Service{
		DB:                s.DB,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		ProjectAuth:       s.IAMService().Project,
		Releases:          s.ReleaseService(),
	}
}

func (s *Server) ApprovalService() *approval.Service {
	root := s.platformServer()
	credKey := root.options.Delivery.CredentialKey
	if credKey == "" {
		credKey = s.options.Delivery.CredentialKey
	}
	iamSvc := s.IAMService()
	return &approval.Service{
		DB:                s.DB,
		LegacyProject:     s.LegacyProject(),
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		CredentialKey:     credKey,
		WebhookHTTP:       root.approvalWebhookHTTP,
		SecureCookie:      s.options.SecureCookie,
		ActorAuth:         iamSvc.Actor,
		ProjectAuth:       iamSvc.Project,
		BusinessEnv: func(r *http.Request, actor string) (string, error) {
			env, err := s.EnvironmentService().BusinessEnvironment(r, actor)
			return env.ID, err
		},
		LockLocalSession: iam.LockLocalSession,
		DecideCheckpoint: flow.DecideCheckpointTx,
	}
}

func (s *Server) GatewayService() *gateway.NativeService {
	root := s.platformServer()
	return &gateway.NativeService{
		DB:                s.DB,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		Upstreams:         s.upstreams,
		TLSConfig:         root.options.GatewayUpstreamTLS,
		DefaultUpstreams: func(ctx context.Context, envID string) map[string]*url.URL {
			return environment.ResolveUpstreamDefaults(ctx, root.DB, envID)
		},
		ProjectAuth: s.IAMService().Project,
		WithEnvTx: func(ctx context.Context, tx *sql.Tx, environment string, createIfMissing bool, fn func(appID string) error) error {
			if environment == "" {
				environment = root.LegacyProject()
			}
			appID := environment
			if environment == root.LegacyProject() {
				appID = root.LegacyAppID()
			}
			var namespace string
			err := tx.QueryRowContext(ctx, "SELECT namespace FROM env_storages WHERE environment_id=$1", environment).Scan(&namespace)
			if errors.Is(err, sql.ErrNoRows) {
				if !createIfMissing {
					return gateway.ErrEnvNotInitialized
				}
				_, namespace, err = prepareEnvironmentStorage(ctx, tx, environment)
				if err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			return store.WithEnvironmentScope(ctx, tx, namespace, func() error { return fn(appID) })
		},
	}
}

func (s *Server) ExecutionService() *execution.Service {
	root := s.platformServer()
	siteSvc := root.SiteService()
	root.scopeMu.Lock()
	defer root.scopeMu.Unlock()
	if root.execSvc == nil {
		reg := execution.NewRegistry()
		execution.RegisterBuiltins(reg, root.buildExecutionAdapter())
		reg.MustRegister(&apicall.Platform{DB: root.DB, Key: root.options.Delivery.CredentialKey, MainEnv: root.LegacyProject(), MainApp: root.LegacyAppID(), Send: apicall.SendHTTPS})
		reg.Register(&k8s.ContainerDeployExecutor{
			DB:            root.DB,
			CredentialKey: root.options.Delivery.CredentialKey,
			SiteService:   siteSvc,
			LoadParamSnapshot: func(ctx context.Context, snapshotID, serviceName string) (map[string]string, error) {
				snap, err := workflow.LoadParamSnapshotByID(ctx, root.DB, root.options.Delivery.CredentialKey, snapshotID)
				if err != nil {
					return nil, err
				}
				return workflow.FlattenSnapshotParams(snap.Plain, serviceName), nil
			},
		})
		root.execSvc = execution.NewService(execution.Options{
			DB:                root.DB,
			Registry:          reg,
			Routes:            root.routes,
			LegacyAPIV1Prefix: legacyAPIV1Prefix,
			ProjectAuth:       root.IAMService().Project,
			OnTargetTerminal: func(ctx context.Context, tx *sql.Tx, run execution.Run, step execution.Step, target execution.Target) error {
				if run.Kind == execution.KindDeliveryPlan || run.Kind == execution.KindDeliveryVerify {
					return root.WorkflowService().ApplyTargetResultTx(ctx, tx, run, step, target)
				}
				// B09: Record out-of-band host changes (deploy_stack / ops_job / release) against hosts tracked in delivery_live_inventory.
				if run.Kind != execution.KindServiceCheck && target.TargetKind == execution.TargetHost &&
					target.Status != execution.StatusSkipped && target.Status != execution.StatusCancelled {
					sourceKind := "ops_job"
					switch run.Kind {
					case execution.KindTemplate:
						sourceKind = "deploy_stack"
					case execution.KindRelease:
						sourceKind = "release"
					case execution.KindOpsJob:
						sourceKind = "ops_job"
					}
					summary := strings.TrimSpace(run.Name)
					if summary == "" {
						summary = strings.TrimSpace(step.Name)
					}
					return siteSvc.RecordExternalChangeIfTrackedTx(ctx, tx, run.EnvID, target.TargetKey, sourceKind, run.ID, summary, run.Actor)
				}
				return nil
			},
			OnRunTerminal: func(ctx context.Context, tx *sql.Tx, run execution.Run) error {
				if run.Kind == execution.KindDeliveryPlan || run.Kind == execution.KindDeliveryVerify {
					return root.WorkflowService().ApplyRunTerminalTx(ctx, tx, run)
				}
				return nil
			},
		})
	}
	return root.execSvc
}

func (s *Server) ProductVersionService() *version.Service {
	root := s.platformServer()
	root.scopeMu.Lock()
	defer root.scopeMu.Unlock()
	if root.verSvc == nil {
		iamSvc := root.IAMService()
		root.initAPIRoutes(iamSvc)
		root.verSvc = version.NewService(version.Options{
			DB:                root.DB,
			KitRoot:           root.options.Delivery.VersionSourceDir,
			ArtifactStoreRoot: root.options.SoftwarePackageRoot,
			Routes:            root.routes,
			LegacyAPIV1Prefix: legacyAPIV1Prefix,
			AccountAdmin:      iamSvc.AccountAdmin,
			ActorAuth:         iamSvc.Actor,
			ProjectAuth:       iamSvc.Project,
			OpenEnvDB: func(ctx context.Context, envID string) (*sql.DB, string, error) {
				target, err := root.OpenEnvironment(ctx, envID)
				if err != nil {
					return nil, "", err
				}
				return target.DB, target.LegacyAppID(), nil
			},
			OnVersionImported: func(ctx context.Context, pv version.ProductVersion, actorID string) error {
				k8sErr := k8s.ProposeManifestsOnVersionImport(ctx, root.DB, pv, actorID)
				tplErr := root.syncVersionTemplatesOnImport(ctx, pv, actorID)
				return errors.Join(k8sErr, tplErr)
			},
			OnVersionEnvSync: func(ctx context.Context, envID string, pv version.ProductVersion, actorID string) error {
				return root.SyncVersionTemplatesForEnv(ctx, envID, pv, actorID)
			},
		})
	}
	return root.verSvc
}

func (s *Server) SiteService() *site.Service {
	root := s.platformServer()
	verSvc := root.ProductVersionService()
	root.scopeMu.Lock()
	defer root.scopeMu.Unlock()
	if root.siteSvc == nil {
		iamSvc := root.IAMService()
		root.siteSvc = site.NewService(site.Options{
			DB:                root.DB,
			CredentialKey:     root.options.Delivery.CredentialKey,
			VersionService:    verSvc,
			PrecheckMaxAge:    root.options.Delivery.PrecheckMaxAge,
			Routes:            root.routes,
			LegacyAPIV1Prefix: legacyAPIV1Prefix,
			ProjectAuth:       iamSvc.Project,
			OpenEnvDB: func(ctx context.Context, envID string) (*sql.DB, string, error) {
				target, err := root.OpenEnvironment(ctx, envID)
				if err != nil {
					return nil, "", err
				}
				return target.DB, target.LegacyAppID(), nil
			},
		})
		root.siteSvc.OnSitePlanSaved = func(ctx context.Context, envID, product, versionID string, bindings []site.ServiceBinding, actorID string) {
			if len(bindings) == 0 {
				return
			}
			verID := strings.TrimSpace(versionID)
			if verID == "" && strings.TrimSpace(product) != "" {
				_ = root.DB.QueryRowContext(ctx, `SELECT id FROM delivery_product_versions WHERE product=$1 AND status='ready' ORDER BY created_at DESC LIMIT 1`, strings.TrimSpace(product)).Scan(&verID)
			}
			if verID == "" {
				return
			}
			pv, err := verSvc.GetVersion(ctx, verID)
			if err != nil {
				return
			}
			bound := make(map[string]bool, len(bindings))
			for _, b := range bindings {
				bound[strings.TrimSpace(b.ServiceName)] = true
			}
			for _, sv := range pv.Services {
				if !bound[sv.Name] || (sv.DeployMode != "container" && strings.TrimSpace(sv.ContainerManifest) == "") {
					continue
				}
				var existingCnt int
				_ = root.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_k8s_manifest_revisions WHERE env_id=$1 AND service_name=$2`, envID, sv.Name).Scan(&existingCnt)
				if existingCnt > 0 {
					continue
				}
				_, content, _, ferr := version.LoadVersionFileContent(ctx, root.DB, pv.ID, sv.Name, "container_manifest")
				if ferr == nil && strings.TrimSpace(content) != "" {
					_, _, _ = k8s.CreateVersionProposal(ctx, root.DB, envID, sv.Name, pv.ID, pv.Version, content, actorID)
				}
			}
		}
	}
	return root.siteSvc
}

func (s *Server) WorkflowService() *workflow.Service {
	root := s.platformServer()
	verSvc := root.ProductVersionService()
	siteSvc := root.SiteService()
	execSvc := root.ExecutionService()
	root.scopeMu.Lock()
	defer root.scopeMu.Unlock()
	if root.wfSvc == nil {
		iamSvc := root.IAMService()
		root.wfSvc = workflow.NewService(workflow.Options{
			DB:                root.DB,
			CredentialKey:     root.options.Delivery.CredentialKey,
			VersionService:    verSvc,
			SiteService:       siteSvc,
			ExecutionService:  execSvc,
			Routes:            root.routes,
			LegacyAPIV1Prefix: legacyAPIV1Prefix,
			ProjectAuth:       iamSvc.Project,
			ActorAuth:         iamSvc.Actor,
			VerifyProtectedTargets: func(ctx context.Context, envID, _, _ string, hosts []string) error {
				scoped, cleanup, err := root.openStackOpsScope(ctx, envID)
				if err == nil && scoped != nil && scoped.DB != nil {
					defer cleanup()
					return node.RequireHostsInEnvironment(ctx, root.DB, envID, hosts, scoped.DB)
				}
				return node.RequireHostsInEnvironment(ctx, root.DB, envID, hosts)
			},
		})
	}
	return root.wfSvc
}

func (s *Server) NotificationService() *notification.Service {
	root := s.platformServer()
	return &notification.Service{
		DB: root.DB, IAM: root.IAMService(), CredentialKey: root.options.Delivery.CredentialKey,
		Policy: func(ctx context.Context, tx *sql.Tx) (outbound.OutboundPolicy, error) {
			if tx != nil {
				return environment.ReadOutboundPolicyTx(ctx, tx)
			}
			return environment.ReadOutboundPolicyStrict(ctx, root.DB)
		},
		CheckSource: observe.LockNotificationCheck, ScheduleSource: flow.LockNotificationSchedule,
	}
}

func (s *Server) ObserveService() *observe.Service {
	iamSvc := s.IAMService()
	root := s.platformServer()
	return &observe.Service{
		PrecheckMaxAge: root.SiteService().EffectivePrecheckMaxAge,
		Trends: executions.TrendService{
			InEnvironment: root.roleEnvironmentSQL,
			Jobs:          ops.VisitStandaloneJobsTx,
			Checks:        observe.VisitCheckRunsTx,
			Engineering:   engineering.VisitRunsTx,
			Stacks:        depstack.VisitRunsTx,
		},
		DB:                s.DB,
		OpenEnvDB:         root.OpenEnvironmentDB,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		ProjectAuth:       iamSvc.Project,
		ActorAuth:         iamSvc.Actor,
		NodeCheckRunner:   s.runNodeServiceCheck,
	}
}

func (s *Server) UpgradeService() *upgrade.Service {
	return &upgrade.Service{
		DB:               s.DB,
		Source:           s.options.Upgrade,
		AccountAdmin:     s.IAMService().AccountAdmin,
		LockLocalSession: iam.LockLocalSession,
		AccountEvent:     iam.AccountEvent,
	}
}

// MigrateSchema applies all schema migrations and seeds built-in roles and audit
// partitions without requiring initial administrator credentials (方案 10.2).
func MigrateSchema(ctx context.Context, db *sql.DB, installedEnv string) error {
	if strings.TrimSpace(installedEnv) == "" {
		installedEnv = defaultInstalledEnvironment
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901648)"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "SELECT set_config('hiops.installed_environment',$1,true)", installedEnv); err != nil {
		return err
	}
	if err = ApplySchema(ctx, tx); err != nil {
		return fmt.Errorf("初始化数据库结构失败：%w", err)
	}
	if err = iam.SeedBuiltinRolesTx(ctx, tx); err != nil {
		return fmt.Errorf("初始化内置身份角色失败：%w", err)
	}
	if err = upgradeRegisteredEnvironmentStoragesTx(ctx, tx); err != nil {
		return fmt.Errorf("升级环境存储失败：%w", err)
	}
	var hasInstalledEnv bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)", installedEnv).Scan(&hasInstalledEnv); err != nil {
		return err
	}
	if hasInstalledEnv {
		_, instNS, err := prepareEnvironmentStorage(ctx, tx, installedEnv)
		if err != nil {
			return fmt.Errorf("准备已有环境存储失败：%w", err)
		}
		if err = store.WithEnvironmentScope(ctx, tx, instNS, func() error {
			if _, err := observe.MigrateLegacyServiceChecksTx(ctx, tx, installedEnv, "system"); err != nil {
				return fmt.Errorf("迁移旧服务检查失败：%w", err)
			}
			if _, err := model.MigrateComponentTemplatesTx(ctx, tx); err != nil {
				return fmt.Errorf("迁移组件模板失败：%w", err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if err = auditpkg.InitAuditStorage(ctx, db); err != nil {
		return fmt.Errorf("初始化审计分区失败：%w", err)
	}
	return nil
}

func NewChildWithRoot(root *Server, options Options) *Server {
	return &Server{legacyRoot: root, options: options, approvalWebhookHTTP: options.ApprovalWebhookHTTP}
}

func NewWithDB(db *sql.DB, options Options) *Server {
	return &Server{DB: db, options: options, approvalWebhookHTTP: options.ApprovalWebhookHTTP}
}

func (s *Server) SetApprovalWebhookHTTP(cfg *approval.WebhookHTTPConfig) {
	s.platformServer().approvalWebhookHTTP = cfg
}

func (s *Server) OpenEnvironmentDB(ctx context.Context, envID string) (*sql.DB, error) {
	scope, err := s.legacyEnvironment(ctx, envID)
	if err != nil {
		return nil, err
	}
	return scope.db, nil
}

func (s *Server) OpenEnvironment(ctx context.Context, envID string) (*Server, error) {
	scope, err := s.legacyEnvironment(ctx, envID)
	if err != nil {
		return nil, err
	}
	return scope.server, nil
}

func (s *Server) ServerOptions() Options { return s.options }

// OpenAPIDocument builds the OpenAPI 3.1.0 specification for all registered /api/v1 routes.
func (s *Server) OpenAPIDocument() openapi.Document {
	return openapi.Build(s.RegisteredAPIRoutes())
}

// CollectOpenAPIDocument constructs an offline route table with no DB dependency so build-time
// generators (tools/genapitypes) can emit TypeScript types deterministically.
func CollectOpenAPIDocument() openapi.Document {
	doc, _ := CollectOpenAPIWithSpecs()
	return doc
}

// CollectOpenAPIWithSpecs assembles the OpenAPI document together with registered /api/v1 RouteSpecs without a DB.
func CollectOpenAPIWithSpecs() (openapi.Document, []httpx.RouteSpec) {
	srv := &Server{}
	_ = srv.Handler(nil)
	return srv.OpenAPIDocument(), srv.routes.Specs()
}

type siteHandlerKey struct{}

// Handler shares the server's API registrations and stateful services. The
// optional site belongs to this handler, not to the first caller.
func (s *Server) Handler(site http.Handler) http.Handler {
	s.handlerOnce.Do(func() { s.handler = s.buildHandler() })
	if site == nil {
		return s.handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), siteHandlerKey{}, site)))
	})
}

func (s *Server) buildHandler() http.Handler {
	m := http.NewServeMux()
	iamSvc := s.IAMService()
	s.initAPIRoutes(iamSvc)
	s.routes.SetIdempotency(s.DB, httpx.DefaultIdempotencyTTL, func(r *http.Request) string {
		if actor, err := iamSvc.SessionActor(r); err == nil && actor.ID != "" {
			return actor.ID
		}
		return httpx.ClientIPKey(r)
	})
	iamSvc.Routes = s.routes
	iamSvc.ActiveEnvironment = func(r *http.Request, actorID string) (string, error) {
		env, err := s.EnvironmentService().BusinessEnvironment(r, actorID)
		if err != nil {
			return "", err
		}
		return env.ID, nil
	}
	iamSvc.SiteBootstrap = func(ctx context.Context, version string, isAdmin bool) any {
		return environment.BuildBootstrapSiteInfo(ctx, s.DB, version, isAdmin)
	}
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { httpx.WriteJSON(w, 200, map[string]bool{"ok": true}) })
	m.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if s.DB.PingContext(ctx) != nil {
			httpx.Fail(w, 503, "数据库暂不可用")
			return
		}
		// Not ready while the schema is behind this build (migration still running) or ahead
		// of it (an older build left serving after an upgrade).
		applied, err := store.SchemaVersion(ctx, s.DB)
		if err != nil {
			httpx.Fail(w, 503, "数据库暂不可用")
			return
		}
		if want := latestSchemaVersion(); applied != want {
			httpx.Fail(w, 503, fmt.Sprintf("数据库版本 %d 与程序需要的版本 %d 不一致", applied, want))
			return
		}
		httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
	})
	iamSvc.RegisterIdentity(m)
	iamSvc.RegisterRBAC(m)
	iamSvc.RegisterAuthSecurity(m)
	iamSvc.RegisterTokens(m)
	iamSvc.RegisterNativeAccounts(m)
	envSvc := s.EnvironmentService()
	envSvc.RegisterSystemEnvironments(m)
	s.registerDeclared(m, httpx.RouteSpec{Summary: "读取页头当前账号", Method: "GET", Pattern: "/ui/header/user", Scope: httpx.ScopeAuthenticated}, iamSvc.LegacyPortalCurrentUser)
	s.registerDeclared(m, httpx.RouteSpec{Summary: "读取页头应用列表", Method: "GET", Pattern: "/ui/header/apps", Scope: httpx.ScopeAuthenticated}, iamSvc.LegacyPortalApps)
	legacyRoutes := s.newLegacyRoutes()
	auditPages := auditpkg.PageService{DB: s.DB, ProjectAuth: iamSvc.Project}
	s.registerDeclared(m, httpx.RouteSpec{Summary: "分页查询当前环境的审计事件", Method: "GET", Pattern: "/environments/{project}/audit/page", Permission: perm.PermAuditLogRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, auditPages.ProjectAudit)
	auditSearch := auditpkg.SearchService{DB: s.DB, PlatformAuth: iamSvc.Actor, ProjectAuth: iamSvc.Project}
	s.registerDeclared(m, httpx.RouteSpec{Summary: "检索平台审计日志", Method: "GET", Pattern: "/system/audit-logs", Permission: perm.PermSystemOpLogRead, Scope: httpx.ScopePlatform}, auditSearch.ListPlatformAuditLogs)
	s.registerDeclared(m, httpx.RouteSpec{Summary: "检索环境审计日志", Method: "GET", Pattern: "/environments/{project}/audit-logs", Permission: perm.PermAuditLogRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, auditSearch.ListEnvAuditLogs)
	envDBOpener := func(ctx context.Context, project string) (*sql.DB, func(), error) {
		scoped, cleanup, err := s.openStackOpsScope(ctx, project)
		if err != nil {
			return nil, nil, err
		}
		return scoped.DB, cleanup, nil
	}
	dictSvc := configcenter.UnifiedDictionaryService{
		ControlDB:   s.DB,
		EnvDB:       envDBOpener,
		ProjectAuth: iamSvc.Project,
	}
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/dictionaries", Permission: perm.PermConfigItemRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.List)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/dictionaries/export", Permission: perm.PermConfigItemRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.Export)
	s.registerDeclared(m, httpx.RouteSpec{Summary: "导入字典工作簿", Request: configcenter.DictionaryWorkbookUpload{}, RequestMediaType: "multipart/form-data", Method: "POST", Pattern: "/environments/{project}/dictionaries/import", Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.Import)
	s.registerDeclared(m, httpx.RouteSpec{Summary: "新建数据字典项", Request: configcenter.ConfigDictionaryCreateRequest{}, Method: "POST", Pattern: "/environments/{project}/dictionaries", Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.Create)
	s.registerDeclared(m, httpx.RouteSpec{Summary: "更新数据字典项", Request: configcenter.ConfigDictionaryUpdateRequest{}, Method: "PUT", Pattern: "/environments/{project}/dictionaries/{id}", Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.Update)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/dictionaries/{id}", Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.Delete)
	ruleSvc := artifact.UnifiedArtifactRulesService{
		ControlDB:   s.DB,
		EnvDB:       envDBOpener,
		ProjectAuth: iamSvc.Project,
	}
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/artifact-rulesets", Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery", Summary: "查询制品规则集列表"}, ruleSvc.ListRulesets)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/environments/{project}/artifact-rulesets", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery", Summary: "新建制品规则集", Request: artifact.ArtifactRulesetInput{}, Response: artifact.ArtifactRulesetRecord{}}, ruleSvc.CreateRuleset)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/environments/{project}/artifact-rulesets/{id}", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery", Summary: "修改制品规则集", Request: artifact.ArtifactRulesetInput{}, Response: artifact.ArtifactRulesetRecord{}}, ruleSvc.UpdateRuleset)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/artifact-rulesets/{id}", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery", Summary: "删除制品规则集"}, ruleSvc.DeleteRuleset)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/artifact-rules", Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery", Summary: "查询制品路径规则列表"}, ruleSvc.ListRules)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/environments/{project}/artifact-rules", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery", Summary: "新建制品路径规则", Request: artifact.ArtifactRuleInput{}, Response: artifact.ArtifactRuleRecord{}}, ruleSvc.CreateRule)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/environments/{project}/artifact-rules/{id}", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery", Summary: "修改制品路径规则", Request: artifact.ArtifactRuleInput{}, Response: artifact.ArtifactRuleRecord{}}, ruleSvc.UpdateRule)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/artifact-rules/{id}", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "delivery", Summary: "删除制品路径规则"}, ruleSvc.DeleteRule)
	softArtSvc := software.UnifiedArtifactService{
		ControlDB: s.DB,
		EnvDB:     envDBOpener,
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, role string) (string, bool) {
			actor, ok := iamSvc.Project(w, r, role)
			return actor.ID, ok
		},
	}
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/software-artifacts", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, softArtSvc.List)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/software-artifacts/{id}", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, softArtSvc.Get)
	s.registerDeclared(m, httpx.RouteSpec{Summary: "登记软件制品", Request: software.SoftwareArtifactCreateRequest{}, Method: "POST", Pattern: "/environments/{project}/software-artifacts", Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, softArtSvc.Create)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/software-artifacts/{id}", Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, softArtSvc.Delete)
	relSvc := s.ReleaseService()
	relSvc.RegisterCatalog(m)
	nodeSvc := s.NodeService()
	nodeSvc.RegisterNodeEnrollment(m)
	relSvc.RegisterRoutes(m)
	s.OpsService().RegisterBasicAgent(m)
	nodeSvc.RegisterNodeLifecycle(m)
	nodeSvc.RegisterPeerProbeAPI(m)
	nodeSvc.RegisterNodeProvision(m)
	s.registerDeclared(m, httpx.RouteSpec{Summary: "续读指定发布的事件流", Method: "GET", Pattern: "/environments/{project}/releases/{release}/events", Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, relSvc.ReleaseEvents)
	relSvc.RegisterChanges(m)
	cmdbSvc := &cmdb.NativeService{
		DB:                s.DB,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		ProjectAuth:       iamSvc.Project,
		LegacyAppID:       s.LegacyAppID,
		OpenScopedAppDB: func(ctx context.Context, project string) (*sql.DB, string, error) {
			root := s.platformServer()
			if project == "" {
				project = root.LegacyProject()
			}
			if root.options.EnvironmentDSN == "" && project == root.LegacyProject() {
				return root.DB, root.LegacyAppID(), nil
			}
			scoped, err := root.legacyEnvironment(ctx, project)
			if err != nil {
				return nil, "", err
			}
			return scoped.db, scoped.server.LegacyAppID(), nil
		},
	}
	cmdbSvc.RegisterNativeRoutes(m)
	envSvc.RegisterEnvironment(m)
	flowSvc := s.FlowService()
	flowSvc.RegisterFlows(m)
	flowSvc.RegisterSchedules(m)
	observeSvc := s.ObserveService()
	observeSvc.RegisterRoutes(m)
	compatibility := s.registerCompatibilityWindow(m)
	s.NotificationService().RegisterRoutes(m, s.routes)
	s.registerSchedulerRoutes(m)
	upgrade.LeftoverAPI{
		DB:               s.DB,
		Routes:           s.routes,
		Actor:            iamSvc.Actor,
		RegisterDeclared: s.registerDeclared,
	}.RegisterRoutes(m)
	s.UpgradeService().RegisterV1Routes(m, s.routes, legacyAPIV1Prefix)
	openEnvDB := func(ctx context.Context, envID string) (*sql.DB, string, error) {
		target, err := s.platformServer().OpenEnvironment(ctx, envID)
		if err != nil {
			return nil, "", err
		}
		return target.DB, target.LegacyAppID(), nil
	}
	catalog.V1API{
		ControlDB:         s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       iamSvc.Project,
		OpenEnvDB:         openEnvDB,
	}.RegisterRoutes(m)
	configcenter.V1API{
		ControlDB:         s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       iamSvc.Project,
		OpenEnvDB:         openEnvDB,
	}.RegisterRoutes(m)
	saltapi.NewService(saltapi.Options{
		ControlDB:         s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       iamSvc.Project,
		OpenEnvDB:         openEnvDB,
	}).RegisterRoutes(m)
	s.StackOpsService().RegisterRoutes(m)
	execSvc := s.ExecutionService()
	execSvc.RegisterRoutes(m)
	s.ProductVersionService().RegisterRoutes(m)
	siteSvc := s.SiteService()
	siteSvc.RegisterRoutes(m)
	parameter.API{
		ControlDB:         s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		EnvDB:             envDBOpener,
		ProjectAuth:       iamSvc.Project,
	}.RegisterRoutes(m)
	k8s.API{
		DB:                s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		SiteService:       siteSvc,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       iamSvc.Project,
	}.RegisterRoutes(m)
	kitting.ImageAPI{
		ProjectAuth: iamSvc.Project,
		Open: func(ctx context.Context, env string) (*sql.DB, wire.Options, error) {
			target, err := s.platformServer().OpenEnvironment(ctx, env)
			if err != nil {
				return nil, wire.Options{}, err
			}
			return target.DB, target.EnvironmentService().RegistryDeliveryOptions(), nil
		},
	}.RegisterRoutes(m, s.routes)
	s.WorkflowService().RegisterRoutes(m)
	deployapi.NewService(deployapi.Options{
		ConfigCredentialKey: s.options.Delivery.CredentialKey,
		ControlDB:           s.DB,
		ExecutionService:    execSvc,
		Routes:              s.routes,
		LegacyAPIV1Prefix:   legacyAPIV1Prefix,
		ProjectAuth:         iamSvc.Project,
		// Inspect only the instance already opened for this request. An
		// explicitly injected store or mount cannot prove a native binding.
		NativeSQLFiles: func(env string, db *sql.DB, app string) bool {
			root := s.platformServer()
			root.scopeMu.Lock()
			defer root.scopeMu.Unlock()
			scope := root.scopes[env]
			if root.scopesClosed || scope == nil || scope.server == nil || scope.db != db {
				return false
			}
			target := scope.server
			o := &target.options.Delivery
			return target.DB == db && target.LegacyProject() == env && target.LegacyAppID() == app &&
				target.autoBoundDelivery && o.Storage.IsNative() && o.Storage.Configured() &&
				o.Storage.DefaultBucket == objectstore.NativeBucket && o.VersionSourceBucket == objectstore.NativeBucket &&
				o.VersionSourceDir == "" && o.TemplateTargetDir == "" && o.TemplateTargetBucket == ""
		},
		CheckKittingSQL: func(ctx context.Context, env string, db *sql.DB, tx *sql.Tx, app, rel string) (int64, string, error) {
			root := s.platformServer()
			root.scopeMu.Lock()
			scope := root.scopes[env]
			if root.scopesClosed || scope == nil || scope.server == nil || scope.db != db || scope.server.DB != db ||
				scope.server.LegacyProject() != env || scope.server.LegacyAppID() != app {
				root.scopeMu.Unlock()
				return 0, "", nil
			}
			dir := scope.server.options.Delivery.VersionSourceDir
			root.scopeMu.Unlock()
			return deployapi.ReadKittingSQL(ctx, tx, app, dir, rel)
		},
		OpenEnvDB: func(ctx context.Context, envID string) (*sql.DB, string, error) {
			target, err := s.platformServer().OpenEnvironment(ctx, envID)
			if err != nil {
				return nil, "", err
			}
			return target.DB, target.LegacyAppID(), nil
		},
	}).RegisterRoutes(m)
	jobsapi.NewService(jobsapi.Options{
		OpenEnvDB:         openEnvDB,
		ControlDB:         s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		ExecutionService:  execSvc,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       iamSvc.Project,
	}).RegisterRoutes(m)
	executions.Service{
		Trends:                observeSvc.Trends,
		DB:                    s.DB,
		Routes:                s.routes,
		LegacyAPIV1Prefix:     legacyAPIV1Prefix,
		ProjectAuth:           iamSvc.Project,
		ReadJobDetail:         ops.ReadJobDetailTx,
		ReadEngineeringDetail: engineering.ReadExecutionDetailTx,
		ReadStackDetail:       depstack.ReadExecutionDetailTx,
		ReadReleaseDetail:     relSvc.ReadReleaseDetail,
		KernelEvents:          execSvc.ServeEventsSSE,
	}.RegisterRoutes(m)
	s.EngineeringService().RegisterDeliveryServiceDeployModeRoute(m)
	ops.ScriptRegistryAPI{
		Ops:               s.OpsService(),
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       iamSvc.Project,
		OpenEnvScope: func(ctx context.Context, project string) (*sql.DB, string, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return nil, "", nil, err
			}
			return scoped.DB, scoped.LegacyAppID(), cleanup, nil
		},
	}.RegisterRoutes(m)
	apicall.APIService{
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       iamSvc.Project,
		OpenEnvScope: func(ctx context.Context, project string) (apicall.EnvScope, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return apicall.EnvScope{}, nil, err
			}
			return apicall.EnvScope{
				DB:            scoped.DB,
				AppID:         scoped.LegacyAppID(),
				CredentialKey: scoped.options.Delivery.CredentialKey,
			}, cleanup, nil
		},
		ReadOutboundPolicy: func(ctx context.Context) (outbound.Policy, error) {
			settings, err := environment.ReadOutboundPolicyStrict(ctx, s.platformServer().DB)
			if err != nil {
				return outbound.StrictDefault, err
			}
			allow, err := outbound.ParseAllowlist(settings.Allowlist)
			if err != nil {
				return outbound.StrictDefault, err
			}
			return outbound.Policy{Strict: true, Allowlist: allow}, nil
		},
		AuditPlatformEvent: s.auditPlatformEvent,
	}.RegisterRoutes(m)
	configcenter.BearerFetchAPI{
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ReadPermission:    perm.PermConfigFileRead,
		ProjectAuth:       iamSvc.Project,
		OpenEnvScope: func(ctx context.Context, project string) (configcenter.BearerFetchScope, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return configcenter.BearerFetchScope{}, nil, err
			}
			return configcenter.BearerFetchScope{
				DB:            scoped.DB,
				AppID:         scoped.LegacyAppID(),
				CredentialKey: scoped.options.Delivery.CredentialKey,
			}, cleanup, nil
		},
	}.RegisterRoutes(m)
	s.GatewayService().RegisterNativeRoutes(m)
	s.registerDeclared(m, httpx.RouteSpec{
		Method:      "GET",
		Pattern:     "/openapi.json",
		Scope:       httpx.ScopeAuthenticated,
		Tag:         "system",
		OperationID: "getOpenAPISpec",
		Summary:     "获取平台 /api/v1 OpenAPI 3.1 规范",
	}, func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, s.OpenAPIDocument())
	})
	if err := s.routes.Validate(perm.ValidPermission); err != nil {
		panic("hiops route registry validation failed: " + err.Error())
	}
	// Validate the registry built for this handler before accepting requests.
	specs := s.routes.Specs()
	if problems := openapi.ValidateAPIContracts(specs, openapi.Build(specs)); len(problems) > 0 {
		panic("接口声明校验失败：" + strings.Join(problems, "\n"))
	}
	notFoundAPI := func(w http.ResponseWriter, r *http.Request) { httpx.Fail(w, 404, "接口不存在") }
	m.HandleFunc("/api/", notFoundAPI)
	m.HandleFunc("/agent/", notFoundAPI)
	m.HandleFunc(httpx.LegacyPrefix+"/api/", notFoundAPI)
	m.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := legacyRoutes.Handler(r); pattern != "" {
			s.serveLegacyEnvironment(w, r, legacyRoutes)
			return
		}
		site, _ := r.Context().Value(siteHandlerKey{}).(http.Handler)
		if site == nil {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpx.Fail(w, 405, "此资源只支持读取")
			return
		}
		if s.gateOriginalDocument(w, r) {
			site.ServeHTTP(w, r)
		}
	}))
	handler := auditpkg.RequestContextMiddleware(iamSvc.EnforceCSRF(observeSvc.Instrument(m)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		compatibility.observe(r.URL.Path)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/agent/") || strings.HasPrefix(r.URL.Path, httpx.LegacyPrefix+"/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			origin := r.Header.Get("Origin")
			if origin != "" {
				u, err := url.Parse(origin)
				if err != nil || u.User != nil || u.Host != r.Host || (u.Scheme != "https" && u.Scheme != "http") ||
					((r.TLS != nil || s.options.SecureCookie) && u.Scheme != "https") {
					httpx.Fail(w, 403, "请求来源无效")
					return
				}
			}
		}
		handler.ServeHTTP(w, r)
	})
}
