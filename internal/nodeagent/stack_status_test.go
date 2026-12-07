package nodeagent

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"liveops/internal/nodeoperation"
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
	check(nodeoperation.StackUnknown)
	write := func(pid string) {
		t.Helper()
		if err := os.WriteFile(pidFile, []byte(pid+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(strconv.Itoa(os.Getpid()))
	check(nodeoperation.StackRunning)
	policy.Executable = filepath.Join(work, "different-service")
	check(nodeoperation.StackUnknown)
	policy.Executable = executable
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	check(nodeoperation.StackUnknown)
	write("0")
	check(nodeoperation.StackStopped)
}
