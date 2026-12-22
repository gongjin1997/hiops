package k8s_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// Preview, plan and execution must render a manifest with the same defaults:
// the start compares the plan's digest with a fresh rendering.
func TestManifestUsesParameterDefaultsPostgres(t *testing.T) {
	cluster := newFakeK8sServer("defaults-token")
	defer cluster.close()
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	base := "/api/v1/environments/" + h.EnvID
	h.API(http.MethodPut, base+"/integrations/k8s_cluster", map[string]any{
		"enabled": true, "config": map[string]any{"apiServer": cluster.srv.URL, "namespace": "defaults"},
		"credentials": map[string]any{"bearerToken": "defaults-token"}}, http.StatusOK, nil)
	const manifest = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: web\ndata:\n  banner: \"${BANNER}\"\n  port: \"${PORT}\"\n"
	rel := writeK8sManifestFixture(t, h.KitRoot, "defaults-k8s/1.0.0", map[string]any{
		"formatVersion": 2, "product": "defaults-k8s", "version": "1.0.0",
		"artifactory": []map[string]any{{"id": "web", "type": "image", "name": "web", "service_name": "web", "version": "1.0.0",
			"path": "/web.yaml", "checksum_sha256": shaHex(manifest), "size": len(manifest)}},
		"services": []map[string]any{{"name": "web", "app": "defaults-k8s", "tier": "M3", "deployMode": "container",
			"artifactRefs": []string{"web"}, "containerManifest": "/web.yaml"}},
		"parameters": []map[string]any{
			{"key": "BANNER", "scope": "environment", "type": "string", "required": true, "defaultValue": "默认横幅"},
			{"key": "PORT", "scope": "service", "service": "web", "type": "int", "required": true, "defaultValue": "8080"},
		},
	}, map[string]string{"/web.yaml": manifest})
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
	h.API(http.MethodPut, base+"/site/plan", map[string]any{"product": "defaults-k8s", "versionId": pv.ID,
		"bindings": []map[string]any{{"serviceName": "web", "replicas": 1}}}, http.StatusOK, nil)
	rev := adoptLatestPendingManifest(t, h, h.EnvID, "web")

	var preview k8s.ManifestPreview
	h.API(http.MethodPost, base+"/k8s/manifests/web/preview", k8s.ManifestPreviewRequest{
		RevisionID: rev.ID, VersionID: pv.ID, ParamsRef: "current"}, http.StatusOK, &preview)
	if !strings.Contains(preview.RedactedContent, "默认横幅") || !strings.Contains(preview.RedactedContent, "8080") {
		t.Fatalf("the preview does not show the defaults: %s", preview.RedactedContent)
	}

	h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, nil)
	var proj workflow.Project
	h.API(http.MethodPost, base+"/delivery/projects", map[string]any{"name": "defaults", "product": "defaults-k8s",
		"scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID}, http.StatusCreated, &proj)
	h.API(http.MethodPost, base+"/delivery/projects/"+proj.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodGet, base+"/delivery/projects/"+proj.ID, nil, http.StatusOK, &proj)
	if len(proj.PlanItems) != 1 || proj.PlanItems[0].PlanIssue != "" || proj.PlanItems[0].RenderDigest != preview.RenderDigest {
		t.Fatalf("plan %+v does not render what the preview showed (%s)", proj.PlanItems, preview.RenderDigest)
	}
	h.API(http.MethodPost, base+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if done := advanceUntilProjectSettled(t, h, h.EnvID, proj.ID, 10*time.Second); done["status"] != workflow.StatusPendingAcceptance {
		t.Fatalf("deployment ended as %v", done["status"])
	}
	obj, ok := cluster.currentObject("ConfigMap", "defaults", "web")
	data, _ := obj["data"].(map[string]any)
	if !ok || data["banner"] != "默认横幅" || data["port"] != "8080" {
		t.Fatalf("the cluster got %v", obj)
	}
}
