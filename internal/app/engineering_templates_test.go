package app

import (
	"encoding/json"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/objectstore"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

func TestEngineeringTemplatesSelectAndImportVersionedFiles(t *testing.T) {
	root := t.TempDir()
	put := func(name, contents string) {
		t.Helper()
		f := filepath.Join(root, "7.0", filepath.FromSlash(name))
		if e := os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(f, []byte(contents), 0600); e != nil {
			t.Fatal(e)
		}
	}
	// External IaC templates under templates/iac/ must be completely ignored.
	put("templates/iac/service/api.yaml", "metadata:\n  name: API\ninputs:\n  count:\n    value: 3\n")
	put("templates/iac/service/z.json", `{"appId":"main","amId":"iac-ignored","amName":"IgnoredIaC","amVersion":"1","amType":"app"}`)
	// Native templates directly under templates/ and nested service subdirectories must both be recognized.
	put("templates/cache.json", `{"appId":"main","amId":"cache","amName":"Cache","amVersion":"2","amType":"app","steps":[{"stepType":"startStep","stepName":"开始"}]}`)
	put("templates/worker/worker.json", `{"appId":"main","amId":"worker","amName":"Worker","amVersion":"1","amType":"app","steps":[{"stepType":"startStep","stepName":"开始"}]}`)
	put("templates/other.json", `{"appId":"other","amId":"private","amName":"Other","amVersion":"3","amType":"app"}`)
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: delivery.Options{TemplateTargetDir: root, VersionSourceDir: t.TempDir()}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("INSERT INTO legacy_deploy_project(id,name,version,description) VALUES('project-tpl','模板工程','7.0','工程说明')"); e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	session := loginProjectionUser(t, h, "admin")
	call := func(path string, args any, expected string) portalInput {
		t.Helper()
		var r portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+path, args, session, 200, &r)
		if r["code"] != expected {
			t.Fatal(path, r)
		}
		return r
	}
	call("/select/"+httpx.LegacyStoreType+"?projectId=missing", nil, "201")
	options := call("/select/"+httpx.LegacyStoreType+"?projectId=project-tpl", nil, "200")
	items := options["data"].([]any)
	if len(items) != 2 || portalText(items[0].(map[string]any), "id") != "cache" || portalText(items[1].(map[string]any), "id") != "worker" {
		t.Fatal(options)
	}
	call("/import/"+httpx.LegacyStoreType+"?projectId=project-tpl", []any{}, "201")

	imported := call("/import/"+httpx.LegacyStoreType+"?projectId=project-tpl", items, "200")["data"].([]any)
	if len(imported) != 2 || imported[0].(map[string]any)["status"] != "success" || imported[1].(map[string]any)["status"] != "success" {
		t.Fatal(imported)
	}
	var n int
	if e = db.QueryRow("SELECT count(*) FROM " + store.LegacyTablePrefix + "deployment_doc WHERE id IN ('cache','worker') AND payload->>'appId'='main'").Scan(&n); e != nil || n != 2 {
		t.Fatal("models were not imported", n, e)
	}

	// External IaC rows and foreign app rows must be rejected cleanly without external network calls.
	bad := call("/import/"+httpx.LegacyStoreType+"?projectId=project-tpl", []portalInput{
		{"deployType": "iac", "filePath": "service/api.yaml"},
		{"deployType": "appDeploy", "appid": "other", "id": "private", "templateType": "model"},
	}, "200")["data"].([]any)
	if len(bad) != 2 {
		t.Fatal(bad)
	}
	for _, row := range bad {
		if row.(map[string]any)["status"] != "fail" {
			t.Fatal(bad)
		}
	}
}

