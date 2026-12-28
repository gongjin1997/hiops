package templateusage_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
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

func TestTemplateListUsageBoundedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_template_versions(id,payload)
 SELECT 't'||n,jsonb_build_object('appId',$1::text,'latestVersion','live','versions',
 jsonb_build_array(jsonb_build_object('amVersion','old','deployNum',999),
 jsonb_build_object('amVersion','live','deployNum',n)))
 FROM generate_series(1,207)n ORDER BY n`, h.EnvServer().LegacyAppID())
	fixture(t, db, `INSERT INTO deploy_stacks(family,id,payload)
 SELECT 'dp_stack_v1',n||'-'||m,b||jsonb_build_object('members',jsonb_build_array(b,b),'parameters','private-marker')
 FROM (SELECT n,jsonb_build_object('templateId','t'||n,'templateVersion','live') b FROM generate_series(1,207)n) x
 CROSS JOIN generate_series(1,3)m`)
	rows := list(t, h, path(h)+"?limit=200")
	if len(rows) != 200 {
		t.Fatal("page length", len(rows))
	}
	for i, x := range rows {
		n := 207 - i
		if x.ID != fmt.Sprintf("t%d", n) || x.Version != "live" || *x.DeployCount != int64(n+3) {
			t.Fatalf("page mismatch at %d", i)
		}
	}
	t.Log("evidence one HTTP GET limit=200, 207 templates, 621 synthetic stacks, 200 exact ordered counts including duplicate roots and members")
}

func TestTemplateListUsageVersionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	if len(list(t, h, path(h))) != 0 {
		t.Fatal("empty environment")
	}
	fixture(t, db, `INSERT INTO deploy_template_versions(id,payload) VALUES
 ('alpha','{"latestVersion":"old","deployNum":701,"versions":[{"amVersion":"old","deployNum":7},{"amVersion":"live","deployNum":"3"}]}'),
 ('only-table','{"latestVersion":"live","versions":[{"amVersion":"live","deployNum":0}]}'),
 ('foreign','{"versions":[{"appId":"wrong","amVersion":"live","amName":"private-marker"}]}');
 INSERT INTO deploy_templates(family,id,payload) VALUES
 ('dp_appmodel_t','alpha','{"name":"Current","version":"live","deployNum":900}'),
 ('dp_appmodel_t','beta','{"name":"Second","amVersion":"live","deployNum":2}'),
 ('dp_appmodel_t','old','{"name":"Legacy"}'),
 ('dp_appmodel_t','product','{"name":"Read only","sourceVersionId":"product-1","version":"locked","deployNum":"0"}'),
 ('dp_appmodel_t','wrong','{"appId":"other","name":"private-marker"}');
 INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_stack_v1','root','{"templateId":"alpha","templateVersion":"live","members":[{"templateId":"alpha","templateVersion":"live"},{"templateId":"alpha","templateVersion":"old"},{"templateId":"beta","templateVersion":"live"}]}'),
 ('dp_stack_v1','group','{"members":[{"templateId":"alpha","templateVersion":"live"},{"templateId":"alpha","templateVersion":"live"}],"run":"private-marker"}'),
 ('dp_stack_v1','history','{"templateId":"alpha","templateVersion":"old"}'),
 ('dp_stack_v1','not-versioned','{"templateId":"alpha"}'),
 ('dp_stack_v1','legacy','{"templateId":"old","templateVersion":"v1"}'),
 ('dp_stack_v1','malformed','{"templateId":"alpha","members":{}}'),
 ('unrelated','other','{"templateId":"alpha","templateVersion":"live"}');
 INSERT INTO deploy_run_groups(family,id,payload) VALUES
 ('dp_appgroup_t','group-only','{"members":[{"templateId":"alpha","templateVersion":"live"}]}')`)
	want := map[string]int64{"alpha": 5, "beta": 3, "old": 1, "product": 0, "only-table": 0}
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
			} else if x.ID != "alpha" || v.Version != "old" || v.DeployCount == nil || *v.DeployCount != 9 {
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
	t.Log("evidence current alpha 3+2=5, old 7+2=9, beta 2+1=3, legacy v1=1, read-only and table-only zeros, version-page equality, no change to detail or export")
}

func TestTemplateListUsageSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES ('dp_appmodel_t','queued','{"version":"live","deployNum":2}')`)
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
	if _, err = tx.ExecContext(t.Context(), `UPDATE deploy_templates SET payload=payload||'{"deployNum":7}'::jsonb WHERE id='queued';
 INSERT INTO deploy_stacks(family,id,payload) VALUES ('dp_stack_v1','later','{"templateId":"queued","templateVersion":"live"}')`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	res := <-done
	defer res.Body.Close()
	var old struct{ Items []entry }
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&old) != nil || len(old.Items) != 1 || old.Items[0].DeployCount == nil || *old.Items[0].DeployCount != 2 {
		t.Fatal("mixed snapshots")
	}
	after := list(t, h, path(h))
	if len(after) != 1 || *after[0].DeployCount != 8 {
		t.Fatal("did not see subsequent snapshot")
	}
	t.Log("evidence blocked stack read, changed counter and added stack in one commit, old read 2 and next read 8")
}

func TestTemplateListUsageInvalidPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES ('dp_appmodel_t','integer','{"version":"v","deployNum":9223372036854775807}')`)
	if rows := list(t, h, path(h)); len(rows) != 1 || *rows[0].DeployCount != math.MaxInt64 {
		t.Fatal("int64 precision lost")
	}
	fixture(t, db, `INSERT INTO deploy_stacks(family,id,payload) VALUES ('dp_stack_v1','extra','{"templateId":"integer","templateVersion":"v"}')`)
	failure := func(status int, code string) {
		t.Helper()
		var e httpx.ErrorEnvelope
		raw := read(t, h, path(h), status)
		if json.Unmarshal(raw, &e) != nil || e.Error.Code != code || bytes.Contains(raw, []byte(`"items"`)) {
			t.Fatal("partial or unclassified failure")
		}
	}
	failure(409, httpx.ErrCodeConflict)
	for _, value := range []string{`"9223372036854775808"`, `-1`, `2.5`, `true`, `{}`, `"private-marker"`, `null`, `""`} {
		fixture(t, db, `UPDATE deploy_templates SET payload=jsonb_set(payload,'{deployNum}',$1::jsonb) WHERE id='integer'`, value)
		failure(409, httpx.ErrCodeConflict)
	}
	fixture(t, db, `UPDATE deploy_templates SET payload='{"deployNum":0,"version":"v"}' WHERE id='integer';
 ALTER TABLE deploy_stacks RENAME TO unavailable_counts`)
	failure(500, httpx.ErrCodeInternal)
	t.Log("evidence int64 max exact, addition overflow and invalid counters 409, unavailable stack source 500, no partial results")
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
		fixture(t, target.EnvDB(), `INSERT INTO deploy_templates(family,id,payload) VALUES
 ('dp_appmodel_t','10',jsonb_build_object('version','1','appId',$1::text,'envId',$2::text))`, target.EnvServer().LegacyAppID(), target.EnvID)
	}
	fixture(t, other.EnvDB(), `INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_stack_v1','same','{"templateId":"10","templateVersion":"1"}')`)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_stack_v1','same',jsonb_build_object('id','same','templateId','10','templateVersion','1','appId',$1::text,'appid',$1::text,'projectId',$2::text)),
 ('dp_stack_v1','member',jsonb_build_object('environmentId',$2::text,'members',jsonb_build_array(jsonb_build_object('templateId','10','templateVersion','1','appid',$1::text,'envId',$2::text)))),
 ('dp_stack_v1','wrong-id','{"id":"another","templateId":"10","templateVersion":"1"}'),
 ('dp_stack_v1','foreign-root','{"appid":"other","members":[{"templateId":"10","templateVersion":"1"}]}'),
 ('dp_stack_v1','foreign-child','{"members":[{"appId":"other","templateId":"10","templateVersion":"1"}]}'),
 ('dp_stack_v1','bad-app',jsonb_build_object('appId',$1::text,'appid','wrong','templateId','10','templateVersion','1')),
 ('dp_stack_v1','wrong-project','{"templateId":"10","templateVersion":"1","projectId":"foreign"}'),
 ('dp_stack_v1','wrong-env','{"environmentId":"wrong","members":[{"templateId":"10","templateVersion":"1"}]}'),
 ('dp_stack_v1','wrong-member','{"members":[{"templateId":"10","templateVersion":"1","envId":"other"}]}'),
 ('dp_stack_v1','shape','{"templateId":10,"templateVersion":"1","members":[{"templateId":"10","templateVersion":1},{"templateId":"10","templateVersion":"1","appid":false}]}'),
 ('dp_stack_v1','case','{"templateId":"10","templateVersion":"01"}')`, h.EnvServer().LegacyAppID(), h.EnvID)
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
	t.Log("evidence same ID across two environments 2 and 1, scope aliases, conflicting and malformed owners rejected, exact string bindings match version view")
}

func TestTemplateListUsageLimitsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload) SELECT 'dp_appmodel_t','row-'||n,jsonb_build_object('version','v','deployNum',n) FROM generate_series(1,55)n ORDER BY n`)
	for _, q := range []string{"", "?limit=0", "?limit=bad", "?limit=201"} {
		rows := list(t, h, path(h)+q)
		if len(rows) != 50 || rows[0].ID != "row-55" || rows[49].ID != "row-6" {
			t.Fatal("default order or limit changed")
		}
	}
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES ('dp_appmodel_t','invisible','{"appid":"other","version":"live","name":"private-marker"}')`)
	if rows := list(t, h, path(h)+"?limit=2"); len(rows) != 1 || rows[0].ID != "row-55" || *rows[0].DeployCount != 55 {
		t.Fatal("scope filtering must retain the page boundary")
	}
	t.Log("evidence default, invalid and over-limit retain 50, post-selection ownership filter, original order")
}
