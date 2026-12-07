package downloadstage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDownloadStageRetainsActiveAndUnownedFiles(t *testing.T) {
	if base := os.Getenv("LIVEOPS_TEST_ORPHAN_DOWNLOAD_STAGE"); base != "" {
		dir, _, err := newStage(base)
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
	active, release, err := newStage(base)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	fresh, clearFresh, err := newStage(base)
	if err != nil {
		t.Fatal(err)
	}
	defer clearFresh()
	child := exec.Command(os.Args[0], "-test.run=^TestDownloadStageRetainsActiveAndUnownedFiles$")
	child.Env = append(os.Environ(), "LIVEOPS_TEST_ORPHAN_DOWNLOAD_STAGE="+base)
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
		for _, name := range []string{filepath.Join(dir, stageMarker), dir} {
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
	unregistered := filepath.Join(base, stagePrefix+strings.Repeat("d", 32))
	if err = os.Mkdir(unregistered, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(unregistered, old, old); err != nil {
		t.Fatal(err)
	}
	independent := filepath.Join(base, stagePrefix+strings.Repeat("e", 32))
	if err = os.WriteFile(independent, []byte("download"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(independent, old, old); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(fresh, filepath.Join(base, stagePrefix+strings.Repeat("f", 32))); err != nil {
		t.Fatal(err)
	}
	cleared, err := sweep(t.Context(), base, now.Add(-retention))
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
	if removed, err := sweep(t.Context(), base, now.Add(-retention)); err != nil || removed != 0 {
		t.Fatal(removed, err)
	}
}

func TestDownloadStageRejectsInsecureRoot(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := newStage(base); err == nil {
		t.Fatal("accepted shared directory")
	}
	if _, err := sweep(t.Context(), base, time.Now()); err == nil {
		t.Fatal("swept shared directory")
	}
}
