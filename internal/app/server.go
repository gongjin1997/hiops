package app

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/agentproto"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/saltscan"
	"hiops/internal/configcenter"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"

	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/model"
	"hiops/internal/deploy/modelfile"
	depstack "hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/deploy/transport"
	"hiops/internal/environment"
	execpkg "hiops/internal/exec"
	"hiops/internal/flow"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/password"
	"hiops/internal/iam/perm"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/objectstore"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/ops/executions"
	"hiops/internal/outbound"
	"hiops/internal/release"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/upgrade"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Options struct {
	EnrollmentAgentBinary     string
	SoftwarePackageRoot       string
	SoftwareStageDir          string
	Maintenance               MaintenanceOptions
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
	StackStatusRules          []StackStatusRegistration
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
	routes                 *httpx.RouteRegistry
	approvalWebhookHTTP    *approval.WebhookHTTPConfig
}

type (
	Actor                   = httpx.Actor
	StackStatusRegistration = stackops.StackStatusRegistration
)

func ParseStackStatusRegistrations(raw string) ([]StackStatusRegistration, error) {
	return stackops.ParseStackStatusRegistrations(raw)
}

const baseSchema = store.BaseSchema

func uid() string                 { return store.UID() }
func tokenDigest(v string) string { return store.TokenDigest(v) }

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
	return environment.ConfigWorkKeyForEnvironment(root.legacyProject(), id, root.options.ConfigCenter.WorkKey, root.options.ConfigEnvironmentWorkKeys)
}

func (s *Server) scanCMDBSaltHosts(ctx context.Context, project, app, actor string, names []string) ([]collect.SaltHostObservation, error) {
	root := s.platformServer()
	scanner := saltscan.Scanner{
		RootDB:            root.DB,
		CredentialKey:     root.options.Delivery.CredentialKey,
		ValidSaltSelector: validSaltSelector,
		OpenTargetScope: func(ctx context.Context, project string) (saltscan.TargetScope, error) {
			targetSrv := root
			if root.options.EnvironmentDSN != "" || project != root.legacyProject() {
				scope, err := root.legacyEnvironment(ctx, project)
				if err != nil {
					return saltscan.TargetScope{}, err
				}
				targetSrv = scope.server
			}
			return saltscan.TargetScope{
				AppID:          targetSrv.legacyAppID(),
				AgentControlDB: targetSrv.agentControlDB(),
				WithSaltTables: targetSrv.withSaltFileTables,
				Backend:        targetSrv.registeredSalt(),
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
	iamSvc, err := iam.NewService(db, options.SecureCookie, legacyAPIV1Prefix, originalSystem, s.legacyProject, s.legacyAppID)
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
	if err = applySchema(ctx, tx); err != nil {
		return nil, fmt.Errorf("initialize schema: %w", err)
	}
	if err = iam.SeedBuiltinRolesTx(ctx, tx); err != nil {
		return nil, fmt.Errorf("seed builtin iam roles: %w", err)
	}
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM iam_users WHERE is_admin)").Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		if !validPassword(options.AdminPassword) {
			return nil, errors.New("首次启动请通过 HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE 配置管理员口令（12 至 72 字节）")
		}
		hash, err := hashAccountPassword(options.AdminPassword)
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
			return nil, fmt.Errorf("bind initial platform admin: %w", err)
		}
		if err = iam.SyncLegacyMembershipBindingTx(ctx, tx, "main", "initial-admin", "admin", "system"); err != nil {
			return nil, fmt.Errorf("bind initial env admin: %w", err)
		}
		if err = audit(ctx, tx, "main", "initial-admin", "environment.create", "默认环境"); err != nil {
			return nil, err
		}
	}
	if err = upgradeRegisteredEnvironmentStoragesTx(ctx, tx); err != nil {
		return nil, fmt.Errorf("upgrade environment storages: %w", err)
	}
	var hasInstalledEnv bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)", installed).Scan(&hasInstalledEnv); err != nil {
		return nil, err
	}
	if hasInstalledEnv {
		_, instNS, err := prepareEnvironmentStorage(ctx, tx, installed)
		if err != nil {
			return nil, fmt.Errorf("prepare installed environment storage: %w", err)
		}
		if err = store.WithEnvironmentScope(ctx, tx, instNS, func() error {
			if _, err := iam.MigrateCMDBRolesToResourceBindingsTx(ctx, tx, installed, "system"); err != nil {
				return fmt.Errorf("migrate cmdb roles to iam bindings: %w", err)
			}
			if _, err := observe.MigrateLegacyServiceChecksTx(ctx, tx, installed, "system"); err != nil {
				return fmt.Errorf("migrate legacy service checks: %w", err)
			}
			if _, err := model.MigrateComponentTemplatesTx(ctx, tx); err != nil {
				return fmt.Errorf("migrate component templates: %w", err)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if err = auditpkg.InitAuditStorage(ctx, db); err != nil {
		return nil, fmt.Errorf("initialize audit partitions: %w", err)
	}
	environment.SyncRuntimeSettingsFromDB(ctx, db)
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
	envID := s.legacyProject()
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
	o.Storage = objectstore.Native(s.DB, s.legacyAppID()).WithResolver(resolver)
	o.VersionSourceBucket = o.Storage.DefaultBucket
}

const (
	apiV1Prefix       = httpx.APIV1Prefix
	legacyAPIV1Prefix = httpx.LegacyPrefix + "/api/v1"
	agentAPIPrefix    = httpx.AgentAPIPrefix
	legacyAgentPrefix = httpx.LegacyPrefix + "/api/v1/agent"
)

func (s *Server) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.routes, legacyAPIV1Prefix, spec, h)
}

// RegisteredAPIRoutes returns all declared /api/v1 routes registered on the last Handler() build.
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
	if s.routes != nil {
		return s.routes
	}
	root := s.platformServer()
	authSvc := root.iamService().WithScope(root.DB, s.options.SecureCookie, s.legacyProject, s.legacyAppID)
	s.routes = httpx.NewRouteRegistry(legacyAPIV1Prefix, authSvc.AuthorizeMiddleware)
	return s.routes
}

func handleAgentRoute(m *http.ServeMux, method, agentPath string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, legacyAgentPrefix, method, agentPath, h)
}

const (
	installationAPI        = upgrade.InstallationAPI
	legacyRiskAPI          = approval.LegacyRiskAPI
	riskClearInstallation  = approval.RiskClearInstallation
	riskSendFile           = approval.RiskSendFile
	riskPushFile           = approval.RiskPushFile
	riskRunScript          = approval.RiskRunScript
	riskLegacyFileMethod   = approval.RiskLegacyFileMethod
	riskLegacyScriptMethod = approval.RiskLegacyScriptMethod
	maxConfigurationBytes  = release.MaxConfigurationBytes
	catalogSchema          = release.CatalogSchema
	releaseSchema          = release.ReleaseSchema
	scheduleLocalLayout    = flow.ScheduleLocalLayout
)

type (
	riskOrderInput            = approval.RiskOrderInput
	riskDecision              = approval.RiskDecision
	gatewayInput              = gateway.NativeRuleInput
	releaseError              = httpx.ReleaseError
	catalogNode               = release.CatalogNode
	catalogNodeCredential     = release.CatalogNodeCredential
	catalogScanner            = release.CatalogScanner
	catalogConfig             = release.CatalogConfig
	releaseAgentIdentity      = release.ReleaseAgentIdentity
	releaseInput              = release.ReleaseInput
	releaseRecord             = release.ReleaseRecord
	releaseWork               = release.ReleaseWork
	releaseTaskReport         = release.ReleaseTaskReport
	releaseAgentView          = release.ReleaseAgentView
	changeSpec                = release.ChangeSpec
	changePlan                = release.ChangePlan
	changeDecision            = release.ChangeDecision
	changeBatch               = release.ChangeBatch
	flowNode                  = flow.FlowNode
	flowSpec                  = flow.FlowSpec
	scheduleRecord            = flow.ScheduleRecord
	scheduleInput             = flow.ScheduleInput
	scheduleBinding           = flow.ScheduleBinding
	scheduleOccurrence        = flow.ScheduleOccurrence
	portalInput               = httpx.PortalInput
	businessRoute             = iam.BusinessRoute
	businessPolicyQuery       = iam.BusinessPolicyDB
	nativeAccount             = iam.NativeAccount
	accountCredential         = iam.AccountCredential
	MaintenanceOptions        = environment.MaintenanceOptions
	environmentView           = environment.EnvironmentView
	systemEnvironmentView     = environment.SystemEnvironmentView
	environmentMember         = environment.EnvironmentMember
	deliveryFileEntry         = environment.DeliveryFileEntry
	registrySettingsView      = environment.RegistrySettingsView
	registryConfiguration     = environment.RegistryConfig
	registrySecret            = environment.RegistrySecret
	nodeEnrollmentInput       = enroll.NodeEnrollmentInput
	originalAgentAPI          = node.OriginalAgentAPI
	saltScope                 = node.SaltScope
	saltActionInput           = node.SaltActionInput
	saltPresenceTarget        = node.SaltPresenceTarget
	saltBackupReceipt         = node.SaltBackupReceipt
	saltFileOutcome           = node.SaltFileOutcome
	installedService          = node.InstalledService
	installedServiceOperation = node.InstalledServiceOperation
	installedServiceInput     = node.InstalledServiceInput
	basicNodeIdentity         = ops.BasicNodeIdentity
	basicClaim                = ops.BasicClaim
	basicJobInput             = ops.BasicJobInput
	basicServer               = ops.BasicServer
	basicParameters           = ops.BasicParameters
	basicScriptParameter      = ops.BasicScriptParameter
	basicTargetPlan           = ops.BasicTargetPlan
	foundationSaltWork        = ops.FoundationSaltWork
)

