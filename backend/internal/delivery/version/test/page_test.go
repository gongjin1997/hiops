package version_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

// Newer importing rows are deliberately placed before all valid
// rows. Tie timestamps inside each page, with a microsecond across groups.
func seedLibraryPages(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	execVersionFixture(t, h.DB, `INSERT INTO delivery_product_versions
 (id,product,version,name,status,created_at,manifest_sha256,description,signature)
 SELECT 'v-'||lpad(n::text,3,'0'),'sample',CASE WHEN n=1 THEN 'Build.Tail' ELSE 'release-'||n END,
 CASE WHEN n=1 THEN 'End %_Note' WHEN n=2 THEN 'End XXXNote' WHEN n=3 THEN '测试版本' ELSE '' END,
 'ready',
 '2026-01-01 10:00:00+00'::timestamptz+(n/20)*interval '1 microsecond',
 'digest','description','private-fixture'
 FROM generate_series(1,221) n`)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,name,status,created_at,manifest_sha256)
 SELECT 'busy-'||n,'sample','invisible-'||n,'private-fixture','importing','2026-05-01','x' FROM generate_series(1,225) n`)
}

func readLibraryPage(t *testing.T, c versionClient, path string) version.ProductVersionList {
	t.Helper()
	res := c.h.DoRaw("GET", path, nil, c.headers)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("version page response", res.StatusCode)
	}
	if bytes.Contains(raw, []byte("private-fixture")) {
		t.Fatal("non-display data")
	}
	var p version.ProductVersionList
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || p.Items == nil {
		t.Fatal("invalid envelope")
	}
	if bytes.Contains(raw, []byte(`"nextCursor"`)) != (p.NextCursor != "") {
		t.Fatal("cursor shape")
	}
	for _, k := range []string{"id", "product", "version", "name"} {
		if bytes.Count(raw, []byte(`"`+k+`":`)) != len(p.Items) {
			t.Fatal("missing required field", k)
		}
	}
	return p
}

func TestVersionLibraryPagesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedLibraryPages(t, h)
	c := versionClient{h: h}
	env := n06List(h.EnvID)
	execVersionFixture(t, h.DB, "UPDATE delivery_product_versions SET disabled_at=now() WHERE id='v-001'")
	for _, base := range []string{env, n06System} {
		for _, query := range []string{"pageSize=1", "before=other", "limit=0", "limit=201", "limit=abc", "product=p&product=p", "versionId=v-001&versionId=v-002"} {
			c.get(t, base+"?"+query, 400, nil)
		}
		var first, tail, search version.ProductVersionList
		path := base + "?limit=200&product=sample"
		c.get(t, path, 200, &first)
		if first.Total != 200 || len(first.Items) != 200 || first.Items[199].ID != "v-022" || first.NextCursor == "" {
			t.Fatalf("%s first page total=%d, cursor=%t", base, first.Total, first.NextCursor != "")
		}
		token := url.QueryEscape(first.NextCursor)
		c.get(t, path+"&cursor="+token, 200, &tail)
		if tail.Total != 21 || len(tail.Items) != 21 || tail.NextCursor != "" || tail.Items[20].DisabledAt == nil {
			t.Fatalf("%s last page total=%d", base, tail.Total)
		}
		for i, v := range append(first.Items, tail.Items...) {
			if v.ID != fmt.Sprintf("v-%03d", 221-i) {
				t.Fatalf("unexpected row %d %s", i, v.ID)
			}
		}
		c.get(t, path+"&q=%20EnD%20%25_Note%20", 200, &search)
		if search.Total != 1 || len(search.Items) != 1 || search.Items[0].ID != "v-001" || search.NextCursor != "" {
			t.Fatal("literal name filter must run before limit")
		}
		var selected version.ProductVersionList
		c.get(t, base+"?limit=1&versionId=v-001", 200, &selected)
		if len(selected.Items) != 1 || selected.Items[0].ID != "v-001" || selected.Items[0].DisabledAt == nil || selected.NextCursor != "" {
			t.Fatal("must locate a disabled version beyond page one without dropping its status")
		}
		for _, query := range []string{"versionId=busy-1", "versionId=v-001&product=other", "versionId=v-001&q=release", "versionId=none"} {
			var empty version.ProductVersionList
			c.get(t, base+"?"+query, 200, &empty)
			if len(empty.Items) != 0 || empty.Total != 0 {
				t.Fatalf("unexpected exact version match for %s", query)
			}
		}
		for _, prefix := range []string{base + "?product=other&", path + "&q=build&", path + "&versionId=v-001&"} {
			c.get(t, prefix+"cursor="+token, 400, nil)
		}
	}
	var at version.ProductVersionList
	c.get(t, env+"?limit=1", 200, &at)
	execVersionFixture(t, h.DB, "DELETE FROM delivery_product_versions WHERE id='v-221'")
	var next version.ProductVersionList
	c.get(t, env+"?limit=1&cursor="+url.QueryEscape(at.NextCursor), 200, &next)
	if len(next.Items) != 1 || next.Items[0].ID != "v-220" {
		t.Fatal("cursor relied on a deleted row")
	}
	c.get(t, n06System+"?cursor="+url.QueryEscape(at.NextCursor), 400, nil)
	c.get(t, env+"?cursor=oops", 400, nil)
}

func TestVersionLibraryLimitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedLibraryPages(t, h)
	c := versionClient{h: h}
	path := n06List(h.EnvID) + "?limit=200"
	first := readLibraryPage(t, c, path)
	if len(first.Items) != 200 || first.NextCursor == "" {
		t.Fatal("first page")
	}
	last := readLibraryPage(t, c, path+"&cursor="+url.QueryEscape(first.NextCursor))
	if len(last.Items) != 21 || last.NextCursor != "" {
		t.Fatal("tail page")
	}
	for i, v := range append(first.Items, last.Items...) {
		if v.ID != fmt.Sprintf("v-%03d", 221-i) {
			t.Fatal("wrong visible sequence", i)
		}
	}
	t.Log("evidence 225 newer importing rows excluded first, 200 plus 21 exact visible sequence")
}
func TestVersionLibrarySearchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedLibraryPages(t, h)
	c := versionClient{h: h}
	path := n06List(h.EnvID)
	next := ""
	for i := 0; i < 5; i++ {
		p := readLibraryPage(t, c, path+"?q=%20SamPLe%20&cursor="+url.QueryEscape(next))
		want := 50
		if i == 4 {
			want = 21
		}
		if len(p.Items) != want || (p.NextCursor == "") != (i == 4) {
			t.Fatal("default page", i)
		}
		for j, row := range p.Items {
			if row.ID != fmt.Sprintf("v-%03d", 221-50*i-j) {
				t.Fatal("default order")
			}
		}
		next = p.NextCursor
	}
	for _, q := range []string{"End %_Note", "end %_note", "%_", "build.TAIL", "  .Tail  ", "%"} {
		p := readLibraryPage(t, c, path+"?q="+url.QueryEscape(q))
		if len(p.Items) != 1 || p.NextCursor != "" || p.Items[0].ID != "v-001" || p.Items[0].Name != "End %_Note" || p.Items[0].Product != "sample" || p.Items[0].Version != "Build.Tail" {
			t.Fatal("search", q)
		}
	}
	if p := readLibraryPage(t, c, path+"?q="+url.QueryEscape("测试")); len(p.Items) != 1 || p.Items[0].ID != "v-003" {
		t.Fatal("unicode search")
	}
	if p := readLibraryPage(t, c, path+"?q=invisible"); len(p.Items) != 0 || p.NextCursor != "" {
		t.Fatal("empty")
	}
	t.Log("evidence 5 default pages in stable order, row 221 selected by product, literal name or version")
}

func TestVersionLibraryScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedLibraryPages(t, h)
	c := versionClient{h: h}
	user, uid := n06Account(t, h, "version-picker", h.EnvID, "read")
	anonymous := *h
	anonymous.AdminCookie, anonymous.CSRFCookie = nil, nil
	path := n06List(h.EnvID)
	versionClient{h: &anonymous}.get(t, path, 401, nil)
	user.get(t, n06List("main"), 404, nil)
	first := readLibraryPage(t, user, path+"?limit=1")
	if first.NextCursor == "" || len(first.Items) != 1 {
		t.Fatal("no cursor")
	}
	next := path + "?cursor=" + url.QueryEscape(first.NextCursor)
	c.get(t, next, 400, nil)
	admin := readLibraryPage(t, c, path+"?limit=1")
	c.get(t, n06List("main")+"?cursor="+url.QueryEscape(admin.NextCursor), 400, nil)
	user.get(t, next+"&q=sample", 400, nil)
	// An old cursor never confers access to the preceding row or to a
	// version that ceased to be visible. No anchor lookup is necessary.
	execVersionFixture(t, h.DB, `DELETE FROM delivery_product_versions WHERE id='v-221';
 UPDATE delivery_product_versions SET status='importing' WHERE id='v-220'`)
	more := readLibraryPage(t, user, next+"&limit=2")
	if len(more.Items) != 2 || more.Items[0].ID != "v-219" || more.Items[1].ID != "v-218" {
		t.Fatal("eligibility or tie-break changed")
	}
	h.API("DELETE", "/api/v1/system/environments/"+h.EnvID+"/members/"+uid, nil, 200, nil)
	user.get(t, next, 404, nil)
	t.Log("evidence anonymous 401, nonmember 404, account environment query and view mismatches 400, removed anchor and visibility changes honored, revoked 404")
}

func TestVersionLibraryQueryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedLibraryPages(t, h)
	c := versionClient{h: h}
	path := n06List(h.EnvID)
	cursor := readLibraryPage(t, c, path+"?limit=1").NextCursor
	var raw map[string]any
	if httpx.DecodeCursor(cursor, &raw) != nil {
		t.Fatal("expected cursor")
	}
	raw["id"] = "other"
	for _, tc := range []struct{ query, field string }{
		{"before=old", "query"}, {"pageSize=1", "query"}, {"product=a&product=b", "product"},
		{"limit=201", "limit"}, {"limit=-1", "limit"}, {"limit=0", "limit"}, {"limit=1&limit=2", "limit"}, {"limit=x", "limit"},
		{"cursor=!!!", "cursor"}, {"cursor=" + cursor + "&cursor=a", "cursor"}, {"cursor=" + httpx.EncodeCursor(raw), "cursor"},
		{"q=a&q=b", "q"}, {"q=%00", "q"}, {"q=%FF", "q"}, {"q=%zz", "q"},
	} {
		data := c.get(t, path+"?"+tc.query, 400, nil)
		if !bytes.Contains(data, []byte(`"field":"`+tc.field+`"`)) {
			t.Fatal("wrong query error", tc.field)
		}
	}
	execVersionFixture(t, h.DB, `ALTER TABLE delivery_product_versions RENAME TO unavailable_versions`)
	data := c.get(t, path, 500, nil)
	for _, bad := range []string{"delivery_product_versions", "SELECT", "pq:", "private-fixture", "items"} {
		if bytes.Contains(data, []byte(bad)) {
			t.Fatal("internal diagnostic")
		}
	}
	t.Log("evidence field errors, invalid UTF-8, zero byte, duplicate and altered cursor, storage error sanitized")
}

func TestOnlyVersionLibraryContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	doc, _ := app.CollectOpenAPIWithSpecs()
	for _, d := range []openapi.Document{live, doc} {
		for _, base := range []string{"/environments/{environment}/product-versions", "/system/product-versions"} {
			if _, ok := d.Paths[base+"/candidates"]; ok {
				t.Fatal("duplicate picker path", base)
			}
			data, err := json.Marshal(d.Paths[base])
			for _, param := range []string{"q", "product", "versionId", "cursor", "limit"} {
				if err != nil || !bytes.Contains(data, []byte(`"name":"`+param+`"`)) {
					t.Fatalf("missing %s filter: %s", base, param)
				}
			}
		}
	}
}
