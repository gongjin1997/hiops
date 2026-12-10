package upgrade_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hiops/internal/upgrade"
	"os"
	"path/filepath"
	"testing"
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

func TestUpgraderAcceptsNewVersionedAndDefaultArchive(t *testing.T) {
	payload := []byte("#!/bin/sh\necho hiops-release-fixture\n")
	archiveBytes, bundleDigest, binDigest := buildTestArchive(t, upgrade.ArchiveBinaryPath, payload)

	for _, tc := range []struct {
		name     string
		version  string
		filename string
	}{
		{name: "versioned", version: "0.9.0.1", filename: upgrade.VersionedArchiveName("0.9.0.1")},
		{name: "default", version: "0.9.0.2", filename: upgrade.ArchiveName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drop := t.TempDir()
			if err := os.WriteFile(filepath.Join(drop, tc.filename), archiveBytes, 0600); err != nil {
				t.Fatal(err)
			}
			rel := upgrade.Release{
				Version:       tc.version,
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
				t.Fatalf("Candidate rejected valid %s archive: %v", tc.filename, err)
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
		})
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
