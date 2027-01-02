package k8s_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/app"
	"hiops/internal/artifact"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func readPlanRevision(t *testing.T, h *sampleproduct.ClusterHarness, env, product, service string) site.PlanRevision {
	t.Helper()
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	revisions, err := (site.RevisionSelection{Product: product, Services: []string{service}}).Read(t.Context(), tx, env, sampleproduct.CredentialKey)
	if err != nil {
		t.Fatal(err)
	}
	rev, ok := revisions[service]
	if !ok {
		t.Fatalf("missing plan revision for %s", service)
	}
	return rev
}

func seedCatalogService(t *testing.T, h *sampleproduct.ClusterHarness, id, name, mode string) {
	t.Helper()
	_, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_product_versions
 (id,product,version,manifest_sha256) VALUES($1,'preview-product',$1,'fixture')`, id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.DB.ExecContext(t.Context(), `INSERT INTO delivery_version_services
 (id,version_id,service_name,deploy_mode,default_replicas,default_spec)
 VALUES($1,$1,$2,$3,3,'{"cpu":"100m"}')`, id, name, mode)
	if err != nil {
		t.Fatal(err)
	}
}

func requirePreviewField(t *testing.T, h *sampleproduct.ClusterHarness, path string, body any, field string) []byte {
	t.Helper()
	r, b := doJSON(t, h, http.MethodPost, path, body)
	var env struct {
		Error struct {
			Code    string
			Details struct{ Fields []httpx.FieldError }
		}
	}
	if r.StatusCode != 422 || json.Unmarshal(b, &env) != nil || env.Error.Code != httpx.ErrCodeValidationFailed ||
		len(env.Error.Details.Fields) == 0 || env.Error.Details.Fields[0].Field != field || bytes.Contains(b, []byte("renderDigest")) {
		t.Fatalf("expected 422 field %s without digest, HTTP %d, error fields %d", field, r.StatusCode, len(env.Error.Details.Fields))
	}
	return b
}

func TestManifestCatalogPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCatalogService(t, h, "host", "host", "host")
	seedCatalogService(t, h, "local", "local", "container")
	seedCatalogService(t, h, "global", "global", "container")
	seedCatalogService(t, h, "foreign", "foreign", "container")
	if _, err := h.DB.ExecContext(t.Context(), `UPDATE delivery_product_versions SET product='other' WHERE id='foreign';INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)VALUES('missing','preview-product','missing','x')`); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/environments/" + h.EnvID + "/k8s/manifests/preview-product/"
	input := func(svc string) k8s.SaveManifestRevisionRequest {
		t.Helper()
		seed := sampleproduct.SeedManifestProposal(t, h, h.EnvID, svc, svc, svc, manifestV1+"\n# original", "actor")
		return k8s.SaveManifestRevisionRequest{BaseRevisionID: seed.ID, UploadID: h.UploadManifest(manifestV1)}
	}
	for _, svc := range []string{"missing", "host"} {
		requirePreviewField(t, h, base+svc+"/revisions", input(svc), "service")
	}
	h.API("POST", base+"foreign/revisions", input("foreign"), http.StatusConflict, nil)
	for _, svc := range []string{"local", "global"} {
		h.API("POST", base+svc+"/revisions", input(svc), 201, nil)
	}
	var count int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND status='active'`, h.EnvID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("revision count %d err=%v", count, err)
	}
	t.Log("containers accepted, host/foreign/unknown rejected on service; 2 revisions")
}

func TestManifestPreviewContract(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	const path = "/environments/{environment}/k8s/manifests/{product}/{service}"
	for suffix, code := range map[string]string{"/preview": "200", "/revisions": "201"} {
		op, ok := doc.Paths[path+suffix]["post"].(map[string]any)
		if !ok {
			t.Fatal("missing POST", suffix)
		}
		responses, _ := op["responses"].(map[string]any)
		if responses[code] == nil || responses["422"] == nil {
			t.Fatal("wrong status", suffix)
		}
		if suffix == "/preview" {
			b, _ := json.Marshal(op)
			for _, part := range []string{"ManifestPreviewRequest", "ManifestPreview", "config.file:read"} {
				if !bytes.Contains(b, []byte(part)) {
					t.Fatal("missing", part)
				}
			}
		}
	}
}

