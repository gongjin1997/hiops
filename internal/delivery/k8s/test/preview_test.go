package k8s_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/testkit/sampleproduct"
)

func readPlanRevision(t *testing.T, h *sampleproduct.ClusterHarness, env, service string) k8s.PlanRevision {
	t.Helper()
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	revisions, err := k8s.PlanRevisionsTx(t.Context(), tx, env, []string{service})
	if err != nil {
		t.Fatal(err)
	}
	rev, ok := revisions[service]
	if !ok {
		t.Fatalf("missing plan revision for %s", service)
	}
	return rev
}

func seedCatalogService(t *testing.T, h *sampleproduct.ClusterHarness, id, name, mode, env string) {
	t.Helper()
	scope := "env_local"
	format := 1
	if env == "" {
		scope = "platform"
		format = 2
	}
	_, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_product_versions
 (id,product,version,scope,env_id,manifest_sha256,format_version) VALUES($1,'preview-product',$1,$2,$3,'fixture',$4)`, id, scope, env, format)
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
	seedCatalogService(t, h, "host", "host", "template", h.EnvID)
	seedCatalogService(t, h, "foreign", "other", "container", "main")
	seedCatalogService(t, h, "local", "local", "container", h.EnvID)
	seedCatalogService(t, h, "global", "global", "container", "")
	seedCatalogService(t, h, "pending", "pending", "container", h.EnvID)
	if _, err := h.DB.ExecContext(t.Context(), `UPDATE delivery_product_versions SET status='importing' WHERE id='pending'`); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/environments/" + h.EnvID + "/k8s/manifests/"
	input := map[string]string{"content": manifestV1}
	for _, svc := range []string{"missing", "host", "other", "pending"} {
		requirePreviewField(t, h, base+svc+"/revisions", input, "service")
	}
	for _, svc := range []string{"local", "global"} {
		h.API("POST", base+svc+"/revisions", input, 201, nil)
	}
	var count int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM delivery_k8s_manifest_revisions WHERE env_id=$1`, h.EnvID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("revision count %d err=%v", count, err)
	}
	t.Log("local and platform containers accepted, host/foreign/importing/unknown rejected on service; 2 revisions")
}

