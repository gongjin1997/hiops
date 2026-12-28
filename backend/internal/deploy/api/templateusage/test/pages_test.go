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

func unpagedRows(t *testing.T, h *sampleproduct.ClusterHarness, endpoint string, want int) {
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
	fixture(t, db, `WITH t AS (
 INSERT INTO deploy_templates(id,app_id) SELECT 't-'||n,$1 FROM generate_series(1,221)n ORDER BY n RETURNING id)
 INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 SELECT id,CASE id WHEN 't-1' THEN 'End %_Note' ELSE 'Template '||substr(id,3) END,
 CASE id WHEN 't-1' THEN 'Build.Tail' ELSE 'v2' END,'[{"name":"start","type":"startStep"}]','u','page-editor' FROM t`, app)
	fixture(t, db, `INSERT INTO deploy_template_versions(template_id,name,version,is_current,steps,created_by,updated_by)
 VALUES('t-1','HistoryOnly','old',false,'[]','u','u')`)
	fixture(t, db, `INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by) VALUES
 ('root',$1,'root','demo','{"templateId":"t-1","templateVersion":"Build.Tail","templateRevision":"r"}','fixture'),
 ('member',$1,'member','demo','{"runGroupId":"g","runGroupVersion":"v1","members":[{"key":"m1","templateId":"t-1","templateVersion":"Build.Tail","templateRevision":"r"},{"key":"m2","templateId":"t-1","templateVersion":"Build.Tail","templateRevision":"r"}]}','fixture'),
 ('other',$1,'other','demo','{"templateId":"t-1","templateVersion":"old","templateRevision":"r"}','fixture')`, h.EnvServer().LegacyAppID())
	fixture(t, db, `WITH g AS (INSERT INTO deploy_run_groups(id,app_id,name)
 SELECT 'g-'||n,$1,CASE WHEN n=1 THEN 'End %_Group' ELSE 'Group '||n END FROM generate_series(1,113)n ORDER BY n RETURNING id)
 INSERT INTO deploy_run_group_versions(group_id,version,members,updated_by)
 SELECT id,'v1','[{"templateId":"t-1","templateVersion":"Build.Tail","name":"MemberOnly"}]','u' FROM g`, app)
}

func hideFirstPage(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	db := h.EnvDB()
	fixture(t, db, `WITH t AS (
 INSERT INTO deploy_templates(id,app_id) SELECT 'bad-t-'||n,'wrong' FROM generate_series(1,221)n RETURNING id)
 INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 SELECT id,'private-marker','hidden','[]','u','u' FROM t`)
	fixture(t, db, `WITH g AS (INSERT INTO deploy_run_groups(id,app_id,name)
 SELECT 'bad-g-'||n,'wrong','private-marker' FROM generate_series(1,113)n RETURNING id)
 INSERT INTO deploy_run_group_versions(group_id,version,members,updated_by)
 SELECT id,'v1','[{"templateId":"t-1","templateVersion":"Build.Tail"}]','u' FROM g`)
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
	if last.DeployCount == nil || *last.DeployCount != 2 || last.Version != "Build.Tail" {
		t.Fatal("changed deployment count or current version")
	}
	t.Log("按应用过滤 221 个模板和 113 个运行组后，末页各有 21 个模板和 13 个运行组")
}

func TestDeployUnpagedLimitsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedPage(t, h)
	for _, q := range []string{"", "?q=missing", "?limit=bad", "?limit=201", "?limit=0"} {
		unpagedRows(t, h, path(h)+q, 50)
		unpagedRows(t, h, runGroupPath(h)+q, 100)
	}
	unpagedRows(t, h, path(h)+"?limit=200", 200)
	unpagedRows(t, h, path(h)+"?q=missing&limit=1", 1)
	unpagedRows(t, h, runGroupPath(h)+"?limit=1", 100)
	hideFirstPage(t, h)
	unpagedRows(t, h, path(h)+"?limit=200", 200)
	unpagedRows(t, h, runGroupPath(h), 100)
	t.Log("按应用过滤后再限制模板和运行组行数")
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
	fixture(t, h.DB, `DELETE FROM iam_memberships WHERE environment_id=$1 AND user_id='page-viewer'`, h.EnvID)
	for _, endpoint := range []string{path(h), runGroupPath(h)} {
		read(t, viewer, endpoint+"?page=2&pageSize=1", 404)
	}
	t.Log("evidence both routes authorize before parameters or totals, viewer 200, foreign and revoked 404, guest 401")
}

func TestDeployPagingTiesAndHistoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	seedUsage(t, h, "only", "chosen")
	fixture(t, db, `WITH t AS (
 INSERT INTO deploy_templates(id,app_id,seq) OVERRIDING SYSTEM VALUE SELECT key,$1,20 FROM unnest(array['b','a','c']) AS key RETURNING id)
 INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 SELECT id,'Present '||id,'present','[]','u','u' FROM t`, h.EnvServer().LegacyAppID())
	fixture(t, db, `INSERT INTO deploy_template_versions(template_id,name,version,is_current,steps,created_by,updated_by)
 VALUES ('only','Past','Past',false,'[]','u','u')`)
	fixture(t, db, `WITH g AS (INSERT INTO deploy_run_groups(id,app_id,name,seq) OVERRIDING SYSTEM VALUE
 SELECT key,$1,'Group '||key,20 FROM unnest(array['c','b','a']) AS key RETURNING id)
 INSERT INTO deploy_run_group_versions(group_id,version,members,updated_by)
 SELECT id,'v1','[{"templateId":"only","templateVersion":"chosen"}]','u' FROM g`, h.EnvServer().LegacyAppID())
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
	rows := pageRows(t, h, path(h)+"?q=only&page=1", 1, 100, 1, 4, 1)
	if rows[0].ID != "only" || rows[0].Version != "chosen" || rows[0].DeployCount == nil || *rows[0].DeployCount != 0 {
		t.Fatal("wrong current version")
	}
	pageRows(t, h, path(h)+"?q=Past&page=1", 1, 100, 0, 4, 0)
	pageRows(t, h, path(h)+"?q=present&page=1", 1, 100, 3, 4, 3)
	t.Log("序号相同时按编号稳定分页，历史名称不参与搜索")
}

func TestDeployPagingSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	seedUsage(t, h, "first", "one")
	fixture(t, db, `UPDATE deploy_template_versions SET name='needle' WHERE template_id='first'`)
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
	if _, err = tx.ExecContext(t.Context(), `INSERT INTO deploy_templates(id,app_id) SELECT k,app_id FROM deploy_templates CROSS JOIN unnest(ARRAY['second','third']) k WHERE id='first';
INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 VALUES ('second','needle-2','two','[]','u','u'),('third','other','three','[]','u','u');
 INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by)
 SELECT 'new-binding',app_id,'run','demo','{"templateId":"first","templateVersion":"one","templateRevision":"r"}','fixture' FROM deploy_templates WHERE id='first'`); err != nil {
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
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&got) != nil || got.TabTotal != 1 || got.Total != 1 || len(got.Items) != 1 || got.Items[0].DeployCount == nil || *got.Items[0].DeployCount != 0 {
		t.Fatal("inconsistent snapshot")
	}
	next := pageRows(t, h, endpoint, 1, 2, 2, 3, 2)
	if next[1].ID != "first" || next[1].DeployCount == nil || *next[1].DeployCount != 1 {
		t.Fatal("subsequent snapshot")
	}
	t.Log("并发写入后本次请求仍读同一快照，下次刷新才看到新计数")
}

func TestDeployPagingErrorsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	seedUsage(t, h, "match", "v1")
	if _, err := db.Exec(`INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 VALUES('match','duplicate','v2','[]','u','u')`); err == nil {
		t.Fatal("一个模板出现两个当前版本")
	}
	check := func(url string, status int, code string) {
		t.Helper()
		var env httpx.ErrorEnvelope
		raw := read(t, h, url+"?page=1&pageSize=1&q=match", status)
		if json.Unmarshal(raw, &env) != nil || env.Error.Code != code || bytes.Contains(raw, []byte("tabTotal")) || bytes.Contains(raw, []byte(`"items"`)) {
			t.Fatal("partial results on failed page")
		}
	}
	fixture(t, db, `
 ALTER TABLE deploy_stacks RENAME TO unavailable_usage;
 ALTER TABLE deploy_run_groups RENAME TO unavailable_groups`)
	check(path(h), 500, httpx.ErrCodeInternal)
	check(runGroupPath(h), 500, httpx.ErrCodeInternal)
	t.Log("部署次数或运行组查询失败时不返回部分列表")
}

func TestDeployPagingContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	offline, specs := app.CollectOpenAPIWithSpecs()
	for path, schema := range map[string]string{"templates": "DeployTemplateList", "run-groups": "DeployRunGroupList"} {
		route := "/environments/{environment}/deploy/" + path
		n := 0
		for _, spec := range specs {
			if spec.Pattern == route && spec.Method == "GET" {
				n++
				if spec.Scope != httpx.ScopeEnvironment || spec.Permission != "deploy.template:read" {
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