const previewSource = `apiVersion: apps/v1
kind: Deployment
metadata: {name: local}
spec:
  template:
    spec:
      initContainers: [{name: setup, image: tools/setup:2}]
      containers: [{name: main, image: test.io/team/local:old}]
---
apiVersion: v1
kind: ConfigMap
metadata: {name: params}
data:
  text: "中文 ${BANNER} ${BANNER}"
---
apiVersion: v1
kind: Secret
metadata:
  name: opaque
  annotations: {note: opaque-note-72}
data: {key: dGVzdC1vbmx5}
stringData: {key: opaque-text-72}
---
apiVersion: batch/v1
kind: CronJob
metadata: {name: timer}
spec:
  jobTemplate:
    spec:
      template:
        spec:
          containers: [{name: worker, image: tools/cron:3}]
`

func TestManifestPreviewPostgres(t *testing.T) {
	var calls atomic.Int32
	tripwire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(503) }))
	defer tripwire.Close()
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	ctx := t.Context()
	seedCatalogService(t, h, "v1", "local", "container")
	seedCatalogService(t, h, "v2", "local", "container")
	seedCatalogService(t, h, "v3", "different", "container")
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_product_versions SET product='other' WHERE id='v2'`); err != nil {
		t.Fatal(err)
	}
	owner := artifact.Owner{Actor: "admin", Purpose: "product-version"}
	imageDigest := sampleproduct.Checksum("registry manifest")
	for _, row := range []struct{ id, ref, name, service, version string }{{"image", "image", "local", "local", "1.2"}, {"other-image", "aaa", "local", "other", "8.0"}, {"other-setup", "bbb", "setup", "other", "9.0"}} {
		file, err := (artifact.Store{DB: h.DB}).Stage(ctx, owner, strings.NewReader(row.id))
		if err != nil {
			t.Fatal(err)
		}
		testkit.InTx(t, h.DB, func(tx *sql.Tx) error {
			if _, err := artifact.Publish(ctx, tx, owner, file.ID); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO delivery_version_artifacts
 (id,version_id,artifact_id,artifact_type,name,service_name,artifact_version,rel_path,file_id,image_digest)
 VALUES($1,'v1',$2,'image',$3,$4,$5,$3,$6,$7)`, row.id, row.ref, row.name, row.service, row.version, file.ID, "sha256:"+imageDigest)
			return err
		})
	}
	base := "/api/v1/environments/" + h.EnvID
	route := base + "/k8s/manifests/preview-product/local"
	path := route + "/preview"
	ensureSafe := func(b []byte) {
		t.Helper()
		for _, marker := range []string{"opaque-note-72", "dGVzdC1vbmx5", "opaque-text-72", "fixture-private-input", "private-72"} {
			if bytes.Contains(b, []byte(marker)) {
				t.Fatal("sensitive material in HTTP response")
			}
		}
	}
	seed := sampleproduct.SeedManifestProposal(t, h, h.EnvID, "local", "v1", "v1", manifestV1, "actor")
	r, body := doJSON(t, h, "POST", route+"/revisions", k8s.SaveManifestRevisionRequest{BaseRevisionID: seed.ID, UploadID: h.UploadManifest(previewSource)})
	ensureSafe(body)
	var rev k8s.ManifestRevision
	if r.StatusCode != 201 || json.Unmarshal(body, &rev) != nil || rev.ID == "" || bytes.Contains(body, []byte(`"content"`)) {
		t.Fatal("masked save response", r.StatusCode)
	}
	r, body = doJSON(t, h, "GET", route+"/revisions/"+rev.ID+"/content", nil)
	ensureSafe(body)
	if r.StatusCode != 200 || !bytes.Contains(body, []byte("已脱敏")) {
		t.Fatal("secret not masked", r.StatusCode)
	}
	requirePreviewField(t, h, route+"/revisions", k8s.SaveManifestRevisionRequest{BaseRevisionID: rev.ID, UploadID: h.UploadManifest(string(body))}, "uploadId")
	r, body = doJSON(t, h, "GET", route+"/revisions", nil)
	ensureSafe(body)
	if r.StatusCode != 200 || bytes.Contains(body, []byte(`"content"`)) {
		t.Fatal("content in revision history")
	}
	r, body = doJSON(t, h, "GET", base+"/k8s/manifests", nil)
	ensureSafe(body)
	if r.StatusCode != 200 || bytes.Contains(body, []byte(`"content"`)) || !bytes.Contains(body, []byte(rev.ID)) {
		t.Fatal("service directory must identify the active revision without its content")
	}
	in := k8s.ManifestPreviewRequest{RevisionID: rev.ID, VersionID: "v1", ParamsRef: "current"}
	requirePreviewField(t, h, path, in, "paramsRef")
	h.API("PUT", base+"/integrations/k8s_cluster", map[string]any{
		"enabled": true, "config": map[string]string{"apiServer": tripwire.URL, "namespace": "planned", "imageRegistryHost": "registry.invalid/team"},
		"credentials": map[string]string{"bearerToken": "fixture-private-input"}}, 200, nil)
	calls.Store(0)
	var online map[string]any
	h.API("GET", "/api/v1/openapi.json", nil, 200, &online)
	offlineJSON, err := json.Marshal(app.CollectOpenAPIDocument())
	if err != nil {
		t.Fatal(err)
	}
	var offline map[string]any
	if err = json.Unmarshal(offlineJSON, &offline); err != nil {
		t.Fatal(err)
	}
	const opPath = "/environments/{environment}/k8s/manifests/{product}/{service}/preview"
	if !reflect.DeepEqual(online["paths"].(map[string]any)[opPath], offline["paths"].(map[string]any)[opPath]) {
		t.Fatal("runtime and offline preview contract differ")
	}
	b := requirePreviewField(t, h, path, in, "paramsRef")
	ensureSafe(b)
	var fields struct {
		Error struct {
			Details struct {
				MissingParameters []struct {
					Name         string
					Line, Column int
				}
			}
		}
	}
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	ms := fields.Error.Details.MissingParameters
	if len(ms) != 2 || ms[0].Name != "BANNER" || ms[0].Line != 14 || ms[0].Column != 13 || ms[1].Column != 23 {
		t.Fatalf("wrong locations %+v", ms)
	}
	for _, v := range []string{"v2", "v3", "wrong-format", "missing", ""} {
		invalid := in
		invalid.VersionID = v
		requirePreviewField(t, h, path, invalid, "versionId")
	}
	bad := in
	for _, f := range []struct{ id, env, product string }{
		{"wrong-env", "main", "preview-product"}, {"wrong-product", h.EnvID, "another-product"},
	} {
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status) VALUES($1,$2,$1,$3,'deploy','draft')`, f.id, f.env, f.product); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc)
 VALUES($1,$1,'sample','sealed:unreadable')`, f.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, ref := range []string{"missing", "wrong-env", "wrong-product"} {
		bad.ParamsRef = ref
		requirePreviewField(t, h, path, bad, "paramsRef")
	}
	bad = in
	bad.Namespace = "Bad_NS"
	requirePreviewField(t, h, path, bad, "namespace")
	bad = in
	bad.RevisionID = "missing"
	requirePreviewField(t, h, path, bad, "revisionId")
	requirePreviewField(t, h, base+"/k8s/manifests/preview-product/different/preview", in, "revisionId")
	h.API("POST", path, map[string]any{"revisionId": rev.ID, "versionId": "v1", "params": map[string]any{}}, 400, nil)
	// An applicable default passes parameter validation, so preview must render
	// it too. A protected default is rendered but never included in the reply.
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_version_params
 (id,version_id,scope,service_name,param_key,param_type,default_value,required) VALUES
 ('fallback','v1','environment','','BANNER','string','default-text',true),
 ('unused','v1','service','other','BANNER','string','unrelated',true)`); err != nil {
		t.Fatal(err)
	}
	fallback := func(want string) string {
		t.Helper()
		r, raw := doJSON(t, h, "POST", path, in)
		ensureSafe(raw)
		var out k8s.ManifestPreview
		if r.StatusCode != 200 || json.Unmarshal(raw, &out) != nil || !strings.Contains(out.RedactedContent, "中文 "+want+" "+want) || strings.Contains(out.RedactedContent, "unrelated") {
			t.Errorf("default substitution status=%d", r.StatusCode)
		}
		return out.RenderDigest
	}
	firstDigest := fallback("default-text")
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_version_params SET default_value='private-72',param_type='secret' WHERE id='fallback'`); err != nil {
		t.Fatal(err)
	}
	if firstDigest == fallback("已脱敏") {
		t.Error("display masking replaced the execution value")
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_site_param_values
 (id,environment_id,product,scope,service_name,param_key,value_text) VALUES
 ('env',$1,'preview-product','environment','','BANNER','global-value'),
 ('svc',$1,'preview-product','service','local','BANNER','service-value')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	preview := func(req k8s.ManifestPreviewRequest) k8s.ManifestPreview {
		t.Helper()
		r, raw := doJSON(t, h, "POST", path, req)
		ensureSafe(raw)
		var out k8s.ManifestPreview
		if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" || json.Unmarshal(raw, &out) != nil || len(out.RenderDigest) != 64 {
			t.Fatalf("preview HTTP %d or invalid body", r.StatusCode)
		}
		return out
	}
	first := preview(in)
	if len(first.Objects) != 4 || first.Objects[0].Replicas == nil || *first.Objects[0].Replicas != 3 || first.Objects[0].Namespace != "planned" ||
		first.Objects[1].Replicas != nil || first.Objects[1].Images == nil || first.EffectiveSpec["cpu"] != "100m" ||
		!strings.Contains(first.RedactedContent, "service-value") || !strings.Contains(first.RedactedContent, "已脱敏") ||
		!reflect.DeepEqual(first.Objects[0].Images, []string{"registry.invalid/team/setup:2", "registry.invalid/team/local:1.2@sha256:" + imageDigest}) ||
		!reflect.DeepEqual(first.Objects[3].Images, []string{"registry.invalid/team/cron:3"}) ||
		len(first.Warnings) != 2 || first.Warnings[0].Code != "IMAGE_ARTIFACT_UNMATCHED" || first.Warnings[0].ObjectIndex != 0 || first.Warnings[0].ImageIndex != 0 || first.Warnings[1].ObjectIndex != 3 {
		t.Fatal("object types, replica fallback, images, scope override, warning or redaction mismatch")
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_site_service_bindings
 (id,environment_id,product,service_name,replicas,spec) VALUES('binding',$1,'preview-product','local',5,'{"memory":"256Mi"}')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	in.Namespace = "selected"
	second := preview(in)
	if *second.Objects[0].Replicas != 5 || second.Objects[0].Namespace != "selected" || second.EffectiveSpec["memory"] != "256Mi" || second.RenderDigest == first.RenderDigest || preview(in).RenderDigest != second.RenderDigest {
		t.Fatal("plan override or unstable digest")
	}
	persisted, err := k8s.GetRevisionByID(ctx, h.DB, h.EnvID, rev.Product, rev.ServiceName, rev.ID, sampleproduct.CredentialKey)
	if err != nil || persisted.Content != previewSource {
		t.Fatal("preview changed source")
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status)
 VALUES('owner',$1,'old inputs','preview-product','deploy','draft')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	// The same name can have two defaults in a rollback. Only the
	// selected version may be used. A missing display entry stays masked.
	entries := []site.RedactedParamEntry{
		{VersionID: "v1", Scope: "service", ServiceName: "local", Key: "BANNER", Value: "service-value"},
		{VersionID: "v2", Scope: "service", ServiceName: "local", Key: "BANNER", Value: "other-default"},
	}
	values := map[string]string{
		entries[0].SnapshotKey(): entries[0].Value,
		entries[1].SnapshotKey(): entries[1].Value,
		"environment||BANNER":    "global-value",
	}
	saveSnapshot := func(id string, params map[string]string, metadata any) {
		t.Helper()
		encoded, digest, err := site.SealSnapshotValues(h.Server.Sites.CredentialKey, id, params)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(metadata)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
 VALUES($1,'owner',$2,$3,$4)`, id, digest, encoded, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		id, display string
		n           int
	}{{"many", "service-value", 2}, {"incomplete", "已脱敏", 0}} {
		saveSnapshot(tc.id, values, entries[:tc.n])
		req := in
		req.ParamsRef = tc.id
		got := preview(req)
		if got.RenderDigest != second.RenderDigest || !strings.Contains(got.RedactedContent, "中文 "+tc.display+" "+tc.display) || strings.Contains(got.RedactedContent, "other-default") {
			t.Errorf("preview mixed the frozen versions or lost redaction for %s", tc.id)
		}
	}
	// A newer version protects a parameter previously saved as ordinary text.
	// Mask both current and frozen input without changing the rendered result.
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_version_params
 (id,version_id,scope,service_name,param_key,param_type) VALUES ('protected','v1','service','local','BANNER','secret')`); err != nil {
		t.Fatal(err)
	}
	saved := site.RedactedParamEntry{Scope: "service", ServiceName: "local", Key: "BANNER", Value: "service-value"}
	saveSnapshot("old-preview", map[string]string{saved.SnapshotKey(): saved.Value}, []site.RedactedParamEntry{saved})
	// Today's defaults must not silently supply keys absent from an older run.
	saveSnapshot("old-empty", nil, []site.RedactedParamEntry{})
	for _, cause := range []string{"empty-digest", "wrong-digest", "unsealed", "missing-metadata"} {
		ref := "unavailable-" + cause
		saveSnapshot(ref, values, entries)
		if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_param_snapshots SET
 digest=CASE $2::text WHEN 'empty-digest' THEN '' WHEN 'wrong-digest' THEN repeat('0',64) ELSE digest END,
 values_enc=CASE WHEN $2='unsealed' THEN '{}' ELSE values_enc END,
 redacted_json=CASE WHEN $2='missing-metadata' THEN 'null'::jsonb ELSE redacted_json END
 WHERE id=$1`, ref, cause); err != nil {
			t.Fatal(err)
		}
		req := in
		req.ParamsRef = ref
		ensureSafe(requirePreviewField(t, h, path, req, "paramsRef"))
	}
	frozen := in
	frozen.ParamsRef = "old-empty"
	ensureSafe(requirePreviewField(t, h, path, frozen, "paramsRef"))
	for _, ref := range []string{"current", "old-preview", "many", "incomplete"} {
		req := in
		req.ParamsRef = ref
		got := preview(req)
		if !strings.Contains(got.RedactedContent, "中文 已脱敏 已脱敏") ||
			strings.Contains(got.RedactedContent, "service-value") || got.RenderDigest != second.RenderDigest {
			t.Errorf("version-specific masking or rendering failed for %s", ref)
		}
		req.VersionID = "wrong-format"
		requirePreviewField(t, h, path, req, "versionId")
	}
	// A sensitive parameter must also be masked outside a Secret. A parser
	// error after substitution cannot include the offending input in the response.
	saveSensitive := func(value string) {
		t.Helper()
		_, err := h.Server.Sites.SaveSitePlan(ctx, h.EnvID, site.SavePlanRequest{Product: "preview-product", Parameters: []site.ParamValueInput{
			{Scope: "service", Service: "local", Key: "BANNER", Value: value, Sensitive: true},
		}}, "actor", "operator", "user")
		if err != nil {
			t.Fatal(err)
		}
	}
	saveSensitive("private-72")
	if protected := preview(in); !strings.Contains(protected.RedactedContent, "中文 已脱敏 已脱敏") || protected.RenderDigest == second.RenderDigest {
		t.Fatal("sensitive parameter masking changed the canonical digest or leaked the display value")
	}
	saveSensitive(`bad" private-72`)
	ensureSafe(requirePreviewField(t, h, path, in, "revisionId"))
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_site_param_values SET value_text='' WHERE id='svc'`); err != nil {
		t.Fatal(err)
	}
	ensureSafe(requirePreviewField(t, h, path, in, "paramsRef"))
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_version_services SET deploy_mode='host' WHERE version_id='v1'`); err != nil {
		t.Fatal(err)
	}
	requirePreviewField(t, h, path, in, "service")
	requirePreviewField(t, h, route+"/revisions", k8s.SaveManifestRevisionRequest{BaseRevisionID: rev.ID, UploadID: h.UploadManifest(manifestV1)}, "service")
	if active := readPlanRevision(t, h, h.EnvID, "preview-product", "local"); active.ID != rev.ID {
		t.Fatal("rejected service changed active revision")
	}
	if calls.Load() != 0 {
		t.Fatal("preview accessed cluster")
	}
	t.Logf("revision=%s objects=4 unmatched=2 missing=BANNER@14:13,14:23 cluster requests=0 renderDigest=%s", rev.ID, second.RenderDigest)
}