func TestManifestPreviewContract(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	const path = "/environments/{project}/k8s/manifests/{service}"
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
	seedCatalogService(t, h, "v1", "local", "container", h.EnvID)
	seedCatalogService(t, h, "v2", "local", "container", "main")
	seedCatalogService(t, h, "v3", "different", "container", h.EnvID)
	seedCatalogService(t, h, "wrong-format", "local", "container", h.EnvID)
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_product_versions SET format_version=2 WHERE id='wrong-format'`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_version_artifacts
 (id,version_id,artifact_id,artifact_type,name,service_name,artifact_version,rel_path,sha256)
 VALUES('image','v1','image','image','local','local','1.2','local',repeat('a',64))`); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/environments/" + h.EnvID
	route := base + "/k8s/manifests/local"
	path := route + "/preview"
	ensureSafe := func(b []byte) {
		t.Helper()
		for _, marker := range []string{"opaque-note-72", "dGVzdC1vbmx5", "opaque-text-72", "fixture-private-input", "private-72"} {
			if bytes.Contains(b, []byte(marker)) {
				t.Fatal("sensitive material in HTTP response")
			}
		}
	}
	r, body := doJSON(t, h, "POST", route+"/revisions", map[string]string{"content": previewSource})
	ensureSafe(body)
	var rev k8s.ManifestRevision
	if r.StatusCode != 201 || json.Unmarshal(body, &rev) != nil || rev.ID == "" || !strings.Contains(rev.Content, "已脱敏") {
		t.Fatal("masked save response", r.StatusCode)
	}
	requirePreviewField(t, h, route+"/revisions", map[string]string{"content": rev.Content}, "content")
	for _, listPath := range []string{route + "/revisions", base + "/k8s/manifests"} {
		r, b := doJSON(t, h, "GET", listPath, nil)
		ensureSafe(b)
		if r.StatusCode != 200 || !bytes.Contains(b, []byte("已脱敏")) {
			t.Fatal("mask on read", listPath)
		}
	}
	in := k8s.ManifestPreviewRequest{RevisionID: rev.ID, VersionID: "v1", ParamsRef: "current"}
	requirePreviewField(t, h, path, in, "cluster")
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
	const opPath = "/environments/{project}/k8s/manifests/{service}/preview"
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
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status) VALUES($1,$2,$1,$3,'deploy','draft')`, f.id, f.env, f.product); err != nil {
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
	requirePreviewField(t, h, base+"/k8s/manifests/different/preview", in, "revisionId")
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
 (id,env_id,product,scope,service_name,param_key,value_text) VALUES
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
		len(first.Objects[0].Images) != 2 || first.Objects[0].Images[1] != "registry.invalid/team/local:1.2@sha256:"+strings.Repeat("a", 64) ||
		len(first.Warnings) != 2 || first.Warnings[0].Code != "IMAGE_ARTIFACT_UNMATCHED" || first.Warnings[0].ObjectIndex != 0 || first.Warnings[0].ImageIndex != 0 || first.Warnings[1].ObjectIndex != 3 {
		t.Fatal("object types, replica fallback, images, scope override, warning or redaction mismatch")
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_site_service_bindings
 (id,env_id,product,service_name,replicas,spec) VALUES('binding',$1,'preview-product','local',5,'{"memory":"256Mi"}')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	in.Namespace = "selected"
	second := preview(in)
	if *second.Objects[0].Replicas != 5 || second.Objects[0].Namespace != "selected" || second.EffectiveSpec["memory"] != "256Mi" || second.RenderDigest == first.RenderDigest || preview(in).RenderDigest != second.RenderDigest {
		t.Fatal("plan override or unstable digest")
	}
	var persisted string
	if err := h.DB.QueryRowContext(ctx, `SELECT content FROM delivery_k8s_manifest_revisions WHERE id=$1`, rev.ID).Scan(&persisted); err != nil || persisted != previewSource {
		t.Fatal("preview changed source")
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status)
 VALUES('owner',$1,'old inputs','preview-product','deploy','draft')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	// The same name can have two defaults in a rollback. Only the
	// selected version may be used. A missing display entry stays masked.
	entries := []site.ParamSnapshotEntry{
		{VersionID: "v1", Scope: "service", ServiceName: "local", Key: "BANNER", Value: "service-value"},
		{VersionID: "v2", Scope: "service", ServiceName: "local", Key: "BANNER", Value: "other-default"},
	}
	values, err := json.Marshal(map[string]string{
		entries[0].SnapshotKey(): entries[0].Value,
		entries[1].SnapshotKey(): entries[1].Value,
		"environment||BANNER":    "global-value",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, display string
		n           int
	}{{"many", "service-value", 2}, {"incomplete", "已脱敏", 0}} {
		data, err := keyring.SealCredential(h.Server.SiteService().CredentialKey, "delivery_param_snapshot:"+tc.id, string(values))
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := json.Marshal(entries[:tc.n])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
 VALUES($1,'owner','sample',$2,$3)`, tc.id, "sealed:"+base64.StdEncoding.EncodeToString(data), string(metadata)); err != nil {
			t.Fatal(err)
		}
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
	encoded, err := keyring.SealCredential(h.Server.SiteService().CredentialKey, "delivery_param_snapshot:old-preview",
		`{"service|local|BANNER":"service-value"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
 VALUES('old-preview','owner','sample',$1,'[{"scope":"service","serviceName":"local","key":"BANNER","value":"service-value"}]')`,
		"sealed:"+base64.StdEncoding.EncodeToString(encoded)); err != nil {
		t.Fatal(err)
	}
	// Today's defaults must not silently supply keys absent from an older run.
	empty, err := keyring.SealCredential(h.Server.SiteService().CredentialKey, "delivery_param_snapshot:old-empty", "{}")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
 VALUES('old-empty','owner','sample',$1,'[]')`, "sealed:"+base64.StdEncoding.EncodeToString(empty)); err != nil {
		t.Fatal(err)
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
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_product_versions SET status='importing' WHERE id='wrong-format'`); err != nil {
		t.Fatal(err)
	}
	// A sensitive parameter must also be masked outside a Secret. A parser
	// error after substitution cannot include the offending input in the response.
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_site_param_values SET value_text='private-72',sensitive=true WHERE id='svc'`); err != nil {
		t.Fatal(err)
	}
	if protected := preview(in); !strings.Contains(protected.RedactedContent, "中文 已脱敏 已脱敏") || protected.RenderDigest == second.RenderDigest {
		t.Fatal("sensitive parameter masking changed the canonical digest or leaked the display value")
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_site_param_values SET value_text='bad" private-72' WHERE id='svc'`); err != nil {
		t.Fatal(err)
	}
	ensureSafe(requirePreviewField(t, h, path, in, "revisionId"))
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_site_param_values SET value_text='' WHERE id='svc'`); err != nil {
		t.Fatal(err)
	}
	ensureSafe(requirePreviewField(t, h, path, in, "paramsRef"))
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_product_versions SET status='importing' WHERE id='v1'`); err != nil {
		t.Fatal(err)
	}
	requirePreviewField(t, h, path, in, "service")
	requirePreviewField(t, h, route+"/revisions", map[string]string{"content": manifestV1}, "service")
	if active := readPlanRevision(t, h, h.EnvID, "local"); active.ID != rev.ID {
		t.Fatal("rejected service changed active revision")
	}
	if calls.Load() != 0 {
		t.Fatal("preview accessed cluster")
	}
	t.Logf("revision=%s objects=4 unmatched=2 missing=BANNER@14:13,14:23 cluster requests=0 renderDigest=%s", rev.ID, second.RenderDigest)
}

