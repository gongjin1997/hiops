package k8s_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/k8s"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/testkit"
)

func TestPreviewVersionsAccessPostgres(t *testing.T) {
	admin, h, role := catalogFixture(t)
	base := catalogURL(h, "web", "versions")
	path := base + "?revisionId=rev-old"
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	catalogGET(t, &anon, path, 401, nil)
	catalogExec(t, h.DB, `DELETE FROM iam_memberships WHERE environment_id=$1 AND user_id=(SELECT id FROM iam_users WHERE username='admin')`, h.EnvID)
	catalogGET(t, admin, path, 403, nil)
	other := *h
	other.EnvID = "main"
	catalogGET(t, h, catalogURL(&other, "web", "versions")+"?revisionId=rev-else", 404, nil)
	for _, rev := range []string{"rev-else", "rev-pending", "rev-ignored", "rev-api", "unknown"} {
		catalogGET(t, h, base+"?revisionId="+rev, 404, nil)
	}
	catalogGET(t, h, catalogURL(h, "api + 1", "versions")+"?revisionId=rev-old", 404, nil)
	first := versionPage(t, h, path+"&limit=1")
	if first.NextCursor == "" {
		t.Fatal("missing cursor")
	}
	next := path + "&cursor=" + url.QueryEscape(first.NextCursor)
	catalogExec(t, h.DB, `INSERT INTO iam_memberships(environment_id,user_id,level) SELECT $1,id,'manage' FROM iam_users WHERE username='admin'`, h.EnvID)
	catalogGET(t, admin, path, 200, nil)
	catalogGET(t, admin, next, 400, nil)
	for _, invalid := range []string{"gone", " ", "other"} {
		if _, err := h.DB.ExecContext(t.Context(), `UPDATE delivery_k8s_manifest_revisions SET source_version_id=$1 WHERE id='rev-old'`, invalid); err == nil {
			t.Fatal("invalid source accepted", invalid)
		}
	}
	for _, source := range []string{"busy-1", "busy"} {
		catalogExec(t, h.DB, `UPDATE delivery_k8s_manifest_revisions SET source_version_id=$1 WHERE id='rev-old'`, source)
		catalogGET(t, h, next, 404, nil)
	}
	catalogExec(t, h.DB, `UPDATE delivery_k8s_manifest_revisions SET source_version_id='v-001' WHERE id='rev-old';
 UPDATE delivery_product_versions SET status='importing' WHERE id='v-001'`)
	catalogGET(t, h, next, 404, nil)
	catalogExec(t, h.DB, `UPDATE delivery_product_versions SET status='ready' WHERE id='v-001';
 UPDATE delivery_k8s_manifest_revisions SET status='ignored' WHERE id='rev-old'`)
	catalogGET(t, h, next, 404, nil)
	catalogExec(t, h.DB, `UPDATE delivery_k8s_manifest_revisions SET status='superseded' WHERE id='rev-old'`)
	catalogGET(t, h, next, 200, nil)
	admin.API("DELETE", role, nil, 200, nil)
	catalogGET(t, h, next, 404, nil)
	t.Log("evidence unsigned 401, non-member admin 403, foreign service environment and unavailable sources 404, member swap 400, status changes and revocation rechecked")
}

func TestPreviewVersionsValidationPostgres(t *testing.T) {
	_, h, _ := catalogFixture(t)
	base := catalogURL(h, "web", "versions")
	first := versionPage(t, h, base+"?revisionId=rev-old&limit=1")
	c := url.QueryEscape(first.NextCursor)
	var forged map[string]any
	if httpx.DecodeCursor(first.NextCursor, &forged) != nil {
		t.Fatal("no cursor")
	}
	forged["id"] = "v-020"
	for _, tc := range []struct{ query, field string }{
		{"", "revisionId"}, {"revisionId=", "revisionId"}, {"revisionId=%20", "revisionId"}, {"revisionId=rev-old&revisionId=rev-now", "revisionId"},
		{"revisionId=%00", "revisionId"}, {"revisionId=rev-old&limit=201", "limit"}, {"revisionId=rev-old&limit=0", "limit"}, {"revisionId=rev-old&limit=2&limit=3", "limit"},
		{"revisionId=rev-old&q=%FF", "q"}, {"revisionId=rev-old&q=%00", "q"}, {"revisionId=rev-old&q=x&q=y", "q"},
		{"revisionId=rev-old&cursor=bad", "cursor"}, {"revisionId=rev-now&cursor=" + c, "cursor"}, {"revisionId=rev-old&q=query&cursor=" + c, "cursor"},
		{"revisionId=rev-old&cursor=" + c + "&cursor=" + c, "cursor"}, {"revisionId=rev-old&cursor=" + httpx.EncodeCursor(forged), "cursor"},
		{"revisionId=rev-old&product=other", "query"}, {"revisionId=rev-old&versionId=wrong", "query"},
		{"revisionId=rev-old&before=old", "query"}, {"revisionId=rev-old&pageSize=20", "query"},
	} {
		got := catalogGET(t, h, base+"?"+tc.query, 400, nil)
		if !bytes.Contains(got, []byte(`"field":"`+tc.field+`"`)) {
			t.Fatal("wrong field", tc.field)
		}
	}
	catalogGET(t, h, catalogURL(h, "api + 1", "versions")+"?revisionId=rev-api&cursor="+c, 400, nil)
	// The last result need not remain visible; the next page has a fresh filter.
	catalogExec(t, h.DB, `UPDATE delivery_product_versions SET status='importing' WHERE id IN ('v-221','v-220')`)
	p := versionPage(t, h, base+"?revisionId=rev-old&limit=1&cursor="+c)
	if len(p.Items) != 1 || p.Items[0].ID != "v-219" {
		t.Fatal("stale anchor")
	}
	catalogExec(t, h.DB, `ALTER TABLE delivery_version_services RENAME TO absent_services`)
	catalogGET(t, h, base+"?revisionId=rev-old", 500, nil)
	t.Log("evidence invalid and duplicate queries, cursor tampering, query and revision changes 400, changed eligibility observed, sanitized 500")
}

