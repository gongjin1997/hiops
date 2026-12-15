package templateusage_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

func runGroupPath(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/deploy/run-groups"
}

type pageItem struct {
	ID, Name, Version, Revision, UpdatedByName, VisibilityScope string
	DeployCount                                                 *int64
	Steps, Members                                              []json.RawMessage
}

func pageRows(t *testing.T, h *sampleproduct.ClusterHarness, endpoint string, page, size, total, tab, want int) []pageItem {
	t.Helper()
	raw := read(t, h, endpoint, 200)
	var result struct {
		Items                           []pageItem
		Page, PageSize, Total, TabTotal *int
	}
	if json.Unmarshal(raw, &result) != nil || result.Items == nil || result.Page == nil || result.PageSize == nil || result.Total == nil || result.TabTotal == nil {
		t.Fatal("incomplete page")
	}
	if *result.Page != page || *result.PageSize != size || *result.Total != total || *result.TabTotal != tab || len(result.Items) != want {
		t.Fatalf("got page=%d size=%d total=%d tab=%d rows=%d, want %d %d %d %d %d", *result.Page, *result.PageSize, *result.Total, *result.TabTotal, len(result.Items), page, size, total, tab, want)
	}
	return result.Items
}

func legacyRows(t *testing.T, h *sampleproduct.ClusterHarness, endpoint string, want int) {
	t.Helper()
	raw := read(t, h, endpoint, 200)
	var result map[string][]pageItem
	if json.Unmarshal(raw, &result) != nil || len(result) != 1 || result["items"] == nil || len(result["items"]) != want {
		t.Fatal("legacy envelope or limit changed")
	}
}

func seedPage(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	db := h.EnvDB()
	app := h.EnvServer().LegacyAppID()
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload)
 SELECT 'dp_appmodel_t','t-'||n,jsonb_build_object('appId',$1::text,'name',CASE WHEN n=1 THEN 'End %_Note' ELSE 'Template '||n END,
 'version',CASE WHEN n=1 THEN 'Build.Tail' ELSE 'v2' END,'deployNum',19,'updatedBy','page-editor',
 'steps','[{"name":"start","type":"startStep"}]'::jsonb)
 FROM generate_series(1,221)n ORDER BY n`, app)
	fixture(t, db, `INSERT INTO deploy_template_versions(id,payload) VALUES
 ('t-1','{"latestVersion":"old","versions":[{"version":"old","name":"HistoryOnly","deployNum":7},{"amVersion":"Build.Tail","deployNum":"3"}]}');
 INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_stack_v1','root','{"templateId":"t-1","templateVersion":"Build.Tail","members":[{"templateId":"t-1","templateVersion":"Build.Tail"}]}'),
 ('dp_stack_v1','member','{"members":[{"templateId":"t-1","templateVersion":"Build.Tail"},{"templateId":"t-1","templateVersion":"Build.Tail"}]}'),
 ('dp_stack_v1','other','{"templateId":"t-1","templateVersion":"old"}')`)
	fixture(t, db, `INSERT INTO deploy_run_groups(family,id,payload)
 SELECT 'dp_appgroup_t','g-'||n,jsonb_build_object('appId',$1::text,'name',CASE WHEN n=1 THEN 'End %_Group' ELSE 'Group '||n END,
 'members','[{"templateId":"t-1","templateVersion":"Build.Tail","name":"MemberOnly"}]'::jsonb)
 FROM generate_series(1,113)n ORDER BY n`, app)
}

// These rows pass a top-level appId SQL predicate. Only readHistory and
// boundRecord can exclude them without changing the existing policy.
func hideFirstPage(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload)
 SELECT 'dp_appmodel_t','bad-t-'||n,jsonb_build_object('appId',$1::text,'appid','wrong','name','private-marker','version','v1')
 FROM generate_series(1,221)n`, h.EnvServer().LegacyAppID())
	fixture(t, db, `INSERT INTO deploy_run_groups(family,id,payload)
 SELECT 'dp_appgroup_t','bad-g-'||n,jsonb_build_object('appId',$1::text,'name','private-marker',
 'members','[{"envId":"wrong","templateId":"t-1"}]'::jsonb) FROM generate_series(1,113)n`, h.EnvServer().LegacyAppID())
}

func TestDeployPagingBoundedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	reader := visibilityViewer(t, h, "page-editor", h.EnvID)
	seedPage(t, h)
	hideFirstPage(t, h)
	rows := pageRows(t, reader, path(h)+"?page=2&pageSize=200", 2, 200, 221, 221, 21)
	groups := pageRows(t, reader, runGroupPath(h)+"?page=2&pageSize=100", 2, 100, 113, 113, 13)
	for i, r := range rows {
		if r.ID != fmt.Sprintf("t-%d", 21-i) || r.Revision == "" || r.VisibilityScope != "environment" || r.UpdatedByName != "合成读者" || len(r.Steps) != 1 {
			t.Fatal("wrong template page or missing projection", i)
		}
	}
	for i, r := range groups {
		if r.ID != fmt.Sprintf("g-%d", 13-i) || len(r.Members) != 1 {
			t.Fatal("wrong group page", i)
		}
	}
	last := rows[20]
	if last.DeployCount == nil || *last.DeployCount != 5 || last.Version != "Build.Tail" {
		t.Fatal("changed deployment count or current version")
	}
	t.Log("evidence 221 templates and 113 groups after 221 hidden aliases and 113 wrong members, last pages 21/13, current counter 3+2=5, name and scope retained")
}

func TestDeployPagingLegacyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedPage(t, h)
	for _, q := range []string{"", "?q=missing", "?limit=bad", "?limit=201", "?limit=0"} {
		legacyRows(t, h, path(h)+q, 50)
		legacyRows(t, h, runGroupPath(h)+q, 100)
	}
	legacyRows(t, h, path(h)+"?limit=200", 200)
	legacyRows(t, h, path(h)+"?q=missing&limit=1", 1)
	legacyRows(t, h, runGroupPath(h)+"?limit=1", 100)
	hideFirstPage(t, h)
	legacyRows(t, h, path(h)+"?limit=200", 0)
	legacyRows(t, h, runGroupPath(h), 0)
	t.Log("evidence legacy items-only, default 50 and 100, limit-only and q-only unchanged, original pre-filter limits retained")
}

func TestDeployPagingSearchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedPage(t, h)
	hideFirstPage(t, h)
	templates, groups := path(h), runGroupPath(h)
	for _, tc := range []struct {
		endpoint, id, q string
		tab             int
	}{
		{templates, "t-1", " %_nOte ", 221}, {templates, "t-1", " build.TAIL ", 221}, {groups, "g-1", " %_gRoUp ", 113},
	} {
		endpoint := tc.endpoint + "?q=" + url.QueryEscape(tc.q) + "&pageSize=20"
		rows := pageRows(t, h, endpoint, 1, 20, 1, tc.tab, 1)
		if rows[0].ID != tc.id {
			t.Fatal("last page search")
		}
		pageRows(t, h, endpoint+"&page=2", 2, 20, 1, tc.tab, 0)
		pageRows(t, h, tc.endpoint+"?page=1&q=private-marker", 1, 100, 0, tc.tab, 0)
	}
	pageRows(t, h, templates+"?page=1&q=HistoryOnly", 1, 100, 0, 221, 0)
	pageRows(t, h, groups+"?page=1&q=MemberOnly", 1, 100, 0, 113, 0)
	pageRows(t, h, groups+"?page=1&q=Build.Tail", 1, 100, 0, 113, 0)
	pageRows(t, h, templates+"?page=100000&pageSize=200", 100000, 200, 221, 221, 0)
	pageRows(t, h, groups+"?page=7&pageSize=20", 7, 20, 113, 113, 0)
	pageRows(t, h, templates+"?page=1&limit=2", 1, 2, 221, 221, 2)
	pageRows(t, h, templates+"?pageSize=200&limit=1", 1, 200, 221, 221, 200)
	pageRows(t, h, groups+"?page=&pageSize=&q=++", 1, 100, 113, 113, 100)
	pageRows(t, h, templates+"?page=2&pageSize=100&q=v2", 2, 100, 220, 221, 100)
	t.Log("evidence literal %_ search with case and outer spaces, last template name/current version and group name, no historical or member match, empty matches, out-of-range, default size, explicit size over limit")
}

func TestDeployPagingParamsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, endpoint := range []string{path(h), runGroupPath(h)} {
		pageRows(t, h, endpoint+"?page=1", 1, 100, 0, 0, 0)
		for _, q := range []string{"page=0", "page=-1", "page=100001", "page=bad", "pageSize=201", "pageSize=0", "pageSize=x", "q=%00&page=1"} {
			var e httpx.ErrorEnvelope
			raw := read(t, h, endpoint+"?"+q, 400)
			if json.Unmarshal(raw, &e) != nil || e.Error.Code != httpx.ErrCodeBadRequest || e.Error.Details["field"] != strings.Split(q, "=")[0] {
				t.Fatal("parameter error", q)
			}
		}
	}
	t.Log("evidence explicit zero totals on empty environments and indexed BAD_REQUEST for page, pageSize or q")
}

func TestDeployPagingAccessPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	viewer := visibilityViewer(t, h, "page-viewer", h.EnvID)
	stranger := visibilityViewer(t, h, "foreign-viewer", "main")
	seedPage(t, h)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	for _, endpoint := range []string{path(h), runGroupPath(h)} {
		read(t, viewer, endpoint+"?page=1&pageSize=2", 200)
		for _, tc := range []struct {
			user   *sampleproduct.ClusterHarness
			status int
		}{{stranger, 404}, {&guest, 401}} {
			raw := read(t, tc.user, endpoint+"?page=0", tc.status)
			if bytes.Contains(raw, []byte("tabTotal")) || bytes.Contains(raw, []byte(`"items"`)) {
				t.Fatal("unauthorized response contains page data")
			}
		}
	}
	fixture(t, h.DB, `DELETE FROM iam_memberships WHERE project_id=$1 AND user_id='page-viewer'`, h.EnvID)
	for _, endpoint := range []string{path(h), runGroupPath(h)} {
		read(t, viewer, endpoint+"?page=2&pageSize=1", 404)
	}
	t.Log("evidence both routes authorize before parameters or totals, viewer 200, foreign and revoked 404, guest 401")
}

func TestDeployPagingTiesAndHistoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload,seq) SELECT 'dp_appmodel_t',key,
 jsonb_build_object('amName','Bridge '||key,'amVersion','present','appId',$1::text),20 FROM unnest(array['b','a','c']) AS key`, h.EnvServer().LegacyAppID())
	fixture(t, db, `INSERT INTO deploy_template_versions(id,payload,seq) VALUES
 ('only','{"amName":"Parent 名称","latestVersion":"chosen","versions":[{"amVersion":"Past"},{"amVersion":"chosen","deployNum":8}]}',32),
 ('bad','{"versions":[{"amVersion":"one","appId":"wrong"}]}',34);
 INSERT INTO deploy_run_groups(family,id,payload,seq) SELECT 'dp_appgroup_t',key,jsonb_build_object('name','Group '||key),20 FROM unnest(array['c','b','a']) AS key;
 INSERT INTO deploy_run_groups(family,id,payload) VALUES
 ('dp_appgroup_t','wrong','{"groupId":"other","name":"private-marker"}'),
 ('dp_appgroup_t','outside','{"projectId":"other","name":"private-marker"}'),
 ('dp_appmodelgroup_t','legacy','{"name":"private-marker"}')`)
	for _, tc := range []struct {
		base string
		n    int
	}{{path(h), 4}, {runGroupPath(h), 3}} {
		want := []string{"a", "b", "c", "only"}
		for i := range tc.n {
			for range 2 {
				rows := pageRows(t, h, fmt.Sprintf("%s?page=%d&pageSize=1", tc.base, i+1), i+1, 1, tc.n, tc.n, 1)
				if rows[0].ID != want[i] {
					t.Fatal("unstable order", i)
				}
			}
		}
	}
	rows := pageRows(t, h, path(h)+"?q=parent&page=1", 1, 100, 1, 4, 1)
	if rows[0].ID != "only" || rows[0].Version != "chosen" || rows[0].DeployCount == nil || *rows[0].DeployCount != 8 {
		t.Fatal("wrong table-only projection")
	}
	pageRows(t, h, path(h)+"?q=Past&page=1", 1, 100, 0, 4, 0)
	pageRows(t, h, path(h)+"?q=bridge&page=1", 1, 100, 3, 4, 3)
	t.Log("evidence tied sequence keys stable on independent reads, table-only parent name and latest version, hidden nested owner, mismatched group identity and unrelated family")
}

func TestDeployPagingSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','first','{"name":"needle","version":"one","deployNum":2}')`)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(t.Context(), `LOCK TABLE deploy_stacks IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	endpoint := path(h) + "?page=1&pageSize=2&q=needle"
	done := make(chan *http.Response, 1)
	go func() { done <- h.DoRaw("GET", endpoint, nil, nil) }()
	end := time.Now().Add(15 * time.Second)
	for {
		var waiting bool
		if err := tx.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='deploy_stacks'::regclass AND NOT granted AND mode='AccessShareLock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(end) {
			t.Fatal("missing batch wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err = tx.ExecContext(t.Context(), `INSERT INTO deploy_templates(family,id,payload) VALUES
 ('dp_appmodel_t','second','{"name":"needle-2","version":"two"}'),('dp_appmodel_t','third','{"name":"other","version":"three"}');
 INSERT INTO deploy_stacks(family,id,payload) VALUES('dp_stack_v1','new-binding','{"templateId":"first","templateVersion":"one"}')`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	res := <-done
	defer res.Body.Close()
	var got struct {
		Items           []pageItem
		Total, TabTotal int
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&got) != nil || got.TabTotal != 1 || got.Total != 1 || len(got.Items) != 1 || got.Items[0].DeployCount == nil || *got.Items[0].DeployCount != 2 {
		t.Fatal("inconsistent snapshot")
	}
	next := pageRows(t, h, endpoint, 1, 2, 2, 3, 2)
	if next[1].ID != "first" || next[1].DeployCount == nil || *next[1].DeployCount != 3 {
		t.Fatal("subsequent snapshot")
	}
	t.Log("evidence blocked aggregate, concurrent commit, tab/matches/deployCount 1/1/2 then 3/2/3")
}

func TestDeployPagingErrorsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_template_versions(id,payload) VALUES('broken','{"versions":"private-marker"}');
 INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','ok','{"version":"v1","name":"match"}')`)
	check := func(url string, status int, code string) {
		t.Helper()
		var env httpx.ErrorEnvelope
		raw := read(t, h, url+"?page=1&pageSize=1&q=match", status)
		if json.Unmarshal(raw, &env) != nil || env.Error.Code != code || bytes.Contains(raw, []byte("tabTotal")) || bytes.Contains(raw, []byte(`"items"`)) {
			t.Fatal("partial results on failed page")
		}
	}
	check(path(h), 409, httpx.ErrCodeConflict)
	fixture(t, db, `UPDATE deploy_template_versions SET payload='{"versions":[{"version":"v1"}]}' WHERE id='broken';
 ALTER TABLE deploy_stacks RENAME TO unavailable_usage;
 ALTER TABLE deploy_run_groups RENAME TO unavailable_groups`)
	check(path(h), 500, httpx.ErrCodeInternal)
	check(runGroupPath(h), 500, httpx.ErrCodeInternal)
	t.Log("evidence invalid off-page history 409, missing usage or groups 500, no partial totals or items")
}

func TestDeployPagingContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	offline, specs := app.CollectOpenAPIWithSpecs()
	for path, schema := range map[string]string{"templates": "DeployTemplateList", "run-groups": "DeployRunGroupList"} {
		route := "/environments/{project}/deploy/" + path
		n := 0
		for _, spec := range specs {
			if spec.Pattern == route && spec.Method == "GET" {
				n++
				if spec.Scope != httpx.ScopeEnvironment || spec.Permission != "deploy.template:read" || spec.EnvParam != "project" {
					t.Fatal("route authorization changed")
				}
			}
		}
		if n != 1 {
			t.Fatal("missing list")
		}
		for _, doc := range []openapi.Document{live, offline} {
			raw, _ := json.Marshal(doc.Paths[route]["get"])
			for _, key := range []string{`"name":"page"`, `"name":"pageSize"`, `"name":"q"`, "#/components/schemas/" + schema} {
				if !bytes.Contains(raw, []byte(key)) {
					t.Fatal("missing contract", key)
				}
			}
			b, _ := json.Marshal(doc.Components.Schemas[schema])
			var out struct {
				Properties map[string]struct{ Type string }
				Required   []string
			}
			if json.Unmarshal(b, &out) != nil || len(out.Required) != 1 || out.Required[0] != "items" {
				t.Fatal("legacy envelope no longer valid")
			}
			for _, field := range []string{"total", "tabTotal", "page", "pageSize"} {
				if out.Properties[field].Type != "integer" {
					t.Fatal("missing numeric metadata", field)
				}
			}
		}
	}
	t.Log("evidence runtime and offline contracts both keep template read permission and support items-only legacy envelopes")
}

func TestDeployPagingTraversalPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedPage(t, h)
	hideFirstPage(t, h)
	for _, tc := range []struct {
		base, prefix string
		total        int
	}{{path(h), "t", 221}, {runGroupPath(h), "g", 113}} {
		seen := 0
		for page := 1; seen < tc.total; page++ {
			endpoint := fmt.Sprintf("%s?page=%d&pageSize=50", tc.base, page)
			rows := pageRows(t, h, endpoint, page, 50, tc.total, tc.total, min(50, tc.total-seen))
			for _, row := range rows {
				if row.ID != fmt.Sprintf("%s-%d", tc.prefix, tc.total-seen) {
					t.Fatal("gap or duplicate", row.ID)
				}
				seen++
			}
		}
	}
	t.Log("evidence uninterrupted 50-row traversal, every visible ID exactly once across five template and three group pages")
}
