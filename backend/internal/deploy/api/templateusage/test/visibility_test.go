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
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload)
 SELECT 'dp_appmodel_t',id,jsonb_build_object('appId',$1::text,'version','v2','createdBy','original-writer','deployNum',5)||extra
 FROM (VALUES
  ('y','{"share":"Y"}'::jsonb),('n','{"share":"N"}'),('unset','{}'),
  ('alias',jsonb_build_object('appId','','appid',$1::text)),
  ('no-app','{"appId":"","share":"Y"}'),
  ('product','{"readOnly":true,"sourceVersionId":"product-id"}'),
  ('foreign','{"appId":"other","share":"Y","name":"private-marker"}'),
  ('conflict','{"appid":"wrong","name":"private-marker"}'),
  ('outside','{"environmentId":"other","name":"private-marker"}')
 ) seeds(id,extra)`, h.EnvServer().LegacyAppID())
	fixture(t, db, `INSERT INTO deploy_template_versions(id,payload) VALUES
 ('table-only',jsonb_build_object('appId',$1::text,'share','N','latestVersion','v2','versions',
  jsonb_build_array(jsonb_build_object('appId',$1::text,'amVersion','v2','createBy','original-writer')))),
 ('unbound',jsonb_build_object('appId',$1::text,'share','Y','versions','[{"amVersion":"v2"}]'::jsonb)),
 ('wrong-version',jsonb_build_object('appId',$1::text,'versions','[{"amVersion":"v2","appId":"other","name":"private-marker"}]'::jsonb))`, h.EnvServer().LegacyAppID())
}

// Run unchanged against the predecessor and the new handler. Check the actual
// list and detail policy independently of the new field.
func TestTemplateVisibilityPolicyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibility(t, h)
	a := visibilityViewer(t, h, "reader-a", h.EnvID)
	b := visibilityViewer(t, h, "reader-b", h.EnvID)
	outside := visibilityViewer(t, h, "reader-external", "main")
	url := path(h)
	other := *h
	other.EnvID = "main"
	fixture(t, other.EnvDB(), `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','y',jsonb_build_object('appId',$1::text,'version','elsewhere','share','Y'))`, other.EnvServer().LegacyAppID())
	for _, reader := range []*sampleproduct.ClusterHarness{a, b} {
		want := map[string]bool{"y": true, "n": true, "unset": true, "alias": true, "no-app": true, "product": true, "table-only": true, "unbound": true}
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
		for _, id := range []string{"foreign", "conflict", "outside", "wrong-version"} {
			read(t, reader, url+"/"+id, 404)
		}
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
	t.Log("evidence two non-creator viewers see identical eight rows and details, Y/N/absent all 200, four foreign or conflicting templates hidden, same ID different environment isolated, nonmember and revoked 404, anonymous 401")
}

func TestTemplateVisibilityProjectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibility(t, h)
	viewer := visibilityViewer(t, h, "reader-scoped", h.EnvID)
	var page struct{ Items []map[string]any }
	raw := read(t, viewer, path(h), 200)
	if json.Unmarshal(raw, &page) != nil || len(page.Items) != 8 {
		t.Fatal("list scope")
	}
	labels := map[string]any{}
	for _, row := range page.Items {
		id := row["id"].(string)
		label, exists := row["visibilityScope"]
		if _, leaks := row["share"]; leaks {
			t.Fatal("legacy flag on list")
		}
		if id == "no-app" || id == "unbound" {
			if exists {
				t.Fatal("unverified scope must be omitted", id)
			}
		} else if !exists || label != "environment" {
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
		if id == "y" || id == "n" || id == "unset" || id == "no-app" {
			item := map[string]any{"id": id, "version": row["version"], "deployCount": row["deployCount"]}
			if exists {
				item["visibilityScope"] = label
			}
			sample, _ := json.Marshal(item)
			t.Log("evidence sample " + string(sample))
		}
	}
	if len(labels) != 8 {
		t.Fatal("duplicate rows")
	}
	for _, suffix := range []string{"/y/export", "/y/versions", "/y/versions/v2"} {
		if bytes.Contains(read(t, viewer, path(h)+suffix, 200), []byte("visibilityScope")) {
			t.Fatal("scope leaked", suffix)
		}
	}
	t.Log("evidence six explicitly bound rows environment, two missing application bindings omitted, no share or scope on other routes")
}

func TestTemplateVisibilityBoundedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	viewer := visibilityViewer(t, h, "reader-page", h.EnvID)
	fixture(t, h.EnvDB(), `INSERT INTO deploy_templates(family,id,payload)
 SELECT 'dp_appmodel_t','t'||n,jsonb_build_object('appId',$1::text,'version','v2','createdBy','writer','deployNum',n)
 || CASE n%3 WHEN 0 THEN '{}'::jsonb WHEN 1 THEN '{"share":"Y"}'::jsonb ELSE '{"share":"N"}'::jsonb END
 FROM generate_series(1,207)n ORDER BY n`, h.EnvServer().LegacyAppID())
	var result struct {
		Items []struct {
			ID, VisibilityScope string
			DeployCount         int
		}
	}
	if json.Unmarshal(read(t, viewer, path(h)+"?limit=200", 200), &result) != nil || len(result.Items) != 200 {
		t.Fatal("page")
	}
	for i, r := range result.Items {
		if r.VisibilityScope != "environment" || r.ID != fmt.Sprintf("t%d", 207-i) || r.DeployCount != 207-i {
			t.Fatal("wrong scope, ordering or usage", i)
		}
	}
	t.Log("evidence 200 rows, mixed legacy flags, exact original order and deployment counts, no editor candidates")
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
