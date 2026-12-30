package sampleproduct

import (
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/version"
)

// SeedManifestProposal 为已采用或已忽略等场景准备独立提议。
func SeedManifestProposal(t *testing.T, h *ClusterHarness, env, service, versionID, release, content, actor string) k8s.ManifestRevision {
	t.Helper()
	ctx := t.Context()
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	files := []version.ManifestBaseline{{ServiceName: service, VersionID: versionID, Version: release, Content: content}}
	if _, err := k8s.AddProposalsTx(ctx, tx, env, files, actor); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND service_name=$2 AND source_version_id=$3 AND content=$4 AND status='pending'`, env, service, versionID, content).Scan(&id); err != nil {
		t.Fatal(err)
	}
	rev, err := k8s.GetRevisionByID(ctx, tx, env, service, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return rev
}
