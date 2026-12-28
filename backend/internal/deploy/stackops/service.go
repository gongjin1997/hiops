package stackops

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/agentproto"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
)

// Service serves stack ops configuration/execution APIs and stack status checks.
type Service struct {
	DB        *sql.DB
	OpenEnvDB func(ctx context.Context, env string) (*sql.DB, error)
	Routes    *httpx.RouteRegistry

	ProjectAuth func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)

	// DispatchTargets queues one job for the nodes of a stack.
	DispatchTargets     func(ctx context.Context, tx *sql.Tx, env, job, kind string, in ops.BasicJobInput, work agentproto.OperationWork) ([]exec.Receipt, error)
	RunNodeServiceCheck func(ctx context.Context, env, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error)

	SelectMemberSteps      func(ctx context.Context, tx *sql.Tx, template, version, revision string) (string, map[string][2]string, error)
	ReadStackSharedParams  func(ctx context.Context, tx *sql.Tx, stack, template, version, revision string) (map[string]string, error)
	SharedParamKeys        func(ctx context.Context, tx *sql.Tx, template, version string) ([]string, error)
	GetTemplateStackOpsTx  func(ctx context.Context, tx *sql.Tx, templateID, version string) (deploy.StackOpsConfig, error)
	SaveTemplateStackOpsTx func(ctx context.Context, tx *sql.Tx, actor string, cfg deploy.StackOpsConfig, params []string) (deploy.StackOpsConfig, error)
	RecordExternalChange   func(ctx context.Context, envID, targetKey, sourceKind, runID, summary, actor string) error
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, spec, h)
}
