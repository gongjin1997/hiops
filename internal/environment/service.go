package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	EnvironmentSchema                   = environmentSchema
	SystemEnvironmentSchema             = systemEnvironmentSchema
	LegacyMaintenanceSchema             = legacyMaintenanceSchema
	EnvironmentRegistrySchema           = environmentRegistrySchema
	EnvironmentRegistryPrivateTLSSchema = environmentRegistryPrivateTLSSchema
	DeliveryFileRoot                    = deliveryFileRoot
	BusinessEnvironmentKey              = businessEnvironmentKey

	maxConfigurationBytes     = release.MaxConfigurationBytes
	sessionCookieName         = iam.SessionCookieName
	activeLocalAccount        = iam.ActiveLocalAccount
	stackConfigSourceRead     = iam.StackConfigSourceRead
	environmentAdministration = store.EnvironmentAdministrationQuery
)

var (
	applicationSlug = release.ApplicationSlug
	usernamePattern = iam.UsernamePattern
	ranks           = store.RoleRanks
)

type (
	Actor                 = httpx.Actor
	releaseError          = httpx.ReleaseError
	portalInput           = httpx.PortalInput
	catalogConfig         = release.CatalogConfig
	businessRoute         = iam.BusinessRoute
	EnvironmentView       = environmentView
	SystemEnvironmentView = systemEnvironmentView
	EnvironmentMember     = environmentMember
	DeliveryFileEntry     = deliveryFileEntry
	RegistrySettingsView  = registrySettingsView
	RegistryConfig        = registryConfiguration
	RegistrySecret        = registrySecret
)

type Service struct {
	DB                  *sql.DB
	IAM                 *iam.Service
	Routes              *httpx.RouteRegistry
	LegacyAPIV1Prefix   string
	EnvironmentDSN      string
	Delivery            delivery.Options
	Maintenance         MaintenanceOptions
	ConfigWorkKeyLen    int
	IsRoot              bool
	LegacyProject       func() string
	LegacyAppID         func() string
	RootLegacyProject   func() string
	RootDeliveryOptions func() delivery.Options
	OpenScopedDelivery  func(ctx context.Context, env string) (db *sql.DB, appID string, opts delivery.Options, err error)
	WithEnvTables       func(ctx context.Context, tx *sql.Tx, project string, createIfMissing bool, fn func() error) error
}

func (s *Service) withEnvTables(ctx context.Context, tx *sql.Tx, project string, createIfMissing bool, fn func() error) error {
	if s.WithEnvTables != nil {
		return s.WithEnvTables(ctx, tx, project, createIfMissing, fn)
	}
	return store.WithEnvironmentTablesIfScoped(ctx, tx, project, fn)
}

func (s *Service) handleAPI(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAPI(m, s.LegacyAPIV1Prefix, method, path, h)
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}

func (s *Service) actor(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	return s.IAM.Actor(w, r)
}
func (s *Service) project(w http.ResponseWriter, r *http.Request, minRole string) (Actor, bool) {
	return s.IAM.Project(w, r, minRole)
}
func (s *Service) accountAdmin(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	return s.IAM.AccountAdmin(w, r)
}
func (s *Service) accountTransaction(r *http.Request, actor Actor) (*sql.Tx, error) {
	return s.IAM.AccountTransaction(r, actor)
}
func (s *Service) legacyProject() string { return s.LegacyProject() }
func (s *Service) legacyAppID() string   { return s.LegacyAppID() }

