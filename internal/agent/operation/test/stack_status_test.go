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
	work := t.TempDir()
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
	check := func(want string) {
		t.Helper()
		if got := localStackStatus(context.Background(), policy); got != want {
			t.Fatalf("registered listener state %q, want %q", got, want)
		}
	}
	check(agentproto.StackUnknown)
	write := func(pid string) {
		t.Helper()
		if err := os.WriteFile(pidFile, []byte(pid+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(strconv.Itoa(os.Getpid()))
	check(agentproto.StackRunning)
	policy.Executable = filepath.Join(work, "different-service")
	check(agentproto.StackUnknown)
	policy.Executable = executable
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	check(agentproto.StackUnknown)
	write("0")
	check(agentproto.StackStopped)
}
