package enroll

import (
	"context"
	"os"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const ProfileFile = enrollmentProfileFile

type (
	Options = transport.Options
	Profile = enrollmentProfile
)

func ApplyProfile(opts *Options) (Profile, error) { return applyEnrollmentProfile(opts) }
func Confirm(ctx context.Context, dir string, p Profile) error {
	return confirmEnrollment(ctx, dir, p)
}
func ReadTicket(path string, input *os.File, allowHTTP bool) (agentproto.EnrollTicket, error) {
	return readTicket(path, input, allowHTTP)
}
func ReadTicketReader(path string, input interface{ Read([]byte) (int, error) }, allowHTTP bool) (agentproto.EnrollTicket, error) {
	return readTicket(path, input, allowHTTP)
}
func Origin(raw string, allowHTTP bool) (string, error) { return enrollmentOrigin(raw, allowHTTP) }
func VerifyHost(name, address string) error             { return verifyEnrollmentHost(name, address) }
func CurrentAgentDigest() (string, error)               { return currentAgentDigest() }
func Directory(raw string) (string, error)              { return enrollmentDirectory(raw) }
func Stage(ctx context.Context, dir string, t agentproto.EnrollTicket, digest string, allowHTTP bool) (Profile, error) {
	return stageEnrollment(ctx, dir, t, digest, allowHTTP)
}
func ReadProfile(dir string) (Profile, error)         { return readEnrollmentProfile(dir) }
func SaveProfile(dir string, p Profile) error         { return saveEnrollmentProfile(dir, p) }
func DigestText(raw string) string                    { return enrollmentDigestText(raw) }
func InstallUnit(dir, name string, data []byte) error { return installEnrollmentUnit(dir, name, data) }
func UnitContents(stateDir, binaryPath, scope, target string) ([]byte, error) {
	return enrollmentUnitContents(stateDir, binaryPath, scope, target)
}
func UnitArg(value string) string { return enrollmentUnitArg(value) }

// Shims to agent/transport.
const maxProvisionBinarySize = transport.MaxProvisionBinarySize

func safeComponent(v string, limit int) bool          { return transport.SafeComponent(v, limit) }
func lowercaseDigest(v string) bool                   { return transport.LowercaseDigest(v) }
func ensureRoot(raw string) (string, error)           { return transport.EnsureRoot(raw) }
func lockNodeDirectory(r, n string) (*os.File, error) { return transport.LockNodeDirectory(r, n) }
func openManagedFile(p string, m int64) (*os.File, error) {
	return transport.OpenManagedFile(p, m)
}
func syncDirectory(p string) error               { return transport.SyncDirectory(p) }
func provisionDigest(f *os.File) (string, error) { return transport.ProvisionDigest(f) }
