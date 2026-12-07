package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"liveops/internal/gaiaprovider"
	"liveops/internal/iacprovider"
	"liveops/internal/legacyagent"
	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
	"liveops/internal/legacysoftware"
	"liveops/internal/legacysystem"
	"liveops/internal/upgradeartifact"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Options struct {
	DirectBasement            map[string]*DirectBasement
	EnrollmentAgentBinary     string
	SoftwarePackageRoot       string
	Maintenance               MaintenanceOptions
	Upgrade                   upgradeartifact.Source
	Dialing                   gaiaprovider.Reports
	IaCProvider               *iacprovider.Client
	IaCProviders              map[string]*iacprovider.Client
	EngineeringHistory        map[string]EngineeringHistoryConfig
	EnvironmentDSN            string
	CMDB                      legacycmdb.Options
	CMDBGaiaProviders         map[string]gaiaprovider.HostReader
	Software                  legacysoftware.Options
	Delivery                  legacydelivery.Options
	ConfigCenter              legacyconfigcenter.Options
	ConfigEnvironmentWorkKeys map[string]string
	SM4WorkKey                []byte
	EncryptUseSM4             bool
	AuditSigner               *AuditSigner
	IACFileRules              legacyappmodel.IACFileRegistry
	IACScriptRules            legacyappmodel.IACScriptRegistry
	SendAPIRules              legacyappmodel.SendAPIRegistry
	StackStatusRules          []StackStatusRegistration
	AppDeploy                 *legacyappmodel.Provider
	TenantResourceProviders   map[string]*legacyappmodel.Provider
	CSBOrderReaders           map[string]*legacyappmodel.CSBOrderReader
	HeartbeatProviders        map[string]*legacyagent.HeartbeatProvider
	MasterReportProviders     map[string]*legacyappmodel.MasterReportProvider
	HistoricalDNSReaders      map[string]*legacyappmodel.HistoricalDNSReader
	HistoricalGaussReaders    map[string]*legacyappmodel.HistoricalGaussReader
	CSBStackProviders         map[string]*legacyappmodel.CSBStackProvider
	XACProviders              map[string]*legacyappmodel.XACProvider

	ECSProviders                    map[string]*legacyappmodel.ECSProvider
	EKSProviders                    map[string]*legacyappmodel.EKSProvider
	ComponentProviders              map[string]*legacyappmodel.ComponentProvider
	ECRProviders                    map[string]*legacyappmodel.ECRProvider
	ELBCreateProviders              map[string]*legacyappmodel.ELBCreateProvider
	ModelEC2Providers               map[string]*legacyappmodel.ModelEC2Provider
	ACLProviders                    map[string]*legacyappmodel.ACLProvider
	DNSBindProviders                map[string]*legacyappmodel.DNSBindProvider
	GaussOpProviders                map[string]*legacyappmodel.GaussOpProvider
	RuntimeGlobalParameterProviders map[string]*legacyappmodel.RuntimeGlobalParameterProvider
	LegacyProject                   string
	LegacyAppID                     string
	Upstreams                       string
	AdminPassword                   string
	SeedSamples                     bool
	SecureCookie                    bool
	DisableCSB                      bool
}

type Server struct {
	saltOnce               sync.Once
	saltBackend            *legacysystem.SaltBackend
	legacyRoot             *Server
	scopeMu                sync.Mutex
	scopesClosed           bool
	scopes                 map[string]*legacyEnvironment
	openingScopes          map[string]*environmentOpen
	environmentConnections environmentConnections
	upstreams              map[string]*url.URL
	gatewayClient          *http.Client
	DB                     *sql.DB
	options                Options
	loginMu                sync.Mutex
	attempts               map[string]loginAttempt
	dummyPassword          string
}

type Actor struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
	Role     string `json:"role,omitempty"`
	IsAdmin  bool   `json:"isAdmin"`
}

const baseSchema = `
CREATE TABLE IF NOT EXISTS users (
 id text PRIMARY KEY, username text NOT NULL UNIQUE, name text NOT NULL, password_hash text NOT NULL,
 is_admin boolean NOT NULL DEFAULT false
);
CREATE TABLE IF NOT EXISTS projects (id text PRIMARY KEY, name text NOT NULL UNIQUE);
CREATE TABLE IF NOT EXISTS memberships (
 project_id text NOT NULL REFERENCES projects(id), user_id text NOT NULL REFERENCES users(id),
 role text NOT NULL CHECK (role IN ('admin','operator','viewer')), PRIMARY KEY(project_id,user_id)
);
CREATE INDEX IF NOT EXISTS memberships_by_user ON memberships(user_id,project_id);
CREATE TABLE IF NOT EXISTS sessions (
 token_hash text PRIMARY KEY, user_id text NOT NULL REFERENCES users(id), expires_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_expiry ON sessions(expires_at);
CREATE TABLE IF NOT EXISTS audit_events(
 id bigserial PRIMARY KEY, project_id text NOT NULL REFERENCES projects(id), actor text NOT NULL,
 action text NOT NULL, target text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS audit_events_project_time ON audit_events(project_id,id DESC);
CREATE TABLE IF NOT EXISTS bootstrap_keys (key text PRIMARY KEY);
`