var errFoundationSaltClaimLost = ops.ErrFoundationSaltClaimLost

const (
	sessionCookieName                   = httpx.SessionCookieName
	activeLocalAccount                  = iam.ActiveLocalAccount
	stackConfigSourceRead               = iam.StackConfigSourceRead
	accountDirectoryPath                = originalSystem + "/usermanager"
	environmentSchema                   = environment.EnvironmentSchema
	systemEnvironmentSchema             = environment.SystemEnvironmentSchema
	legacyMaintenanceSchema             = environment.LegacyMaintenanceSchema
	environmentRegistrySchema           = environment.EnvironmentRegistrySchema
	environmentRegistryPrivateTLSSchema = environment.EnvironmentRegistryPrivateTLSSchema
	businessEnvironmentKey              = environment.BusinessEnvironmentKey
	originalSaltAPI                     = saltjob.OriginalSaltAPI
	originalFileCommand                 = node.OriginalFileCommand
	originalConnection                  = node.OriginalConnection
	nodeLifecycleSchema                 = node.NodeLifecycleSchema
	validProvisionTarget                = node.ValidProvisionTarget
	foundationSendFileRoute             = ops.FoundationSendFileRoute
	foundationSaltOpsSchemaVersion      = ops.FoundationSaltOpsSchemaVersion
	modelFileFingerprintPrefix          = ops.ModelFileFingerprintPrefix
	stackConfigFileFingerprintPrefix    = ops.StackConfigFileFingerprintPrefix
	stackStatusFingerprint              = ops.StackStatusFingerprint
)

func (s *Server) agentControlDB() *sql.DB { return s.platformServer().DB }

func (s *Server) nodeService() *node.Service {
	root := s.platformServer()
	var rootNode *node.Service
	if root != s {
		rootNode = root.nodeService()
	}
	return &node.Service{
		DB:                      s.DB,
		RootDB:                  root.DB,
		Root:                    rootNode,
		IAM:                     s.iamService(),
		Release:                 s.releaseService(),
		Routes:                  s.routes,
		SaltState:               &s.saltState,
		LegacyAPIV1Prefix:       legacyAPIV1Prefix,
		LegacyAgentPrefix:       legacyAgentPrefix,
		EnrollmentAgentBinary:   s.options.EnrollmentAgentBinary,
		CredentialKey:           s.options.Delivery.CredentialKey,
		FoundationSendFileRoute: ops.FoundationSendFileRoute,
		LegacyProject:           s.legacyProject,
		LegacyAppID:             s.legacyAppID,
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
		AuthorizeIACRoute:        s.authorizeIACRoute,
		IsIACInstallProvision:    isIACInstallProvision,
		AuthorizeIACInstallClaim: s.authorizeIACInstallClaim,
		CheckBasicScriptRules:    ops.CheckBasicScriptRules,
	}
}

func (s *Server) opsService() *ops.Service {
	root := s.platformServer()
	credKey := root.options.Delivery.CredentialKey
	if credKey == "" {
		credKey = s.options.Delivery.CredentialKey
	}
	return &ops.Service{
		DB:                s.DB,
		RootDB:            root.DB,
		Node:              s.nodeService(),
		Storage:           s.options.Delivery.Storage,
		CredentialKey:     credKey,
		LegacyAgentPrefix: legacyAgentPrefix,
		LegacyProject:     s.legacyProject,
		LegacyAppID:       s.legacyAppID,
		LegacyAccess:      s.legacyAccess,
		OpenScopedEnv: func(ctx context.Context, env string) (*sql.DB, string, error) {
			scoped, err := root.legacyEnvironment(ctx, env)
			if err != nil {
				return nil, "", err
			}
			return scoped.db, scoped.server.legacyAppID(), nil
		},
		AuthorizeIACRoute:     s.authorizeIACRoute,
		AuthorizeIACComponent: s.authorizeIACComponent,
		AllowModelFileHandoff: s.allowModelFileHandoff,
		AllowStackStatus:      s.allowStackStatus,
		SendModelFile:         s.sendModelFile,
		ModelFileCredentialKey: func(project string) string {
			if project == s.legacyProject() {
				return s.options.Delivery.CredentialKey
			}
			return s.environmentOptions(project).Delivery.CredentialKey
		},
	}
}

func (s *Server) registerNodeEnrollment(m *http.ServeMux) { s.nodeService().RegisterNodeEnrollment(m) }
func (s *Server) registerNodeProvision(m *http.ServeMux)  { s.nodeService().RegisterNodeProvision(m) }
func (s *Server) registerNodeLifecycle(m *http.ServeMux)  { s.nodeService().RegisterNodeLifecycle(m) }
func (s *Server) registerPeerProbeAPI(m *http.ServeMux)   { s.nodeService().RegisterPeerProbeAPI(m) }
func (s *Server) registerOriginalAgentAPI(m *http.ServeMux) {
	s.nodeService().RegisterOriginalAgentAPI(m)
}
func (s *Server) recordReleaseAgentInventory(w http.ResponseWriter, r *http.Request) {
	s.nodeService().RecordReleaseAgentInventory(w, r)
}
func (s *Server) issueLegacyNodeEnrollment(r *http.Request, name, address, env string) (agentproto.EnrollRecord, error) {
	return s.nodeService().IssueLegacyNodeEnrollment(r, name, address, env)
}
func (s *Server) queueNodeProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, key, nodeID, version, correlation string) (string, error) {
	return s.nodeService().QueueNodeProvisionTx(ctx, tx, project, actor, key, nodeID, version, correlation)
}
func (s *Server) queueAgentProvisionByHost(r *http.Request, action, version, hostname, address string) (string, bool, error) {
	return s.nodeService().QueueAgentProvisionByHost(r, action, version, hostname, address)
}
func (s *Server) queueNodeAction(r *http.Request, action, hostname, address, nodeID string) (string, bool, error) {
	return s.nodeService().QueueNodeAction(r, action, hostname, address, nodeID)
}
func (s *Server) queueLegacyNodeAction(r *http.Request, action, hostname, address string) (string, bool, error) {
	return s.nodeService().QueueLegacyNodeAction(r, action, hostname, address)
}
func (s *Server) registeredSalt() *salt.SaltBackend { return s.nodeService().RegisteredSalt() }
func (s *Server) withSaltFileTables(ctx context.Context, tx *sql.Tx, action func(control string) error) error {
	return s.nodeService().WithSaltFileTables(ctx, tx, action)
}
func (s *Server) processSaltFileJob(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.nodeService().ProcessSaltFiles(ctx)
}
func (s *Server) processOriginalSaltOp(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.nodeService().ProcessOriginalSaltOps(ctx)
}
func (s *Server) claimSaltFile(ctx context.Context) (saltjob.SaltFileWork, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return saltjob.SaltFileWork{}, err
	}
	return target.nodeService().ClaimSaltFile(ctx)
}
func (s *Server) currentSaltFileAuthority(ctx context.Context, w saltjob.SaltFileWork) (node.RegisteredSaltFile, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return node.RegisteredSaltFile{}, err
	}
	return target.nodeService().CurrentSaltFileAuthority(ctx, w)
}
func (s *Server) runSaltFileWork(ctx context.Context, w saltjob.SaltFileWork) node.SaltFileOutcome {
	target, err := s.installedServer(ctx)
	if err != nil {
		return s.nodeService().RunSaltFileWork(ctx, w)
	}
	return target.nodeService().RunSaltFileWork(ctx, w)
}
func (s *Server) finishSaltFile(ctx context.Context, w saltjob.SaltFileWork, out node.SaltFileOutcome) error {
	target, err := s.installedServer(ctx)
	if err != nil {
		return err
	}
	return target.nodeService().FinishSaltFile(ctx, w, out)
}
func (s *Server) finishSaltBackup(ctx context.Context, asset, version, claim, state string) error {
	target, err := s.installedServer(ctx)
	if err != nil {
		return err
	}
	return target.nodeService().FinishSaltBackup(ctx, asset, version, claim, state)
}
func (s *Server) newOriginalAgentAPI() originalAgentAPI { return s.nodeService().NewOriginalAgentAPI() }