// Validate the public route using real project membership and a normal login.
func TestManifestPreviewBeforeRegistrationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCatalogService(t, h, "before", "local", "container")
	rev := sampleproduct.SeedActiveManifest(t, h, h.EnvID, "local", "before", "before", manifestV1)
	preview := func(ns, want string) {
		t.Helper()
		var out k8s.ManifestPreview
		h.API("POST", "/api/v1/environments/"+h.EnvID+"/k8s/manifests/preview-product/local/preview", k8s.ManifestPreviewRequest{RevisionID: rev.ID, VersionID: "before", Namespace: ns}, 200, &out)
		if len(out.Objects) == 0 || out.Objects[0].Namespace != want || len(out.RenderDigest) != 64 {
			t.Fatalf("preview namespace %q, got %+v", want, out.Objects)
		}
	}
	preview("", "default")
	preview("demo", "demo")
	// An unusable cluster credential cannot break offline rendering.
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO env_integrations(scope, kind, enabled, config, secret_enc)
	 VALUES ($1,'k8s_cluster',false,'{"apiServer":"https://example.invalid","namespace":"registered"}', 'invalid')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	preview("", "default")
	if _, err := h.DB.ExecContext(t.Context(), `UPDATE env_integrations SET enabled=true WHERE scope=$1 AND kind='k8s_cluster'`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	preview("", "registered")
	preview("other", "other")
}

func TestManifestPreviewReadBoundaryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)

	h.AllowLocalOutbound()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(503) }))
	defer server.Close()
	seedCatalogService(t, h, "platform-72", "local", "container")
	base := "/api/v1/environments/" + h.EnvID
	route := base + "/k8s/manifests/preview-product/local"
	h.API("PUT", base+"/integrations/k8s_cluster", map[string]any{
		"enabled": true, "config": map[string]string{"apiServer": server.URL, "namespace": "isolated"},
		"credentials": map[string]string{"bearerToken": "test-only"}}, 200, nil)
	hits.Store(0)
	old := sampleproduct.SeedActiveManifest(t, h, h.EnvID, "local", "platform-72", "platform-72", manifestV1)
	var current k8s.ManifestRevision
	h.API("POST", route+"/revisions", k8s.SaveManifestRevisionRequest{BaseRevisionID: old.ID, UploadID: h.UploadManifest(strings.Replace(manifestV1, "ver: v1", "ver: v2", 1))}, 201, &current)
	other := sampleproduct.SeedActiveManifest(t, h, "main", "local", "platform-72", "platform-72", manifestV1)
	// A pending proposal cannot become active merely by previewing it.
	pending := sampleproduct.SeedManifestProposal(t, h, h.EnvID, "local", "platform-72", "platform-72", strings.Replace(manifestV1, "ver: v1", "ver: proposal", 1), "test")
	var member struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]string{"username": "preview-viewer", "name": "预览只读样例"}, 201, &member)
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+member.Account.ID, map[string]string{"level": "read"}, 200, nil)
	viewer := *h
	login := func(password string) {
		t.Helper()
		viewer.AdminCookie, viewer.CSRFCookie = nil, nil
		resp := viewer.DoRaw("POST", "/api/v1/login", map[string]string{"username": "preview-viewer", "password": password}, nil)
		defer resp.Body.Close()
		for _, c := range resp.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				viewer.AdminCookie = c
			case httpx.CSRFCookieName:
				viewer.CSRFCookie = c
			}
		}
		if resp.StatusCode != 200 || viewer.AdminCookie == nil || viewer.CSRFCookie == nil {
			t.Fatal("viewer login", resp.StatusCode)
		}
	}
	in := k8s.ManifestPreviewRequest{RevisionID: old.ID, VersionID: "platform-72"}
	viewer.AdminCookie, viewer.CSRFCookie = nil, nil
	viewer.API("POST", route+"/preview", in, 401, nil)
	login(member.TemporaryPassword)
	next := "Pr3view!" + old.ID[:14]
	viewer.API("POST", "/api/v1/me/password", map[string]string{"current": member.TemporaryPassword, "new": next}, 200, nil)
	login(next)
	viewer.API("POST", route+"/revisions", map[string]string{"content": manifestV1}, 403, nil)
	viewer.API("POST", "/api/v1/environments/main/k8s/manifests/preview-product/local/preview", in, 404, nil)
	in.RevisionID = other.ID
	requirePreviewField(t, &viewer, route+"/preview", in, "revisionId")
	digests := map[string]bool{}
	for _, rev := range []k8s.ManifestRevision{old, current, pending} {
		in.RevisionID = rev.ID
		var out k8s.ManifestPreview
		viewer.API("POST", route+"/preview", in, 200, &out)
		if len(out.RenderDigest) != 64 || digests[out.RenderDigest] {
			t.Fatal("revision not selected")
		}
		digests[out.RenderDigest] = true
	}
	active := readPlanRevision(t, h, h.EnvID, "preview-product", "local")
	if active.ID != current.ID || active.Pending != 1 || hits.Load() != 0 {
		t.Fatal("preview changed state")
	}
	t.Log("anonymous 401, viewer read 200, write 403, nonmember 404, foreign revision 422, active, superseded and pending previewed with zero cluster calls")
}

