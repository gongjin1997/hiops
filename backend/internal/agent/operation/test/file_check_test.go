package operation_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func TestNodeFileCheck(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	exchange := filepath.Join(root, "exchange", "zone")
	write := func(name, content string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	write(filepath.Join(exchange, "conf", "a.conf"), "same")
	plain := write(filepath.Join(outside, "b.conf"), "same")
	link := filepath.Join(outside, "current.conf")
	if err := os.Symlink(plain, link); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(outside, "pipe")
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	secret := write(filepath.Join(root, "exchange", "other-zone", "x.conf"), "same")
	if err := os.Symlink(secret, filepath.Join(exchange, "escape.conf")); err != nil {
		t.Fatal(err)
	}
	digest := func(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
	a := operation.NewRunnerForTest(transport.Options{Root: root}, "http://127.0.0.1:0", nil)
	check := func(ctx context.Context, path, sum string) agentproto.OperationResult {
		return a.RunServiceCheck(ctx, &agentproto.OperationWork{Kind: "check", Environment: "zone", Timeout: 20,
			ServiceCheck: &agentproto.ServiceCheckWork{CheckID: "c", CheckType: "file", FilePath: path, FileSHA256: sum, TimeoutSeconds: 5}})
	}
	for _, tc := range []struct{ name, path, sum, state, message string }{
		{"收发目录里的文件", "/opt/hiops/files/conf/a.conf", digest("same"), "match", "文件一致"},
		{"内容变了", "/opt/hiops/files/conf/a.conf", digest("other"), "mismatch", "文件不一致"},
		{"收发目录里没有", "/opt/hiops/files/none.conf", digest("same"), "missing", "目标文件不存在"},
		{"收发目录的链接不能指到别的环境", "/opt/hiops/files/escape.conf", digest("same"), "", "读取目标文件失败"},
		{"本机绝对路径", plain, digest("same"), "match", "文件一致"},
		{"链接按指向的文件算", link, digest("same"), "match", "文件一致"},
		{"上级不是目录", plain + "/x", digest("same"), "missing", "目标文件不存在"},
		{"目录", outside, digest("same"), "", "目标路径不是普通文件"},
		{"命名管道不会卡住", pipe, digest("same"), "", "目标路径不是普通文件"},
		{"内核接口", "/proc/self/status", digest("same"), "", "目标路径不是普通文件"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := time.Now()
			out := check(t.Context(), tc.path, tc.sum)
			got := out.ServiceCheck
			if got == nil || got.FileState != tc.state || got.Message != tc.message || out.Success != (tc.state == "match") || time.Since(started) > 3*time.Second {
				t.Fatalf("%+v %+v", out, got)
			}
			if !got.ValidFor(&agentproto.ServiceCheckWork{CheckID: "c", CheckType: "file"}, out.Success) {
				t.Fatal("平台会拒收这个回执")
			}
			if strings.Contains(out.Message, root) || strings.Contains(out.Message, tc.sum) {
				t.Fatalf("回执带了本机目录或摘要：%q", out.Message)
			}
		})
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if out := check(expired, plain, digest("same")); out.Success || out.ServiceCheck.Verdict != agentproto.CheckVerdictTimeout {
		t.Fatalf("超时要如实报：%+v", out.ServiceCheck)
	}
	for _, bad := range [][2]string{{"relative", digest("same")}, {"/a/../b", digest("same")}, {plain, "1234"}, {plain, strings.ToUpper(digest("same"))}} {
		if out := check(t.Context(), bad[0], bad[1]); out.Message != "节点服务检查任务参数无效" {
			t.Fatalf("%v: %+v", bad, out)
		}
	}
	forged := agentproto.ServiceCheckResult{CheckType: "tcp", Verdict: "passed", FileState: "match"}
	if forged.ValidFor(&agentproto.ServiceCheckWork{CheckType: "tcp"}, true) {
		t.Fatal("别的检查不能带文件结论")
	}
}