func (s *Server) registerBasicAgent(m *http.ServeMux) { s.opsService().RegisterBasicAgent(m) }
func (s *Server) registerBasicJobs(m *http.ServeMux)  { s.opsService().RegisterBasicJobs(m) }
func (s *Server) basicAgentTx(r *http.Request) (*sql.Tx, basicNodeIdentity, error) {
	return s.opsService().BasicAgentTx(r)
}
func (s *Server) resolveBasicSaltTargets(ctx context.Context, tx *sql.Tx, actor, job string, work agentproto.OperationWork, targets []basicTargetPlan) error {
	return s.opsService().ResolveBasicSaltTargets(ctx, tx, actor, job, work, targets)
}
func (s *Server) resolveBasicSaltOps(ctx context.Context, tx *sql.Tx, actor, kind string, work agentproto.OperationWork, targets []basicTargetPlan) error {
	return s.opsService().ResolveBasicSaltOps(ctx, tx, actor, kind, work, targets)
}
func (s *Server) processFoundationSaltJob(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.opsService().ProcessFoundationSalt(ctx)
}
func (s *Server) processFoundationSaltOp(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.opsService().ProcessFoundationSaltOp(ctx)
}
func (s *Server) claimFoundationSalt(ctx context.Context) (foundationSaltWork, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return foundationSaltWork{}, err
	}
	return target.opsService().ClaimFoundationSalt(ctx)
}
func (s *Server) foundationSaltDelivery(ctx context.Context, w foundationSaltWork) error {
	target, err := s.installedServer(ctx)
	if err != nil {
		return err
	}
	return target.opsService().FoundationSaltDelivery(ctx, w)
}
func (s *Server) expireBasicJob(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.opsService().ExpireBasicJob(ctx)
}

func nodeLifecycleInFlight(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	return node.NodeLifecycleInFlight(ctx, tx, nodeID)
}
func nodeProvisionInFlight(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	return enroll.ProvisionInFlight(ctx, tx, nodeID)
}
func validSaltSelector(value string) bool { return node.ValidSaltSelector(value) }
func checkBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	return ops.CheckBasicScriptRules(ctx, tx, script)
}
func loadBasicClaim(r *http.Request, tx *sql.Tx, a basicNodeIdentity) (basicClaim, error) {
	return ops.LoadBasicClaim(r, tx, a)
}
func basicInvalid(msg string) error { return ops.BasicInvalid(msg) }
func resolveBasicNativeTargets(ctx context.Context, tx *sql.Tx, project string, servers []basicServer, allowSalt bool) ([]basicTargetPlan, error) {
	return ops.ResolveBasicNativeTargets(ctx, tx, project, servers, allowSalt)
}
func insertResolvedBasicTargets(ctx context.Context, tx *sql.Tx, job, kind string, in basicJobInput, targets []basicTargetPlan) error {
	return ops.InsertResolvedBasicTargets(ctx, tx, job, kind, in, targets)
}
func refreshBasicJob(ctx context.Context, tx *sql.Tx, job string) error {
	return ops.RefreshBasicJob(ctx, tx, job)
}
func insertBasicTargets(ctx context.Context, tx *sql.Tx, project, job string, in basicJobInput) error {
	return ops.InsertBasicTargets(ctx, tx, project, job, in)
}
func iacFileWork(plan contract.IACFileHandoff) agentproto.OperationWork { return ops.IACFileWork(plan) }
func modelFileClaimMatches(claim basicClaim, order contract.ModelFileOrder) bool {
	return ops.ModelFileClaimMatches(claim, order)
}
func tryStackStatusWriteLock(ctx context.Context, tx *sql.Tx) (bool, error) {
	return ops.TryStackStatusWriteLock(ctx, tx)
}
func isModelFileTransport(job, fp string) bool { return ops.IsModelFileTransport(job, fp) }
func hasModelFileFingerprint(fp string) bool {
	return strings.HasPrefix(fp, modelFileFingerprintPrefix) || strings.HasPrefix(fp, stackConfigFileFingerprintPrefix)
}

func ParseMaintenanceOptions(zone, logDays, archiveMonths string) (MaintenanceOptions, error) {
	return environment.ParseMaintenanceOptions(zone, logDays, archiveMonths)
}
func validPageEnvironment(id string) bool { return environment.ValidPageEnvironment(id) }
func requestedBusinessEnvironment(r *http.Request) (string, bool) {
	return environment.RequestedBusinessEnvironment(r)
}
func removePageSelector(r *http.Request) { environment.RemovePageSelector(r) }
func unavailableBusinessPage(w http.ResponseWriter, r *http.Request) {
	environment.UnavailableBusinessPage(w, r)
}
func registryCredentialsWire(cfg registryConfiguration, secret registrySecret) (string, error) {
	return environment.RegistryCredentialsWire(cfg, secret)
}

func (s *Server) environmentService() *environment.Service {
	root := s.platformServer()
	return &environment.Service{
		DB:                s.DB,
		RootDB:            root.DB,
		IAM:               s.iamService(),
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		EnvironmentDSN:    s.options.EnvironmentDSN,
		Delivery:          s.options.Delivery,
		Maintenance:       s.options.Maintenance,
		ConfigWorkKeyLen:  len(s.options.ConfigCenter.WorkKey),
		IsRoot:            s.legacyRoot == nil,
		LegacyProject:     s.legacyProject,
		LegacyAppID:       s.legacyAppID,
		RootLegacyProject: func() string { return root.legacyProject() },
		RootDeliveryOptions: func() wire.Options {
			return root.options.Delivery
		},
		OpenScopedDelivery: func(ctx context.Context, env string) (*sql.DB, string, wire.Options, error) {
			scoped, err := root.legacyEnvironment(ctx, env)
			if err != nil {
				return nil, "", wire.Options{}, err
			}
			return scoped.server.DB, scoped.server.legacyAppID(), scoped.server.options.Delivery, nil
		},
		WithEnvTables: s.withEnvTablesTx,
	}
}

func (s *Server) registerEnvironment(m *http.ServeMux) { s.environmentService().RegisterEnvironment(m) }
func (s *Server) registerSystemEnvironments(m *http.ServeMux) {
	s.environmentService().RegisterSystemEnvironments(m)
}
func (s *Server) businessEnvironment(r *http.Request, actorID string) (environmentView, error) {
	return s.environmentService().BusinessEnvironment(r, actorID)
}
func (s *Server) activeEnvironment(r *http.Request, actorID string) (environmentView, error) {
	return s.environmentService().ActiveEnvironment(r, actorID)
}
func (s *Server) registryDeliveryOptions() wire.Options {
	return s.environmentService().RegistryDeliveryOptions()
}
func (s *Server) installedRegistry(env string) registrySettingsView {
	return s.environmentService().InstalledRegistry(env)
}
func (s *Server) authorizeLegacyRoutes(r *http.Request, tx *sql.Tx, write bool, routes []businessRoute) (bool, error) {
	return s.environmentService().AuthorizeLegacyRoutes(r, tx, write, routes)
}
func (s *Server) authorizeLibraryTransfer(r *http.Request, tx *sql.Tx, filename string, write bool) (bool, error) {
	return s.environmentService().AuthorizeLibraryTransfer(r, tx, filename, write)
}
func (s *Server) authorizeLibraryModel(r *http.Request, tx *sql.Tx, write bool) (bool, error) {
	return s.environmentService().AuthorizeLibraryModel(r, tx, write)
}
func (s *Server) openLegacyLibraryRead(w http.ResponseWriter, r *http.Request, content bool) (*sql.Tx, bool) {
	return s.environmentService().OpenLegacyLibraryRead(w, r, content)
}
func (s *Server) authorizeLibraryObjectRead(r *http.Request, tx *sql.Tx) (bool, error) {
	return s.environmentService().AuthorizeLibraryObjectRead(r, tx)
}
func (s *Server) canReadStackConfigText(r *http.Request, tx *sql.Tx) (bool, error) {
	return s.environmentService().CanReadStackConfigText(r, tx)
}
func (s *Server) processLegacyMaintenance(ctx context.Context) (bool, error) {
	return s.environmentService().ProcessLegacyMaintenance(ctx)
}
func (s *Server) maintainLegacyDataAt(ctx context.Context, now time.Time) (bool, error) {
	return s.environmentService().MaintainLegacyDataAt(ctx, now)
}

var (
	ranks           = store.RoleRanks
	usernamePattern = iam.UsernamePattern
)

func (s *Server) iamService() *iam.Service {
	if s.legacyRoot == nil && s.iamSvc != nil {
		return s.iamSvc
	}
	if root := s.platformServer(); root != nil && root.iamSvc != nil {
		return root.iamSvc.WithScope(s.DB, s.options.SecureCookie, s.legacyProject, s.legacyAppID)
	}
	svc, _ := iam.NewService(s.DB, s.options.SecureCookie, legacyAPIV1Prefix, originalSystem, s.legacyProject, s.legacyAppID)
	return svc
}

