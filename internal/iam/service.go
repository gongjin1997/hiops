package iam

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sync"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

var UsernamePattern = usernamePattern

const (
	SessionCookieName          = sessionCookieName
	CSRFCookieName             = csrfCookieName
	ActiveLocalAccount         = activeLocalAccount
	AppAccessSchema            = appAccessSchema
	LegacyPortalIdentitySchema = legacyPortalIdentitySchema
	NativeAccountsSchema       = nativeAccountsSchema
	SSOSchema                  = ssoSchema
	IdentityDirectorySchema    = identityDirectorySchema
	AccountDirectorySchema     = accountDirectorySchema
	StackConfigSourceRead      = stackConfigSourceRead
	environmentAdministration  = store.EnvironmentAdministrationQuery
)

func AccessPoliciesSchema() string {
	return accessPoliciesSchema
}

type (
	Actor             = httpx.Actor
	releaseError      = httpx.ReleaseError
	BusinessRoute     = businessRoute
	BusinessPolicyDB  = businessPolicyQuery
	NativeAccount     = nativeAccount
	AccountCredential = accountCredential
	AccountUpdate     = accountUpdate
)

type loginLimiter struct {
	mu            sync.Mutex
	attempts      map[string]loginAttempt
	dummyPassword string
}

type Service struct {
	DB                   *sql.DB
	SecureCookie         bool
	LegacyAPIV1Prefix    string
	OriginalSystemPrefix string
	CredentialKey        string
	StrictCSRF           bool
	LegacyProject        func() string
	LegacyAppID          func() string
	Routes               *httpx.RouteRegistry
	limiter              *loginLimiter
}

func NewService(db *sql.DB, secureCookie bool, legacyAPIV1Prefix, originalSystemPrefix string, legacyProject, legacyAppID func() string) (*Service, error) {
	dummy, err := hashAccountPassword(uid() + uid())
	if err != nil {
		return nil, err
	}
	return &Service{
		DB:                   db,
		SecureCookie:         secureCookie,
		LegacyAPIV1Prefix:    legacyAPIV1Prefix,
		OriginalSystemPrefix: originalSystemPrefix,
		LegacyProject:        legacyProject,
		LegacyAppID:          legacyAppID,
		limiter: &loginLimiter{
			attempts:      map[string]loginAttempt{},
			dummyPassword: dummy,
		},
	}, nil
}

func (s *Service) WithScope(db *sql.DB, secureCookie bool, legacyProject, legacyAppID func() string) *Service {
	lim := s.limiter
	if lim == nil {
		dummy, _ := hashAccountPassword(uid() + uid())
		lim = &loginLimiter{attempts: map[string]loginAttempt{}, dummyPassword: dummy}
	}
	return &Service{
		DB:                   db,
		SecureCookie:         secureCookie,
		LegacyAPIV1Prefix:    s.LegacyAPIV1Prefix,
		OriginalSystemPrefix: s.OriginalSystemPrefix,
		CredentialKey:        s.CredentialKey,
		StrictCSRF:           s.StrictCSRF,
		LegacyProject:        legacyProject,
		LegacyAppID:          legacyAppID,
		Routes:               s.Routes,
		limiter:              lim,
	}
}

func (s *Service) handleAPI(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAPI(m, s.LegacyAPIV1Prefix, method, path, h)
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}

func (s *Service) RegisterIdentity(m *http.ServeMux)       { s.registerIdentity(m) }
func (s *Service) RegisterNativeAccounts(m *http.ServeMux) { s.registerNativeAccounts(m) }
func (s *Service) RegisterAccessPolicies(m *http.ServeMux, native bool) {
	s.registerAccessPolicies(m, native)
}
func (s *Service) RegisterAccountDirectory(m *http.ServeMux)        { s.registerAccountDirectory(m) }
func (s *Service) AppPolicy(w http.ResponseWriter, r *http.Request) { s.appPolicy(w, r) }
func (s *Service) AccountDirectory(w http.ResponseWriter, r *http.Request) {
	s.accountDirectory(w, r)
}
func (s *Service) LegacyPortalCurrentUser(w http.ResponseWriter, r *http.Request) {
	s.legacyPortalCurrentUser(w, r)
}
func (s *Service) LegacyPortalApps(w http.ResponseWriter, r *http.Request) {
	s.legacyPortalApps(w, r)
}

