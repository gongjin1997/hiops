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
	"hiops/internal/gaiaprovider"
	"hiops/internal/iacprovider"
	"hiops/internal/legacyappmodel"
	"hiops/internal/legacycmdb"
	"hiops/internal/legacyconfigcenter"
	"hiops/internal/legacydelivery"
	"hiops/internal/legacyobject"
	"hiops/internal/legacysoftware"
	"hiops/internal/legacysystem"
	"hiops/internal/upgradeartifact"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Options struct {
	EnrollmentAgentBinary     string
	SoftwarePackageRoot       string
	Maintenance               MaintenanceOptions
	Upgrade                   upgradeartifact.Source
	Dialing                   gaiaprovider.Reports
	IaCProvider               *iacprovider.Client
	IaCProviders              map[string]*iacprovider.Client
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
	StackStatusRules   []StackStatusRegistration
	AppDeploy          *legacyappmodel.Provider
	LegacyProject      string
	LegacyAppID        string
	Upstreams          string
	AdminPassword      string
	SecureCookie       bool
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
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE is_admin)").Scan(&exists); err != nil {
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

const (
	apiV1Prefix       = "/api/v1"
	legacyAPIV1Prefix = "/liveops/api/v1"
	agentAPIPrefix    = "/agent/v1"
	legacyAgentPrefix = "/liveops/api/v1/agent"
)

func handleAPI(m *http.ServeMux, method, suffix string, h http.HandlerFunc) {
	m.HandleFunc(method+" "+apiV1Prefix+suffix, h)
	m.HandleFunc(method+" "+legacyAPIV1Prefix+suffix, h)
}

// handleAgentRoute registers canonical /agent/v1/... endpoints alongside
// temporary /liveops/api/v1/agent/... aliases for older agents (removed in P8-01).
func handleAgentRoute(m *http.ServeMux, method, agentPath string, h http.HandlerFunc) {
	m.HandleFunc(method+" "+agentPath, h)
	if suffix, ok := strings.CutPrefix(agentPath, agentAPIPrefix); ok {
		m.HandleFunc(method+" "+legacyAgentPrefix+suffix, h)
	}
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
	handleAPI(m, "GET", "/environments/{project}/overview", s.projectOverview)
	s.registerIdentity(m)
	s.registerLegacyRisk(m)
	s.registerNativeAccounts(m)
	s.registerSystemEnvironments(m)
	s.registerAccessPolicies(m, true)
	handleAPI(m, "GET", "/ui/header/user", s.legacyPortalCurrentUser)
	handleAPI(m, "GET", "/ui/header/apps", s.legacyPortalApps)
	legacyRoutes := s.newLegacyRoutes()
	handleAPI(m, "GET", "/environments/{project}/audit/page", s.projectAudit)
	s.registerCatalog(m)
	s.registerNodeEnrollment(m)
	s.registerReleases(m)
	handleAPI(m, "GET", "/environments/{project}/releases/{release}/events", s.releaseEvents)
	s.registerChanges(m)
	s.registerInventory(m)
	s.registerEnvironment(m)
	handleAPI(m, "GET", "/system/environments/{project}/apps/{app}/access", s.appPolicy)
	handleAPI(m, "PUT", "/system/environments/{project}/apps/{app}/access", s.appPolicy)
	s.registerFlows(m)
	s.registerSchedules(m)
	s.registerTelemetry(m)
	s.registerGateway(m)
	notFoundAPI := func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "接口不存在") }
	m.HandleFunc("/api/", notFoundAPI)
	m.HandleFunc("/agent/", notFoundAPI)
	m.HandleFunc("/liveops/api/", notFoundAPI)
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
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/agent/") || strings.HasPrefix(r.URL.Path, "/liveops/api/") {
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
