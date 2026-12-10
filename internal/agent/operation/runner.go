package operation

import (
	"context"
	"io"
	"net/http"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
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
	Options                   = transport.Options
	responseError             = transport.ResponseError
	Runner                    = agent
	RegisteredOperation       = registeredOperation
	IACRegisteredOperation    = iacRegisteredOperation
	PersistedScriptSigningKey = persistedScriptSigningKey
	StackStatusPolicy         = stackStatusPolicy
	PendingModelFile          = pendingModelFile
)

type agent struct {
	*transport.Client
}

func NewRunner(client *transport.Client) *Runner {
	return &agent{Client: client}
}

func NewRunnerForTest(opts Options, base string, httpClient *http.Client) *Runner {
	return &agent{Client: &transport.Client{Base: base, Opts: opts, HTTP: httpClient}}
}

func (a *agent) ServeBasicOperation(ctx context.Context) error {
	return a.serveBasicOperation(ctx)
}
func (a *agent) ApplyBasicOperation(ctx context.Context, w *agentproto.OperationWork) (agentproto.OperationResult, bool) {
	return a.applyBasicOperation(ctx, w)
}
func (a *agent) SyncScriptRegistry(ctx context.Context) error {
	return a.syncScriptRegistry(ctx)
}
func (a *agent) HasSignedScriptCache() bool {
	return a.hasSignedScriptCache()
}
func (a *agent) ReplayIACScriptReceipt(ctx context.Context) error {
	return a.replayIACScriptReceipt(ctx)
}
func (a *agent) HasPendingModelFile() bool {
	return a.hasPendingModelFile()
}
func (a *agent) RunRegisteredOperation(ctx context.Context, w *agentproto.OperationWork) (string, error) {
	return a.runRegisteredOperation(ctx, w)
}
func (a *agent) RunIACScriptOperation(ctx context.Context, w *agentproto.OperationWork) agentproto.OperationResult {
	return a.runIACScriptOperation(ctx, w)
}
func (a *agent) SaveIACScriptReceipt(w *agentproto.OperationWork, result agentproto.OperationResult) error {
	return a.saveIACScriptReceipt(w, result)
}
func (a *agent) IACScriptReceiptAvailable() bool {
	return a.iacScriptReceiptAvailable()
}
func (a *agent) LoadPendingModelFile(dir string) (*PendingModelFile, error) {
	return a.loadPendingModelFile(dir)
}
func (a *agent) RunServiceCheck(ctx context.Context, w *agentproto.OperationWork) agentproto.OperationResult {
	return a.runServiceCheck(ctx, w)
}

func SavePendingModelFile(dir string, record *PendingModelFile) error {
	return savePendingModelFile(dir, record)
}
func ModelFileSuccess(w *agentproto.OperationWork) agentproto.OperationResult {
	return modelFileSuccess(w)
}
func DecodeBasicOperationClaim(reader io.Reader) (*agentproto.OperationWork, error) {
	return decodeBasicOperationClaim(reader)
}
func RunNodeProcessCheck(ctx context.Context, procRoot string, spec *agentproto.ServiceCheckWork, res *agentproto.ServiceCheckResult) {
	runNodeProcessCheck(ctx, procRoot, spec, res)
}
func LocalStackStatus(ctx context.Context, policy StackStatusPolicy) string {
	return localStackStatus(ctx, policy)
}

// Shims to agent/transport.
var applicationPattern = transport.ApplicationPattern

func safeComponent(v string, limit int) bool            { return transport.SafeComponent(v, limit) }
func lowercaseDigest(v string) bool                     { return transport.LowercaseDigest(v) }
func readManagedFile(p string, m int64) ([]byte, error) { return transport.ReadManagedFile(p, m) }
func syncDirectory(p string) error                      { return transport.SyncDirectory(p) }
func writeActivationJSON(p string, d any) error         { return transport.WriteJSON(p, d) }
