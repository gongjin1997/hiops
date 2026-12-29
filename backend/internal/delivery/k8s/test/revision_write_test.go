package k8s_test

import (
	"hiops/internal/delivery/k8s"
	"hiops/internal/testkit/sampleproduct"
	"net/http"
	"testing"
)

func TestManifestDecisionAuditPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	seedCatalogService(t, h, "container", "web", "container")
	path := "/api/v1/environments/" + h.EnvID + "/k8s/manifests/web/revisions"
	body := map[string]string{"content": manifestV1}
	var first k8s.ManifestRevision
	h.API("POST", path, body, http.StatusCreated, &first)
	propose := func(label string) string {
		t.Helper()
		rev, created, err := k8s.CreateVersionProposal(ctx, h.DB, h.EnvID, "web", label, label, manifestV1+"\n# "+label, "actor")
		if err != nil || !created {
			t.Fatalf("%s proposal: created=%v err=%v", label, created, err)
		}
		return rev.ID
	}
	adopt, ignore := propose("one"), propose("two")
	exec := func(q string) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE FUNCTION omit_manifest_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER omit_manifest_audit BEFORE INSERT ON audit_env_events FOR EACH ROW
 WHEN (NEW.action LIKE 'k8s.manifest.%') EXECUTE FUNCTION omit_manifest_audit()`)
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
		history, err := k8s.ListServiceRevisions(ctx, h.DB, h.EnvID, items[0].ServiceName)
		if err != nil || len(history) != size {
			t.Fatalf("history=%d want %d err=%v", len(history), size, err)
		}
	}
	check(3, 2, first.ID)
	exec("DROP TRIGGER omit_manifest_audit ON audit_env_events")
	h.API("POST", path+"/"+adopt+"/adopt", nil, http.StatusOK, nil)
	h.API("POST", path+"/"+ignore+"/ignore", nil, http.StatusOK, nil)
	check(3, 0, adopt)
	h.API("POST", path+"/"+adopt+"/ignore", nil, http.StatusConflict, nil)
	h.API("POST", path+"/missing/adopt", nil, http.StatusNotFound, nil)
	h.API("POST", path+"/missing/ignore", nil, http.StatusNotFound, nil)
	var saved k8s.ManifestRevision
	h.API("POST", path, body, http.StatusCreated, &saved)
	check(4, 0, saved.ID)
	var total, saves, decisions int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*),
 count(*) FILTER (WHERE action='k8s.manifest.save' AND resource_id IN ($2,$3)),
 count(*) FILTER (WHERE action='k8s.manifest.adopt' AND resource_id=$4 OR action='k8s.manifest.ignore' AND resource_id=$5)
 FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'k8s.manifest.%' AND actor_id<>'' AND actor_name<>'' AND resource_type='k8s_manifest'`, h.EnvID, first.ID, saved.ID, adopt, ignore).Scan(&total, &saves, &decisions); err != nil || total != 4 || saves != 2 || decisions != 2 {
		t.Fatalf("audits=%d saves=%d decisions=%d err=%v", total, saves, decisions, err)
	}
}
