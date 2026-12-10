package iam

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/ldap"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/password"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/sso"
	"hiops/internal/iam/token"
	"hiops/internal/iam/totp"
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

	// Re-exports from internal/iam/menu
	MenuSchema = menu.MenuSchema
	MenuPrefix = menu.MenuPrefix

	// Re-exports from internal/iam/token
	PATTokenPrefix            = token.PATTokenPrefix
	ServiceAccountTokenPrefix = token.ServiceAccountTokenPrefix
	TokensSchema              = token.TokensSchema

	// Re-exports from internal/iam/perm
	PermSystemEnvironmentRead  = perm.PermSystemEnvironmentRead
	PermSystemEnvironmentWrite = perm.PermSystemEnvironmentWrite
	PermSystemUserRead         = perm.PermSystemUserRead
	PermSystemUserWrite        = perm.PermSystemUserWrite
	PermSystemRoleRead         = perm.PermSystemRoleRead
	PermSystemRoleWrite        = perm.PermSystemRoleWrite
	PermSystemServiceAcctWrite = perm.PermSystemServiceAcctWrite
	PermSystemMenuWrite        = perm.PermSystemMenuWrite
	PermSystemIntegrationRead  = perm.PermSystemIntegrationRead
	PermSystemIntegrationWrite = perm.PermSystemIntegrationWrite
	PermSystemOpLogRead        = perm.PermSystemOpLogRead
	PermSystemUpgradeExecute   = perm.PermSystemUpgradeExecute
	PermEnvSettingsRead        = perm.PermEnvSettingsRead
	PermEnvSettingsWrite       = perm.PermEnvSettingsWrite
	PermEnvMemberRead          = perm.PermEnvMemberRead
	PermEnvMemberWrite         = perm.PermEnvMemberWrite
	PermEnvPolicyWrite         = perm.PermEnvPolicyWrite
	PermApprovalRequestCreate  = perm.PermApprovalRequestCreate
	PermApprovalRequestDecide  = perm.PermApprovalRequestDecide
	PermDeliveryProjectRead    = perm.PermDeliveryProjectRead
	PermDeliveryProjectWrite   = perm.PermDeliveryProjectWrite
	PermDeliveryProjectExecute = perm.PermDeliveryProjectExecute
	PermDeliveryParamRead      = perm.PermDeliveryParamRead
	PermDeliveryParamWrite     = perm.PermDeliveryParamWrite
	PermDeliveryParamReveal    = perm.PermDeliveryParamReveal
	PermDeliveryCatalogWrite   = perm.PermDeliveryCatalogWrite
	PermDeliveryRuleWrite      = perm.PermDeliveryRuleWrite
	PermReleaseRead            = perm.PermReleaseRead
	PermReleaseExecute         = perm.PermReleaseExecute
	PermReleaseRollback        = perm.PermReleaseRollback
	PermReleaseChangeCreate    = perm.PermReleaseChangeCreate
	PermReleaseChangeExec      = perm.PermReleaseChangeExec
	PermReleaseChangeAccept    = perm.PermReleaseChangeAccept
	PermFlowWorkflowRead       = perm.PermFlowWorkflowRead
	PermFlowWorkflowWrite      = perm.PermFlowWorkflowWrite
	PermFlowWorkflowExecute    = perm.PermFlowWorkflowExecute
	PermFlowScheduleWrite      = perm.PermFlowScheduleWrite
	PermDeployTemplateRead     = perm.PermDeployTemplateRead
	PermDeployTemplateWrite    = perm.PermDeployTemplateWrite
	PermDeployComponentWrt     = perm.PermDeployComponentWrt
	PermDeployStackRead        = perm.PermDeployStackRead
	PermDeployStackExecute     = perm.PermDeployStackExecute
	PermDeployStackOpsExec     = perm.PermDeployStackOpsExec
	PermCMDBAssetRead          = perm.PermCMDBAssetRead
	PermCMDBAssetWrite         = perm.PermCMDBAssetWrite
	PermCMDBModelWrite         = perm.PermCMDBModelWrite
	PermCMDBRequestCreate      = perm.PermCMDBRequestCreate
	PermCMDBRegionWrite        = perm.PermCMDBRegionWrite
	PermConfigItemRead         = perm.PermConfigItemRead
	PermConfigItemWrite        = perm.PermConfigItemWrite
	PermConfigItemReveal       = perm.PermConfigItemReveal
	PermConfigFileRead         = perm.PermConfigFileRead
	PermConfigFileWrite        = perm.PermConfigFileWrite
	PermConfigMasterdataWrite  = perm.PermConfigMasterdataWrite
	PermConfigDictionaryWrite  = perm.PermConfigDictionaryWrite
	PermOpsDispatchExecute     = perm.PermOpsDispatchExecute
	PermOpsCollectExecute      = perm.PermOpsCollectExecute
	PermOpsCommandExecute      = perm.PermOpsCommandExecute
	PermOpsRecordRead          = perm.PermOpsRecordRead
	PermOpsScriptWrite         = perm.PermOpsScriptWrite
	PermOpsScriptApprove       = perm.PermOpsScriptApprove
	PermOpsSoftwareWrite       = perm.PermOpsSoftwareWrite
	PermOpsAccountWrite        = perm.PermOpsAccountWrite
	PermNodeAgentRead          = perm.PermNodeAgentRead
	PermNodeAgentWrite         = perm.PermNodeAgentWrite
	PermNodeSaltWrite          = perm.PermNodeSaltWrite
	PermNodeInspectExecute     = perm.PermNodeInspectExecute
	PermNodeServiceControl     = perm.PermNodeServiceControl
	PermNodeSoftwareInstall    = perm.PermNodeSoftwareInstall
	PermGatewayRuleRead        = perm.PermGatewayRuleRead
	PermGatewayRuleWrite       = perm.PermGatewayRuleWrite
	PermGatewayUpstreamWrite   = perm.PermGatewayUpstreamWrite
	PermGatewayCallRead        = perm.PermGatewayCallRead
	PermObserveCheckWrite      = perm.PermObserveCheckWrite
	PermObserveAlertHandle     = perm.PermObserveAlertHandle
	PermObserveMetricRead      = perm.PermObserveMetricRead
	PermAuditLogRead           = perm.PermAuditLogRead
	RolePlatformAdmin          = perm.RolePlatformAdmin
	RolePlatformAuditor        = perm.RolePlatformAuditor
	RoleEnvAdmin               = perm.RoleEnvAdmin
	RoleEnvOperator            = perm.RoleEnvOperator
	RoleEnvViewer              = perm.RoleEnvViewer
	RoleEnvAuditor             = perm.RoleEnvAuditor
	ScopePlatform              = perm.ScopePlatform
	ScopeEnvironment           = perm.ScopeEnvironment
	ScopeApplication           = perm.ScopeApplication
	ScopeResource              = perm.ScopeResource
	SubjectUser                = perm.SubjectUser
	SubjectGroup               = perm.SubjectGroup
	SubjectServiceAccount      = perm.SubjectServiceAccount
)

