package k8s_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/testkit/sampleproduct"
)

func snapshotFixture(t *testing.T) (*sampleproduct.ClusterHarness, *sampleproduct.ClusterHarness, string) {
	t.Helper()
	admin, h, role := catalogFixture(t)
	catalogExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,param_snapshot_id,created_at)
 SELECT 'p-'||lpad(n::text,3,'0'),$1,CASE WHEN n=1 THEN 'End %_Project' WHEN n=2 THEN 'End OtherProject' WHEN n=3 THEN '测试工程' ELSE 'project '||n END,
 'sample','deploy','planned','snap-'||lpad(n::text,3,'0'),'2026-01-01 10:00:00+00'::timestamptz+(n/20)*interval '1 microsecond'
 FROM generate_series(1,221) n`, h.EnvID)
	catalogExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,param_snapshot_id)
 SELECT 'foreign-'||n,'main','outside-'||n,'sample','deploy','planned','foreign-ref-'||n FROM generate_series(1,225) n`)
	catalogExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,param_snapshot_id) VALUES
 ('different',$1,'other product','other','deploy','planned','different-snapshot'),
 ('empty',$1,'absent','sample','deploy','draft',''),
 ('missing',$1,'broken','sample','deploy','planned','dangling'),
 ('stolen',$1,'mismatched','sample','deploy','planned','snap-001'),
 ('invalid',$1,'old','sample','deploy','planned','current'),
 ('invalid-2',$1,'old2','sample','deploy','planned',' Current '),
 ('invalid-3',$1,'old3','sample','deploy','planned','CURRENT'),
 ('invalid-4',$1,'old4','sample','deploy','planned','bad/ref'),
 ('invalid-5',$1,'old5','sample','deploy','planned',chr(12288)||'current'||chr(160)),
 ('invalid-6',$1,'old6','sample','deploy','planned',chr(160))`, h.EnvID)
	catalogExec(t, h.DB, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
 SELECT param_snapshot_id,id,'private-fixture','private-fixture','["private-fixture"]' FROM delivery_v2_projects
 WHERE id NOT IN ('stolen','missing','empty');
 INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc)
 VALUES ('orphan-history','p-001','private-fixture','private-fixture'),('other-owner','p-002','private-fixture','private-fixture');
 UPDATE delivery_v2_projects SET param_snapshot_id='other-owner' WHERE id='stolen'`)
	return admin, h, role
}

func snapshotURL(h *sampleproduct.ClusterHarness) string {
	return catalogURL(h, "web", "snapshots") + "?revisionId=rev-old&versionId=v-001"
}

func snapshotPage(t *testing.T, h *sampleproduct.ClusterHarness, path string) k8s.ManifestPreviewSnapshots {
	t.Helper()
	var p k8s.ManifestPreviewSnapshots
	data := catalogGET(t, h, path, 200, &p)
	if p.Items == nil || bytes.Contains(data, []byte(`"nextCursor"`)) != (p.NextCursor != "") {
		t.Fatal("snapshot envelope")
	}
	for _, key := range []string{"projectId", "name", "envId", "product", "paramSnapshotId"} {
		if bytes.Count(data, []byte(`"`+key+`":`)) != len(p.Items) {
			t.Fatal("missing property", key)
		}
	}
	return p
}

func TestPreviewSnapshotsLimitPostgres(t *testing.T) {
	_, h, _ := snapshotFixture(t)
	path := snapshotURL(h) + "&limit=200"
	first := snapshotPage(t, h, path)
	if len(first.Items) != 200 || first.NextCursor == "" {
		t.Fatal("first page")
	}
	last := snapshotPage(t, h, path+"&cursor="+url.QueryEscape(first.NextCursor))
	if len(last.Items) != 21 || last.NextCursor != "" {
		t.Fatal("tail page")
	}
	for i, it := range append(first.Items, last.Items...) {
		n := 221 - i
		if it.ProjectID != fmt.Sprintf("p-%03d", n) || it.ParamSnapshotID != fmt.Sprintf("snap-%03d", n) || it.Product != "sample" || it.EnvID != h.EnvID {
			t.Fatal("unexpected snapshot", i)
		}
	}
	t.Log("evidence 225 foreign projects ahead, wrong product, current and invalid aliases, stale, absent and other-owned snapshots excluded before limit, 200+21 complete")
}

