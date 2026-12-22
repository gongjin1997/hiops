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
)

func AccessPoliciesSchema() string {
	return accessPoliciesSchema
}

type (
	NativeAccount     = nativeAccount
	AccountCredential = accountCredential
)

type loginLimiter struct {
	mu            sync.Mutex
	attempts      map[string]loginAttempt
	dummyPassword string
}

type Service struct {
	DB           *sql.DB
	SecureCookie bool

	CredentialKey string
	StrictCSRF    bool
	ExternalURL   func(context.Context) string
	LegacyProject func() string
	SiteBootstrap func(ctx context.Context, version string, isAdmin bool) any
	Routes        *httpx.RouteRegistry
	limiter       *loginLimiter
}

func NewService(db *sql.DB, secureCookie bool, legacyProject func() string) (*Service, error) {
	dummy, err := password.Hash(store.UID() + store.UID())
	if err != nil {
		return nil, err
	}
	return &Service{
		DB:           db,
		SecureCookie: secureCookie,

		LegacyProject: legacyProject,
		limiter: &loginLimiter{
			attempts:      map[string]loginAttempt{},
			dummyPassword: dummy,
		},
	}, nil
}

func (s *Service) WithScope(db *sql.DB, secureCookie bool, legacyProject func() string) *Service {
	lim := s.limiter
	if lim == nil {
		dummy, _ := password.Hash(store.UID() + store.UID())
		lim = &loginLimiter{attempts: map[string]loginAttempt{}, dummyPassword: dummy}
	}
	return &Service{
		DB:            db,
		SecureCookie:  secureCookie,
		CredentialKey: s.CredentialKey,
		StrictCSRF:    s.StrictCSRF,
		ExternalURL:   s.ExternalURL,
		LegacyProject: legacyProject,
		Routes:        s.Routes,
		limiter:       lim,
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
		DB:                   s.DB,
		ActorAuth:            s.Actor,
		AllowPasswordAttempt: s.allowPasswordAttempt,
		SealSecret:           s.sealSecret,
		OpenSecret:           s.openSecret,
		IsAdminMFARequired: func(_ context.Context, _ string) bool {
			return false
		},
	}
}

func (s *Service) tokenService() token.Service {
	return token.Service{
		DB:                   s.DB,
		Routes:               s.Routes,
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
	httpx.RegisterAPI(m, s.Routes, spec, h)
}

func (s *Service) RegisterTokens(m *http.ServeMux) {
	s.tokenService().RegisterTokens(m)
}

// PolicyError represents an invalid engineering request.
func PolicyError(message string) error { return &httpx.ReleaseError{Status: 422, Message: message} }
