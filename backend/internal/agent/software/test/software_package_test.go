package software_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func softwareTestELF(t *testing.T) []byte {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("requires supported Linux architecture")
	}
	file, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSoftwarePackageExecutable(t *testing.T) {
	contents := softwareTestELF(t)
	stage := t.TempDir()
	payload := filepath.Join(stage, "payload")
	if err := os.WriteFile(payload, contents, 0600); err != nil {
		t.Fatal(err)
	}
	policy := &software.SoftwarePackagePolicy{Format: software.SoftwareExecutable}
	if err := software.StageSoftwarePackage(t.Context(), stage, policy); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(stage, "software", "program")
	if output, err := exec.Command(program, "-test.run=^$").CombinedOutput(); err != nil {
		t.Fatalf("installed executable did not start: %s: %v", output, err)
	}
	if err := software.VerifySoftwarePackage(stage, policy); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("changed"), 0555); err != nil {
		t.Fatal(err)
	}
	if err := software.VerifySoftwarePackage(stage, policy); !errors.Is(err, software.ErrSoftwareTree) {
		t.Fatal("a changed executable passed recovery validation")
	}
}

type softwareFixtureTarEntry struct {
	path, target string
	kind         byte
	content      []byte
}

func softwareFixtureArchive(t *testing.T, entries []softwareFixtureTarEntry) []byte {
	t.Helper()
	var raw bytes.Buffer
	z := gzip.NewWriter(&raw)
	archive := tar.NewWriter(z)
	for _, entry := range entries {
		h := &tar.Header{Name: entry.path, Typeflag: entry.kind, Linkname: entry.target, Mode: 0755, Size: int64(len(entry.content))}
		if err := archive.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(entry.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

func TestSoftwarePackageElasticTarSecureExtraction(t *testing.T) {
	elastic := softwareTestELF(t)
	const root = "elasticsearch-8.17.0/"
	normal := []softwareFixtureTarEntry{
		{path: root + "bin/elasticsearch", kind: tar.TypeReg, content: []byte("#!/bin/sh\nexit 0\n")},
		{path: root + "jdk/bin/java", kind: tar.TypeReg, content: elastic},
		{path: root + "jdk/lib/fixture", kind: tar.TypeReg, content: []byte("fixture")},
		{path: root + "jdk/bin/linked", target: "../lib/fixture", kind: tar.TypeSymlink},
	}
	for _, test := range []struct {
		name      string
		extra     *softwareFixtureTarEntry
		badDigest bool
	}{
		{"valid", nil, false},
		{"wrong digest", nil, true},
		{"escape", &softwareFixtureTarEntry{path: root + "../file", kind: tar.TypeReg}, false},
		{"absolute link", &softwareFixtureTarEntry{path: root + "new", target: "/etc/passwd", kind: tar.TypeSymlink}, false},
		{"recursive link", &softwareFixtureTarEntry{path: root + "new", target: "new", kind: tar.TypeSymlink}, false},
		{"hard link", &softwareFixtureTarEntry{path: root + "new", target: root + "bin/elasticsearch", kind: tar.TypeLink}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := append([]softwareFixtureTarEntry(nil), normal...)
			if test.extra != nil {
				files = append(files, *test.extra)
			}
			data := softwareFixtureArchive(t, files)
			digest := sha512.Sum512(data)
			if test.badDigest {
				digest[0] ^= 0xff
			}
			hexDigest := hex.EncodeToString(digest[:])
			cache, stage := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(cache, hexDigest+".tar.gz"), data, 0600); err != nil {
				t.Fatal(err)
			}
			manifest, _ := json.Marshal(agentproto.SoftwareManifest{Kind: "elasticsearch", Version: "8.17.0", SHA512: hexDigest})
			if test.name == "valid" {
				manifest = append(manifest, bytes.Repeat([]byte("\r\n\t "), 1<<20)...)
			}
			if err := os.WriteFile(filepath.Join(stage, "payload"), manifest, 0600); err != nil {
				t.Fatal(err)
			}
			policy := &software.SoftwarePackagePolicy{Format: software.SoftwareElasticTar, CacheDir: cache}
			err := software.StageSoftwarePackage(context.Background(), stage, policy)
			if test.name != "valid" {
				if err == nil {
					t.Fatal("accepted an invalid offline archive")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := software.VerifySoftwarePackage(stage, policy); err != nil {
				t.Fatal(err)
			}
			if value, err := os.ReadFile(filepath.Join(stage, "software/jdk/bin/linked")); err != nil || string(value) != "fixture" {
				t.Fatal("safe internal link was not preserved", err)
			}
		})
	}
}

func TestSoftwareSystemdScope(t *testing.T) {
	system, env, err := software.SystemdLaunchEnvironment(func(string) string { return "" })
	if err != nil || system != "--system" || len(env) != 3 {
		t.Fatal("system-wide default changed", err)
	}
	settings := map[string]string{
		"HIOPS_AGENT_SYSTEMD_SCOPE": "user", "XDG_RUNTIME_DIR": "/run/user/1234",
		"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1234/bus", "LD_PRELOAD": "fixture",
	}
	getenv := func(key string) string { return settings[key] }
	scope, env, err := software.SystemdLaunchEnvironment(getenv)
	if err != nil || scope != "--user" || len(env) != 5 || env[4] != "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1234/bus" {
		t.Fatal("user-scoped systemctl did not receive the restricted environment", err)
	}
	called := false
	unit := software.NewSystemdControllerForTest(scope, func(_ context.Context, args ...string) ([]byte, error) {
		called = true
		if len(args) != 6 || args[0] != "--user" || args[3] != "restart" || args[5] != "fixture.service" {
			t.Fatal("unexpected systemctl invocation")
		}
		return nil, nil
	})
	if err := unit.Restart(t.Context(), "fixture.service"); err != nil || !called {
		t.Fatal("registered user unit was not invoked", err)
	}
	settings["DBUS_SESSION_BUS_ADDRESS"] = "tcp:host=fixture"
	if _, _, err := software.SystemdLaunchEnvironment(getenv); err == nil {
		t.Fatal("accepted an external systemd bus")
	}
}

func TestSoftwareTaskMatchesRegisteredPolicy(t *testing.T) {
	const app = "fixture"
	registered := software.ServicePolicy{Application: app, Unit: "fixture.service",
		Package: &software.SoftwarePackagePolicy{Format: software.SoftwareExecutable}}
	node := software.NewManagerForTest(transport.Options{}, "", nil, map[string]software.ServicePolicy{app: registered}, nil, nil)
	old := &agentproto.ReleaseWork{Application: app}
	if policy, err := node.SoftwarePolicyFor(old); policy != nil || err != nil {
		t.Fatal("legacy release enabled software package processing", err)
	}
	for _, w := range []agentproto.ReleaseWork{
		{Application: "other", PackageFormat: software.SoftwareExecutable},
		{Application: app, PackageFormat: software.SoftwareElasticTar},
		{Application: app, PackageFormat: "unregistered"},
	} {
		if _, err := node.Stage(t.Context(), &w); !errors.Is(err, software.ErrSoftwarePolicy) {
			t.Fatal("mismatched task passed the stage policy gate", err)
		}
		if err := node.Install(t.Context(), &w, "otherwise-valid-stage"); !errors.Is(err, software.ErrSoftwarePolicy) {
			t.Fatal("mismatched task passed the install policy gate", err)
		}
	}
	current := &agentproto.ReleaseWork{Application: app, PackageFormat: software.SoftwareExecutable}
	if policy, err := node.SoftwarePolicyFor(current); policy != registered.Package || err != nil {
		t.Fatal("matching software policy was rejected", err)
	}
}
