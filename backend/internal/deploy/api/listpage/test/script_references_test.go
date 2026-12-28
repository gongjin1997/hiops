package listpage_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/deploy/api"
	"hiops/internal/deploy/api/listpage"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/testkit"
)

const refPath = "/api/v1/environments/main/ops/scripts/script-demo/template-references"
const namedPath = refPath + "?q=End%20%25_Template&limit=20"

type refFixture struct {
	db         *sql.DB
	mux        *http.ServeMux
	app, actor string
}

func sqlSeed(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func refSeed(t *testing.T, db *sql.DB) {
	t.Helper()
	sqlSeed(t, db, `INSERT INTO ops_scripts(id,appid,script_status,registry_revision,sha256) VALUES
     ('script-demo','app-demo','approved',7,repeat('a',64)),('same-digest','app-demo','approved',7,repeat('a',64));
    INSERT INTO deploy_templates(family,id,payload)
      SELECT 'dp_appmodel_t','tpl-'||lpad(i::text,3,'0'),jsonb_build_object('appId','app-demo','version','v2',
       'name',CASE WHEN i=221 THEN 'End %_Template' ELSE 'Template '||i::text END,
       'parameters','[{"key":"PRIVATE_MARK"}]'::jsonb,'steps',
       '[{"type":"script","config":{"scriptId":"script-demo","params":{"k":"PRIVATE_MARK"}}},{"type":"script","config":{"scriptId":"script-demo"}}]'::jsonb)
      FROM generate_series(1,221) i;
    INSERT INTO deploy_template_stack_commands(id,app_id,template_id,template_version,command_name,script_id)
      VALUES ('a','app-demo','tpl-221','v2','PRIVATE_MARK','script-demo'),('b','app-demo','tpl-221','v2','duplicate','script-demo');
    INSERT INTO deploy_template_stack_checks(id,app_id,template_id,template_version,name,check_type,config)
      VALUES ('a','app-demo','tpl-221','v2','PRIVATE_MARK','script','{"scriptId":"script-demo","scriptArgs":{"k":"PRIVATE_MARK"}}')`)
}

func refSetup(t *testing.T) *refFixture {
	t.Helper()
	f := &refFixture{db: testkit.Postgres(t), mux: http.NewServeMux(), app: "app-demo", actor: "reader"}
	f.db.SetMaxOpenConns(1)
	sqlSeed(t, f.db, `CREATE TABLE env_storages(environment_id text,namespace text);
      CREATE TABLE env_environments(id text);
      CREATE TABLE iam_users(id text,is_admin bool,account_status text);
      CREATE TABLE iam_memberships(environment_id text,user_id text,level text);
      CREATE TABLE ops_scripts(id text PRIMARY KEY,appid text,script_status text,registry_revision bigint,sha256 text);
      CREATE TABLE deploy_templates(family text,id text,payload jsonb,seq bigserial,PRIMARY KEY(family,id));
      CREATE TABLE deploy_template_versions(id text PRIMARY KEY,payload jsonb,seq bigserial);
      CREATE TABLE deploy_template_stack_commands(id text,app_id text,template_id text,template_version text,command_name text,script_id text);
      CREATE TABLE deploy_template_stack_checks(id text,app_id text,template_id text,template_version text,name text,check_type text,config jsonb);
      INSERT INTO env_storages VALUES ('main',current_schema());
      INSERT INTO env_environments VALUES ('main'),('foreign');
      INSERT INTO iam_users VALUES ('reader',false,'active'),('reader2',false,'active'),('admin',true,'active');
      INSERT INTO iam_memberships VALUES ('main','reader','read'),('main','reader2','read'),('foreign','reader','read')`)
	refSeed(t, f.db)
	api.NewService(api.Options{ControlDB: f.db, Routes: httpx.NewRouteRegistry(nil),
		ProjectAuth: func(w http.ResponseWriter, _ *http.Request, role string) (httpx.Actor, bool) {
			if role != "viewer" {
				t.Fatal(role)
			}
			if f.actor == "" {
				httpx.Fail(w, 401, "请登录")
				return httpx.Actor{}, false
			}
			return httpx.Actor{ID: f.actor, SubjectType: "user"}, true
		},
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) { return f.db, f.app, nil },
	}).RegisterRoutes(f.mux)
	return f
}

