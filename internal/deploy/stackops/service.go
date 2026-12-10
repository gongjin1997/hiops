package stackops

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	"hiops/internal/delivery/engineering"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	riskRunScript                  = approval.RiskRunScript
	stackStatusFingerprint         = ops.StackStatusFingerprint
	unsupportedCheckChannelMessage = engineering.UnsupportedCheckChannelMessage
)

type (
	Actor             = httpx.Actor
	releaseError      = httpx.ReleaseError
	basicJobInput     = ops.BasicJobInput
	basicNodeIdentity = ops.BasicNodeIdentity
	basicServer       = ops.BasicServer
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

	OpsService          func() *ops.Service
	AuthorizeIACRoute   func(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error)
	QueueIACBasicJob    func(ctx context.Context, tx *sql.Tx, plan deploy.IACAgentBatch, work agentproto.OperationWork, kind, name, message, fingerprint string, absoluteDeadline ...time.Time) (map[string]string, error)
	RunNodeServiceCheck func(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error)
	AuditPlatformEvent  func(ctx context.Context, project, actor, action, target string) error

	GetTemplateStackOpsTx    func(ctx context.Context, tx *sql.Tx, app, templateID, version string) (deploy.StackOpsConfig, error)
	SaveTemplateStackOpsTx   func(ctx context.Context, tx *sql.Tx, app, templateID, version, actor string, commands []deploy.StackOpsCommand, checks []deploy.StackOpsCheck) (deploy.StackOpsConfig, error)
	ResolveStackOpsForStack  func(ctx context.Context, tx *sql.Tx, app, stackID string) (map[string]any, deploy.StackOpsConfig, error)
	ResolveStackParamMapping func(stack map[string]any, mappings map[string]string) map[string]string
	UpdateStackCheckResultTx func(ctx context.Context, tx *sql.Tx, app, stackID, verdict string, results []observe.CheckResult) error
	ReadStackStatusTarget    func(ctx context.Context, tx *sql.Tx, app, id string) (deploy.StackStatusRequest, error)
	IsStackStatusRejection   func(err error) bool
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) legacyProject() string { return s.LegacyProject() }
func (s *Service) legacyAppID() string   { return s.LegacyAppID() }
func (s *Service) project(w http.ResponseWriter, r *http.Request, minRole string) (Actor, bool) {
	return s.ProjectAuth(w, r, minRole)
}
func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}
func (s *Service) opsService() *ops.Service { return s.OpsService() }
func (s *Service) authorizeIACRoute(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error) {
	return s.AuthorizeIACRoute(ctx, tx, actor, route)
}
func (s *Service) runNodeServiceCheck(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
	return s.RunNodeServiceCheck(ctx, project, actor, def, targetHosts, triggerType, triggerRef)
}
func (s *Service) auditPlatformEvent(ctx context.Context, project, actor, action, target string) error {
	return s.AuditPlatformEvent(ctx, project, actor, action, target)
}

// Exported entrypoints for app wiring.
func (s *Service) RegisterRoutes(m *http.ServeMux) { s.registerStackOpsRoutes(m) }
func (s *Service) StackStatusBackend() deploy.StackStatusBackend {
	return s.stackStatusBackend()
}
func (s *Service) StackCommandBackend() deploy.StackCommandBackend {
	return s.stackCommandBackend()
}
func (s *Service) RunStackOpsChecks(ctx context.Context, app, actor, stackID, hostName, address string, checks []deploy.StackOpsCheck) ([]observe.CheckResult, string, error) {
	return s.runStackOpsChecks(ctx, app, actor, stackID, hostName, address, checks)
}
func (s *Service) AllowStackStatus(ctx context.Context, tx *sql.Tx, a basicNodeIdentity, job, fp string, work *agentproto.StackStatusWork) (bool, error) {
	return s.allowStackStatus(ctx, tx, a, job, fp, work)
}
func (s *Service) QueueStackStatus(ctx context.Context, tx *sql.Tx, req deploy.StackStatusRequest) error {
	return s.queueStackStatus(ctx, tx, req)
}
func (s *Service) ReadStackStatus(ctx context.Context, tx *sql.Tx, id, app string) (string, error) {
	return s.readStackStatus(ctx, tx, id, app)
}

// Package-local shims to shared foundation packages.
func writeJSON(w http.ResponseWriter, code int, v any)     { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string)     { httpx.Fail(w, code, msg) }
func respondReleaseError(w http.ResponseWriter, err error) { httpx.RespondReleaseError(w, err) }
func uid() string                                          { return store.UID() }
func releaseHash(b []byte) string                          { return release.ReleaseHash(b) }
func checkBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	return ops.CheckBasicScriptRules(ctx, tx, script)
}
func readRiskPolicy(ctx context.Context, tx *sql.Tx, project, operation string) (bool, error) {
	return approval.ReadRiskPolicy(ctx, tx, project, operation)
}
func consumeOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) (string, error) {
	return approval.ConsumeOperationRisk(r, tx, actor, project, operation, resource)
}