func uid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func tokenDigest(v string) string {
	hash := sha256.Sum256([]byte(v))
	return hex.EncodeToString(hash[:])
}

func New(ctx context.Context, db *sql.DB, options Options) (*Server, error) {
	if err := options.bindInstalledConfigWorkKey(); err != nil {
		return nil, err
	}
	dummy, err := hashAccountPassword(uid())
	if err != nil {
		return nil, err
	}
	installed := options.LegacyProject
	if installed == "" {
		installed = defaultInstalledEnvironment
	}
	options.Delivery.ParameterImportSourceID = legacydelivery.ParameterImportSourceID(options.Delivery.VersionSourceDir, options.Delivery.ParameterImportSourceID)
	options.AppDeploy = options.AppDeploy.WithTenantResourceProvider(options.TenantResourceProviders[installed]).WithCSBOrderReader(options.CSBOrderReaders[installed])
	options.AppDeploy = options.AppDeploy.WithRuntimeGlobalParameterProvider(options.RuntimeGlobalParameterProviders[installed]).WithMasterReportProvider(options.MasterReportProviders[installed])
	options.AppDeploy = options.AppDeploy.WithCSBStackProvider(options.CSBStackProviders[installed]).WithELBCreateProvider(options.ELBCreateProviders[installed])
	options.AppDeploy = options.AppDeploy.WithXACProvider(options.XACProviders[installed])
	options.AppDeploy = options.AppDeploy.WithECSProvider(options.ECSProviders[installed])
	options.AppDeploy = options.AppDeploy.WithEKSProvider(options.EKSProviders[installed])
	options.AppDeploy = options.AppDeploy.WithComponentProvider(options.ComponentProviders[installed])
	options.AppDeploy = options.AppDeploy.WithECRProvider(options.ECRProviders[installed])
	installedModelApp := options.LegacyAppID
	if installedModelApp == "" {
		installedModelApp = installed
	}
	options.AppDeploy = options.AppDeploy.WithModelEC2Provider(installed, installedModelApp, options.ModelEC2Providers[installed], true)
	options.AppDeploy = options.AppDeploy.WithACLProvider(options.ACLProviders[installed]).WithDNSBindProvider(options.DNSBindProviders[installed]).WithGaussOpProvider(options.GaussOpProviders[installed]).WithCSBDisabled(options.DisableCSB)
	options.AppDeploy = options.AppDeploy.WithHistoricalDNSReader(options.HistoricalDNSReaders[installed])
	options.AppDeploy = options.AppDeploy.WithHistoricalGaussReader(options.HistoricalGaussReaders[installed])
	if provider := options.IaCProviders[installed]; provider != nil {
		options.IaCProvider = provider
	}
	if provider := options.CMDBGaiaProviders[installed]; provider.Available() {
		options.CMDB.HostIntelligence = provider.Lookup
	}
	if options.AuditSigner != nil {
		setActiveAuditSigner(options.AuditSigner)
	}
	s := &Server{DB: db, options: options, attempts: make(map[string]loginAttempt), dummyPassword: dummy}
	s.bindDeliveryLibrary()
	s.upstreams, err = parseUpstreams(options.Upstreams)
	if err != nil {
		return nil, err
	}
	s.gatewayClient = &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901648)"); err != nil {
		return nil, err
	}
	if err = applySchema(ctx, tx); err != nil {
		return nil, fmt.Errorf("initialize schema: %w", err)
	}
	if len(options.CSBOrderReaders) > 0 {
		if err = s.reservePriorCSBOrders(ctx, tx, installed, options.CSBOrderReaders); err != nil {
			return nil, fmt.Errorf("恢复已核对的 CSB 订单编号归属: %w", err)
		}
	}
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE is_admin)").Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		if !validPassword(options.AdminPassword) {
			return nil, errors.New("首次启动请设置 LIVEOPS_ADMIN_PASSWORD（12 至 72 字节）")
		}
		hash, err := hashAccountPassword(options.AdminPassword)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO users(id,username,name,password_hash,is_admin) VALUES ('initial-admin','admin','平台管理员',$1,true)", hash); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO projects(id,name) VALUES ('main','默认环境')"); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO memberships VALUES ('main','initial-admin','admin')"); err != nil {
			return nil, err
		}
		if err = audit(ctx, tx, "main", "initial-admin", "environment.create", "默认环境"); err != nil {
			return nil, err
		}
	}
	if options.SeedSamples {
		if err = seedDemo(ctx, tx); err == nil {
			err = seedDemoCatalog(ctx, tx, s.upstreams["platform"] != nil)
		}
		if err != nil {
			return nil, fmt.Errorf("initialize demo: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) bindDeliveryLibrary() {
	o := &s.options.Delivery
	store := o.Storage
	// An explicitly selected file or object source must report its own errors.
	if store.IsNative() || store.Endpoint != "" || store.DefaultBucket != "" || store.AccessKey != "" || store.SecretKey != "" ||
		o.VersionSourceDir != "" || o.VersionSourceBucket != "" || o.TemplateTargetDir != "" || o.TemplateTargetBucket != "" {
		return
	}
	o.Storage = legacyobject.Native(s.DB, s.legacyAppID())
	o.VersionSourceBucket = o.Storage.DefaultBucket
}

func (s *Server) Handler(site http.Handler) http.Handler {
	m := http.NewServeMux()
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
	m.HandleFunc("GET /liveops/api/v1/environments/{project}/overview", s.projectOverview)
	s.registerIdentity(m)
	s.registerLegacyRisk(m)
	s.registerNativeAccounts(m)
	s.registerSystemEnvironments(m)
	s.registerAccessPolicies(m, true)
	m.HandleFunc("GET /liveops/api/v1/ui/header/user", s.legacyPortalCurrentUser)
	m.HandleFunc("GET /liveops/api/v1/ui/header/apps", s.legacyPortalApps)
	legacyRoutes := s.newLegacyRoutes()
	serveCSBOrders := func(w http.ResponseWriter, r *http.Request) {
		s.serveLegacyEnvironment(w, r, legacyRoutes)
	}
	m.HandleFunc("GET "+legacyappmodel.CSBOrderPath, serveCSBOrders)
	m.HandleFunc("POST "+legacyappmodel.CSBOrderPath, serveCSBOrders)
	m.HandleFunc("POST "+legacyappmodel.CSBReportRetryPath, serveCSBOrders)
	m.HandleFunc("GET /liveops/api/v1/environments/{project}/audit/page", s.projectAudit)
	s.registerCatalog(m)
	s.registerNodeEnrollment(m)
	s.registerReleases(m)
	m.HandleFunc("GET /liveops/api/v1/environments/{project}/releases/{release}/events", s.releaseEvents)
	s.registerChanges(m)
	s.registerInventory(m)
	s.registerEnvironment(m)
	m.HandleFunc("GET /liveops/api/v1/system/environments/{project}/apps/{app}/access", s.appPolicy)
	m.HandleFunc("PUT /liveops/api/v1/system/environments/{project}/apps/{app}/access", s.appPolicy)
	s.registerFlows(m)
	s.registerSchedules(m)
	s.registerTelemetry(m)
	s.registerGateway(m)
	m.HandleFunc("/liveops/api/", func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "接口不存在") })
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
	handler := s.instrument(m)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/liveops/api/") {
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

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if data != nil {
		_ = json.NewEncoder(w).Encode(data)
	}
}
func fail(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
func internalError(w http.ResponseWriter, err error) {
	log.Printf("request failed: %v", err)
	fail(w, 500, "操作未完成，请稍后重试")
}
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	return decodeLimit(w, r, dst, 2<<20)
}
func decodeLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		fail(w, 400, "请求内容无效")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		fail(w, 400, "请求包含额外内容")
		return false
	}
	return true
}
var activeAuditSignerMu struct {
	sync.RWMutex
	signer *AuditSigner
}

func setActiveAuditSigner(signer *AuditSigner) {
	activeAuditSignerMu.Lock()
	activeAuditSignerMu.signer = signer
	activeAuditSignerMu.Unlock()
}

func audit(ctx context.Context, tx *sql.Tx, projectID, actorID, action, target string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES ($1,$2,$3,$4)", projectID, actorID, action, target)
	if err == nil {
		activeAuditSignerMu.RLock()
		signer := activeAuditSignerMu.signer
		activeAuditSignerMu.RUnlock()
		if signer != nil {
			log.Printf("security_audit %s", signer.FormatSignedAuditRecord(time.Now(), projectID, actorID, action, target))
		}
	}
	return err
}