func (s *Server) registerIdentity(m *http.ServeMux)       { s.iamService().RegisterIdentity(m) }
func (s *Server) registerNativeAccounts(m *http.ServeMux) { s.iamService().RegisterNativeAccounts(m) }
func (s *Server) registerAccessPolicies(m *http.ServeMux, native bool) {
	s.iamService().RegisterAccessPolicies(m, native)
}
func (s *Server) registerAccountDirectory(m *http.ServeMux) {
	s.iamService().RegisterAccountDirectory(m)
}
func (s *Server) appPolicy(w http.ResponseWriter, r *http.Request) { s.iamService().AppPolicy(w, r) }
func (s *Server) legacyPortalCurrentUser(w http.ResponseWriter, r *http.Request) {
	s.iamService().LegacyPortalCurrentUser(w, r)
}
func (s *Server) legacyPortalApps(w http.ResponseWriter, r *http.Request) {
	s.iamService().LegacyPortalApps(w, r)
}
func (s *Server) sessionActor(r *http.Request) (Actor, error) { return s.iamService().SessionActor(r) }
func (s *Server) actor(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	return s.iamService().Actor(w, r)
}
func (s *Server) project(w http.ResponseWriter, r *http.Request, minRole string) (Actor, bool) {
	return s.iamService().Project(w, r, minRole)
}
func (s *Server) accountAdmin(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	return s.iamService().AccountAdmin(w, r)
}
func (s *Server) accountTransaction(r *http.Request, actor Actor) (*sql.Tx, error) {
	return s.iamService().AccountTransaction(r, actor)
}
func (s *Server) enforceBusinessPolicy(w http.ResponseWriter, r *http.Request, env environmentView, user string) bool {
	return s.iamService().EnforceBusinessPolicy(w, r, env.ID, env.Role, user)
}
func (s *Server) effectiveMenuPermissions(r *http.Request, user string) ([]string, error) {
	return s.iamService().EffectiveMenuPermissions(r, user)
}
func (s *Server) authorizeDeploymentAction(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
	return s.iamService().AuthorizeDeploymentAction(ctx, tx, actor, action, stable)
}

func validPassword(v string) bool                  { return iam.ValidPassword(v) }
func validNewAccountPassword(v string) bool        { return password.ValidPolicy(v) }
func validLabel(v string) bool                     { return httpx.ValidLabel(v) }
func hashAccountPassword(p string) (string, error) { return password.Hash(p) }
func matchesAccountPassword(h, p string) bool      { return password.Matches(h, p) }
func lockLocalSession(r *http.Request, tx *sql.Tx, actorID string, write bool) (string, bool, error) {
	return iam.LockLocalSession(r, tx, actorID, write)
}
func lockMembershipAdmin(r *http.Request, tx *sql.Tx, p, actorID string) (bool, error) {
	return iam.LockMembershipAdmin(r, tx, p, actorID)
}
func allowDeploy(ctx context.Context, tx *sql.Tx, project, application, actor string) error {
	return iam.AllowDeploy(ctx, tx, project, application, actor)
}
func checkBusinessPolicy(w http.ResponseWriter, ctx context.Context, db businessPolicyQuery, env, role, user string, routes []businessRoute, requireAllAliases bool) bool {
	return iam.CheckBusinessPolicy(w, ctx, db, env, role, user, routes, requireAllAliases)
}
func evaluateBusinessPolicy(ctx context.Context, db businessPolicyQuery, env, role, user string, routes []businessRoute, requireAllAliases bool) (bool, error) {
	return iam.EvaluateBusinessPolicy(ctx, db, env, role, user, routes, requireAllAliases)
}
func (s *Server) endSession(w http.ResponseWriter, r *http.Request) error {
	return s.iamService().EndSession(w, r)
}
func policyError(msg string) error { return iam.PolicyError(msg) }
func accountEvent(ctx context.Context, tx *sql.Tx, actor, subject, action string) error {
	return iam.AccountEvent(ctx, tx, actor, subject, action)
}
func iacJSONString(v json.RawMessage) bool { return execpkg.IACJSONString(v) }
func iacReceiptFields(raw []byte, allowed ...string) (map[string]json.RawMessage, error) {
	return execpkg.IACReceiptFields(raw, allowed...)
}
func readIACScriptReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	return execpkg.ReadIACScriptReceipt(w, r, out)
}
func portalText(in portalInput, key string) string { return httpx.PortalText(in, key) }
func readPortalInput(w http.ResponseWriter, r *http.Request) (portalInput, bool) {
	return httpx.ReadPortalInput(w, r)
}
func portalBusinessResponse(w http.ResponseWriter, payload any, err error) {
	httpx.PortalBusinessResponse(w, payload, err)
}
func inventoryError(w http.ResponseWriter, err error) { httpx.InventoryError(w, err) }

func (s *Server) registerInventory(m *http.ServeMux) {
	(&cmdb.NativeService{
		DB:                s.DB,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		ProjectAuth:       s.project,
		LegacyAppID:       s.legacyAppID,
		OpenScopedAppDB: func(ctx context.Context, project string) (*sql.DB, string, error) {
			root := s.platformServer()
			if project == "" {
				project = root.legacyProject()
			}
			if root.options.EnvironmentDSN == "" && project == root.legacyProject() {
				return root.DB, root.legacyAppID(), nil
			}
			scoped, err := root.legacyEnvironment(ctx, project)
			if err != nil {
				return nil, "", err
			}
			return scoped.db, scoped.server.legacyAppID(), nil
		},
	}).RegisterNativeRoutes(m)
}

func touchReleaseAgent(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity) error {
	return release.TouchReleaseAgent(ctx, tx, agent)
}

func catalogToken() (string, string, error)         { return release.CatalogToken() }
func catalogString(value string, maxBytes int) bool { return release.CatalogString(value, maxBytes) }
func catalogConflict(err error) bool                { return release.CatalogConflict(err) }
func insertCatalogConfig(ctx context.Context, tx *sql.Tx, projectID string, config catalogConfig) error {
	return release.InsertCatalogConfig(ctx, tx, projectID, config)
}
func randomReleaseLease() (string, error) { return release.RandomReleaseLease() }
func addReleaseEvent(ctx context.Context, tx *sql.Tx, rel, task, node, kind, status string, progress int, message string) error {
	return release.AddReleaseEvent(ctx, tx, rel, task, node, kind, status, progress, message)
}
func refreshRelease(ctx context.Context, tx *sql.Tx, id string) error {
	return release.RefreshRelease(ctx, tx, id)
}
func releaseConflictIfMissing(err error, message string) error {
	return release.ReleaseConflictIfMissing(err, message)
}
func recoverReleaseTasks(ctx context.Context, tx *sql.Tx, project, node string) error {
	return release.RecoverReleaseTasks(ctx, tx, project, node)
}
func updateReleaseReport(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, task string, report releaseTaskReport) (releaseAgentView, error) {
	return release.UpdateReleaseReport(ctx, tx, agent, task, report)
}
func changeKey(r *http.Request) (string, error)         { return release.ChangeKey(r) }
func releaseRequestKey(r *http.Request) (string, error) { return release.ReleaseRequestKey(r) }

type catalogItems[T any] = release.CatalogItems[T]

var applicationSlug = release.ApplicationSlug

func validReleaseText(v string, limit int) bool            { return release.ValidReleaseText(v, limit) }
func validReleaseEnvironment(v string) bool                { return release.ValidReleaseEnvironment(v) }
func releaseHash(b []byte) string                          { return release.ReleaseHash(b) }
func agentHeader(r *http.Request) (string, string)         { return release.AgentHeader(r) }
func releaseConflict(msg string) error                     { return httpx.ReleaseConflict(msg) }
func respondReleaseError(w http.ResponseWriter, err error) { httpx.RespondReleaseError(w, err) }
func changeHTTP(w http.ResponseWriter, err error)          { httpx.ChangeHTTP(w, err) }
func changeBad(msg string) error                           { return httpx.ChangeBad(msg) }
func changeReason(s string) bool                           { return httpx.ChangeReason(s) }
func authorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string) error {
	return release.AuthorizeChange(ctx, tx, project, id, requested)
}
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func newScheduleCalendar(kind, tz, localStart string) (flow.ScheduleCalendar, error) {
	return flow.NewScheduleCalendar(kind, tz, localStart)
}

const (
	engineeringAPI                 = engineering.EngineeringAPI
	engineeringServiceAPI          = engineering.EngineeringServiceAPI
	engineeringTemplatePrefix      = engineering.EngineeringTemplatePrefix
	unsupportedCheckChannelMessage = engineering.UnsupportedCheckChannelMessage
	validationInstallationKey      = engineering.ValidationInstallationKey
	engineeringFileApprovalField   = engineering.FileApprovalField
)

