package operation_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func TestAbsoluteFileDispatch(t *testing.T) {
	dir := t.TempDir()
	// D62 preserves existing directories. Set a private mode distinct from
	// newly created parents, independent of the test runner's umask.
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("new file\n")
	sum := sha256.Sum256(data)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) }))
	defer server.Close()
	a := operation.NewRunnerForTest(transport.Options{Root: dir, NodeID: "node", Token: "fixture"}, server.URL, server.Client())
	file := filepath.Join(dir, "delivery", "sub", "file.txt")
	work := agentproto.OperationWork{Kind: "sendfile", Environment: "stage", ID: "job", Path: file, Mode: 0640, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Lease: strings.Repeat("x", 64)}
	run := func(ok bool) {
		t.Helper()
		result, _ := a.ApplyBasicOperation(t.Context(), &work)
		if result.Success != ok {
			t.Fatalf("result success=%v, %s", result.Success, result.Message)
		}
	}
	run(true)
	for path, mode := range map[string]os.FileMode{dir: 0700, filepath.Dir(file): 0755, filepath.Join(dir, "delivery"): 0755, file: 0640} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Fatalf("mode for %s: got %04o, want %04o", path, got, mode)
		}
	}
	if raw, err := os.ReadFile(file); err != nil || !bytes.Equal(raw, data) {
		t.Fatal("file missing or incorrect")
	}
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := work.SHA256
	work.SHA256 = strings.Repeat("0", 64)
	run(false)
	work.SHA256 = digest
	if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
		t.Fatal("digest failure overwrote destination")
	}
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(file), ".hiops-*")); len(matches) > 0 {
		t.Fatal("temporary file left behind")
	}
	// Links in the path are followed like cp and mkdir -p: an absolute link
	// to a directory (/opt/app/current), a relative one, and a linked file,
	// which is replaced where it points and stays a link. A link to nowhere
	// fails and says so.
	reset := func() {
		t.Helper()
		if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []struct{ name, target string }{
		{"current", filepath.Dir(file)}, {"relative", filepath.Join("delivery", "sub")}, {"file-link.txt", file},
	} {
		if err := os.Symlink(link.target, filepath.Join(dir, link.name)); err != nil {
			t.Fatal(err)
		}
		reset()
		work.Path = filepath.Join(dir, link.name)
		if link.name != "file-link.txt" {
			work.Path = filepath.Join(work.Path, "file.txt")
		}
		run(true)
		if b, err := os.ReadFile(file); err != nil || !bytes.Equal(b, data) {
			t.Fatalf("write through %s did not reach the linked file", link.name)
		}
		if info, err := os.Lstat(filepath.Join(dir, link.name)); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("link %s was replaced", link.name)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "absent"), filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}
	work.Path = filepath.Join(dir, "dangling", "file.txt")
	if result, _ := a.ApplyBasicOperation(t.Context(), &work); result.Success || result.Message != "目标路径里的链接指向不存在的位置" {
		t.Fatalf("link to nowhere: %v %s", result.Success, result.Message)
	}
	// The file goes to the requested account and group; an unknown one fails.
	work.Path = file
	for _, own := range []struct {
		user, group string
		ok          bool
	}{{"0", "0", true}, {"root", "root", true}, {"no-such-user", "", false}, {"", "no-such-group", false}, {"4000000000", "", false}} {
		work.User, work.Group = own.user, own.group
		reset()
		run(own.ok && os.Geteuid() == 0)
	}
	work.User, work.Group = "", ""
	if os.Geteuid() != 0 {
		locked := filepath.Join(dir, "locked")
		if err := os.Mkdir(locked, 0500); err != nil {
			t.Fatal(err)
		}
		work.Path = filepath.Join(locked, "file.txt")
		work.Kind = "sendfile"
		result, _ := a.ApplyBasicOperation(t.Context(), &work)
		if result.Success || !strings.Contains(result.Message, "没有写权限") || strings.Contains(result.Message, dir) {
			t.Fatal("missing safe permission error")
		}
	}
}

// 服务端少传、磁盘空间不足、摘要不符都不能替换原件。空间不足可在发起下载前判断。
func TestProductArtifactDelivery(t *testing.T) {
	var downloads atomic.Int32
	data := []byte("jar-content")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { downloads.Add(1); _, _ = w.Write(data) }))
	defer server.Close()
	dir := t.TempDir()
	a := operation.NewRunnerForTest(transport.Options{Root: dir, NodeID: "node", Token: "fixture"}, server.URL, server.Client())
	sum := sha256.Sum256(data)
	stage := &agentproto.StageArtifactWork{StageRoot: filepath.Join(dir, "artifacts"), RelPath: "orders/v1/api/app.jar"}
	work := agentproto.OperationWork{Kind: "sendfile", Environment: "qa", ID: "job", StageArtifact: stage, Lease: strings.Repeat("x", 64), Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	file := filepath.Join(stage.StageRoot, stage.RelPath)
	check := func(ctx context.Context, success, skip bool, n int32) {
		t.Helper()
		r, _ := a.ApplyBasicOperation(ctx, &work)
		if r.Canceled != (ctx.Err() != nil) || r.Success != success || r.StageArtifactSkipped != skip || downloads.Load() != n || success && r.SHA256 != work.SHA256 {
			t.Fatalf("size=%d result=%+v requests=%d, want success=%v skipped=%v requests=%d", work.Size, r, downloads.Load(), success, skip, n)
		}
		b, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(b, data) {
			t.Fatalf("target content=%q err=%v", b, err)
		}
	}
	check(t.Context(), true, false, 1)
	check(t.Context(), true, true, 1)
	work.Size++
	check(t.Context(), false, false, 2)
	work.Size = math.MaxInt64
	if r, _ := a.ApplyBasicOperation(t.Context(), &work); r.Success || r.Message != transport.ErrDownloadSpace.Error() || downloads.Load() != 2 {
		t.Fatal("insufficient space should be reported before downloading", r)
	}
	check(t.Context(), false, false, 2)
	work.Size = int64(len(data))
	cancelCtx, stop := context.WithCancel(t.Context())
	stop()
	check(cancelCtx, false, false, 2)
	work.SHA256 = strings.Repeat("0", 64)
	check(t.Context(), false, false, 3)
	stage.RelPath = "../app.jar"
	check(t.Context(), false, false, 3)
	stage.RelPath, stage.StageRoot = "app.jar", file
	result, _ := a.ApplyBasicOperation(t.Context(), &work)
	if result.Success || !strings.Contains(result.Message, "制品暂存根目录") || strings.Contains(result.Message, dir) || downloads.Load() != 3 {
		t.Fatal("staging directory error must be actionable before download")
	}
}
