package stackops

import (
	"context"
	"database/sql"

	"hiops/internal/agentproto"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"
)

// Service serves stack ops configuration/execution APIs and stack status checks.
type Service struct {
	DB          *sql.DB
	OpenEnvDB   func(ctx context.Context, env string) (*sql.DB, error)
	Routes      *httpx.RouteRegistry
	ProjectAuth httpx.ProjectAuth

	DispatchStackTargets func(context.Context, *sql.Tx, string, string, string, []exec.Target, agentproto.OperationWork) ([]exec.Receipt, error)
	RunNodeServiceCheck  func(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error)

	SelectMemberSteps      func(ctx context.Context, tx *sql.Tx, template, version, revision string) (string, map[string]string, error)
	ReadStackSharedParams  func(ctx context.Context, tx *sql.Tx, stack, template, version, revision string) (map[string]string, error)
	GetTemplateStackOpsTx  func(ctx context.Context, tx *sql.Tx, templateID, version string) (deploy.StackOpsConfig, error)
	SaveTemplateStackOpsTx func(ctx context.Context, tx *sql.Tx, actor string, cfg deploy.StackOpsConfig) (deploy.StackOpsConfig, error)
	RecordCommandTx        func(ctx context.Context, tx *sql.Tx, bound *stack.OpsBinding, jobID, command, actor string) error
}
