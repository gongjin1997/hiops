package operation_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"hiops/internal/agent/operation"
	"hiops/internal/agentproto"
)

// The enrolment command runs the node program as an ordinary user, who cannot
// create the default staging root. The first deployment must then say which
// directory, which account and what to do (主路-7).
func TestStageArtifactNamesDirectoryAndAccount(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal("agent identity unavailable")
	}
	const content = "package"
	sum := sha256.Sum256([]byte(content))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, content)
	}))
	defer server.Close()
	stage := func(root, rel string) agentproto.OperationResult {
		work := agentproto.OperationWork{
			Kind: "sendfile", ID: "target", Lease: strings.Repeat("a", 64), Timeout: 120,
			Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:]),
			StageArtifact: &agentproto.StageArtifactWork{StageRoot: root, RelPath: rel},
		}
		out, uploaded := newTestAgent(Options{}, server.URL, server.Client()).ApplyBasicOperation(t.Context(), &work)
		if uploaded {
			t.Fatal("staging must not report an upload")
		}
		return out
	}

	// Nobody, not even root, can create entries in /sys.
	for _, tc := range []struct{ name, root, rel string }{
		{"root missing", "/sys/hiops-stage-test", "es/1.0.0/es.tar.gz"},
		{"service directory", "/sys", "hiops-stage-test/es.tar.gz"},
		{"file", "/sys", "hiops-stage-test.tar.gz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := os.Stat("/sys/kernel"); err != nil {
				t.Skip("no sysfs on this system")
			}
			out := stage(tc.root, tc.rel)
			want := "节点程序账号 " + u.Username + " 不能写制品暂存目录 " + tc.root + "。"
			if out.Success || !strings.HasPrefix(out.Message, want) || !strings.Contains(out.Message, "“系统管理 › 环境管理”") {
				t.Fatalf("message %q does not start with %q or misses the next step", out.Message, want)
			}
		})
	}

	t.Run("disk full", func(t *testing.T) {
		full := &os.PathError{Op: "write", Path: "es.tar.gz", Err: syscall.ENOSPC}
		if got, want := operation.StageFailure("下载制品传输中断", "/data/stage", full), "节点磁盘空间不足，制品写不进暂存目录 /data/stage。请清理空间后重试"; got != want {
			t.Fatalf("message %q, want %q", got, want)
		}
		if got := operation.StageFailure("下载制品传输中断", "/data/stage", io.ErrUnexpectedEOF); got != "下载制品传输中断" {
			t.Fatalf("a broken download must keep its own message, got %q", got)
		}
	})

	t.Run("writable", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "stage")
		out := stage(root, "es/1.0.0/es.tar.gz")
		got, err := os.ReadFile(filepath.Join(root, "es/1.0.0/es.tar.gz"))
		if !out.Success || err != nil || string(got) != content {
			t.Fatalf("staging into a writable root failed: %q %v", out.Message, err)
		}
	})
}
