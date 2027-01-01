package k8s_test

import (
	"sync"

	"hiops/internal/delivery/k8s"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
	"net/http"
	"testing"
)

func TestManifestDecisionAuditPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	seedCatalogService(t, h, "container", "web", "container")
	path := "/api/v1/environments/" + h.EnvID + "/k8s/manifests/preview-product/web/revisions"
	seed := sampleproduct.SeedManifestProposal(t, h, h.EnvID, "web", "container", "container", manifestV1+"\n# original", "actor")
	body := k8s.SaveManifestRevisionRequest{BaseRevisionID: seed.ID, UploadID: h.UploadManifest(manifestV1)}
	var first k8s.ManifestRevision
	h.API("POST", path, body, http.StatusCreated, &first)
	body = k8s.SaveManifestRevisionRequest{BaseRevisionID: first.ID, UploadID: h.UploadManifest(manifestV1 + "\n# next")}
	propose := func(label string) string {
		t.Helper()
		rev := sampleproduct.SeedManifestProposal(t, h, h.EnvID, "web", "container", "container", manifestV1+"\n# "+label, "actor")
		return rev.ID
	}
	adopt, ignore := propose("one"), propose("two")
	restore := testkit.SkipWrite(t, h.DB, "INSERT", "audit_env_events", "NEW.action LIKE 'k8s.manifest.%'")
	for _, tc := range []struct {
		suffix string
		input  any
	}{{"", body}, {"/" + adopt + "/adopt", nil}, {"/" + ignore + "/ignore", nil}} {
		resp, _ := doJSON(t, h, http.MethodPost, path+tc.suffix, tc.input)
		if resp.StatusCode != 500 {
			t.Errorf("suppressed audit %q: HTTP %d, want 500", tc.suffix, resp.StatusCode)
		}
	}
	check := func(size, pending int, active string) {
		t.Helper()
		items, err := k8s.ListEnvManifests(ctx, h.DB, h.EnvID)
		if err != nil || len(items) != 1 || items[0].ActiveID != active || items[0].PendingCount != pending {
			t.Fatalf("unexpected state after decision: services=%d err=%v", len(items), err)
		}
		history, err := k8s.ListServiceRevisions(ctx, h.DB, h.EnvID, items[0].Product, items[0].ServiceName)
		if err != nil || len(history) != size {
			t.Fatalf("history=%d want %d err=%v", len(history), size, err)
		}
	}
	check(4, 2, first.ID)
	restore()
	h.API("POST", path+"/"+adopt+"/adopt", nil, http.StatusOK, nil)
	h.API("POST", path+"/"+ignore+"/ignore", nil, http.StatusOK, nil)
	check(4, 0, adopt)
	h.API("POST", path+"/"+adopt+"/ignore", nil, http.StatusConflict, nil)
	h.API("POST", path+"/missing/adopt", nil, http.StatusNotFound, nil)
	h.API("POST", path+"/missing/ignore", nil, http.StatusNotFound, nil)
	body.BaseRevisionID = adopt
	var saved k8s.ManifestRevision
	h.API("POST", path, body, http.StatusCreated, &saved)
	check(5, 0, saved.ID)
	var total, saves, decisions int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*),
 count(*) FILTER (WHERE action='k8s.manifest.save' AND resource_id IN ($2,$3)),
 count(*) FILTER (WHERE action='k8s.manifest.adopt' AND resource_id=$4 OR action='k8s.manifest.ignore' AND resource_id=$5)
 FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'k8s.manifest.%' AND actor_id<>'' AND actor_name<>'' AND resource_type='k8s_manifest'`, h.EnvID, first.ID, saved.ID, adopt, ignore).Scan(&total, &saves, &decisions); err != nil || total != 4 || saves != 2 || decisions != 2 {
		t.Fatalf("audits=%d saves=%d decisions=%d err=%v", total, saves, decisions, err)
	}
}

func TestManifestEditConflictPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCatalogService(t, h, "v1", "web", "container")
	seedCatalogService(t, h, "v2", "web", "container")
	seedCatalogService(t, h, "api", "api", "container")
	path := "/api/v1/environments/" + h.EnvID + "/k8s/manifests/preview-product/web/revisions"
	proposal := func(v string) k8s.ManifestRevision {
		t.Helper()
		return sampleproduct.SeedManifestProposal(t, h, h.EnvID, "web", v, v, manifestV1+"# "+v+"\n", "actor")
	}
	body := k8s.SaveManifestRevisionRequest{UploadID: h.UploadManifest(manifestV1)}
	requirePreviewField(t, h, path, body, "baseRevisionId")
	body.BaseRevisionID = "missing"
	h.API("POST", path, body, http.StatusConflict, nil)
	first := proposal("v1")
	second := proposal("v2")
	wrong := sampleproduct.SeedManifestProposal(t, h, h.EnvID, "api", "api", "api", manifestV1, "actor")
	other := sampleproduct.SeedManifestProposal(t, h, "main", "web", "v1", "v1", manifestV1, "actor")
	for _, base := range []string{first.ID, wrong.ID, other.ID} {
		body.BaseRevisionID = base
		h.API("POST", path, body, http.StatusConflict, nil)
	}
	body.BaseRevisionID = second.ID
	body.UploadID = h.UploadManifest(second.Content)
	requirePreviewField(t, h, path, body, "uploadId")
	var wg sync.WaitGroup
	start := make(chan struct{})
	codes := make(chan int, 2)
	for _, label := range []string{"A", "B"} {
		wg.Go(func() {
			<-start
			req := k8s.SaveManifestRevisionRequest{BaseRevisionID: second.ID, UploadID: h.UploadManifest(manifestV1 + "# " + label)}
			r := h.DoRaw("POST", path, req, nil)
			r.Body.Close()
			codes <- r.StatusCode
		})
	}
	close(start)
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for code := range codes {
		got[code]++
	}
	if got[201] != 1 || got[409] != 1 {
		t.Fatalf("concurrent saves: %v", got)
	}
	history, err := k8s.ListServiceRevisions(t.Context(), h.DB, h.EnvID, "preview-product", "web")
	if err != nil || len(history) != 3 {
		t.Fatalf("history=%d err=%v", len(history), err)
	}
	current := history[0]
	if current.Status != "active" || current.SourceKind != "manual" || current.SourceVersionID != "v2" || current.SourceVersion != "v2" ||
		history[1].ID != second.ID || history[1].Status != "ignored" || history[2].ID != first.ID || history[2].Status != "pending" {
		t.Fatal("edit did not preserve its origin or changed the wrong proposal")
	}
	body.BaseRevisionID = first.ID
	h.API("POST", path, body, http.StatusConflict, nil)
	body.BaseRevisionID = current.ID
	loaded, err := k8s.GetRevisionByID(t.Context(), h.DB, h.EnvID, current.Product, current.ServiceName, current.ID, sampleproduct.CredentialKey)
	if err != nil {
		t.Fatal(err)
	}
	body.UploadID = h.UploadManifest(loaded.Content)
	requirePreviewField(t, h, path, body, "uploadId")
	body.UploadID = h.UploadManifest(manifestV1)
	var next k8s.ManifestRevision
	h.API("POST", path, body, http.StatusCreated, &next)
	if next.SourceVersionID != "v2" || next.Revision != 4 {
		t.Fatalf("next source=%q revision=%d", next.SourceVersionID, next.Revision)
	}
	// One sealed upload cannot be published twice. A new upload against
	// the previous revision must also be rejected by the optimistic lock.
	h.API("POST", path, body, http.StatusConflict, nil)
	body.UploadID = h.UploadManifest(manifestV1 + "# stale")
	h.API("POST", path, body, http.StatusConflict, nil)
}
