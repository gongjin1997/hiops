package provision

import (
	"context"
	"os"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	BootNonce     = transport.ProvisionBootNonce
	ExecFD        = transport.ProvisionExecFD
	BootDirectory = transport.ProvisionBootDirectory
)

type (
	Options       = transport.Options
	agent         = transport.Client
	responseError = transport.ResponseError
	Supervisor    = agentSupervisor
)

func NewSupervisor(opts SupervisorOptions) *Supervisor {
	return &agentSupervisor{opts: opts}
}

func (s *Supervisor) ActivePath() string { return s.active() }
func (s *Supervisor) BinaryName() string { return s.binaryName() }
func (s *Supervisor) Stage(spec agentproto.ProvisionCandidate) (string, error) {
	return s.stage(spec)
}
func (s *Supervisor) Launch(ctx context.Context) (string, string, error) {
	return s.launch(ctx)
}
func (s *Supervisor) Stop()                 { s.stop() }
func (s *Supervisor) Done() <-chan struct{} { return s.done }

func ReportBoot(ctx context.Context, client *transport.Client) error {
	return reportProvisionBoot(ctx, client)
}

// Shims to agent/transport.
const (
	provisionBootNonce     = transport.ProvisionBootNonce
	provisionExecFD        = transport.ProvisionExecFD
	provisionBootDirectory = transport.ProvisionBootDirectory
	maxProvisionBinarySize = transport.MaxProvisionBinarySize
)

func newAgent(opts Options) (*agent, error)      { return transport.NewClient(opts) }
func safeComponent(v string, limit int) bool     { return transport.SafeComponent(v, limit) }
func lockRoot(root string) (*os.File, error)     { return transport.LockRoot(root) }
func syncDirectory(p string) error               { return transport.SyncDirectory(p) }
func writeActivationJSON(p string, d any) error  { return transport.WriteJSON(p, d) }
func provisionDigest(f *os.File) (string, error) { return transport.ProvisionDigest(f) }
