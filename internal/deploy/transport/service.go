package transport

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/approval"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/iam"
	"hiops/internal/ops"
)

// Service implements Go Agent and Salt execution transports for AppModel files, scripts, and Minion installation.
type Service struct {
	DB            *sql.DB
	CredentialKey string
	ScriptRules   []deploy.IACScriptRule
	AdmitsFile    func(order deploy.ModelFileOrder) bool

	LegacyProject     func() string
	LegacyAppID       func() string
	RootLegacyProject func() string
	RootLegacyAppID   func() string

	OpsService           func() *ops.Service
	BasicAgentTx         func(r *http.Request) (*sql.Tx, ops.BasicNodeIdentity, error)
	QueueNodeProvisionTx func(ctx context.Context, tx *sql.Tx, project, actor, nodeID, action, targetVersion, explicitID string) (string, error)
	ScopeForEnvironment  func(env string) *Service

	AuthorizeDeploymentAction           func(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error)
	AuthorizeParameterDefaults          func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AuthorizeDeploymentDictionary       func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AuthorizeProtectedParameterDefaults func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)

	StackConfigClaimAllowed  func(ctx context.Context, tx *sql.Tx, order deploy.ModelFileOrder, host, target, credentialKey string) (bool, bool, error)
	ModelFileClaimAllowed    func(ctx context.Context, tx *sql.Tx, env string, order deploy.ModelFileOrder, host, target, credentialKey string, observation bool) (bool, bool, error)
	ModelInstallClaimAllowed func(ctx context.Context, tx *sql.Tx, project, app, actor, action, modelJob, modelTask, targetID string) (bool, bool, error)
}

func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
}

func hasModelFileFingerprint(fp string) bool {
	return strings.HasPrefix(fp, ops.ModelFileFingerprintPrefix) || strings.HasPrefix(fp, ops.StackConfigFileFingerprintPrefix)
}