// Only the columns required for permission, revision and catalog lookup
// exist. No manifest contents, cluster integrations or parameter values.
func minimalPreviewCatalog(t *testing.T) (*sql.DB, *http.ServeMux) {
	t.Helper()
	db := testkit.Postgres(t)
	db.SetMaxOpenConns(1)
	catalogExec(t, db, `CREATE TABLE iam_users(id text,is_admin boolean,account_status text);
 CREATE TABLE iam_memberships(user_id text,environment_id text,level text);
 CREATE TABLE env_environments(id text,deleted_at timestamptz);
 CREATE TABLE delivery_k8s_manifest_revisions(id text,environment_id text,product text,service_name text,status text,source_version_id text);
 CREATE TABLE delivery_product_versions(id text,product text,version text,name text,status text,created_at timestamptz);
 CREATE TABLE delivery_version_services(version_id text,service_name text,deploy_mode text);
 INSERT INTO env_environments(id) VALUES ('one'),('two');
 INSERT INTO iam_users VALUES ('reader',false,'active');
 INSERT INTO iam_memberships VALUES ('reader','one','read'),('reader','two','read');
 INSERT INTO delivery_k8s_manifest_revisions VALUES ('r','one','sample','web','active','v1'),('r','two','sample','web','active','v1');
 INSERT INTO delivery_product_versions VALUES ('v1','sample','1','','ready',now()),('v2','sample','2','','ready',now());
 INSERT INTO delivery_version_services VALUES ('v1','web','container'),('v2','web','container')`)
	mux := http.NewServeMux()
	a := k8s.API{DB: db, Routes: httpx.NewRouteRegistry(nil), ProjectAuth: func(_ http.ResponseWriter, _ *http.Request, minimum perm.Level) (httpx.Actor, bool) {
		if minimum != perm.LevelRead {
			t.Fatal("viewer required")
		}
		return httpx.Actor{ID: "reader", SubjectType: "user"}, true
	}}
	a.RegisterRoutes(mux)
	return db, mux
}

func TestPreviewVersionsMetadataPostgres(t *testing.T) {
	db, mux := minimalPreviewCatalog(t)
	catalogExec(t, db, `SET default_transaction_read_only=on`)
	const path = "/api/v1/environments/one/k8s/manifests/sample/web/preview/versions?revisionId=r&limit=1"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	var p k8s.ManifestPreviewVersions
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || len(p.Items) != 1 || p.NextCursor == "" {
		t.Fatal("metadata-only read", w.Code)
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", strings.Replace(path, "/one/", "/two/", 1)+"&cursor="+p.NextCursor, nil))
	if w.Code != 400 {
		t.Fatal("wrong environment cursor")
	}
	t.Log("evidence read-only metadata tables only, same subject in two environments cannot move a cursor")
}

func checkCatalogContract(t *testing.T, path, response, item string, keys, params []string) {
	t.Helper()
	h, _, _ := catalogFixture(t)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	doc, specs := app.CollectOpenAPIWithSpecs()
	count := 0
	for _, s := range specs {
		if s.Pattern != path {
			continue
		}
		count++
		if s.Method != "GET" || s.Scope != httpx.ScopeEnvironment || s.Permission != perm.PermConfigFileRead || s.Request != nil || s.Response == nil || s.Idempotent {
			t.Fatal("unexpected catalog route")
		}
	}
	if count != 1 {
		t.Fatal("expected a single GET")
	}
	for _, d := range []openapi.Document{doc, live} {
		raw, _ := json.Marshal(d.Paths[path]["get"])
		for _, part := range []string{"#/components/schemas/" + response, "config.file:read", "delivery.project:read", "delivery.param:read", `"name":"q"`, `"name":"limit"`, `"name":"cursor"`} {
			if !bytes.Contains(raw, []byte(part)) {
				t.Fatal("missing operation detail", part)
			}
		}
		for _, name := range params {
			if !bytes.Contains(raw, []byte(`"name":"`+name+`"`)) {
				t.Fatal("missing selector", name)
			}
		}
		raw, _ = json.Marshal(d.Components.Schemas[item])
		var schema struct {
			Properties map[string]any
			Required   []string
		}
		if json.Unmarshal(raw, &schema) != nil || len(schema.Properties) != len(keys) || len(schema.Required) != len(keys) {
			t.Fatal("shape")
		}
		for _, k := range keys {
			if schema.Properties[k] == nil {
				t.Fatal("missing", k)
			}
		}
	}
}

func TestPreviewVersionsContractPostgres(t *testing.T) {
	checkCatalogContract(t, "/environments/{environment}/k8s/manifests/{product}/{service}/preview/versions", "ManifestPreviewVersions", "ManifestPreviewVersion", []string{"id", "product", "version", "name"}, []string{"revisionId"})
	t.Log("evidence live and offline version candidates contract and three read grants")
}