func (s *Service) RegisterEnvironment(m *http.ServeMux)        { s.registerEnvironment(m) }
func (s *Service) RegisterSystemEnvironments(m *http.ServeMux) { s.registerSystemEnvironments(m) }
func (s *Service) RegisterEnvironmentAlias(m *http.ServeMux, method, suffix string, h http.HandlerFunc) {
	s.registerEnvironmentAlias(m, method, suffix, h)
}
func (s *Service) BusinessEnvironment(r *http.Request, actorID string) (EnvironmentView, error) {
	return s.businessEnvironment(r, actorID)
}
func (s *Service) ActiveEnvironment(r *http.Request, actorID string) (EnvironmentView, error) {
	return s.activeEnvironment(r, actorID)
}
func (s *Service) RegistryDeliveryOptions() delivery.Options { return s.registryDeliveryOptions() }
func (s *Service) InstalledRegistry(env string) RegistrySettingsView {
	return s.installedRegistry(env)
}
func (s *Service) AuthorizeLegacyRoutes(r *http.Request, tx *sql.Tx, write bool, routes []businessRoute) (bool, error) {
	return s.authorizeLegacyRoutes(r, tx, write, routes)
}
func (s *Service) AuthorizeLibraryTransfer(r *http.Request, tx *sql.Tx, filename string, write bool) (bool, error) {
	return s.authorizeLibraryTransfer(r, tx, filename, write)
}
func (s *Service) AuthorizeLibraryModel(r *http.Request, tx *sql.Tx, write bool) (bool, error) {
	return s.authorizeLibraryModel(r, tx, write)
}
func (s *Service) OpenLegacyLibraryRead(w http.ResponseWriter, r *http.Request, content bool) (*sql.Tx, bool) {
	return s.openLegacyLibraryRead(w, r, content)
}
func (s *Service) AuthorizeLibraryObjectRead(r *http.Request, tx *sql.Tx) (bool, error) {
	return s.authorizeLibraryObjectRead(r, tx)
}
func (s *Service) CanReadStackConfigText(r *http.Request, tx *sql.Tx) (bool, error) {
	return s.canReadStackConfigText(r, tx)
}
func (s *Service) ProcessLegacyMaintenance(ctx context.Context) (bool, error) {
	return s.processLegacyMaintenance(ctx)
}
func (s *Service) MaintainLegacyDataAt(ctx context.Context, now time.Time) (bool, error) {
	return s.maintainLegacyDataAt(ctx, now)
}

func RegistryCredentialsWire(cfg RegistryConfig, secret RegistrySecret) (string, error) {
	return registryCredentialsWire(cfg, secret)
}
func ValidPageEnvironment(id string) bool { return validPageEnvironment(id) }
func RequestedBusinessEnvironment(r *http.Request) (string, bool) {
	return requestedBusinessEnvironment(r)
}
func RemovePageSelector(r *http.Request) { removePageSelector(r) }
func UnavailableBusinessPage(w http.ResponseWriter, r *http.Request) {
	unavailableBusinessPage(w, r)
}

// Package-local shims to shared foundation packages.
func writeJSON(w http.ResponseWriter, code int, v any)          { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string)          { httpx.Fail(w, code, msg) }
func internalError(w http.ResponseWriter, err error)            { httpx.InternalError(w, err) }
func decode(w http.ResponseWriter, r *http.Request, v any) bool { return httpx.Decode(w, r, v) }
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	return httpx.DecodeLimit(w, r, v, limit)
}
func changeHTTP(w http.ResponseWriter, err error)     { httpx.ChangeHTTP(w, err) }
func changeBad(msg string) error                      { return httpx.ChangeBad(msg) }
func inventoryError(w http.ResponseWriter, err error) { httpx.InventoryError(w, err) }
func releaseConflict(msg string) error                { return httpx.ReleaseConflict(msg) }
func validLabel(v string) bool                        { return httpx.ValidLabel(v) }
func validReleaseText(v string, limit int) bool       { return release.ValidReleaseText(v, limit) }
func releaseHash(b []byte) string                     { return release.ReleaseHash(b) }
func changeKey(r *http.Request) (string, error)       { return release.ChangeKey(r) }
func insertCatalogConfig(ctx context.Context, tx *sql.Tx, projectID string, config catalogConfig) error {
	return release.InsertCatalogConfig(ctx, tx, projectID, config)
}
func uid() string                   { return store.UID() }
func tokenDigest(raw string) string { return store.TokenDigest(raw) }
func projectRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]json.RawMessage, error) {
	return store.ProjectRows(ctx, tx, query, args...)
}
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func authorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string) error {
	return release.AuthorizeChange(ctx, tx, project, id, requested)
}
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func lockLocalSession(r *http.Request, tx *sql.Tx, actorID string, write bool) (string, bool, error) {
	return iam.LockLocalSession(r, tx, actorID, write)
}
func checkBusinessPolicy(w http.ResponseWriter, ctx context.Context, db iam.BusinessPolicyDB, env, role, user string, routes []businessRoute, requireAllAliases bool) bool {
	return iam.CheckBusinessPolicy(w, ctx, db, env, role, user, routes, requireAllAliases)
}
func evaluateBusinessPolicy(ctx context.Context, db iam.BusinessPolicyDB, env, role, user string, routes []businessRoute, requireAllAliases bool) (bool, error) {
	return iam.EvaluateBusinessPolicy(ctx, db, env, role, user, routes, requireAllAliases)
}