func getRef(t *testing.T, h http.Handler, cookie *http.Cookie, url string, want int, field string) string {
	t.Helper()
	r := httptest.NewRequest("GET", url, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	raw := strings.TrimSpace(w.Body.String())
	if w.Code != want || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") || strings.Contains(raw, "PRIVATE_MARK") || strings.Contains(raw, strings.Repeat("a", 64)) {
		t.Fatalf("status %d want %d or unsafe response", w.Code, want)
	}
	if field != "" && !strings.Contains(raw, `"field":"`+field+`"`) {
		t.Fatal("missing field", field)
	}
	return raw
}
func (f *refFixture) page(t *testing.T, url string) listpage.ScriptTemplateReferences {
	t.Helper()
	raw := getRef(t, f.mux, nil, url, 200, "")
	var p listpage.ScriptTemplateReferences
	if json.Unmarshal([]byte(raw), &p) != nil || p.Items == nil || p.ScriptID != "script-demo" {
		t.Fatal("page")
	}
	encoded, _ := json.Marshal(p)
	if raw != string(encoded) {
		t.Fatal("projection")
	}
	return p
}

func TestScriptReferencesPagesPostgres(t *testing.T) {
	f := refSetup(t)
	sqlSeed(t, f.db, `INSERT INTO deploy_templates(family,id,payload)
        SELECT 'dp_appmodel_t','bad-'||i::text,'{"appId":"app-demo","envId":"foreign","name":"PRIVATE_MARK","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}'::jsonb FROM generate_series(1,225)i;
        SET default_transaction_read_only=on`)
	path := refPath
	count := 0
	for i := 1; i <= 12; i++ {
		p := f.page(t, path)
		if i < 12 && (len(p.Items) != 20 || p.NextCursor == "") || i == 12 && (len(p.Items) != 1 || p.NextCursor != "") {
			t.Fatal(i)
		}
		for _, x := range p.Items {
			count++
			kinds := "step"
			if count == 221 {
				kinds = "step,command,check"
			}
			if x.TemplateID != fmt.Sprintf("tpl-%03d", count) || x.TemplateVersion != "v2" || strings.Join(x.Kinds, ",") != kinds {
				t.Fatal(count, x.TemplateID, x.Kinds)
			}
		}
		path = refPath + "?cursor=" + p.NextCursor
	}
	if count != 221 {
		t.Fatal(count)
	}
	for _, url := range []string{namedPath, refPath + "?q=TPL-221"} {
		p := f.page(t, url)
		if len(p.Items) != 1 || p.Items[0].TemplateID != "tpl-221" || p.NextCursor != "" || strings.Join(p.Items[0].Kinds, ",") != "step,command,check" {
			t.Fatal("last")
		}
	}
	if len(f.page(t, refPath+"?limit=200").Items) != 200 || len(f.page(t, refPath+"?q=PRIVATE_MARK").Items) != 0 {
		t.Fatal("bounds")
	}
	t.Log("evidence read only 225 foreign first, 221 versions over 12 pages, end by literal name and id, marked parameters not searchable, 200 limit")
}

func TestScriptReferencesHistoryPostgres(t *testing.T) {
	f := refSetup(t)
	sqlSeed(t, f.db, `INSERT INTO deploy_template_versions(id,payload) VALUES
     ('model','{"appId":"app-demo","amName":"Parent","latestVersion":"v3","versions":[
         {"version":"v3","name":"old bridge","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]},
         {"version":"v2","name":"Past","steps":[{"type":"script","disable":true,"config":{"scriptId":"script-demo"}}]},
         {"version":"v1","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]},
         {"version":"v4"},{"version":"v5"}]}');
    INSERT INTO deploy_templates(family,id,payload) VALUES ('dp_appmodel_t','model','{"amVersion":"v3","name":"Bridge","share":"N","steps":[{"type":"script","config":{"scriptId":"other"}}]}');
    INSERT INTO deploy_template_stack_commands(app_id,template_id,template_version,script_id) VALUES
        ('app-demo','model','v3','script-demo'),('app-demo','model','v5','script-demo'),
        ('app-demo','model','absent','script-demo'),('other','model','v1','script-demo');
    INSERT INTO deploy_template_stack_checks(app_id,template_id,template_version,check_type,config) VALUES
        ('app-demo','model','v4','script','{"scriptId":"script-demo"}'),
        ('app-demo','model','v5','script','{"scriptId":"script-demo"}'),
        ('app-demo','model','v1','http','{"scriptId":"script-demo"}'),
        ('other','model','v2','script','{"scriptId":"script-demo"}')`)
	base := refPath + "?q=model&limit=1"
	path := base
	for i, want := range []string{"step", "step", "command", "check", "command,check"} {
		p := f.page(t, path)
		if len(p.Items) != 1 {
			t.Fatal("version", i)
		}
		item := p.Items[0]
		if item.TemplateVersion != fmt.Sprintf("v%d", i+1) || strings.Join(item.Kinds, ",") != want ||
			item.TemplateName != []string{"Parent", "Past", "Bridge", "Parent", "Parent"}[i] || (i == 4) != (p.NextCursor == "") {
			t.Fatal(i, item)
		}
		// Compare to the unmodified version endpoint, including legacy
		// fallback names and the overriding current bridge.
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/environments/main/deploy/templates/model/versions/"+item.TemplateVersion, nil))
		var got api.TemplateRecord
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Name != item.TemplateName || got.Version != item.TemplateVersion {
			t.Fatal("ordinary version disagreement", i)
		}
		found := false
		for _, st := range got.Steps {
			if st.Type == "script" && st.Config["scriptId"] == "script-demo" {
				found = true
			}
		}
		if found != (want == "step") {
			t.Fatal("ordinary step disagreement")
		}
		path = base + "&cursor=" + p.NextCursor
	}
	if len(f.page(t, refPath+"?q=Past").Items) != 1 || len(f.page(t, refPath+"?q=old%20bridge").Items) != 0 {
		t.Fatal("history names")
	}
	t.Log("evidence same template continued across 5 versions matching original GET, exact matching canonical and flat steps including disabled binding, bridge wins and inherits no prior step, per-version command and script check")
}