func AccessPoliciesSchema() string {
	return accessPoliciesSchema
}

type (
	Actor                     = httpx.Actor
	releaseError              = httpx.ReleaseError
	BusinessRoute             = businessRoute
	BusinessPolicyDB          = businessPolicyQuery
	NativeAccount             = nativeAccount
	AccountCredential         = accountCredential
	AccountUpdate             = accountUpdate
	PermissionDefinition      = perm.PermissionDefinition
	BuiltinRoleDefinition     = perm.BuiltinRoleDefinition
	LDAPConfig                = ldap.LDAPConfig
	Menu                      = menu.Menu
	NavigationItemDef         = menu.NavigationItemDef
	NavigationNode            = menu.NavigationNode
	SystemMenuSettingView     = menu.SystemMenuSettingView
	MenuOverride              = menu.MenuOverride
	SSOProviderView           = sso.SSOProviderView
	ServiceAccountView        = token.ServiceAccountView
	TokenView                 = token.TokenView
	TokenCreateResponse       = token.TokenCreateResponse
	MigratedConfigClientToken = token.MigratedConfigClientToken
	bearerTokenIdentity       = token.BearerTokenIdentity
)

func AllPermissions() []PermissionDefinition { return perm.AllPermissions() }
func ValidPermission(code string) bool       { return perm.ValidPermission(code) }
func LookupPermission(code string) (PermissionDefinition, bool) {
	return perm.LookupPermission(code)
}
func BuiltinRoles() []BuiltinRoleDefinition { return perm.BuiltinRoles() }
func BuiltinRoleByCode(code string) (BuiltinRoleDefinition, bool) {
	return perm.BuiltinRoleByCode(code)
}
func RoleCodeHasPermission(roleCode, p string) bool { return perm.RoleCodeHasPermission(roleCode, p) }
func LegacyMemberRoleToBuiltin(legacyRole string) string {
	return perm.LegacyMemberRoleToBuiltin(legacyRole)
}

