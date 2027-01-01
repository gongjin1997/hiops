package api_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFoundationClickHouseBinaryPostgres(t *testing.T) {
	testBinary(t, "clickhouse-local-26.8", "ch268", "CLICKHOUSE", func(f binaryFixture) func() {
		config := "--config-file=" + filepath.Join(f.dir, "client.xml")
		query := func(sql string) (string, error) {
			out, err := f.command("clickhouse", "client", config, "--query", sql).Output()
			return strings.TrimSpace(string(out)), err
		}
		pidFile := filepath.Join(f.dir, "server.pid")
		stop := func() {
			t.Helper()
			data, err := os.ReadFile(pidFile)
			if os.IsNotExist(err) {
				return
			}
			id := strings.TrimSpace(string(data))
			pid, parseErr := strconv.Atoi(id)
			expected, toolErr := os.Stat(f.command("clickhouse").Path)
			running, procErr := os.Stat(filepath.Join("/proc", id, "exe"))
			if err != nil || parseErr != nil || pid <= 1 || toolErr != nil || procErr != nil || !os.SameFile(expected, running) {
				t.Fatal("unexpected process for test server")
			}
			if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Second / 10) {
				if _, err := os.Stat(pidFile); os.IsNotExist(err) {
					return
				}
			}
			t.Fatal("ClickHouse shutdown timed out")
		}
		t.Cleanup(stop)
		f.start()
		for _, q := range []string{"CREATE TABLE default.probe(v Int32) ENGINE=MergeTree ORDER BY v", "INSERT INTO default.probe VALUES (42)"} {
			if _, err := query(q); err != nil {
				t.Fatal(err)
			}
		}
		stop()
		cmd := f.command("clickhouse", "server", "--config-file="+filepath.Join(f.dir, "config.xml"), "--pid-file="+pidFile)
		cmd.Env = append(cmd.Env, "CLICKHOUSE_WATCHDOG_ENABLE=0")
		cmd.Dir = f.dir
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			stop()
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		})
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second / 5) {
			if out, err := query("SELECT 1"); err == nil && out == "1" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("ClickHouse did not restart")
			}
		}
		return func() {
			if out, err := query("SELECT v FROM default.probe"); err != nil || out != "42" {
				t.Fatal("restart lost MergeTree data")
			}
		}
	})
}
