package sampleproduct

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func (h *ClusterHarness) UploadManifest(content string) string {
	h.T.Helper()
	return h.upload("/k8s/manifests/uploads", []byte(content))
}

func manifestProduct(t *testing.T, h *ClusterHarness, versionID string) string {
	t.Helper()
	var product string
	if err := h.DB.QueryRowContext(t.Context(), `SELECT product FROM delivery_product_versions WHERE id=$1`, versionID).Scan(&product); err != nil {
		t.Fatal(err)
	}
	return product
}

// SeedManifestProposal 为已采用或已忽略等场景准备独立提议。
func SeedManifestProposal(t *testing.T, h *ClusterHarness, env, service, versionID, release, content, actor string) k8s.ManifestRevision {
	t.Helper()
	ctx := t.Context()
	product := manifestProduct(t, h, versionID)
	file := testkit.ManifestFile(t, h.DB, CredentialKey, content)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	files := []version.ManifestBaseline{{ServiceName: service, VersionID: versionID, Version: release, FileID: file.ID, SHA256: file.SHA256}}
	if _, err := k8s.AddProposalsTx(ctx, tx, env, product, files, actor, CredentialKey); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND service_name=$2 AND source_version_id=$3 AND (SELECT sha256 FROM artifact_files WHERE id=file_id)=$4 AND status='pending'`, env, service, versionID, file.SHA256).Scan(&id); err != nil {
		t.Fatal(err)
	}
	rev, err := k8s.GetRevisionByID(ctx, tx, env, product, service, id, CredentialKey)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Content != content {
		t.Fatal("unexpected revision contents")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if rev.ContentSHA256 != Checksum(content) {
		t.Fatal("unexpected revision digest")
	}
	return rev
}

// SeedActiveManifest 通过提议和采用两个业务动作准备当前清单。
func SeedActiveManifest(t *testing.T, h *ClusterHarness, env, service, versionID, release, content string) k8s.ManifestRevision {
	t.Helper()
	ctx := t.Context()
	revs, err := k8s.ListServiceRevisions(ctx, h.DB, env, manifestProduct(t, h, versionID), service)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	for _, r := range revs {
		if r.SourceVersionID == versionID && r.ContentSHA256 == Checksum(content) {
			if r.Status == k8s.RevisionStatusActive {
				return r
			}
			id = r.ID
			break
		}
	}
	if id == "" {
		id = SeedManifestProposal(t, h, env, service, versionID, release, content, "tester").ID
	}
	rev, err := k8s.DecideRevision(ctx, h.DB, env, manifestProduct(t, h, versionID), service, id, k8s.RevisionStatusActive, httpx.Actor{ID: "tester"}, CredentialKey)
	if err != nil {
		t.Fatal(err)
	}
	if rev.ContentSHA256 != Checksum(content) {
		t.Fatal("unexpected revision digest")
	}
	return rev
}

// WriteManifest 用同一份相对路径写入清单和它引用的文件。
func WriteManifest(t *testing.T, rootDir, relDir string, manifest map[string]any, files map[string]string) string {
	t.Helper()
	base := WriteKitFiles(t, rootDir, relDir, files)
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	mPath := filepath.Join(base, "manifest-v2.json")
	if err := os.WriteFile(mPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(filepath.Join(relDir, "manifest-v2.json"))
}

// WriteKitFiles 写入目录引入和显式清单共用的交付源文件，返回版本目录。
func WriteKitFiles(t *testing.T, rootDir, relDir string, files map[string]string) string {
	t.Helper()
	base := filepath.Join(rootDir, filepath.FromSlash(relDir))
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		full := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return base
}