func RegisterMenus(mux *http.ServeMux, db *sql.DB, authorize httpx.PortalAuthorize) {
	menu.RegisterMenus(mux, db, authorize)
}
func CanonicalNavigationDefs() []NavigationItemDef { return menu.CanonicalNavigationDefs() }
func ComputeNavigation(platformPerms, envPerms []string, envID string, overrides map[string]MenuOverride) []NavigationNode {
	return menu.ComputeNavigation(platformPerms, envPerms, envID, overrides)
}

func GenerateTOTPSecret() (string, error) { return totp.GenerateTOTPSecret() }
func ComputeTOTPAt(secretBase32 string, t time.Time) (string, error) {
	return totp.ComputeTOTPAt(secretBase32, t)
}
func VerifyTOTPAt(secretBase32, code string, now time.Time) bool {
	return totp.VerifyTOTPAt(secretBase32, code, now)
}
func BuildOTPAuthURI(username, secretBase32 string) string {
	return totp.BuildOTPAuthURI(username, secretBase32)
}

func EscapeLDAPFilter(s string) string           { return ldap.EscapeLDAPFilter(s) }
func EscapeLDAPDN(s string) string               { return ldap.EscapeLDAPDN(s) }
func ValidateLDAPUserFilter(filter string) error { return ldap.ValidateLDAPUserFilter(filter) }
func EncodeLDAPFilterBER(tpl, user string) ([]byte, error) {
	return ldap.EncodeLDAPFilterBER(tpl, user)
}
func AuthenticateLDAP(ctx context.Context, cfg LDAPConfig, username, pass string) (ldap.Identity, error) {
	return ldap.AuthenticateLDAP(ctx, cfg, username, pass)
}

func IsIAMBearerToken(authHeader string) (string, bool) { return token.IsIAMBearerToken(authHeader) }
func MigrateConfigClientKeysToServiceAccountsTx(ctx context.Context, tx *sql.Tx, project, actor string) ([]MigratedConfigClientToken, error) {
	return token.MigrateConfigClientKeysToServiceAccountsTx(ctx, tx, project, actor)
}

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
	ExternalURL          func(context.Context) string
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
		ExternalURL:          s.ExternalURL,
		LegacyProject:        legacyProject,
		LegacyAppID:          legacyAppID,
		Routes:               s.Routes,
		limiter:              lim,
	}
}

func (s *Service) navService() menu.NavService {
	return menu.NavService{
		DB:                   s.DB,
		SessionCookieName:    sessionCookieName,
		ActorAuth:            s.actor,
		EffectivePermissions: s.EffectivePermissions,
		LegacyProject:        s.LegacyProject,
	}
}

func (s *Service) totpService() totp.Service {
	return totp.Service{
		DB:         s.DB,
		ActorAuth:  s.actor,
		SealSecret: s.sealSecret,
		OpenSecret: s.openSecret,
		IsAdminMFARequired: func(ctx context.Context, userID string) bool {
			cfg := s.loadAuthSettings(ctx, s.DB)
			if !cfg.EnforceAdminMFA {
				return false
			}
			isPA, err := s.isPlatformAdminUser(ctx, userID)
			return err == nil && isPA
		},
	}
}

