package templateusage_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// Create identities in the disposable test database. No template was created
// by either of the two readers. The third reader belongs only to main.
func visibilityViewer(t *testing.T, h *sampleproduct.ClusterHarness, id, env string) *sampleproduct.ClusterHarness {
	t.Helper()
	session := store.UID()
	fixture(t, h.DB, `INSERT INTO iam_users(id,username,name,password_hash) VALUES($1,$1,'合成读者','fixture')`, id)
	fixture(t, h.DB, `INSERT INTO iam_memberships(environment_id,user_id,role,level) VALUES($1,$2,'viewer','read')`, env, id)
	fixture(t, h.DB, `INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,$2,clock_timestamp()+interval '1 hour')`, store.TokenDigest(session), id)
	user := *h
	user.AdminCookie = &http.Cookie{Name: httpx.SessionCookieName, Value: session}
	user.CSRFCookie = nil
	return &user
}

func seedVisibility(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	db := h.EnvDB()
	fixture(t, db, `WITH t AS (INSERT INTO deploy_templates(id,app_id,source_version_id) VALUES
('y',$1,NULL),('n',$1,NULL),('unset',$1,NULL),('product',$1,'product-id'),('foreign','other',NULL) RETURNING id)
INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 SELECT id,id,'v2','[]','original-writer','original-writer' FROM t`, h.EnvServer().LegacyAppID())
	if _, err := db.Exec(`INSERT INTO deploy_templates(id,app_id) VALUES('no-app','')`); err == nil {
		t.Fatal("应用归属不能为空")
	}
}

func TestTemplateVisibilityPolicyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibility(t, h)
	a := visibilityViewer(t, h, "reader-a", h.EnvID)
	b := visibilityViewer(t, h, "reader-b", h.EnvID)
	outside := visibilityViewer(t, h, "reader-external", "main")
	url := path(h)
	other := *h
	other.EnvID = "main"
	seedUsage(t, &other, "y", "elsewhere")
	for _, reader := range []*sampleproduct.ClusterHarness{a, b} {
		want := map[string]bool{"y": true, "n": true, "unset": true, "product": true}
		rows := list(t, reader, url)
		if len(rows) != len(want) {
			t.Fatal("visible template count", len(rows))
		}
		for _, row := range rows {
			if !want[row.ID] || row.Version != "v2" {
				t.Fatal("unexpected row", row.ID)
			}
			delete(want, row.ID)
			raw := read(t, reader, url+"/"+row.ID, 200)
			var detail entry
			if json.Unmarshal(raw, &detail) != nil || detail.ID != row.ID || detail.Revision != row.Revision || detail.Version != row.Version || bytes.Contains(raw, []byte("visibilityScope")) {
				t.Fatal("detail divergence")
			}
		}
		read(t, reader, url+"/foreign", 404)
		read(t, reader, path(&other), 404)
		read(t, reader, path(&other)+"/y", 404)
	}
	if rows := list(t, outside, path(&other)); len(rows) != 1 || rows[0].Version != "elsewhere" {
		t.Fatal("same ID mixed between environments")
	}
	read(t, outside, url, 404)
	read(t, outside, url+"/y", 404)
	fixture(t, h.DB, `DELETE FROM iam_memberships WHERE environment_id=$1 AND user_id='reader-a'`, h.EnvID)
	read(t, a, url, 404)
	read(t, a, url+"/n", 404)
	read(t, b, url+"/n", 200)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	read(t, &guest, url, 401)
	read(t, &guest, url+"/unset", 401)
	t.Log("两位环境读者看到同一组模板，撤销授权或切换到未授权环境后不可读取")
}

func TestTemplateVisibilityProjectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibility(t, h)
	viewer := visibilityViewer(t, h, "reader-scoped", h.EnvID)
	var page struct{ Items []map[string]any }
	raw := read(t, viewer, path(h), 200)
	if json.Unmarshal(raw, &page) != nil || len(page.Items) != 4 {
		t.Fatal("list scope")
	}
	labels := map[string]any{}
	for _, row := range page.Items {
		id := row["id"].(string)
		label, exists := row["visibilityScope"]
		if _, leaks := row["share"]; leaks {
			t.Fatal("legacy flag on list")
		}
		if !exists || label != "environment" {
			t.Fatal("wrong visibility", id)
		}
		delete(row, "visibilityScope")
		var detail map[string]any
		if json.Unmarshal(read(t, viewer, path(h)+"/"+id, 200), &detail) != nil {
			t.Fatal("detail")
		}
		if _, leak := detail["visibilityScope"]; leak {
			t.Fatal("scope escaped list")
		}
		labels[id] = row["version"]
		if row["revision"] != detail["revision"] || row["version"] != detail["version"] {
			t.Fatal("changed version binding")
		}
	}
	if len(labels) != 4 {
		t.Fatal("duplicate rows")
	}
	for _, suffix := range []string{"/y/export", "/y/versions", "/y/versions/v2"} {
		if bytes.Contains(read(t, viewer, path(h)+suffix, 200), []byte("visibilityScope")) {
			t.Fatal("scope leaked", suffix)
		}
	}
	t.Log("模板列表标记可见范围，详情和导出不附加列表字段")
}

func TestTemplateVisibilityBoundedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	viewer := visibilityViewer(t, h, "reader-page", h.EnvID)
	fixture(t, h.EnvDB(), `WITH t AS (
INSERT INTO deploy_templates(id,app_id) SELECT 't'||n,$1 FROM generate_series(1,207)n ORDER BY n RETURNING id)
 INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 SELECT id,id,'v2','[]','writer','writer' FROM t`, h.EnvServer().LegacyAppID())
	var result struct {
		Items []struct {
			ID, VisibilityScope string
			DeployCount         int
		}
	}
	if json.Unmarshal(read(t, viewer, path(h)+"?pageSize=200", 200), &result) != nil || len(result.Items) != 200 {
		t.Fatal("page")
	}
	for i, r := range result.Items {
		if r.VisibilityScope != "environment" || r.ID != fmt.Sprintf("t%d", 207-i) || r.DeployCount != 0 {
			t.Fatal("wrong scope, ordering or usage", i)
		}
	}
}

func TestTemplateVisibilityContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	offline, specs := app.CollectOpenAPIWithSpecs()
	const base = "/environments/{environment}/deploy/templates"
	count := 0
	for _, r := range specs {
		if r.Method == http.MethodGet && (r.Pattern == base || r.Pattern == base+"/{id}") {
			count++
			if r.Permission != "deploy.template:read" || r.Scope != httpx.ScopeEnvironment {
				t.Fatal("permission change")
			}
		}
	}
	if count != 2 {
		t.Fatal("missing routes")
	}
	for _, doc := range []openapi.Document{live, offline} {
		raw, _ := json.Marshal(doc.Components.Schemas["DeployTemplateListItem"])
		var item struct {
			Required   []string
			Properties map[string]struct {
				Type string
				Enum []string
			}
		}
		if json.Unmarshal(raw, &item) != nil {
			t.Fatal("list schema")
		}
		scope := item.Properties["visibilityScope"]
		if scope.Type != "string" || len(scope.Enum) != 1 || scope.Enum[0] != "environment" || len(item.Required) != 3 || !slices.Contains(item.Required, "deployCount") || !slices.Contains(item.Required, "name") || !slices.Contains(item.Required, "steps") {
			t.Fatal("optional enum required on list only")
		}
		raw, _ = json.Marshal(doc.Components.Schemas["DeployTemplate"])
		if bytes.Contains(raw, []byte("visibilityScope")) {
			t.Fatal("detail schema changed")
		}
	}
	t.Log("evidence runtime and offline optional environment enum, template read permission on both environment GET routes")
}
