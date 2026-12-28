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
)

// Service serves stack ops configuration/execution APIs and stack status checks.
type Service struct {
	DB     *sql.DB
	RootDB *sql.DB
	Routes *httpx.RouteRegistry

	EnvironmentID   string
	ProjectAuth     func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvironment func(ctx context.Context, project string) (*Service, error)

	DispatchStackTargets func(context.Context, *sql.Tx, string, string, string, []exec.Target, agentproto.OperationWork) ([]exec.Receipt, error)
	RunNodeServiceCheck  func(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error)
	AuditPlatformEvent   func(ctx context.Context, project, actor, action, target string) error

	SelectMemberSteps      func(ctx context.Context, tx *sql.Tx, template, version, revision string) (string, map[string]string, error)
	ReadStackSharedParams  func(ctx context.Context, tx *sql.Tx, stack, template, version, revision string) (map[string]string, error)
	SharedParamKeys        func(ctx context.Context, tx *sql.Tx, template, version string) ([]string, error)
	GetTemplateStackOpsTx  func(ctx context.Context, tx *sql.Tx, env, templateID, version string) (deploy.StackOpsConfig, error)
	SaveTemplateStackOpsTx func(ctx context.Context, tx *sql.Tx, env, actor string, cfg deploy.StackOpsConfig, params []string) (deploy.StackOpsConfig, error)
	RecordExternalChange   func(ctx context.Context, envID, targetKey, sourceKind, runID, summary, actor string) error
}

func (s *Service) open(ctx context.Context, env string) (*Service, error) {
	scoped, err := s.OpenEnvironment(ctx, env)
	if err != nil {
		return nil, err
	}
	if env == "" || scoped == nil || scoped.EnvironmentID != env || scoped.DB == nil {
		return nil, sql.ErrNoRows
	}
	return scoped, nil
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, spec, h)
}