func (s *Service) tokenService() token.Service {
	return token.Service{
		DB:                   s.DB,
		Routes:               s.Routes,
		LegacyAPIV1Prefix:    s.LegacyAPIV1Prefix,
		ActiveLocalAccount:   activeLocalAccount,
		LegacyProject:        s.LegacyProject,
		ActorAuth:            s.actor,
		EffectivePermissions: s.EffectivePermissions,
	}
}

func (s *Service) ssoService() sso.Service {
	return sso.Service{
		DB:                            s.DB,
		Routes:                        s.Routes,
		LegacyAPIV1Prefix:             s.LegacyAPIV1Prefix,
		SecureCookie:                  s.SecureCookie,
		ExternalURL:                   s.ExternalURL,
		LegacyProject:                 s.LegacyProject,
		ActorAuth:                     s.actor,
		AllowPasswordAttempt:          s.allowPasswordAttempt,
		SealSecret:                    s.sealSecret,
		OpenSecret:                    s.openSecret,
		IssueSession:                  s.issueSession,
		SyncLegacyMembershipBindingTx: SyncLegacyMembershipBindingTx,
	}
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}

func (s *Service) RegisterIdentity(m *http.ServeMux)       { s.registerIdentity(m) }
func (s *Service) RegisterNativeAccounts(m *http.ServeMux) { s.registerNativeAccounts(m) }
func (s *Service) RegisterAccessPolicies(m *http.ServeMux, native bool) {
	s.registerAccessPolicies(m, native)
}
func (s *Service) RegisterAccountDirectory(m *http.ServeMux) { s.registerAccountDirectory(m) }
func (s *Service) RegisterTokens(m *http.ServeMux)           { s.tokenService().RegisterTokens(m) }
func (s *Service) registerSSORoutes(m *http.ServeMux)        { s.ssoService().RegisterRoutes(m) }
func (s *Service) handleMeNavigation(w http.ResponseWriter, r *http.Request) {
	s.navService().HandleMeNavigation(w, r)
}
func (s *Service) handleListSystemMenus(w http.ResponseWriter, r *http.Request) {
	s.navService().HandleListSystemMenus(w, r)
}
func (s *Service) handleUpdateSystemMenus(w http.ResponseWriter, r *http.Request) {
	s.navService().HandleUpdateSystemMenus(w, r)
}
func (s *Service) verifyUserMFA(ctx context.Context, userID, totpCode, recoveryCode string) (bool, bool, error) {
	return s.totpService().VerifyUserMFA(ctx, userID, totpCode, recoveryCode)
}
func (s *Service) handleGetMyMFA(w http.ResponseWriter, r *http.Request) {
	s.totpService().HandleGetMyMFA(w, r)
}
func (s *Service) handleSetupMyMFA(w http.ResponseWriter, r *http.Request) {
	s.totpService().HandleSetupMyMFA(w, r)
}
func (s *Service) handleEnableMyMFA(w http.ResponseWriter, r *http.Request) {
	s.totpService().HandleEnableMyMFA(w, r)
}
func (s *Service) handleDisableMyMFA(w http.ResponseWriter, r *http.Request) {
	s.totpService().HandleDisableMyMFA(w, r)
}
func (s *Service) handleAdminResetMFA(w http.ResponseWriter, r *http.Request) {
	s.totpService().HandleAdminResetMFA(w, r)
}
func (s *Service) authenticateBearerToken(r *http.Request) (*bearerTokenIdentity, error) {
	return s.tokenService().AuthenticateBearerToken(r)
}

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

func validNewAccountPassword(v string) bool        { return password.ValidPolicy(v) }
func hashAccountPassword(p string) (string, error) { return password.Hash(p) }
func needsPasswordRehash(h string) bool            { return password.NeedsRehash(h) }
func matchesAccountPassword(h, p string) bool      { return password.Matches(h, p) }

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
