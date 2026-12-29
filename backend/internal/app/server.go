package app

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/wire"
	"hiops/internal/delivery/workflow"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/password"
	"hiops/internal/outbound"
	"hiops/internal/schema"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

type Options struct {
	// DSN reaches the database that New gets. The server opens a pool for each
	// environment with it and listens for new work.
	DSN                   string
	EnrollmentAgentBinary string
	SoftwarePackageRoot   string
	SoftwareStageDir      string
	Upgrade               upgrade.Source
	Delivery              wire.Options
	AuditSigner           *auditpkg.AuditSigner
	AdminPassword         string
	SecureCookie          bool
	StrictCSRF            bool
	GatewayUpstreamTLS    *tls.Config
}

// Server wires the services of all domains to one database. The services in
// its fields keep state; the others are built where they are used.
type Server struct {
	DB      *sql.DB
	options Options
	Envs    *store.Environments
	Routes  *httpx.RouteRegistry

	IAM       *iam.Service
	Versions  *version.Service
	Sites     *site.Service
	Execution *execution.Service
	Workflows *workflow.Service

	handlerOnce sync.Once
	handler     http.Handler
}

func New(ctx context.Context, db *sql.DB, options Options) (*Server, error) {
	if options.DSN == "" {
		return nil, errors.New("缺少数据库连接地址")
	}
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
	outbound.SetPlatformRegisteredProvider(func(c context.Context, purpose string) []string {
		return environment.PlatformRegisteredEndpoints(c, db, purpose)
	})
	s, err := assemble(db, options)
	if err != nil {
		return nil, err
	}
	if err = initialize(ctx, db, func(tx *sql.Tx) error { return seed(ctx, tx, options.AdminPassword) }); err != nil {
		return nil, err
	}
	environment.SyncRuntimeSettingsFromDB(ctx, db)
	if cleaned, cerr := s.Versions.CleanupStaleImports(ctx); cerr != nil {
		slog.Warn("cleanup stale product version imports failed", "error", cerr)
	} else if cleaned > 0 {
		slog.Info("cleaned up stale importing product versions on startup", "count", cleaned)
	}
	return s, nil
}

// assemble builds the services. It does not use the database.
func assemble(db *sql.DB, options Options) (*Server, error) {
	iamSvc, err := iam.NewService(db, options.SecureCookie)
	if err != nil {
		return nil, err
	}
	iamSvc.CredentialKey = options.Delivery.CredentialKey
	iamSvc.StrictCSRF = options.StrictCSRF
	iamSvc.ExternalURL = func(ctx context.Context) string { return environment.ReadExternalURL(ctx, db) }
	s := &Server{DB: db, options: options, Envs: store.NewEnvironments(db, options.DSN), IAM: iamSvc}
	s.Routes = httpx.NewRouteRegistry(iamSvc.AuthorizeMiddleware)
	iamSvc.Routes = s.Routes
	s.Versions = s.newVersionService()
	s.Sites = s.newSiteService()
	s.Execution = s.newExecutionService()
	s.Workflows = s.newWorkflowService()
	return s, nil
}

// seed adds the first administrator and the first environment to a new
// database.
func seed(ctx context.Context, tx *sql.Tx, adminPassword string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM iam_users WHERE is_admin)").Scan(&exists); err != nil || exists {
		return err
	}
	if !iam.ValidPassword(adminPassword) {
		return errors.New("首次启动请通过 HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE 配置管理员口令（12 至 72 字节）")
	}
	hash, err := password.Hash(adminPassword)
	if err != nil {
		return err
	}
	if err = iam.CreateFirstAdminTx(ctx, tx, "admin", "平台管理员", hash, false); err != nil {
		return err
	}
	return auditpkg.Record(ctx, tx, store.InstalledEnvironment, iam.FirstAdminID, "environment.create", "默认环境")
}

// CreateSchema creates the platform tables and the current audit partitions
// without requiring initial administrator credentials.
func CreateSchema(ctx context.Context, db *sql.DB) error {
	return initialize(ctx, db, func(*sql.Tx) error { return nil })
}

func initialize(ctx context.Context, db *sql.DB, seed func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901648)"); err != nil {
		return err
	}
	if err = schema.Create(ctx, tx); err != nil {
		return err
	}
	if err = auditpkg.EnsureUpcomingAuditPartitions(ctx, tx, time.Now()); err != nil {
		return fmt.Errorf("建审计分区：%w", err)
	}
	if err = seed(tx); err != nil {
		return err
	}
	return tx.Commit()
}
