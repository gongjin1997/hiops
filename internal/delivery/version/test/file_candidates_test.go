package version_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func execFilesFixture(t *testing.T, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func filesURL(env, id string) string {
	return "/api/v1/environments/" + url.PathEscape(env) + "/product-versions/" + url.PathEscape(id) + "/files"
}

func filePage(t *testing.T, h *sampleproduct.ClusterHarness, endpoint string, want int) version.VersionFileCandidates {
	t.Helper()
	res := h.DoRaw("GET", endpoint, nil, nil)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != want {
		t.Fatalf("file list status %d, want %d", res.StatusCode, want)
	}
	for _, v := range []string{"private-fixture", "storageLocation", "storage_location", "sourceDir", "manifestJson", "content", "signature", "internal-only", "downloadUrl"} {
		if bytes.Contains(b, []byte(v)) {
			t.Fatal("unexpected field or data in file list", v)
		}
	}
	var page version.VersionFileCandidates
	if want != 200 {
		return page
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("missing cache protection")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&page); err != nil || page.Items == nil {
		t.Fatal("invalid page", err)
	}
	for _, x := range page.Items {
		if x.ID == "" || x.ID != x.RelPath || path.Base(x.RelPath) != x.Name || strings.HasPrefix(x.RelPath, "/") || x.Description == "" {
			t.Fatal("bad candidate shape")
		}
		if x.Disabled != (x.DisabledReason != "") || x.Disabled != (x.SHA256 == "") {
			t.Fatal("inconsistent digest or disabled reason")
		}
	}
	return page
}

func seedVisibleVersions(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	execFilesFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,format_version,scope,env_id,status,manifest_sha256,source_dir)
 VALUES ('platform','sample','v2',2,'platform','','ready','sample','private-fixture'),
 ('local','sample','v1',1,'env_local',$1,'ready','sample','private-fixture'),
 ('other','sample','v1',1,'env_local','main','ready','sample','private-fixture'),
 ('busy','sample','v3',2,'platform','','importing','sample','private-fixture'),
 ('empty','sample','v4',2,'platform','','ready','sample','private-fixture')`, h.EnvID)
}

func TestD26VersionFilesMetadataOnlyPostgres(t *testing.T) {
	// The query must work without *any* content, manifest, source-directory,
	// storage-location, or signing columns, even in a read-only SQL session.
	db := testkit.Postgres(t)
	db.SetMaxOpenConns(1)
	execFilesFixture(t, db, `CREATE TABLE delivery_product_versions(id text,scope text,env_id text,status text,format_version integer);
 CREATE TABLE delivery_version_artifacts(version_id text,rel_path text,sha256 text,size_bytes bigint,transferred bool);
 CREATE TABLE delivery_version_scripts(version_id text,script_path text,sha256 text);
 CREATE TABLE delivery_version_files(version_id text,kind text,rel_path text,sha256 text);
 INSERT INTO delivery_product_versions VALUES ('v','platform','','ready',2);
 INSERT INTO delivery_version_artifacts VALUES ('v','/pkg/bundle.zip',repeat('A',64),15,true),('v','/db/init.sql',repeat('b',64),10,true);
 INSERT INTO delivery_version_scripts VALUES ('v','scripts/start.sh',repeat('C',64));
 INSERT INTO delivery_version_files VALUES ('v','sql','db/init.sql',repeat('B',64)),('v','sql_rollback','/db/undo.sql',repeat('d',64)),('v','container_manifest','cfg/web.yaml',repeat('e',64));
 SET default_transaction_read_only = on`)
	var readOnly string
	if err := db.QueryRow("SHOW transaction_read_only").Scan(&readOnly); err != nil || readOnly != "on" {
		t.Fatal("expected read-only connection")
	}
	mux := http.NewServeMux()
	version.NewService(version.Options{DB: db, ProjectAuth: func(_ http.ResponseWriter, r *http.Request, role string) (httpx.Actor, bool) {
		if role != "viewer" || r.PathValue("project") != "sample" {
			t.Fatal("incorrect environment auth")
		}
		return httpx.Actor{}, true
	}}).RegisterRoutes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", filesURL("sample", "v"), nil))
	var result version.VersionFileCandidates
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Items) != 5 || result.NextCursor != "" {
		t.Fatalf("metadata-only status %d, %d entries", w.Code, len(result.Items))
	}
	for _, x := range result.Items {
		if x.Disabled || len(x.SHA256) != 64 || x.SHA256 != strings.ToLower(x.SHA256) {
			t.Fatal("invalid digest")
		}
		switch x.RelPath {
		case "db/init.sql":
			if x.SHA256 != strings.Repeat("b", 64) || x.SizeBytes == nil || *x.SizeBytes != 10 || !strings.Contains(x.Description, "数据库脚本") || !strings.Contains(x.Description, "制品") {
				t.Fatal("invalid merged record")
			}
		case "pkg/bundle.zip":
			if x.SizeBytes == nil || *x.SizeBytes != 15 {
				t.Fatal("size lost")
			}
		case "scripts/start.sh", "db/undo.sql", "cfg/web.yaml":
			if x.SizeBytes != nil {
				t.Fatal("size invented for source without size")
			}
		default:
			t.Fatal("unregistered path")
		}
	}
	t.Log("read-only schema without any content or storage columns: artifacts, scripts, SQL, rollback and manifest, six records -> five paths")
}

func TestD26VersionFilesVisibilityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	execFilesFixture(t, h.DB, `INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,rel_path,sha256,storage_location)
 SELECT 'artifact-'||id,id,'pkg','/'||id||'/file.txt',repeat('1',64),'private-fixture' FROM delivery_product_versions WHERE id IN('local','platform','other','busy')`)
	for _, env := range []string{h.EnvID, "main"} {
		var list struct{ Items []version.ProductVersion }
		h.API("GET", "/api/v1/environments/"+env+"/product-versions?product=sample", nil, 200, &list)
		visible := map[string]bool{}
		for _, v := range list.Items {
			visible[v.ID] = true
		}
		if len(visible) != 3 || !visible["platform"] || !visible["empty"] || visible["local"] != (env == h.EnvID) {
			t.Fatal("unexpected original list")
		}
		for _, id := range []string{"local", "other", "platform", "busy", "empty", "absent"} {
			if !visible[id] {
				filePage(t, h, filesURL(env, id), 404)
				continue
			}
			page := filePage(t, h, filesURL(env, id), 200)
			if id == "empty" {
				if len(page.Items) != 0 || page.NextCursor != "" {
					t.Fatal("visible empty version")
				}
			} else if len(page.Items) != 1 || page.Items[0].ID != id+"/file.txt" {
				t.Fatal("unexpected version metadata")
			}
		}
	}
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]string{"username": "file-reader", "name": "文件候选只读"}, 201, &account)
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+account.Account.ID, map[string]string{"level": "read"}, 200, nil)
	reader := *h
	reader.AdminCookie, reader.CSRFCookie = nil, nil
	filePage(t, &reader, filesURL(h.EnvID, "platform"), 401)
	login := func(password string) {
		t.Helper()
		reader.AdminCookie, reader.CSRFCookie = nil, nil
		res := reader.DoRaw("POST", "/api/v1/login", map[string]string{"username": "file-reader", "password": password}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				reader.AdminCookie = c
			case httpx.CSRFCookieName:
				reader.CSRFCookie = c
			}
		}
		if res.StatusCode != 200 || reader.AdminCookie == nil || reader.CSRFCookie == nil {
			t.Fatal("reader login failed")
		}
	}
	login(account.TemporaryPassword)
	password := "Reader!9" + account.Account.ID
	reader.API("POST", "/api/v1/me/password", map[string]string{"current": account.TemporaryPassword, "new": password}, 200, nil)
	login(password)
	filePage(t, &reader, filesURL(h.EnvID, "platform"), 200)
	filePage(t, &reader, filesURL(h.EnvID, "local"), 200)
	filePage(t, &reader, filesURL(h.EnvID, "other"), 404)
	filePage(t, &reader, filesURL("main", "platform"), 404)
	filePage(t, &reader, filesURL("absent", "platform"), 404)
	// A cursor must not be enough to keep access after membership is removed.
	execFilesFixture(t, h.DB, `INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,rel_path,sha256) VALUES('second','platform','second','extra.txt',repeat('d',64))`)
	first := filePage(t, &reader, filesURL(h.EnvID, "platform")+"?limit=1", 200)
	if first.NextCursor == "" {
		t.Fatal("expected second page")
	}
	next := filesURL(h.EnvID, "platform") + "?cursor=" + url.QueryEscape(first.NextCursor)
	filePage(t, &reader, next, 200)
	filePage(t, h, next, 400)
	h.API("DELETE", "/api/v1/system/environments/"+h.EnvID+"/members/"+account.Account.ID, nil, 200, nil)
	filePage(t, &reader, next, 404)
	t.Log("matched authorized listing for two environments, local V1 confined, shared V2, hidden importing version, empty 200, anonymous 401, changed user cursor 400, nonmember and revoked cursor 404")
}

func TestD26VersionFilesSearchAndCursorPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	endpoint := filesURL(h.EnvID, "platform")
	execFilesFixture(t, h.DB, `INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,rel_path,sha256)
 SELECT 'pkg-'||i,'platform',i::text,'/DB/初始/'||lpad(i::text,3,'0')||'/init.sql',repeat('7',64)
 FROM generate_series(205,1,-1) AS i;
 INSERT INTO delivery_version_scripts(id,version_id,script_name,script_path,sha256) VALUES
 ('dup','platform','dup','DB/初始/200/init.sql',repeat('7',64)),
 ('literal','platform','literal','x/100%_complete.sql',repeat('8',64)),
 ('similar','platform','similar','x/100XXcomplete.sql',repeat('9',64))`)
	if got := filePage(t, h, endpoint, 200); len(got.Items) != 20 || got.NextCursor == "" {
		t.Fatal("expected default page with more results")
	}
	filter := "?q=" + url.QueryEscape(" db/初始 ") + "&limit=200"
	search := endpoint + filter
	first := filePage(t, h, search, 200)
	if len(first.Items) != 200 || first.NextCursor == "" || !strings.Contains(first.Items[199].Description, "脚本") {
		t.Fatal("page must be derived after merging registered paths")
	}
	next := "&cursor=" + url.QueryEscape(first.NextCursor)
	last := filePage(t, h, search+next, 200)
	if len(last.Items) != 5 || last.NextCursor != "" {
		t.Fatal("unexpected tail page")
	}
	for i, item := range append(first.Items, last.Items...) {
		want := fmt.Sprintf("DB/初始/%03d/init.sql", i+1)
		if item.ID != want || item.Name != "init.sql" || item.Disabled {
			t.Fatalf("out of order or duplicate item at position %d", i)
		}
	}
	for _, q := range []string{"%", "_", "100%_Complete", "x/100%"} {
		page := filePage(t, h, endpoint+"?q="+url.QueryEscape(q), 200)
		if len(page.Items) != 1 || page.Items[0].RelPath != "x/100%_complete.sql" || page.NextCursor != "" {
			t.Fatalf("not a literal substring search for %q", q)
		}
	}
	if p := filePage(t, h, endpoint+"?q=nothing", 200); len(p.Items) != 0 || p.NextCursor != "" {
		t.Fatal("unexpected matches")
	}
	for _, query := range []string{"limit=0", "limit=-1", "limit=201", "limit=x", "cursor=bad", "q=%00", "q=%ff", "q=%ZZ", "q=a&q=b", "limit=1&limit=2", "cursor=a&cursor=b", "q=other" + next} {
		filePage(t, h, endpoint+"?"+query, 400)
	}
	filePage(t, h, endpoint+"?cursor="+url.QueryEscape(first.NextCursor)+"&before="+url.QueryEscape(first.NextCursor), 400)
	filePage(t, h, endpoint+"?cursor="+url.QueryEscape(first.NextCursor)+"=", 400)
	filePage(t, h, filesURL("main", "platform")+filter+next, 400)
	filePage(t, h, filesURL(h.EnvID, "local")+filter+next, 400)
	execFilesFixture(t, h.DB, `UPDATE delivery_product_versions SET status='importing' WHERE id='platform'`)
	filePage(t, h, search+next, 404)
	t.Log("205 same-basename paths: default 20, filtered 200 + 5; literal %, _, Chinese and case-insensitive search; scope and visibility checked again on the next page")
}

func TestD26VersionFilesRegisteredPathsAndDigestsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	execFilesFixture(t, h.DB, `INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,rel_path,sha256,size_bytes,transferred) VALUES
 ('a','platform','A','db/conflict.sql',repeat('a',64),43,true),
 ('b','platform','B','db/zero.sql',repeat('A',64),0,true),
 ('c','local','C','legacy/pkg.zip',repeat('B',64),0,false),
 ('d','platform','D','db/missing.sql','',0,false),
 ('e','platform','E','db/malformed.sql',repeat('z',64),0,false),
 ('f','platform','F','db/partial.sql',repeat('a',64),0,false);
 INSERT INTO delivery_version_files(id,version_id,service_name,kind,rel_path,sha256,content) VALUES
 ('sql','platform','one','sql','/db/conflict.sql',repeat('b',64),'private-fixture'),
 ('missing','platform','two','sql','/db/partial.sql','','private-fixture')`)
	invalid := []string{
		"", "/", "//share/file", "///root", ".", "./foo", "..", "../a", "a/..", "a/./b", "a/../b", "a//b", "a/",
		" a", "a ", "a\nb", "a\tb", "D:/win", "a\\b", "https://internal-only/a", "file:/x", "a?b", "a#b",
		"%2e%2e/foo", "a%2Fb", "a%5cb", "%252e%252e/foo", "a%00b",
	}
	for i, p := range invalid {
		execFilesFixture(t, h.DB, `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_path,sha256) VALUES($1,'platform',$1,$2,repeat('d',64))`, fmt.Sprintf("unsafe-%d", i), p)
	}
	got := filePage(t, h, filesURL(h.EnvID, "platform")+"?limit=200", 200)
	if len(got.Items) != 5 || got.NextCursor != "" {
		t.Fatalf("unsafe or missing path, got %d items", len(got.Items))
	}
	for _, x := range got.Items {
		switch x.Name {
		case "zero.sql":
			if x.Disabled || x.SizeBytes == nil || *x.SizeBytes != 0 || x.SHA256 != strings.Repeat("a", 64) {
				t.Fatal("verified empty file misrepresented")
			}
		case "conflict.sql":
			if !x.Disabled || !strings.Contains(x.DisabledReason, "不同") {
				t.Fatal("conflicting digests not reported")
			}
		case "missing.sql", "malformed.sql", "partial.sql":
			if !x.Disabled || !strings.Contains(x.DisabledReason, "有效") {
				t.Fatal("invalid digest did not disable candidate")
			}
		default:
			t.Fatal("unexpected path")
		}
	}
	legacy := filePage(t, h, filesURL(h.EnvID, "local"), 200)
	if len(legacy.Items) != 1 || legacy.Items[0].Disabled || legacy.Items[0].SizeBytes != nil {
		t.Fatal("unknown legacy size was treated as zero")
	}
	t.Logf("skipped %d invalid paths; disabled missing, partial, malformed and conflicting SHA-256; verified zero and unknown V1 size distinguished", len(invalid))
}

func TestD26VersionFilesOpenAPIPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const route = "/environments/{project}/product-versions/{id}/files"
	var runtimeDoc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, http.StatusOK, &runtimeDoc)
	offline := app.CollectOpenAPIDocument()
	for _, doc := range []openapi.Document{runtimeDoc, offline} {
		op, ok := doc.Paths[route]["get"].(map[string]any)
		if !ok || len(doc.Paths[route]) != 1 || op["operationId"] != "listEnvironmentProductVersionFiles" || op["x-hiops-scope"] != string(httpx.ScopeEnvironment) {
			t.Fatal("expected one environment GET operation")
		}
		if got := fmt.Sprint(op["x-hiops-permissions"]); got != "["+perm.PermDeliveryProjectRead+"]" {
			t.Fatalf("unexpected permission %s", got)
		}
		for _, k := range []string{"project", "id"} {
			if findOpenAPIParam(t, op, k, "path")["required"] != true {
				t.Fatalf("missing required path %s", k)
			}
		}
		for _, k := range []string{"q", "cursor", "limit"} {
			p := findOpenAPIParam(t, op, k, "query")
			schema, _ := p["schema"].(map[string]any)
			if p["required"] == true || (k != "limit" && schema["type"] != "string") {
				t.Fatalf("invalid optional parameter %s", k)
			}
			if k == "limit" && (schema["type"] != "integer" || asJSONNumber(t, schema["minimum"]) != 1 || asJSONNumber(t, schema["maximum"]) != 200 || asJSONNumber(t, schema["default"]) != 20) {
				t.Fatal("limit defaults or bounds changed")
			}
		}
		var node any = op
		for _, key := range []string{"responses", "200", "content", "application/json", "schema", "$ref"} {
			m, _ := node.(map[string]any)
			node = m[key]
		}
		if node != "#/components/schemas/VersionFileCandidates" {
			t.Fatalf("unexpected response ref %v", node)
		}
		if doc.Components.Schemas["VersionFileCandidate"] == nil || doc.Components.Schemas["VersionFileCandidates"] == nil {
			t.Fatal("missing candidate schemas")
		}
	}
	t.Log("runtime and offline OpenAPI: environment GET, delivery.project:read, version and project, q/limit/cursor, typed response")
}

func TestD26VersionFilesReadErrorPostgres(t *testing.T) {
	// This isolated schema deliberately has no version tables.
	db := testkit.Postgres(t)
	mux := http.NewServeMux()
	version.NewService(version.Options{DB: db, ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
		return httpx.Actor{}, true
	}}).RegisterRoutes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", filesURL("sample", "v"), nil))
	var body httpx.ErrorEnvelope
	if w.Code != 500 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != httpx.ErrCodeInternal {
		t.Fatal("database error must not be reported as an empty or absent version")
	}
	id, _ := body.Error.Details["requestId"].(string)
	if id == "" || strings.Contains(w.Body.String(), "delivery_") || strings.Contains(w.Body.String(), "SQLSTATE") {
		t.Fatal("expected generic error with correlation id")
	}
}