func TestScriptReferencesExplicitOnlyPostgres(t *testing.T) {
	f := refSetup(t)
	sqlSeed(t, f.db, `INSERT INTO deploy_templates(family,id,payload) VALUES
     ('dp_appmodel_t','probe-id','{"name":"probe","directScriptStep":true,"scriptId":"script-demo","steps":[
       {"type":"script","config":{"scriptName":"script-demo","scriptDigest":"script-demo","scriptContent":"script-demo"}},
       {"type":"script","config":{"scriptId":"script-demo-2","params":{"scriptId":"script-demo"}}},
       {"stepType":"script","scriptId":"script-demo"},{"type":"script","config":{"scriptId":"script-demo","script":"mixed"}},
       {"type":"script","stepType":"script","scriptId":"script-demo"},
       {"type":"script","scriptId":"script-demo"},{"type":"common","config":{"scriptId":"script-demo"}},
       {"stepType":"script","scriptId":1},{"type":"script","config":{"scriptId":["script-demo"]}}]}'),
     ('not-a-template','probe-group','{"steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}');
     INSERT INTO deploy_template_stack_checks(app_id,template_id,template_version,check_type,config) VALUES
       ('app-demo','probe-id','v1','script','{"scriptName":"script-demo","scriptDigest":"script-demo","scriptArgs":{"scriptId":"script-demo"}}');
     INSERT INTO deploy_template_stack_commands(app_id,template_id,template_version,script_id) VALUES
       ('app-demo','probe-id','v1','script-demo-extra'),('app-demo','probe-group','v1','script-demo');
     INSERT INTO deploy_template_versions(id,payload) VALUES
       ('probe-archived','{"versions":[{"version":"v1"}],"v1Revisions":{"old":{"version":"old","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}}}'),
       ('probe-dup','{"versions":[{"version":"v1"},{"version":"v1","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}]}'),
       ('probe-unknown','{"versions":[{"version":"v1","steps":[{"script":{"scriptId":"script-demo"}}]}]}')`)
	if len(f.page(t, refPath+"?q=probe").Items) != 0 {
		t.Fatal("inferred reference")
	}
	raw := getRef(t, f.mux, nil, strings.Replace(refPath, "script-demo", "same-digest", 1), 200, "")
	if raw != `{"scriptId":"same-digest","items":[]}` {
		t.Fatal("inferred by digest")
	}
	t.Log("evidence no indirect or inferred hits by name, digest, content, mixed shape, non-script, archived revision, ambiguous history or orphan operation")
}

func TestScriptReferencesOwnershipPostgres(t *testing.T) {
	f := refSetup(t)
	sqlSeed(t, f.db, `INSERT INTO deploy_template_versions(id,payload) VALUES
      ('probe-scope','{"appId":"app-demo","versions":[{"version":"v1","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]},{"version":"v2","appid":"foreign"}]}'),
      ('probe-id','{"amId":"wrong","versions":[{"version":"v1","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}]}'),
      ('probe-table','{"amName":"Fallback","versions":[{"amVersion":"only","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}]}');
    INSERT INTO deploy_templates(family,id,payload) VALUES
      ('dp_appmodel_t','probe-bridge','{"version":"v1","name":"B","environmentId":"foreign","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}'),
      ('dp_appmodel_t','probe-app','{"appId":"other","name":"B","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}'),
      ('dp_appmodel_t','probe-legacy','{"name":"Legacy","share":"N","steps":[{"type":"script","config":{"scriptId":"script-demo"}}]}')`)
	p := f.page(t, refPath+"?q=probe")
	if len(p.Items) != 2 || p.Items[0].TemplateID != "probe-legacy" || p.Items[0].TemplateVersion != "v1" || p.Items[1].TemplateID != "probe-table" {
		t.Fatal("scope")
	}
	t.Log("evidence parent sibling and current bridge ownership, ordinary legacy defaults and table-only model")
}

