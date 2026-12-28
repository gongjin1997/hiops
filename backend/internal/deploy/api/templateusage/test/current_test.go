package templateusage_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

type entry struct {
	ID, Version, Revision string
	DeployCount           *int64
	Current               bool
}

func path(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/deploy/templates"
}

func fixture(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, h *sampleproduct.ClusterHarness, url string, status int) []byte {
	t.Helper()
	r := h.DoRaw("GET", url, nil, nil)
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || r.StatusCode != status {
		t.Fatalf("read status %d, want %d", r.StatusCode, status)
	}
	if bytes.Contains(b, []byte("private-marker")) || bytes.Contains(b, []byte("deploy_stacks")) {
		t.Fatal("unexpected stack/foreign data or SQL diagnostics")
	}
	return b
}

func list(t *testing.T, h *sampleproduct.ClusterHarness, url string) []entry {
	t.Helper()
	var out struct{ Items []entry }
	if json.Unmarshal(read(t, h, url, 200), &out) != nil || out.Items == nil {
		t.Fatal("expected items array")
	}
	for _, x := range out.Items {
		if x.ID == "" || x.Version == "" || x.Revision == "" || x.DeployCount == nil || *x.DeployCount < 0 {
			t.Fatal("missing current identity or exact nonnegative integer")
		}
	}
	return out.Items
}

func seedUsage(t *testing.T, h *sampleproduct.ClusterHarness, id, version string) {
	t.Helper()
	doc, _ := json.Marshal(map[string]any{"version": version, "name": id, "steps": []any{}})
	if err := testkit.SeedTemplate(t.Context(), h.EnvDB(), h.EnvServer().LegacyAppID(), id, doc); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateListUsageBoundedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `WITH t AS (INSERT INTO deploy_templates(id,app_id) SELECT 't'||n,$1 FROM generate_series(1,207)n ORDER BY n RETURNING id)
 INSERT INTO deploy_template_versions(template_id,version,is_current,name,steps,created_by,updated_by)
 SELECT id,v,v='live',id,'[]','u','u' FROM t CROSS JOIN (VALUES ('old'),('live')) AS versions(v)`, h.EnvServer().LegacyAppID())
	fixture(t, db, `INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by,parameters)
 SELECT n||'-'||m,$1,n||'-'||m,'demo',jsonb_build_object('runGroupId','g','runGroupVersion','v1',
 'members',jsonb_build_array(b||'{"key":"m1"}',b||'{"key":"m2"}')),'fixture','{"private":"private-marker"}'
 FROM (SELECT n,jsonb_build_object('templateId','t'||n,'templateVersion','live','templateRevision','r') b FROM generate_series(1,207)n) x
 CROSS JOIN generate_series(1,3)m`, h.EnvServer().LegacyAppID())
	rows := list(t, h, path(h)+"?limit=200")
	if len(rows) != 200 {
		t.Fatal("page length", len(rows))
	}
	for i, x := range rows {
		n := 207 - i
		if x.ID != fmt.Sprintf("t%d", n) || x.Version != "live" || *x.DeployCount != 3 {
			t.Fatalf("page mismatch at %d", i)
		}
	}
	t.Log("207 个模板、621 个合成堆栈，200 个当前版本按堆栈去重")
}

func TestTemplateListUsageVersionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	if len(list(t, h, path(h))) != 0 {
		t.Fatal("empty environment")
	}
	for _, id := range []string{"alpha", "beta", "unused"} {
		seedUsage(t, h, id, "live")
	}
	seedUsage(t, h, "other", "v1")
	fixture(t, db, `INSERT INTO deploy_template_versions(template_id,version,is_current,name,steps,created_by,updated_by)
 VALUES('alpha','old',false,'first','[]','u','u')`)
	if err := testkit.SeedTemplate(t.Context(), db, h.EnvServer().LegacyAppID(), "product", []byte(`{"name":"Read only","version":"locked","sourceVersionId":"product-1","steps":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := testkit.SeedTemplate(t.Context(), db, "foreign", "wrong", []byte(`{"name":"private-marker","version":"live","steps":[]}`)); err != nil {
		t.Fatal(err)
	}
	fixture(t, db, `INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by) VALUES
 ('root',$1,'root','demo','{"runGroupId":"g","runGroupVersion":"v1","members":[{"key":"m1","templateId":"alpha","templateVersion":"live","templateRevision":"r"},{"key":"m2","templateId":"alpha","templateVersion":"old","templateRevision":"r"},{"key":"m3","templateId":"beta","templateVersion":"live","templateRevision":"r"}]}','fixture'),
 ('group',$1,'group','demo','{"runGroupId":"g","runGroupVersion":"v1","members":[{"key":"m1","templateId":"alpha","templateVersion":"live","templateRevision":"r"},{"key":"m2","templateId":"alpha","templateVersion":"live","templateRevision":"r"}]}','fixture'),
 ('history',$1,'history','demo','{"templateId":"alpha","templateVersion":"old","templateRevision":"r"}','fixture'),
 ('other',$1,'other','demo','{"templateId":"other","templateVersion":"v1","templateRevision":"r"}','fixture')`, h.EnvServer().LegacyAppID())
	fixture(t, db, `WITH g AS (INSERT INTO deploy_run_groups(id,app_id,name) VALUES ('group-only',$1,'group') RETURNING id)
 INSERT INTO deploy_run_group_versions(group_id,version,members,updated_by)
 SELECT id,'v1','[{"templateId":"alpha","templateVersion":"live"}]','u' FROM g`, h.EnvServer().LegacyAppID())
	want := map[string]int64{"alpha": 2, "beta": 1, "other": 1, "product": 0, "unused": 0}
	rows := list(t, h, path(h))
	if len(rows) != len(want) {
		t.Fatal("scope or count", len(rows))
	}
	for _, x := range rows {
		if n, ok := want[x.ID]; !ok || *x.DeployCount != n {
			t.Fatalf("count %s got %d", x.ID, *x.DeployCount)
		}
		delete(want, x.ID)
		url := path(h) + "/" + x.ID
		var versions struct{ Items []entry }
		if json.Unmarshal(read(t, h, url+"/versions", 200), &versions) != nil {
			t.Fatal("versions")
		}
		current := 0
		for _, v := range versions.Items {
			if v.Current {
				current++
				if v.Version != x.Version || v.Revision != x.Revision || v.DeployCount == nil || *v.DeployCount != *x.DeployCount {
					t.Fatal("list differs from current version", x.ID)
				}
			} else if x.ID != "alpha" || v.Version != "old" || v.DeployCount == nil || *v.DeployCount != 2 {
				t.Fatal("history mismatch")
			}
		}
		if current != 1 {
			t.Fatal("missing current version")
		}
		for _, suffix := range []string{"", "/export", "/versions/" + x.Version} {
			if bytes.Contains(read(t, h, url+suffix, 200), []byte(`"deployCount"`)) {
				t.Fatal("list-only field leaked", suffix)
			}
		}
	}
	if len(want) != 0 {
		t.Fatal("missing templates")
	}
	t.Log("列表按当前版本统计堆栈，同一堆栈内重复成员只计一次，历史版本独立统计")
}

func TestTemplateListUsageSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	seedUsage(t, h, "queued", "live")
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(t.Context(), `LOCK TABLE deploy_stacks IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan *http.Response, 1)
	go func() { done <- h.DoRaw("GET", path(h), nil, nil) }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var waiting bool
		if err = tx.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks
 WHERE relation='deploy_stacks'::regclass AND NOT granted AND mode='AccessShareLock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("list did not reach stack read")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err = tx.ExecContext(t.Context(), `UPDATE deploy_template_versions SET description='after',revision=DEFAULT WHERE template_id='queued';
 INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by)
 SELECT 'later',app_id,'later','demo','{"templateId":"queued","templateVersion":"live","templateRevision":"r"}','fixture' FROM deploy_templates WHERE id='queued'`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	res := <-done
	defer res.Body.Close()
	var old struct{ Items []entry }
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&old) != nil || len(old.Items) != 1 || old.Items[0].DeployCount == nil || *old.Items[0].DeployCount != 0 {
		t.Fatal("mixed snapshots")
	}
	after := list(t, h, path(h))
	if len(after) != 1 || *after[0].DeployCount != 1 || after[0].Revision == old.Items[0].Revision {
		t.Fatal("did not see subsequent snapshot")
	}
	t.Log("堆栈查询阻塞时一并改模板和新增堆栈，同一请求内只读同一快照")
}

func TestTemplateListUsageInvalidPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	seedUsage(t, h, "missing", "v")
	fixture(t, db, `ALTER TABLE deploy_stacks RENAME TO unavailable_counts`)
	var e httpx.ErrorEnvelope
	raw := read(t, h, path(h), 500)
	if json.Unmarshal(raw, &e) != nil || e.Error.Code != httpx.ErrCodeInternal || bytes.Contains(raw, []byte(`"items"`)) {
		t.Fatal("unavailable counts must fail without partial results")
	}
}

func TestTemplateListUsageContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	read(t, &guest, path(h), 401)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	offline := app.CollectOpenAPIDocument()
	const route = "/environments/{environment}/deploy/templates"
	for _, doc := range []openapi.Document{live, offline} {
		raw, _ := json.Marshal(doc.Paths[route]["get"])
		if !bytes.Contains(raw, []byte("#/components/schemas/DeployTemplateList")) || !bytes.Contains(raw, []byte("deploy.template:read")) {
			t.Fatal("missing read contract")
		}
		for _, name := range []string{"DeployTemplateList", "DeployTemplateListItem"} {
			a, _ := json.Marshal(doc.Components.Schemas[name])
			b, _ := json.Marshal(offline.Components.Schemas[name])
			if string(a) == "null" || !bytes.Equal(a, b) {
				t.Fatal("runtime/offline mismatch", name)
			}
		}
		var schema struct {
			Required   []string
			Properties map[string]struct {
				Type    string
				Minimum *int
			}
		}
		b, _ := json.Marshal(doc.Components.Schemas["DeployTemplateListItem"])
		if json.Unmarshal(b, &schema) != nil {
			t.Fatal("invalid item schema")
		}
		count := schema.Properties["deployCount"]
		if count.Type != "integer" || count.Minimum == nil || *count.Minimum != 0 || len(schema.Required) != 3 || !slices.Contains(schema.Required, "deployCount") || !slices.Contains(schema.Required, "name") || !slices.Contains(schema.Required, "steps") {
			t.Fatal("required nonnegative integer")
		}
		b, _ = json.Marshal(doc.Components.Schemas["DeployTemplate"])
		if bytes.Contains(b, []byte("deployCount")) {
			t.Fatal("detail schema changed")
		}
	}
	t.Log("evidence anonymous 401, runtime/offline list-only required integer minimum zero, template read permission")
}

func TestTemplateListUsageScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	for _, target := range []*sampleproduct.ClusterHarness{h, &other} {
		seedUsage(t, target, "10", "1")
	}
	db := h.EnvDB()
	fixture(t, other.EnvDB(), `INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by) VALUES('same',$1,'same','demo','{"templateId":"10","templateVersion":"1","templateRevision":"r"}','fixture')`, other.EnvServer().LegacyAppID())
	fixture(t, db, `INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by) VALUES
 ('same',$1,'same','demo','{"templateId":"10","templateVersion":"1","templateRevision":"r"}','fixture'),
 ('member',$1,'member','demo','{"runGroupId":"g","runGroupVersion":"v1","members":[{"key":"m1","templateId":"10","templateVersion":"1","templateRevision":"r"}]}','fixture'),
 ('outside','wrong','outside','demo','{"templateId":"10","templateVersion":"1","templateRevision":"r"}','fixture'),
 ('case',$1,'case','demo','{"templateId":"10","templateVersion":"01","templateRevision":"r"}','fixture')`, h.EnvServer().LegacyAppID())
	for _, bad := range []string{
		`{"templateId":"10"}`,
		`{"templateId":"10","templateVersion":"1","templateRevision":"r","appId":"other"}`,
		`{"templateId":10,"templateVersion":"1","templateRevision":"r"}`,
		`{"runGroupId":"g","runGroupVersion":"v1","members":[{"key":"m1","templateId":"10","templateVersion":"1","templateRevision":"r","envId":"other"}]}`,
		`{"runGroupId":"g","runGroupVersion":"v1","members":[{"key":"m1","templateId":"10","templateVersion":"1"}]}`,
		`{"templateId":"10","templateVersion":"live","templateRevision":"r","runGroupId":"g","runGroupVersion":"v1","members":[{"key":"m1","templateId":"10","templateVersion":"live","templateRevision":"r"}]}`,
	} {
		if _, err := db.Exec(`INSERT INTO deploy_stacks(id,app_id,execution_run_id,name,binding,created_by) VALUES('invalid',$1,'bad','demo',$2,'u')`, h.EnvServer().LegacyAppID(), bad); err == nil {
			t.Fatal("accepted invalid stack binding", bad)
		}
	}
	for _, tc := range []struct {
		h *sampleproduct.ClusterHarness
		n int64
	}{{h, 2}, {&other, 1}} {
		rows := list(t, tc.h, path(tc.h))
		if len(rows) != 1 || *rows[0].DeployCount != tc.n {
			t.Fatal("scope mismatch")
		}
		var versions struct{ Items []entry }
		tc.h.API("GET", path(tc.h)+"/10/versions", nil, 200, &versions)
		if len(versions.Items) != 1 || versions.Items[0].DeployCount == nil || *versions.Items[0].DeployCount != tc.n {
			t.Fatal("version comparison")
		}
	}
	t.Log("两个环境使用相同编号后分别统计 2 个与 1 个堆栈。拒绝残缺、越界及类型错误的绑定。")
}

func TestTemplateListUsageLimitsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `WITH t AS (INSERT INTO deploy_templates(id,app_id) SELECT 'row-'||n,$1 FROM generate_series(1,55)n ORDER BY n RETURNING id)
 INSERT INTO deploy_template_versions(template_id,version,name,steps,created_by,updated_by)
 SELECT id,'v',id,'[]','u','u' FROM t`, h.EnvServer().LegacyAppID())
	for _, q := range []string{"", "?limit=0", "?limit=bad", "?limit=201"} {
		rows := list(t, h, path(h)+q)
		if len(rows) != 50 || rows[0].ID != "row-55" || rows[49].ID != "row-6" {
			t.Fatal("default order or limit changed")
		}
	}
	if err := testkit.SeedTemplate(t.Context(), db, "other", "invisible", []byte(`{"version":"live","name":"private-marker","steps":[]}`)); err != nil {
		t.Fatal(err)
	}
	if rows := list(t, h, path(h)+"?limit=2"); len(rows) != 2 || rows[0].ID != "row-55" || rows[1].ID != "row-54" {
		t.Fatal("其他应用的记录不应挤占分页")
	}
}
