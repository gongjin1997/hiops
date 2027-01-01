package sqlfiles_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

const candidates = "/sql-files/candidates"

func list(t *testing.T, h *sampleproduct.ClusterHarness, query string) sqlfiles.SQLFileCandidates {
	t.Helper()
	var page sqlfiles.SQLFileCandidates
	request(t, h, "GET", base(h)+candidates+query, nil, 200, &page, nil)
	if page.Items == nil {
		t.Fatal("items required")
	}
	return page
}

func TestSQLObjectBoundedPostgres(t *testing.T) {
	f := newFixture(t)
	h := f.member
	file(t, h, "fixture", "-- test")
	execFixture(t, h.DB, `INSERT INTO delivery_files(environment_id,key,file_id,updated_by)
 SELECT $1,'script/'||lpad(i::text,3,'0')||'.sql',(SELECT file_id FROM delivery_files WHERE environment_id=$1 AND key='fixture'),'fixture' FROM generate_series(1,430) i`, h.EnvID)
	page := list(t, h, "?limit=200")
	if len(page.Items) != 200 || page.NextCursor == "" || page.Items[199].Path != "script/200.sql" {
		t.Fatal("bounded page")
	}
	t.Log("evidence 430 matching files, first page 200 and cursor")
}

func TestSQLObjectCandidatesPostgres(t *testing.T) {
	f := newFixture(t)
	h := f.member
	before := state(t, h)
	if page := list(t, h, ""); len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatal("empty page")
	}
	file(t, h, sampleKey, sampleBody)
	file(t, h, "目录/1_2.SQL", sampleBody)
	file(t, h, "目录/102.sql", sampleBody)
	file(t, h, "big.sql", strings.Repeat("x", 4<<20))
	file(t, h, "larger.sql", strings.Repeat("x", (4<<20)-1)+"好")
	file(t, h, "empty.sql", "")
	file(t, h, "binary.sql", "x\x00y")
	stored := []string{"a.txt", "a${b}.sql", "long/" + strings.Repeat("x", 510) + ".sql"}
	for _, key := range stored {
		file(t, h, key, sampleBody)
	}
	// Names the library itself refuses.
	invalid := append(stored, "../file.sql", "a//file.sql", "a/./file.sql", "/file.sql", "a/ file.sql", "a\\bad.sql", "test\n.sql", "a\u202eb.sql")
	first := list(t, h, "?limit=1")
	if len(first.Items) != 1 || first.Items[0].Path != "big.sql" || first.Items[0].SizeBytes != 4<<20 || first.NextCursor == "" {
		t.Fatal("first full block")
	}
	tail := list(t, h, "?limit=200&cursor="+url.QueryEscape(first.NextCursor))
	if len(tail.Items) != 4 || tail.NextCursor != "" || tail.Items[0].Path != "larger.sql" || tail.Items[0].SizeBytes != (4<<20)+2 || tail.Items[1].Path != sampleKey {
		t.Fatal("eligibility or pagination", len(tail.Items))
	}
	got := tail.Items[1]
	if got.SQLFile != sourcePrefix+sampleKey || got.SizeBytes != int64(len(sampleBody)) || got.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(sampleBody))) {
		t.Fatal("metadata mismatch")
	}
	if got := list(t, h, "?q=%20UPgrADe%20"); len(got.Items) != 1 || got.Items[0].Path != sampleKey {
		t.Fatal("search")
	}
	if got := list(t, h, "?q=_"); len(got.Items) != 1 || got.Items[0].Path != "目录/1_2.SQL" {
		t.Fatal("literal search")
	}
	for _, tc := range []struct{ query, field string }{
		{"before=old", "query"}, {"pageSize=1", "query"}, {"page=2", "query"}, {"cursor=+", "cursor"},
		{"limit=0", "limit"}, {"q=a&q=b", "q"}, {"q=%00", "q"}, {"limit=201", "limit"}, {"q=%FF", "q"}, {"cursor=x", "cursor"}, {"cursor=x&cursor=y", "cursor"}, {"q=other&cursor=" + first.NextCursor, "cursor"},
	} {
		data := request(t, h, "GET", base(h)+candidates+"?"+tc.query, nil, 400, nil, nil)
		if !bytes.Contains(data, []byte(`"field":"`+tc.field+`"`)) {
			t.Fatal("query field", tc.field)
		}
	}
	for _, key := range []string{"missing.sql", "empty.sql", "binary.sql"} {
		request(t, h, "POST", base(h)+"/templates", template(sourcePrefix+key), 409, nil, nil)
	}
	for _, key := range invalid {
		data := request(t, h, "POST", base(h)+"/templates", template(sourcePrefix+key), 422, nil, nil)
		if !bytes.Contains(data, []byte("steps[0].config.sqlFile")) {
			t.Fatal("invalid key location")
		}
	}
	if before != state(t, h) {
		t.Fatal("rejections changed data")
	}
	request(t, h, "POST", base(h)+"/templates", template(first.Items[0].SQLFile), 201, nil, nil)
	t.Log("evidence multi-block UTF-8 selectable, empty and binary files excluded, invalid paths refused, literal search and cursor boundaries")
}