func TestPreviewSnapshotsSearchPostgres(t *testing.T) {
	_, h, _ := snapshotFixture(t)
	path := snapshotURL(h)
	cursor := ""
	for i := 0; i < 12; i++ {
		p := snapshotPage(t, h, path+"&q=%20SNAP-%20&cursor="+url.QueryEscape(cursor))
		want := 20
		if i == 11 {
			want = 1
		}
		if len(p.Items) != want || (p.NextCursor == "") != (i == 11) {
			t.Fatal("default page", i)
		}
		for j, it := range p.Items {
			if it.ProjectID != fmt.Sprintf("p-%03d", 221-i*20-j) {
				t.Fatal("page order")
			}
		}
		cursor = p.NextCursor
	}
	for _, q := range []string{"End %_Project", "%_", "end %_project", "SNAP-001", " snap-001 "} {
		p := snapshotPage(t, h, path+"&q="+url.QueryEscape(q))
		if len(p.Items) != 1 || p.NextCursor != "" || p.Items[0] != (k8s.ManifestPreviewSnapshot{ProjectID: "p-001", Name: "End %_Project", EnvID: h.EnvID, Product: "sample", ParamSnapshotID: "snap-001"}) {
			t.Fatal("wrong search result")
		}
	}
	if p := snapshotPage(t, h, path+"&q="+url.QueryEscape("测试")); len(p.Items) != 1 || p.Items[0].ProjectID != "p-003" {
		t.Fatal("unicode search")
	}
	for _, term := range []string{"current", "other-owner", "orphan-history", "dangling", "different-snapshot", "outside-"} {
		if p := snapshotPage(t, h, path+"&q="+term); len(p.Items) != 0 || p.NextCursor != "" {
			t.Fatal("unselectable snapshot")
		}
	}
	// Changing the project's pointer must remove the old row, not retain history.
	catalogExec(t, h.DB, `UPDATE delivery_v2_projects SET param_snapshot_id='orphan-history' WHERE id='p-001'`)
	if len(snapshotPage(t, h, path+"&q=snap-001").Items) != 0 {
		t.Fatal("old pointer")
	}
	if p := snapshotPage(t, h, path+"&q=orphan-history"); len(p.Items) != 1 || p.Items[0].ProjectID != "p-001" {
		t.Fatal("new pointer")
	}
	t.Log("evidence page 12 and project name and snapshot ID agree, literal percent underscore and Unicode, project pointer change immediately rechecked")
}

