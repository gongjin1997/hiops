package environment

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam"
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
)

type (
	EnvironmentView       = environmentView
	SystemEnvironmentView = systemEnvironmentView
	EnvironmentMember     = environmentMember
	DeliveryFileEntry     = deliveryFileEntry
	RegistrySettingsView  = registrySettingsView
	RegistryConfig        = EnvRegistryConfiguration
	RegistrySecret        = EnvRegistryCredentialsInput
)

type Service struct {
	DB                  *sql.DB
	RootDB              *sql.DB
	IAM                 *iam.Service
	Routes              *httpx.RouteRegistry
	LegacyAPIV1Prefix   string
	EnvironmentDSN      string
	Delivery            wire.Options
	Maintenance         MaintenanceOptions
	ConfigWorkKeyLen    int
	IsRoot              bool
	LegacyProject       func() string
	LegacyAppID         func() string
	RootLegacyProject   func() string
	RootDeliveryOptions func() wire.Options
	OpenScopedDelivery  func(ctx context.Context, env string) (db *sql.DB, appID string, opts wire.Options, err error)
	WithEnvTables       func(ctx context.Context, tx *sql.Tx, project string, createIfMissing bool, fn func() error) error
	// OnCreated hooks run inside the createSystemEnvironment transaction right before commit (K01).
	OnCreated []func(ctx context.Context, tx *sql.Tx, envID string) error
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) controlQuerier(tx *sql.Tx) IntegrationQuerier {
	ctrl := s.controlDB()
	if tx != nil && (ctrl == nil || s.DB == ctrl) {
		return tx
	}
	return ctrl
}

func (s *Service) withEnvTables(ctx context.Context, tx *sql.Tx, project string, createIfMissing bool, fn func() error) error {
	if s.WithEnvTables != nil {
		return s.WithEnvTables(ctx, tx, project, createIfMissing, fn)
	}
	return store.WithEnvironmentTablesIfScoped(ctx, tx, project, fn)
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}
