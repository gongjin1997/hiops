package provision_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"hiops/internal/agent/provision"
)

func TestRoleChildSurvivesLaunchCallerExit(t *testing.T) {
	s := provision.NewSupervisorForTest(provision.SupervisorOptions{StateDir: t.TempDir()})
	t.Cleanup(s.Stop)
	payload := "#!/bin/sh\nprintf %s " + strings.Repeat("a", 64) + " > \"$HIOPS_AGENT_PROVISION_BOOT_DIR/boot-$HIOPS_AGENT_PROVISION_BOOT_NONCE\"\nexec /bin/sleep 30\n"
	if err := os.WriteFile(s.ActivePath(), []byte(payload), 0700); err != nil {
		t.Fatal(err)
	}
	var launchErr error
	var thread int
	exited := make(chan struct{})
	var launch func()
	launch = func() {
		runtime.LockOSThread()
		thread = syscall.Gettid()
		if thread == os.Getpid() {
			// The runtime keeps the main OS thread available for process exit.
			go launch()
			<-exited
			runtime.UnlockOSThread()
			return
		}
		defer close(exited)
		_, _, launchErr = s.Launch(t.Context())
		// Exiting while locked terminates this OS thread.
	}
	go launch()
	<-exited
	if launchErr != nil {
		t.Fatal(launchErr)
	}
	threadPath := filepath.Join("/proc/self/task", strconv.Itoa(thread))
	deadline := time.After(2 * time.Second)
	for {
		if _, err := os.Stat(threadPath); os.IsNotExist(err) {
			break
		}
		select {
		case <-s.DoneForTest():
			t.Fatal("角色进程随发起启动的 OS 线程退出")
		case <-deadline:
			t.Fatal("未观察到发起启动的 OS 线程退出")
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case <-s.DoneForTest():
		t.Fatal("角色进程随发起启动的 OS 线程退出")
	case <-time.After(200 * time.Millisecond):
	}
}
