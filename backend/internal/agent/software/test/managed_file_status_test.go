package software_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManagedFileStatusUsesActiveInstallation(t *testing.T) {
	root := t.TempDir()
	key := serviceKey{Application: "fixture", Environment: "staging"}
	if got := managedFileStatus(root, key); got.Status != "absent" {
		t.Fatalf("missing installation: %+v", got)
	}
	path := filepath.Join(root, key.Application, key.Environment)
	revision := filepath.Join(path, "versions", "task-1")
	if err := os.MkdirAll(revision, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"payload": "fixture", "config": "secret-data", "manifest.json": "{}"} {
		if err := os.WriteFile(filepath.Join(revision, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("versions/task-1", filepath.Join(path, "current")); err != nil {
		t.Fatal(err)
	}
	got := managedFileStatus(root, key)
	if got.Status != "present" || got.ArtifactBytes != 7 || got.ConfigurationBytes != 11 {
		t.Fatalf("managed files: %+v", got)
	}
	if err := os.Remove(filepath.Join(revision, "payload")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("config", filepath.Join(revision, "payload")); err != nil {
		t.Fatal(err)
	}
	if got := managedFileStatus(root, key); got.Status != "unavailable" {
		t.Fatalf("linked payload treated as a managed file: %+v", got)
	}
	if err := os.Symlink("fixture", filepath.Join(root, "foreign")); err != nil {
		t.Fatal(err)
	}
	if got := managedFileStatus(root, serviceKey{Application: "foreign", Environment: key.Environment}); got.Status != "unavailable" {
		t.Fatalf("linked application directory: %+v", got)
	}
}