func TestSQLObjectAuthorizationPostgres(t *testing.T) {
	f := newFixture(t)
	h := f.member
	file(t, h, sampleKey, sampleBody)
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	request(t, &anon, "GET", base(h)+candidates, nil, 401, nil, nil)
	execFixture(t, h.DB, `DELETE FROM iam_memberships WHERE user_id=(SELECT id FROM iam_users WHERE username='admin') AND environment_id='main'`)
	request(t, f.admin, "GET", "/api/v1/system/environments/main/delivery-files", nil, 200, nil, nil)
	before := state(t, h)
	deny := func(who *sampleproduct.ClusterHarness) {
		t.Helper()
		request(t, who, "GET", base(h)+candidates, nil, 403, nil, nil)
		request(t, who, "POST", base(h)+"/templates", template(sourcePrefix+sampleKey), 403, nil, nil)
		request(t, who, "POST", base(h)+"/templates/preview", document{"formatVersion": 1, "template": template(sourcePrefix + sampleKey)}, 403, nil, nil)
	}
	deny(f.admin)
	request(t, f.admin, "PUT", f.role, document{"level": "read"}, 200, nil, nil)
	request(t, h, "GET", "/api/v1/system/environments/main/delivery-files", nil, 200, nil, nil)
	deny(h)
	if before != state(t, h) {
		t.Fatal("unauthorized writes")
	}
	tpl := template("")
	cfg := tpl["steps"].([]document)[0]["config"].(document)
	delete(cfg, "sqlVersion")
	delete(cfg, "sqlFile")
	cfg["sqlContent"] = "-- inline"
	request(t, f.admin, "POST", base(h)+"/templates", tpl, 201, nil, nil)
	t.Log("evidence unauthenticated 401, non-member platform administrator and read member denied candidates create preview 403, old directory read and inline template preserved")
}

func TestSQLObjectEnvironmentPostgres(t *testing.T) {
	f := newFixture(t)
	h := f.member
	file(t, h, sampleKey, sampleBody)
	file(t, h, "second.sql", sampleBody)
	cursor := list(t, h, "?limit=1").NextCursor
	var other struct{ ID string }
	request(t, f.admin, "POST", "/api/v1/system/environments", document{"name": "sql-other", "class": "staging", "stageRoot": t.TempDir() + "/stage"}, 201, &other, nil)
	b := *h
	b.EnvID = other.ID
	registerName(t, &b)
	file(t, &b, sampleKey, "-- other\n")
	request(t, &b, "GET", base(&b)+candidates, nil, 404, nil, nil)
	request(t, &b, "POST", base(&b)+"/templates", template(sourcePrefix+sampleKey), 404, nil, nil)
	request(t, f.admin, "PUT", strings.Replace(f.role, "/main/", "/"+b.EnvID+"/", 1), document{"level": "operate"}, 200, nil, nil)
	request(t, &b, "GET", base(&b)+candidates+"?cursor="+cursor, nil, 400, nil, nil)
	page := list(t, &b, "")
	if len(page.Items) != 1 || page.Items[0].Path != sampleKey || page.Items[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("-- other\n"))) {
		t.Fatal("foreign content")
	}
	request(t, &b, "POST", base(&b)+"/templates", template(sourcePrefix+"second.sql"), 409, nil, nil)
	request(t, &b, "POST", base(&b)+"/templates", template(sourcePrefix+sampleKey), 201, nil, nil)
	t.Log("evidence same key two environments distinct digests, other-only file absent, foreign cursor 400, no membership 404")
}

