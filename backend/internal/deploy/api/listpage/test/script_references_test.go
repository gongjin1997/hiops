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

// refSeed adds 221 templates that name the script. The last one also has a
// command and a check that use it.
func refSeed(t *testing.T, db *sql.DB) {
	t.Helper()
	sqlSeed(t, db, `INSERT INTO ops_scripts(id,appid,script_name,script_status,registry_revision,sha256) VALUES
     ('script-demo','main','demo','approved',7,repeat('a',64)),('same-digest','main','twin','approved',7,repeat('a',64));
    INSERT INTO deploy_templates(id,current_version) SELECT 'tpl-'||lpad(i::text,3,'0'),'v2' FROM generate_series(1,221)i;
    INSERT INTO deploy_template_versions(template_id,revision,version,live,name,parameters,steps,created_at,updated_at)
      SELECT 'tpl-'||lpad(i::text,3,'0'),'r','v2',true,CASE WHEN i=221 THEN 'End %_Template' ELSE 'Template '||i::text END,'[{"key":"PRIVATE_MARK"}]',
       '[{"type":"script","config":{"scriptId":"script-demo","params":{"k":"PRIVATE_MARK"}}},{"type":"script","config":{"scriptId":"script-demo"}}]',now(),now()
      FROM generate_series(1,221)i;
    INSERT INTO deploy_template_stack_commands(id,app_id,template_id,template_version,command_name,script_id)
      VALUES ('a','main','tpl-221','v2','PRIVATE_MARK','script-demo'),('b','main','tpl-221','v2','duplicate','script-demo');
    INSERT INTO deploy_template_stack_checks(id,app_id,template_id,template_version,name,check_type,config)
      VALUES ('a','main','tpl-221','v2','PRIVATE_MARK','script','{"scriptId":"script-demo","scriptArgs":{"k":"PRIVATE_MARK"}}')`)
}

func refSetup(t *testing.T) *refFixture {
	t.Helper()
	platform := testkit.Platform(t)
	f := &refFixture{db: testkit.AddEnvironment(t, platform, "main"), mux: http.NewServeMux(), app: "main", actor: "reader"}
	testkit.AddEnvironment(t, platform, "foreign")
	f.db.SetMaxOpenConns(1)
	sqlSeed(t, f.db, `INSERT INTO iam_users(id,username,name,password_hash,is_admin) VALUES
        ('reader','reader','reader','x',false),('reader2','reader2','reader2','x',false),('admin','admin','admin','x',true);
      INSERT INTO iam_memberships(environment_id,user_id,role,level) VALUES ('main','reader','viewer','read'),('main','reader2','viewer','read'),('foreign','reader','viewer','read')`)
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
}

