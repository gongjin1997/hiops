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
INSERT INTO deploy_templates(id,app_id) SELECT 'tpl-'||lpad(i::text,3,'0'),'app-demo' FROM generate_series(1,221)i;
 INSERT INTO deploy_template_versions(template_id,version,name,parameters,steps,created_by,updated_by)
 SELECT 'tpl-'||lpad(i::text,3,'0'),'v2',CASE WHEN i=221 THEN 'End %_Template' ELSE 'Template '||i::text END,
 '[{"key":"PRIVATE_MARK"}]',
 '[{"type":"script","config":{"scriptId":"script-demo","params":{"k":"PRIVATE_MARK"}}},{"type":"script","config":{"scriptId":"script-demo"}}]','reader','reader'
 FROM generate_series(1,221)i;
    INSERT INTO deploy_template_stack_commands(id,app_id,template_id,template_version,command_name,script_id)
      VALUES ('a','app-demo','tpl-221','v2','PRIVATE_MARK','script-demo'),('b','app-demo','tpl-221','v2','duplicate','script-demo');
    INSERT INTO deploy_template_stack_checks(id,app_id,template_id,template_version,name,check_type,config)
      VALUES ('a','app-demo','tpl-221','v2','PRIVATE_MARK','script','{"scriptId":"script-demo","scriptArgs":{"k":"PRIVATE_MARK"}}')`)
}

func refSetup(t *testing.T) *refFixture {
	t.Helper()
	f := &refFixture{db: testkit.Environment(t), mux: http.NewServeMux(), app: "app-demo", actor: "reader"}
	f.db.SetMaxOpenConns(1)
	testkit.AddUser(t, f.db, "reader", "main", perm.LevelRead)
	testkit.AddUser(t, f.db, "reader2", "main", perm.LevelRead)
	testkit.AddAdmin(t, f.db, "admin")
	sqlSeed(t, f.db, `INSERT INTO env_environments(id,name) VALUES ('foreign','other');
 INSERT INTO iam_memberships(environment_id,user_id,role,level) VALUES ('foreign','reader','viewer','read')`)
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
	sqlSeed(t, f.db, `WITH t AS (
 INSERT INTO deploy_templates(id,app_id) SELECT 'bad-'||i::text,'foreign' FROM generate_series(1,225)i RETURNING id)
 INSERT INTO deploy_template_versions(template_id,version,name,steps,created_by,updated_by)
 SELECT id,'v2','PRIVATE_MARK','[{"type":"script","config":{"scriptId":"script-demo"}}]','u','u' FROM t;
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
	sqlSeed(t, f.db, `INSERT INTO deploy_templates(id,app_id) VALUES('model','app-demo');
 INSERT INTO deploy_template_versions(template_id,version,name,steps,is_current,archived_at,created_by,updated_by) VALUES
 ('model','v3','Replaced','[{"type":"script","config":{"scriptId":"script-demo"}}]',false,now(),'u','u'),
 ('model','v2','Past','[{"type":"script","disable":true,"config":{"scriptId":"script-demo"}}]',false,NULL,'u','u'),
 ('model','v1','First','[{"type":"script","config":{"scriptId":"script-demo"}}]',false,NULL,'u','u'),
 ('model','v3','Current','[]',true,NULL,'u','u'),
 ('model','v4','Check','[]',false,NULL,'u','u'),
 ('model','v5','Both','[]',false,NULL,'u','u');
 INSERT INTO deploy_template_stack_commands(id,command_name,app_id,template_id,template_version,script_id) VALUES
 ('c','c','app-demo','model','v3','script-demo'),('d','d','app-demo','model','v5','script-demo'),
 ('e','e','app-demo','model','absent','script-demo'),('f','f','other','model','v1','script-demo');
 INSERT INTO deploy_template_stack_checks(id,name,app_id,template_id,template_version,check_type,config) VALUES
 ('b','b','app-demo','model','v4','script','{"scriptId":"script-demo"}'),
 ('c','c','app-demo','model','v5','script','{"scriptId":"script-demo"}'),
 ('d','d','app-demo','model','v1','http','{"scriptId":"script-demo"}'),
 ('e','e','other','model','v2','script','{"scriptId":"script-demo"}')`)
	base := refPath + "?q=model&limit=1"
	path := base
	for i, want := range []string{"step", "step", "command", "check", "command,check"} {
		p := f.page(t, path)
		if len(p.Items) != 1 {
			t.Fatal("version", i)
		}
		item := p.Items[0]
		if item.TemplateVersion != fmt.Sprintf("v%d", i+1) || strings.Join(item.Kinds, ",") != want ||
			item.TemplateName != []string{"First", "Past", "Current", "Check", "Both"}[i] || (i == 4) != (p.NextCursor == "") {
			t.Fatal(i, item)
		}
		// 引用中的名称和版本必须与详情一致。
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
	if len(f.page(t, refPath+"?q=Past").Items) != 1 || len(f.page(t, refPath+"?q=Replaced").Items) != 0 {
		t.Fatal("history names")
	}
	t.Log("同一模板的五个版本逐页返回，排除被替换的修订，脚本步骤、命令与检查均与版本一致")
}