func TestEngineeringTemplateSelectionFromSignedTargetBucket(t *testing.T) {
	const prefix = "6.0/templates/"
	var requests int
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS target:") || !strings.HasPrefix(r.URL.Path, "/templates") {
			http.Error(w, "wrong target", 403)
			return
		}
		requests++
		switch {
		case r.URL.Query().Get("prefix") == prefix:
			io.WriteString(w, "<ListBucketResult><IsTruncated>false</IsTruncated>"+
				"<CommonPrefixes><Prefix>"+prefix+"service/</Prefix></CommonPrefixes>"+
				"<CommonPrefixes><Prefix>"+prefix+"iac/</Prefix></CommonPrefixes>"+
				"<CommonPrefixes><Prefix>"+prefix+"package/</Prefix></CommonPrefixes>"+
				"</ListBucketResult>")
		case r.URL.Query().Get("prefix") == prefix+"service/":
			io.WriteString(w, "<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>"+prefix+"service/base.json</Key></Contents></ListBucketResult>")
		case r.URL.Path == "/templates/"+prefix+"service/base.json":
			io.WriteString(w, `{"appId":"main","amId":"base-tpl","amName":"object-template","amVersion":"1.0","amType":"app","steps":[{"stepType":"startStep","stepName":"开始"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer objects.Close()
	outbound.SetOutboundPolicyProvider(nil)
	s := &Server{options: Options{Delivery: delivery.Options{
		TemplateTargetBucket: "templates",
		Storage:              objectstore.ObjectStore{Endpoint: objects.URL, DefaultBucket: "other", AccessKey: "target", SecretKey: "fixture"},
	}}}
	items, e := s.engineeringService().ListTemplatesFromSource(t.Context(), "main", "6.0", httpx.LegacyStoreType)
	if e != nil || len(items) != 1 || items[0].ID != "base-tpl" || items[0].Name != "object-template" || requests != 3 {
		t.Fatal(items, e, requests)
	}
}

func TestEngineeringTemplateQueueAndStageValidation(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "1.0", "templates")
	if e := os.MkdirAll(base, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(base, "site.json"), []byte(`{"appId":"main","amId":"site-tpl","amName":"Site","amVersion":"1.0","amType":"app","steps":[{"stepType":"startStep","stepName":"开始","a":"${configured}","b":"${blank}","c":"${absent}"}],"stepParams":[{"name":"configured","type":"string"},{"name":"blank","type":"string"},{"name":"absent","type":"string"}]}`), 0600); e != nil {
		t.Fatal(e)
	}
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: delivery.Options{TemplateTargetDir: root, VersionSourceDir: t.TempDir()}})
	if e != nil {
		t.Fatal(e)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('batch','工程','1.0','deploy')")
	exec(`INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('batch','{"6":{"keep":true}}')`)
	exec(`INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time) VALUES
 ('c1','configured','confirmed','global','last','main',1),
 ('b1','blank','','global','last','main',1)`)
	h := s.Handler(nil)
	session := loginProjectionUser(t, h, "admin")
	call := func(op string, body any, ok bool) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+"/"+op+"?projectId=batch", body, session, 200, &out)
		if (out["code"] == "200") != ok {
			t.Fatal(op, out)
		}
		return out
	}
	progress := func() portalInput {
		t.Helper()
		var raw string
		if e = db.QueryRow("SELECT deploy_preparation FROM legacy_deploy_progress WHERE id='batch'").Scan(&raw); e != nil {
			t.Fatal(e)
		}
		var value portalInput
		if json.Unmarshal([]byte(raw), &value) != nil || mapField(value, "6")["keep"] != true {
			t.Fatal(raw)
		}
		return mapField(value, "8")
	}
	work := func(expect bool) {
		t.Helper()
		done, e := s.processEngineeringTemplates(t.Context())
		if e != nil || done != expect {
			t.Fatal(done, e)
		}
	}
	row := call("select/"+httpx.LegacyStoreType, nil, true)["data"].([]any)[0].(map[string]any)
	row["mapping"] = "web"
	call("import/"+httpx.LegacyStoreType+"/async", []portalInput{row, {"deployType": "iac", "filePath": "service/api.yaml"}}, false)
	work(false)
	for i := 0; i < 2; i++ {
		out := call("import/"+httpx.LegacyStoreType+"/async", []portalInput{row}, true)
		want := "异步导入1个"
		if i == 1 {
			want = "异步导入0个"
		}
		if !strings.Contains(portalText(out, "data"), want) {
			t.Fatal(out)
		}
	}
	if progress()["templateList"].([]any)[0].(map[string]any)["status"] != "inImport" {
		t.Fatal(progress())
	}
	work(true)
	work(false)
	item := progress()["templateList"].([]any)[0].(map[string]any)
	if item["status"] != "success" || item["id"] != "site-tpl" {
		t.Fatal(item)
	}
	id := item["id"].(string)
	if !strings.Contains(portalText(call("import/"+httpx.LegacyStoreType+"/async", []portalInput{row}, true), "data"), "导入0个") {
		t.Fatal("replayed import")
	}
	work(false)
	validate := func() portalInput {
		t.Helper()
		call("validate/async", []string{id, "missing-id", id}, true)
		call("validate/async", []string{id}, true)
		if mapField(mapField(progress(), "templateValidate"), id)["status"] != "run" {
			t.Fatal(progress())
		}
		work(true)
		work(false)
		return mapField(mapField(progress(), "templateValidate"), id)
	}
	out := validate()
	values := mapField(out, "result")
	if out["status"] != "fail" || values["missingList"].([]any)[0] != "absent" || mapField(values, "normalMap")["configured"] != "confirmed" {
		t.Fatal(out)
	}
	if _, ok := mapField(values, "warnMap")["blank"]; !ok {
		t.Fatal(values)
	}
	exec(`INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time) VALUES('x','absent','added','global','last','main',1)`)
	if out = validate(); out["status"] != "warn" {
		t.Fatal(out)
	}
	exec(`UPDATE legacy_deploy_parameter_version SET key_value='done' WHERE id='b1'`)
	if out = validate(); out["status"] != "success" {
		t.Fatal(out)
	}
	rawResult, _ := json.Marshal(out)
	if strings.Contains(string(rawResult), "未经提供方语法检查") || strings.Contains(string(rawResult), "providerGrammarChecked") || strings.Contains(string(rawResult), "grammarCheckResult") {
		t.Fatalf("unexpected external grammar wording in result: %s", string(rawResult))
	}
	fresh := call("select/"+httpx.LegacyStoreType, nil, true)["data"].([]any)[0].(map[string]any)
	call("import/"+httpx.LegacyStoreType+"/async", []portalInput{fresh}, true)
	exec("UPDATE " + store.LegacyTablePrefix + "engineering_template_work SET state='running',lease='abandoned',expires=now()-interval '1 second' WHERE operation='import'")
	work(true)
	if !strings.Contains(portalText(progress()["templateList"].([]any)[0].(map[string]any), "message"), "回执中断") {
		t.Fatal(progress())
	}
}

func TestEngineeringTemplatePlatformValidationStepsAndScripts(t *testing.T) {
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if e != nil {
		t.Fatal(e)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	const scriptBody = "#!/bin/sh\necho hiops-ok\n"
	exec("INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('upgrade','升级验收','1','upgrade')")
	exec(`INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time,mapping) VALUES
 ('service','limit','service-value','service','last','main',1,'custom'),
 ('shared','limit','global-value','global','last','main',1,NULL)`)
	exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','local','{"appId":"main","stepParams":[{"name":"limit"}]}'),
 ('dp_appmodelgroup_t','group','{"appId":"main","stepParams":[{"name":"missing"}]}'),
 ('dp_appmodel_t','retired-step','{"appId":"main","steps":[{"stepType":"createCloudCluster","stepName":"旧云步骤"}]}'),
 ('dp_appmodel_t','bad-step','{"appId":"main","steps":[{"stepType":"sqlTool","stepName":"缺连接串SQL","username":"pg","password":"pwd"}]}'),
 ('dp_appmodel_t','script-step',$1)`,
		`{"appId":"main","steps":[{"stepType":"script","stepName":"初始化脚本","scriptType":"sh","execUser":"root","script":"#!/bin/sh\necho hiops-ok\n","hostInfos":"${limit}"}]}`)
	project, e := s.templateProject(t.Context(), "upgrade")
	if e != nil {
		t.Fatal(e)
	}

	check := func(row portalInput, want string) portalInput {
		t.Helper()
		out, e := s.validateEngineeringTemplate(t.Context(), project, row, nil)
		if e != nil || out["status"] != want {
			t.Fatal(out, e)
		}
		raw, e := json.Marshal(out)
		if e != nil {
			t.Fatal(e)
		}
		text := string(raw)
		if strings.Contains(text, "未经提供方语法检查") || strings.Contains(text, "providerGrammarChecked") || strings.Contains(text, "grammarCheckResult") {
			t.Fatalf("external grammar artifact leaked: %s", text)
		}
		var saved portalInput
		if json.Unmarshal(raw, &saved) != nil {
			t.Fatal("invalid persisted validation receipt")
		}
		return saved
	}

	// External IaC validation is rejected cleanly.
	if _, e = s.validateEngineeringTemplate(t.Context(), project, portalInput{"id": "remote", "name": "ordered", "version": "v1.0.0", "deployType": "iac", "mapping": "CUSTOM"}, nil); e == nil {
		t.Fatal("expected external IaC validation to be rejected")
	}

	// Native local model succeeds.
	row := portalInput{"id": "local", "deployType": "appDeploy", "templateType": "model", "appid": "main", "mapping": "custom"}
	out := check(row, "success")
	if mapField(mapField(out, "result"), "normalMap")["limit"] != "global-value" {
		t.Fatal(out)
	}

	// Group missing parameter fails.
	check(portalInput{"id": "group", "deployType": "appDeploy", "templateType": "groupModel", "appid": "main", "mapping": "custom"}, "fail")

	// Retired step type fails with stepErrors.
	retired := check(portalInput{"id": "retired-step", "deployType": "appDeploy", "templateType": "model", "appid": "main"}, "fail")
	if errs, _ := mapField(retired, "result")["stepErrors"].([]any); len(errs) == 0 {
		t.Fatalf("expected stepErrors for retired step, got: %+v", retired)
	}

	// Missing required step field fails with stepErrors.
	badStep := check(portalInput{"id": "bad-step", "deployType": "appDeploy", "templateType": "model", "appid": "main"}, "fail")
	if errs, _ := mapField(badStep, "result")["stepErrors"].([]any); len(errs) == 0 {
		t.Fatalf("expected stepErrors for missing apiUrl, got: %+v", badStep)
	}

	// Unregistered or unconfirmed (blank status) script step warns; only approved script with matching sha256 passes.
	scriptRow := portalInput{"id": "script-step", "deployType": "appDeploy", "templateType": "model", "appid": "main"}
	warnOut := check(scriptRow, "warn")
	if warns, _ := mapField(warnOut, "result")["stepWarnings"].([]any); len(warns) != 1 {
		t.Fatalf("expected 1 script precheck warning, got: %+v", warnOut)
	}
	exec(`INSERT INTO ops_script_t(id,appid,script_name,type,content,parameters) VALUES('scr-1','main','init','shell',$1,'[]')`, scriptBody)
	warnBlank := check(scriptRow, "warn")
	if warns, _ := mapField(warnBlank, "result")["stepWarnings"].([]any); len(warns) != 1 {
		t.Fatalf("expected unconfirmed blank-status script to still warn, got: %+v", warnBlank)
	}
	exec(`UPDATE ops_script_t SET script_status='approved', sha256=$1, approved_by='initial-admin', approved_at=now() WHERE id='scr-1'`, releaseHash([]byte(scriptBody)))
	okOut := check(scriptRow, "success")
	if prechecks, _ := mapField(okOut, "result")["scriptPrecheck"].([]any); len(prechecks) != 1 || prechecks[0].(map[string]any)["registered"] != true {
		t.Fatalf("expected registered script precheck, got: %+v", okOut)
	}

	// Foreign application is rejected.
	row["appid"] = "unrelated"
	if _, e = s.validateEngineeringTemplate(t.Context(), project, row, nil); e == nil {
		t.Fatal("accepted foreign application")
	}
}