func ExtractExplicitCheckTargetHosts(explicit []string, goRelease map[string]any) []string {
	return engineering.ExtractExplicitCheckTargetHosts(explicit, goRelease)
}
func engineeringKey(kind, project, id string) string {
	return engineering.Key(kind, project, id)
}
func mapField(row portalInput, key string) portalInput {
	v, _ := row[key].(map[string]any)
	return v
}
func engineeringInt(v any) int64      { return engineering.Int(v) }
func marshalEngineering(v any) string { return engineering.Marshal(v) }

func (s *Server) engineeringService() *engineering.Service {
	root := s.platformServer()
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
				return environment.ResolveDeliveryStorage(ctx, root.DB, s.legacyProject())
			},
		},
		AppDeploy:      s.options.AppDeploy,
		IACScriptRules: root.options.IACScriptRules,
		LegacyProject:  s.legacyProject,
		LegacyAppID:    s.legacyAppID,
		LegacyAccess:   s.legacyAccess,
		ProjectAuth:    s.project,
		OpenEnvDB: func(ctx context.Context, project string) (*sql.DB, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return nil, nil, err
			}
			return scoped.DB, cleanup, nil
		},
		ObserveService:                      s.observeService,
		OpsService:                          s.opsService,
		IACAgentBackend:                     s.iacAgentBackend,
		IACInstallMinionBackend:             s.iacInstallMinionBackend,
		ApproveModelFile:                    s.approveModelFile,
		ModelFileRiskAllowed:                modelFileRiskAllowed,
		QueueIACBasicJob:                    queueIACBasicJob,
		TryStackStatusWriteLock:             tryStackStatusWriteLock,
		ReserveRelease:                      s.reserveRelease,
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

func (s *Server) registerEngineeringRuns(m *http.ServeMux) {
	s.engineeringService().RegisterEngineeringRuns(m)
}
func (s *Server) registerEngineeringTemplates(m *http.ServeMux) {
	s.engineeringService().RegisterEngineeringTemplates(m)
}
func (s *Server) registerDeliveryServiceDeployModeRoute(m *http.ServeMux) {
	s.engineeringService().RegisterDeliveryServiceDeployModeRoute(m)
}
func (s *Server) processEngineering(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.engineeringService().ProcessEngineering(ctx)
}
func (s *Server) processEngineeringTemplates(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.engineeringService().ProcessEngineeringTemplates(ctx)
}
func (s *Server) runNodeServiceCheck(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
	target, cleanup, err := s.openStackOpsScope(ctx, project)
	if err != nil {
		return observe.CheckRun{}, err
	}
	defer cleanup()
	return target.engineeringService().RunNodeServiceCheck(ctx, project, actor, def, targetHosts, triggerType, triggerRef)
}
func (s *Server) buildServiceCheckWork(ctx context.Context, tx *sql.Tx, app string, def observe.CheckDefinition) (*agentproto.ServiceCheckWork, string, error) {
	return s.engineeringService().BuildServiceCheckWork(ctx, tx, app, def)
}
func (s *Server) templateProject(ctx context.Context, id string) (engineering.ProjectTemplate, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return engineering.ProjectTemplate{}, err
	}
	return target.engineeringService().TemplateProject(ctx, id)
}
func (s *Server) validateEngineeringTemplate(ctx context.Context, proj engineering.ProjectTemplate, row portalInput, captured wire.TemplateServiceSnapshot) (portalInput, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return nil, err
	}
	return target.engineeringService().ValidateEngineeringTemplate(ctx, proj, row, captured)
}
func (s *Server) capturedValidationInputs(ctx context.Context, job engineering.TemplateWork) (wire.TemplateServiceSnapshot, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return wire.TemplateServiceSnapshot{}, err
	}
	return target.engineeringService().CapturedValidationInputs(ctx, job)
}
func (s *Server) queueEngineeringTemplateValidations(ctx context.Context, proj engineering.ProjectTemplate, actor string, ids []string) (int, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return 0, err
	}
	return target.engineeringService().QueueEngineeringTemplateValidations(ctx, proj, actor, ids)
}
func (s *Server) finishEngineeringTemplate(ctx context.Context, job engineering.TemplateWork, state string, out portalInput) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.engineeringService().FinishEngineeringTemplate(ctx, job, state, out)
}
func (s *Server) clearEngineeringTemplateValidation(ctx context.Context, proj engineering.ProjectTemplate, actor string) error {
	target, err := s.installedServer(ctx)
	if err != nil {
		return err
	}
	return target.engineeringService().ClearEngineeringTemplateValidation(ctx, proj, actor)
}
func (s *Server) resolveNodeCheckTargets(ctx context.Context, tx *sql.Tx, project string, targetHosts []string, engineeringConfig portalInput) ([]execpkg.Target, error) {
	return s.engineeringService().ResolveNodeCheckTargets(ctx, tx, project, targetHosts, engineeringConfig)
}
func (s *Server) dispatchNodeServiceCheckTx(ctx context.Context, tx *sql.Tx, project, app, actor, runID string, def observe.CheckDefinition, spec *agentproto.ServiceCheckWork, scriptContent string, targets []execpkg.Target, attempt int) ([]engineering.DispatchedCheckJob, []observe.CheckResult, error) {
	return s.engineeringService().DispatchNodeServiceCheckTx(ctx, tx, project, app, actor, runID, def, spec, scriptContent, targets, attempt)
}