func (s *Service) SessionActor(r *http.Request) (Actor, error) { return s.sessionActor(r) }
func (s *Service) Actor(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	return s.actor(w, r)
}
func (s *Service) Project(w http.ResponseWriter, r *http.Request, minRole string) (Actor, bool) {
	return s.project(w, r, minRole)
}
func (s *Service) AccountAdmin(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	return s.accountAdmin(w, r)
}
func (s *Service) AccountTransaction(r *http.Request, actor Actor) (*sql.Tx, error) {
	return s.accountTransaction(r, actor)
}
func (s *Service) EnforceBusinessPolicy(w http.ResponseWriter, r *http.Request, envID, envRole, user string) bool {
	return s.enforceBusinessPolicy(w, r, envID, envRole, user)
}
func (s *Service) EffectiveMenuPermissions(r *http.Request, user string) ([]string, error) {
	return s.effectiveMenuPermissions(r, user)
}
func (s *Service) AuthorizeDeploymentAction(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
	return s.authorizeDeploymentAction(ctx, tx, actor, action, stable)
}

func ValidPassword(v string) bool                  { return validPassword(v) }
func ValidNewAccountPassword(v string) bool        { return validNewAccountPassword(v) }
func HashAccountPassword(p string) (string, error) { return hashAccountPassword(p) }
func MatchesAccountPassword(h, p string) bool      { return matchesAccountPassword(h, p) }
func LockLocalSession(r *http.Request, tx *sql.Tx, actorID string, write bool) (string, bool, error) {
	return lockLocalSession(r, tx, actorID, write)
}
func LockMembershipAdmin(r *http.Request, tx *sql.Tx, p, actorID string) (bool, error) {
	return lockMembershipAdmin(r, tx, p, actorID)
}
func AllowDeploy(ctx context.Context, tx *sql.Tx, project, application, actor string) error {
	return allowDeploy(ctx, tx, project, application, actor)
}
func CheckBusinessPolicy(w http.ResponseWriter, ctx context.Context, db BusinessPolicyDB, env, role, user string, routes []BusinessRoute, requireAllAliases bool) bool {
	return checkBusinessPolicy(w, ctx, db, env, role, user, routes, requireAllAliases)
}
func EvaluateBusinessPolicy(ctx context.Context, db BusinessPolicyDB, env, role, user string, routes []BusinessRoute, requireAllAliases bool) (bool, error) {
	return evaluateBusinessPolicy(ctx, db, env, role, user, routes, requireAllAliases)
}
func ProvisionLocalAccount(ctx context.Context, tx *sql.Tx, actor, username, name string, isAdmin bool) (AccountCredential, error) {
	return provisionLocalAccount(ctx, tx, actor, username, name, isAdmin)
}
func IssueAccountCode(ctx context.Context, tx *sql.Tx, a NativeAccount, purpose string) (AccountCredential, error) {
	return issueAccountCode(ctx, tx, a, purpose)
}
func (s *Service) EndSession(w http.ResponseWriter, r *http.Request) error {
	return s.endSession(w, r)
}
func PolicyError(message string) error { return policyError(message) }
func AccountEvent(ctx context.Context, tx *sql.Tx, actor, subject, action string) error {
	return accountEvent(ctx, tx, actor, subject, action)
}
func NewBusinessRoute(method, path string) BusinessRoute {
	return businessRoute{Method: method, Path: path}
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
func inventoryError(w http.ResponseWriter, err error) { httpx.InventoryError(w, err) }
func uid() string                                     { return store.UID() }
func tokenDigest(raw string) string                   { return store.TokenDigest(raw) }
func projectRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]json.RawMessage, error) {
	return store.ProjectRows(ctx, tx, query, args...)
}
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func authorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string) error {
	return store.AuthorizeChange(ctx, tx, project, id, requested, &httpx.ReleaseError{Status: http.StatusForbidden, Message: "当前角色无此操作权限"})
}
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func recordAccountEvent(ctx context.Context, tx *sql.Tx, actor, subject, action string) error {
	return auditpkg.RecordAccountEvent(ctx, tx, actor, subject, action)
}
