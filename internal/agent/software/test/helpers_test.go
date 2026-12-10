package software_test

import (
	"context"
	"io"
	"net/http"

	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	softwareElasticTar = software.SoftwareElasticTar
	softwareExecutable = software.SoftwareExecutable
)

var (
	errSoftwarePolicy = software.ErrSoftwarePolicy
	errSoftwareTree   = software.ErrSoftwareTree
)

type (
	Options               = transport.Options
	work                  = transport.Work
	reportReply           = transport.ReportReply
	agent                 = software.Manager
	manifest              = software.Manifest
	serviceKey            = software.ServiceKey
	servicePolicy         = software.ServicePolicy
	softwarePackagePolicy = software.SoftwarePackagePolicy
	elasticPackage        = software.ElasticPackage
	activationResult      = software.ActivationResult
	activationReceipt     = software.ActivationReceipt
)

func newAgent(opts Options) (*agent, error) {
	c, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	return software.NewManager(c, opts.ServicesFile)
}

func newSystemd(scope string, run func(context.Context, ...string) ([]byte, error)) software.SystemdController {
	return software.NewSystemdController(scope, run)
}

func validateWork(w *work) error { return software.ValidateWork(w) }
func savePayload(path string, reader io.Reader, size int64, expect string) error {
	return software.SavePayload(path, reader, size, expect)
}
func currentInstallKey(env string) (string, error) { return software.CurrentInstallKey(env) }
func switchCurrent(ctx context.Context, env, key string) error {
	return software.SwitchCurrent(ctx, env, key)
}
func readServicePolicies(file string) (map[serviceKey]servicePolicy, error) {
	return software.ReadServicePolicies(file)
}
func validateServicePolicy(p *servicePolicy) error { return software.ValidateServicePolicy(p) }
func localHealthClient() *http.Client              { return software.LocalHealthClient() }
func managedFileStatus(root string, key serviceKey) agentproto.ManagedFiles {
	return software.ManagedFileStatus(root, key)
}
func stageSoftwarePackage(ctx context.Context, dir string, policy *softwarePackagePolicy) error {
	return software.StageSoftwarePackage(ctx, dir, policy)
}
func verifySoftwarePackage(dir string, policy *softwarePackagePolicy) error {
	return software.VerifySoftwarePackage(dir, policy)
}
func stageElasticConfiguration(ctx context.Context, dir, raw string) error {
	return software.StageElasticConfiguration(ctx, dir, raw)
}
func softwareExecutablePaths(format string) []string { return software.SoftwareExecutablePaths(format) }
func systemdLaunchEnvironment(getenv func(string) string) (string, []string, error) {
	return software.SystemdLaunchEnvironment(getenv)
}