func (s *Server) openStackOpsScope(ctx context.Context, project string) (*Server, func(), error) {
	root := s.platformServer()
	if project == "" {
		project = root.legacyProject()
	}
	if root.options.EnvironmentDSN == "" && project == root.legacyProject() {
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

func (s *Server) deployTransport() *transport.Service {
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
		LegacyProject:     s.legacyProject,
		LegacyAppID:       s.legacyAppID,
		RootLegacyProject: root.legacyProject,
		RootLegacyAppID:   root.legacyAppID,
		OpsService:        s.opsService,
		BasicAgentTx:      s.basicAgentTx,
		QueueNodeProvisionTx: func(ctx context.Context, tx *sql.Tx, project, actor, nodeID, action, targetVersion, explicitID string) (string, error) {
			return s.queueNodeProvisionTx(ctx, tx, project, actor, nodeID, action, targetVersion, explicitID)
		},
		ScopeForEnvironment: func(env string) *transport.Service {
			if s.legacyProject() == env {
				return s.deployTransport()
			}
			return (&Server{DB: s.DB, options: s.environmentOptions(env), legacyRoot: root}).deployTransport()
		},
		AuthorizeDeploymentAction:           s.authorizeDeploymentAction,
		AuthorizeParameterDefaults:          s.authorizeParameterDefaults,
		AuthorizeDeploymentDictionary:       s.authorizeDeploymentDictionary,
		AuthorizeProtectedParameterDefaults: s.authorizeProtectedParameterDefaults,
		StackConfigClaimAllowed:             depstack.StackConfigClaimAllowed,
		ModelFileClaimAllowed: func(ctx context.Context, tx *sql.Tx, env string, order contract.ModelFileOrder, host, target, credentialKey string, observation bool) (bool, bool, error) {
			provider := s.options.AppDeploy
			if env != s.legacyProject() {
				provider = s.environmentOptions(env).AppDeploy
			}
			return modelfile.ModelFileClaimAllowed(ctx, tx, order, host, target, provider, credentialKey, observation)
		},
		ModelInstallClaimAllowed: func(ctx context.Context, tx *sql.Tx, project, app, actor, action, modelJob, modelTask, targetID string) (bool, bool, error) {
			provider := root.options.AppDeploy
			if project != root.legacyProject() {
				provider = root.environmentOptions(project).AppDeploy
			}
			return install.ModelInstallClaimAllowed(ctx, tx, app, actor, action, modelJob, modelTask, targetID, provider)
		},
	}
}

func (s *Server) iacAgentBackend() contract.IACAgentOperations {
	t := s.deployTransport()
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
func (s *Server) authorizeIACComponent(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.deployTransport().AuthorizeIACComponent(ctx, tx, actor)
}
func (s *Server) authorizeIACRoute(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error) {
	return s.deployTransport().AuthorizeIACRoute(ctx, tx, actor, route)
}
func (s *Server) approveModelFile(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error) {
	return s.deployTransport().ApproveModelFile(r, tx, env, app, actor)
}
func (s *Server) allowModelFileHandoff(ctx context.Context, tx *sql.Tx, node basicNodeIdentity, job, fp, kind, target string, observation bool) (contract.ModelFileOrder, bool, bool, error) {
	return s.deployTransport().AllowModelFileHandoff(ctx, tx, node, job, fp, kind, target, observation)
}
func (s *Server) sendModelFile(w http.ResponseWriter, r *http.Request, tx *sql.Tx, node basicNodeIdentity, claim basicClaim) {
	s.deployTransport().SendModelFile(w, r, tx, node, claim)
}
func (s *Server) iacInstallMinionBackend() contract.IACInstallMinionBackend {
	return s.deployTransport().IACInstallMinionBackend()
}
func (s *Server) authorizeIACInstallClaim(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, id string) (bool, bool, error) {
	return s.deployTransport().AuthorizeIACInstallClaim(ctx, tx, agent, id)
}
func (s *Server) admitIACInstallMinion(r *http.Request, tx *sql.Tx, order contract.IACInstallOrder, targets []contract.IACInstallTarget) (contract.IACInstallBinding, error) {
	return s.deployTransport().AdmitIACInstallMinion(r, tx, order, targets)
}
func (s *Server) observeIACInstallMinion(ctx context.Context, tx *sql.Tx, order contract.IACInstallOrder, target contract.IACInstallTarget) (string, error) {
	return s.deployTransport().ObserveIACInstallMinion(ctx, tx, order, target)
}
func queueIACBasicJob(ctx context.Context, tx *sql.Tx, plan contract.IACAgentBatch, work agentproto.OperationWork, kind, name, message, fingerprint string, absoluteDeadline ...time.Time) (map[string]string, error) {
	return transport.QueueIACBasicJob(ctx, tx, plan, work, kind, name, message, fingerprint, absoluteDeadline...)
}
func modelFileRiskAllowed(ctx context.Context, tx *sql.Tx, order contract.ModelFileOrder) (bool, error) {
	return transport.ModelFileRiskAllowed(ctx, tx, order)
}
func isIACInstallProvision(id string) bool     { return transport.IsIACInstallProvision(id) }
func validModelIACInstallAction(a string) bool { return transport.ValidModelIACInstallAction(a) }
func readRegisteredIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string, native bool) (map[string]contract.IACNode, error) {
	return transport.ReadRegisteredIACNodes(ctx, tx, env, app, actor, names, native)
}
func validModelFileOrder(order contract.ModelFileOrder) bool {
	return transport.ValidModelFileOrder(order)
}
func stackConfigSnapshotOwner(order contract.ModelFileOrder, fp string) string {
	return transport.StackConfigSnapshotOwner(order, fp)
}
func validIACInstallOrigin(order contract.IACInstallOrder, target string) bool {
	return transport.ValidIACInstallOrigin(order, target)
}

func (s *Server) stackOpsService() *stackops.Service {
	root := s.platformServer()
	return &stackops.Service{
		DB:                s.DB,
		RootDB:            root.DB,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		StackStatusRules:  root.options.StackStatusRules,
		LegacyProject:     s.legacyProject,
		LegacyAppID:       s.legacyAppID,
		ProjectAuth:       s.project,
		OpenEnvScope: func(ctx context.Context, project string) (stackops.EnvScope, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return stackops.EnvScope{}, nil, err
			}
			return stackops.EnvScope{
				DB:      scoped.DB,
				AppID:   scoped.legacyAppID(),
				Service: scoped.stackOpsService(),
			}, cleanup, nil
		},
		ScopeForEnv: func(env string) *stackops.Service {
			if s.legacyProject() == env {
				return s.stackOpsService()
			}
			return (&Server{options: s.environmentOptions(env), legacyRoot: root}).stackOpsService()
		},
		OpsService:             s.opsService,
		AuthorizeIACRoute:      s.authorizeIACRoute,
		QueueIACBasicJob:       queueIACBasicJob,
		RunNodeServiceCheck:    s.runNodeServiceCheck,
		AuditPlatformEvent:     s.auditPlatformEvent,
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
	}
}

func (s *Server) registerStackOpsRoutes(m *http.ServeMux) { s.stackOpsService().RegisterRoutes(m) }
func (s *Server) stackStatusBackend() contract.StackStatusBackend {
	return s.stackOpsService().StackStatusBackend()
}
func (s *Server) stackCommandBackend() contract.StackCommandBackend {
	return s.stackOpsService().StackCommandBackend()
}
func (s *Server) runStackOpsChecks(ctx context.Context, app, actor, stackID, hostName, address string, checks []contract.StackOpsCheck) ([]observe.CheckResult, string, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return nil, "", err
	}
	return target.stackOpsService().RunStackOpsChecks(ctx, app, actor, stackID, hostName, address, checks)
}
func (s *Server) allowStackStatus(ctx context.Context, tx *sql.Tx, a basicNodeIdentity, job, fp string, work *agentproto.StackStatusWork) (bool, error) {
	return s.stackOpsService().AllowStackStatus(ctx, tx, a, job, fp, work)
}
func (s *Server) queueStackStatus(ctx context.Context, tx *sql.Tx, req contract.StackStatusRequest) error {
	return s.stackOpsService().QueueStackStatus(ctx, tx, req)
}
func (s *Server) readStackStatus(ctx context.Context, tx *sql.Tx, id, app string) (string, error) {
	return s.stackOpsService().ReadStackStatus(ctx, tx, id, app)
}

func (s *Server) releaseService() *release.Service {
	return &release.Service{
		DB:                   s.DB,
		LegacyAPIV1Prefix:    legacyAPIV1Prefix,
		LegacyAgentPrefix:    legacyAgentPrefix,
		Routes:               s.routes,
		SoftwarePackageRoot:  s.options.SoftwarePackageRoot,
		CredentialKey:        s.options.Delivery.CredentialKey,
		WithEnvTables:        s.withEnvTablesTx,
		ProjectAuth:          s.project,
		RecordAgentInventory: s.recordReleaseAgentInventory,
		AllowDeploy:          allowDeploy,
		NodeBusyCheck: func(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
			inFlight, err := nodeLifecycleInFlight(ctx, tx, nodeID)
			if err != nil || inFlight {
				return inFlight, err
			}
			return nodeProvisionInFlight(ctx, tx, nodeID)
		},
	}
}

func (s *Server) flowService() *flow.Service {
	return &flow.Service{
		DB:                s.DB,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		ProjectAuth:       s.project,
		Releases:          s.releaseService(),
	}
}

func (s *Server) RunWorker(ctx context.Context) { s.releaseService().RunWorker(ctx) }
func (s *Server) sweepReleases(ctx context.Context) error {
	return s.releaseService().SweepReleases(ctx)
}
func (s *Server) sweepReleaseProject(ctx context.Context, project string) error {
	return s.releaseService().SweepReleaseProject(ctx, project)
}
func (s *Server) registerCatalog(mux *http.ServeMux)  { s.releaseService().RegisterCatalog(mux) }
func (s *Server) registerReleases(mux *http.ServeMux) { s.releaseService().RegisterRoutes(mux) }
func (s *Server) reserveRelease(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint string, input releaseInput) (string, bool, error) {
	return s.releaseService().ReserveRelease(ctx, tx, project, actor, key, fingerprint, input)
}
func (s *Server) createReleaseTransaction(ctx context.Context, project, actor, key, fingerprint string, input releaseInput) (string, bool, error) {
	return s.releaseService().CreateReleaseTransaction(ctx, project, actor, key, fingerprint, input)
}
func (s *Server) readReleaseDetail(ctx context.Context, project, id string) (releaseRecord, error) {
	return s.releaseService().ReadReleaseDetail(ctx, project, id)
}
func (s *Server) cancelReleaseTransaction(ctx context.Context, project, id, actor string) error {
	return s.releaseService().CancelReleaseTransaction(ctx, project, id, actor)
}
func (s *Server) deriveReleaseTransaction(ctx context.Context, project, source, actor, operation, key string) (string, bool, error) {
	return s.releaseService().DeriveReleaseTransaction(ctx, project, source, actor, operation, key)
}
func (s *Server) hostSoftwareDirectory(project string, create bool) (string, error) {
	return s.releaseService().HostSoftwareDirectory(project, create)
}
func (s *Server) RunSchedules(ctx context.Context) { s.flowService().RunSchedules(ctx) }
func (s *Server) runWorkflowReconciliation(ctx context.Context) {
	s.flowService().RunWorkflowReconciliation(ctx)
}
func (s *Server) advanceFlow(ctx context.Context, p, id string) error {
	return s.flowService().AdvanceFlow(ctx, p, id)
}
func (s *Server) executeDueSchedule(ctx context.Context, p, id string, at time.Time) error {
	return s.flowService().ExecuteDueSchedule(ctx, p, id, at)
}
func (s *Server) releaseAgentTransaction(ctx context.Context, r *http.Request) (*sql.Tx, release.ReleaseAgentIdentity, error) {
	return s.releaseService().ReleaseAgentTransaction(ctx, r)
}

func readRiskPolicy(ctx context.Context, tx *sql.Tx, project, op string) (bool, error) {
	return approval.ReadRiskPolicy(ctx, tx, project, op)
}

func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, lockLocalSession, actor, project, minRole)
}

func checkOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) error {
	return approval.CheckOperationRisk(r, tx, actor, project, operation, resource)
}

func consumeOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) (string, error) {
	return approval.ConsumeOperationRisk(r, tx, actor, project, operation, resource)
}

func (s *Server) approvalService() *approval.Service {
	root := s.platformServer()
	credKey := root.options.Delivery.CredentialKey
	if credKey == "" {
		credKey = s.options.Delivery.CredentialKey
	}
	return &approval.Service{
		DB:                s.DB,
		LegacyProject:     s.legacyProject(),
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		CredentialKey:     credKey,
		WebhookHTTP:       root.approvalWebhookHTTP,
		SecureCookie:      s.options.SecureCookie,
		ActorAuth:         s.actor,
		ProjectAuth:       s.project,
		BusinessEnv: func(r *http.Request, actor string) (string, error) {
			env, err := s.businessEnvironment(r, actor)
			return env.ID, err
		},
		LockLocalSession: lockLocalSession,
	}
}

// ProcessPendingApprovalWebhook processes one due approval webhook delivery asynchronously.
func (s *Server) ProcessPendingApprovalWebhook(ctx context.Context) (bool, error) {
	return s.approvalService().ProcessPendingWebhookDelivery(ctx)
}

func (s *Server) gatewayService() *gateway.NativeService {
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
		ProjectAuth: s.project,
		WithEnvTx: func(ctx context.Context, tx *sql.Tx, environment string, createIfMissing bool, fn func(appID string) error) error {
			if environment == "" {
				environment = root.legacyProject()
			}
			appID := environment
			if environment == root.legacyProject() {
				appID = root.legacyAppID()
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

func (s *Server) observeService() *observe.Service {
	return &observe.Service{
		DB:                s.DB,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		Routes:            s.routes,
		ProjectAuth:       s.project,
		NodeCheckRunner:   s.runNodeServiceCheck,
	}
}

func (s *Server) upgradeService() *upgrade.Service {
	return &upgrade.Service{
		DB:               s.DB,
		Source:           s.options.Upgrade,
		AccountAdmin:     s.accountAdmin,
		LockLocalSession: lockLocalSession,
		CheckClearRisk: func(r *http.Request, tx *sql.Tx, actor, target string) error {
			return checkOperationRisk(r, tx, actor, s.legacyProject(), riskClearInstallation, target)
		},
		AccountEvent: accountEvent,
	}
}

func (s *Server) RecordRunningInstallation(ctx context.Context) error {
	return s.upgradeService().RecordRunningInstallation(ctx)
}

func (s *Server) recordInstallDigest(ctx context.Context, digest string) error {
	return s.upgradeService().RecordInstallDigest(ctx, digest)
}

func (s *Server) RunObservations(ctx context.Context) {
	s.observeService().RunObservations(ctx)
}

func (s *Server) syncIncidents(ctx context.Context, p string) error {
	return s.observeService().SyncIncidents(ctx, p)
}

// Exported platform & worker entrypoints for black-box integration tests and callers.
func SchemaMigrations() []store.Migration { return schemaMigrations() }
func ApplySchema(ctx context.Context, tx *sql.Tx) error {
	return applySchema(ctx, tx)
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
	if err = applySchema(ctx, tx); err != nil {
		return fmt.Errorf("initialize schema: %w", err)
	}
	if err = iam.SeedBuiltinRolesTx(ctx, tx); err != nil {
		return fmt.Errorf("seed builtin iam roles: %w", err)
	}
	if err = upgradeRegisteredEnvironmentStoragesTx(ctx, tx); err != nil {
		return fmt.Errorf("upgrade environment storages: %w", err)
	}
	var hasInstalledEnv bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)", installedEnv).Scan(&hasInstalledEnv); err != nil {
		return err
	}
	if hasInstalledEnv {
		_, instNS, err := prepareEnvironmentStorage(ctx, tx, installedEnv)
		if err != nil {
			return fmt.Errorf("prepare installed environment storage: %w", err)
		}
		if err = store.WithEnvironmentScope(ctx, tx, instNS, func() error {
			if _, err := iam.MigrateCMDBRolesToResourceBindingsTx(ctx, tx, installedEnv, "system"); err != nil {
				return fmt.Errorf("migrate cmdb roles to iam bindings: %w", err)
			}
			if _, err := observe.MigrateLegacyServiceChecksTx(ctx, tx, installedEnv, "system"); err != nil {
				return fmt.Errorf("migrate legacy service checks: %w", err)
			}
			if _, err := model.MigrateComponentTemplatesTx(ctx, tx); err != nil {
				return fmt.Errorf("migrate component templates: %w", err)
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
		return fmt.Errorf("initialize audit partitions: %w", err)
	}
	return nil
}

type EnvironmentQueue = environmentQueue

func NewChildWithRoot(root *Server, options Options) *Server {
	return &Server{legacyRoot: root, options: options, approvalWebhookHTTP: options.ApprovalWebhookHTTP}
}
func (s *Server) LegacyAppID() string   { return s.legacyAppID() }
func (s *Server) LegacyProject() string { return s.legacyProject() }
func (s *Server) SetApprovalWebhookHTTP(cfg *approval.WebhookHTTPConfig) {
	s.platformServer().approvalWebhookHTTP = cfg
}
func (s *Server) ExpireBasicJobs(ctx context.Context) (bool, error) {
	return s.expireBasicJob(ctx)
}
func (s *Server) ProcessEngineering(ctx context.Context) (bool, error) {
	return s.processEngineering(ctx)
}
func (s *Server) ProcessEngineeringCheck(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	return target.engineeringService().ProcessEngineeringCheck(ctx)
}
func (s *Server) ProcessPeriodicChecks(ctx context.Context) (int, error) {
	return s.SchedulerRunner().DrainKind(ctx, observe.KindPeriodicCheck, 100)
}
func (s *Server) ProcessMaintenanceOnce(ctx context.Context) (bool, error) {
	return s.SchedulerRunner().ProcessKindOnce(ctx, kindSystemMaintenance)
}
func (s *Server) ProcessEngineeringTemplates(ctx context.Context) (bool, error) {
	return s.processEngineeringTemplates(ctx)
}
func (s *Server) AdvanceFlow(ctx context.Context, project, id string) error {
	return s.advanceFlow(ctx, project, id)
}
func (s *Server) ExecuteDueSchedule(ctx context.Context, project, id string, at time.Time) error {
	return s.executeDueSchedule(ctx, project, id, at)
}
func (s *Server) SyncIncidents(ctx context.Context, project string) error {
	return s.syncIncidents(ctx, project)
}
func (s *Server) CreateReleaseTransaction(ctx context.Context, project, actor, key, fingerprint string, input release.ReleaseInput) (string, bool, error) {
	return s.createReleaseTransaction(ctx, project, actor, key, fingerprint, input)
}
func (s *Server) QueueNodeAction(r *http.Request, action, hostname, address, nodeID string) (string, bool, error) {
	return s.queueNodeAction(r, action, hostname, address, nodeID)
}
func (s *Server) QueueLegacyNodeAction(r *http.Request, action, hostname, address string) (string, bool, error) {
	return s.queueLegacyNodeAction(r, action, hostname, address)
}
func (s *Server) RecordInstallDigest(ctx context.Context, digest string) error {
	return s.recordInstallDigest(ctx, digest)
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
func (s *Server) ActiveEnvironment(r *http.Request, actorID string) (environment.EnvironmentView, error) {
	return s.activeEnvironment(r, actorID)
}
func (s *Server) InstalledRegistry(env string) environment.RegistrySettingsView {
	return s.installedRegistry(env)
}
func (s *Server) RegistryDeliveryOptions() wire.Options {
	return s.registryDeliveryOptions()
}
func (s *Server) ProcessFoundationSaltOp(ctx context.Context) (bool, error) {
	return s.processFoundationSaltOp(ctx)
}
func (s *Server) ProcessParameterImports(ctx context.Context) (bool, error) {
	return s.processParameterImports(ctx)
}
func (s *Server) ReleaseService() *release.Service {
	return s.releaseService()
}
func (s *Server) EngineeringService() *engineering.Service {
	return s.engineeringService()
}
func (s *Server) IACAgentBackend() contract.IACAgentOperations {
	return s.iacAgentBackend()
}
func (s *Server) IACInstallMinionBackend() contract.IACInstallMinionBackend {
	return s.iacInstallMinionBackend()
}
func NewEnvironmentQueue(interval time.Duration, run func(*Server, context.Context) (bool, error)) environmentQueue {
	return environmentQueue{interval: interval, run: run}
}
func (s *Server) RunEnvironmentQueues(ctx context.Context, queues ...environmentQueue) {
	s.runEnvironmentQueues(ctx, queues...)
}
func NewWithDB(db *sql.DB, options Options) *Server {
	return &Server{DB: db, options: options, approvalWebhookHTTP: options.ApprovalWebhookHTTP}
}
func (s *Server) RegisterReleases(m *http.ServeMux)      { s.registerReleases(m) }
func (s *Server) RegisterNodeLifecycle(m *http.ServeMux) { s.registerNodeLifecycle(m) }
func (s *Server) RegisterCatalog(m *http.ServeMux)       { s.registerCatalog(m) }

func (s *Server) Handler(site http.Handler) http.Handler {
	m := http.NewServeMux()
	iamSvc := s.iamService()
	s.routes = httpx.NewRouteRegistry(legacyAPIV1Prefix, iamSvc.AuthorizeMiddleware)
	iamSvc.Routes = s.routes
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]bool{"ok": true}) })
	m.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if s.DB.PingContext(ctx) != nil {
			fail(w, 503, "数据库暂不可用")
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	s.registerIdentity(m)
	iamSvc.RegisterRBAC(m)
	iamSvc.RegisterAuthSecurity(m)
	iamSvc.RegisterTokens(m)
	s.approvalService().RegisterRoutes(m)
	s.registerNativeAccounts(m)
	s.registerSystemEnvironments(m)
	s.registerAccessPolicies(m, true)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/ui/header/user", Scope: httpx.ScopeAuthenticated}, s.legacyPortalCurrentUser)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/ui/header/apps", Scope: httpx.ScopeAuthenticated}, s.legacyPortalApps)
	legacyRoutes := s.newLegacyRoutes()
	auditPages := auditpkg.PageService{DB: s.DB, ProjectAuth: s.project}
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/audit/page", Permission: perm.PermAuditLogRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, auditPages.ProjectAudit)
	auditSearch := auditpkg.SearchService{DB: s.DB, PlatformAuth: s.actor, ProjectAuth: s.project}
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/audit-logs", Permission: perm.PermSystemOpLogRead, Scope: httpx.ScopePlatform}, auditSearch.ListPlatformAuditLogs)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/audit-logs", Permission: perm.PermAuditLogRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, auditSearch.ListEnvAuditLogs)
	dictSvc := configcenter.UnifiedDictionaryService{
		ControlDB: s.DB,
		EnvDB: func(ctx context.Context, project string) (*sql.DB, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return nil, nil, err
			}
			return scoped.DB, cleanup, nil
		},
		ProjectAuth: s.project,
	}
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/dictionaries", Permission: perm.PermConfigItemRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.List)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/environments/{project}/dictionaries", Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.Create)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/environments/{project}/dictionaries/{id}", Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.Update)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/dictionaries/{id}", Permission: perm.PermConfigDictionaryWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, dictSvc.Delete)
	envDBOpener := func(ctx context.Context, project string) (*sql.DB, func(), error) {
		scoped, cleanup, err := s.openStackOpsScope(ctx, project)
		if err != nil {
			return nil, nil, err
		}
		return scoped.DB, cleanup, nil
	}
	ruleSvc := artifact.UnifiedArtifactRulesService{
		ControlDB:   s.DB,
		EnvDB:       envDBOpener,
		ProjectAuth: s.project,
	}
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/artifact-rulesets", Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, ruleSvc.ListRulesets)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/environments/{project}/artifact-rulesets", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, ruleSvc.CreateRuleset)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/environments/{project}/artifact-rulesets/{id}", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, ruleSvc.UpdateRuleset)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/artifact-rulesets/{id}", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, ruleSvc.DeleteRuleset)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/artifact-rules", Permission: perm.PermDeliveryProjectRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, ruleSvc.ListRules)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/environments/{project}/artifact-rules", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, ruleSvc.CreateRule)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/environments/{project}/artifact-rules/{id}", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, ruleSvc.UpdateRule)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/artifact-rules/{id}", Permission: perm.PermDeliveryRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, ruleSvc.DeleteRule)
	softArtSvc := software.UnifiedArtifactService{
		ControlDB: s.DB,
		EnvDB:     envDBOpener,
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, role string) (string, bool) {
			actor, ok := s.project(w, r, role)
			return actor.ID, ok
		},
	}
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/software-artifacts", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, softArtSvc.List)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/software-artifacts/{id}", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, softArtSvc.Get)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/environments/{project}/software-artifacts", Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, softArtSvc.Create)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/software-artifacts/{id}", Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, softArtSvc.Delete)
	relSvc := s.releaseService()
	relSvc.RegisterCatalog(m)
	s.registerNodeEnrollment(m)
	relSvc.RegisterRoutes(m)
	s.registerBasicAgent(m)
	s.registerNodeLifecycle(m)
	s.registerPeerProbeAPI(m)
	s.registerNodeProvision(m)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/releases/{release}/events", Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, relSvc.ReleaseEvents)
	relSvc.RegisterChanges(m)
	s.registerInventory(m)
	s.registerEnvironment(m)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/environments/{project}/apps/{app}/access", Permission: perm.PermEnvSettingsRead, PlatformPermission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.appPolicy)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/system/environments/{project}/apps/{app}/access", Permission: perm.PermEnvSettingsWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.appPolicy)
	flowSvc := s.flowService()
	flowSvc.RegisterFlows(m)
	flowSvc.RegisterSchedules(m)
	s.observeService().RegisterRoutes(m)
	s.registerSchedulerRoutes(m)
	s.registerStackOpsRoutes(m)
	executions.Service{
		DB:                s.DB,
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       s.project,
		OpenEnvDB:         envDBOpener,
		ReadReleaseDetail: s.readReleaseDetail,
	}.RegisterRoutes(m)
	s.registerDeliveryServiceDeployModeRoute(m)
	ops.ScriptRegistryAPI{
		Ops:               s.opsService(),
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       s.project,
		OpenEnvScope: func(ctx context.Context, project string) (*sql.DB, string, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return nil, "", nil, err
			}
			return scoped.DB, scoped.legacyAppID(), cleanup, nil
		},
		AuditPlatformEvent: s.auditPlatformEvent,
	}.RegisterRoutes(m)
	apicall.APIService{
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ProjectAuth:       s.project,
		OpenEnvScope: func(ctx context.Context, project string) (apicall.EnvScope, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return apicall.EnvScope{}, nil, err
			}
			return apicall.EnvScope{
				DB:            scoped.DB,
				AppID:         scoped.legacyAppID(),
				CredentialKey: scoped.options.Delivery.CredentialKey,
			}, cleanup, nil
		},
		AuditPlatformEvent: s.auditPlatformEvent,
	}.RegisterRoutes(m)
	configcenter.BearerFetchAPI{
		Routes:            s.routes,
		LegacyAPIV1Prefix: legacyAPIV1Prefix,
		ReadPermission:    perm.PermConfigFileRead,
		ProjectAuth:       s.project,
		OpenEnvScope: func(ctx context.Context, project string) (configcenter.BearerFetchScope, func(), error) {
			scoped, cleanup, err := s.openStackOpsScope(ctx, project)
			if err != nil {
				return configcenter.BearerFetchScope{}, nil, err
			}
			return configcenter.BearerFetchScope{
				DB:            scoped.DB,
				AppID:         scoped.legacyAppID(),
				CredentialKey: scoped.options.Delivery.CredentialKey,
			}, cleanup, nil
		},
	}.RegisterRoutes(m)
	s.gatewayService().RegisterNativeRoutes(m)
	notFoundAPI := func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "接口不存在") }
	m.HandleFunc("/api/", notFoundAPI)
	m.HandleFunc("/agent/", notFoundAPI)
	m.HandleFunc(httpx.LegacyPrefix+"/api/", notFoundAPI)
	{
		m.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, pattern := legacyRoutes.Handler(r); pattern != "" {
				s.serveLegacyEnvironment(w, r, legacyRoutes)
				return
			}
			if site == nil {
				http.NotFound(w, r)
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				fail(w, 405, "此资源只支持读取")
				return
			}
			if s.gateOriginalDocument(w, r) {
				site.ServeHTTP(w, r)
			}
		}))
	}
	handler := auditpkg.RequestContextMiddleware(iamSvc.EnforceCSRF(s.observeService().Instrument(m)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
					fail(w, 403, "请求来源无效")
					return
				}
			}
		}
		handler.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, data any)       { httpx.WriteJSON(w, status, data) }
func fail(w http.ResponseWriter, status int, message string)      { httpx.Fail(w, status, message) }
func internalError(w http.ResponseWriter, err error)              { httpx.InternalError(w, err) }
func decode(w http.ResponseWriter, r *http.Request, dst any) bool { return httpx.Decode(w, r, dst) }
func decodeLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	return httpx.DecodeLimit(w, r, dst, limit)
}
func audit(ctx context.Context, tx *sql.Tx, projectID, actorID, action, target string) error {
	return auditpkg.Record(ctx, tx, projectID, actorID, action, target)
}
func projectRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]json.RawMessage, error) {
	return store.ProjectRows(ctx, tx, query, args...)
}