func TestScriptReferencesAccessPostgres(t *testing.T) {
	f := refSetup(t)
	cursor := f.page(t, refPath+"?limit=1").NextCursor
	next := refPath + "?cursor=" + cursor
	for tail, k := range map[string]string{"?limit=201": "limit", "?limit=0": "limit", "?q=a&q=b": "q", "?q=%00": "q", "?cursor=z": "cursor", "?cursor=" + cursor + "&q=other": "cursor", "?x=bad": "query"} {
		getRef(t, f.mux, nil, refPath+tail, 400, k)
	}
	for _, pair := range [][2]string{{"main", "foreign"}, {"script-demo", "same-digest"}} {
		getRef(t, f.mux, nil, strings.Replace(next, pair[0], pair[1], 1), 400, "cursor")
		if pair[0] == "main" {
			getRef(t, f.mux, nil, strings.Replace(refPath, pair[0], pair[1], 1), 404, "")
		}
	}
	f.app = "other"
	getRef(t, f.mux, nil, next, 400, "cursor")
	getRef(t, f.mux, nil, refPath, 404, "")
	f.app = "app-demo"
	f.actor = "reader2"
	getRef(t, f.mux, nil, next, 400, "cursor")
	f.actor = "admin"
	getRef(t, f.mux, nil, refPath, 404, "")
	f.actor = ""
	getRef(t, f.mux, nil, refPath, 401, "")
	f.actor = "reader"
	sqlSeed(t, f.db, "UPDATE ops_scripts SET registry_revision=8")
	getRef(t, f.mux, nil, next, 409, "")
	sqlSeed(t, f.db, "UPDATE iam_users SET account_status='inactive' WHERE id='reader'")
	getRef(t, f.mux, nil, next, 403, "")
	sqlSeed(t, f.db, "DELETE FROM iam_memberships WHERE user_id='reader'")
	getRef(t, f.mux, nil, next, 404, "")
	f.actor = "reader2"
	sqlSeed(t, f.db, "ALTER TABLE deploy_template_stack_checks RENAME COLUMN config TO private_mark")
	getRef(t, f.mux, nil, refPath, 500, "")
	t.Log("evidence switched script app actor environment and query, revised registration 409, suspended and removed accounts, sanitized database error")
}

func TestScriptReferencesReopenPostgres(t *testing.T) {
	f := refSetup(t)
	p := f.page(t, refPath+"?limit=1")
	if p.NextCursor == "" {
		t.Fatal("no cursor")
	}
	sqlSeed(t, f.db, "UPDATE ops_scripts SET script_status='revoked' WHERE id='script-demo'")
	getRef(t, f.mux, nil, refPath+"?cursor="+p.NextCursor, 409, "")
	if len(f.page(t, namedPath).Items) != 1 {
		t.Fatal("stored direct reference no longer discoverable")
	}
	sqlSeed(t, f.db, "DELETE FROM deploy_template_stack_checks; DELETE FROM deploy_template_stack_commands; UPDATE deploy_templates SET payload=payload-'steps' WHERE id='tpl-221'")
	if len(f.page(t, namedPath).Items) != 0 {
		t.Fatal("removed links persisted")
	}
	sqlSeed(t, f.db, "DELETE FROM ops_scripts WHERE id='script-demo'")
	getRef(t, f.mux, nil, refPath, 404, "")
	t.Log("evidence changed status invalidates continuation, fresh read reports explicit stored links to disabled script, removed links absent, removed script hidden")
}

func TestScriptReferencesContract(t *testing.T) {
	const route = "/environments/{environment}/ops/scripts/{scriptId}/template-references"
	doc, specs := app.CollectOpenAPIWithSpecs()
	n := 0
	for _, s := range specs {
		if s.Pattern == route {
			n++
			if s.Method != "GET" || s.Scope != httpx.ScopeEnvironment || s.Permission != perm.PermOpsRecordRead || s.Request != nil || s.Idempotent {
				t.Fatal("scope")
			}
		}
	}
	if n != 1 || len(doc.Paths[route]) != 1 || doc.Paths[route]["get"] == nil {
		t.Fatal("wrong methods")
	}
}