func TestScriptReferencesVersionsPostgres(t *testing.T) {
	f := refSetup(t)
	const step = `[{"key":"a","type":"script","config":{"scriptId":"script-demo"}}]`
	sqlSeed(t, f.db, `INSERT INTO deploy_templates(id,current_version) VALUES('model','v3')`)
	for _, v := range [][3]string{
		{"v1", "First", step}, {"v2", "Past", `[{"key":"a","type":"script","disable":true,"config":{"scriptId":"script-demo"}}]`},
		{"v3", "Current", `[{"key":"a","type":"script","config":{"scriptId":"other"}}]`}, {"v4", "Fourth", "[]"}, {"v5", "Fifth", "[]"},
		// None of these name the script by its number in a script step.
		{"v6", "Sixth", `[{"key":"a","type":"script","config":{"scriptName":"script-demo","scriptDigest":"script-demo","params":{"scriptId":"script-demo"}}},
			{"key":"b","type":"sleepStep","config":{"scriptId":"script-demo"}}]`},
	} {
		sqlSeed(t, f.db, `INSERT INTO deploy_template_versions(template_id,revision,version,live,name,parameters,steps,created_at,updated_at)
 VALUES('model',$1,$1,true,$2,'[]',$3,now(),now())`, v[0], v[1], v[2])
	}
	sqlSeed(t, f.db, `INSERT INTO deploy_template_versions(template_id,revision,version,live,name,parameters,steps,created_at,updated_at)
 VALUES('model','replaced','v4',false,'Replaced','[]',$1,now(),now())`, step)
	sqlSeed(t, f.db, `INSERT INTO deploy_template_stack_commands(id,app_id,template_id,template_version,command_name,script_id) VALUES
        ('c1','main','model','v3','x','script-demo'),('c2','main','model','v5','x','script-demo'),
        ('c3','main','model','absent','x','script-demo'),('c4','other','model','v1','x','script-demo'),('c5','main','model','v6','x','script-demo-2');
    INSERT INTO deploy_template_stack_checks(id,app_id,template_id,template_version,name,check_type,config) VALUES
        ('k1','main','model','v4','x','script','{"scriptId":"script-demo"}'),
        ('k2','main','model','v5','x','script','{"scriptId":"script-demo"}'),
        ('k3','main','model','v1','x','http','{"scriptId":"script-demo"}'),
        ('k4','other','model','v2','x','script','{"scriptId":"script-demo"}'),
        ('k5','main','model','v6','x','script','{"scriptName":"script-demo","scriptArgs":{"scriptId":"script-demo"}}')`)
	base := refPath + "?q=model&limit=1"
	path := base
	for i, want := range []string{"First step", "Past step", "Current command", "Fourth check", "Fifth command,check"} {
		p := f.page(t, path)
		if len(p.Items) != 1 {
			t.Fatal("version", i)
		}
		item := p.Items[0]
		if item.TemplateVersion != fmt.Sprintf("v%d", i+1) || item.TemplateName+" "+strings.Join(item.Kinds, ",") != want || (i == 4) != (p.NextCursor == "") {
			t.Fatal(i, item)
		}
		path = base + "&cursor=" + p.NextCursor
	}
	if len(f.page(t, refPath+"?q=Past").Items) != 1 || len(f.page(t, refPath+"?q=Replaced").Items) != 0 {
		t.Fatal("version names")
	}
	raw := getRef(t, f.mux, nil, strings.Replace(refPath, "script-demo", "same-digest", 1), 200, "")
	if raw != `{"scriptId":"same-digest","items":[]}` {
		t.Fatal("inferred by digest")
	}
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
	f.app = "main"
	f.actor = "reader2"
	getRef(t, f.mux, nil, next, 400, "cursor")
	f.actor = "admin"
	getRef(t, f.mux, nil, refPath, 404, "")
	f.actor = ""
	getRef(t, f.mux, nil, refPath, 401, "")
	f.actor = "reader"
	sqlSeed(t, f.db, "UPDATE ops_scripts SET registry_revision=8")
	getRef(t, f.mux, nil, next, 409, "")
	sqlSeed(t, f.db, "UPDATE iam_users SET account_status='disabled' WHERE id='reader'")
	getRef(t, f.mux, nil, next, 403, "")
	sqlSeed(t, f.db, "DELETE FROM iam_memberships WHERE user_id='reader'")
	getRef(t, f.mux, nil, next, 404, "")
	f.actor = "reader2"
	sqlSeed(t, f.db, "ALTER TABLE deploy_template_stack_checks RENAME COLUMN config TO private_mark")
	getRef(t, f.mux, nil, refPath, 500, "")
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
	sqlSeed(t, f.db, "DELETE FROM deploy_template_stack_checks; DELETE FROM deploy_template_stack_commands; UPDATE deploy_template_versions SET steps='[]' WHERE template_id='tpl-221'")
	if len(f.page(t, namedPath).Items) != 0 {
		t.Fatal("removed links persisted")
	}
	sqlSeed(t, f.db, "DELETE FROM ops_scripts WHERE id='script-demo'")
	getRef(t, f.mux, nil, refPath, 404, "")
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
