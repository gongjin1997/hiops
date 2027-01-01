package upgrade_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/upgrade"
)

func buildTestArchive(t *testing.T, entryName string, binary []byte) ([]byte, string, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{
		Name: entryName,
		Mode: 0755,
		Size: int64(len(binary)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(binary); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	archiveBytes := buf.Bytes()
	archiveSum := sha256.Sum256(archiveBytes)
	binSum := sha256.Sum256(binary)
	return archiveBytes, hex.EncodeToString(archiveSum[:]), hex.EncodeToString(binSum[:])
}

func TestUpgraderAcceptsVersionedArchive(t *testing.T) {
	payload := []byte("#!/bin/sh\necho hiops-release-fixture\n")
	archiveBytes, bundleDigest, binDigest := buildTestArchive(t, upgrade.ArchiveBinaryPath, payload)

	const version = "0.9.0.1"
	drop := t.TempDir()
	if err := os.WriteFile(filepath.Join(drop, upgrade.VersionedArchiveName(version)), archiveBytes, 0600); err != nil {
		t.Fatal(err)
	}
	rel := upgrade.Release{
		Version:       version,
		SchemaVersion: 99,
		BundleDigest:  bundleDigest,
		BinaryDigest:  binDigest,
	}
	manifest, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(drop, upgrade.ManifestName), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	src := upgrade.Source{Directory: drop, TrustedDigest: bundleDigest}
	got, err := src.Candidate()
	if err != nil {
		t.Fatalf("Candidate rejected valid %s archive: %v", upgrade.VersionedArchiveName(version), err)
	}
	if got != rel {
		t.Fatalf("Candidate mismatch: got=%+v want=%+v", got, rel)
	}
	staged, err := os.CreateTemp(t.TempDir(), "staged-*")
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	if err := src.StageBinary(got, staged); err != nil {
		t.Fatalf("StageBinary failed: %v", err)
	}
	extracted, err := os.ReadFile(staged.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(extracted, payload) {
		t.Fatalf("extracted binary mismatch: got %q want %q", extracted, payload)
	}
}

func TestUpgraderRejectsWrongBinaryPathAndTamperedArchive(t *testing.T) {
	payload := []byte("hiops-binary-fixture")
	wrongArchive, wrongDigest, binDigest := buildTestArchive(t, "other/bin/other", payload)
	drop := t.TempDir()
	if err := os.WriteFile(filepath.Join(drop, upgrade.VersionedArchiveName("1.0.0.0")), wrongArchive, 0600); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(upgrade.Release{
		Version:       "1.0.0.0",
		SchemaVersion: 99,
		BundleDigest:  wrongDigest,
		BinaryDigest:  binDigest,
	})
	if err := os.WriteFile(filepath.Join(drop, upgrade.ManifestName), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	src := upgrade.Source{Directory: drop, TrustedDigest: wrongDigest}
	if _, err := src.Candidate(); err == nil {
		t.Fatal("expected Candidate to reject archive missing hiops/bin/hiops")
	}

	goodArchive, goodDigest, goodBinDigest := buildTestArchive(t, upgrade.ArchiveBinaryPath, payload)
	drop2 := t.TempDir()
	tampered := append(append([]byte(nil), goodArchive...), []byte("tampered")...)
	if err := os.WriteFile(filepath.Join(drop2, upgrade.VersionedArchiveName("1.0.0.1")), tampered, 0600); err != nil {
		t.Fatal(err)
	}
	manifest2, _ := json.Marshal(upgrade.Release{
		Version:       "1.0.0.1",
		SchemaVersion: 99,
		BundleDigest:  goodDigest,
		BinaryDigest:  goodBinDigest,
	})
	if err := os.WriteFile(filepath.Join(drop2, upgrade.ManifestName), manifest2, 0600); err != nil {
		t.Fatal(err)
	}
	src2 := upgrade.Source{Directory: drop2, TrustedDigest: goodDigest}
	if _, err := src2.Candidate(); err == nil {
		t.Fatal("expected Candidate to reject tampered archive")
	}
}

func TestUpgraderNoArchiveOrEntrySizeGate(t *testing.T) {
	// Stream real tar data beyond the historical 96 MiB entry and 512 MiB
	// expanded bundle. The optional run exercises a >256 MiB on-disk bundle.
	const version = "1.0.0.2"
	dir := t.TempDir()
	filename := filepath.Join(dir, upgrade.VersionedArchiveName(version))
	f, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	level := gzip.BestSpeed
	if os.Getenv("HIOPS_TEST_LARGE_FILE") == "1" {
		level = gzip.NoCompression
	}
	content, program := sha256.New(), sha256.New()
	gz, err := gzip.NewWriterLevel(io.MultiWriter(f, content), level)
	if err != nil {
		t.Fatal(err)
	}
	tarout := tar.NewWriter(gz)
	buf := make([]byte, 1<<20)
	const mb = 97
	for _, file := range []struct {
		name  string
		count int
	}{{"hiops/cache", 416}, {upgrade.ArchiveBinaryPath, mb}} {
		if err = tarout.WriteHeader(&tar.Header{Name: file.name, Mode: 0755, Size: int64(file.count) << 20}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < file.count; i++ {
			buf[0] = byte(i)
			if _, err = tarout.Write(buf); err != nil {
				t.Fatal(err)
			}
			if file.name == upgrade.ArchiveBinaryPath {
				program.Write(buf)
			}
		}
	}
	for _, w := range []io.Closer{tarout, gz, f} {
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	rel := upgrade.Release{Version: version, SchemaVersion: 1, BundleDigest: hex.EncodeToString(content.Sum(nil)), BinaryDigest: hex.EncodeToString(program.Sum(nil))}
	meta, _ := json.Marshal(rel)
	m := filepath.Join(dir, upgrade.ManifestName)
	if err = os.WriteFile(m, append([]byte(strings.Repeat(" ", 9000)), meta...), 0600); err != nil {
		t.Fatal(err)
	}
	src := upgrade.Source{Directory: dir, TrustedDigest: rel.BundleDigest}
	if got, err := src.Candidate(); err != nil || got != rel {
		t.Fatal("large candidate", err)
	}
	tmp, err := os.CreateTemp(dir, "program")
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	if err = src.StageBinary(rel, tmp); err != nil {
		t.Fatal(err)
	}
	if info, err := tmp.Stat(); err != nil || info.Size() != mb<<20 {
		t.Fatal("incomplete program", err)
	}
	if stat, err := os.Stat(filename); err == nil {
		t.Logf("archive=%d entry=%d", stat.Size(), mb<<20)
	}
	if err = os.WriteFile(m, append(meta, []byte("{}")...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Candidate(); err == nil {
		t.Fatal("accepted trailing manifest")
	}
}
