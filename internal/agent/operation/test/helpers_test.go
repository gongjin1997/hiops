package operation_test

import (
	"context"
	"net/http"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	scriptSigningKeyFilename     = operation.ScriptSigningKeyFilename
	signedScriptRegistryFilename = operation.SignedScriptRegistryFilename
	modelFileDirectory           = operation.ModelFileDirectory
)

type (
	Options                   = transport.Options
	agent                     = operation.Runner
	registeredOperation       = operation.RegisteredOperation
	persistedScriptSigningKey = operation.PersistedScriptSigningKey
	stackStatusPolicy         = operation.StackStatusPolicy
)

func newAgent(opts Options) (*agent, error) {
	c, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	return operation.NewRunner(c), nil
}

func newTestAgent(opts Options, base string, httpClient *http.Client) *agent {
	return operation.NewRunnerForTest(opts, base, httpClient)
}

func savePendingModelFile(dir string, record *operation.PendingModelFile) error {
	return operation.SavePendingModelFile(dir, record)
}
func modelFileSuccess(w *agentproto.OperationWork) agentproto.OperationResult {
	return operation.ModelFileSuccess(w)
}
func runNodeProcessCheck(ctx context.Context, procRoot string, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	operation.RunNodeProcessCheck(ctx, procRoot, spec, res)
}
func localStackStatus(ctx context.Context, policy stackStatusPolicy) string {
	return operation.LocalStackStatus(ctx, policy)
}
