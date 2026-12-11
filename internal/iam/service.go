package iam

import (
	"context"
	"database/sql"
	"net/http"
	"sync"

	"hiops/internal/httpx"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/password"
	"hiops/internal/iam/sso"
	"hiops/internal/iam/token"
	"hiops/internal/iam/totp"
	"hiops/internal/store"
)

var UsernamePattern = usernamePattern

const (
	ActiveLocalAccount         = activeLocalAccount
	AppAccessSchema            = appAccessSchema
	LegacyPortalIdentitySchema = legacyPortalIdentitySchema
	NativeAccountsSchema       = nativeAccountsSchema
	SSOSchema                  = ssoSchema
	IdentityDirectorySchema    = identityDirectorySchema
	AccountDirectorySchema     = accountDirectorySchema
	StackConfigSourceRead      = stackConfigSourceRead
)

func AccessPoliciesSchema() string {
	return accessPoliciesSchema
}

type (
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
	ExternalURL          func(context.Context) string
	LegacyProject        func() string
	LegacyAppID          func() string
	ActiveEnvironment    func(*http.Request, string) (string, error)
	Routes               *httpx.RouteRegistry
	limiter              *loginLimiter
}

func NewService(db *sql.DB, secureCookie bool, legacyAPIV1Prefix, originalSystemPrefix string, legacyProject, legacyAppID func() string) (*Service, error) {
	dummy, err := password.Hash(store.UID() + store.UID())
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
		dummy, _ := password.Hash(store.UID() + store.UID())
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
		ActiveEnvironment:    s.ActiveEnvironment,
		Routes:               s.Routes,
		limiter:              lim,
	}
}

func (s *Service) navService() menu.NavService {
	return menu.NavService{
		DB:                   s.DB,
		SessionCookieName:    httpx.SessionCookieName,
		ActorAuth:            s.Actor,
		EffectivePermissions: s.EffectivePermissions,
		LegacyProject:        s.LegacyProject,
	}
}

func (s *Service) totpService() totp.Service {
	return totp.Service{
		DB:         s.DB,
		ActorAuth:  s.Actor,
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
		ActorAuth:            s.Actor,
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
		ActorAuth:                     s.Actor,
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

func (s *Service) RegisterTokens(m *http.ServeMux) {
	s.tokenService().RegisterTokens(m)
}

func NewBusinessRoute(method, path string) BusinessRoute {
	return businessRoute{Method: method, Path: path}
}

func authorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string) error {
	return store.AuthorizeChange(ctx, tx, project, id, requested, &httpx.ReleaseError{Status: http.StatusForbidden, Message: "当前角色无此操作权限"})
}
