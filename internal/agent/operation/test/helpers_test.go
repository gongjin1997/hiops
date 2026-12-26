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
)

type (
	Options                   = transport.Options
	agent                     = operation.Runner
	registeredOperation       = operation.RegisteredOperation
	persistedScriptSigningKey = operation.PersistedScriptSigningKey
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

func runNodeProcessCheck(ctx context.Context, procRoot string, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	operation.RunNodeProcessCheck(ctx, procRoot, spec, res)
}