func TestPreviewSnapshotsPartialRetryPostgres(t *testing.T) {
	_, h, _ := snapshotFixture(t)
	catalogExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,target_kind,action,param_snapshot_id) VALUES
 ('web','p-001',$1,'web','container:sample/web','container','upgrade','orphan-history'),
 ('job','p-001',$1,'job','container:sample/job','container','upgrade','snap-001'),
 ('host','p-001',$1,'web','node-b','host','upgrade','snap-001')`, h.EnvID)
	path := snapshotURL(h) + "&q="
	for _, q := range []string{"End %_Project", "orphan-history"} {
		page := snapshotPage(t, h, path+url.QueryEscape(q))
		if len(page.Items) != 1 || page.Items[0].ProjectID != "p-001" || page.Items[0].ParamSnapshotID != "orphan-history" {
			t.Fatal("retained container lost its own deployment snapshot")
		}
	}
	if len(snapshotPage(t, h, path+"snap-001").Items) != 0 {
		t.Fatal("host retry replaced the container parameters")
	}
	catalogExec(t, h.DB, `UPDATE delivery_v2_plan_items SET param_snapshot_id='snap-001' WHERE id='web'`)
	if len(snapshotPage(t, h, path+"snap-001").Items) != 1 || len(snapshotPage(t, h, path+"orphan-history").Items) != 0 {
		t.Fatal("new container attempt did not replace the preview candidate")
	}
}

func TestPreviewSnapshotsEligibilityPostgres(t *testing.T) {
	_, h, _ := snapshotFixture(t)
	base := catalogURL(h, "web", "snapshots")
	path := base + "?revisionId=rev-old&versionId="
	for _, version := range []string{"other", "source", "external-1", "unknown", "host", "another"} {
		catalogGET(t, h, path+version, 404, nil)
	}
	for _, rev := range []string{"rev-ignored", "rev-pending", "rev-else", "rev-api", "unknown"} {
		catalogGET(t, h, base+"?revisionId="+rev+"&versionId=v-001", 404, nil)
	}
	catalogGET(t, h, base+"?revisionId=rev-now&versionId=other", 404, nil)
	if p := snapshotPage(t, h, path+"v-002&q=snap-001"); len(p.Items) != 1 {
		t.Fatal("visible local version")
	}
	if p := snapshotPage(t, h, catalogURL(h, "api + 1", "snapshots")+"?revisionId=rev-api&versionId=another&q=snap-001"); len(p.Items) != 1 {
		t.Fatal("encoded service")
	}
	first := snapshotPage(t, h, path+"v-002&limit=1")
	next := path + "v-002&cursor=" + url.QueryEscape(first.NextCursor)
	catalogExec(t, h.DB, `UPDATE delivery_version_services SET deploy_mode='host' WHERE version_id='v-002'`)
	catalogGET(t, h, next, 404, nil)
	catalogExec(t, h.DB, `UPDATE delivery_version_services SET deploy_mode='container' WHERE version_id='v-002';
 UPDATE delivery_k8s_manifest_revisions SET status='ignored' WHERE id='rev-old'`)
	catalogGET(t, h, next, 404, nil)
	t.Log("evidence selected local v1 or shared v2, service, mode, saved revision, source product, selected version and revision status rechecked on every page")
}

func TestPreviewSnapshotsAccessPostgres(t *testing.T) {
	admin, h, role := snapshotFixture(t)
	path := snapshotURL(h)
	first := snapshotPage(t, h, path+"&limit=1")
	c := url.QueryEscape(first.NextCursor)
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	catalogGET(t, &anon, path, 401, nil)
	catalogExec(t, h.DB, `DELETE FROM iam_memberships WHERE environment_id=$1 AND user_id=(SELECT id FROM iam_users WHERE username='admin')`, h.EnvID)
	catalogGET(t, admin, path, 403, nil)
	catalogExec(t, h.DB, `INSERT INTO iam_memberships(environment_id,user_id,level) SELECT $1,id,'read' FROM iam_users WHERE username='admin'`, h.EnvID)
	catalogGET(t, admin, path, 200, nil)
	catalogGET(t, admin, path+"&cursor="+c, 400, nil)
	catalogGET(t, h, strings.Replace(path, "v-001", "v-002", 1)+"&cursor="+c, 400, nil)
	catalogGET(t, h, strings.Replace(path, "rev-old", "rev-now", 1)+"&cursor="+c, 400, nil)
	catalogGET(t, h, path+"&q=changed&cursor="+c, 400, nil)
	list := catalogURL(h, "web", "versions") + "?revisionId=rev-old"
	catalogGET(t, h, list+"&cursor="+c, 400, nil)
	versions := versionPage(t, h, list+"&limit=1")
	catalogGET(t, h, path+"&cursor="+url.QueryEscape(versions.NextCursor), 400, nil)
	admin.API("DELETE", role, nil, 200, nil)
	catalogGET(t, h, path+"&cursor="+c, 404, nil)
	t.Log("evidence 401 anonymous, 403 non-member admin, 400 wrong subject, purpose, version, revision or query, 404 revoked")
}

func TestPreviewSnapshotsQueryPostgres(t *testing.T) {
	_, h, _ := snapshotFixture(t)
	base := catalogURL(h, "web", "snapshots") + "?"
	for _, tc := range []struct{ query, field string }{
		{"versionId=v-001", "revisionId"}, {"revisionId=rev-old", "versionId"}, {"revisionId=rev-old&versionId=", "versionId"},
		{"revisionId=rev-old&versionId=v-001&versionId=v-002", "versionId"}, {"revisionId=rev-old&versionId=%00", "versionId"},
		{"revisionId=rev-old&versionId=v-001&q=%FF", "q"}, {"revisionId=rev-old&versionId=v-001&limit=201", "limit"},
		{"revisionId=rev-old&versionId=v-001&cursor=x", "cursor"}, {"revisionId=rev-old&versionId=v-001&product=other", "query"},
	} {
		data := catalogGET(t, h, base+tc.query, 400, nil)
		if !bytes.Contains(data, []byte(`"field":"`+tc.field+`"`)) {
			t.Fatal("wrong field", tc.field)
		}
	}
	catalogExec(t, h.DB, `ALTER TABLE delivery_v2_param_snapshots RENAME TO hidden_snapshots`)
	catalogGET(t, h, snapshotURL(h), 500, nil)
	catalogGET(t, h, base+"revisionId=rev-old&versionId=host", 404, nil)
	t.Log("evidence invalid, missing, duplicate selectors and client product rejected, version validated before snapshot access, sanitized 500")
}

func TestPreviewSnapshotsMetadataPostgres(t *testing.T) {
	db, mux := minimalPreviewCatalog(t)
	catalogExec(t, db, `CREATE TABLE delivery_v2_projects(id text,name text,environment_id text,product text,param_snapshot_id text,created_at timestamptz);
 CREATE TABLE delivery_v2_param_snapshots(id text,project_id text);
 CREATE TABLE delivery_v2_plan_items(project_id text,environment_id text,service_name text,target_key text,target_kind text,param_snapshot_id text);
 INSERT INTO delivery_v2_projects VALUES ('p1','a','one','sample','s1',now()),('p2','b','one','sample','s2',now());
 INSERT INTO delivery_v2_param_snapshots VALUES ('s1','p1'),('s2','p2');
 SET default_transaction_read_only=on`)
	const path = "/api/v1/environments/one/k8s/manifests/sample/web/preview/snapshots?revisionId=r&versionId=v1&limit=1"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	var p k8s.ManifestPreviewSnapshots
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || len(p.Items) != 1 || p.NextCursor == "" {
		t.Fatal("read-only projection", w.Code)
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", strings.Replace(path, "/one/", "/two/", 1)+"&cursor="+p.NextCursor, nil))
	if w.Code != 400 {
		t.Fatal("environment cursor")
	}
	t.Log("evidence minimal snapshot relation has only id and project_id, read-only transaction, no parameter or manifest data or cluster tables")
}

func TestPreviewSnapshotsContractPostgres(t *testing.T) {
	checkCatalogContract(t, "/environments/{environment}/k8s/manifests/{product}/{service}/preview/snapshots", "ManifestPreviewSnapshots", "ManifestPreviewSnapshot", []string{"projectId", "name", "envId", "product", "paramSnapshotId"}, []string{"revisionId", "versionId"})
	t.Log("evidence live and offline snapshot contract and original preview route")
}
