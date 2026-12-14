package cli_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"hiops/internal/conf"
	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"
	"hiops/internal/software"
)

func TestConfiguredPlatformInjectsObjectStoreCacheRootFromStageDir(t *testing.T) {
	t.Cleanup(func() { software.SetStagingDirectory("") })
	t.Setenv("HIOPS_SOFTWARE_STAGE_DIR", "")

	dbFile := writeTempSecret(t, "db.url", "postgres://hiops:pass@127.0.0.1:5432/hiops?sslmode=disable")
	credFile := writeTempSecret(t, "cred.key", strings.Repeat("b2", 32))
	wantDefaultRoot := filepath.Join(os.TempDir(), "hiops-downloads-"+strconv.Itoa(os.Geteuid()), wire.ObjectStoreCacheSubdir)

	stageA := filepath.Join(t.TempDir(), "inst-a-stage")
	stageB := filepath.Join(t.TempDir(), "inst-b-stage")
	for _, d := range []string{stageA, stageB} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Unset software.stage_dir pins ObjectStoreCacheRoot immediately to the
	//    per-user default temp root so later explicit configs cannot hijack it.
	yamlEmpty := filepath.Join(t.TempDir(), "hiops-empty.yaml")
	bodyEmpty := "database:\n  url_file: \"" + dbFile + "\"\nsecurity:\n  credential_key_file: \"" + credFile + "\"\n"
	if err := os.WriteFile(yamlEmpty, []byte(bodyEmpty), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgEmptyFirst, secEmptyFirst, err := conf.Load(yamlEmpty, nil)
	if err != nil {
		t.Fatalf("conf.Load empty first: %v", err)
	}
	optsDefaultFirst, err := configuredPlatform(cfgEmptyFirst, secEmptyFirst)
	if err != nil {
		t.Fatalf("configuredPlatform empty first: %v", err)
	}
	if optsDefaultFirst.Delivery.ObjectStoreCacheRoot != wantDefaultRoot {
		t.Fatalf("optsDefaultFirst.Delivery.ObjectStoreCacheRoot=%q, want %q", optsDefaultFirst.Delivery.ObjectStoreCacheRoot, wantDefaultRoot)
	}

	// 2. Switching to YAML explicit software.stage_dir pins stageA and does not
	//    alter the previously constructed unconfigured instance.
	yamlA := filepath.Join(t.TempDir(), "hiops-a.yaml")
	bodyA := "database:\n  url_file: \"" + dbFile + "\"\nsecurity:\n  credential_key_file: \"" + credFile + "\"\nsoftware:\n  stage_dir: \"" + stageA + "\"\n"
	if err := os.WriteFile(yamlA, []byte(bodyA), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgA, secA, err := conf.Load(yamlA, nil)
	if err != nil {
		t.Fatalf("conf.Load A: %v", err)
	}
	optsA, err := configuredPlatform(cfgA, secA)
	if err != nil {
		t.Fatalf("configuredPlatform A: %v", err)
	}
	wantA := filepath.Join(stageA, wire.ObjectStoreCacheSubdir)
	if optsA.Delivery.ObjectStoreCacheRoot != wantA {
		t.Fatalf("optsA.Delivery.ObjectStoreCacheRoot=%q, want %q", optsA.Delivery.ObjectStoreCacheRoot, wantA)
	}
	derivedDefault, err := artifact.DeriveObjectStoreCachePath(optsDefaultFirst.Delivery, "main", "store-default")
	if err != nil {
		t.Fatalf("derive default after explicit switch: %v", err)
	}
	if want := filepath.Join(wantDefaultRoot, "main", "store-default"); derivedDefault != want {
		t.Fatalf("unconfigured instance hijacked after explicit config: got %q, want %q", derivedDefault, want)
	}

	// 3. Different instance with HIOPS_SOFTWARE_STAGE_DIR override derives isolated root under stageB.
	cfgB, secB, err := conf.Load(yamlA, []string{"HIOPS_SOFTWARE_STAGE_DIR=" + stageB})
	if err != nil {
		t.Fatalf("conf.Load B: %v", err)
	}
	optsB, err := configuredPlatform(cfgB, secB)
	if err != nil {
		t.Fatalf("configuredPlatform B: %v", err)
	}
	wantB := filepath.Join(stageB, wire.ObjectStoreCacheSubdir)
	if optsB.Delivery.ObjectStoreCacheRoot != wantB || optsB.Delivery.ObjectStoreCacheRoot == optsA.Delivery.ObjectStoreCacheRoot {
		t.Fatalf("optsB.Delivery.ObjectStoreCacheRoot=%q, want %q (distinct from %q)", optsB.Delivery.ObjectStoreCacheRoot, wantB, optsA.Delivery.ObjectStoreCacheRoot)
	}

	// 4. Switching back from explicit stageB to unset stage_dir pins the default
	//    root while keeping optsB isolated under stageB.
	cfgEmptyAfter, secEmptyAfter, err := conf.Load(yamlEmpty, nil)
	if err != nil {
		t.Fatalf("conf.Load empty after explicit: %v", err)
	}
	optsDefaultAfter, err := configuredPlatform(cfgEmptyAfter, secEmptyAfter)
	if err != nil {
		t.Fatalf("configuredPlatform empty after explicit: %v", err)
	}
	if optsDefaultAfter.Delivery.ObjectStoreCacheRoot != wantDefaultRoot {
		t.Fatalf("optsDefaultAfter.Delivery.ObjectStoreCacheRoot=%q, want %q", optsDefaultAfter.Delivery.ObjectStoreCacheRoot, wantDefaultRoot)
	}
	derivedB, err := artifact.DeriveObjectStoreCachePath(optsB.Delivery, "main", "store-b")
	if err != nil {
		t.Fatalf("derive stageB after switching back to unset: %v", err)
	}
	if want := filepath.Join(wantB, "main", "store-b"); derivedB != want {
		t.Fatalf("explicit instance hijacked after unset switch: got %q, want %q", derivedB, want)
	}

	// 5. Invalid stage_dir values that clean to filesystem root ("/", "/tmp/..", etc.)
	//    or relative paths must never yield "/object-store-cache" and must be rejected.
	for _, badStage := range []string{"/", "/tmp/..", "///", "/a/b/../..", "relative/stage"} {
		cfgBad, secBad, err := conf.Load(yamlEmpty, []string{"HIOPS_SOFTWARE_STAGE_DIR=" + badStage})
		if err != nil {
			t.Fatalf("conf.Load bad stage %q: %v", badStage, err)
		}
		optsBad, err := configuredPlatform(cfgBad, secBad)
		if err != nil {
			t.Fatalf("configuredPlatform bad stage %q: %v", badStage, err)
		}
		if optsBad.Delivery.ObjectStoreCacheRoot == filepath.Join(string(filepath.Separator), wire.ObjectStoreCacheSubdir) {
			t.Fatalf("bad stage %q unexpectedly produced %q", badStage, optsBad.Delivery.ObjectStoreCacheRoot)
		}
		if got, err := artifact.DeriveObjectStoreCachePath(optsBad.Delivery, "main", "sample"); err == nil {
			t.Fatalf("expected bad stage %q to be rejected, got %q", badStage, got)
		}
	}
}