func TestScriptReferencesExplicitOnlyPostgres(t *testing.T) {
	f := refSetup(t)
	sqlSeed(t, f.db, `INSERT INTO deploy_templates(id,app_id) VALUES ('probe-id','app-demo'),('probe-archived','app-demo'),('probe-unknown','app-demo');
 INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 VALUES('probe-id','probe','v1','[
       {"type":"script","config":{"scriptName":"script-demo","scriptDigest":"script-demo","scriptContent":"script-demo"}},
       {"type":"script","config":{"scriptId":"script-demo-2","params":{"scriptId":"script-demo"}}},
       {"stepType":"script","scriptId":"script-demo"},{"type":"script","config":{"scriptId":"script-demo","script":"mixed"}},
       {"type":"script","stepType":"script","scriptId":"script-demo"},
       {"type":"script","scriptId":"script-demo"},{"type":"common","config":{"scriptId":"script-demo"}},
{"stepType":"script","scriptId":1},{"type":"script","config":{"scriptId":["script-demo"]}}]','u','u'),
 ('probe-unknown','unknown','v1','[{"script":{"scriptId":"script-demo"}}]','u','u'),
 ('probe-archived','active','v1','[]','u','u');
 INSERT INTO deploy_template_versions(template_id,name,version,is_current,archived_at,steps,created_by,updated_by)
 VALUES('probe-archived','old','old',false,now(),'[{"type":"script","config":{"scriptId":"script-demo"}}]','u','u');
 INSERT INTO deploy_template_stack_checks(id,name,app_id,template_id,template_version,check_type,config) VALUES
 ('b','b','app-demo','probe-id','v1','script','{"scriptName":"script-demo","scriptDigest":"script-demo","scriptArgs":{"scriptId":"script-demo"}}');
 INSERT INTO deploy_template_stack_commands(id,command_name,app_id,template_id,template_version,script_id) VALUES
 ('c','c','app-demo','probe-id','v1','script-demo-extra'),('d','d','app-demo','probe-group','v1','script-demo')`)
	if len(f.page(t, refPath+"?q=probe").Items) != 0 {
		t.Fatal("inferred reference")
	}
	raw := getRef(t, f.mux, nil, strings.Replace(refPath, "script-demo", "same-digest", 1), 200, "")
	if raw != `{"scriptId":"same-digest","items":[]}` {
		t.Fatal("inferred by digest")
	}
}

func TestScriptReferencesOwnershipPostgres(t *testing.T) {
	f := refSetup(t)
	sqlSeed(t, f.db, `WITH t AS (INSERT INTO deploy_templates(id,app_id) VALUES
 ('probe-local','app-demo'),('probe-app','other'),('probe-two','app-demo') RETURNING id)
 INSERT INTO deploy_template_versions(template_id,name,version,steps,created_by,updated_by)
 SELECT id,id,'v1','[{"type":"script","config":{"scriptId":"script-demo"}}]','u','u' FROM t`)
	p := f.page(t, refPath+"?q=probe")
	if len(p.Items) != 2 || p.Items[0].TemplateID != "probe-local" || p.Items[0].TemplateVersion != "v1" || p.Items[1].TemplateID != "probe-two" {
		t.Fatal("scope")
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
	sqlSeed(t, f.db, "UPDATE iam_users SET account_status='disabled' WHERE id='reader'")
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
	sqlSeed(t, f.db, "DELETE FROM deploy_template_stack_checks; DELETE FROM deploy_template_stack_commands; UPDATE deploy_template_versions SET steps='[]',revision=DEFAULT WHERE template_id='tpl-221'")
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
