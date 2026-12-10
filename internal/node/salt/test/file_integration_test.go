//go:build saltintegration

package salt_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"hiops/internal/node/salt"
)

//go:embed testdata/salt_file_integration.py
var saltFileIntegrationRunner []byte

// A Salt job identifier is 20 digits and the platform's receipt proof is a
// lowercase SHA-256 hex digest; both are part of the stored receipt format.
var (
	jobJID   = regexp.MustCompile(`^[0-9]{20}$`)
	jobProof = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const saltFixtureConfig = "/fixture/private.json"
const fileTestBody = "[service]\nname=hiops-salt-jid-fixture\ninterval=30\n"

func runSaltFileIntegration(t *testing.T) {
	t.Helper()
	archive := os.Getenv("HIOPS_TEST_SALT_3008_6_ARCHIVE")
	if archive == "" {
		t.Fatal("saltintegration requires HIOPS_TEST_SALT_3008_6_ARCHIVE pointing to the official Salt 3008.6 Linux x86-64 onedir archive")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-", "--archive", archive, "--test-binary", executable}
	if image := os.Getenv("HIOPS_TEST_SALT_3008_6_IMAGE"); image != "" {
		args = append(args, "--image", image)
	}
	child := exec.CommandContext(t.Context(), "python3", args...)
	child.Cancel = func() error { return child.Process.Signal(syscall.SIGTERM) }
	child.WaitDelay = 10 * time.Second
	child.Stdin = bytes.NewReader(saltFileIntegrationRunner)
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated Salt integration failed: %v\n%s", err, output)
	}
	t.Logf("isolated Salt integration\n%s", output)
}

// The real assertions below replace private filesystem fixtures. Check the
// isolated container, its network, and both writable mounts before using any
// fixture path. A developer-supplied config alone is insufficient.
func requireSaltFileTestContainer(t *testing.T, filename string) {
	t.Helper()
	if filename != saltFixtureConfig {
		t.Fatal("internal Salt fixture config must be /fixture/private.json in the isolated test container")
	}
	if _, err := os.Stat("/.dockerenv"); err != nil {
		t.Fatal("internal Salt fixture config requires an isolated Docker container")
	}
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 1 || interfaces[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("internal Salt fixture requires a loopback-only container network")
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal("cannot confirm private Salt fixture mounts")
	}
	expected := map[string]bool{"/fixture/fileserver": false, "/opt/hiops/files": false}
	readOnlyRoot := false
	for _, line := range strings.Split(string(mounts), "\n") {
		fields := strings.Fields(line)
		sep := slices.Index(fields, "-")
		if sep > 5 && fields[4] == "/" && slices.Contains(strings.Split(fields[5], ","), "ro") {
			readOnlyRoot = true
		}
		if sep > 5 && sep+1 < len(fields) && fields[sep+1] == "tmpfs" {
			if _, ok := expected[fields[4]]; ok {
				expected[fields[4]] = true
			}
		}
	}
	if !readOnlyRoot {
		t.Fatal("internal Salt fixture requires a read-only container root")
	}
	for mount, present := range expected {
		if !present {
			t.Fatalf("Salt fixture directory %s is not isolated on tmpfs", mount)
		}
	}
}

func TestRegisteredSaltFileReal30086(t *testing.T) {
	filename := os.Getenv("HIOPS_TEST_SALT_FILE_CONFIG")
	if filename == "" {
		runSaltFileIntegration(t)
		return
	}
	requireSaltFileTestContainer(t, filename)
	var cfg struct{ BaseURL, Username, Password, Source, Destination, Digest, MinionID string }
	data, err := os.ReadFile(filename)
	if err != nil || json.Unmarshal(data, &cfg) != nil || cfg.BaseURL != "https://127.0.0.1:8443" || cfg.Source != fileTestSource || cfg.Destination != fileTestDest ||
		cfg.Digest != fileTestDigest || cfg.MinionID != fileTestMinion {
		t.Fatal("invalid isolated Salt fixture")
	}
	backend, target := fileTestTarget(t, cfg.BaseURL, cfg.Username, cfg.Password)
	if err := os.Remove(cfg.Destination); err != nil && !os.IsNotExist(err) {
		t.Fatal("could not clear the dedicated fixture file")
	}
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	defer stop()
	checkPresence := func(destination string, want bool, wantErr error) {
		t.Helper()
		exists, err := backend.RegisteredFileExists(ctx, target, destination)
		if exists != want || !errors.Is(err, wantErr) {
			t.Fatalf("unexpected registered presence for %s: %t, %v", destination, exists, err)
		}
	}
	const newDestination = "/opt/hiops/files/salt-jid/new/nested/fixture.conf"
	const deniedDestination = "/opt/hiops/files/salt-jid/denied/nested/fixture.conf"
	const symlinkAncestor = "/opt/hiops/files/salt-jid/linked/nested/fixture.conf"
	const fifoAncestor = "/opt/hiops/files/salt-jid/fifo/fixture.conf"
	checkPresence(cfg.Destination, false, nil)
	checkPresence(newDestination, false, nil)
	checkPresence(deniedDestination, false, salt.ErrSaltFileLookupUnavailable)
	checkPresence(symlinkAncestor, false, salt.ErrSaltFileLookupUnavailable)
	checkPresence(fifoAncestor, false, salt.ErrSaltFileLookupUnavailable)
	checkPresence("/opt/hiops/files/salt-jid/../outside.fixture.conf", false, salt.ErrSaltFileInvalid)
	job, err := backend.SubmitRegisteredFile(ctx, target, cfg.Source, cfg.Destination, cfg.Digest, true)
	if err != nil || !jobJID.MatchString(job.JID) || !jobProof.MatchString(job.Proof) {
		t.Fatalf("real Salt submission was not accepted: %v", err)
	}
	persisted, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	var restored salt.SaltFileJob
	if err = json.Unmarshal(persisted, &restored); err != nil {
		t.Fatal(err)
	}
	// A new adapter reconstructs the scope from the durable sealed receipt.
	backend, _ = fileTestTarget(t, cfg.BaseURL, cfg.Username, cfg.Password)
	var result salt.SaltFileResult
	for range 16 {
		result, err = backend.LookupRegisteredFile(ctx, target, restored, cfg.Destination, cfg.Digest)
		if err != nil || result != salt.SaltFilePending {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil || result != salt.SaltFileSucceeded {
		t.Fatalf("real runner and checksum did not confirm the copy: %s %v", result, err)
	}
	checkPresence(cfg.Destination, true, nil)
	bytes, err := os.ReadFile(cfg.Destination)
	sum := sha256.Sum256(bytes)
	if err != nil || string(bytes) != fileTestBody || hex.EncodeToString(sum[:]) != cfg.Digest {
		t.Fatal("actual Minion file bytes and SHA-256 differ")
	}
	if err := os.WriteFile(cfg.Destination, []byte("[service]\nname=modified-fixture\n"), 0o600); err != nil {
		t.Fatal("could not modify the dedicated fixture")
	}
	result, err = backend.LookupRegisteredFile(ctx, target, restored, cfg.Destination, cfg.Digest)
	if err != nil || result != salt.SaltFileDigestMismatch {
		t.Fatalf("real runner reported the path but content corruption was accepted: %s %v", result, err)
	}
	if err := os.WriteFile(cfg.Destination, bytes, 0o600); err != nil {
		t.Fatal("could not restore the dedicated fixture")
	}

	// Remove only the isolated fileserver fixture after successful preflight.
	// Salt still publishes a JID, then reports an empty string for the copy.
	source := "/fixture/fileserver/file/salt-jid/fixture.conf"
	backup := source + ".hidden"
	job, err = backend.SubmitRegisteredFile(ctx, target, cfg.Source, cfg.Destination, cfg.Digest, false, func(context.Context) error {
		return os.Rename(source, backup)
	})
	t.Cleanup(func() { _ = os.Rename(backup, source) })
	if err != nil {
		t.Fatalf("Salt did not accept the fixture whose source vanished after preflight: %v", err)
	}
	for range 16 {
		result, err = backend.LookupRegisteredFile(ctx, target, job, cfg.Destination, cfg.Digest)
		if err != nil || result != salt.SaltFilePending {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil || result != salt.SaltFileFailed {
		t.Fatalf("Salt did not confirm the missing source copy failed: %s %v", result, err)
	}
	if err := os.Rename(backup, source); err != nil {
		t.Fatal("could not restore the isolated fileserver fixture")
	}

	localCopy := cfg.Destination + ".previous"
	if err := os.Rename(cfg.Destination, localCopy); err != nil {
		t.Fatal("could not stage the isolated destination link fixture")
	}
	t.Cleanup(func() { _ = os.Rename(localCopy, cfg.Destination) })
	if err := os.Symlink(localCopy, cfg.Destination); err != nil {
		t.Fatal("could not create the isolated destination link fixture")
	}
	if _, err = backend.SubmitRegisteredFile(ctx, target, cfg.Source, cfg.Destination, cfg.Digest, false); !errors.Is(err, salt.ErrSaltFileNotSent) {
		t.Fatalf("symlink destination was accepted: %v", err)
	}
	checkPresence(cfg.Destination, false, salt.ErrSaltFileLookupUnavailable)

	if _, err = backend.SubmitRegisteredFile(ctx, target, cfg.Source, newDestination, cfg.Digest, false); !errors.Is(err, salt.ErrSaltFileNotSent) {
		t.Fatalf("copy without directory creation was accepted: %v", err)
	}
	if _, err := os.Stat("/opt/hiops/files/salt-jid/new"); !os.IsNotExist(err) {
		t.Fatal("copy without directory creation changed the Minion filesystem")
	}
	job, err = backend.SubmitRegisteredFile(ctx, target, cfg.Source, newDestination, cfg.Digest, true)
	if err != nil {
		t.Fatalf("could not submit creation in the verified directory: %v", err)
	}
	for range 16 {
		result, err = backend.LookupRegisteredFile(ctx, target, job, newDestination, cfg.Digest)
		if err != nil || result != salt.SaltFilePending {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	newBytes, readErr := os.ReadFile(newDestination)
	if err != nil || result != salt.SaltFileSucceeded || readErr != nil || string(newBytes) != fileTestBody {
		t.Fatalf("verified directory creation did not deliver the file: %s %v %v", result, err, readErr)
	}
	checkPresence(newDestination, true, nil)
	for _, refused := range []string{
		symlinkAncestor, fifoAncestor, deniedDestination,
	} {
		if _, err = backend.SubmitRegisteredFile(ctx, target, cfg.Source, refused, cfg.Digest, true); !errors.Is(err, salt.ErrSaltFileNotSent) {
			t.Fatalf("unsafe or unreadable path was not refused: %v", err)
		}
	}
	if _, err := os.Stat("/run/salt-proof/linked-fixture/nested"); !os.IsNotExist(err) {
		t.Fatal("directory creation followed an ancestor link")
	}
	if _, err := os.Stat("/opt/hiops/files/salt-jid/denied/nested"); !os.IsNotExist(err) {
		t.Fatal("directory creation used an unconfirmed parent")
	}

	t.Log("real 3008.6 confirmed regular files and missing leaf/parent, refused unreadable and linked paths, and verified copy, directory creation, actual bytes, digest mismatch and asynchronous failure")
}
