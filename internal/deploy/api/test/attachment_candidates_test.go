package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

const candidatesRoute = "/environments/{project}/deploy/template-attachments/candidates"

func candidatePath(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/deploy/template-attachments/candidates"
}

func seedCandidate(t *testing.T, h *sampleproduct.ClusterHarness, id, name string, data []byte) {
	t.Helper()
	tx, err := h.EnvDB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = testkit.SeedTemplateAttachment(t.Context(), tx, h.EnvServer().LegacyAppID(), id, name, data, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func candidatePage(t *testing.T, h *sampleproduct.ClusterHarness, path string) deployapi.TemplateAttachmentCandidates {
	t.Helper()
	r := h.DoRaw("GET", path, nil, nil)
	defer r.Body.Close()
	raw, err := io.ReadAll(r.Body)
	if r.StatusCode != 200 || err != nil || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("list status %d", r.StatusCode)
	}
	for _, marker := range []string{"private-marker", "storageLocation", "storage_location", "metadata", "createdBy", "password", "body", "projectId", "appId"} {
		if bytes.Contains(raw, []byte(marker)) {
			t.Fatal("unexpected attachment data")
		}
	}
	var out deployapi.TemplateAttachmentCandidates
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&out) != nil || out.Items == nil {
		t.Fatal("missing items or unexpected response fields")
	}
	var envelope struct{ Items []map[string]any }
	if json.Unmarshal(raw, &envelope) != nil {
		t.Fatal("bad JSON")
	}
	for _, row := range envelope.Items {
		if len(row) != 4 {
			t.Fatal("four fields required")
		}
	}
	if out.NextCursor == "" && bytes.Contains(raw, []byte("nextCursor")) {
		t.Fatal("dangling last cursor")
	}
	return out
}

func TestAttachmentCandidatesEligibilityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	url := candidatePath(h)
	if len(candidatePage(t, h, url).Items) != 0 {
		t.Fatal("expected empty env")
	}
	db := h.EnvDB()
	good := httpx.LegacyFileScheme + "abc123"
	const text = "上线说明\nprivate-marker"
	seedCandidate(t, h, good, "/private-marker/说明.txt", []byte(text))
	writeFixture(t, db, `UPDATE software_artifacts SET digest=upper(digest),size_bytes=2,
 storage_location='private-marker',metadata='{"password":"private-marker"}' WHERE id=$1`, good)
	for _, id := range []string{"wrong-owner", "wrong-project", "kit", "external", "corrupt", "missing", "nul", "binary", "../escape", "[appid]", "/private-marker/path", " bad "} {
		content := []byte(text)
		if id == "nul" {
			content = []byte{'a', 0, 'b'}
		}
		if id == "binary" {
			content = []byte{0xff}
		}
		seedCandidate(t, h, id, "hidden.txt", content)
	}
	writeFixture(t, db, `UPDATE software_artifacts SET app_id='foreign' WHERE id='wrong-owner';
 UPDATE software_artifacts SET project_id='foreign' WHERE id='wrong-project';
 UPDATE software_artifacts SET artifact_type='kitting' WHERE id='kit';
 UPDATE software_artifacts SET storage_kind='object_store' WHERE id='external';
 UPDATE software_artifacts SET digest=repeat('a',64) WHERE id='corrupt';
 UPDATE software_artifacts SET body=NULL WHERE id='missing'`)
	page := candidatePage(t, h, url)
	want := deployapi.TemplateAttachmentCandidate{ID: good, Name: "说明.txt", SHA256: agentproto.ScriptContentDigest(text), SizeBytes: int64(len(text))}
	if !slices.Equal(page.Items, []deployapi.TemplateAttachmentCandidate{want}) || page.NextCursor != "" {
		t.Fatal("eligibility, digest, safe basename or actual size mismatch")
	}
	writeFixture(t, db, `UPDATE software_artifacts SET body=convert_to('later','UTF8') WHERE id=$1`, good)
	if len(candidatePage(t, h, url).Items) != 0 {
		t.Fatal("stale digest still offered")
	}
	t.Log("evidence only verified inline UTF-8, exact owners, actual size, legacy ID, no body, credentials or storage fields")
}

func TestAttachmentCandidatesCursorPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	path := candidatePath(h)
	writeFixture(t, db, `INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,filename,digest,storage_kind,body)
 SELECT 'a'||lpad(n::text,3,'0'),$1,$1,'template_attachment','Read%_Me.txt',
 CASE WHEN n BETWEEN 2 AND 18 OR n>222 THEN 'stale' ELSE encode(sha256('x'::bytea),'hex') END,'inline','x'::bytea
 FROM generate_series(1,231)n`, h.EnvServer().LegacyAppID())
	if len(candidatePage(t, h, path).Items) != 20 {
		t.Fatal("wrong default page")
	}
	filtered := path + "?q=" + url.QueryEscape(" %_mE ")
	page := candidatePage(t, h, filtered+"&limit=1")
	if len(page.Items) != 1 || page.Items[0].ID != "a001" || page.NextCursor == "" {
		t.Fatal("unexpected first item")
	}
	cursor := url.QueryEscape(page.NextCursor)
	next := candidatePage(t, h, filtered+"&limit=200&cursor="+cursor)
	if len(next.Items) != 200 || next.NextCursor == "" {
		t.Fatal("second page should hold 200 valid rows")
	}
	for i, it := range next.Items {
		if it.ID != fmt.Sprintf("a%03d", i+19) {
			t.Fatal("skipped valid row or returned duplicate")
		}
	}
	last := candidatePage(t, h, filtered+"&cursor="+url.QueryEscape(next.NextCursor))
	if len(last.Items) != 4 || last.Items[3].ID != "a222" || last.NextCursor != "" {
		t.Fatal("invalid final page")
	}
	if items := candidatePage(t, h, path+"?q=A222").Items; len(items) != 1 || items[0].ID != "a222" {
		t.Fatal("ID query")
	}
	if len(candidatePage(t, h, path+"?q=x_me").Items) != 0 {
		t.Fatal("wildcard matched")
	}
	for _, q := range []string{"?q=wrong&cursor=" + cursor, "?cursor=bad", "?limit=201", "?limit=0", "?limit=1&limit=2", "?q=%00", "?q=%ff"} {
		var e httpx.ErrorEnvelope
		componentReply(t, h, "GET", path+q, nil, 400, &e)
		if e.Error.Code != httpx.ErrCodeBadRequest || e.Error.Details["field"] == nil {
			t.Fatal("bad query error")
		}
	}
	t.Log("evidence 231 fixtures, valid pages 1/200/4 across 17 invalid rows and 9 trailing invalid rows, literal search, malformed cursor and limit")
}

func TestAttachmentCandidatesPermissionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := candidatePath(h)
	other := *h
	other.EnvID = "main"
	seedCandidate(t, h, "a", "first.txt", []byte("a"))
	seedCandidate(t, h, "b", "second.txt", []byte("b"))
	seedCandidate(t, &other, "a", "other.txt", []byte("other"))
	member, role := configUser(t, h)
	page := candidatePage(t, member, path+"?limit=1")
	if len(page.Items) != 1 || page.Items[0].Name != "first.txt" || page.NextCursor == "" {
		t.Fatal("operator cannot select")
	}
	adminPage := candidatePage(t, h, path+"?limit=1")
	if len(adminPage.Items) != 1 || adminPage.NextCursor == "" {
		t.Fatal("admin cursor")
	}
	componentReply(t, h, "GET", path+"?cursor="+url.QueryEscape(page.NextCursor), nil, 400, nil)
	componentReply(t, &other, "GET", candidatePath(&other)+"?cursor="+url.QueryEscape(adminPage.NextCursor), nil, 400, nil)
	if rows := candidatePage(t, &other, candidatePath(&other)).Items; len(rows) != 1 || rows[0].Name != "other.txt" {
		t.Fatal("cross-environment results")
	}
	componentReply(t, member, "GET", candidatePath(&other), nil, 404, nil)
	h.API("PUT", role, stepMap{"level": "read"}, 200, nil)
	componentReply(t, member, "GET", path+"?cursor="+url.QueryEscape(page.NextCursor), nil, 403, nil)
	h.API("DELETE", role, nil, 200, nil)
	componentReply(t, member, "GET", path, nil, 404, nil)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	componentReply(t, &guest, "GET", path, nil, 401, nil)
	writeFixture(t, h.EnvDB(), `ALTER TABLE software_artifacts RENAME TO hidden_attachments`)
	body := componentReply(t, h, "GET", path, nil, 500, nil)
	if !bytes.Contains(body, []byte("INTERNAL_ERROR")) || bytes.Contains(body, []byte("software_artifacts")) {
		t.Fatal("unsanitized database error")
	}
	t.Log("evidence same ID different env, cross-user/env cursor 400, operator 200, read-only 403, revoked 404, anonymous 401, sanitized SQL 500")
}

func TestAttachmentCandidatesContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	doc, specs := app.CollectOpenAPIWithSpecs()
	count := 0
	for _, r := range specs {
		if r.Pattern == candidatesRoute {
			count++
			if r.Method != http.MethodGet || r.Scope != httpx.ScopeEnvironment || r.Permission != "deploy.template:write" || r.EnvParam != "project" || r.Request != nil || r.Response == nil {
				t.Fatal("wrong route")
			}
		}
	}
	if count != 1 {
		t.Fatal("unexpected routes")
	}
	for _, d := range []openapi.Document{live, doc} {
		raw, _ := json.Marshal(d.Paths[candidatesRoute]["get"])
		for _, k := range []string{`"name":"q"`, `"name":"cursor"`, `"name":"limit"`, "#/components/schemas/TemplateAttachmentCandidates"} {
			if !strings.Contains(string(raw), k) {
				t.Fatal("missing candidate parameter or schema")
			}
		}
	}
	for _, k := range []string{"TemplateAttachmentCandidates", "TemplateAttachmentCandidate"} {
		a, _ := json.Marshal(live.Components.Schemas[k])
		b, _ := json.Marshal(doc.Components.Schemas[k])
		if !bytes.Equal(a, b) || string(a) == "null" {
			t.Fatal("runtime schema mismatch")
		}
	}
	props := live.Components.Schemas["TemplateAttachmentCandidate"].(map[string]any)["properties"].(map[string]any)
	if len(props) != 4 || !reflect.DeepEqual(props["sizeBytes"].(map[string]any)["type"], "integer") {
		t.Fatal("unexpected projection")
	}
}

func TestAttachmentCandidatesSizeBoundaryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	// Generate bounded fixtures server-side. Do not upload files or run a step.
	writeFixture(t, db, `INSERT INTO software_artifacts(id,app_id,project_id,artifact_type,filename,storage_kind,size_bytes,body,digest)
 SELECT ref,$1,$1,'template_attachment','note.txt','inline',1,content,encode(sha256(content),'hex')
 FROM (SELECT ref, convert_to(repeat('z',n),'UTF8') AS content
 FROM (VALUES ('at-limit',$2::int), ('over-limit',$2::int+1), ('zero',0)) b(ref,n)) f`, h.EnvServer().LegacyAppID(), contract.MaxArchive)
	page := candidatePage(t, h, candidatePath(h))
	if len(page.Items) != 2 || page.Items[0].ID != "at-limit" || page.Items[0].SizeBytes != contract.MaxArchive || page.Items[1].ID != "zero" || page.Items[1].SizeBytes != 0 || page.Items[1].SHA256 != agentproto.ScriptContentDigest("") {
		t.Fatal("eligibility must follow actual byte length, digest and non-null body")
	}
	t.Log("evidence actual sizes 0 and 33554432 accepted, 33554433 excluded despite declared size 1")
}