func TestSQLObjectReadFailurePostgres(t *testing.T) {
	h := newFixture(t).member
	execFixture(t, h.DB, `ALTER TABLE delivery_files RENAME TO missing_files`)
	request(t, h, "GET", base(h)+candidates, nil, 500, nil, nil)
	request(t, h, "POST", base(h)+"/templates", template(sourcePrefix+sampleKey), 500, nil, nil)
}

func TestSQLObjectContractPostgres(t *testing.T) {
	f := newFixture(t)
	var live openapi.Document
	f.admin.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	doc, specs := app.CollectOpenAPIWithSpecs()
	n := 0
	for _, r := range specs {
		if r.Pattern != sqlfiles.Route {
			continue
		}
		n++
		if r.Method != "GET" || r.Scope != httpx.ScopeEnvironment || r.Permission != "deploy.template:write" || r.Request != nil || r.Response == nil {
			t.Fatal("unexpected SQL file route")
		}
	}
	if n != 1 {
		t.Fatal("missing or duplicate SQL file route")
	}
	for _, d := range []openapi.Document{live, doc} {
		raw, _ := json.Marshal(d.Paths[sqlfiles.Route]["get"])
		for _, field := range []string{`"name":"q"`, `"name":"limit"`, `"name":"cursor"`, "delivery.project:read", "#/components/schemas/SQLFileCandidates"} {
			if !bytes.Contains(raw, []byte(field)) {
				t.Fatal("contract", field)
			}
		}
		var item struct {
			Properties map[string]any
			Required   []string
		}
		raw, _ = json.Marshal(d.Components.Schemas["SQLFileCandidate"])
		if json.Unmarshal(raw, &item) != nil || len(item.Properties) != 4 || len(item.Required) != 4 {
			t.Fatal("candidate shape")
		}
		for _, k := range []string{"path", "sqlFile", "sha256", "sizeBytes"} {
			if item.Properties[k] == nil {
				t.Fatal("missing metadata", k)
			}
		}
	}
	t.Log("evidence live and offline route, read constraints, query fields and four required metadata properties")
}

func TestSQLObjectTraversalPostgres(t *testing.T) {
	f := newFixture(t)
	h := f.member
	file(t, h, "fixture", "-- test")
	execFixture(t, h.DB, `INSERT INTO delivery_files(environment_id,key,file_id,updated_by)
 SELECT $1,CASE WHEN i<1 THEN 'a/'||i||'.txt' ELSE 'b/'||lpad(i::text,4,'0')||'.sql' END,(SELECT file_id FROM delivery_files WHERE environment_id=$1 AND key='fixture'),'fixture' FROM generate_series(-224,221) i`, h.EnvID)
	var cursor string
	seen := 0
	for _, limit := range []int{1, 200, 20} {
		page := list(t, h, fmt.Sprintf("?limit=%d&cursor=%s", limit, cursor))
		if len(page.Items) != limit {
			t.Fatal("page size")
		}
		for _, it := range page.Items {
			seen++
			if it.Path != fmt.Sprintf("b/%04d.sql", seen) {
				t.Fatal("wrong key order", seen)
			}
		}
		cursor = page.NextCursor
		if (seen < 221) != (cursor != "") {
			t.Fatal("lookahead missing or excessive")
		}
		if seen == 1 {
			execFixture(t, h.DB, `INSERT INTO iam_memberships(environment_id,user_id,level) SELECT 'main',id,'manage' FROM iam_users WHERE username='admin' ON CONFLICT(environment_id,user_id) DO UPDATE SET level='manage'`)
			if page := list(t, f.admin, "?limit=1"); len(page.Items) != 1 {
				t.Fatal("admin with membership")
			}
			request(t, f.admin, "GET", base(h)+candidates+"?cursor="+cursor, nil, 400, nil, nil)
		}
	}
	t.Log("evidence 225 other files before 221 SQL files, traversal 1/200/20 in order, member-specific cursor")
}
