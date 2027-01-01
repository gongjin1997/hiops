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
	CredentialKey string
	DB            *sql.DB
	Routes        *httpx.RouteRegistry
	ProjectAuth   httpx.ProjectAuth

	DispatchStackTargets func(context.Context, *sql.Tx, string, string, string, []exec.Target, agentproto.OperationWork) ([]exec.Receipt, error)

	RunNodeCheck func(context.Context, observe.CheckDefinition, observe.NodeCheckOptions) (observe.CheckRun, error)

	SelectMemberSteps      func(ctx context.Context, tx *sql.Tx, env, template, version, revision string) (string, map[string]string, error)
	ReadStackSharedParams  func(ctx context.Context, tx *sql.Tx, env, stack, template, version, revision string) (map[string]string, error)
	GetTemplateStackOpsTx  func(ctx context.Context, tx *sql.Tx, env, templateID, version string) (deploy.StackOpsConfig, error)
	SaveTemplateStackOpsTx func(ctx context.Context, tx *sql.Tx, env, actor string, cfg deploy.StackOpsConfig) (deploy.StackOpsConfig, error)
	RecordCommandTx        func(ctx context.Context, tx *sql.Tx, bound *stack.OpsBinding, jobID, command, actor string) error
}
