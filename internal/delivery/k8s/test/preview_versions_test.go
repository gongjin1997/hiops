package k8s_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func catalogExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// Only simulated metadata. No cluster registration or preview POST.
func catalogFixture(t *testing.T) (*sampleproduct.ClusterHarness, *sampleproduct.ClusterHarness, string) {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]string{"username": "catalog-reader", "name": "合成只读成员"}, 201, &account)
	role := "/api/v1/system/environments/" + h.EnvID + "/members/" + account.Account.ID
	h.API("PUT", role, map[string]string{"level": "read"}, 200, nil)
	viewer := *h
	login := func(password string) {
		viewer.AdminCookie, viewer.CSRFCookie = nil, nil
		res := viewer.DoRaw("POST", "/api/v1/login", map[string]string{"username": "catalog-reader", "password": password}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				viewer.AdminCookie = c
			case httpx.CSRFCookieName:
				viewer.CSRFCookie = c
			}
		}
		if res.StatusCode != 200 || viewer.AdminCookie == nil || viewer.CSRFCookie == nil {
			t.Fatal("fixture login failed")
		}
	}
	login(account.TemporaryPassword)
	next := "Catalog!7a" + store.UID()
	viewer.API("POST", "/api/v1/me/password", map[string]string{"current": account.TemporaryPassword, "new": next}, 200, nil)
	login(next)
	catalogExec(t, h.DB, `INSERT INTO delivery_product_versions
 (id,product,version,name,scope,env_id,format_version,status,created_at,manifest_sha256,source_dir,description)
 SELECT 'v-'||lpad(n::text,3,'0'),'sample',CASE WHEN n=1 THEN 'Build.Tail' ELSE 'release-'||n END,
 CASE WHEN n=1 THEN 'End %_Note' WHEN n=2 THEN 'End XXXNote' WHEN n=3 THEN '本环境预览' ELSE '' END,
 CASE WHEN n%2=1 THEN 'platform' ELSE 'env_local' END,
 CASE WHEN n%2=1 THEN '' ELSE $1 END,CASE WHEN n%2=1 THEN 2 ELSE 1 END,'ready',
 '2026-01-01 10:00:00+00'::timestamptz+(n/20)*interval '1 microsecond','private-fixture','private-fixture','private-fixture'
 FROM generate_series(1,221) n`, h.EnvID)
	catalogExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,name,scope,env_id,format_version,status,manifest_sha256)
 SELECT 'foreign-'||n,'sample','foreign-'||n,'private-fixture','env_local','main',1,'ready','x' FROM generate_series(1,225) n;
 INSERT INTO delivery_product_versions(id,product,version,scope,env_id,format_version,status,manifest_sha256)
 VALUES ('other','other','X','platform','',2,'ready','x'),('busy','sample','busy','platform','',2,'importing','x'),
 ('host','sample','host','platform','',2,'ready','x'),('another','sample','another','platform','',2,'ready','x'),
 ('bad','sample','bad','platform','main',2,'ready','x'),('wrong','sample','wrong','platform','',1,'ready','x'),
 ('source','sample','source','platform','',2,'ready','x');
 INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode)
 SELECT id,id,CASE WHEN id='another' THEN 'api + 1' ELSE 'web' END,
 CASE WHEN id='host' THEN 'template' ELSE 'container' END
 FROM delivery_product_versions WHERE id<>'source'`)
	catalogExec(t, h.DB, `INSERT INTO delivery_k8s_manifest_revisions
 (id,env_id,service_name,revision,status,source_version_id,content,content_sha256)
 VALUES ('rev-old',$1,'web',1,'superseded','v-001','private-fixture','x'),
 ('rev-now',$1,'web',2,'active','','private-fixture','x'),
 ('rev-pending',$1,'web',3,'pending','','private-fixture','x'),
 ('rev-ignored',$1,'web',4,'ignored','','private-fixture','x'),
 ('rev-unlisted',$1,'web',5,'superseded','source','private-fixture','x'),
 ('rev-api',$1,'api + 1',1,'active','v-001','private-fixture','x'),
 ('rev-else','main','web',1,'active','v-001','private-fixture','x')`, h.EnvID)
	return h, &viewer, role
}

func catalogURL(h *sampleproduct.ClusterHarness, service, kind string) string {
	return "/api/v1/environments/" + h.EnvID + "/k8s/manifests/" + url.PathEscape(service) + "/preview/" + kind
}

func catalogGET(t *testing.T, h *sampleproduct.ClusterHarness, path string, status int, out any) []byte {
	t.Helper()
	res, raw := doJSON(t, h, "GET", path, nil)
	if res.StatusCode != status {
		t.Fatalf("catalog HTTP %d want %d", res.StatusCode, status)
	}
	for _, bad := range []string{"private-fixture", "content_sha256", "source_dir", "values_enc", "redacted_json", "default_spec", "delivery_product_versions", "delivery_v2_", "delivery_k8s_", "cluster", "pq:"} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Fatal("unexpected internal data")
		}
	}
	if status == 200 && res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("cacheable catalog")
	}
	if out != nil {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(out); err != nil {
			t.Fatal("unexpected fields")
		}
	}
	return raw
}

func versionPage(t *testing.T, h *sampleproduct.ClusterHarness, path string) k8s.ManifestPreviewVersions {
	t.Helper()
	var p k8s.ManifestPreviewVersions
	raw := catalogGET(t, h, path, 200, &p)
	if p.Items == nil || bytes.Contains(raw, []byte(`"nextCursor"`)) != (p.NextCursor != "") {
		t.Fatal("page shape")
	}
	for _, key := range []string{"id", "product", "version", "name", "scope", "envId"} {
		if bytes.Count(raw, []byte(`"`+key+`":`)) != len(p.Items) {
			t.Fatal("not all rows contain", key)
		}
	}
	return p
}
func TestPreviewVersionsLimitPostgres(t *testing.T) {
	_, h, _ := catalogFixture(t)
	path := catalogURL(h, "web", "versions") + "?revisionId=rev-old&limit=200"
	first := versionPage(t, h, path)
	if len(first.Items) != 200 || first.NextCursor == "" {
		t.Fatal("first page")
	}
	last := versionPage(t, h, path+"&cursor="+url.QueryEscape(first.NextCursor))
	if len(last.Items) != 21 || last.NextCursor != "" {
		t.Fatal("last page")
	}
	for i, it := range append(first.Items, last.Items...) {
		n := 221 - i
		if it.ID != fmt.Sprintf("v-%03d", n) || it.Product != "sample" {
			t.Fatal("foreign or missing row", i)
		}
		if n%2 == 1 && (it.Scope != "platform" || it.EnvID != "") || n%2 == 0 && (it.Scope != "env_local" || it.EnvID != h.EnvID) {
			t.Fatal("wrong scope")
		}
	}
	t.Log("evidence 225 newer foreign versions plus wrong format, product, mode, service and not-ready excluded; 200+21 exact rows with scope")
}

func TestPreviewVersionsSearchPostgres(t *testing.T) {
	_, h, _ := catalogFixture(t)
	base := catalogURL(h, "web", "versions")
	path := base + "?revisionId=rev-old"
	cursor := ""
	for i := 0; i < 12; i++ {
		p := versionPage(t, h, path+"&q=%20SAmPLe%20&cursor="+url.QueryEscape(cursor))
		want := 20
		if i == 11 {
			want = 1
		}
		if len(p.Items) != want || (p.NextCursor == "") != (i == 11) {
			t.Fatal("default page", i)
		}
		for j, it := range p.Items {
			if it.ID != fmt.Sprintf("v-%03d", 221-20*i-j) {
				t.Fatal("missing or duplicate version")
			}
		}
		cursor = p.NextCursor
	}
	for _, q := range []string{"End %_Note", "end %_note", "%_", "build.TAIL", " .Tail "} {
		p := versionPage(t, h, path+"&q="+url.QueryEscape(q))
		if len(p.Items) != 1 || p.NextCursor != "" || p.Items[0] != (k8s.ManifestPreviewVersion{ID: "v-001", Product: "sample", Version: "Build.Tail", Name: "End %_Note", Scope: "platform"}) {
			t.Fatal("source version search")
		}
	}
	if p := versionPage(t, h, path+"&q="+url.QueryEscape("预览")); len(p.Items) != 1 || p.Items[0].ID != "v-003" {
		t.Fatal("unicode search")
	}
	if p := versionPage(t, h, path+"&q=other"); len(p.Items) != 0 || p.NextCursor != "" {
		t.Fatal("ignored source product")
	}
	if p := versionPage(t, h, base+"?revisionId=rev-now&q=other"); len(p.Items) != 1 || p.Items[0].Product != "other" {
		t.Fatal("invented product for manual revision")
	}
	if p := versionPage(t, h, base+"?revisionId=rev-unlisted&q=.Tail"); len(p.Items) != 1 || p.Items[0].ID != "v-001" {
		t.Fatal("source lookup wrongly depends on service page")
	}
	if p := versionPage(t, h, catalogURL(h, "api + 1", "versions")+"?revisionId=rev-api"); len(p.Items) != 1 || p.Items[0].ID != "another" {
		t.Fatal("encoded service segment")
	}
	t.Log("evidence 12 stable pages; old source beyond 200; literal name, product, version and Chinese; unlisted source verified separately; encoded service and active manual revision")
}
