package stackops

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
)

// EnvScope captures a scoped environment service instance used by stack ops HTTP endpoints.
type EnvScope struct {
	DB      *sql.DB
	AppID   string
	Service *Service
}

// Service serves stack ops configuration/execution APIs and legacy native stack status checks.
type Service struct {
	DB                *sql.DB
	RootDB            *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	StackStatusRules  []StackStatusRegistration

	LegacyProject func() string
	LegacyAppID   func() string
	ProjectAuth   func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvScope  func(ctx context.Context, project string) (EnvScope, func(), error)
	ScopeForEnv   func(env string) *Service

	OpsService           func() *ops.Service
	DispatchStackTargets func(context.Context, *sql.Tx, string, string, string, string, string, ops.BasicJobInput, agentproto.OperationWork, bool) ([]exec.Receipt, error)
	AuthorizeIACRoute    func(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error)
	QueueIACBasicJob     func(ctx context.Context, tx *sql.Tx, plan deploy.IACAgentBatch, work agentproto.OperationWork, kind, name, message, fingerprint string, absoluteDeadline ...time.Time) (map[string]string, error)
	RunNodeServiceCheck  func(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error)
	AuditPlatformEvent   func(ctx context.Context, project, actor, action, target string) error

	SelectMemberSteps        func(context.Context, *sql.Tx, string, string, string, string, string) (string, map[string][2]string, error)
	ReadStackSharedParams    func(context.Context, *sql.Tx, string, string, string, string, string, string) (map[string]string, error)
	GetTemplateStackOpsTx    func(ctx context.Context, tx *sql.Tx, app, templateID, version string) (deploy.StackOpsConfig, error)
	SaveTemplateStackOpsTx   func(ctx context.Context, tx *sql.Tx, app, templateID, version, actor string, commands []deploy.StackOpsCommand, checks []deploy.StackOpsCheck) (deploy.StackOpsConfig, error)
	ResolveStackOpsForStack  func(ctx context.Context, tx *sql.Tx, app, stackID string) (map[string]any, deploy.StackOpsConfig, error)
	ResolveStackParamMapping func(stack map[string]any, mappings map[string]string) map[string]string
	UpdateStackCheckResultTx func(ctx context.Context, tx *sql.Tx, app, stackID, verdict string, results []observe.CheckResult) error
	ReadStackStatusTarget    func(ctx context.Context, tx *sql.Tx, app, id string) (deploy.StackStatusRequest, error)
	IsStackStatusRejection   func(err error) bool
	RecordExternalChange     func(ctx context.Context, envID, targetKey, sourceKind, runID, summary, actor string) error
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}
