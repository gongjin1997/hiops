package operation_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

// 同一作业重试时，目标文件可能已经被换过一次。备份要留住最早那份，也不能因为备份已存在而失败。
func TestSendFileBackupSurvivesRetry(t *testing.T) {
	root, wanted := t.TempDir(), []byte("new\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(wanted) }))
	defer server.Close()
	a := operation.NewRunnerForTest(transport.Options{Root: root}, server.URL, server.Client())
	digest := sha256.Sum256(wanted)
	work := &agentproto.OperationWork{ID: "target-1", Lease: strings.Repeat("1", 64), Kind: "sendfile", Environment: "zone",
		Path: "/opt/hiops/files/a.conf", Size: int64(len(wanted)), SHA256: hex.EncodeToString(digest[:]), Mode: 0600, Backup: true, Timeout: 30}
	file := filepath.Join(root, "exchange", "zone", "a.conf")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("old\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		out, _ := a.ApplyBasicOperation(context.Background(), work)
		if !out.Success || out.Message != work.Path+"；"+agentproto.BackupNote(work.ID, true) {
			t.Fatalf("第 %d 次：%+v", attempt+1, out)
		}
	}
	if kept, err := os.ReadFile(file + ".backup-target-1"); err != nil || string(kept) != "old\n" {
		t.Fatalf("备份不是最早的原文件：%q %v", kept, err)
	}

	work.ID = "target-2"
	if err := os.Mkdir(file+".backup-target-2", 0700); err != nil {
		t.Fatal(err)
	}
	if out, _ := a.ApplyBasicOperation(context.Background(), work); out.Success || out.Message != "备份路径已被非普通文件占用" {
		t.Fatalf("备份不成功就不能覆盖：%+v", out)
	}
}
