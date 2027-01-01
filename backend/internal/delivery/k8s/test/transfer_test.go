package k8s_test

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/delivery/k8s"
	"hiops/internal/testkit/sampleproduct"
)

func TestManifestTransferMinIOPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCatalogService(t, h, "v", "web", "container")
	h.UseArtifactMinIO()
	const product = "preview-product"
	base := sampleproduct.SeedManifestProposal(t, h, h.EnvID, "web", "v", "1", manifestV1, "fixture")
	path := "/api/v1/environments/" + h.EnvID + "/k8s/manifests/" + product + "/web/revisions"
	raw := manifestV1 + "\n#" + strings.Repeat("media", 2*artifact.BlockBytes/5+17) + "\n# 部署\n"
	id := h.UploadManifest(raw)
	var saved k8s.ManifestRevision
	h.API("POST", path, k8s.SaveManifestRevisionRequest{BaseRevisionID: base.ID, UploadID: id}, 201, &saved)
	if saved.Size != int64(len(raw)) || saved.ContentSHA256 != sampleproduct.Checksum(raw) || saved.Content != "" {
		t.Fatal("incorrect saved revision metadata")
	}
	var count int
	if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_k8s_manifest_revisions r
 JOIN artifact_files f ON f.id=r.file_id AND f.scope=r.file_scope
 JOIN artifact_parts p ON p.file_id=f.id JOIN artifact_blocks b ON (p.scope,p.target,p.sha256)=(b.scope,b.target,b.sha256)
 WHERE f.wrapped_key IS NOT NULL AND f.scope=$1 AND f.id=$2 AND r.id=$3 AND b.body IS NULL AND b.version_id IS NOT NULL
 AND p.plain_sha256<>p.sha256`, h.EnvID, id, saved.ID).Scan(&count); err != nil || count != 3 {
		t.Fatal("expected three encrypted remote parts", count, err)
	}
	r, body := doJSON(t, h, "GET", path, nil)
	if r.StatusCode != 200 || bytes.Contains(body, []byte(`"content"`)) || len(body) > 4096 {
		t.Fatal("history should read only metadata", r.StatusCode, len(body))
	}
	full := path + "/" + saved.ID + "/content"
	begin := artifact.BlockBytes - 15
	response := h.DoRaw("GET", full, nil, map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", begin, begin+51)})
	part, err := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 206 || err != nil || string(part) != raw[begin:begin+52] {
		t.Fatal("range across MinIO blocks", response.StatusCode, len(part), err)
	}
	loaded := readPlanRevision(t, h, h.EnvID, product, "web")
	if loaded.ID != saved.ID || loaded.Content != raw || loaded.Digest != saved.ContentSHA256 {
		t.Fatal("plan did not load the pinned content")
	}
	h.API("POST", path+"/"+base.ID+"/adopt", nil, 200, nil)
	r, body = doJSON(t, h, "GET", full, nil)
	if r.StatusCode != 200 || string(body) != raw {
		t.Fatal("historical content changed after adopting baseline", r.StatusCode, len(body))
	}
	if readPlanRevision(t, h, h.EnvID, product, "web").Content != manifestV1 {
		t.Fatal("baseline could not be reused")
	}
	t.Logf("bytes=%d encrypted blocks=%d, history, range, plan and re-adopt checked", len(raw), count)
}
