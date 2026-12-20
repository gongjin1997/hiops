package operation

import (
	"net/http"
	"sync/atomic"

	"hiops/internal/agent/transport"
)

const (
	ScriptSigningKeyFilename     = scriptSigningKeyFilename
	SignedScriptRegistryFilename = signedScriptRegistryFilename
	IACScriptReceiptDir          = iacScriptReceiptDir
	IACScriptReceiptName         = iacScriptReceiptName
	ModelFileDirectory           = modelFileDirectory
)

var ErrIACScriptReceiptBinding = errIACScriptReceiptBinding

type (
	Runner                    = agent
	RegisteredOperation       = registeredOperation
	IACRegisteredOperation    = iacRegisteredOperation
	PersistedScriptSigningKey = persistedScriptSigningKey
	StackStatusPolicy         = stackStatusPolicy
	PendingModelFile          = pendingModelFile
)

type agent struct {
	*transport.Client
	// registryTag is the ETag of the script registry this node verified,
	// cached and acknowledged (N-04); empty until the first full sync.
	registryTag atomic.Value
}

func NewRunner(client *transport.Client) *Runner {
	return &agent{Client: client}
}

func NewRunnerForTest(opts transport.Options, base string, httpClient *http.Client) *Runner {
	return &agent{Client: &transport.Client{Base: base, Opts: opts, HTTP: httpClient}}
}