// 规划使用内存中的制品，预览和执行从库中读取。镜像匹配不能依赖数据库顺序。
func TestServiceImageArtifacts(t *testing.T) {
	const source = `apiVersion: apps/v1
kind: Deployment
metadata: {name: orders}
spec:
  template:
    spec:
      initContainers: [{name: setup, image: vendor/setup:2}]
      containers:
        - {name: api, image: "local:5000/apps/api:old@sha256:old"}
        - {name: sidecar, image: "tools/metrics:4"}
`
	image := func(service, name, tag string) version.ArtifactEntry {
		return version.ArtifactEntry{Type: "image", ServiceName: service, Name: name, Version: tag, ChecksumSHA256: strings.Repeat("a", 64), ImageDigest: "sha256:" + strings.Repeat("b", 64)}
	}
	render := func(arts ...version.ArtifactEntry) (k8s.RenderedBundle, error) {
		return k8s.RenderManifests([]byte(source), k8s.RenderOptions{ServiceName: "api", VersionArtifacts: arts})
	}
	local := image("api", "api", "3")
	shared := image("", "api", "2")
	foreign := image("worker", "api", "7")
	setup := image("worker", "setup", "6")
	want := []string{"vendor/setup:2", "local:5000/apps/api:3@" + local.ImageDigest, "tools/metrics:4"}
	var digest string
	for _, arts := range [][]version.ArtifactEntry{{local, shared, foreign, setup}, {setup, foreign, shared, local}, {shared, local, local}} {
		b, err := render(arts...)
		if err != nil || !reflect.DeepEqual(b.RewrittenImages, want) || digest != "" && b.RenderDigest != digest {
			t.Errorf("unexpected service images %q error=%v", b.RewrittenImages, err)
		}
		digest = b.RenderDigest
	}
	other := local
	other.ImageDigest = "sha256:" + strings.Repeat("c", 64)
	if _, err := render(local, other); err == nil {
		t.Error("two manifests with the same file and tag must conflict")
	}
	other = local
	other.ChecksumSHA256 = strings.Repeat("d", 64)
	if b, err := render(local, other); err != nil || b.RenderDigest != digest {
		t.Errorf("packing one image twice changed the rendered workload: %v", err)
	}
	if _, err := render(local, image("api", "api", "4")); err == nil {
		t.Error("ambiguous service image was silently selected")
	}
	if b, err := render(foreign, shared); err != nil || len(b.RewrittenImages) != 3 || b.RewrittenImages[1] != "local:5000/apps/api:2@"+shared.ImageDigest {
		t.Errorf("shared image did not apply: %q %v", b.RewrittenImages, err)
	}
}
