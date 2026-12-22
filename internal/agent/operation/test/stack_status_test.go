package operation_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"hiops/internal/agentproto"
)

func TestStackStatusLocalListenerOwnership(t *testing.T) {
	// readStackStatusFile rejects any non-sticky group/world-writable ancestor
	// directory. Create a canonical private root under /tmp so the test does
	// not depend on ambient TMPDIR ancestor permissions or process umask.
	rawWork, err := os.MkdirTemp("/tmp", "hiops-stack-status-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rawWork) })
	if err := os.Chmod(rawWork, 0700); err != nil {
		t.Fatal(err)
	}
	work, err := filepath.EvalSymlinks(rawWork)
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(work, "service.pid")
	executable, err := os.Readlink("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid())
	server, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	policy := stackStatusPolicy{PIDFile: pidFile, Executable: executable, UID: &uid, Port: server.Addr().(*net.TCPAddr).Port}
	check := func(p stackStatusPolicy, want string) {
		t.Helper()
		if got := localStackStatus(context.Background(), p); got != want {
			t.Fatalf("registered listener state %q, want %q", got, want)
		}
	}
	check(policy, agentproto.StackUnknown)
	writeFile := func(target, pid string) {
		t.Helper()
		if err := os.WriteFile(target, []byte(pid+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(pidFile, strconv.Itoa(os.Getpid()))
	check(policy, agentproto.StackRunning)

	// Negative control: an explicit group-writable (0775, non-sticky) ancestor
	// directory must still be rejected by readStackStatusFile for both live PID
	// and explicit stopped ("0") records.
	untrustedParent := filepath.Join(work, "untrusted-0775")
	if err := os.Mkdir(untrustedParent, 0775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(untrustedParent, 0775); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(untrustedParent); err != nil {
		t.Fatal(err)
	} else if info.Mode().Perm()&0020 == 0 || info.Mode()&os.ModeSticky != 0 {
		t.Fatalf("expected non-sticky group-writable test parent, got mode %#o", info.Mode())
	}
	untrustedPIDFile := filepath.Join(untrustedParent, "service.pid")
	untrustedPolicy := policy
	untrustedPolicy.PIDFile = untrustedPIDFile
	writeFile(untrustedPIDFile, strconv.Itoa(os.Getpid()))
	check(untrustedPolicy, agentproto.StackUnknown)
	writeFile(untrustedPIDFile, "0")
	check(untrustedPolicy, agentproto.StackUnknown)

	nestedPrivate := filepath.Join(untrustedParent, "nested-0700")
	if err := os.Mkdir(nestedPrivate, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(nestedPrivate, 0700); err != nil {
		t.Fatal(err)
	}
	nestedPIDFile := filepath.Join(nestedPrivate, "service.pid")
	nestedPolicy := policy
	nestedPolicy.PIDFile = nestedPIDFile
	writeFile(nestedPIDFile, strconv.Itoa(os.Getpid()))
	check(nestedPolicy, agentproto.StackUnknown)

	policy.Executable = filepath.Join(work, "different-service")
	check(policy, agentproto.StackUnknown)
	policy.Executable = executable
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	check(policy, agentproto.StackUnknown)
	writeFile(pidFile, "0")
	check(policy, agentproto.StackStopped)
}
