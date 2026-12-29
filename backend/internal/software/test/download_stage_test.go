package software_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/scheduler"
	"hiops/internal/software"
	"hiops/internal/testkit"
)

func TestDownloadStageRetainsActiveAndUnownedFiles(t *testing.T) {
	if base := os.Getenv("HIOPS_TEST_ORPHAN_DOWNLOAD_STAGE"); base != "" {
		dir, _, err := software.NewDownloadStageAt(base)
		if err != nil {
			panic(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "archive.zip"), []byte("staged"), 0600); err != nil {
			panic(err)
		}
		// Exit without releasing the stage or any process-local lock handles.
		os.Exit(0)
	}
	base := filepath.Join(t.TempDir(), "private")
	active, release, err := software.NewDownloadStageAt(base)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	fresh, clearFresh, err := software.NewDownloadStageAt(base)
	if err != nil {
		t.Fatal(err)
	}
	defer clearFresh()
	child := exec.Command(os.Args[0], "-test.run=^TestDownloadStageRetainsActiveAndUnownedFiles$")
	child.Env = append(os.Environ(), "HIOPS_TEST_ORPHAN_DOWNLOAD_STAGE="+base)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("orphan fixture: %v (%s)", err, output)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	var orphan string
	for _, item := range entries {
		dir := filepath.Join(base, item.Name())
		if dir != active && dir != fresh {
			orphan = dir
		}
	}
	if orphan == "" {
		t.Fatal("subprocess did not leave its staged archive")
	}
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	for _, dir := range []string{active, orphan} {
		for _, name := range []string{filepath.Join(dir, software.StageMarker), dir} {
			if err = os.Chtimes(name, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	protected := filepath.Join(t.TempDir(), "persistent-artifact")
	if err = os.WriteFile(protected, []byte("preserved"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(protected, filepath.Join(orphan, "artifact-link")); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}
	unregistered := filepath.Join(base, software.StagePrefix+strings.Repeat("d", 32))
	if err = os.Mkdir(unregistered, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(unregistered, old, old); err != nil {
		t.Fatal(err)
	}
	independent := filepath.Join(base, software.StagePrefix+strings.Repeat("e", 32))
	if err = os.WriteFile(independent, []byte("download"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(independent, old, old); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(fresh, filepath.Join(base, software.StagePrefix+strings.Repeat("f", 32))); err != nil {
		t.Fatal(err)
	}
	cleared, err := software.SweepStageDir(t.Context(), base, now.Add(-software.Retention))
	if err != nil || cleared != 1 {
		t.Fatalf("cleared=%d err=%v", cleared, err)
	}
	if _, err = os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan %s still accessible: %v", orphan, err)
	}
	for _, name := range []string{active, fresh, unregistered, independent, protected} {
		if _, err = os.Stat(name); err != nil {
			t.Errorf("expected to preserve %s: %v", name, err)
		}
	}
	data, err := os.ReadFile(protected)
	if err != nil || string(data) != "preserved" {
		t.Fatal(string(data), err)
	}
	if removed, err := software.SweepStageDir(t.Context(), base, now.Add(-software.Retention)); err != nil || removed != 0 {
		t.Fatal(removed, err)
	}
}

func TestDownloadStageRejectsInsecureRoot(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := software.NewDownloadStageAt(base); err == nil {
		t.Fatal("accepted shared directory")
	}
	if _, err := software.SweepStageDir(t.Context(), base, time.Now()); err == nil {
		t.Fatal("swept shared directory")
	}
}

// 暂存目录属于当前主机。不能把另一台主机较早排队的清理直接标成完成。
func TestStageCleanupOwnHostPostgres(t *testing.T) {
	db := testkit.Platform(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	old := software.StagingDirectory()
	software.SetStagingDirectory(dir)
	t.Cleanup(func() { software.SetStagingDirectory(old) })
	ctx := t.Context()
	host, _ := os.Hostname()
	foreign := "host:other-" + host
	id, added, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: software.KindStageCleanup, Env: foreign, DedupeKey: "stage-cleanup:" + foreign})
	if err != nil || !added {
		t.Fatalf("预置任务 %v %v", added, err)
	}
	runner := scheduler.NewRunner(db)
	if err = software.RegisterScheduledTasks(runner); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if worked, err := runner.ProcessKindOnceForTest(ctx, software.KindStageCleanup); err != nil || !worked {
			t.Fatalf("本机清理 %v %v", worked, err)
		}
	}
	var pending, done, total int
	err = db.QueryRow(`SELECT count(*) FILTER(WHERE id=$1 AND state='queued' AND attempts=0),
        count(*) FILTER(WHERE id<>$1 AND state='done'),count(*) FROM scheduler_tasks WHERE kind=$2`, id, software.KindStageCleanup).Scan(&pending, &done, &total)
	if err != nil || pending != 1 || done != 1 || total != 2 {
		t.Fatalf("异机待执行 %d，本机完成 %d，总计 %d，错误 %v", pending, done, total, err)
	}
}