// Validate the public route using real project membership and a normal login.
func TestManifestPreviewReadBoundaryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	h.AllowLocalOutbound()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(503) }))
	defer server.Close()
	seedCatalogService(t, h, "platform-72", "local", "container", "")
	base := "/api/v1/environments/" + h.EnvID
	route := base + "/k8s/manifests/local"
	h.API("PUT", base+"/integrations/k8s_cluster", map[string]any{
		"enabled": true, "config": map[string]string{"apiServer": server.URL, "namespace": "isolated"},
		"credentials": map[string]string{"bearerToken": "test-only"}}, 200, nil)
	hits.Store(0)
	var old, current k8s.ManifestRevision
	h.API("POST", route+"/revisions", map[string]string{"content": manifestV1}, 201, &old)
	h.API("POST", route+"/revisions", map[string]string{"content": strings.Replace(manifestV1, "ver: v1", "ver: v2", 1)}, 201, &current)
	other, err := k8s.CreateManualRevision(ctx, h.DB, "main", "local", manifestV1, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	// A pending proposal cannot become active merely by previewing it.
	pending, added, err := k8s.CreateVersionProposal(ctx, h.DB, h.EnvID, "local", "platform-72", "v3", strings.Replace(manifestV1, "ver: v1", "ver: proposal", 1), "test")
	if err != nil || !added {
		t.Fatalf("create proposal: %v", err)
	}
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
	viewer.API("POST", "/api/v1/environments/main/k8s/manifests/local/preview", in, 404, nil)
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
	active := readPlanRevision(t, h, h.EnvID, "local")
	if active.ID != current.ID || active.Pending != 1 || hits.Load() != 0 {
		t.Fatal("preview changed state")
	}
	t.Log("anonymous 401, viewer read 200, write 403, nonmember 404, foreign revision 422, active, superseded and pending previewed with zero cluster calls")
}
