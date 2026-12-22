package version_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func TestProductVersionServiceCountPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var runtime openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, 200, &runtime)
	checkServiceCountContract(t, runtime)
	seedVisibleVersions(t, h)
	execFilesFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,format_version,scope,env_id,status,manifest_sha256)
 VALUES ('another','different','v2',2,'platform','','ready','sample'),
 ('pending-local','sample','v5',1,'env_local',$1,'importing','sample')`, h.EnvID)
	execFilesFixture(t, h.DB, `UPDATE delivery_product_versions SET created_at='2026-01-01 00:00:00+00',
  upgrade_from='["v0"]',description='kept',signature_alg='test',signed_verified=true;
 INSERT INTO delivery_version_services(id,version_id,service_name,position,template_ref)
 SELECT v.id||n, v.id, 'service-'||n,n,'private-service-marker'
 FROM (VALUES ('platform',2),('local',5),('other',3),('busy',4),('pending-local',6),('another',1)) v(id,num)
 CROSS JOIN LATERAL generate_series(1,v.num) n`)
	counts := map[string]int{"empty": 0, "platform": 2, "local": 5, "other": 3, "another": 1}
	reader, uid := n06Account(t, h, "count-reader", h.EnvID, "read")
	admin := versionClient{h: h}
	check := func(client versionClient, path string, ids ...string) {
		t.Helper()
		var list struct {
			Items []struct {
				ID          string   `json:"id"`
				Count       *int     `json:"serviceCount"`
				Description string   `json:"description"`
				UpgradeFrom []string `json:"upgradeFrom"`
				Signature   string   `json:"signatureAlgorithm"`
				Signed      bool     `json:"signedVerified"`
			} `json:"items"`
			Total *int `json:"total"`
		}
		raw := client.get(t, path, 200, &list)
		if list.Total == nil || *list.Total != len(ids) || len(list.Items) != len(ids) {
			t.Fatalf("list cardinality mismatch, want %d", len(ids))
		}
		for _, key := range []string{"services", "connections", "parameters", "artifacts", "scripts", "files", "sourceDir", "manifestJson", "signature", "private-service-marker", "private-fixture"} {
			if bytes.Contains(raw, []byte(`"`+key+`"`)) {
				t.Fatalf("unexpected detail field or value %s", key)
			}
		}
		for i, it := range list.Items {
			if it.ID != ids[i] || it.Count == nil || *it.Count != counts[ids[i]] {
				t.Fatalf("row %d: expected %s with serviceCount=%d", i, ids[i], counts[ids[i]])
			}
			if !it.Signed || it.Signature != "test" || it.Description != "kept" || !slices.Equal(it.UpgradeFrom, []string{"v0"}) {
				t.Fatal("existing version metadata changed")
			}
			var detail struct {
				Services []json.RawMessage `json:"services"`
			}
			b := client.get(t, n06Detail(it.ID), 200, &detail)
			if bytes.Contains(b, []byte(`"serviceCount"`)) || len(detail.Services) != *it.Count {
				t.Fatalf("detail mismatch for %s", it.ID)
			}
		}
		if len(ids) == 0 && !bytes.Contains(raw, []byte(`"items":null`)) {
			t.Fatal("empty response changed")
		}
	}
	check(reader, n06System, "platform", "empty", "another")
	check(reader, n06List(h.EnvID), "platform", "local", "empty", "another")
	check(admin, n06List("main"), "platform", "other", "empty", "another")
	check(reader, n06System+"?product=%20sample%20", "platform", "empty")
	check(reader, n06List(h.EnvID)+"?product=sample&limit=2", "platform", "local")
	check(reader, n06System+"?product=different", "another")
	check(reader, n06List(h.EnvID)+"?product=absent")
	reader.get(t, n06List("main"), 404, nil)
	reader.get(t, n06Detail("other"), 404, nil)
	reader.get(t, n06Detail("busy"), 404, nil)
	reader.get(t, n06Detail("pending-local"), 404, nil)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	anon := versionClient{h: &guest}
	for _, path := range []string{n06System, n06List(h.EnvID)} {
		anon.get(t, path, 401, nil)
	}
	h.API("DELETE", "/api/v1/system/environments/"+h.EnvID+"/members/"+uid, nil, 200, nil)
	reader.get(t, n06List(h.EnvID), 404, nil)
	check(reader, n06System+"?product=sample&limit=1", "platform")
	t.Log("shared=2 empty=0 local=5 other=3 different=1, matched details, hidden imports, scope and revocation")
}

func TestProductVersionServiceCountLimitAndErrorPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	// Only the service foreign key is available. List queries must not load definitions.
	execFilesFixture(t, db, `CREATE TABLE delivery_product_versions(
 id text PRIMARY KEY,product text,name text,version text,format_version integer,scope text,env_id text,
 description text,manifest_sha256 text,upgrade_from jsonb,signed_verified boolean,signature_alg text,
 created_by text,created_at timestamptz,status text,disabled_at timestamptz);
 CREATE TABLE delivery_version_services(version_id text);
 INSERT INTO delivery_product_versions
 SELECT 'p'||lpad(n::text,3,'0'),'same','product',n::text,2,'platform','','','digest','[]',false,'','',
  '2026-01-01'::timestamptz + (206-n)*interval '1 second','ready' FROM generate_series(1,205) n;
 INSERT INTO delivery_version_services SELECT id FROM delivery_product_versions;
 INSERT INTO delivery_version_services VALUES ('p001')`)
	mux := http.NewServeMux()
	version.NewService(version.Options{
		DB: db, ActorAuth: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) { return httpx.Actor{}, true },
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) { return httpx.Actor{}, true },
	}).RegisterRoutes(mux)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	paths := []string{n06System, n06List("sample")}
	for _, path := range paths {
		for _, tc := range []struct {
			q    string
			want int
		}{{"", 50}, {"0", 50}, {"bad", 50}, {"1", 1}, {"200", 200}, {"201", 200}} {
			w := get(path + "?product=same&limit=" + tc.q)
			var list struct {
				Items []struct {
					ID           string
					ServiceCount int
				}
				Total int
			}
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &list) != nil || list.Total != tc.want || len(list.Items) != tc.want {
				t.Fatalf("limit=%q status=%d total=%d", tc.q, w.Code, list.Total)
			}
			for i, it := range list.Items {
				expected := 1
				if i == 0 {
					expected = 2
				}
				if it.ID != fmt.Sprintf("p%03d", i+1) || it.ServiceCount != expected {
					t.Fatalf("limit=%q row=%d missing or incorrect count/order", tc.q, i)
				}
			}
		}
	}
	execFilesFixture(t, db, "DROP TABLE delivery_version_services")
	for _, path := range paths {
		w := get(path)
		var body httpx.ErrorEnvelope
		if w.Code != 500 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != httpx.ErrCodeInternal {
			t.Fatalf("count query failure: status=%d", w.Code)
		}
		for _, key := range []string{"serviceCount", "items", "delivery_version", "SQLSTATE", "pq:"} {
			if strings.Contains(w.Body.String(), key) {
				t.Fatalf("unexpected failure field or database detail: %s", key)
			}
		}
	}
	t.Log("205 versions, limit 50/1/200, stable total and order, failed count returns sanitized 500")
}

func checkServiceCountContract(t *testing.T, doc openapi.Document) {
	t.Helper()
	for _, path := range []string{"/system/product-versions", "/environments/{project}/product-versions"} {
		var node any = doc.Paths[path]["get"]
		for _, key := range []string{"responses", "200", "content", "application/json", "schema", "$ref"} {
			m, ok := node.(map[string]any)
			if !ok {
				t.Fatalf("%s: missing %s", path, key)
			}
			node = m[key]
		}
		if node != "#/components/schemas/ProductVersionList" {
			t.Fatalf("%s missing list response", path)
		}
	}
	var shapes map[string]struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type    any  `json:"type"`
			Minimum *int `json:"minimum"`
			Items   struct {
				Ref string `json:"$ref"`
			} `json:"items"`
		} `json:"properties"`
	}
	raw, err := json.Marshal(doc.Components.Schemas)
	if err != nil || json.Unmarshal(raw, &shapes) != nil {
		t.Fatal("invalid component schemas")
	}
	list := shapes["ProductVersionList"]
	item := shapes["ProductVersionListItem"]
	count := item.Properties["serviceCount"]
	types, ok := list.Properties["items"].Type.([]any)
	if !ok || !slices.Contains(types, any("array")) || !slices.Contains(types, any("null")) ||
		!slices.Contains(list.Required, "items") || !slices.Contains(list.Required, "total") {
		t.Fatal("list contract must include total and the original nullable array")
	}
	if list.Properties["items"].Items.Ref != "#/components/schemas/ProductVersionListItem" || count.Type != "integer" || count.Minimum == nil || *count.Minimum != 0 || !slices.Contains(item.Required, "serviceCount") {
		t.Fatal("missing required nonnegative integer in list item schema")
	}
	if _, ok := item.Properties["services"]; ok {
		t.Fatal("service details leaked into list schema")
	}
	for name, shape := range shapes {
		if name == "ProductVersion" || name == "VersionProductVersion" {
			if _, ok := shape.Properties["serviceCount"]; ok {
				t.Fatal("detail or import schema changed")
			}
		}
	}
}

func TestProductVersionServiceCountContract(t *testing.T) {
	checkServiceCountContract(t, app.CollectOpenAPIDocument())
}
