package agent_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"testing"

	"hiops/internal/agent"
	"hiops/internal/agent/enroll"
	"hiops/internal/agent/operation"
	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	iacScriptReceiptDir  = operation.IACScriptReceiptDir
	iacScriptReceiptName = operation.IACScriptReceiptName
	softwareElasticTar   = software.SoftwareElasticTar
	softwareExecutable   = software.SoftwareExecutable
)

var errIACScriptReceiptBinding = operation.ErrIACScriptReceiptBinding

type (
	Options                = transport.Options
	work                   = transport.Work
	opAgent                = operation.Runner
	swAgent                = software.Manager
	registeredOperation    = operation.RegisteredOperation
	iacRegisteredOperation = operation.IACRegisteredOperation
	manifest               = software.Manifest
	serviceKey             = software.ServiceKey
	servicePolicy          = software.ServicePolicy
	softwarePackagePolicy  = software.SoftwarePackagePolicy
	elasticPackage         = software.ElasticPackage
	activationResult       = software.ActivationResult
	activationReceipt      = software.ActivationReceipt
	enrollmentProfile      = enroll.Profile
)

func Run(ctx context.Context, opts Options) error { return agent.Run(ctx, opts) }

func newOpAgent(opts Options, base string, httpClient *http.Client) *opAgent {
	return operation.NewRunnerForTest(opts, base, httpClient)
}

func newSwAgent(opts Options, base string, httpClient *http.Client, services map[serviceKey]servicePolicy, units software.UnitController, health *http.Client) *swAgent {
	return software.NewManagerForTest(opts, base, httpClient, services, units, health)
}

func newSystemd(scope string, run func(context.Context, ...string) ([]byte, error)) software.SystemdController {
	return software.NewSystemdController(scope, run)
}

func lockRoot(root string) (*os.File, error) { return transport.LockRoot(root) }
func decodeBasicOperationClaim(reader io.Reader) (*agentproto.OperationWork, error) {
	return operation.DecodeBasicOperationClaim(reader)
}
func policyHash(p servicePolicy) string { return software.PolicyHash(p) }
func activationReceiptPath(env, task string, create bool) (string, error) {
	return software.ActivationReceiptPath(env, task, create)
}
func readActivationJSON(path string, into any) error  { return transport.ReadJSON(path, into) }
func writeActivationJSON(path string, data any) error { return transport.WriteJSON(path, data) }
func writeFileSynced(path string, data []byte) error  { return transport.WriteFileSynced(path, data) }
func switchCurrent(ctx context.Context, env, key string) error {
	return software.SwitchCurrent(ctx, env, key)
}
func localHealthClient() *http.Client              { return software.LocalHealthClient() }
func validateServicePolicy(p *servicePolicy) error { return software.ValidateServicePolicy(p) }
func stageSoftwarePackage(ctx context.Context, dir string, policy *softwarePackagePolicy) error {
	return software.StageSoftwarePackage(ctx, dir, policy)
}
func stageElasticConfiguration(ctx context.Context, dir, raw string) error {
	return software.StageElasticConfiguration(ctx, dir, raw)
}
func softwareExecutablePaths(format string) []string { return software.SoftwareExecutablePaths(format) }
func unconfirmedInstalledService(lease string) agentproto.LifecycleResult {
	return software.UnconfirmedInstalledService(lease)
}
func enrollmentDirectory(raw string) (string, error)              { return enroll.Directory(raw) }
func saveEnrollmentProfile(dir string, p enrollmentProfile) error { return enroll.SaveProfile(dir, p) }

type softwareFixtureTarEntry struct {
	path, target string
	kind         byte
	content      []byte
}

func softwareFixtureArchive(t *testing.T, entries []softwareFixtureTarEntry) []byte {
	t.Helper()
	var raw bytes.Buffer
	z := gzip.NewWriter(&raw)
	archive := tar.NewWriter(z)
	for _, entry := range entries {
		h := &tar.Header{Name: entry.path, Typeflag: entry.kind, Linkname: entry.target, Mode: 0755, Size: int64(len(entry.content))}
		if err := archive.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(entry.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}
